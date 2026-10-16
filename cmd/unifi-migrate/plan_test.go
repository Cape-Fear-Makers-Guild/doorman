// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"testing"

	"github.com/cfmakers/doorman/internal/unifi"
)

func TestBuildPlan(t *testing.T) {
	const base = "base"
	withPIN := json.RawMessage(`{"token":"h"}`)
	tests := []struct {
		name     string
		row      Row
		existing []unifi.User
		want     Action
	}{
		{
			name: "new user gets registered, policy and PIN",
			row:  Row{Email: "a@x", FirstName: "A", LastName: "B", PIN: "1234"},
			want: Action{Register: true, Policy: true, PIN: true},
		},
		{
			name: "new user without PIN",
			row:  Row{Email: "a@x", FirstName: "A", LastName: "B"},
			want: Action{Register: true, Policy: true},
		},
		{
			name:     "already migrated is a no-op",
			row:      Row{Email: "A@X", FirstName: "A", LastName: "B", PIN: "1234"},
			existing: []unifi.User{{ID: "u1", Email: "a@x", AccessPolicyIDs: []string{base}, PINCode: withPIN}},
			want:     Action{UserID: "u1", PINKept: true},
		},
		{
			name:     "existing user missing policy",
			row:      Row{Email: "a@x", FirstName: "A", LastName: "B"},
			existing: []unifi.User{{ID: "u1", Email: "a@x"}},
			want:     Action{UserID: "u1", Policy: true},
		},
		{
			name:     "existing user without PIN gets one",
			row:      Row{Email: "a@x", FirstName: "A", LastName: "B", PIN: "1234"},
			existing: []unifi.User{{ID: "u1", Email: "a@x", AccessPolicyIDs: []string{base}}},
			want:     Action{UserID: "u1", PIN: true},
		},
		{
			name:     "no email matches by name",
			row:      Row{FirstName: "Ann", LastName: "Lee"},
			existing: []unifi.User{{ID: "u1", FirstName: " ann ", LastName: "LEE", AccessPolicyIDs: []string{base}}},
			want:     Action{UserID: "u1"},
		},
		{
			name:     "email row does not fall back to name",
			row:      Row{Email: "ann@x", FirstName: "Ann", LastName: "Lee"},
			existing: []unifi.User{{ID: "u1", FirstName: "Ann", LastName: "Lee", Email: "other@x"}},
			want:     Action{Register: true, Policy: true},
		},
		{
			name: "ambiguous name is skipped",
			row:  Row{FirstName: "Ann", LastName: "Lee"},
			existing: []unifi.User{
				{ID: "u1", FirstName: "Ann", LastName: "Lee"},
				{ID: "u2", FirstName: "Ann", LastName: "Lee"},
			},
			want: Action{Skip: "matches more than one user on the new controller; resolve by hand"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildPlan([]Row{tt.row}, tt.existing, base)
			tt.want.Row = tt.row
			if len(got) != 1 || got[0] != tt.want {
				t.Errorf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}
