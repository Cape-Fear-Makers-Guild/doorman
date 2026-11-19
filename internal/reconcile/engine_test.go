// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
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
	emailUpdates []string     // "id=email" per UpdateUserEmail call (link path)
	unifiUsers   []unifi.User // seeded return value for ListUsers, snapshot tests only
	createErr    error        // if set, CreateUser returns it without recording a create
	updateErr    error        // if set, UpdateUserEmail returns it without recording
	// usersAfterConflict, if set, replaces unifiUsers when CreateUser fails with
	// createErr: the user UniFi's 409 is about, which the pre-create listing
	// didn't have (a lost-response create, or one made in the console).
	usersAfterConflict []unifi.User
	getUserErr         error       // if set, GetUser returns it (Diagnose tests)
	listErr            error       // if set, ListUsers returns it (snapshot tests)
	policyErr          error       // if set, GetAccessPolicy returns it
	policyName         string      // name returned by GetAccessPolicy
	policyChecks       int         // number of GetAccessPolicy calls
	assignErr          error       // if set, AssignPolicy returns it without recording
	ensured            [][]string  // policy ids sent by each EnsurePolicy call (the union)
	ensureErr          error       // if set, EnsurePolicy returns it
	groups             []fakeGroup // user groups, for roles
	groupsErr          error       // if set, ListUserGroups returns it
}

// fakeGroup is a UniFi user group, the ids of the door users in it, and the
// access policies assigned to the group itself (a role carries the base one).
type fakeGroup struct {
	unifi.UserGroup
	userIDs   []string
	policyIDs []string
}

func (f *fakeDoor) GetAccessPolicy(_ context.Context, id string) (unifi.AccessPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.policyChecks++
	if f.policyErr != nil {
		return unifi.AccessPolicy{}, f.policyErr
	}
	return unifi.AccessPolicy{ID: id, Name: f.policyName}, nil
}

func (f *fakeDoor) EnsurePolicy(_ context.Context, u unifi.User, policyID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ensureErr != nil {
		return f.ensureErr
	}
	f.ensured = append(f.ensured, unifi.UnionPolicyIDs(u, policyID))
	return nil
}

func (f *fakeDoor) UpdateUserEmail(_ context.Context, id, email string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return f.updateErr
	}
	f.emailUpdates = append(f.emailUpdates, id+"="+email)
	return nil
}

func (f *fakeDoor) CreateUser(_ context.Context, _, _, email string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		if f.usersAfterConflict != nil {
			f.unifiUsers = f.usersAfterConflict
		}
		return "", f.createErr
	}
	f.created = append(f.created, email)
	return "uid-" + email, nil
}
func (f *fakeDoor) AssignPolicy(_ context.Context, _, policyID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.assignErr != nil {
		return f.assignErr
	}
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
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.unifiUsers, nil
}
func (f *fakeDoor) ListUserGroups(context.Context) ([]unifi.UserGroup, error) {
	if f.groupsErr != nil {
		return nil, f.groupsErr
	}
	var out []unifi.UserGroup
	for _, g := range f.groups {
		out = append(out, g.UserGroup)
	}
	return out, nil
}
func (f *fakeDoor) ListUserGroupPolicies(_ context.Context, id string) ([]unifi.AccessPolicy, error) {
	for _, g := range f.groups {
		if g.ID == id {
			var out []unifi.AccessPolicy
			for _, p := range g.policyIDs {
				out = append(out, unifi.AccessPolicy{ID: p})
			}
			return out, nil
		}
	}
	return nil, nil
}
func (f *fakeDoor) ListUserGroupUsers(_ context.Context, id string) ([]unifi.User, error) {
	for _, g := range f.groups {
		if g.ID == id {
			var out []unifi.User
			for _, uid := range g.userIDs {
				u := unifi.User{ID: uid, Status: unifi.StatusActive}
				for _, known := range f.unifiUsers {
					if known.ID == uid {
						u = known
					}
				}
				out = append(out, u)
			}
			return out, nil
		}
	}
	return nil, nil
}
func (f *fakeDoor) GetUser(_ context.Context, _ string) (unifi.User, error) {
	return unifi.User{}, f.getUserErr
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// seedBystander stores one suspended manual member, so the empty-database
// tripwire (createGuard) doesn't withhold the creations that tests outside
// guard_test.go are about. Suspended and manual, it takes part in nothing.
func seedBystander(st store.Store) {
	_ = st.Upsert(context.Background(), &domain.Member{
		FirstName: "Bystander", LastName: "Row", PersonalEmail: "bystander@example.invalid",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberSuspended, WelcomeSent: true,
	})
}

func newTestEngine(w WixClient, d Directory, m Mailer, door DoorAccess, st store.Store) *Engine {
	seedBystander(st)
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

	sum, err := eng.ReconcileOnce(ctx, true)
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

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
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

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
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
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-unrelated"}}} // nobody entitled
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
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

// A dependent/linked member with no Google account (GoogleEmail == "" is a
// supported state — see domain.Member.GoogleEmail) must not have the Google
// Directory API called on deprovision: an empty email key renders as
// "/admin/directory/v1/users/" and 404s against the real API.
func TestReconcile_DeprovisionSkipsGoogleWhenNoGoogleAccount(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-unrelated"}}} // nobody entitled
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 1 {
		t.Errorf("suspended = %d, want 1", sum.Suspended)
	}
	if len(dir.suspended) != 0 {
		t.Errorf("google suspend calls = %v, want none for a Google-less member", dir.suspended)
	}
	if len(door.deactivated) != 1 {
		t.Errorf("expected unifi deactivate")
	}
}

// Same guard on the reactivate path.
func TestReconcile_ReactivateSkipsGoogleWhenNoGoogleAccount(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberSuspended, WelcomeSent: true,
	})
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1", sum.Reactivated)
	}
	if len(dir.reactivd) != 0 {
		t.Errorf("google reactivate calls = %v, want none for a Google-less member", dir.reactivd)
	}
	if len(door.reactivated) != 1 {
		t.Errorf("expected unifi reactivation")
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

	sum, err := eng.ReconcileOnce(ctx, true)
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

// An entitled, active member whose UniFi door user was left deactivated by
// something other than reconcile (a stale link, a manual change in the UniFi
// console) gets it restored automatically — this is the drift-correction step
// that replaced LinkAccounts' old eager reactivation.
func TestReconcile_FixesUnifiDriftForEntitledActiveMember(t *testing.T) {
	ctx := context.Background()
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "uid-1", FirstName: "Jane", LastName: "Smith", Email: "jane@personal.com", Status: "DEACTIVATED"},
	}}
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(door.reactivated) != 1 || door.reactivated[0] != "uid-1" {
		t.Errorf("unifi reactivations = %v, want one uid-1", door.reactivated)
	}
	if len(dir.reactivd) != 0 {
		t.Errorf("drift correction must not touch Google, got %v", dir.reactivd)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1", sum.Reactivated)
	}
	row, _ := st.GetByWixID(ctx, "wix-1")
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %q, want unchanged active", row.Status)
	}
}

// A member whose row is active but who is NOT entitled must not have UniFi
// reactivated even though the same unifi_inactive_drift condition is true —
// that member is handled by deprovision, not drift correction.
func TestReconcile_DoesNotReactivateUnentitledActiveMember(t *testing.T) {
	ctx := context.Background()
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "uid-1", FirstName: "Jane", LastName: "Smith", Email: "jane@personal.com", Status: "DEACTIVATED"},
	}}
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusEnded, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(door.reactivated) != 0 {
		t.Errorf("must not reactivate an unentitled member's door user, got %v", door.reactivated)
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

	sum, err := eng.ReconcileOnce(ctx, true)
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

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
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

	sum, err := eng.ReconcileOnce(ctx, true)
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
// found by personal email rather than failing, adding the base policy alongside
// the user's own instead of replacing them.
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
		createErr: &unifi.APIError{Op: "CreateUser", Status: 409, Code: "CODE_USER_ALREADY_EXISTS"},
		usersAfterConflict: []unifi.User{{ID: "uid-existing", Email: "jane@personal.com", Status: unifi.StatusActive,
			AccessPolicyIDs: []string{"policy-shop"}}},
	}
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member not persisted: %v", err)
	}
	if row.UnifiUserID != "uid-existing" {
		t.Errorf("unifi user id = %q, want adopted uid-existing", row.UnifiUserID)
	}
	if len(door.policies) != 0 {
		t.Errorf("AssignPolicy calls = %v, want none (it would replace the user's policies)", door.policies)
	}
	if len(door.ensured) == 0 || len(door.ensured[0]) != 2 {
		t.Errorf("EnsurePolicy calls = %v, want policy-shop + policy-base", door.ensured)
	}
}

// A read-only pass (apply=false) must read every system, refresh the snapshot,
// and record the plan of pending actions — but mutate nothing. Applying afterward
// must perform exactly the actions the read-only pass planned.
func TestReconcile_ReadOnlyPlansButDoesNotMutate(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	// A Wix-managed active member no longer entitled → should plan a deprovision.
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, false) // read-only
	if err != nil {
		t.Fatal(err)
	}

	// Zero mutations on any downstream system.
	if len(dir.created) != 0 || len(door.created) != 0 || len(mail.sent) != 0 ||
		len(dir.suspended) != 0 || len(door.deactivated) != 0 || len(dir.reactivd) != 0 {
		t.Errorf("read-only pass mutated something: created=%v doorCreated=%v mail=%v suspended=%v deactivated=%v",
			dir.created, door.created, mail.sent, dir.suspended, door.deactivated)
	}
	// The unentitled member must still be active (not suspended in the store).
	if row, _ := st.GetByEmail(ctx, "gone@cfmakers.com"); row.Status != domain.StatusMemberActive {
		t.Errorf("read-only pass changed member status to %q", row.Status)
	}
	// Summary reflects what *would* happen.
	if sum.Provisioned != 1 || sum.Suspended != 1 {
		t.Errorf("read-only summary: provisioned=%d suspended=%d, want 1 and 1", sum.Provisioned, sum.Suspended)
	}

	// The pass was recorded as read-only, with the plan, and the snapshot ran.
	runs, err := st.ListReconcileRuns(ctx, 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, err = %v", runs, err)
	}
	if !runs[0].DryRun {
		t.Errorf("read-only pass should be recorded with DryRun=true")
	}
	actions, err := st.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	prov, _, susp, _ := countPlan(actions)
	if prov != 1 || susp != 1 {
		t.Errorf("planned actions: provision=%d suspend=%d, want 1 and 1", prov, susp)
	}
	// Provision label enriched with the resolved Wix name, not the plan name.
	for _, a := range actions {
		if a.Type == domain.ActionProvision && a.Label != "Jane Smith" {
			t.Errorf("provision label = %q, want resolved name %q", a.Label, "Jane Smith")
		}
	}
	if statuses, _ := st.ListMemberStatus(ctx); len(statuses) == 0 {
		t.Errorf("read-only pass should still refresh the dashboard snapshot")
	}

	// Now apply: the planned actions actually happen.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(dir.created) != 1 || len(door.created) != 1 || len(dir.suspended) != 1 {
		t.Errorf("apply pass did not perform the plan: created=%v suspended=%v", dir.created, dir.suspended)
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

	sum, err := eng.ReconcileOnce(ctx, true)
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

	// The error text — not just the count — must survive into the summary and
	// the persisted run, so the dashboard can show why a pass failed (issue #51).
	if len(sum.ErrorMessages) != 1 || !strings.Contains(sum.ErrorMessages[0], "Invalid Input") {
		t.Errorf("ErrorMessages = %v, want one message containing the underlying error text", sum.ErrorMessages)
	}
	runs, err := st.ListReconcileRuns(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || len(runs[0].ErrorMessages) != 1 || runs[0].ErrorMessages[0] != sum.ErrorMessages[0] {
		t.Errorf("persisted run ErrorMessages = %v, want %v", runs[0].ErrorMessages, sum.ErrorMessages)
	}
}

func seedActiveWix(t *testing.T, st store.Store, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("wix-%d", i)
		if err := st.Upsert(context.Background(), &domain.Member{
			WixMemberID: id, GoogleEmail: id + "@cfmakers.com", UnifiUserID: "uid-" + id,
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// An empty Wix order list (bad token, outage returning 200 []) must never
// suspend everyone.
func TestReconcile_EmptyWixListWithholdsSuspensions(t *testing.T) {
	ctx := context.Background()
	dir, door, st := newFakeDir(), &fakeDoor{}, store.NewMemory()
	seedActiveWix(t, st, 3)
	eng := newTestEngine(&fakeWix{}, dir, &fakeMail{}, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || len(dir.suspended) != 0 || len(door.deactivated) != 0 {
		t.Errorf("suspended despite empty Wix list: sum=%d google=%v unifi=%v", sum.Suspended, dir.suspended, door.deactivated)
	}
	if sum.Errors == 0 || !strings.Contains(strings.Join(sum.ErrorMessages, "\n"), "withheld") {
		t.Errorf("expected a recorded 'withheld' error, got %v", sum.ErrorMessages)
	}
}

// A truncated-but-nonempty list that would suspend most members trips the
// ratio cap; a handful of genuine lapses still go through.
func TestReconcile_SuspendCap(t *testing.T) {
	ctx := context.Background()

	// 40 active, 1 entitled -> 39 planned, well over max(5, 10%) = 5.
	dir, door, st := newFakeDir(), &fakeDoor{}, store.NewMemory()
	seedActiveWix(t, st, 40)
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-0"}}}
	sum, err := newTestEngine(w, dir, &fakeMail{}, door, st).ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || len(dir.suspended) != 0 {
		t.Errorf("over-cap pass suspended %d", sum.Suspended)
	}

	// 40 active, 36 entitled -> 4 planned, under the floor of 5: applied.
	dir, door, st = newFakeDir(), &fakeDoor{}, store.NewMemory()
	seedActiveWix(t, st, 40)
	var orders []domain.Order
	for i := 0; i < 36; i++ {
		orders = append(orders, domain.Order{Status: domain.StatusActive, BuyerMemberID: fmt.Sprintf("wix-%d", i)})
	}
	sum, err = newTestEngine(&fakeWix{orders: orders}, dir, &fakeMail{}, door, st).ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 4 {
		t.Errorf("under-cap suspended = %d, want 4", sum.Suspended)
	}
}
