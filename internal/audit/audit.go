// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package audit classifies UniFi Access door users into bad-state categories and
// cross-references Wix membership against door access. It is imported both by the
// cmd/unifi-audit CLI (ad hoc / CI health checks) and by the reconcile engine's
// read-only snapshot step (internal/reconcile), which caches the same findings for
// the web dashboard. Keeping the logic here means both call sites see identical
// results.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/cfmakers/doorman/internal/unifi"
)

// Problem identifies a single bad-state category a door user can fall into.
type Problem int

const (
	NoAccessMethod Problem = iota
	MissingPolicy
	OrgDomainEmail
	NoEmail
	NoName
)

// ProblemOrder is the fixed display order for report sections and summaries.
var ProblemOrder = []Problem{NoAccessMethod, MissingPolicy, OrgDomainEmail, NoEmail, NoName}

// Title is the human-readable heading for a problem group.
func (p Problem) Title() string {
	switch p {
	case NoAccessMethod:
		return "NO ACCESS METHOD (no PIN, NFC, or Touch Pass)"
	case MissingPolicy:
		return "MISSING EXPECTED ACCESS POLICY"
	case OrgDomainEmail:
		return "ORG-DOMAIN EMAIL (should be personal)"
	case NoEmail:
		return "NO EMAIL ADDRESS"
	case NoName:
		return "NO FIRST OR LAST NAME"
	default:
		return "UNKNOWN"
	}
}

// Code is a short, stable machine-readable identifier for the problem, used when
// persisting findings (e.g. member_status.problems) rather than the display Title.
func (p Problem) Code() string {
	switch p {
	case NoAccessMethod:
		return "no_access_method"
	case MissingPolicy:
		return "missing_policy"
	case OrgDomainEmail:
		return "org_domain_email"
	case NoEmail:
		return "no_email"
	case NoName:
		return "no_name"
	default:
		return "unknown"
	}
}

// Classify sorts users into bad-state groups. orgDomain is the email domain
// considered stale/org-owned (e.g. cfmakers.com). policyID is the expected base
// access policy; when empty the missing-policy check is skipped.
//
// The access-method, missing-policy, no-email, and no-name checks apply to ACTIVE
// users only — a deactivated user legitimately lacks credentials and policies.
// Org-domain email is flagged regardless of status, since a stale address is
// worth cleaning up even on a deactivated entry.
func Classify(users []unifi.User, orgDomain, policyID string) map[Problem][]unifi.User {
	groups := make(map[Problem][]unifi.User)
	domain := strings.ToLower(strings.TrimSpace(orgDomain))

	for _, u := range users {
		if u.IsActive() {
			if !u.HasAccessMethod() {
				groups[NoAccessMethod] = append(groups[NoAccessMethod], u)
			}
			if policyID != "" && !u.HasPolicy(policyID) {
				groups[MissingPolicy] = append(groups[MissingPolicy], u)
			}
			if strings.TrimSpace(u.Email) == "" {
				groups[NoEmail] = append(groups[NoEmail], u)
			}
			if strings.TrimSpace(u.FirstName) == "" && strings.TrimSpace(u.LastName) == "" {
				groups[NoName] = append(groups[NoName], u)
			}
		}
		if domain != "" && EmailHasDomain(u.Email, domain) {
			groups[OrgDomainEmail] = append(groups[OrgDomainEmail], u)
		}
	}
	return groups
}

// EmailHasDomain reports whether email's domain part equals domain (case-insensitive).
func EmailHasDomain(email, domain string) bool {
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(email[at+1:]), domain)
}

// UserLister is the read surface a UniFi user source needs to provide; satisfied by
// *unifi.HTTPClient (live API) and by FileLister (a JSON fixture, used as a
// built-in mock).
type UserLister interface {
	ListUsers(ctx context.Context) ([]unifi.User, error)
}

// FileLister loads door users from a JSON file containing a bare array of users
// (the shape of internal/unifi/testdata/users.json), not the API's
// {"code","data"} envelope.
type FileLister struct {
	Path string
}

func (f FileLister) ListUsers(context.Context) ([]unifi.User, error) {
	raw, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Path, err)
	}
	var users []unifi.User
	if err := json.Unmarshal(raw, &users); err != nil {
		return nil, fmt.Errorf("parse %s: %w", f.Path, err)
	}
	return users, nil
}
