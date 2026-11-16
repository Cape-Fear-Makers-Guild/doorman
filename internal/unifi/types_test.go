// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package unifi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUserAccessMethods(t *testing.T) {
	cases := []struct {
		name         string
		json         string
		hasPIN       bool
		hasNFC       bool
		hasTouchPass bool
		hasAccess    bool
	}{
		{
			name:      "none",
			json:      `{"pin_code": null, "nfc_cards": [], "touch_pass": null}`,
			hasAccess: false,
		},
		{
			name:      "pin only",
			json:      `{"pin_code": {"token": "0000"}, "nfc_cards": [], "touch_pass": null}`,
			hasPIN:    true,
			hasAccess: true,
		},
		{
			name:      "nfc only",
			json:      `{"pin_code": null, "nfc_cards": [{"id": "c1"}], "touch_pass": null}`,
			hasNFC:    true,
			hasAccess: true,
		},
		{
			name:         "touch pass only",
			json:         `{"pin_code": null, "nfc_cards": [], "touch_pass": {"id": "t1"}}`,
			hasTouchPass: true,
			hasAccess:    true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var u User
			if err := json.Unmarshal([]byte(c.json), &u); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if u.HasPIN() != c.hasPIN {
				t.Errorf("HasPIN = %v, want %v", u.HasPIN(), c.hasPIN)
			}
			if u.HasNFC() != c.hasNFC {
				t.Errorf("HasNFC = %v, want %v", u.HasNFC(), c.hasNFC)
			}
			if u.HasTouchPass() != c.hasTouchPass {
				t.Errorf("HasTouchPass = %v, want %v", u.HasTouchPass(), c.hasTouchPass)
			}
			if u.HasAccessMethod() != c.hasAccess {
				t.Errorf("HasAccessMethod = %v, want %v", u.HasAccessMethod(), c.hasAccess)
			}
		})
	}
}

func TestUserIsActive(t *testing.T) {
	active := User{Status: StatusActive}
	if !active.IsActive() {
		t.Error("ACTIVE user should be active")
	}
	deactivated := User{Status: StatusDeactivated}
	if deactivated.IsActive() {
		t.Error("DEACTIVATED user should not be active")
	}
}

func TestUnionPolicyIDs(t *testing.T) {
	u := User{AccessPolicyIDs: []string{"a", "b"}, AccessPolicies: []AccessPolicy{{ID: "b"}, {ID: "c"}}}
	got := strings.Join(UnionPolicyIDs(u, "base"), ",")
	if got != "a,b,c,base" {
		t.Errorf("union = %q, want a,b,c,base", got)
	}
	if got := strings.Join(UnionPolicyIDs(User{AccessPolicyIDs: []string{"base"}}, "base"), ","); got != "base" {
		t.Errorf("already-present union = %q, want base", got)
	}
}
