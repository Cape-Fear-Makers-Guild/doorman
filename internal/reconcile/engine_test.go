// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
)

// --- fakes ---

type fakeWix struct {
	orders  []domain.Order
	members map[string]wix.Member
}

func (f *fakeWix) ListEntitlementOrders(context.Context) ([]domain.Order, error) {
	return f.orders, nil
}
func (f *fakeWix) GetMember(_ context.Context, id string) (wix.Member, error) {
	return f.members[id], nil
}

type fakeDir struct {
	mu          sync.Mutex
	exists      map[string]bool
	created     []string
	suspended   []string
	reactivd    []string
	pwReset     []string
	googleUsers []*admin.User     // seeded return value for ListUsers, snapshot tests only
	createErr   error             // if set, CreateUser returns it without recording a create
	lookupID    map[string]string // email -> id returned by LookupUserID (adoption path)
}

func newFakeDir() *fakeDir { return &fakeDir{exists: map[string]bool{}} }

func (f *fakeDir) CreateUser(_ context.Context, _, _, email, _, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return "", f.createErr
	}
	f.exists[email] = true
	f.created = append(f.created, email)
	return "gid-" + email, nil
}
func (f *fakeDir) LookupUserID(_ context.Context, email string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.lookupID[email]; ok {
		return id, nil
	}
	return "", fmt.Errorf("no such user %s", email)
}
func (f *fakeDir) SetPassword(_ context.Context, email, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pwReset = append(f.pwReset, email)
	return nil
}
func (f *fakeDir) SuspendUser(_ context.Context, email string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suspended = append(f.suspended, email)
	return nil
}
func (f *fakeDir) Reactivate(_ context.Context, email string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactivd = append(f.reactivd, email)
	return nil
}
func (f *fakeDir) UserExists(_ context.Context, email string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exists[email], nil
}
func (f *fakeDir) ListUsers(context.Context) ([]*admin.User, error) {
	return f.googleUsers, nil
}

type fakeMail struct {
	mu   sync.Mutex
	sent []string
}

func (f *fakeMail) SendWelcome(_ context.Context, to, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, to)
	return nil
}

type fakeDoor struct {
	mu           sync.Mutex
	created      []string
	policies     []string
	deactivated  []string
	reactivated  []string
	unifiUsers   []unifi.User      // seeded return value for ListUsers, snapshot tests only
	createErr    error             // if set, CreateUser returns it without recording a create
	usersByEmail map[string]string // email -> id returned by FindUserByEmail (adoption path)
}

func (f *fakeDoor) CreateUser(_ context.Context, _, _, email string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return "", f.createErr
	}
	f.created = append(f.created, email)
	return "uid-" + email, nil
}
func (f *fakeDoor) FindUserByEmail(_ context.Context, email string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.usersByEmail[email]; ok {
		return id, true, nil
	}
	return "", false, nil
}
func (f *fakeDoor) AssignPolicy(_ context.Context, _, policyID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.policies = append(f.policies, policyID)
	return nil
}
func (f *fakeDoor) Deactivate(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deactivated = append(f.deactivated, id)
	return nil
}
func (f *fakeDoor) Reactivate(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactivated = append(f.reactivated, id)
	return nil
}
func (f *fakeDoor) ListUsers(context.Context) ([]unifi.User, error) {
	return f.unifiUsers, nil
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestEngine(w WixClient, d Directory, m Mailer, door DoorAccess, st store.Store) *Engine {
	return New(w, d, m, door, st, discardLogger(), Options{
		WorkspaceDomain:    "cfmakers.com",
		BaseAccessPolicyID: "policy-base",
		Now:                func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
	})
}

// --- tests ---

func TestReconcile_ProvisionsNewEntitledMember(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 1 {
		t.Errorf("provisioned = %d, want 1", sum.Provisioned)
	}

	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member not persisted: %v", err)
	}
	if row.GoogleEmail != "jsmith@cfmakers.com" {
		t.Errorf("google email = %q", row.GoogleEmail)
	}
	if row.UnifiUserID == "" {
		t.Errorf("unifi id not set")
	}
	if !row.WelcomeSent {
		t.Errorf("welcome should be marked sent")
	}
	if len(dir.created) != 1 || len(door.created) != 1 || len(mail.sent) != 1 {
		t.Errorf("expected 1 of each side effect: dir=%d door=%d mail=%d",
			len(dir.created), len(door.created), len(mail.sent))
	}
	if len(door.policies) != 1 || door.policies[0] != "policy-base" {
		t.Errorf("base policy not assigned: %v", door.policies)
	}
}

// The UniFi door user must carry the member's personal email, not their Google
// workspace address — that's what Wix carries, and what the audit/dashboard
// cross-reference matches on (an org-domain UniFi email is treated as stale).
func TestReconcile_UnifiUserGetsPersonalEmailNotGoogleEmail(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(door.created) != 1 || door.created[0] != "jane@personal.com" {
		t.Errorf("unifi CreateUser email = %v, want [jane@personal.com]", door.created)
	}
}

func TestReconcile_Idempotent(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ReconcileOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Second pass must not create anything new.
	if len(dir.created) != 1 {
		t.Errorf("directory creates = %d, want 1 (idempotent)", len(dir.created))
	}
	if len(door.created) != 1 {
		t.Errorf("door creates = %d, want 1 (idempotent)", len(door.created))
	}
	if len(mail.sent) != 1 {
		t.Errorf("welcome emails = %d, want 1 (idempotent)", len(mail.sent))
	}
}

func TestReconcile_DeprovisionsNoLongerEntitled(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()

	// pre-existing active Wix member, now absent from entitled set
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{orders: nil} // nobody entitled
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 1 {
		t.Errorf("suspended = %d, want 1", sum.Suspended)
	}
	if len(dir.suspended) != 1 || len(door.deactivated) != 1 {
		t.Errorf("expected google suspend + unifi deactivate")
	}
	row, _ := st.GetByEmail(ctx, "gone@cfmakers.com")
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want suspended", row.Status)
	}
}

func TestReconcile_ReactivatesSuspendedEntitled(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberSuspended, WelcomeSent: true,
	})
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1", sum.Reactivated)
	}
	if len(dir.reactivd) != 1 || len(door.reactivated) != 1 {
		t.Errorf("expected google + unifi reactivation")
	}
}

// The crucial guard: a manual active row with an empty Wix entitled set must NOT be
// deprovisioned (PLAN §11).
func TestReconcile_ManualMemberNeverDeprovisioned(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		GoogleEmail: "dana@cfmakers.com", UnifiUserID: "uid-doug",
		FirstName: "Doug", LastName: "Maker", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{orders: nil} // empty entitled set
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 {
		t.Errorf("suspended = %d, want 0 (manual member must survive)", sum.Suspended)
	}
	if len(dir.suspended) != 0 || len(door.deactivated) != 0 {
		t.Errorf("manual member must not be touched: suspended=%v deactivated=%v",
			dir.suspended, door.deactivated)
	}
	row, _ := st.GetByEmail(ctx, "dana@cfmakers.com")
	if row.Status != domain.StatusMemberActive {
		t.Errorf("manual member status = %q, want active", row.Status)
	}
}

func TestReconcile_RetriesPendingWelcome(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", PersonalEmail: "jane@personal.com",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: false,
	})
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// pending welcome should be reset + re-sent
	if len(dir.pwReset) != 1 {
		t.Errorf("password resets = %d, want 1", len(dir.pwReset))
	}
	if len(mail.sent) != 1 {
		t.Errorf("welcome emails = %d, want 1", len(mail.sent))
	}
	row, _ := st.GetByEmail(ctx, "jsmith@cfmakers.com")
	if !row.WelcomeSent {
		t.Errorf("welcome should now be marked sent")
	}
}

// A Google create that conflicts (a prior, lost-response create already succeeded)
// must adopt the existing account, not fail — otherwise no row is stored and the
// next pass provisions jsmith2, orphaning the first account (issue #25).
func TestReconcile_AdoptsGoogleAccountOnCreateConflict(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir := newFakeDir()
	dir.createErr = &googleapi.Error{Code: 409, Message: "Entity already exists."}
	dir.lookupID = map[string]string{"jsmith@cfmakers.com": "gid-existing"}
	mail, door, st := &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 1 {
		t.Errorf("provisioned = %d, want 1 (conflict must be adopted, not failed)", sum.Provisioned)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member not persisted after adoption: %v", err)
	}
	if row.GoogleUserID != "gid-existing" {
		t.Errorf("google user id = %q, want adopted gid-existing", row.GoogleUserID)
	}
}

// Same hazard on the UniFi side: a create conflict adopts the existing door user
// found by personal email rather than failing.
func TestReconcile_AdoptsUnifiAccountOnCreateConflict(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	door := &fakeDoor{
		createErr:    &unifi.APIError{Op: "CreateUser", Status: 409, Code: "CODE_USER_ALREADY_EXISTS"},
		usersByEmail: map[string]string{"jane@personal.com": "uid-existing"},
	}
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member not persisted: %v", err)
	}
	if row.UnifiUserID != "uid-existing" {
		t.Errorf("unifi user id = %q, want adopted uid-existing", row.UnifiUserID)
	}
}

// A permanent (non-transient) 4xx from a create must not be retried into an
// adoption or a success — it fails the member and counts an error.
func TestReconcile_PermanentGoogleErrorFailsFast(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir := newFakeDir()
	dir.createErr = &googleapi.Error{Code: 400, Message: "Invalid Input"}
	mail, door, st := &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 0 {
		t.Errorf("provisioned = %d, want 0", sum.Provisioned)
	}
	if sum.Errors != 1 {
		t.Errorf("errors = %d, want 1", sum.Errors)
	}
	if _, err := st.GetByWixID(ctx, "wix-1"); err == nil {
		t.Errorf("no member row should be stored on permanent failure")
	}
}
