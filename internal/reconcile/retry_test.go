// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
	"google.golang.org/api/googleapi"
)

func TestRetryable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"transport error", errors.New("connection reset"), true},
		{"wrapped transport", fmt.Errorf("dial: %w", errors.New("timeout")), true},
		{"wix 500", &wix.APIError{Status: 500}, true},
		{"wix 429", &wix.APIError{Status: 429}, true},
		{"wix 400", &wix.APIError{Status: 400}, false},
		{"wix 409", &wix.APIError{Status: 409}, false},
		{"unifi 503", &unifi.APIError{Status: 503}, true},
		{"unifi 403", &unifi.APIError{Status: 403}, false},
		{"google 502", &googleapi.Error{Code: 502}, true},
		{"google 409", &googleapi.Error{Code: 409}, false},
		{"google 404", &googleapi.Error{Code: 404}, false},
		{"wrapped google 500", fmt.Errorf("create: %w", &googleapi.Error{Code: 500}), true},
	}
	for _, c := range cases {
		if got := retryable(c.err); got != c.want {
			t.Errorf("%s: retryable = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIsConflict(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"wix 409", &wix.APIError{Status: 409}, true},
		{"unifi 409", &unifi.APIError{Status: 409}, true},
		{"google 409", &googleapi.Error{Code: 409}, true},
		{"wrapped google 409", fmt.Errorf("create: %w", &googleapi.Error{Code: 409}), true},
		{"google 400", &googleapi.Error{Code: 400}, false},
		{"transport error", errors.New("boom"), false},
	}
	for _, c := range cases {
		if got := isConflict(c.err); got != c.want {
			t.Errorf("%s: isConflict = %v, want %v", c.name, got, c.want)
		}
	}
}

// A non-transient error stops the loop after a single attempt: no wasted backoff.
func TestRetry_StopsOnPermanentError(t *testing.T) {
	calls := 0
	_, err := retry(context.Background(), discardLogger(), "test", func() (int, error) {
		calls++
		return 0, &wix.APIError{Status: 400}
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if calls != 1 {
		t.Errorf("fn called %d times, want 1 (permanent error must not retry)", calls)
	}
}

// A call that succeeds on the first try is not retried and returns its value.
func TestRetry_SucceedsFirstTry(t *testing.T) {
	calls := 0
	v, err := retry(context.Background(), discardLogger(), "test", func() (string, error) {
		calls++
		return "ok", nil
	})
	if err != nil || v != "ok" {
		t.Fatalf("v=%q err=%v, want ok/nil", v, err)
	}
	if calls != 1 {
		t.Errorf("fn called %d times, want 1", calls)
	}
}
