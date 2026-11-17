// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
)

// TestOpConstructorsSetKindAndArgs guards against Args drifting from what the
// op's closure actually captures: each constructor's Kind/Args here must match
// what a caller (and a test fake) would expect to assert on.
func TestOpConstructorsSetKindAndArgs(t *testing.T) {
	linkReq := domain.LinkRequest{WixMemberID: "wix-1"}
	familyReq := domain.FamilyLinkRequest{SponsorID: "sponsor-1"}
	manualOpt := ManualOptions{First: "Ada", Last: "Lovelace"}
	dependentOpt := DependentOptions{SponsorID: "sponsor-1", First: "Bea", Last: "Lovelace"}
	updateOpt := ManualUpdateOptions{First: "Ada", Last: "L."}

	cases := []struct {
		name     string
		op       Op
		wantKind OpKind
		wantArgs any
	}{
		{"LinkAccounts", LinkAccounts(linkReq), OpLinkAccounts, linkReq},
		{"LinkFamily", LinkFamily(familyReq), OpLinkFamily, familyReq},
		{"LinkExistingDependent", LinkExistingDependent("sponsor-1", "member-1"), OpLinkExistingDependent,
			LinkExistingArgs{SponsorID: "sponsor-1", MemberID: "member-1"}},
		{"ProvisionManual", ProvisionManual(manualOpt), OpProvisionManual, manualOpt},
		{"ProvisionDependent", ProvisionDependent(dependentOpt), OpProvisionDependent, dependentOpt},
		{"UpdateManual", UpdateManual("member-1", updateOpt), OpUpdateManual,
			UpdateManualArgs{ID: "member-1", Opt: updateOpt}},
		{"DeprovisionManual", DeprovisionManual("member-1"), OpDeprovisionManual, "member-1"},
		{"ReactivateManual", ReactivateManual("member-1"), OpReactivateManual, "member-1"},
		{"DeleteManual", DeleteManual("member-1"), OpDeleteManual, "member-1"},
		{"ResendWelcome", ResendWelcome("member-1"), OpResendWelcome, "member-1"},
		{"RemoveFromFamily", RemoveFromFamily("member-1"), OpRemoveFromFamily, "member-1"},
	}

	seen := make(map[OpKind]bool)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.op.Kind != tc.wantKind {
				t.Errorf("Kind = %v, want %v", tc.op.Kind, tc.wantKind)
			}
			if tc.op.Args != tc.wantArgs {
				t.Errorf("Args = %#v, want %#v", tc.op.Args, tc.wantArgs)
			}
			if tc.op.run == nil {
				t.Error("run is nil")
			}
			seen[tc.op.Kind] = true
		})
	}
	if len(seen) != len(cases) {
		t.Errorf("expected %d distinct OpKinds, saw %d", len(cases), len(seen))
	}
}
