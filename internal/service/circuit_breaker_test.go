package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestChannelFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"success", nil, false},
		{"bad request", &UpstreamError{StatusCode: 400}, false},
		{"validation", fmt.Errorf("forward: %w", &UpstreamError{StatusCode: 422}), false},
		{"client cancelled", fmt.Errorf("request: %w", context.Canceled), false},
		{"channel credential", &UpstreamError{StatusCode: 401}, true},
		{"revoked channel credential", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"code":"api_key_revoked"}}`)}, true},
		{"disabled account", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"type":"account_deactivated"}}`)}, true},
		{"disabled Google service", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"reason":"SERVICE_DISABLED"}]}}`)}, true},
		{"specific model denied", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"code":"model_access_denied","type":"permission_error"}}`)}, false},
		{"unspecified forbidden", &UpstreamError{StatusCode: 403}, false},
		{"rate limited", &UpstreamError{StatusCode: 429}, true},
		{"upstream timeout", &UpstreamError{StatusCode: 408}, true},
		{"unavailable", &UpstreamError{StatusCode: 503}, true},
		{"network", errors.New("connection reset"), true},
		{"body timeout", &ErrUpstreamTimeout{Stage: "body", Err: context.DeadlineExceeded}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isChannelFailure(tc.err); got != tc.want {
				t.Fatalf("isChannelFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
			if tc.err != nil && !tc.want {
				// Ignored errors must leave Redis and the channel's current streak untouched.
				new(CircuitBreaker).Record(context.Background(), 1, tc.err)
			}
		})
	}
}
