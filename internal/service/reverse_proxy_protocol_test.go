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
	result, err := proxy.forwardStream(ctx, resp, adapter.NewAnthropicAdapter(), "test", codec, true, adapter.MeteringOptions{})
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
			result, err := proxy.forwardStream(ctx, resp, adapter.NewGeminiAdapter(), "test", inbound.NewRegistry().New(tc.protocol), false, adapter.MeteringOptions{})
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
	res, err := proxy.forwardStream(ctx, resp, fakeAdapter{}, "test", pingEncoder, false, adapter.MeteringOptions{})
	if err != nil || !res.IsCancelled || res.CancelledBy != "client" || res.OutputTokens != 8 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
}

func TestForwardStreamUpstreamDisconnectPreservesUsage(t *testing.T) {
	first := streamResponse(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":8}}`)
	first.Body = io.NopCloser(io.MultiReader(first.Body, iotest.ErrReader(io.ErrUnexpectedEOF)))
	ctx, _ := newTestContext()
	proxy := NewStreamProxy(time.Second, 0, time.Second)
	res, err := proxy.forwardStream(ctx, first, fakeAdapter{}, "test", pingEncoder, false, adapter.MeteringOptions{})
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
			res, err := p.forwardStream(ctx, stream, tc.newAdapter(), "m", inbound.NewRegistry().New(tc.protocol), true, adapter.MeteringOptions{})
			body := w.Body.String()
			if err == nil || !res.IsCancelled || res.CancelledBy != "upstream" || !isChannelFailure(err) ||
				!strings.Contains(body, tc.marker) || strings.Count(body, "provider unavailable") != 1 || string(res.ResponseBody) != body {
				t.Fatalf("err=%v result=%+v body=%s", err, res, body)
			}
		})
	}
}

// The gateway has read the whole upstream stream while its first client write is
// blocked. Shutdown can cancel the request, or closing the socket can fail Write.
type blockedStreamWriter struct {
	*closeNotifyRecorder
	upstreamRead <-chan struct{}
	stop         func()
	failWrite    bool
	writes       int
}

func (w *blockedStreamWriter) Write(data []byte) (int, error) {
	w.writes++
	<-w.upstreamRead
	w.stop()
	if w.failWrite {
		return 0, io.ErrClosedPipe
	}
	return w.closeNotifyRecorder.Write(data)
}

type signalEOF struct{ done chan struct{} }

func (s signalEOF) Read([]byte) (int, error) {
	close(s.done)
	return 0, io.EOF
}

func TestShutdownPreservesReadAheadUsageWithBlockedClient(t *testing.T) {
	for _, tc := range []struct {
		name              string
		adapter           adapter.AdapterFactory
		events            []string
		output, reasoning int64
	}{
		{"OpenAI", adapter.NewOpenAIAdapter, []string{
			`{"choices":[{"delta":{"content":"output"}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":42}}`,
			"[DONE]",
		}, 42, 0},
		{"Gemini", adapter.NewGeminiAdapter, []string{
			`{"candidates":[{"content":{"parts":[{"text":"output"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3}}`,
			`{"usageMetadata":{"thoughtsTokenCount":90,"totalTokenCount":105}}`,
		}, 93, 90},
	} {
		for _, failWrite := range []bool{false, true} {
			name := "request cancelled"
			if failWrite {
				name = "socket closed"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				upstreamRead := make(chan struct{})
				stream := streamResponse(tc.events...)
				stream.Body = io.NopCloser(io.MultiReader(stream.Body, signalEOF{upstreamRead}))
				_, recorder := newTestContext()
				reqCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				writer := &blockedStreamWriter{closeNotifyRecorder: recorder, upstreamRead: upstreamRead, failWrite: failWrite}
				writer.stop = func() {
					if !failWrite {
						cancel()
						close(recorder.ch)
					}
				}
				ctx, _ := gin.CreateTestContext(writer)
				ctx.Request = httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/", nil)

				res, err := NewStreamProxy(time.Second, 0, 0).forwardStream(ctx, stream, tc.adapter(), "test", pingEncoder, false, adapter.MeteringOptions{})
				if err != nil || !res.IsCancelled || !res.HasUsage || res.InputTokens != 12 || res.OutputTokens != tc.output || res.ReasoningTokens != tc.reasoning || writer.writes != 1 {
					t.Fatalf("usage after shutdown = %+v, writes=%d, err=%v", res, writer.writes, err)
				}
			})
		}
	}
}

func TestGeminiUsageBeforeWithAndAfterStop(t *testing.T) {
	const usage = `"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"thoughtsTokenCount":90,"totalTokenCount":105}`
	const stop = `"candidates":[{"content":{"parts":[{"text":"answer"}]},"finishReason":"STOP"}]`
	for _, tc := range []struct {
		name   string
		events []string
	}{
		{"before", []string{"{" + usage + "}", "{" + stop + "}"}},
		{"with", []string{"{" + stop + "," + usage + "}"}},
		{"after", []string{"{" + stop + "}", "{" + usage + "}"}},
		{"stage at STOP, repeated partial trailer", []string{
			"{" + stop + `,"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"totalTokenCount":15}}`,
			`{"usageMetadata":{"thoughtsTokenCount":90,"totalTokenCount":105}}`,
			"{" + usage + "}", "[DONE]",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, w := newTestContext()
			res, err := NewStreamProxy(time.Second, 0, time.Second).forwardStream(ctx, streamResponse(tc.events...), adapter.NewGeminiAdapter(), "test", nil, false, adapter.MeteringOptions{})
			if err != nil || res.InputTokens != 12 || res.OutputTokens != 93 || res.ReasoningTokens != 90 || !res.HasUsage {
				t.Fatalf("Gemini final result=%+v, err=%v", res, err)
			}
			body := w.Body.String()
			if !strings.Contains(body, `"completion_tokens":93`) || strings.Count(body, "[DONE]") != 1 || !strings.HasSuffix(body, "data: [DONE]\n\n") {
				t.Fatalf("terminal usage not delivered before DONE: %s", body)
			}
		})
	}
}

func TestGeminiFinalUsageCanClearProvisionalDetails(t *testing.T) {
	ctx, _ := newTestContext()
	events := streamResponse(
		`{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"cachedContentTokenCount":4,"candidatesTokenCount":3,"thoughtsTokenCount":90}}`,
		`{"usageMetadata":{"cachedContentTokenCount":0,"candidatesTokenCount":5,"thoughtsTokenCount":0}}`,
	)
	res, err := NewStreamProxy(time.Second, 0, time.Second).forwardStream(ctx, events, adapter.NewGeminiAdapter(), "test", nil, false, adapter.MeteringOptions{})
	if err != nil || !res.HasUsage || res.InputTokens != 12 || res.OutputTokens != 5 || res.CachedInputTokens != 0 || res.ReasoningTokens != 0 {
		t.Fatalf("Gemini corrected result=%+v, err=%v", res, err)
	}
}

func TestGeminiStopWithNoTrailerOrEOFCompletesWithinDeadline(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	go func() {
		io.WriteString(writer, "data: "+`{"candidates":[{"content":{"parts":[{"text":"answer"}]},"finishReason":"STOP"}]}`+"\n\n")
	}()
	// A proxy that leaves SSE open after STOP must not hang clients even with the
	// general stream idle watchdog disabled.
	timeout := 75 * time.Millisecond
	ctx, w := newTestContext()
	deadline, cancel := context.WithTimeout(ctx.Request.Context(), 2*time.Second)
	defer cancel()
	ctx.Request = ctx.Request.WithContext(deadline)
	res, err := NewStreamProxy(timeout, 0, 0).forwardStream(ctx, &http.Response{Body: reader}, adapter.NewGeminiAdapter(), "test", nil, false, adapter.MeteringOptions{})
	if err != nil || res.IsCancelled || res.FinishReason != "stop" || strings.Count(w.Body.String(), "[DONE]") != 1 {
		t.Fatalf("Gemini STOP did not complete: result=%+v body=%s err=%v", res, w.Body, err)
	}
}
