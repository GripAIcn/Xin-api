package inbound

import (
	"strings"
	"testing"
)

func TestResponsesLaunchScope(t *testing.T) {
	codec := &responsesCodec{}
	for _, option := range []string{
		`"background":true`, `"background_options":{"completion_window":"2h"}`, `"previous_response_id":"resp_123"`,
		`"tools":[{"type":"web_search"}]`, `"tools":[{"type":"function","name":"lookup"},{"type":"image_generation"}]`,
		`"tool_choice":{"type":"code_interpreter"}`, `"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"file_search"}]}`,
	} {
		if _, err := codec.NormalizeRequest([]byte(`{"model":"m","input":"hi",`+option+"}"), NormalizeOptions{}); err == nil {
			t.Errorf("accepted %s", option)
		}
	}
	for _, option := range []string{
		`"tools":[{"type":"function","name":"web_search"}],"tool_choice":{"type":"function","name":"web_search"}`,
		`"background":false`,
		`"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"file_search"}]}`,
	} {
		b, err := codec.NormalizeRequest([]byte(`{"model":"m","service_tier":"priority","prompt_cache_retention":"24h","input":"hi",`+option+"}"), NormalizeOptions{})
		if err != nil || !strings.Contains(string(b), `"service_tier":"priority"`) || !strings.Contains(string(b), `"prompt_cache_retention":"24h"`) {
			t.Errorf("normalized %s => %s, %v", option, b, err)
		}
	}
}
