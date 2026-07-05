// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// memberView pairs a member row with its cached cross-system status for
// rendering. HasStatus is false when no snapshot pass has run yet for this
// member (e.g. it was just provisioned).
type memberView struct {
	Member    *domain.Member
	Status    domain.MemberStatus
	HasStatus bool
}

// problemLabelText maps a machine problem code (see internal/audit and
// internal/reconcile/snapshot.go) to the text shown on the dashboard.
var problemLabelText = map[string]string{
	"no_access_method":         "No access method",
	"missing_policy":           "Missing access policy",
	"org_domain_email":         "Org-domain email on UniFi",
	"no_email":                 "No email (UniFi)",
	"no_name":                  "No name (UniFi)",
	"missing_unifi_account":    "Missing UniFi account",
	"missing_google_account":   "Missing Google account",
	"google_suspended_drift":   "Google suspended (member active)",
	"unifi_inactive_drift":     "UniFi deactivated (member active)",
	"unentitled_still_active":  "Unentitled but still active",
	"wix_ending_soon":          "Wix plan ending soon",
	"entitled_not_provisioned": "Entitled, not yet provisioned",
	"orphan_account":           "Orphan Google account",
	"orphan_active_door":       "Orphan active door user",
}

func problemLabels(codes []string) []string {
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if label, ok := problemLabelText[c]; ok {
			out = append(out, label)
		} else {
			out = append(out, c)
		}
	}
	return out
}

// ago renders a coarse, human-scale duration ("5m", "3h", "2d") since t.
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// wixBadge, googleBadge, and unifiBadge return the (class, text) pair for the
// badge templ component. Keeping the decision logic as plain Go — rather than
// building markup here — keeps it unit-testable independent of rendering.
func wixBadge(v memberView) (class, text string) {
	if v.Member.ManagedBy == domain.ManagedByManual {
		return "muted", "N/A (manual)"
	}
	if !v.HasStatus {
		return "muted", "unknown"
	}
	if !v.Status.WixEntitled {
		status := v.Status.WixOrderStatus
		if status == "" {
			status = "unentitled"
		}
		return "bad", status
	}
	for _, p := range v.Status.Problems {
		if p == "wix_ending_soon" {
			return "warn", "ending soon"
		}
	}
	return "ok", "active"
}

func googleBadge(v memberView) (class, text string) {
	if !v.HasStatus || !v.Status.GoogleExists {
		return "muted", "none"
	}
	if v.Status.GoogleSuspended {
		return "bad", "suspended"
	}
	return "ok", "active"
}

func unifiBadge(v memberView) (class, text string) {
	if !v.HasStatus || !v.Status.UnifiExists {
		return "muted", "none"
	}
	if v.Status.UnifiStatus != unifi.StatusActive {
		return "bad", "deactivated"
	}
	return "ok", "active"
}
