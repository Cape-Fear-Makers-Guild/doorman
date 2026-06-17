// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/cfmakers/doorman/internal/unifi"
)

// problem identifies a single bad-state category a door user can fall into.
type problem int

const (
	noAccessMethod problem = iota
	missingPolicy
	orgDomainEmail
	noEmail
	noName
)

// problemOrder is the fixed display order for report sections and summaries.
var problemOrder = []problem{noAccessMethod, missingPolicy, orgDomainEmail, noEmail, noName}

// title is the human-readable heading for a problem group.
func (p problem) title() string {
	switch p {
	case noAccessMethod:
		return "NO ACCESS METHOD (no PIN, NFC, or Touch Pass)"
	case missingPolicy:
		return "MISSING EXPECTED ACCESS POLICY"
	case orgDomainEmail:
		return "ORG-DOMAIN EMAIL (should be personal)"
	case noEmail:
		return "NO EMAIL ADDRESS"
	case noName:
		return "NO FIRST OR LAST NAME"
	default:
		return "UNKNOWN"
	}
}

// audit classifies users into bad-state groups. orgDomain is the email domain
// considered stale/org-owned (e.g. cfmakers.com). policyID is the expected base
// access policy; when empty the missing-policy check is skipped.
//
// The access-method, missing-policy, no-email, and no-name checks apply to ACTIVE
// users only — a deactivated user legitimately lacks credentials and policies.
// Org-domain email is flagged regardless of status, since a stale address is
// worth cleaning up even on a deactivated entry.
func audit(users []unifi.User, orgDomain, policyID string) map[problem][]unifi.User {
	groups := make(map[problem][]unifi.User)
	domain := strings.ToLower(strings.TrimSpace(orgDomain))

	for _, u := range users {
		if u.IsActive() {
			if !u.HasAccessMethod() {
				groups[noAccessMethod] = append(groups[noAccessMethod], u)
			}
			if policyID != "" && !u.HasPolicy(policyID) {
				groups[missingPolicy] = append(groups[missingPolicy], u)
			}
			if strings.TrimSpace(u.Email) == "" {
				groups[noEmail] = append(groups[noEmail], u)
			}
			if strings.TrimSpace(u.FirstName) == "" && strings.TrimSpace(u.LastName) == "" {
				groups[noName] = append(groups[noName], u)
			}
		}
		if domain != "" && emailHasDomain(u.Email, domain) {
			groups[orgDomainEmail] = append(groups[orgDomainEmail], u)
		}
	}
	return groups
}

// emailHasDomain reports whether email's domain part equals domain (case-insensitive).
func emailHasDomain(email, domain string) bool {
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(email[at+1:]), domain)
}

// userLister is the read surface the audit needs; satisfied by *unifi.HTTPClient
// (live API) and by fileLister (a JSON fixture, used as a built-in mock).
type userLister interface {
	ListUsers(ctx context.Context) ([]unifi.User, error)
}

// fileLister loads door users from a JSON file containing a bare array of users
// (the shape of internal/unifi/testdata/users.json), not the API's
// {"code","data"} envelope.
type fileLister struct {
	path string
}

func (f fileLister) ListUsers(context.Context) ([]unifi.User, error) {
	raw, err := os.ReadFile(f.path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.path, err)
	}
	var users []unifi.User
	if err := json.Unmarshal(raw, &users); err != nil {
		return nil, fmt.Errorf("parse %s: %w", f.path, err)
	}
	return users, nil
}
