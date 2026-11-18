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
	Phone           string          `json:"phone"`
	EmployeeNumber  string          `json:"employee_number"`
	OnboardTime     int64           `json:"onboard_time"`
	Status          string          `json:"status"`
	AccessPolicyIDs []string        `json:"access_policy_ids"`
	AccessPolicies  []AccessPolicy  `json:"access_policies"`
	PINCode         json.RawMessage `json:"pin_code"`
	NFCCards        []NFCCard       `json:"nfc_cards"`
	TouchPass       *TouchPass      `json:"touch_pass"`
	EmailStatus     string          `json:"email_status"`
}

// AccessPolicy is the resolved policy attached to a user when the request is made
// with expand[]=access_policy.
type AccessPolicy struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UserGroup is a UniFi Access user group. Groups nest: UpID is the parent
// group, and FullName is the slash-joined path from the site's root group
// ("CFMG 2.0 NVR / Wired Wizards Mentor"); Name is the group's own name.
// Doorman shows a member's group names as their role.
type UserGroup struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	UpID     string `json:"up_id"`
}

// NFCCard is an NFC credential (key fob/card) assigned to a door user. ID is the
// card's display id (the number printed on UniFi cards); Token is the
// controller's hashed identity for it, which is not portable to another
// controller.
type NFCCard struct {
	ID     string `json:"id"`
	Token  string `json:"token"`
	Alias  string `json:"alias"`
	Type   string `json:"type"`
	Status string `json:"status"`
}

// TouchPass is the UniFi Access mobile-app credential. A nil pointer means the
// user has never activated the Access app.
type TouchPass struct {
	ID         string `json:"id"`
	Alias      string `json:"alias"`
	DeviceName string `json:"device_name"`
	Status     string `json:"status"`
}

// HasPIN reports whether the user has a door PIN assigned. The API returns the PIN
// as an opaque value (shape varies by console version), so this only checks presence.
func (u User) HasPIN() bool {
	s := strings.TrimSpace(string(u.PINCode))
	return s != "" && s != `""` && s != "null" && s != "{}"
}

// HasNFC reports whether the user has at least one NFC card/fob assigned.
func (u User) HasNFC() bool {
	return len(u.NFCCards) > 0
}

// HasTouchPass reports whether the user has activated the UniFi Access mobile app.
func (u User) HasTouchPass() bool {
	return u.TouchPass != nil
}

// HasAccessMethod reports whether the user has any way to actually open a door:
// a PIN, an NFC card, or a Touch Pass. A user with an access policy but no access
// method holds entitlements they cannot use.
func (u User) HasAccessMethod() bool {
	return u.HasPIN() || u.HasNFC() || u.HasTouchPass()
}

// IsActive reports whether the user is in the ACTIVE state.
func (u User) IsActive() bool {
	return u.Status == StatusActive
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

// NewUser is the full field set accepted by user registration. Zero values are
// omitted so the controller applies its own defaults.
type NewUser struct {
	FirstName      string `json:"first_name"`
	LastName       string `json:"last_name"`
	Email          string `json:"user_email,omitempty"`
	EmployeeNumber string `json:"employee_number,omitempty"`
	OnboardTime    int64  `json:"onboard_time,omitempty"`
}

type pinRequest struct {
	PINCode string `json:"pin_code"`
}

type statusRequest struct {
	Status string `json:"status"`
}

type emailRequest struct {
	Email string `json:"user_email"`
}

type policyRequest struct {
	AccessPolicyIDs []string `json:"access_policy_ids"`
}
