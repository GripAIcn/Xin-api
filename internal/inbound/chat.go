package inbound

import (
	"bytes"
	"encoding/json"

	"Xin-api/pkg/jsonx"
)

type chatCodec struct {
	includeUsage bool
}

func (c *chatCodec) Name() string { return ProtocolChat }

func (c *chatCodec) NormalizeRequest(body []byte, _ NormalizeOptions) ([]byte, error) {
	var req struct {
		StreamOptions struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	c.includeUsage = req.StreamOptions.IncludeUsage
	return body, nil
}

func (c *chatCodec) EncodeResponse(openAIResponse []byte) ([]byte, error) {
	return openAIResponse, nil
}

func (c *chatCodec) EncodeStreamChunk(chunk []byte) ([]byte, error) {
	// 代理已采集上游 usage。只在客户端要求时向其发送该字段及独立用量块。
	if c.includeUsage || !bytes.Contains(chunk, []byte(`"usage"`)) {
		return chunk, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(extractSSEPayload(chunk), &fields); err != nil || fields["usage"] == nil {
		return chunk, nil
	}
	var choices []json.RawMessage
	if json.Unmarshal(fields["choices"], &choices) == nil && len(choices) == 0 {
		return nil, nil
	}
	delete(fields, "usage")
	payload, err := jsonx.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return sseEvent("", payload), nil
}

func (c *chatCodec) LocalError(bizCode int) (int, []byte) {
	return openAILocalError(bizCode)
}

func (c *chatCodec) EncodeStreamError(_ int, code, message string) []byte {
	data, _ := jsonx.Marshal(map[string]any{
		"error": map[string]string{"type": code, "code": code, "message": message},
	})
	return sseEvent("", data)
}

func (c *chatCodec) UpstreamError(upstreamStatus int, upstreamBody []byte) (int, []byte) {
	return upstreamStatus, upstreamBody
}

// KeepaliveEvent 空闲保活：SSE 注释行，客户端解析层直接忽略
func (c *chatCodec) KeepaliveEvent() []byte {
	return []byte(": ping\n\n")
}
