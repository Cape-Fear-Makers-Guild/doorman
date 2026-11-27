// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
	"google.golang.org/api/googleapi"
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
// last error. It honors context cancellation between attempts. A response that
// carries a definitive (non-transient) HTTP status stops the loop immediately —
// hammering a guaranteed-failure 4xx just wastes ~15s and, for a create, risks
// piling up 409s (see isConflict). Transport errors and transient responses (429,
// 5xx) are retried.
func retry[T any](ctx context.Context, log *slog.Logger, op string, fn func() (T, error)) (T, error) {
	var last error
	var zero T
	delay := retryBase
	start := time.Now()
	for attempt := 1; attempt <= retryAttempts; attempt++ {
		v, err := fn()
		if err == nil {
			log.Debug("external call ok", "op", op, "attempts", attempt, "duration", time.Since(start).String())
			return v, nil
		}
		last = err
		if !retryable(err) {
			log.Debug("not retrying non-transient error", "op", op, "attempt", attempt, "err", err)
			break
		}
		if attempt == retryAttempts {
			log.Debug("giving up after max attempts", "op", op, "attempts", attempt)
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
	// Callers record the failure at ERROR (recordErr) or return it to a request
	// handler (logged by Runner.Do); this line adds the op's timing and HTTP
	// status for retrospective debugging.
	status, _ := httpStatus(last)
	log.Debug("external call failed", "op", op, "http_status", status,
		"duration", time.Since(start).String(), "err", last)
	return zero, last
}

// retryErr is retry for operations that return only an error (suspend, deactivate,
// reactivate, list). These directory/door calls are idempotent, so a plain retry is
// safe and closes the gap where a transient 5xx defers revoking door access a full
// poll interval.
func retryErr(ctx context.Context, log *slog.Logger, op string, fn func() error) error {
	_, err := retry(ctx, log, op, func() (struct{}, error) {
		return struct{}{}, fn()
	})
	return err
}

// httpStatus extracts the HTTP status from a client APIError (wix, unifi,
// waiverforever) or a
// googleapi.Error. ok is false for transport/network errors that carry no status.
func httpStatus(err error) (status int, ok bool) {
	var we *wix.APIError
	if errors.As(err, &we) {
		return we.Status, true
	}
	var ue *unifi.APIError
	if errors.As(err, &ue) {
		return ue.Status, true
	}
	var wfe *waiverforever.APIError
	if errors.As(err, &wfe) {
		return wfe.Status, true
	}
	var ge *googleapi.Error
	if errors.As(err, &ge) {
		return ge.Code, true
	}
	return 0, false
}

// retryable reports whether err is worth another attempt. Transport errors (no HTTP
// status) and transient responses (429 Too Many Requests, 5xx) are retryable; any
// other definitive 4xx is permanent and returned immediately.
func retryable(err error) bool {
	status, ok := httpStatus(err)
	if !ok {
		return true // network/transport error: retry
	}
	return status == http.StatusTooManyRequests || status >= 500
}

// isConflict reports whether err is a 409 Conflict. On a retried create this means a
// prior attempt already succeeded server-side (its response was lost), so the caller
// should adopt the existing account rather than fail and orphan it.
func isConflict(err error) bool {
	status, ok := httpStatus(err)
	return ok && status == http.StatusConflict
}
