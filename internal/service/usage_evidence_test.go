package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Xin-api/internal/adapter"
	"Xin-api/internal/inbound"
	"Xin-api/internal/model"
)

func TestNativeResponsesMeteringMatchesJSONAndTerminalEvents(t *testing.T) {
	const usage = `"usage":{"input_tokens":100,"output_tokens":8,"input_tokens_details":{"cached_tokens":4,"cache_write_tokens":22,"cache_write_tokens_details":{"ttl_30m_tokens":12,"ttl_12h_tokens":10}}}`
	for _, status := range []string{"completed", "incomplete", "failed"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", status, stream), func(t *testing.T) {
				terminal := fmt.Sprintf(`{"id":"resp123","model":"private","status":%q,"service_tier":"priority",%s,"output":[{"type":"function_call","call_id":"call123","name":"lookup","arguments":"{}"}]}`, status, usage)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					for _, key := range []string{`"model":"private"`, `"type":"function_call_output"`, `"call_id":"call0"`, `"service_tier":"auto"`, `"prompt_cache_retention":"24h"`} {
						if !strings.Contains(string(body), key) {
							t.Errorf("missing %s in %s", key, body)
						}
					}
					if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test-key" {
						t.Errorf("upstream %s auth=%s", r.URL.Path, r.Header.Get("Authorization"))
					}
					if !stream {
						io.WriteString(w, terminal)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: "+`{"type":"response.created","response":{"id":"resp123","model":"private","service_tier":"auto"}}`+"\n\n")
					fmt.Fprint(w, "data: "+`{"type":"response.function_call_arguments.delta","item_id":"item","delta":"{}"}`+"\n\n")
					fmt.Fprintf(w, "data: {\"type\":\"response.%s\",\"response\":%s}\n\n", status, terminal)
				}))
				defer server.Close()
				raw := []byte(fmt.Sprintf(`{"model":"public","input":[{"type":"function_call","call_id":"call0","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call0","output":"result"}],"stream":%t,"prompt_cache_retention":"24h","service_tier":"auto"}`, stream))
				codec := inbound.NewRegistry().New("responses")
				if _, err := codec.NormalizeRequest(raw, inbound.NormalizeOptions{}); err != nil {
					t.Fatal(err)
				}
				adpt := adapter.NewResponsesAdapter()
				req, err := adpt.(adapter.RawRequestBuilder).BuildUpstreamRequestFromRaw(raw, "private", "test-key", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.VerifiedCacheWrite30m12h = true
				ctx, writer := newTestContext()
				res, err := NewStreamProxy(time.Second, 0, time.Second).Forward(ctx, testChannel(server), req, adpt, "public", codec, true)
				if (err != nil) != (status == "failed") {
					t.Fatalf("err=%v status=%s", err, status)
				}
				if res.UsageIssue != "" || res.InputTokens != 100 || res.OutputTokens != 8 || res.CachedInputTokens != 4 || !res.HasInputTokens || !res.HasOutputTokens ||
					res.RequestedMode == nil || *res.RequestedMode != "auto" || res.ReportedMode == nil || *res.ReportedMode != "priority" ||
					tokenValue(res.CacheWriteShortTokens) != 12 || tokenValue(res.CacheWriteLongTokens) != 10 || res.CacheWriteUnclassifiedTokens == nil || *res.CacheWriteUnclassifiedTokens != 0 {
					t.Fatalf("metering: %+v", res)
				}
				out := writer.Body.String()
				if !strings.Contains(out, `"call_id":"call123"`) || strings.Contains(out, "private") || !strings.Contains(out, `"model":"public"`) {
					t.Fatalf("output=%s", out)
				}
				if stream && (!strings.Contains(out, "response.function_call_arguments.delta") || strings.Count(out, "event: response."+status+"\n") != 1 || strings.Contains(out, "event: error\n") || strings.Contains(out, "[DONE]")) {
					t.Fatalf("terminal output=%s", out)
				}
			})
		}
	}
}

func TestClaudeCumulativeCacheFieldsAndSpeed(t *testing.T) {
	ctx, _ := newTestContext()
	events := streamResponse(
		`{"type":"message_start","message":{"id":"x","usage":{"input_tokens":4,"output_tokens":1,"cache_read_input_tokens":3,"cache_creation_input_tokens":12,"cache_creation":{"ephemeral_1h_input_tokens":10},"speed":"fast","service_tier":"default"}}}`,
		`{"type":"message_delta","delta":{},"usage":{"cache_creation":{"ephemeral_5m_input_tokens":2},"output_tokens":5}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0,"cache_read_input_tokens":0,"service_tier":"priority"}}`,
		`{"type":"message_stop"}`)
	r, err := NewStreamProxy(time.Second, 0, time.Second).forwardStream(ctx, events, adapter.NewAnthropicAdapter(), "test", nil, false, adapter.MeteringOptions{})
	if err != nil || r.UsageIssue != "" || r.InputTokens != 16 || r.OutputTokens != 0 || !r.HasOutputTokens || r.CachedInputTokens != 0 || r.ReportedMode == nil || *r.ReportedMode != "fast" || tokenValue(r.CacheWriteShortTokens) != 2 || tokenValue(r.CacheWriteLongTokens) != 10 || r.CacheCreationTokens != 12 {
		t.Fatalf("err=%v result=%+v", err, r)
	}
	var absent ForwardResult
	absent.observeUsage("anthropic", []byte(`{"usage":{"input_tokens":4,"service_tier":"fast"}}`))
	absent.finishUsage("anthropic")
	if absent.ReportedMode != nil || absent.HasOutputTokens || absent.InputTokens != 4 {
		t.Fatalf("unexpected inferred speed or output: %+v", absent)
	}
}

func TestRelayCacheEvidence(t *testing.T) {
	const prefix = `{"usage":{"prompt_tokens":25,"completion_tokens":0,"prompt_tokens_details":`
	for _, tc := range []struct {
		name, details  string
		total, unknown int64
		issue          bool
	}{
		{"aliases", `{"cache_creation_tokens":12,"cache_write_tokens":12}`, 12, 12, false},
		{"partial", `{"cache_write_tokens":12,"cache_write_tokens_details":{"ttl_12h_tokens":10}}`, 12, 2, false},
		{"split_only", `{"cache_write_tokens_details":{"ttl_30m_tokens":1,"ttl_12h_tokens":2}}`, 3, 0, false},
		{"incomplete", `{"cache_write_tokens_details":{"ttl_12h_tokens":10}}`, 0, 0, true},
		{"mismatch", `{"cache_write_tokens":12,"cache_write_tokens_details":{"ttl_30m_tokens":1,"ttl_12h_tokens":2}}`, 12, 0, true},
		{"aliases_conflict", `{"cache_creation_tokens":11,"cache_write_tokens":12}`, 12, 0, true},
		{"unknown_ttl", `{"cache_write_tokens_details":{"ttl_90m_tokens":1}}`, 0, 0, true},
		{"too_many_tokens", `{"cache_write_tokens":24,"cached_tokens":2}`, 24, 0, true},
		{"negative", `{"cache_write_tokens":-1}`, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r ForwardResult
			r.UsageEvidence.VerifiedCacheWrite30m12h = true
			r.observeUsage("openai", []byte(prefix+tc.details+"}}"))
			r.finishUsage("openai")
			if (r.UsageIssue != "") != tc.issue {
				t.Fatalf("issue: %q", r.UsageIssue)
			}
			if !tc.issue && (r.CacheCreationTokens != tc.total || r.CacheWriteUnclassifiedTokens == nil || *r.CacheWriteUnclassifiedTokens != tc.unknown) {
				t.Fatalf("wrong write counts: %+v", r)
			}
			if (tc.name == "aliases" || tc.name == "partial") && r.CacheWriteShortTokens != nil {
				t.Fatalf("missing short is not zero: %+v", r)
			}
		})
	}
	var conflict ForwardResult
	for _, raw := range []string{`{"service_tier":"auto"}`, `{"service_tier":"priority"}`, `{"service_tier":null}`, `{"service_tier":"default"}`} {
		conflict.observeUsage("openai", []byte(raw))
	}
	if conflict.UsageIssue == "" || conflict.ReportedMode == nil || *conflict.ReportedMode != "priority" || conflict.UsageEvidence.ConflictingMode == nil {
		t.Fatalf("lost conflicting modes: %+v", conflict)
	}
}

func TestResponsesIncompleteStreamKeepsProvisionalCountersForReview(t *testing.T) {
	ctx, _ := newTestContext()
	resp := streamResponse(`{"type":"response.in_progress","response":{"id":"r","usage":{"input_tokens":35,"output_tokens":2}}}`)
	r, err := NewStreamProxy(time.Second, 0, time.Second).forwardStream(ctx, resp, adapter.NewResponsesAdapter(), "test", inbound.NewRegistry().New("responses"), false, adapter.MeteringOptions{})
	if err == nil || r.InputTokens != 35 || r.OutputTokens != 2 || r.UsageIssue == "" || !r.ConsumptionPossible {
		t.Fatalf("truncated stream with provisional usage: %+v, %v", r, err)
	}
}

func TestRelayCacheDurationVerification(t *testing.T) {
	for _, tc := range []struct {
		name                                  string
		verified, hasTotal, third, wantReview bool
	}{
		{"unverified_with_total", false, true, false, false},
		{"unverified_without_total", false, false, false, true},
		{"verified_with_total", true, true, false, false},
		{"verified_without_total", true, false, false, false},
		{"third_duration_with_verified_mapping", true, true, true, true},
		{"third_duration_with_unverified_mapping", false, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			total, third := "", ""
			if tc.hasTotal {
				total = `"cache_write_tokens":12,`
			}
			if tc.third {
				third = `,"ttl_2h_tokens":1`
			}
			raw := fmt.Sprintf(`{"usage":{"input_tokens":20,"output_tokens":2,"input_tokens_details":{%s"cache_write_tokens_details":{"ttl_30m_tokens":4,"ttl_12h_tokens":8%s}}}}`, total, third)
			result := ForwardResult{UsageEvidence: UsageEvidence{MeteringOptions: adapter.MeteringOptions{VerifiedCacheWrite30m12h: tc.verified}}}
			result.observeUsage("openai_responses", []byte(raw))
			result.finishUsage("openai_responses")
			if (result.UsageIssue != "") != tc.wantReview {
				t.Fatalf("review reason = %q", result.UsageIssue)
			}
			if tc.verified {
				if tokenValue(result.CacheWriteShortTokens) != 4 || tokenValue(result.CacheWriteLongTokens) != 8 {
					t.Fatalf("lost verified split: %+v", result)
				}
			} else if result.CacheWriteShortTokens != nil || result.CacheWriteLongTokens != nil || result.UsageEvidence.UnverifiedWriteDurations["ttl_12h_tokens"] != 8 ||
				(tc.hasTotal && tokenValue(result.CacheWriteUnclassifiedTokens) != 12) {
				t.Fatalf("unverified split was used or lost: %+v", result)
			}
			if tc.third && result.UsageEvidence.OtherWriteDurations["ttl_2h_tokens"] != 1 {
				t.Fatalf("lost third duration for review: %+v", result.UsageEvidence)
			}
		})
	}
}

func TestForwardedBillingModePreservesOriginalSelection(t *testing.T) {
	for _, tc := range []struct {
		protocol, body, provider, outgoing, dialect string
		wantErr                                     bool
	}{
		{"chat", `{"speed":"fast"}`, "anthropic", `{"speed":"fast"}`, "anthropic", false},
		{"messages", `{"speed":"fast"}`, "openai", `{"speed":"fast"}`, "anthropic", false},
		{"chat", `{"service_tier":"priority"}`, "anthropic", `{}`, "", true},
		{"chat", `{"speed":"fast"}`, "gemini", `{}`, "", true},
		{"responses", `{"service_tier":"priority"}`, "openai", `{"service_tier":"priority"}`, "openai", false},
		{"chat", `{"speed":"fast","service_tier":"priority"}`, "openai", `{"speed":"fast","service_tier":"priority"}`, "", true},
		{"chat", `{"service_tier":"pr\u0000iority"}`, "openai", `{"service_tier":"pr\u0000iority"}`, "", true},
	} {
		got, _, err := ForwardedBillingMode(tc.protocol, []byte(tc.body), tc.provider, []byte(tc.outgoing))
		if got != tc.dialect || (err != nil) != tc.wantErr {
			t.Errorf("%s to %s with %s: dialect=%s, err=%v", tc.protocol, tc.provider, tc.body, got, err)
		}
	}
	if LogRequestedMode("responses", []byte(`{"service_tier":"x\u0000y"}`)) != nil {
		t.Fatal("invalid selector would be written to a PostgreSQL string column")
	}
}

func TestResponsesTerminalUsageReplacesProvisionalSnapshot(t *testing.T) {
	const provisional = `{"type":"response.in_progress","response":{"service_tier":"priority","usage":{"input_tokens":35,"output_tokens":2,"input_tokens_details":{"cache_write_tokens":10}}}}`
	for _, tc := range []struct {
		name, final string
		review      bool
		wantOutput  int64
	}{
		{"missing", `{"type":"response.completed","response":{}}`, true, 0},
		{"top_level_usage", `{"type":"response.completed","usage":{"input_tokens":38,"output_tokens":10}}`, true, 0},
		{"partial", `{"type":"response.completed","response":{"usage":{"output_tokens":1}}}`, true, 1},
		{"complete", `{"type":"response.completed","response":{"usage":{"input_tokens":20,"output_tokens":7}}}`, false, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := newTestContext()
			stream := streamResponse(provisional, tc.final)
			r, err := NewStreamProxy(time.Second, 0, time.Second).forwardStream(ctx, stream, adapter.NewResponsesAdapter(), "m", inbound.NewRegistry().New("responses"), false, adapter.MeteringOptions{})
			verified := r.ReviewableUsage()
			if err != nil || (r.UsageIssue != "") != tc.review || r.CacheCreationTokens != 0 || r.ReportedMode == nil || *r.ReportedMode != "priority" ||
				r.UsageEvidence.Provisional == nil || tokenValue(r.UsageEvidence.Provisional.Input) != 35 ||
				verified.WriteTotal != nil || tokenValue(verified.Output) != tc.wantOutput || tc.review && verified.Input != nil {
				t.Fatalf("err=%v result=%+v verified=%+v", err, r, verified)
			}
		})
	}
}

func TestReviewableUsageIsolatesConflictingMetering(t *testing.T) {
	for _, tc := range []struct {
		name, raw             string
		wantInput, wantOutput bool
	}{
		{"relay_total_conflict", `{"usage":{"prompt_tokens":600,"completion_tokens":3,"cache_creation_input_tokens":500,"prompt_tokens_details":{"cache_write_tokens":5}}}`, false, true},
		{"input_smaller_than_cache", `{"usage":{"prompt_tokens":1,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":2}}}`, false, true},
		{"negative_output", `{"usage":{"prompt_tokens":6,"completion_tokens":-3}}`, true, false},
		{"malformed_output", `{"usage":{"prompt_tokens":6,"completion_tokens":"bad"}}`, true, false},
		{"malformed_input", `{"usage":{"prompt_tokens":"","completion_tokens":3}}`, false, true},
		{"multiple_malformed_counts", `{"usage":{"prompt_tokens":"","completion_tokens":"bad"}}`, false, false},
		{"malformed_envelope", `{"usage":`, false, false},
		{"bad_mode", `{"service_tier":"pr\u0000iority","usage":{"prompt_tokens":6,"completion_tokens":3}}`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r ForwardResult
			r.observeUsage("openai", []byte(tc.raw))
			r.finishUsage("openai")
			e := r.ReviewableUsage()
			if r.UsageIssue == "" || (e.Input != nil) != tc.wantInput || (e.Output != nil) != tc.wantOutput || e.WriteTotal != nil {
				t.Fatalf("frozen %+v from %+v", e, r)
			}
			if tc.name == "relay_total_conflict" && (tokenValue(r.UsageEvidence.RelayWriteTotal) != 500 || tokenValue(r.UsageEvidence.WriteTotal) != 5) {
				t.Fatalf("missing conflicting original counters %+v", r.UsageEvidence)
			}
		})
	}
	r := ForwardResult{IsStream: true, ConsumptionPossible: true}
	r.observeUsage("openai_responses", []byte(`{"type":"response.in_progress","response":{"usage":{"input_tokens":35,"output_tokens":2}}}`))
	r.finishUsage("openai_responses")
	if r.ReviewableUsage() != (model.UsageCounts{}) {
		t.Fatal("provisional usage marked final")
	}
}

func TestChatRelayReportsClaudeExecutionSpeed(t *testing.T) {
	q := "fast"
	for _, tc := range []struct {
		name          string
		planModes     []string
		request       *string
		raw, expected string
	}{
		{"claude_plan", []string{"standard", "anthropic_fast"}, nil, `{"service_tier":"priority","usage":{"speed":"fast","prompt_tokens":1,"completion_tokens":2}}`, "fast"},
		{"claude_plan_missing_speed", []string{"standard", "anthropic_fast"}, nil, `{"service_tier":"priority","usage":{"service_tier":"default","prompt_tokens":1,"completion_tokens":2}}`, ""},
		{"explicit_claude_mode", nil, &q, `{"service_tier":"priority","usage":{"speed":"fast"}}`, "fast"},
		{"unknown_relay_with_explicit_speed_report", nil, nil, `{"service_tier":"default","usage":{"speed":"fast"}}`, "fast"},
		{"gpt_plan", []string{"standard", "openai_priority"}, nil, `{"service_tier":"priority","usage":{"speed":"fast"}}`, "priority"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := model.ModelRoute{Price: &model.PriceSnapshot{}}
			for _, mode := range tc.planModes {
				route.Price.Rules = append(route.Price.Rules, model.PriceRule{ServiceMode: mode})
			}
			r := ForwardResult{UsageEvidence: UsageEvidence{MeteringOptions: RouteMetering(&route, "openai", "anthropic", tc.request)}}
			r.observeUsage("openai", []byte(tc.raw))
			r.finishUsage("openai")
			if r.UsageIssue != "" || tc.expected == "" && r.ReportedMode != nil || tc.expected != "" && (r.ReportedMode == nil || *r.ReportedMode != tc.expected) {
				t.Fatalf("expected %q, got %+v", tc.expected, r)
			}
		})
	}
}

func TestReviewableModeRequiresTrustedResponse(t *testing.T) {
	for _, tc := range []struct {
		name, provider, first, last string
		stream, done, known         bool
		want                        string
	}{
		{"no_response", "openai", "", "", false, false, false, ""},
		{"error_without_response", "openai", `{"error":{"code":"unavailable"},"usage":null}`, "", false, false, false, ""},
		{"bad_gpt_mode", "openai", `{"service_tier":123,"usage":{"prompt_tokens":2,"completion_tokens":3}}`, "", false, false, false, ""},
		{"bad_claude_mode", "anthropic", `{"type":"message","usage":{"speed":{},"input_tokens":2,"output_tokens":3}}`, "", false, false, false, ""},
		{"bad_claude_usage_envelope", "anthropic", `{"type":"message","usage":[]}`, "", false, false, false, ""},
		{"implicit_standard", "openai", `{"choices":[]}`, "", false, false, true, ""},
		{"unknown_raw", "openai", `{"choices":[],"service_tier":"new_mode"}`, "", false, false, true, "new_mode"},
		{"conflict", "openai", `{"service_tier":"priority","choices":[]}`, `{"service_tier":"flex","choices":[]}`, true, true, false, ""},
		{"invalid_envelope", "openai", `{"service_tier":"priority","choices":[]}`, `{"usage":`, true, true, false, ""},
		{"truncated_stream", "openai_responses", `{"type":"response.in_progress","response":{"service_tier":"priority"}}`, "", true, false, false, ""},
		{"stream_error_without_response", "openai_responses", `{"type":"error","code":"rate_limit"}`, "", true, true, false, ""},
		{"invalid_native_terminal", "openai_responses", `{"type":"response.completed","usage":{"input_tokens":3,"output_tokens":2}}`, "", true, true, false, ""},
		{"terminal_without_mode", "openai_responses", `{"type":"response.completed","response":{"id":"r"}}`, "", true, true, true, ""},
		{"cache_conflict_only", "anthropic", `{"type":"message","usage":{"speed":"fast","input_tokens":1,"cache_creation_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":5}}}`, "", false, false, true, "fast"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ForwardResult{StatusCode: http.StatusOK, IsStream: tc.stream, streamDone: tc.done, ConsumptionPossible: true}
			r.observeUsage(tc.provider, []byte(tc.first))
			r.observeUsage(tc.provider, []byte(tc.last))
			r.finishUsage(tc.provider)
			value, known := r.ReviewableMode()
			if known != tc.known || tc.want == "" && value != nil || tc.want != "" && (value == nil || *value != tc.want) {
				t.Fatalf("known=%t raw=%v result=%+v", known, value, r)
			}
		})
	}
}

func TestReviewRetainsPricedOutputDespiteInvalidInputFields(t *testing.T) {
	for _, tc := range []struct {
		name, provider, raw, expectedMode string
		stream                            bool
	}{
		{"chat", "openai", `{"service_tier":"priority","usage":{"prompt_tokens":"bad","completion_tokens":3}}`, "openai_priority", false},
		{"responses", "openai_responses", `{"status":"completed","service_tier":"priority","usage":{"input_tokens_details":{"cached_tokens":false},"output_tokens":3}}`, "openai_priority", false},
		{"responses_stream", "openai_responses", `{"type":"response.completed","response":{"service_tier":"priority","usage":{"input_tokens":[],"output_tokens":3}}}`, "openai_priority", true},
		{"claude", "anthropic", `{"type":"message","usage":{"cache_creation_input_tokens":"bad","output_tokens":3,"speed":"fast"}}`, "anthropic_fast", false},
		{"claude_relay", "openai", `{"service_tier":false,"usage":{"prompt_tokens_details":{"cached_tokens":"bad"},"completion_tokens":3,"speed":"fast"}}`, "anthropic_fast", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ForwardResult{StatusCode: http.StatusOK, IsStream: tc.stream, streamDone: tc.stream}
			r.observeUsage(tc.provider, []byte(tc.raw))
			r.finishUsage(tc.provider)
			raw, trusted := r.ReviewableMode()
			known := r.ReviewableUsage()
			if r.UsageIssue == "" || !trusted || raw == nil || known.Input != nil || tokenValue(known.Output) != 3 {
				t.Fatalf("mode=%v trusted=%t usage=%+v reason=%q", raw, trusted, known, r.UsageIssue)
			}
			zero, one, two, rate := model.MoneyFromFloat(0), model.MoneyFromFloat(1), model.MoneyFromFloat(2), model.MoneyFromFloat(1_000_000)
			prices := model.PriceSnapshot{Rules: []model.PriceRule{
				{ServiceMode: "standard", ModeMultiplier: one, InputPrice: &zero, OutputPrice: &rate, CachedInputPrice: &zero, CacheWriteShortPrice: &zero, CacheWriteLongPrice: &zero},
				{ServiceMode: tc.expectedMode, ModeMultiplier: two},
			}}
			snapshot, err := json.Marshal(prices)
			if err != nil {
				t.Fatal(err)
			}
			review := model.SettlementReview{Provider: r.ModeProvider, Pricing: snapshot, KnownUsage: known, KnownMode: prices.ReviewMode(r.ModeProvider, raw)}
			pending := model.BillingRecord{Currency: model.CurrencyCNY, Ratio: 1}
			billed, err := model.CalculateReviewedBill(pending, review, model.ReviewEvidence{Result: "partial_charge"})
			if err != nil || billed.SettleCost.String() != "6" || billed.BillingMode == nil || *billed.BillingMode != tc.expectedMode {
				t.Fatalf("partial charge=%+v err=%v", billed, err)
			}
			if _, err := model.CalculateReviewedBill(pending, review, model.ReviewEvidence{Result: "zero_charge"}); err == nil {
				t.Fatal("allowed zero closure with a confirmed output rate and quantity")
			}
		})
	}
}
