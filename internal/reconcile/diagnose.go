// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Diagnose runs the read-only connectivity probes formerly behind `doorman doctor`.
func (e *Engine) Diagnose(ctx context.Context) []domain.Check {
	checks := []domain.Check{
		diagnoseCheck("Wix", func() (string, error) {
			_, err := e.wix.ListEntitlementOrders(ctx)
			return "", err
		}),
		diagnoseCheck("Google Directory", func() (string, error) {
			// a benign existence check exercises auth + the directory scope
			_, err := e.dir.UserExists(ctx, "doctor-noexist@"+e.opt.WorkspaceDomain)
			return "", err
		}),
		diagnoseCheck("UniFi Access", func() (string, error) {
			return "", e.pingUnifi(ctx)
		}),
		diagnoseCheck("UniFi base access policy", func() (string, error) {
			name, err := e.ValidateBasePolicy(ctx)
			if err != nil {
				return "", err
			}
			if name == "" {
				return fmt.Sprintf("Base access policy (%s)", e.opt.BaseAccessPolicyID), nil
			}
			return fmt.Sprintf("Base access policy %q (%s)", name, e.opt.BaseAccessPolicyID), nil
		}),
	}
	if e.waivers != nil {
		// Checks the key and that the template still has every field title
		// doorman reads: a renamed field would otherwise match nothing.
		checks = append(checks, diagnoseCheck("WaiverForever", func() (string, error) {
			return e.waivers.Ping(ctx)
		}))
	}
	return checks
}

// pingUnifi issues a read-only GET for a sentinel id. A server-side APIError (the
// console rejecting the bogus id) still proves connectivity + a valid token; only a
// transport-level error is a real failure.
func (e *Engine) pingUnifi(ctx context.Context) error {
	_, err := e.door.GetUser(ctx, "doctor-connectivity-probe")
	if err == nil || unifi.IsAPIError(err) {
		return nil
	}
	return err
}

// diagnoseCheck runs one probe and turns its result into a domain.Check. A probe
// returns its own OK detail; an empty one defaults to "reachable".
func diagnoseCheck(name string, fn func() (string, error)) domain.Check {
	detail, err := fn()
	if err != nil {
		return domain.Check{Name: name, OK: false, Detail: err.Error()}
	}
	if detail == "" {
		detail = "reachable"
	}
	return domain.Check{Name: name, OK: true, Detail: detail}
}
