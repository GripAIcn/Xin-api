package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"

	"Xin-api/internal/adapter"
	"Xin-api/internal/inbound"
)

func streamResponse(events ...string) *http.Response {
	var body strings.Builder
	for _, event := range events {
		body.WriteString("data: " + event + "\n\n")
	}
	return &http.Response{Body: io.NopCloser(strings.NewReader(body.String()))}
}

func TestForwardAnthropicStreamFinalUsage(t *testing.T) {
	resp := streamResponse(
		`{"type":"message_start","message":{"id":"msg_test","usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":42}}`,
		`{"type":"message_stop"}`,
	)
	ctx, w := newTestContext()
	proxy := NewStreamProxy(time.Second, 0, time.Second)
	codec := inbound.NewRegistry().New(inbound.ProtocolMessages)
	result, err := proxy.forwardStream(ctx, resp, adapter.NewAnthropicAdapter(), "test", codec, true)
	if err != nil {
		t.Fatal(err)
	}
	if !result.HasUsage || result.InputTokens != 10 || result.OutputTokens != 42 {
		t.Fatalf("final usage = %+v", result)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"output_tokens":42`) || strings.Count(body, "event: message_stop\n") != 1 {
		t.Fatalf("invalid messages stream: %s", body)
	}
	if string(result.ResponseBody) != body {
		t.Fatal("captured stream differs from client output")
	}
}

func TestForwardGeminiStreamTerminalEvents(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		terminal string
	}{
		{inbound.ProtocolChat, "data: [DONE]\n"},
		{inbound.ProtocolResponses, "event: response.completed\n"},
		{inbound.ProtocolMessages, "event: message_stop\n"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			resp := streamResponse(`{"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`)
			ctx, w := newTestContext()
			proxy := NewStreamProxy(time.Second, 0, time.Second)
			result, err := proxy.forwardStream(ctx, resp, adapter.NewGeminiAdapter(), "test", inbound.NewRegistry().New(tc.protocol), false)
			if err != nil {
				t.Fatal(err)
			}
			body := w.Body.String()
			if strings.Count(body, tc.terminal) != 1 || !strings.Contains(body[:strings.Index(body, tc.terminal)], "hello") {
				t.Fatalf("%s: expected content then one terminal event, got %s", tc.protocol, body)
			}
			if result.InputTokens != 2 || result.OutputTokens != 1 {
				t.Fatalf("unexpected usage: %+v", result)
			}
		})
	}
}

// cancelOnFlush models a disconnect immediately after a client receives a usage event.
type cancelOnFlush struct {
	*closeNotifyRecorder
	cancel context.CancelFunc
}

func (r *cancelOnFlush) Flush() {
	r.closeNotifyRecorder.Flush()
	r.cancel()
}

func TestForwardStreamClientDisconnectPreservesUsage(t *testing.T) {
	ctx, recorder := newTestContext()
	reqCtx, cancel := context.WithCancel(ctx.Request.Context())
	defer cancel()
	writer := &cancelOnFlush{closeNotifyRecorder: recorder, cancel: cancel}
	ctx, _ = gin.CreateTestContext(writer)
	ctx.Request = httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/", nil)
	resp := streamResponse(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":8}}`)
	proxy := NewStreamProxy(time.Second, 0, time.Second)
	res, err := proxy.forwardStream(ctx, resp, fakeAdapter{}, "test", pingEncoder, false)
	if err != nil || !res.IsCancelled || res.CancelledBy != "client" || res.OutputTokens != 8 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
}

func TestForwardStreamUpstreamDisconnectPreservesUsage(t *testing.T) {
	first := streamResponse(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":8}}`)
	first.Body = io.NopCloser(io.MultiReader(first.Body, iotest.ErrReader(io.ErrUnexpectedEOF)))
	ctx, _ := newTestContext()
	proxy := NewStreamProxy(time.Second, 0, time.Second)
	res, err := proxy.forwardStream(ctx, first, fakeAdapter{}, "test", pingEncoder, false)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !res.IsCancelled || res.CancelledBy != "upstream" || !errors.Is(res.StreamErr, io.ErrUnexpectedEOF) || res.OutputTokens != 8 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
}

func TestStreamFailureEncodedInClientProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, failure, marker string
		newAdapter                      adapter.AdapterFactory
	}{
		{"OpenAI to Responses", inbound.ProtocolResponses, `{"error":{"code":"provider_error","message":"provider unavailable"}}`, "event: error\n", adapter.NewOpenAIAdapter},
		{"Gemini to Chat", inbound.ProtocolChat, `{"error":{"code":503,"status":"UNAVAILABLE","message":"provider unavailable"}}`, `"code":"UNAVAILABLE"`, adapter.NewGeminiAdapter},
		{"Anthropic to Gemini", inbound.ProtocolGemini, `{"type":"error","error":{"type":"api_error","message":"provider unavailable"}}`, `"status":"INTERNAL"`, adapter.NewAnthropicAdapter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, w := newTestContext()
			p := NewStreamProxy(time.Second, 0, time.Second)
			stream := streamResponse(tc.failure)
			res, err := p.forwardStream(ctx, stream, tc.newAdapter(), "m", inbound.NewRegistry().New(tc.protocol), true)
			body := w.Body.String()
			if err == nil || !res.IsCancelled || res.CancelledBy != "upstream" || !isChannelFailure(err) ||
				!strings.Contains(body, tc.marker) || strings.Count(body, "provider unavailable") != 1 || string(res.ResponseBody) != body {
				t.Fatalf("err=%v result=%+v body=%s", err, res, body)
			}
		})
	}
}
