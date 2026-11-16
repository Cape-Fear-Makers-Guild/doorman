// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/cfmakers/doorman/internal/unifi"
)

// policyRecheck bounds how long a validation result is trusted between the
// forced per-pass check and the on-demand checks made by provisioning paths.
const policyRecheck = time.Minute

// policyWithheld is appended to a planned action's reason when the action is
// not applied because the base access policy is invalid.
const policyWithheld = " (WITHHELD: unifi base access policy invalid)"

// ErrPolicyInvalid means the controller definitively rejected the base policy id.
var ErrPolicyInvalid = errors.New("unifi base access policy is invalid")

// policyState caches the last definitive validation result.
type policyState struct {
	checkedAt time.Time
	err       error // nil (valid) or an ErrPolicyInvalid-wrapped error
}

// ValidateBasePolicy returns the policy's display name, or an error wrapping
// ErrPolicyInvalid when the controller answers that the policy doesn't exist
// (a non-retryable *unifi.APIError per retryable()/httpStatus()). Transport
// errors and 429/5xx are returned as-is, NOT wrapped: "can't tell" is not
// "invalid". 401/403 are likewise not wrapped: a bad token says nothing about
// the policy id.
func (e *Engine) ValidateBasePolicy(ctx context.Context) (string, error) {
	id := e.opt.BaseAccessPolicyID
	if id == "" {
		return "", fmt.Errorf("%w: no policy id configured", ErrPolicyInvalid)
	}
	p, err := retry(ctx, e.log, "unifi.GetAccessPolicy", func() (unifi.AccessPolicy, error) {
		return e.door.GetAccessPolicy(ctx, id)
	})
	if err == nil {
		return p.Name, nil
	}
	var ae *unifi.APIError
	if errors.As(err, &ae) && !retryable(err) &&
		ae.Status != http.StatusUnauthorized && ae.Status != http.StatusForbidden {
		return "", fmt.Errorf("%w: %q: %w", ErrPolicyInvalid, id, err)
	}
	return "", err
}

// revalidatePolicy validates now, ignoring the cache, and returns a non-nil
// error only for a definitive ErrPolicyInvalid. A transient failure returns nil
// without touching the cache: the real UniFi call will fail on its own, and
// work must not be blocked on a flaky probe.
func (e *Engine) revalidatePolicy(ctx context.Context) error {
	name, err := e.ValidateBasePolicy(ctx)
	switch {
	case err == nil:
		e.log.Debug("unifi base access policy valid", "policy_id", e.opt.BaseAccessPolicyID, "policy_name", name)
		e.setPolicyState(nil)
		return nil
	case errors.Is(err, ErrPolicyInvalid):
		e.setPolicyState(err)
		return err
	default:
		e.log.Warn("could not validate unifi base access policy; proceeding", "err", err)
		return nil
	}
}

func (e *Engine) setPolicyState(err error) {
	e.policyMu.Lock()
	e.policy = policyState{checkedAt: e.opt.Now(), err: err}
	e.policyMu.Unlock()
}

// requirePolicy returns an ErrPolicyInvalid-wrapped error if the base policy is
// known bad. It uses the cached result if it is under policyRecheck old, else
// re-validates. A transient validation error returns nil without caching.
func (e *Engine) requirePolicy(ctx context.Context) error {
	e.policyMu.Lock()
	st := e.policy
	e.policyMu.Unlock()
	if !st.checkedAt.IsZero() && e.opt.Now().Sub(st.checkedAt) < policyRecheck {
		return st.err
	}
	return e.revalidatePolicy(ctx)
}
