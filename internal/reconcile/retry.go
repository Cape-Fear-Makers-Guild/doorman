// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"log/slog"
	"time"
)

// retryAttempts and base/cap bound the backoff for transient external failures
// (Google post-create propagation, 5xx, network). Kept small and hand-rolled to
// avoid a dependency.
const (
	retryAttempts = 5
	retryBase     = 500 * time.Millisecond
	retryCap      = 8 * time.Second
)

// retry runs fn with capped exponential backoff, returning the first success or the
// last error. It honors context cancellation between attempts.
func retry[T any](ctx context.Context, log *slog.Logger, op string, fn func() (T, error)) (T, error) {
	var last error
	var zero T
	delay := retryBase
	for attempt := 1; attempt <= retryAttempts; attempt++ {
		v, err := fn()
		if err == nil {
			return v, nil
		}
		last = err
		if attempt == retryAttempts {
			break
		}
		log.Debug("retrying", "op", op, "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(delay):
		}
		if delay *= 2; delay > retryCap {
			delay = retryCap
		}
	}
	return zero, last
}
