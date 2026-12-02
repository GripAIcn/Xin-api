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
