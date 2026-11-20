// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

func emailMatchRequest() domain.LinkRequest {
	return domain.LinkRequest{
		WixMemberID: "wix-1", FirstName: "Jane", LastName: "Doe",
		PersonalEmail: "jane.doe@example.com", PlanName: "Maker",
		GoogleEmail: "jdoe@cfmakers.com", GoogleUserID: "g-1", UnifiUserID: "u-1",
	}
}

func entitledWix(wixMemberID string) *fakeWix {
	return &fakeWix{Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: wixMemberID}}}
}

func TestLinkAccounts_CreatesRowForPreExistingAccounts(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(entitledWix("wix-1"), newFakeDir(), &fakeMail{}, door, st)

	if err := eng.LinkAccounts(ctx, emailMatchRequest(), false); err != nil {
		t.Fatalf("LinkAccounts: %v", err)
	}

	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("GetByWixID: %v", err)
	}
	if row.GoogleEmail != "jdoe@cfmakers.com" || row.GoogleUserID != "g-1" || row.UnifiUserID != "u-1" {
		t.Errorf("accounts not recorded: %+v", row)
	}
	if row.ManagedBy != domain.ManagedByWix || row.Status != domain.StatusMemberActive {
		t.Errorf("managed_by/status = %q/%q, want wix/active", row.ManagedBy, row.Status)
	}
	if row.FirstName != "Jane" || row.PersonalEmail != "jane.doe@example.com" || row.PlanName != "Maker" {
		t.Errorf("identity fields not carried over: %+v", row)
	}
	// An adopted account already has a working password: leaving welcome_sent=0
	// would let the welcome retry reset it and mail out a temporary one.
	if !row.WelcomeSent {
		t.Error("adopted row must be marked welcome_sent so the retry path leaves it alone")
	}
	pending, err := st.ListWelcomePending(ctx)
	if err != nil {
		t.Fatalf("ListWelcomePending: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("adopted row is queued for a welcome email: %+v", pending)
	}
	if len(door.EmailUpdates) != 0 {
		t.Errorf("an email match should call nothing out to UniFi, got %v", door.EmailUpdates)
	}
}

func TestLinkAccounts_UpdatesExistingRowInPlace(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	existing := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jdoe@cfmakers.com", GoogleUserID: "g-1",
		FirstName: "Jane", LastName: "Doe", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	}
	if err := st.Upsert(ctx, existing); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	eng := newTestEngine(entitledWix("wix-1"), newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	// Only the door user is missing on this row.
	req := domain.LinkRequest{WixMemberID: "wix-1", UnifiUserID: "u-1"}
	if err := eng.LinkAccounts(ctx, req, false); err != nil {
		t.Fatalf("LinkAccounts: %v", err)
	}

	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("GetByWixID: %v", err)
	}
	if row.ID != existing.ID {
		t.Errorf("linked a second row (%s) instead of updating %s", row.ID, existing.ID)
	}
	if row.UnifiUserID != "u-1" {
		t.Errorf("unifi id = %q, want u-1", row.UnifiUserID)
	}
	if row.GoogleEmail != "jdoe@cfmakers.com" {
		t.Errorf("existing Google account was clobbered: %q", row.GoogleEmail)
	}
}

func TestLinkAccounts_EmailFixNeedsApply(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(entitledWix("wix-1"), newFakeDir(), &fakeMail{}, door, st)

	req := emailMatchRequest()
	req.UnifiEmailFix = "jane.doe@example.com"
	err := eng.LinkAccounts(ctx, req, false)
	if !errors.Is(err, ErrLinkNeedsApply) {
		t.Fatalf("err = %v, want ErrLinkNeedsApply", err)
	}
	if len(door.EmailUpdates) != 0 {
		t.Errorf("read-only mode still called UniFi: %v", door.EmailUpdates)
	}
	if _, err := st.GetByWixID(ctx, "wix-1"); !errors.Is(err, store.ErrNotFound) {
		t.Error("a refused link must not write a member row")
	}
}

func TestLinkAccounts_EmailFixAppliedThenLinked(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(entitledWix("wix-1"), newFakeDir(), &fakeMail{}, door, st)

	req := emailMatchRequest()
	req.UnifiEmailFix = "jane.doe@example.com"
	if err := eng.LinkAccounts(ctx, req, true); err != nil {
		t.Fatalf("LinkAccounts: %v", err)
	}

	if len(door.EmailUpdates) != 1 || door.EmailUpdates[0] != "u-1=jane.doe@example.com" {
		t.Errorf("unifi email updates = %v, want one u-1=jane.doe@example.com", door.EmailUpdates)
	}
	if _, err := st.GetByWixID(ctx, "wix-1"); err != nil {
		t.Fatalf("member row not written: %v", err)
	}
}

// The store is only touched once UniFi has agreed, so a failed correction leaves
// the proposal to be made again rather than half-applied.
func TestLinkAccounts_UnifiFailureLeavesNoRow(t *testing.T) {
	ctx := context.Background()
	// A definitive 4xx, so retry gives up immediately.
	door, st := &fakeDoor{UpdateErr: &unifi.APIError{Op: "UpdateUserEmail", Status: 400}}, store.NewMemory()
	eng := newTestEngine(entitledWix("wix-1"), newFakeDir(), &fakeMail{}, door, st)

	req := emailMatchRequest()
	req.UnifiEmailFix = "jane.doe@example.com"
	if err := eng.LinkAccounts(ctx, req, true); err == nil {
		t.Fatal("want an error when UniFi rejects the email change")
	}
	if _, err := st.GetByWixID(ctx, "wix-1"); !errors.Is(err, store.ErrNotFound) {
		t.Error("a failed link must not write a member row")
	}
}

// Linking never reactivates UniFi itself, even for an entitled member adopting
// a deactivated door user — that's left for the reconcile loop's drift
// correction, so a read-only link succeeds instead of demanding apply mode.
func TestLinkAccounts_NeverReactivatesUnifi(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(entitledWix("wix-1"), newFakeDir(), &fakeMail{}, door, st)

	if err := eng.LinkAccounts(ctx, emailMatchRequest(), false); err != nil {
		t.Fatalf("LinkAccounts: %v", err)
	}
	if len(door.Reactivated) != 0 {
		t.Errorf("linking must never reactivate UniFi itself, got %v", door.Reactivated)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member row not written: %v", err)
	}
	if row.UnifiUserID != "u-1" {
		t.Errorf("unifi id = %q, want u-1", row.UnifiUserID)
	}
}

// A link derives the row's status from current Wix entitlement rather than
// assuming active, so adopting accounts for a member whose order has already
// lapsed doesn't misreport them as active until the next reconcile pass.
func TestLinkAccounts_DerivesStatusFromEntitlement(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	lapsed := &fakeWix{Orders: []domain.Order{{ID: "o1", Status: domain.StatusEnded, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(lapsed, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	if err := eng.LinkAccounts(ctx, emailMatchRequest(), false); err != nil {
		t.Fatalf("LinkAccounts: %v", err)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("GetByWixID: %v", err)
	}
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want suspended for an unentitled member", row.Status)
	}
}

func TestLinkExistingDependent_ConvertsManualMemberInPlace(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	manual := &domain.Member{
		GoogleEmail: "manual@cfmakers.com", FirstName: "Manual", LastName: "Member",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, manual); err != nil {
		t.Fatalf("upsert manual: %v", err)
	}
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	row, err := eng.LinkExistingDependent(ctx, sp.ID, manual.ID)
	if err != nil {
		t.Fatalf("LinkExistingDependent: %v", err)
	}
	if row.ID != manual.ID {
		t.Errorf("returned a different row (%s) than the one linked (%s)", row.ID, manual.ID)
	}
	if row.ManagedBy != domain.ManagedByFamily || row.SponsorID != sp.ID {
		t.Errorf("managed_by/sponsor_id = %q/%q, want family/%q", row.ManagedBy, row.SponsorID, sp.ID)
	}
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %q, want active (sponsor is entitled)", row.Status)
	}
	// The row must be updated in place, not duplicated.
	if all, err := st.ListAll(ctx); err != nil {
		t.Fatal(err)
	} else if len(all) != 3 {
		t.Errorf("got %d rows, want 3 (bystander + sponsor + linked dependent)", len(all))
	}
}

func TestLinkExistingDependent_SuspendedWhenSponsorUnentitled(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	manual := &domain.Member{
		GoogleEmail: "manual@cfmakers.com", FirstName: "Manual", LastName: "Member",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, manual); err != nil {
		t.Fatalf("upsert manual: %v", err)
	}
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	row, err := eng.LinkExistingDependent(ctx, sp.ID, manual.ID)
	if err != nil {
		t.Fatalf("LinkExistingDependent: %v", err)
	}
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want suspended (sponsor not entitled)", row.Status)
	}
}

func TestLinkExistingDependent_RejectsNonWixSponsor(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	notASponsor := &domain.Member{
		GoogleEmail: "other@cfmakers.com", FirstName: "Other", LastName: "Manual",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	target := &domain.Member{
		GoogleEmail: "target@cfmakers.com", FirstName: "Target", LastName: "Member",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	for _, m := range []*domain.Member{notASponsor, target} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	if _, err := eng.LinkExistingDependent(ctx, notASponsor.ID, target.ID); err == nil {
		t.Fatal("expected an error: sponsor must be ManagedByWix")
	}
}

func TestLinkExistingDependent_LapsedWixMemberGetsSponsorFallback(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	// A member whose own Wix order has lapsed — no longer in fakeWix's orders —
	// so before linking they'd be suspended, and after linking they should ride
	// on the sponsor instead of losing their Wix identity.
	lapsed := sponsorRow(t, ctx, st, "wix-lapsed", domain.StatusMemberSuspended)
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	row, err := eng.LinkExistingDependent(ctx, sp.ID, lapsed.ID)
	if err != nil {
		t.Fatalf("LinkExistingDependent: %v", err)
	}
	if row.ManagedBy != domain.ManagedByWix {
		t.Errorf("managed_by = %q, want it to stay wix (own Wix identity preserved)", row.ManagedBy)
	}
	if row.SponsorID != sp.ID {
		t.Errorf("sponsor_id = %q, want %q", row.SponsorID, sp.ID)
	}
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %q, want active (entitled via sponsor fallback)", row.Status)
	}
}

func TestLinkExistingDependent_WixMemberOwnEntitlementTakesPrecedence(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	own := sponsorRow(t, ctx, st, "wix-own", domain.StatusMemberActive)
	// Both the sponsor and the linked member have their own active order —
	// linking should still succeed (belt-and-suspenders), staying active on its
	// own entitlement.
	w := &fakeWix{Orders: []domain.Order{
		{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"},
		{Status: domain.StatusActive, BuyerMemberID: "wix-own"},
	}}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	row, err := eng.LinkExistingDependent(ctx, sp.ID, own.ID)
	if err != nil {
		t.Fatalf("LinkExistingDependent: %v", err)
	}
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %q, want active (entitled via own order)", row.Status)
	}
}

func TestLinkExistingDependent_RejectsFamilyTarget(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	otherSponsor := sponsorRow(t, ctx, st, "wix-other-sponsor", domain.StatusMemberActive)
	dependent := &domain.Member{
		GoogleEmail: "dep@cfmakers.com", FirstName: "Dep", LastName: "Endent",
		ManagedBy: domain.ManagedByFamily, SponsorID: otherSponsor.ID, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, dependent); err != nil {
		t.Fatalf("upsert dependent: %v", err)
	}
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	if _, err := eng.LinkExistingDependent(ctx, sp.ID, dependent.ID); err == nil {
		t.Fatal("expected an error: target already a family dependent of a different sponsor")
	}
}

func TestLinkExistingDependent_RejectsSelfLink(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	if _, err := eng.LinkExistingDependent(ctx, sp.ID, sp.ID); err == nil {
		t.Fatal("expected an error: a member cannot sponsor itself")
	}
}

func TestLinkAccounts_RejectsIncompleteRequests(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(entitledWix("wix-1"), newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory())

	cases := map[string]domain.LinkRequest{
		"no wix anchor":    {GoogleUserID: "g-1"},
		"nothing to link":  {WixMemberID: "wix-1"},
		"fix without user": {WixMemberID: "wix-1", GoogleUserID: "g-1", UnifiEmailFix: "a@b.com"},
	}
	for name, req := range cases {
		if err := eng.LinkAccounts(ctx, req, true); err == nil {
			t.Errorf("%s: want an error, got nil", name)
		}
	}
}
