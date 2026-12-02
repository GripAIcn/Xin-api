package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"Xin-api/internal/adapter"
	"Xin-api/internal/inbound"
	"Xin-api/internal/middleware"
	"Xin-api/internal/model"
	"Xin-api/internal/routing"
	"Xin-api/internal/service"
)

type streamTestBreaker struct {
	priceTestBreaker
	results []error
}

func (b *streamTestBreaker) Record(_ context.Context, _ int64, err error) {
	b.results = append(b.results, err)
}

type streamTestWriter struct{ *httptest.ResponseRecorder }

func (streamTestWriter) CloseNotify() <-chan bool { return nil }

func runStreamRequest(t *testing.T, protocol, provider, request string, serve http.HandlerFunc) (string, *priceTestLogs, error) {
	t.Helper()
	upstream := httptest.NewServer(serve)
	t.Cleanup(upstream.Close)
	adapters := adapter.NewRegistry()
	adapters.Register(adapter.NewOpenAIAdapter)
	adapters.Register(adapter.NewAnthropicAdapter)
	adapters.Register(adapter.NewGeminiAdapter)
	price := &model.PriceSnapshot{OutputPrice: model.MoneyFromFloat(1_000_000), Currency: model.CurrencyCNY, Ratio: 1}
	logs := &priceTestLogs{}
	channel := model.Channel{ID: 1, Provider: provider, BaseURL: upstream.URL, Weight: 1}
	breaker := &streamTestBreaker{}
	h := NewChatHandler(&priceTestChannels{channels: []model.Channel{channel}, priceByChannel: map[int64]*model.PriceSnapshot{1: price}}, offlinePriceTestCache(t), "test-ledger", time.Minute,
		routing.NewWeightedRouter(nil, nil), breaker, service.NewStreamProxy(time.Second, 0, 150*time.Millisecond),
		adapters, inbound.NewRegistry(), logs, priceTestUser{}, nil, "", false, false)
	w := streamTestWriter{httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(request))
	c.Set(middleware.CtxUserIDKey, int64(10))
	c.Set(middleware.CtxAPIKeyIDKey, int64(20))
	switch protocol {
	case inbound.ProtocolGemini:
		c.Params = gin.Params{{Key: "model", Value: "m:streamGenerateContent"}}
		h.HandleGemini(c)
	case inbound.ProtocolMessages:
		h.HandleMessages(c)
	default:
		h.HandleDataPlane(c)
	}
	if w.Code != http.StatusOK || len(breaker.results) != 1 {
		t.Fatalf("status=%d channel outcomes=%v body=%s", w.Code, breaker.results, w.Body)
	}
	return w.Body.String(), logs, breaker.results[0]
}

func TestOpenAIStreamUsageIsBilledIndependentlyOfClientOptions(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, request string
		wantUsage, customOption bool
	}{
		{"chat default", "chat", `{"model":"m","stream":true}`, false, false},
		{"chat opted out", "chat", `{"model":"m","stream":true,"stream_options":{"include_usage":false,"include_obfuscation":false}}`, false, true},
		{"chat opted in", "chat", `{"model":"m","stream":true,"stream_options":{"include_usage":true}}`, true, false},
		{"gemini", "gemini", `{"contents":[{"parts":[{"text":"hi"}]}]}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, logs, channelErr := runStreamRequest(t, tc.protocol, "openai", tc.request, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Stream  bool            `json:"stream"`
					Options map[string]bool `json:"stream_options"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if _, ok := req.Options["include_obfuscation"]; ok != tc.customOption {
					t.Error("original stream option was lost or added")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: "+`{"choices":[{"delta":{"content":"hello"}}],"usage":null}`+"\n\n")
				if req.Stream && req.Options["include_usage"] {
					io.WriteString(w, "data: "+`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":7,"total_tokens":17}}`+"\n\n")
				}
				io.WriteString(w, "data: [DONE]\n\n")
			})
			b := logs.billing
			if channelErr != nil || b == nil || b.InputTokens != 10 || b.OutputTokens != 7 || b.SettleCost.String() != "7" {
				t.Fatalf("channel err=%v billing=%+v", channelErr, b)
			}
			if !strings.Contains(body, "hello") || strings.Contains(body, `"usage`) != tc.wantUsage {
				t.Fatalf("incorrect client stream: %s", body)
			}
			if tc.protocol == "chat" && strings.Count(body, "[DONE]") != 1 {
				t.Fatal(body)
			}
		})
	}
}

func TestInterruptedAnthropicStreamsRecordOutcomeAndKnownUsage(t *testing.T) {
	for _, tc := range []struct {
		name, action, code string
		usage              bool
	}{
		{"explicit overload", "error", "overloaded_error", true},
		{"idle after usage", "idle", "upstream_timeout", true},
		{"truncated body", "truncate", "stream_interrupted", true},
		{"clean HTTP close without message_stop", "eof", "stream_interrupted", true},
		{"error before any usage", "error", "overloaded_error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, logs, channelErr := runStreamRequest(t, "messages", "anthropic", `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.action == "truncate" {
					w.Header().Set("Content-Length", "10000")
				}
				if tc.usage {
					io.WriteString(w, "event: message_start\ndata: "+`{"type":"message_start","message":{"id":"msg","usage":{"input_tokens":10,"output_tokens":1}}}`+"\n\n")
					w.(http.Flusher).Flush()
				}
				switch tc.action {
				case "error":
					io.WriteString(w, "event: error\ndata: "+`{"type":"error","error":{"type":"overloaded_error","message":"Provider overloaded"}}`+"\n\n")
				case "idle":
					<-r.Context().Done()
				}
			})
			if channelErr == nil || strings.Count(body, "event: error\n") != 1 || strings.Contains(body, "event: message_stop") {
				t.Fatalf("channel err=%v body=%s", channelErr, body)
			}
			if tc.action == "error" && !strings.Contains(body, "Provider overloaded") {
				t.Fatal(body)
			}
			log := logs.log
			if log == nil || log.Status != model.LogStatusError || !log.IsCancelled || log.CancelledBy == nil ||
				*log.CancelledBy != model.CancelledByUpstream || log.ErrorCode == nil || *log.ErrorCode != tc.code {
				t.Fatalf("log=%+v", log)
			}
			b := logs.billing
			if !tc.usage {
				if b != nil {
					t.Fatalf("unexpected charge: %+v", b)
				}
				return
			}
			if b == nil || b.InputTokens != 10 || b.OutputTokens != 1 || b.SettleCost.String() != "1" {
				t.Fatalf("partial usage not billed: %+v", b)
			}
		})
	}
}

func TestGeminiBillsReasoningTokensOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const metadata = `"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"thoughtsTokenCount":90,"totalTokenCount":105}`
	const candidate = `"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}]`
	for _, tc := range []struct{ protocol, request, endpoint string }{
		{"chat", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, ":generateContent"},
		{"gemini", `{"contents":[{"parts":[{"text":"hi"}]}]}`, ":streamGenerateContent?alt=sse"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			body, logs, channelErr := runStreamRequest(t, tc.protocol, "gemini", tc.request, func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.RequestURI(), tc.endpoint) {
					t.Errorf("upstream URL = %s", r.URL.RequestURI())
				}
				if tc.protocol == "gemini" {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, "data: {"+metadata+"}\n\ndata: {"+candidate+"}\n\n")
				} else {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, "{"+candidate+","+metadata+"}")
				}
			})
			b := logs.billing
			if channelErr != nil || b == nil || b.InputTokens != 12 || b.OutputTokens != 93 || b.SettleCost.String() != "93" || logs.log == nil || logs.log.ReasoningTokens != 90 {
				t.Fatalf("channel=%v billing=%+v log=%+v", channelErr, b, logs.log)
			}
			fields := []string{`"completion_tokens":93`, `"reasoning_tokens":90`, `"total_tokens":105`}
			if tc.protocol == "gemini" {
				fields = []string{`"candidatesTokenCount":3`, `"thoughtsTokenCount":90`, `"totalTokenCount":105`}
			}
			for _, field := range fields {
				if !strings.Contains(body, field) {
					t.Errorf("missing %s in %s", field, body)
				}
			}
		})
	}
}
