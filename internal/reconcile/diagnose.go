// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Diagnose runs the read-only connectivity probes formerly behind `doorman doctor`.
func (e *Engine) Diagnose(ctx context.Context) []domain.Check {
	return []domain.Check{
		diagnoseCheck("Wix", func() error {
			_, err := e.wix.ListEntitlementOrders(ctx)
			return err
		}),
		diagnoseCheck("Google Directory", func() error {
			// a benign existence check exercises auth + the directory scope
			_, err := e.dir.UserExists(ctx, "doctor-noexist@"+e.opt.WorkspaceDomain)
			return err
		}),
		diagnoseCheck("UniFi Access", func() error {
			return e.pingUnifi(ctx)
		}),
	}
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

// diagnoseCheck runs one probe and turns its error (if any) into a domain.Check.
func diagnoseCheck(name string, fn func() error) domain.Check {
	if err := fn(); err != nil {
		return domain.Check{Name: name, OK: false, Detail: err.Error()}
	}
	return domain.Check{Name: name, OK: true, Detail: "reachable"}
}
