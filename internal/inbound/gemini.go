package inbound

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"Xin-api/pkg/jsonx"
	"Xin-api/pkg/response"
)

// geminiCodec Google Gemini generateContent 入站协议 ⇄ OpenAI Chat
type geminiCodec struct{}

func (c *geminiCodec) Name() string { return ProtocolGemini }

// Gemini 同协议响应保留原始 parts（含 thought、thoughtSignature 和排列顺序）。
func (c *geminiCodec) EncodeNativeResponse(body []byte, externalModel string, stream bool) ([]byte, error) {
	if stream {
		body = extractSSEPayload(body)
		if len(body) == 0 || string(body) == "[DONE]" {
			return nil, nil
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("gemini: expected an upstream response object")
	}
	if _, present := fields["modelVersion"]; present || !stream {
		fields["modelVersion"], _ = json.Marshal(externalModel)
	}
	data, err := json.Marshal(fields)
	if err != nil || !stream {
		return data, err
	}
	return sseEvent("", data), nil
}

type geminiGenerationConfig struct {
	MaxOutputTokens *int                       `json:"maxOutputTokens"`
	Temperature     *float64                   `json:"temperature"`
	TopP            *float64                   `json:"topP"`
	ThinkingConfig  map[string]json.RawMessage `json:"thinkingConfig"`
}

// ProtoJSON 也允许 proto 中的原始字段名；同一字段出现两种拼法时拒绝歧义。
func normalizeGeminiKeys(fields map[string]json.RawMessage, aliases map[string]string) error {
	for alias, canonical := range aliases {
		if value, found := fields[alias]; found {
			if _, duplicate := fields[canonical]; duplicate {
				return fmt.Errorf("gemini: both %s and %s were supplied", canonical, alias)
			}
			fields[canonical] = value
			delete(fields, alias)
		}
	}
	return nil
}

// NormalizeRequest Gemini generateContent 请求 → 规范 OpenAI Chat 请求
// 模型名来自 URL 路径；contents/systemInstruction → messages；generationConfig → 采样参数
func (c *geminiCodec) NormalizeRequest(body []byte, opts NormalizeOptions) ([]byte, error) {
	if opts.PathModel == "" {
		return nil, fmt.Errorf("gemini: model field is required in path")
	}
	var req struct {
		Contents          []geminiContent            `json:"contents"`
		SystemInstruction *geminiContent             `json:"systemInstruction"`
		GenerationConfig  map[string]json.RawMessage `json:"generationConfig"`
		ProtoConfig       map[string]json.RawMessage `json:"generation_config"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, fmt.Errorf("gemini: parse request body failed: %w", err)
		}
	}
	var cfg geminiGenerationConfig
	if req.ProtoConfig != nil {
		if req.GenerationConfig != nil {
			return nil, fmt.Errorf("gemini: both generationConfig and generation_config were supplied")
		}
		req.GenerationConfig = req.ProtoConfig
	}
	if req.GenerationConfig != nil {
		if err := normalizeGeminiKeys(req.GenerationConfig, map[string]string{
			"max_output_tokens": "maxOutputTokens", "top_p": "topP", "thinking_config": "thinkingConfig",
		}); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(req.GenerationConfig)
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &cfg); err != nil {
			return nil, err
		}
		if err = normalizeGeminiKeys(cfg.ThinkingConfig, map[string]string{
			"thinking_budget": "thinkingBudget", "include_thoughts": "includeThoughts", "thinking_level": "thinkingLevel",
		}); err != nil {
			return nil, err
		}
	}

	messages := make([]map[string]any, 0, len(req.Contents)+1)
	if req.SystemInstruction != nil {
		if text := req.SystemInstruction.text(); text != "" {
			messages = append(messages, map[string]any{"role": "system", "content": text})
		}
	}
	for _, ct := range req.Contents {
		role := "user"
		if ct.Role == "model" {
			role = "assistant"
		}
		messages = append(messages, map[string]any{"role": role, "content": ct.chatContent()})
	}

	out := map[string]any{
		"model":    opts.PathModel,
		"messages": messages,
		"stream":   opts.Stream,
	}
	if cfg.MaxOutputTokens != nil {
		out["max_tokens"] = *cfg.MaxOutputTokens
	}
	if cfg.Temperature != nil {
		out["temperature"] = *cfg.Temperature
	}
	if cfg.TopP != nil {
		out["top_p"] = *cfg.TopP
	}
	// Preserve provider-specific limits (including an explicit zero) for Gemini routing.
	if cfg.ThinkingConfig != nil {
		out["generationConfig"] = map[string]any{"thinkingConfig": cfg.ThinkingConfig}
	}
	return jsonx.Marshal(out)
}

// EncodeResponse OpenAI Chat 非流式响应 → Gemini generateContent 响应
func (c *geminiCodec) EncodeResponse(openAIResponse []byte) ([]byte, error) {
	var cc chatCompletion
	if err := json.Unmarshal(openAIResponse, &cc); err != nil {
		return openAIResponse, nil
	}
	text := ""
	finishReason := "STOP"
	if len(cc.Choices) > 0 {
		text = cc.Choices[0].Message.Content
		if cc.Choices[0].FinishReason != nil && *cc.Choices[0].FinishReason != "" {
			finishReason = mapFinishReasonToGemini(*cc.Choices[0].FinishReason)
		}
	}
	out := map[string]any{
		"candidates": []map[string]any{{
			"content":      map[string]any{"role": "model", "parts": []map[string]any{{"text": text}}},
			"finishReason": finishReason,
		}},
	}
	if cc.Usage != nil {
		out["usageMetadata"] = geminiUsage(cc.Usage)
	}
	if cc.Model != "" {
		out["modelVersion"] = cc.Model
	}
	return jsonx.Marshal(out)
}

// EncodeStreamChunk OpenAI SSE chunk → Gemini alt=sse 事件块
func (c *geminiCodec) EncodeStreamChunk(chunk []byte) ([]byte, error) {
	payload := extractSSEPayload(chunk)
	if len(payload) == 0 || string(payload) == "[DONE]" {
		return nil, nil
	}
	var ch chatChunk
	if err := json.Unmarshal(payload, &ch); err != nil {
		return nil, nil
	}

	out := map[string]any{}
	if len(ch.Choices) > 0 {
		text := ch.Choices[0].Delta.Content
		fr := ch.Choices[0].FinishReason
		if text != "" || (fr != nil && *fr != "") {
			candidate := map[string]any{
				"content": map[string]any{"role": "model", "parts": []map[string]any{{"text": text}}},
			}
			if fr != nil && *fr != "" {
				candidate["finishReason"] = mapFinishReasonToGemini(*fr)
			}
			out["candidates"] = []map[string]any{candidate}
		}
	}
	if ch.Usage != nil {
		out["usageMetadata"] = geminiUsage(ch.Usage)
	}
	if len(out) == 0 {
		return nil, nil
	}
	data, err := jsonx.Marshal(out)
	if err != nil {
		return nil, nil
	}
	return sseEvent("", data), nil
}

// LocalError Gemini 原生错误体 {"error":{"code","message","status"}}
func (c *geminiCodec) LocalError(bizCode int) (int, []byte) {
	status := response.MapToHTTPStatus(bizCode)
	return status, geminiErrorBody(status, response.Msg(bizCode))
}

// UpstreamError 上游非 200 → Gemini 原生错误体（保留上游 message）
func (c *geminiCodec) UpstreamError(upstreamStatus int, upstreamBody []byte) (int, []byte) {
	status := upstreamStatus
	if status < http.StatusBadRequest {
		status = http.StatusBadGateway
	}
	msg := extractErrorMessage(upstreamBody)
	if msg == "" {
		msg = http.StatusText(status)
	}
	return status, geminiErrorBody(status, msg)
}

// KeepaliveEvent 空闲保活：SSE 注释行，Gemini SSE 客户端直接忽略
func (c *geminiCodec) KeepaliveEvent() []byte {
	return []byte(": ping\n\n")
}

func (c *geminiCodec) EncodeStreamError(status int, _ string, message string) []byte {
	return sseEvent("", geminiErrorBody(status, message))
}

// geminiContent Gemini contents 单条消息
type geminiContent struct {
	Role  string       `json:"role"`
	Parts []geminiPart `json:"parts"`
}

// geminiPart Gemini contents part（文本 / 内联图片 / 文件图片）
type geminiPart struct {
	Text       string            `json:"text"`
	InlineData *geminiInlineData `json:"inlineData"`
	FileData   *geminiFileData   `json:"fileData"`
}

// geminiInlineData Gemini inlineData（base64 内联资源）
type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// geminiFileData Gemini fileData（远端文件引用）
type geminiFileData struct {
	MimeType string `json:"mimeType"`
	FileURI  string `json:"fileUri"`
}

// text 拼接该消息所有 part 的文本
func (c geminiContent) text() string {
	var b strings.Builder
	for _, p := range c.Parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// chatContent 拼接文本；含图片 part 时返回 OpenAI content part 数组
// inlineData → data URI；fileData → 原始 fileUri
func (c geminiContent) chatContent() any {
	hasImage := false
	for _, p := range c.Parts {
		if (p.InlineData != nil && p.InlineData.Data != "") || (p.FileData != nil && p.FileData.FileURI != "") {
			hasImage = true
			break
		}
	}
	if !hasImage {
		return c.text()
	}
	out := make([]map[string]any, 0, len(c.Parts))
	for _, p := range c.Parts {
		if p.Text != "" {
			out = append(out, map[string]any{"type": "text", "text": p.Text})
		}
		switch {
		case p.InlineData != nil && p.InlineData.Data != "":
			out = append(out, map[string]any{
				"type": "image_url",
				"image_url": map[string]any{
					"url": "data:" + p.InlineData.MimeType + ";base64," + p.InlineData.Data,
				},
			})
		case p.FileData != nil && p.FileData.FileURI != "":
			out = append(out, map[string]any{
				"type":      "image_url",
				"image_url": map[string]any{"url": p.FileData.FileURI},
			})
		}
	}
	return out
}

// geminiUsage OpenAI usage → Gemini usageMetadata
func geminiUsage(u *chatUsage) map[string]any {
	usage := map[string]any{
		"promptTokenCount":     u.PromptTokens,
		"candidatesTokenCount": u.CompletionTokens,
		"totalTokenCount":      u.TotalTokens,
	}
	if details := u.CompletionTokensDetails; details != nil && details.ReasoningTokens > 0 {
		usage["thoughtsTokenCount"] = details.ReasoningTokens
		usage["candidatesTokenCount"] = max(0, u.CompletionTokens-details.ReasoningTokens)
	}
	return usage
}

// geminiErrorBody 组装 Gemini 原生错误体
func geminiErrorBody(status int, message string) []byte {
	body := map[string]any{
		"error": map[string]any{
			"code":    status,
			"message": message,
			"status":  geminiErrorStatus(status),
		},
	}
	data, err := jsonx.Marshal(body)
	if err != nil {
		return []byte(`{"error":{"code":500,"message":"gateway error","status":"INTERNAL"}}`)
	}
	return data
}

// geminiErrorStatus HTTP 状态码 → Gemini 的 status 枚举
func geminiErrorStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		return "INTERNAL"
	}
}

// mapFinishReasonToGemini OpenAI finish_reason → Gemini finishReason
func mapFinishReasonToGemini(reason string) string {
	switch reason {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	default:
		return "STOP"
	}
}
