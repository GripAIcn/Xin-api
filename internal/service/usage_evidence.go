package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"

	"Xin-api/internal/adapter"
	"Xin-api/internal/model"
)

// UsageEvidence retains upstream counters before pricing. Pointers distinguish a
// missing field from an explicit zero, including corrections in a later SSE event.
type UsageEvidence struct {
	adapter.MeteringOptions
	Provisional              *UsageEvidence   `json:"provisional,omitempty"`
	RelayWriteTotal          *int64           `json:"relay_write_total,omitempty"`
	UnverifiedWriteDurations map[string]int64 `json:"unverified_write_durations,omitempty"`
	Input                    *int64           `json:"input,omitempty"`
	Output                   *int64           `json:"output,omitempty"`
	Cached                   *int64           `json:"cached,omitempty"`
	WriteTotal               *int64           `json:"write_total,omitempty"`
	WriteTotalAlias          *int64           `json:"write_total_alias,omitempty"`
	Short                    *int64           `json:"short,omitempty"`
	Long                     *int64           `json:"long,omitempty"`
	Reasoning                *int64           `json:"reasoning,omitempty"`
	ReportedMode             *string          `json:"reported_mode,omitempty"`
	ConflictingMode          *string          `json:"conflicting_mode,omitempty"`
	OtherWriteDurations      map[string]int64 `json:"other_write_durations,omitempty"`
	UpstreamProtocol         string           `json:"upstream_protocol,omitempty"`
	InvalidField             string           `json:"invalid_field,omitempty"`
	InvalidValueType         string           `json:"invalid_value_type,omitempty"`
}

// A Chat-compatible relay may serve either GPT or Claude. An explicit selector
// or a plan with only one family of nonstandard modes identifies its dialect.
func RouteMetering(route *model.ModelRoute, provider, requestedDialect string, requested *string) adapter.MeteringOptions {
	options := adapter.MeteringOptions{VerifiedCacheWrite30m12h: slices.Contains(route.Capabilities, model.CapabilityCacheWrite30m12h)}
	if provider != "openai" && provider != "deepseek" {
		return options
	}
	if requested != nil {
		options.ModeProtocol = requestedDialect
		return options
	}
	if route.Price != nil {
		for _, rule := range route.Price.Rules {
			if rule.ServiceMode == "standard" {
				continue
			}
			dialect := "openai"
			if rule.ServiceMode == "anthropic_fast" {
				dialect = "anthropic"
			}
			if options.ModeProtocol != "" && options.ModeProtocol != dialect {
				options.ModeProtocol = ""
				break
			}
			options.ModeProtocol = dialect
		}
	}
	return options
}

type tokenDetails struct {
	Cached       *int64                     `json:"cached_tokens"`
	Write        *int64                     `json:"cache_write_tokens"`
	Creation     *int64                     `json:"cache_creation_tokens"`
	WriteDetails map[string]json.RawMessage `json:"cache_write_tokens_details"`
}

// Presence is sufficient for recognizing response envelopes; avoid copying
// potentially large choices or candidates solely to examine mode metadata.
type jsonPresence bool

func (p *jsonPresence) UnmarshalJSON(value []byte) error {
	*p = jsonPresence(!bytes.Equal(value, []byte("null")))
	return nil
}

type upstreamUsage struct {
	upstreamInput
	upstreamOutput
	Speed json.RawMessage `json:"speed"`
}
type upstreamInput struct {
	Input          *int64                     `json:"input_tokens"`
	Prompt         *int64                     `json:"prompt_tokens"`
	InputDetails   tokenDetails               `json:"input_tokens_details"`
	PromptDetails  tokenDetails               `json:"prompt_tokens_details"`
	CacheRead      *int64                     `json:"cache_read_input_tokens"`
	CacheCreation  *int64                     `json:"cache_creation_input_tokens"`
	CacheBreakdown map[string]json.RawMessage `json:"cache_creation"`
}
type upstreamOutput struct {
	Output            *int64 `json:"output_tokens"`
	Completion        *int64 `json:"completion_tokens"`
	CompletionDetails struct {
		Reasoning *int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	OutputDetails struct {
		Reasoning *int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

type modeSelector struct {
	Tier  *string `json:"service_tier"`
	Speed *string `json:"speed"`
}

func (m modeSelector) choice(protocol string) (string, *string) {
	switch protocol {
	case "anthropic", "messages":
		return "anthropic", m.Speed
	case "chat", "openai", "deepseek":
		if m.Speed != nil && m.Tier == nil {
			return "anthropic", m.Speed
		}
		return "openai", m.Tier
	case "responses", "openai_responses":
		return "openai", m.Tier
	default:
		return protocol, nil
	}
}

// ForwardedBillingMode validates the original intent after a possible protocol
// conversion. Never send a cheaper default request in place of a selected mode.
func ForwardedBillingMode(protocol string, original []byte, provider string, outgoing []byte) (string, *string, error) {
	var before, after modeSelector
	if err := json.Unmarshal(original, &before); err != nil {
		return "", nil, err
	}
	if err := json.Unmarshal(outgoing, &after); err != nil {
		return "", nil, err
	}
	if protocol == "chat" && before.Speed != nil && before.Tier != nil {
		return "", nil, errors.New("request contains both a Claude speed and an OpenAI service tier")
	}
	wantDialect, want := before.choice(protocol)
	dialect, mode := after.choice(provider)
	if invalidModeValue(want) || invalidModeValue(mode) {
		return "", nil, errors.New("invalid requested service mode")
	}
	if want != nil && strings.TrimSpace(*want) != "" && (wantDialect != dialect || mode == nil || *mode != *want) {
		return "", nil, errors.New("upstream protocol cannot forward the requested service mode")
	}
	return dialect, mode, nil
}

// LogRequestedMode returns the original selector even when preflight rejected
// the route. Invalid values which cannot fit the log column remain absent.
func LogRequestedMode(protocol string, body []byte) *string {
	var request modeSelector
	if json.Unmarshal(body, &request) != nil {
		return nil
	}
	_, value := request.choice(protocol)
	if invalidModeValue(value) {
		return nil
	}
	return value
}

func invalidModeValue(value *string) bool {
	return value != nil && (len(*value) > 64 || strings.ContainsRune(*value, 0))
}

func (r *ForwardResult) captureRequestedMode(provider string, body []byte) {
	var selector modeSelector
	if json.Unmarshal(body, &selector) != nil {
		return
	}
	dialect, requested := selector.choice(provider)
	if !invalidModeValue(requested) {
		r.RequestedMode = requested
	}
	if r.ModeProvider == "" {
		r.ModeProvider = dialect
	}
}

func (r *ForwardResult) observeUsage(provider string, payload []byte) {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || payload[0] != '{' {
		return
	}
	var envelope struct {
		Type     string          `json:"type"`
		Status   string          `json:"status"`
		Usage    json.RawMessage `json:"usage"`
		Tier     json.RawMessage `json:"service_tier"`
		Response json.RawMessage `json:"response"`
		Message  struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		Gemini     json.RawMessage `json:"usageMetadata"`
		Choices    jsonPresence    `json:"choices"`
		Candidates jsonPresence    `json:"candidates"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		r.UsageIssue = "invalid upstream metering envelope"
		r.invalidModeEnvelope = true
		r.untrustedInput, r.untrustedOutput = true, true
		return
	}
	if provider == "openai_responses" && r.StatusCode == http.StatusOK && !r.IsStream && envelope.Status != "" && envelope.Status != "completed" && envelope.Status != "incomplete" && envelope.Status != "failed" {
		r.UsageIssue = "nonterminal Responses status"
		r.invalidModeEnvelope = true
		r.untrustedInput, r.untrustedOutput = true, true
	}
	if provider == "openai_responses" && r.IsStream {
		// Native SSE carries execution metadata inside event.response.
		envelope.Usage, envelope.Tier = nil, nil
	}
	if provider == "openai_responses" && len(envelope.Response) > 0 && !bytes.Equal(envelope.Response, []byte("null")) {
		var resp struct {
			Usage json.RawMessage `json:"usage"`
			Tier  json.RawMessage `json:"service_tier"`
		}
		if err := json.Unmarshal(envelope.Response, &resp); err != nil {
			r.UsageIssue = "invalid Responses metering"
			r.invalidModeEnvelope = true
			r.untrustedInput, r.untrustedOutput = true, true
			return
		}
		envelope.Usage, envelope.Tier = resp.Usage, resp.Tier
	}
	if provider == "anthropic" && envelope.Type == "message_start" {
		envelope.Usage = envelope.Message.Usage
	}
	if r.IsStream && provider == "openai_responses" {
		completeResponse := envelope.Type == "response.completed" || envelope.Type == "response.failed" || envelope.Type == "response.incomplete"
		response := bytes.TrimSpace(envelope.Response)
		if completeResponse && len(response) > 0 && response[0] == '{' {
			r.sawModeEnvelope = true
		}
	} else if len(envelope.Usage) > 0 && !bytes.Equal(envelope.Usage, []byte("null")) ||
		len(envelope.Gemini) > 0 && !bytes.Equal(envelope.Gemini, []byte("null")) || bool(envelope.Choices) || bool(envelope.Candidates) ||
		provider == "anthropic" && (envelope.Type == "message" || envelope.Type == "message_stop") ||
		provider == "openai_responses" && (envelope.Status == "completed" || envelope.Status == "failed" || envelope.Status == "incomplete") {
		r.sawModeEnvelope = true
	}
	responsesTerminal := provider == "openai_responses" && r.IsStream &&
		(envelope.Type == "response.completed" || envelope.Type == "response.failed" || envelope.Type == "response.incomplete" || envelope.Type == "error")
	if responsesTerminal {
		// Unlike Claude's cumulative events, Responses terminal usage is a
		// self-contained snapshot. Earlier counts are evidence, never a fallback.
		previous := r.UsageEvidence
		r.UsageEvidence = UsageEvidence{MeteringOptions: previous.MeteringOptions, ReportedMode: previous.ReportedMode, ConflictingMode: previous.ConflictingMode}
		if previous.Input != nil || previous.Output != nil || previous.Cached != nil || previous.WriteTotal != nil || previous.Short != nil || previous.Long != nil {
			r.UsageEvidence.Provisional = &previous
		}
	}
	if provider == "openai_responses" {
		r.mergeMode(provider, envelope.Tier)
	}
	u := &r.UsageEvidence
	u.UpstreamProtocol = provider
	if provider == "gemini" {
		var usage struct {
			Input     *int64 `json:"promptTokenCount"`
			Output    *int64 `json:"candidatesTokenCount"`
			Reasoning *int64 `json:"thoughtsTokenCount"`
			Cached    *int64 `json:"cachedContentTokenCount"`
		}
		if len(envelope.Gemini) == 0 {
			return
		}
		if json.Unmarshal(envelope.Gemini, &usage) != nil {
			r.UsageIssue = "invalid Gemini counters"
			r.invalidModeEnvelope = true
			r.untrustedInput, r.untrustedOutput = true, true
			return
		}
		setCounter(&u.Input, usage.Input)
		setCounter(&u.Output, usage.Output)
		setCounter(&u.Reasoning, usage.Reasoning)
		setCounter(&u.Cached, usage.Cached)
		return
	}
	if len(envelope.Usage) == 0 || bytes.Equal(envelope.Usage, []byte("null")) {
		if responsesTerminal {
			r.UsageIssue = "missing Responses terminal usage"
		}
		if provider != "openai_responses" && provider != "anthropic" && provider != "gemini" && u.ModeProtocol != "anthropic" && r.ModeProvider != "anthropic" {
			r.mergeMode(provider, envelope.Tier)
		}
		return
	}
	var item upstreamUsage
	if err := json.Unmarshal(envelope.Usage, &item); err != nil {
		r.UsageIssue = "invalid upstream counters"
		if envelope.Usage[0] != '{' {
			r.invalidModeEnvelope = true
		}
		// Unmarshal reports only the first type error. Check each independent
		// group before retaining its counters for a later partial closure.
		if json.Unmarshal(envelope.Usage, &upstreamInput{}) != nil {
			r.untrustedInput = true
		}
		if json.Unmarshal(envelope.Usage, &upstreamOutput{}) != nil {
			r.untrustedOutput = true
		}
		var fieldErr *json.UnmarshalTypeError
		if errors.As(err, &fieldErr) {
			u.InvalidField, u.InvalidValueType = fieldErr.Field, fieldErr.Value
		}
		// encoding/json fills the remaining valid fields independently. The
		// issue keeps this request pending for review and prevents using it for billing.
	}
	switch provider {
	case "anthropic":
		r.mergeMode("anthropic", item.Speed)
		setCounter(&u.Input, item.Input)
		setCounter(&u.Output, item.Output)
		setCounter(&u.Cached, item.CacheRead)
		setCounter(&u.WriteTotal, item.CacheCreation)
		r.mergeWriteDetails(item.CacheBreakdown, "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", true)
	case "openai_responses":
		setCounter(&u.Input, item.Input)
		setCounter(&u.Output, item.Output)
		setCounter(&u.Reasoning, item.OutputDetails.Reasoning)
		r.mergeTokenDetails(item.InputDetails)
		if responsesTerminal && (item.Input == nil || item.Output == nil) {
			r.UsageIssue = "missing Responses terminal input or output usage"
		}
	default:
		hasSpeed := len(item.Speed) > 0 && !bytes.Equal(item.Speed, []byte("null"))
		if u.ModeProtocol == "anthropic" || (u.ModeProtocol == "" && (hasSpeed || r.ModeProvider == "anthropic")) {
			r.mergeMode("anthropic", item.Speed)
			if r.ModeProvider == "" {
				r.ModeProvider = "anthropic"
			}
		} else {
			r.mergeMode(provider, envelope.Tier)
		}
		if item.CacheCreation != nil {
			setCounter(&u.RelayWriteTotal, item.CacheCreation)
			for _, alias := range []*int64{item.PromptDetails.Write, item.PromptDetails.Creation} {
				if alias != nil && *alias != *item.CacheCreation {
					r.inputIssue("conflicting cache write totals")
				}
			}
			if item.PromptDetails.Write == nil {
				item.PromptDetails.Write = item.CacheCreation
			}
		}
		setCounter(&u.Input, item.Prompt)
		setCounter(&u.Output, item.Completion)
		setCounter(&u.Reasoning, item.CompletionDetails.Reasoning)
		r.mergeTokenDetails(item.PromptDetails)
		r.mergeWriteDetails(item.CacheBreakdown, "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", true)
	}
}

func (r *ForwardResult) mergeTokenDetails(details tokenDetails) {
	u := &r.UsageEvidence
	setCounter(&u.Cached, details.Cached)
	// These two keys are aliases in one snapshot, not independent counters.
	if details.Write != nil || details.Creation != nil {
		u.WriteTotal, u.WriteTotalAlias = details.Write, details.Creation
		if u.WriteTotal == nil {
			u.WriteTotal, u.WriteTotalAlias = u.WriteTotalAlias, nil
		}
		if u.WriteTotalAlias != nil && *u.WriteTotalAlias != *u.WriteTotal {
			r.inputIssue("conflicting cache write totals")
		}
	}
	r.mergeWriteDetails(details.WriteDetails, "ttl_30m_tokens", "ttl_12h_tokens", r.UsageEvidence.VerifiedCacheWrite30m12h)
}

func (r *ForwardResult) mergeWriteDetails(details map[string]json.RawMessage, shortName, longName string, verified bool) {
	for key, raw := range details {
		if bytes.Equal(raw, []byte("null")) {
			continue
		}
		var n int64
		if err := json.Unmarshal(raw, &n); err != nil {
			r.inputIssue("invalid cache write detail")
			continue
		}
		if !verified && (key == shortName || key == longName) {
			if r.UsageEvidence.UnverifiedWriteDurations == nil {
				r.UsageEvidence.UnverifiedWriteDurations = make(map[string]int64)
			}
			r.UsageEvidence.UnverifiedWriteDurations[key] = n
			if n < 0 {
				r.inputIssue("negative cache write detail")
			}
			continue
		}
		switch key {
		case shortName:
			r.UsageEvidence.Short = &n
		case longName:
			r.UsageEvidence.Long = &n
		default:
			if r.UsageEvidence.OtherWriteDurations == nil {
				r.UsageEvidence.OtherWriteDurations = make(map[string]int64)
			}
			r.UsageEvidence.OtherWriteDurations[strings.ReplaceAll(key, "\x00", `\u0000`)] = n
			r.inputIssue("unsupported cache write duration")
		}
	}
}

func (r *ForwardResult) mergeMode(provider string, raw json.RawMessage) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return
	}
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil {
		r.invalidModeEnvelope = true
		r.UsageIssue = "invalid upstream execution mode"
		return
	}
	value := &mode
	if invalidModeValue(value) {
		// Keep malformed evidence JSONB-compatible even when a relay sent NUL.
		safe := strings.ReplaceAll(*value, "\x00", `\u0000`)
		r.UsageEvidence.ConflictingMode = &safe
		r.UsageIssue = "invalid upstream execution mode"
		return
	}
	if strings.TrimSpace(*value) == "" {
		return
	}
	allowAuto := provider != "anthropic"
	if r.ModeProvider != "" && r.ModeProvider != provider {
		r.UsageIssue = "conflicting upstream mode protocols"
		r.UsageEvidence.ConflictingMode = value
		return
	}
	r.ModeProvider = provider
	old := r.UsageEvidence.ReportedMode
	if allowAuto && *value == "auto" && old != nil {
		return
	}
	if old != nil && *old != *value && !(allowAuto && *old == "auto") {
		r.UsageEvidence.ConflictingMode = value
		r.UsageIssue = "conflicting upstream execution modes"
		return
	}
	r.UsageEvidence.ReportedMode = value
	r.ReportedMode = value
}

func setCounter(dst **int64, value *int64) {
	if value != nil {
		*dst = value
	}
}
func tokenValue(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

func (r *ForwardResult) finishUsage(provider string) {
	u := r.UsageEvidence
	r.HasInputTokens, r.HasOutputTokens = u.Input != nil, u.Output != nil
	r.InputTokens, r.OutputTokens = tokenValue(u.Input), tokenValue(u.Output)
	r.CachedInputTokens, r.ReasoningTokens = tokenValue(u.Cached), tokenValue(u.Reasoning)
	r.finishInput(provider)
	if r.OutputTokens < 0 || r.ReasoningTokens < 0 {
		r.UsageIssue = "negative upstream output count"
		r.untrustedOutput = true
	} else if provider == "gemini" {
		if r.OutputTokens > math.MaxInt64-r.ReasoningTokens {
			r.UsageIssue = "output token overflow"
			r.untrustedOutput = true
		} else {
			r.OutputTokens += r.ReasoningTokens
		}
	}
	r.HasUsage = r.HasInputTokens && r.InputTokens > 0
	if provider == "openai_responses" && r.IsStream && !r.streamDone && r.ConsumptionPossible && r.UsageIssue == "" {
		r.UsageIssue = "missing Responses terminal event"
	}
}

func (r *ForwardResult) inputIssue(reason string) {
	r.untrustedInput = true
	r.UsageIssue = reason
}

func (r *ForwardResult) finishInput(provider string) {
	u := r.UsageEvidence
	r.CacheCreationTokens = 0
	r.CacheWriteShortTokens, r.CacheWriteLongTokens = u.Short, u.Long
	for _, n := range []*int64{u.Input, u.Cached, u.Short, u.Long, u.WriteTotal, u.WriteTotalAlias, u.RelayWriteTotal} {
		if n != nil && *n < 0 {
			r.inputIssue("negative upstream token count")
			return
		}
	}
	if len(u.UnverifiedWriteDurations) > 0 && u.WriteTotal == nil {
		r.inputIssue("unverified cache write duration mapping without a confirmed total")
	}
	short, long := tokenValue(u.Short), tokenValue(u.Long)
	if short > math.MaxInt64-long {
		r.inputIssue("cache write token overflow")
		return
	}
	known := short + long
	both := u.Short != nil && u.Long != nil
	switch {
	case u.WriteTotal != nil:
		r.CacheCreationTokens = *u.WriteTotal
		remaining := *u.WriteTotal - known
		if remaining < 0 || both && remaining != 0 {
			r.inputIssue("cache write total disagrees with duration details")
		} else {
			r.CacheWriteUnclassifiedTokens = &remaining
		}
	case both:
		r.CacheCreationTokens = known
		zero := int64(0)
		r.CacheWriteUnclassifiedTokens = &zero
	case u.Short != nil || u.Long != nil:
		r.inputIssue("incomplete cache write duration breakdown")
	}
	if r.CachedInputTokens > math.MaxInt64-r.CacheCreationTokens {
		r.inputIssue("cache token overflow")
		return
	}
	cached := r.CachedInputTokens + r.CacheCreationTokens
	if provider == "anthropic" && u.Input != nil {
		if r.InputTokens > math.MaxInt64-cached {
			r.inputIssue("input token overflow")
			return
		}
		r.InputTokens += cached
	}
	if r.HasInputTokens && r.InputTokens < cached {
		r.inputIssue("input total smaller than cache reads and writes")
	}

}

// ReviewableUsage freezes only independent, final quantities. Raw and provisional
// counters remain in UsageEvidence for investigating the discrepancy.
func (r *ForwardResult) ReviewableUsage() model.UsageCounts {
	var counts model.UsageCounts
	if r == nil || r.IsStream && !r.streamDone {
		return counts
	}
	if !r.untrustedInput {
		if r.HasInputTokens {
			counts.Input = &r.InputTokens
		}
		counts.Cached = r.UsageEvidence.Cached
		counts.Short, counts.Long, counts.Unclassified = r.CacheWriteShortTokens, r.CacheWriteLongTokens, r.CacheWriteUnclassifiedTokens
		counts.WriteTotal = r.UsageEvidence.WriteTotal
	}
	if !r.untrustedOutput && r.HasOutputTokens {
		counts.Output = &r.OutputTokens
	}
	return counts
}

// ReviewableMode distinguishes a confirmed absent selector (standard price)
// from a response whose actual execution mode is still unknown.
func (r *ForwardResult) ReviewableMode() (raw *string, settled bool) {
	if r == nil || !r.sawModeEnvelope || r.invalidModeEnvelope || r.UsageEvidence.ConflictingMode != nil ||
		r.StatusCode != http.StatusOK || r.IsStream && !r.streamDone {
		return nil, false
	}
	return r.ReportedMode, true
}
