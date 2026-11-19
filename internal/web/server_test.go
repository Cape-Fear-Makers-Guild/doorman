// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
)

// fakeReconciler records Do/Trigger calls and reports settable Running/apply
// states. Do dispatches on op.Kind, recording into the matching slice and
// returning the matching injected error/result — one pair per Reconciler
// write, mirroring the shape of reconcile.Op's constructors.
type fakeReconciler struct {
	mu          sync.Mutex
	triggers    []reconcile.PassOptions
	running     atomic.Bool
	apply       atomic.Bool
	linkApply   atomic.Bool
	triggerNoop bool // when true, Trigger reports it started nothing (a pass was already in flight)

	links       []domain.LinkRequest
	linkErr     error
	familyLinks []domain.FamilyLinkRequest
	familyErr   error

	// manual/family member calls/errors — one slice/err pair per op kind.
	creates         []reconcile.ManualOptions
	createErr       error
	createResult    *domain.Member // returned by ProvisionManual on success; a fresh Member with an ID if nil
	dependents      []reconcile.DependentOptions
	dependentErr    error
	dependentResult *domain.Member // returned by ProvisionDependent on success; a fresh Member with an ID if nil
	linkExisting    []linkExistingCall
	linkExistingErr error
	linkExistingRes *domain.Member // returned by LinkExistingDependent on success; a fresh Member with an ID if nil
	updates         []manualUpdateCall
	updateErr       error
	deprovisions    []string
	deprovErr       error
	reactivates     []string
	reactivErr      error
	deletes         []string
	deleteErr       error
	resends         []string
	resendErr       error
	removeFamily    []string
	removeFamilyErr error
	clearUnifi      []string
	clearUnifiErr   error
	clearUnifiMany  [][]string
	clearManyResult reconcile.ClearStaleUnifiResult // copied to the op's Out
	clearManyErr    error
	diagnoseChecks  []domain.Check
	diagnoseCalls   atomic.Int32
}

type manualUpdateCall struct {
	ID  string
	Opt reconcile.ManualUpdateOptions
}

type linkExistingCall struct {
	SponsorID string
	MemberID  string
}

// Do dispatches on op.Kind. Each case records the call before checking its
// injected error, so a test can tell "the handler rejected it" (nothing
// recorded) from "it reached the runner and failed" (recorded, then errored).
func (f *fakeReconciler) Do(_ context.Context, op reconcile.Op) (*domain.Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch op.Kind {
	case reconcile.OpLinkAccounts:
		req := op.Args.(domain.LinkRequest)
		f.links = append(f.links, req)
		return nil, f.linkErr
	case reconcile.OpLinkFamily:
		req := op.Args.(domain.FamilyLinkRequest)
		f.familyLinks = append(f.familyLinks, req)
		return nil, f.familyErr
	case reconcile.OpLinkExistingDependent:
		args := op.Args.(reconcile.LinkExistingArgs)
		f.linkExisting = append(f.linkExisting, linkExistingCall{SponsorID: args.SponsorID, MemberID: args.MemberID})
		if f.linkExistingErr != nil {
			return nil, f.linkExistingErr
		}
		if f.linkExistingRes != nil {
			return f.linkExistingRes, nil
		}
		return &domain.Member{ID: args.MemberID, SponsorID: args.SponsorID, ManagedBy: domain.ManagedByFamily}, nil
	case reconcile.OpProvisionManual:
		opt := op.Args.(reconcile.ManualOptions)
		f.creates = append(f.creates, opt)
		if f.createErr != nil {
			return nil, f.createErr
		}
		if f.createResult != nil {
			return f.createResult, nil
		}
		return &domain.Member{ID: "new-member-id", FirstName: opt.First, LastName: opt.Last, PersonalEmail: opt.PersonalEmail}, nil
	case reconcile.OpProvisionDependent:
		opt := op.Args.(reconcile.DependentOptions)
		f.dependents = append(f.dependents, opt)
		if f.dependentErr != nil {
			return nil, f.dependentErr
		}
		if f.dependentResult != nil {
			return f.dependentResult, nil
		}
		return &domain.Member{ID: "new-dependent-id", FirstName: opt.First, LastName: opt.Last, SponsorID: opt.SponsorID, PersonalEmail: opt.PersonalEmail}, nil
	case reconcile.OpUpdateManual:
		args := op.Args.(reconcile.UpdateManualArgs)
		f.updates = append(f.updates, manualUpdateCall{ID: args.ID, Opt: args.Opt})
		if f.updateErr != nil {
			return nil, f.updateErr
		}
		return &domain.Member{ID: args.ID, FirstName: args.Opt.First, LastName: args.Opt.Last, PersonalEmail: args.Opt.PersonalEmail}, nil
	case reconcile.OpDeprovisionManual:
		id := op.Args.(string)
		f.deprovisions = append(f.deprovisions, id)
		if f.deprovErr != nil {
			return nil, f.deprovErr
		}
		return &domain.Member{ID: id}, nil
	case reconcile.OpReactivateManual:
		id := op.Args.(string)
		f.reactivates = append(f.reactivates, id)
		if f.reactivErr != nil {
			return nil, f.reactivErr
		}
		return &domain.Member{ID: id}, nil
	case reconcile.OpDeleteManual:
		id := op.Args.(string)
		f.deletes = append(f.deletes, id)
		if f.deleteErr != nil {
			return nil, f.deleteErr
		}
		return &domain.Member{ID: id}, nil
	case reconcile.OpRemoveFromFamily:
		id := op.Args.(string)
		f.removeFamily = append(f.removeFamily, id)
		if f.removeFamilyErr != nil {
			return nil, f.removeFamilyErr
		}
		return &domain.Member{ID: id, FirstName: "Bo", LastName: "Adams", ManagedBy: domain.ManagedByManual}, nil
	case reconcile.OpClearStaleUnifi:
		id := op.Args.(string)
		f.clearUnifi = append(f.clearUnifi, id)
		if f.clearUnifiErr != nil {
			return nil, f.clearUnifiErr
		}
		return &domain.Member{ID: id, FirstName: "Owen", LastName: "Brandt", UnifiUserID: "uid-old"}, nil
	case reconcile.OpClearStaleUnifiMany:
		args := op.Args.(reconcile.ClearStaleUnifiManyArgs)
		f.clearUnifiMany = append(f.clearUnifiMany, args.IDs)
		*args.Out = f.clearManyResult
		return nil, f.clearManyErr
	case reconcile.OpResendWelcome:
		id := op.Args.(string)
		f.resends = append(f.resends, id)
		return nil, f.resendErr
	default:
		panic(fmt.Sprintf("fakeReconciler.Do: unhandled op kind %q", op.Kind))
	}
}

func (f *fakeReconciler) removeFamilyCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.removeFamily...)
}

func (f *fakeReconciler) dependentCalls() []reconcile.DependentOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]reconcile.DependentOptions(nil), f.dependents...)
}

func (f *fakeReconciler) linkExistingCalls() []linkExistingCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]linkExistingCall(nil), f.linkExisting...)
}

func (f *fakeReconciler) createCalls() []reconcile.ManualOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]reconcile.ManualOptions(nil), f.creates...)
}

func (f *fakeReconciler) updateCalls() []manualUpdateCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]manualUpdateCall(nil), f.updates...)
}

func (f *fakeReconciler) deprovisionCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deprovisions...)
}

func (f *fakeReconciler) reactivateCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reactivates...)
}

func (f *fakeReconciler) deleteCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deletes...)
}

func (f *fakeReconciler) resendCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.resends...)
}

func (f *fakeReconciler) linkCalls() []domain.LinkRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.LinkRequest(nil), f.links...)
}

func (f *fakeReconciler) familyLinkCalls() []domain.FamilyLinkRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.FamilyLinkRequest(nil), f.familyLinks...)
}

func (f *fakeReconciler) Status() reconcile.Status {
	return reconcile.Status{
		Running:          f.running.Load(),
		ApplyEnabled:     f.apply.Load(),
		LinkApplyEnabled: f.linkApply.Load(),
	}
}

func (f *fakeReconciler) Diagnose(_ context.Context) []domain.Check {
	f.diagnoseCalls.Add(1)
	return f.diagnoseChecks
}

func (f *fakeReconciler) Trigger(po reconcile.PassOptions) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.triggers = append(f.triggers, po)
	return !f.triggerNoop
}

// calls is each triggered pass's apply flag, in order.
func (f *fakeReconciler) calls() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []bool
	for _, po := range f.triggers {
		out = append(out, po.Apply)
	}
	return out
}

// passes is each triggered pass's options, in order.
func (f *fakeReconciler) passes() []reconcile.PassOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]reconcile.PassOptions(nil), f.triggers...)
}

func newTestServer(t *testing.T) (*httptest.Server, *store.Memory) {
	t.Helper()
	return newTestServerWith(t, nil)
}

// newTestServerWith builds a test server with the given reconciler (nil = the
// read-only, dashboard-only deployment with no trigger buttons).
func newTestServerWith(t *testing.T, reconciler Reconciler) (*httptest.Server, *store.Memory) {
	t.Helper()
	st := store.NewMemory()
	srv, err := New(st, Config{Username: "admin", Password: "secret"}, reconciler, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

func TestBasicAuthRejectsMissingAndWrongCreds(t *testing.T) {
	ts, _ := newTestServer(t)

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no creds: status = %d, want 401", resp.StatusCode)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/", nil)
	req.SetBasicAuth("admin", "wrong")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password: status = %d, want 401", resp.StatusCode)
	}
}

func TestPagesRenderWithValidAuth(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	member := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1",
		UnifiUserID: "uid-1", FirstName: "Jane", LastName: "Smith",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
	}
	if err := st.Upsert(ctx, member); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot(ctx,
		[]domain.MemberStatus{{
			MemberID: member.ID, WixEntitled: true, WixOrderStatus: "ACTIVE", WixPlanName: "Maker",
			GoogleExists: true, UnifiExists: true, UnifiStatus: "ACTIVE", UnifiHasPIN: true,
			Problems: []string{"org_domain_email"}, SnapshotAt: time.Now(),
		}},
		[]domain.UnmatchedEntry{{Source: "unifi", Problem: "orphan_active_door", Label: "Stray Door", SnapshotAt: time.Now()}},
	); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), Duration: 2 * time.Second, Entitled: 1, Provisioned: 1, DryRun: true,
	}, []domain.PlannedAction{
		{Type: domain.ActionProvision, WixMemberID: "wix-new", Label: "New Comer", Email: "new@personal.com", Reason: "entitled Wix member with no account yet"},
	}); err != nil {
		t.Fatal(err)
	}

	get := func(path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.SetBasicAuth("admin", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	for _, path := range []string{"/", "/members", "/members/" + member.ID, "/families", "/problems", "/links", "/plan", "/audit", "/styleguide"} {
		resp := get(path)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status = %d, want 200", path, resp.StatusCode)
		}
	}

	resp := get("/members")
	defer resp.Body.Close()
	body := new(strings.Builder)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if !strings.Contains(body.String(), "Jane Smith") {
		t.Errorf("/members did not render the seeded member; body:\n%s", body.String())
	}

	resp2 := get("/members/does-not-exist")
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("unknown member id: status = %d, want 404", resp2.StatusCode)
	}
}

// TestPlanPageLinksActionsToMemberDetail covers issue #64: a pending action
// tied to an existing member is a link to /members/{id}; a provision action
// (no row yet, so no MemberID) renders its label as plain text instead of a
// link to nowhere.
func TestPlanPageLinksActionsToMemberDetail(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	member := &domain.Member{FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	if err := st.Upsert(ctx, member); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now(), DryRun: true}, []domain.PlannedAction{
		{Type: domain.ActionDeprovision, MemberID: member.ID, Label: "Jane Smith", Reason: "unentitled"},
		{Type: domain.ActionProvision, WixMemberID: "wix-new", Label: "New Comer", Reason: "entitled Wix member with no account yet"},
	}); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/plan", nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if !strings.Contains(string(body), `href="/members/`+member.ID+`"`) {
		t.Errorf("/plan did not link the deprovision action to its member; body:\n%s", body)
	}
	if !strings.Contains(string(body), ">New Comer<") {
		t.Errorf("/plan should still render a provision action's label; body:\n%s", body)
	}
	if strings.Contains(string(body), `href="/members/">New Comer`) {
		t.Errorf("/plan linked a provision action with no MemberID; body:\n%s", body)
	}
}

// TestAuditPageLinksMemberActionsOnly covers issue #64: a "member.*" audit row
// against a still-existing member links to its detail page; a "link.apply" row
// (whose TargetID is a Wix id, not a member id, for the tier used here) does
// not.
func TestAuditPageLinksMemberActionsOnly(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	member := &domain.Member{FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	if err := st.Upsert(ctx, member); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAuditEntry(ctx, domain.AuditEntry{Action: "member.create", TargetID: member.ID, Detail: "created manual member Jane Smith"}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAuditEntry(ctx, domain.AuditEntry{Action: "link.apply", TargetID: "wix-123", Detail: "linked Wix member Some Body"}); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/audit", nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if !strings.Contains(string(body), `href="/members/`+member.ID+`"`) {
		t.Errorf("/audit did not link the member.create row; body:\n%s", body)
	}
	if strings.Contains(string(body), `href="/members/wix-123"`) {
		t.Errorf("/audit incorrectly linked link.apply's Wix TargetID as a member; body:\n%s", body)
	}
}

// TestMemberDetailLinksToUnifiConsoleWhenConfigured covers issue #64's
// member-detail deep link: it renders only when both the member has a
// UnifiUserID and the process has a UNIFI_CONSOLE_URL configured, and omits
// it (rather than a dead link) when either is missing.
func TestMemberDetailLinksToUnifiConsoleWhenConfigured(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	withConsole := &domain.Member{FirstName: "Jane", LastName: "Smith", UnifiUserID: "uid-1", ManagedBy: domain.ManagedByManual}
	noUnifi := &domain.Member{FirstName: "No", LastName: "Unifi", ManagedBy: domain.ManagedByManual}
	if err := st.Upsert(ctx, withConsole); err != nil {
		t.Fatal(err)
	}
	if err := st.Upsert(ctx, noUnifi); err != nil {
		t.Fatal(err)
	}

	srv, err := New(st, Config{Username: "admin", Password: "secret", UnifiConsoleURL: "https://unifi.ui.com/consoles/abc123"}, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	get := func(id string) string {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+"/members/"+id, nil)
		req.SetBasicAuth("admin", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	wantHref := "href=\"https://unifi.ui.com/consoles/abc123/access/admins/users?userId=uid-1\""
	if body := get(withConsole.ID); !strings.Contains(body, wantHref) {
		t.Errorf("member with a UniFi account: missing console link; body:\n%s", body)
	}
	if body := get(noUnifi.ID); strings.Contains(body, "open in UniFi Access") {
		t.Errorf("member with no UniFi account: should render no console link; body:\n%s", body)
	}

	// Same member, no UNIFI_CONSOLE_URL configured: the link is omitted too.
	srvNoConsole, err := New(st, Config{Username: "admin", Password: "secret"}, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tsNoConsole := httptest.NewServer(srvNoConsole.Handler())
	t.Cleanup(tsNoConsole.Close)
	req, _ := http.NewRequest("GET", tsNoConsole.URL+"/members/"+withConsole.ID, nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "open in UniFi Access") {
		t.Errorf("no UNIFI_CONSOLE_URL configured: should render no console link; body:\n%s", body)
	}
}

// The column sorter is a vendored static asset served alongside htmx; make sure
// it's embedded and served (the layout <script> tag references it).
func TestStaticTableSortServed(t *testing.T) {
	ts, _ := newTestServer(t)

	req, _ := http.NewRequest("GET", ts.URL+"/static/tablesort.js", nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/tablesort.js: status = %d, want 200", resp.StatusCode)
	}
	body := new(strings.Builder)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if body.Len() == 0 {
		t.Error("GET /static/tablesort.js returned an empty body")
	}
	if !strings.Contains(body.String(), "sortable") {
		t.Errorf("tablesort.js does not look like the sorter script; body:\n%s", body.String())
	}
}

// Without a reconciler (dashboard-only), the /plan page renders but the trigger
// buttons are absent and POSTing a trigger is forbidden.
func TestPlanPageReadOnlyWithoutReconciler(t *testing.T) {
	ts, _ := newTestServer(t)
	do := func(method, path string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		req.SetBasicAuth("admin", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := new(strings.Builder)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		resp.Body.Close()
		return resp, b.String()
	}

	resp, body := do("GET", "/plan")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /plan status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(body, "Run full sync") {
		t.Errorf("dashboard-only /plan must not show trigger buttons")
	}

	resp, _ = do("POST", "/plan/reconcile")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /plan/reconcile without reconciler: status = %d, want 403", resp.StatusCode)
	}
}

// Without a reconciler (dashboard-only), POSTing /diagnostics/run is forbidden
// — mirrors TestPlanPageReadOnlyWithoutReconciler's trigger guard.
func TestDiagnosticsRunForbiddenWithoutReconciler(t *testing.T) {
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest("POST", ts.URL+"/diagnostics/run", nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /diagnostics/run without reconciler: status = %d, want 403", resp.StatusCode)
	}
}

// With a reconciler, the trigger buttons render and POSTing kicks off the pass
// with the right apply flag, returning the refreshed panel.
func TestPlanPageTriggersReconciler(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	do := func(method, path string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		req.SetBasicAuth("admin", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := new(strings.Builder)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		resp.Body.Close()
		return resp, b.String()
	}

	_, body := do("GET", "/plan")
	if !strings.Contains(body, "Run full sync") {
		t.Errorf("/plan with reconciler should show the full-reconcile button")
	}

	if resp, _ := do("POST", "/plan/check"); resp.StatusCode != http.StatusOK {
		t.Errorf("POST /plan/check status = %d, want 200", resp.StatusCode)
	}
	if resp, _ := do("POST", "/plan/reconcile"); resp.StatusCode != http.StatusOK {
		t.Errorf("POST /plan/reconcile status = %d, want 200", resp.StatusCode)
	}
	got := fr.calls()
	if len(got) != 2 || got[0] != false || got[1] != true {
		t.Errorf("trigger calls = %v, want [false true] (read-only then apply)", got)
	}
	// The read-only check isn't a mutation and shouldn't be audited; the full
	// reconcile trigger should be.
	assertOneAudit(t, st, "plan.reconcile", "", "admin")
}

// A forged or replayed cross-site POST must be rejected before it reaches the
// handler, while the dashboard's own same-origin requests still succeed.
func TestCSRFRejectsCrossOriginPOST(t *testing.T) {
	fr := &fakeReconciler{}
	ts, _ := newTestServerWith(t, fr)

	post := func(headers map[string]string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("POST", ts.URL+"/plan/check", nil)
		req.SetBasicAuth("admin", "secret")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	// A forged cross-site request: Sec-Fetch-Site says so directly.
	if resp := post(map[string]string{"Sec-Fetch-Site": "cross-site"}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site Sec-Fetch-Site: status = %d, want 403", resp.StatusCode)
	}

	// A forged request from another origin, old-browser fallback path (Origin
	// present, doesn't match Host, no Sec-Fetch-Site).
	if resp := post(map[string]string{"Origin": "https://evil.example"}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("mismatched Origin: status = %d, want 403", resp.StatusCode)
	}

	// A genuine same-origin browser request must still succeed.
	if resp := post(map[string]string{"Sec-Fetch-Site": "same-origin"}); resp.StatusCode != http.StatusOK {
		t.Errorf("same-origin Sec-Fetch-Site: status = %d, want 200", resp.StatusCode)
	}
	if resp := post(map[string]string{"Origin": ts.URL}); resp.StatusCode != http.StatusOK {
		t.Errorf("matching Origin: status = %d, want 200", resp.StatusCode)
	}
}

// A trigger that starts nothing (a pass was already in flight) shouldn't be
// audited — nothing new actually happened.
func TestPlanPageReconcileTrigger_NoopNotAudited(t *testing.T) {
	fr := &fakeReconciler{triggerNoop: true}
	ts, st := newTestServerWith(t, fr)

	status, _ := postForm(t, ts.URL, "/plan/reconcile", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	assertNoAudit(t, st)
}
