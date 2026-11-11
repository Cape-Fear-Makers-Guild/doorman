// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"reflect"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// outcome flattens a Plan to member id -> what happened, for compact tables.
func outcome(p Plan) map[string]string {
	out := map[string]string{}
	for _, c := range p.Relink {
		out[c.Member.ID] = "relink " + c.User.ID + " " + c.Tier
	}
	for _, c := range p.NameOnly {
		out[c.Member.ID] = "name-only " + c.User.ID
	}
	for _, s := range p.Skipped {
		out[s.Member.ID] = "skip"
	}
	for _, m := range p.NoMatch {
		out[m.ID] = "no-match"
	}
	return out
}

func TestPlanRelink(t *testing.T) {
	stale := func(id, first, last, email string) *domain.Member {
		return &domain.Member{ID: id, FirstName: first, LastName: last, PersonalEmail: email, UnifiUserID: "old-" + id}
	}
	tests := []struct {
		name    string
		members []*domain.Member
		users   []unifi.User
		opts    Options
		want    map[string]string
	}{
		{
			name:    "email tier, case and whitespace insensitive",
			members: []*domain.Member{stale("m1", "Ann", "Lee", "  Ann@Example.com ")},
			users:   []unifi.User{{ID: "n1", FirstName: "Someone", LastName: "Else", Email: "ann@example.COM"}},
			want:    map[string]string{"m1": "relink n1 email"},
		},
		{
			name:    "name tier is held back without the flag",
			members: []*domain.Member{stale("m1", "Ann", "Lee", "ann@old.com")},
			users:   []unifi.User{{ID: "n1", FirstName: "ann", LastName: " LEE", Email: "ann@new.com"}},
			want:    map[string]string{"m1": "name-only n1"},
		},
		{
			name:    "name tier applies with the flag, falling back to full_name",
			members: []*domain.Member{stale("m1", "Ann", "Lee", "")},
			users:   []unifi.User{{ID: "n1", FullName: "Ann  Lee"}},
			opts:    Options{IncludeNameMatches: true},
			want:    map[string]string{"m1": "relink n1 name"},
		},
		{
			name:    "ambiguous email is skipped",
			members: []*domain.Member{stale("m1", "Ann", "Lee", "ann@x.com")},
			users:   []unifi.User{{ID: "n1", Email: "ann@x.com"}, {ID: "n2", Email: "ANN@x.com"}},
			want:    map[string]string{"m1": "skip"},
		},
		{
			name:    "ambiguous name is skipped",
			members: []*domain.Member{stale("m1", "Ann", "Lee", "")},
			users:   []unifi.User{{ID: "n1", FirstName: "Ann", LastName: "Lee"}, {ID: "n2", FirstName: "Ann", LastName: "Lee"}},
			opts:    Options{IncludeNameMatches: true},
			want:    map[string]string{"m1": "skip"},
		},
		{
			name: "target already linked to a valid member is skipped",
			members: []*domain.Member{
				{ID: "valid", FirstName: "Bo", UnifiUserID: "n1"},
				stale("m1", "Ann", "Lee", "ann@x.com"),
			},
			users: []unifi.User{{ID: "n1", Email: "ann@x.com"}},
			want:  map[string]string{"m1": "skip"},
		},
		{
			name: "target claimed earlier in the same run is skipped",
			members: []*domain.Member{
				stale("m2", "Bea", "Lee", "shared@x.com"),
				stale("m1", "Ann", "Lee", "shared@x.com"),
			},
			users: []unifi.User{{ID: "n1", Email: "shared@x.com"}},
			want:  map[string]string{"m1": "relink n1 email", "m2": "skip"},
		},
		{
			name: "an email match beats an earlier name match for the same user",
			members: []*domain.Member{
				stale("m1", "Ann", "Lee", ""),          // name-matches n1, sorts first
				stale("m2", "Zed", "Roe", "zed@x.com"), // email-matches n1
			},
			users: []unifi.User{{ID: "n1", FirstName: "Ann", LastName: "Lee", Email: "zed@x.com"}},
			opts:  Options{IncludeNameMatches: true},
			want:  map[string]string{"m1": "skip", "m2": "relink n1 email"},
		},
		{
			name:    "no match",
			members: []*domain.Member{stale("m1", "Ann", "Lee", "ann@x.com")},
			users:   []unifi.User{{ID: "n1", FirstName: "Bo", LastName: "Diddley", Email: "bo@x.com"}},
			want:    map[string]string{"m1": "no-match"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := outcome(planRelink(tc.members, tc.users, tc.opts))
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPlanRelink_CountsAndOrphans(t *testing.T) {
	members := []*domain.Member{
		{ID: "empty"},
		{ID: "valid", UnifiUserID: "n1"},
		{ID: "stale", PersonalEmail: "s@x.com", UnifiUserID: "old"},
	}
	users := []unifi.User{
		{ID: "n1"},
		{ID: "n2", Email: "s@x.com"},
		{ID: "n3", FullName: "Nobody"},
	}
	p := planRelink(members, users, Options{})
	if p.Empty != 1 || p.Valid != 1 || len(p.Relink) != 1 {
		t.Errorf("empty=%d valid=%d relink=%d, want 1/1/1", p.Empty, p.Valid, len(p.Relink))
	}
	if len(p.Orphans) != 1 || p.Orphans[0].ID != "n3" {
		t.Errorf("orphans = %+v, want just n3", p.Orphans)
	}
}

// Applying a plan's relinks and planning again proposes nothing.
func TestPlanRelink_Idempotent(t *testing.T) {
	members := []*domain.Member{
		{ID: "m1", FirstName: "Ann", LastName: "Lee", PersonalEmail: "ann@x.com", UnifiUserID: "old-1"},
		{ID: "m2", FirstName: "Bo", LastName: "Roe", UnifiUserID: "old-2"},
	}
	users := []unifi.User{{ID: "n1", Email: "ann@x.com"}, {ID: "n2", FirstName: "Bo", LastName: "Roe"}}
	opts := Options{IncludeNameMatches: true}

	first := planRelink(members, users, opts)
	if len(first.Relink) != 2 {
		t.Fatalf("first run relinks %d, want 2", len(first.Relink))
	}
	for _, c := range first.Relink {
		c.Member.UnifiUserID = c.User.ID
	}
	second := planRelink(members, users, opts)
	if len(second.Relink)+len(second.NameOnly)+len(second.Skipped)+len(second.NoMatch) != 0 || second.Valid != 2 {
		t.Errorf("second run = %+v, want nothing to do and 2 valid", second)
	}
}
