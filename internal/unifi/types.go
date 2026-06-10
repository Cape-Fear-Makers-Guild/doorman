// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package unifi

import (
	"encoding/json"
	"strings"
)

// envelope is the common UniFi Access response wrapper: {"code":"SUCCESS","data":...}.
type envelope struct {
	Code string          `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// User is a UniFi Access door user as returned by the developer API.
type User struct {
	ID              string          `json:"id"`
	FirstName       string          `json:"first_name"`
	LastName        string          `json:"last_name"`
	FullName        string          `json:"full_name"`
	Email           string          `json:"user_email"`
	Status          string          `json:"status"`
	AccessPolicyIDs []string        `json:"access_policy_ids"`
	AccessPolicies  []AccessPolicy  `json:"access_policies"`
	PINCode         json.RawMessage `json:"pin_code"`
}

// AccessPolicy is the resolved policy attached to a user when the request is made
// with expand[]=access_policy.
type AccessPolicy struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// HasPIN reports whether the user has a door PIN assigned. The API returns the PIN
// as an opaque value (shape varies by console version), so this only checks presence.
func (u User) HasPIN() bool {
	s := strings.TrimSpace(string(u.PINCode))
	return s != "" && s != `""` && s != "null" && s != "{}"
}

// HasPolicy reports whether policyID is among the user's assigned access policies.
func (u User) HasPolicy(policyID string) bool {
	for _, id := range u.AccessPolicyIDs {
		if id == policyID {
			return true
		}
	}
	for _, p := range u.AccessPolicies {
		if p.ID == policyID {
			return true
		}
	}
	return false
}

type createUserRequest struct {
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Email     string `json:"user_email,omitempty"`
}

type statusRequest struct {
	Status string `json:"status"`
}

type policyRequest struct {
	AccessPolicyIDs []string `json:"access_policy_ids"`
}
