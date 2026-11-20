// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/wix"
)

// Tests for the GOOGLE_PROVISIONING / WELCOME_EMAIL switches (issue #120).

func newSwitchedEngine(w WixClient, d Directory, m Mailer, door DoorAccess, st store.Store, noGoogle, noWelcome bool) *Engine {
	seedBystander(st)
	return New(w, d, m, door, st, discardLogger(), Options{
		WorkspaceDomain:      "cfmakers.com",
		BaseAccessPolicyID:   "policy-base",
		Now:                  func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
		NoGoogleProvisioning: noGoogle,
		NoWelcomeEmail:       noWelcome,
	})
}

func newEntitledWix() *fakeWix {
	return &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
}

// countingDir records every Directory call, so a test can assert none were
// made beyond the snapshot's read-only ListUsers.
type countingDir struct {
	*fakeDir
	calls []string
}

func (c *countingDir) CreateUser(ctx context.Context, f, l, email, pw, rec string) (string, error) {
	c.calls = append(c.calls, "CreateUser")
	return c.fakeDir.CreateUser(ctx, f, l, email, pw, rec)
}
func (c *countingDir) SetPassword(ctx context.Context, email, pw string) error {
	c.calls = append(c.calls, "SetPassword")
	return c.fakeDir.SetPassword(ctx, email, pw)
}
func (c *countingDir) SuspendUser(ctx context.Context, email string) error {
	c.calls = append(c.calls, "SuspendUser")
	return c.fakeDir.SuspendUser(ctx, email)
}
func (c *countingDir) Reactivate(ctx context.Context, email string) error {
	c.calls = append(c.calls, "Reactivate")
	return c.fakeDir.Reactivate(ctx, email)
}
func (c *countingDir) UserExists(ctx context.Context, email string) (bool, error) {
	c.calls = append(c.calls, "UserExists")
	return c.fakeDir.UserExists(ctx, email)
}
func (c *countingDir) LookupUserID(ctx context.Context, email string) (string, error) {
	c.calls = append(c.calls, "LookupUserID")
	return c.fakeDir.LookupUserID(ctx, email)
}

// Acceptance: with Google off, a sync pass provisions a new member in UniFi
// only and makes no Directory or Gmail calls for them; the snapshot doesn't
// call the missing account a problem.
func TestSwitches_GoogleOffProvisionsUnifiOnly(t *testing.T) {
	ctx := context.Background()
	dir := &countingDir{fakeDir: newFakeDir()}
	mail, door, st := &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newSwitchedEngine(newEntitledWix(), dir, mail, door, st, true, false)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 1 || sum.WelcomeSent != 0 {
		t.Errorf("provisioned=%d welcome=%d, want 1/0", sum.Provisioned, sum.WelcomeSent)
	}
	if len(dir.calls) != 0 || len(mail.Sent) != 0 {
		t.Errorf("directory calls %v, mails %v; want none", dir.calls, mail.Sent)
	}
	if len(door.Created) != 1 || door.Created[0] != "jane@personal.com" {
		t.Errorf("unifi creates = %v, want [jane@personal.com]", door.Created)
	}

	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatal(err)
	}
	if row.GoogleEmail != "" || row.GoogleUserID != "" || row.UnifiUserID == "" || !row.WelcomeSent {
		t.Errorf("row = %+v, want no Google, a UniFi id, and not welcome-pending", row)
	}

	plan := latestPlan(t, st)
	if len(plan) != 1 || !strings.Contains(plan[0].Reason, "UniFi door user only") {
		t.Errorf("plan = %+v, want one UniFi-only provision", plan)
	}

	statuses, _ := st.ListMemberStatus(ctx)
	if containsStr(statuses[row.ID].Problems, "missing_google_account") {
		t.Errorf("problems = %v, should not flag missing_google_account with Google off", statuses[row.ID].Problems)
	}

	// A second pass must not touch Google either (no welcome retry, no reset).
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(dir.calls) != 0 {
		t.Errorf("second pass directory calls %v, want none", dir.calls)
	}
}

// With Google on, the same member without an account is still a problem.
func TestSwitches_GoogleOnStillFlagsMissingGoogleAccount(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", UnifiUserID: "uid-1", FirstName: "Jane", LastName: "Smith",
		PersonalEmail: "jane@personal.com", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	eng := newSwitchedEngine(newEntitledWix(), newFakeDir(), &fakeMail{}, &fakeDoor{}, st, false, false)
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	row, _ := st.GetByWixID(ctx, "wix-1")
	statuses, _ := st.ListMemberStatus(ctx)
	if !containsStr(statuses[row.ID].Problems, "missing_google_account") {
		t.Errorf("problems = %v, want missing_google_account", statuses[row.ID].Problems)
	}
}

// With Google off, suspending and reactivating leave an existing Google account
// alone and say so in the plan.
func TestSwitches_GoogleOffLeavesExistingGoogleAccountAlone(t *testing.T) {
	ctx := context.Background()
	dir := &countingDir{fakeDir: newFakeDir()}
	door, st := &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", GoogleUserID: "gid-gone", UnifiUserID: "uid-gone",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1", UnifiUserID: "uid-1",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended, WelcomeSent: true,
	})
	w := &fakeWix{Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newSwitchedEngine(w, dir, &fakeMail{}, door, st, true, true)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 1 || sum.Reactivated != 1 {
		t.Errorf("suspended=%d reactivated=%d, want 1/1", sum.Suspended, sum.Reactivated)
	}
	if len(dir.calls) != 0 {
		t.Errorf("directory calls %v, want none", dir.calls)
	}
	if len(door.Deactivated) != 1 || len(door.Reactivated) != 1 {
		t.Errorf("unifi deactivated=%v reactivated=%v, want one each", door.Deactivated, door.Reactivated)
	}
	for _, a := range latestPlan(t, st) {
		if !strings.Contains(a.Reason, "Google account left as is") {
			t.Errorf("plan reason %q should say Google is left alone", a.Reason)
		}
	}
}

// Acceptance: with the welcome email off, no pass resets a password for a
// pending welcome, the plan doesn't list one, and a new member is not left
// welcome-pending.
func TestSwitches_WelcomeOff(t *testing.T) {
	ctx := context.Background()
	dir := &countingDir{fakeDir: newFakeDir()}
	mail, door, st := &fakeMail{}, &fakeDoor{}, store.NewMemory()
	// An already-pending member from before the switch was flipped.
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-2", GoogleEmail: "pending@cfmakers.com", GoogleUserID: "gid-2", UnifiUserID: "uid-2",
		PersonalEmail: "pending@personal.com", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: false,
	})
	w := newEntitledWix()
	w.Orders = append(w.Orders, domain.Order{ID: "o2", Status: domain.StatusActive, BuyerMemberID: "wix-2"})
	eng := newSwitchedEngine(w, dir, mail, door, st, false, true)

	for i := 0; i < 2; i++ {
		if _, err := eng.ReconcileOnce(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	if len(dir.PwReset) != 0 || len(mail.Sent) != 0 {
		t.Errorf("password resets %v, mails %v; want none", dir.PwReset, mail.Sent)
	}
	if len(dir.Created) != 1 {
		t.Errorf("google creates = %v, want the new member's account", dir.Created)
	}
	row, _ := st.GetByWixID(ctx, "wix-1")
	if !row.WelcomeSent {
		t.Error("new member left welcome-pending with the welcome email off")
	}
	for _, a := range latestPlan(t, st) {
		if a.Type == domain.ActionResendWelcome {
			t.Errorf("plan includes %+v with the welcome email off", a)
		}
	}
}

// Welcome email on but Google off: there's no Google login to deliver, so
// nothing is sent and nothing is reset, even for a member left pending from
// before Google was turned off.
func TestSwitches_WelcomeOnGoogleOffSendsNothing(t *testing.T) {
	ctx := context.Background()
	dir := &countingDir{fakeDir: newFakeDir()}
	mail, st := &fakeMail{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1", UnifiUserID: "uid-1",
		PersonalEmail: "jane@personal.com", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: false,
	})
	eng := newSwitchedEngine(newEntitledWix(), dir, mail, &fakeDoor{}, st, true, false)
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(dir.calls) != 0 || len(mail.Sent) != 0 {
		t.Errorf("directory calls %v, mails %v; want none", dir.calls, mail.Sent)
	}
}

// The dashboard's create-member form honors WELCOME_EMAIL=off too: the Google
// account the operator asked for is created, but no email is sent and the row
// is not left welcome-pending.
func TestSwitches_WelcomeOffManualMember(t *testing.T) {
	ctx := context.Background()
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	eng := newSwitchedEngine(&fakeWix{}, dir, mail, &fakeDoor{}, st, false, true)

	row, err := eng.ProvisionManual(ctx, ManualOptions{
		First: "Pat", Last: "Lee", PersonalEmail: "pat@personal.com", WithGoogle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dir.Created) != 1 || len(mail.Sent) != 0 {
		t.Errorf("google creates %v, mails %v; want one create and no mail", dir.Created, mail.Sent)
	}
	got, _ := st.GetByEmail(ctx, row.GoogleEmail)
	if !got.WelcomeSent {
		t.Error("manual member left welcome-pending with the welcome email off")
	}
}
