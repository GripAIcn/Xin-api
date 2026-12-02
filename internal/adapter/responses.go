package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
)

// Responses channels accept Responses input directly. Metadata chunks are used
// only by the proxy; the matching encoder forwards complete upstream events.
type responsesAdapter struct{ openaiAdapter }

func NewResponsesAdapter() ProviderAdapter                            { return &responsesAdapter{} }
func (*responsesAdapter) Name() string                                { return "openai_responses" }
func (*responsesAdapter) SupportsRawPassthrough(protocol string) bool { return protocol == "responses" }
func (*responsesAdapter) BuildUpstreamRequest(body []byte, model, key string) (*UpstreamRequest, error) {
	return nil, errors.New("native Responses requires Responses input")
}

func (*responsesAdapter) BuildUpstreamRequestFromRaw(body []byte, model, key string, _ map[string]string) (*UpstreamRequest, error) {
	raw, err := rewriteJSONModel(body, model)
	if err != nil {
		return nil, err
	}
	return &UpstreamRequest{Method: http.MethodPost, Endpoint: "/v1/responses", Body: raw, Headers: map[string]string{"Authorization": "Bearer " + key}}, nil
}

type responseMeta struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (m responseMeta) failure() error {
	if m.Status != "failed" && m.Error == nil {
		return nil
	}
	if m.Error != nil {
		return newStreamError(http.StatusBadGateway, m.Error.Code, m.Error.Message)
	}
	return newStreamError(http.StatusBadGateway, "response_failed", "upstream response failed")
}

func (*responsesAdapter) ConvertResponse(body []byte, _ string) ([]byte, error) {
	var meta responseMeta
	if err := json.Unmarshal(body, &meta); err != nil {
		return nil, err
	}
	return body, meta.failure()
}
func (*responsesAdapter) ConvertStreamChunk(chunk []byte, _ string) ([]byte, error) {
	data := extractSSEData(chunk)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return nil, nil
	}
	var event struct {
		Type     string       `json:"type"`
		Response responseMeta `json:"response"`
		Code     string       `json:"code"`
		Message  string       `json:"message"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return nil, err
	}
	finish := ""
	switch event.Type {
	case "response.completed":
		finish = "stop"
	case "response.incomplete":
		finish = "length"
	case "response.failed", "error":
		finish = "error"
	}
	if finish == "" {
		if event.Response.ID != "" {
			meta, _ := json.Marshal(map[string]string{"id": event.Response.ID})
			return openaiSSE(meta), nil
		}
		return openaiSSE([]byte("{}")), nil
	}
	meta, _ := json.Marshal(map[string]any{"id": event.Response.ID, "choices": []any{map[string]string{"finish_reason": finish}}})
	result := append(openaiSSE(meta), []byte("data: [DONE]\n\n")...)
	if finish == "error" {
		if err := event.Response.failure(); err != nil {
			return result, err
		}
		return result, newStreamError(http.StatusBadGateway, event.Code, event.Message)
	}
	return result, nil
}
