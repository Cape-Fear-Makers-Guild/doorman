// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"errors"
	"testing"
)

func TestAllow(t *testing.T) {
	managedByKinds := []string{ManagedByWix, ManagedByManual, ManagedByFamily}

	// allowed[mut] is the set of managed_by kinds mut is permitted for.
	allowed := map[Mutation]map[string]bool{
		MutateEdit:            {ManagedByManual: true, ManagedByFamily: true},
		MutateDelete:          {ManagedByManual: true, ManagedByFamily: true},
		MutateDeprovision:     {ManagedByManual: true},
		MutateReactivate:      {ManagedByManual: true},
		MutateResendWelcome:   {ManagedByWix: true, ManagedByManual: true, ManagedByFamily: true},
		MutateSponsor:         {ManagedByWix: true},
		MutateBecomeDependent: {ManagedByWix: true, ManagedByManual: true},
	}

	for mut, want := range allowed {
		for _, mb := range managedByKinds {
			m := &Member{ID: "m1", ManagedBy: mb}
			err := Allow(m, mut)
			wantOK := want[mb]
			gotOK := err == nil
			if gotOK != wantOK {
				t.Errorf("Allow(managed_by=%s, %s) = %v, want ok=%v", mb, mut, err, wantOK)
			}
			if !wantOK && err != nil && !errors.Is(err, ErrNotAllowed) {
				t.Errorf("Allow(managed_by=%s, %s) error %v does not wrap ErrNotAllowed", mb, mut, err)
			}
			if wantOK != gotOK {
				continue
			}
			if gotOK != Allows(m, mut) {
				t.Errorf("Allows(managed_by=%s, %s) disagrees with Allow", mb, mut)
			}
		}
	}
}

// LeaveFamily keys on SponsorID as well as managed_by, so it's outside the
// managed_by-only table above.
func TestAllow_LeaveFamily(t *testing.T) {
	for _, tc := range []struct {
		managedBy, sponsorID string
		ok                   bool
	}{
		{ManagedByFamily, "s1", true},
		{ManagedByWix, "s1", true},
		{ManagedByWix, "", false},
		{ManagedByFamily, "", false},
		{ManagedByManual, "s1", false}, // shouldn't exist, but isn't detachable
		{ManagedByManual, "", false},
	} {
		err := Allow(&Member{ID: "m1", ManagedBy: tc.managedBy, SponsorID: tc.sponsorID}, MutateLeaveFamily)
		if (err == nil) != tc.ok {
			t.Errorf("Allow(managed_by=%s, sponsor=%q, leave_family) = %v, want ok=%v", tc.managedBy, tc.sponsorID, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrNotAllowed) {
			t.Errorf("error %v does not wrap ErrNotAllowed", err)
		}
	}
}

func TestAllow_ClearUnifi(t *testing.T) {
	for _, mb := range []string{ManagedByWix, ManagedByManual, ManagedByFamily} {
		if err := Allow(&Member{ID: "m1", ManagedBy: mb, UnifiUserID: "u1"}, MutateClearUnifi); err != nil {
			t.Errorf("Allow(managed_by=%s, unifi id set, clear_unifi) = %v, want ok", mb, err)
		}
		err := Allow(&Member{ID: "m1", ManagedBy: mb}, MutateClearUnifi)
		if !errors.Is(err, ErrNotAllowed) {
			t.Errorf("Allow(managed_by=%s, no unifi id, clear_unifi) = %v, want ErrNotAllowed", mb, err)
		}
	}
}

func TestAllow_NilMember(t *testing.T) {
	if err := Allow(nil, MutateEdit); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("Allow(nil, MutateEdit) = %v, want ErrNotAllowed", err)
	}
	if Allows(nil, MutateEdit) {
		t.Error("Allows(nil, MutateEdit) = true, want false")
	}
}

func TestAllow_UnknownMutation(t *testing.T) {
	m := &Member{ID: "m1", ManagedBy: ManagedByManual}
	if err := Allow(m, Mutation("bogus")); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("Allow(m, bogus) = %v, want ErrNotAllowed", err)
	}
}
