// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package sandbox

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// harness is a world wired to a real engine over an in-memory store, the way
// `serve --sandbox` wires it.
type harness struct {
	w   *World
	st  store.Store
	eng *reconcile.Engine
}

func newHarness(t *testing.T, sc *Scenario) *harness {
	t.Helper()
	w, err := New("test", sc, quiet())
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory()
	if _, err := w.Preload(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	set := w.Settings
	opt := reconcile.Options{
		WorkspaceDomain: set.WorkspaceDomain, BaseAccessPolicyID: set.BaseAccessPolicyID,
		WorkspaceAdminEmail: set.GoogleImpersonate, GoogleRoles: set.GoogleRoles, Now: w.Clock.Now,
	}
	if set.WaiverPINSync != nil {
		opt.WaiverPINSync = *set.WaiverPINSync
	}
	if set.MaxProvisionPerPass != nil {
		opt.MaxProvisionPerPass = *set.MaxProvisionPerPass
	}
	eng := reconcile.New(w.Wix, w.Google, w.Mail, w.Door, st, quiet(), opt)
	if w.WaiversOn() {
		eng.SetWaivers(w.Waivers)
	}
	return &harness{w: w, st: st, eng: eng}
}

func load(t *testing.T, name string) *Scenario {
	t.Helper()
	sc, err := Load(name)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

// pass runs one pass and returns its plan's action types, sorted.
func (h *harness) pass(t *testing.T, apply bool) (reconcile.Summary, []string) {
	t.Helper()
	ctx := context.Background()
	sum, err := h.eng.ReconcileOnce(ctx, apply)
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	runs, err := h.st.ListReconcileRuns(ctx, 1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("no run recorded: %v", err)
	}
	acts, err := h.st.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, a := range acts {
		types = append(types, a.Type+":"+a.Label)
	}
	sort.Strings(types)
	return sum, types
}

func has(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// Every built-in scenario loads, and its first check pass runs cleanly.
func TestBuiltinScenarios_FirstPass(t *testing.T) {
	for _, name := range Builtin() {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, load(t, name))
			sum, plan := h.pass(t, false)
			for _, e := range sum.ErrorMessages {
				// first-deploy exists to trip the creation guard, and
				// wix-anomalies to feed the pass Wix data it can't trust.
				if !strings.Contains(e, "withheld by safety guard") &&
					!(name == "wix-anomalies" && (strings.HasPrefix(e, reconcile.UnknownStatusError) ||
						strings.HasPrefix(e, reconcile.BadEndDateError))) {
					t.Errorf("error: %s", e)
				}
			}
			t.Logf("plan: %v", plan)
		})
	}
}

// The default scenario sets up what its description promises: a new sign-up,
// a lapsed member still active (and their family dependent), a missing base
// policy, a role member to create, and the expected problems.
func TestDefaultScenario_PlanAndProblems(t *testing.T) {
	h := newHarness(t, load(t, "default"))
	_, plan := h.pass(t, false)
	for _, want := range []string{
		"provision:Mateo Alvarez",
		"deprovision:Iris Yamamoto",
		"deprovision:Tess Yamamoto",
		"fix_unifi_policy:Lena Kovac",
		"provision_role:Priya Shah",
	} {
		if !has(plan, want) {
			t.Errorf("plan lacks %q: %v", want, plan)
		}
	}
	for _, unwanted := range []string{"deprovision:Alice", "deprovision:Bob", "deprovision:Carol", "deprovision:Frank"} {
		if has(plan, unwanted) {
			t.Errorf("plan has %q: %v", unwanted, plan)
		}
	}
	ctx := context.Background()
	statuses, _ := h.st.ListMemberStatus(ctx)
	members, _ := h.st.ListAll(ctx)
	problems := map[string][]string{}
	for _, m := range members {
		problems[m.FirstName+" "+m.LastName] = statuses[m.ID].Problems
	}
	for who, code := range map[string]string{
		"Alice Nguyen":   "wix_ending_soon",
		"Dave Santos":    "no_access_method",
		"Erin Johanssen": "org_domain_email",
		"Haruto Kim":     "google_suspended_drift",
		"Iris Yamamoto":  "unentitled_still_active",
	} {
		found := false
		for _, p := range problems[who] {
			found = found || p == code
		}
		if !found {
			t.Errorf("%s problems = %v, want %s", who, problems[who], code)
		}
	}

	unmatched, _ := h.st.ListUnmatched(ctx)
	got := map[string]bool{}
	for _, u := range unmatched {
		got[u.Source+"/"+u.Problem+"/"+u.Label] = true
	}
	for _, want := range []string{
		"wix/entitled_not_provisioned/Mateo Alvarez",
		"wix/wix_canceled_unlinked/Uma Patel",
		"unifi/orphan_active_door/Quinn Doyle",
		"google/orphan_account/Ruth Byrne",
	} {
		if !got[want] {
			t.Errorf("unmatched lacks %s: %v", want, got)
		}
	}
}

// A sync pass on the default world converges it: the next check plans
// nothing left to do but what needs a person (the Links candidate, Sam Lee).
func TestDefaultScenario_SyncConverges(t *testing.T) {
	h := newHarness(t, load(t, "default"))
	sum, _ := h.pass(t, true)
	if sum.Errors != 0 {
		t.Fatalf("sync errors: %v", sum.ErrorMessages)
	}
	if len(h.w.Mail.Outbox) == 0 {
		t.Error("no welcome email captured for the new sign-up")
	}
	_, plan := h.pass(t, false)
	for _, p := range plan {
		t.Errorf("still planned after a sync: %s", p)
	}
}

// The empty-database tripwire withholds every creation in first-deploy.
func TestFirstDeployScenario_GuardWithholds(t *testing.T) {
	h := newHarness(t, load(t, "first-deploy"))
	sum, _ := h.pass(t, true)
	if sum.Provisioned != 0 || sum.WithheldCreations == 0 {
		t.Errorf("provisioned=%d withheld=%d, want everything withheld", sum.Provisioned, sum.WithheldCreations)
	}
	if len(h.w.Google.Created)+len(h.w.Door.Created) != 0 {
		t.Errorf("created accounts on an empty database: google=%v door=%v", h.w.Google.Created, h.w.Door.Created)
	}
}

// Advancing the clock past an order's end date makes the member lapse.
func TestClockAdvance_LapsesMember(t *testing.T) {
	h := newHarness(t, load(t, "default"))
	if _, plan := h.pass(t, false); has(plan, "deprovision:Alice Nguyen") {
		t.Fatal("Alice lapsed before her end date")
	}
	if _, err := h.w.SandboxAction(context.Background(), "clock-advance", url.Values{"days": {"6"}}); err != nil {
		t.Fatal(err)
	}
	if _, plan := h.pass(t, false); !has(plan, "deprovision:Alice Nguyen") {
		t.Errorf("Alice not deprovisioned after her end date: %v", plan)
	}
}

// Every /sandbox control changes the world the next pass reads.
func TestControls(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, load(t, "empty"))
	act := func(action string, kv ...string) string {
		t.Helper()
		f := url.Values{}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		msg, err := h.w.SandboxAction(ctx, action, f)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return msg
	}

	act("wix-signup", "first", "Zed", "last", "Zimmer", "email", "zed@example.com")
	seedRow(t, h.st) // past the empty-database tripwire
	if sum, _ := h.pass(t, true); sum.Provisioned != 1 {
		t.Fatalf("sign-up not provisioned: %+v", sum)
	}
	v := h.w.SandboxView(ctx)
	if len(v.Welcome) != 1 || v.Welcome[0].TempPassword == "" {
		t.Errorf("welcome outbox = %+v", v.Welcome)
	}
	if len(v.Google) != 1 || len(v.Door) != 1 {
		t.Fatalf("google=%v door=%v, want the new member in both", v.Google, v.Door)
	}

	act("wix-order", "order", v.Orders[0].ID, "status", "ENDED", "ends_in_days", "-1")
	if _, plan := h.pass(t, false); !has(plan, "deprovision:Zed Zimmer") {
		t.Errorf("ended order not deprovisioned: %v", plan)
	}

	door := v.Door[0]
	act("door-status", "id", door.ID, "status", "DEACTIVATED")
	act("group-toggle", "user", door.ID, "group", v.Groups[0].ID)
	act("group-toggle", "user", door.ID, "group", v.Groups[0].ID)
	act("google-suspend", "email", v.Google[0].Email, "suspended", "true")
	act("google-add", "email", "someone@sandbox.example")
	act("door-add", "first", "Orphan", "group", v.Groups[0].ID)
	v = h.w.SandboxView(ctx)
	if len(v.Google) != 2 || !v.Google[1].Suspended && !v.Google[0].Suspended {
		t.Errorf("google = %+v", v.Google)
	}
	if len(v.Door) != 2 || v.Groups[0].Members != 1 {
		t.Errorf("door = %+v groups = %+v", v.Door, v.Groups)
	}

	act("reset")
	if v := h.w.SandboxView(ctx); len(v.Orders)+len(v.Google)+len(v.Door)+len(v.Calls)+len(v.Welcome) != 0 {
		t.Errorf("reset left %+v", v)
	}
}

func seedRow(t *testing.T, st store.Store) {
	t.Helper()
	if err := st.Upsert(context.Background(), &domain.Member{FirstName: "Seed", LastName: "Row",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberSuspended, WelcomeSent: true}); err != nil {
		t.Fatal(err)
	}
}

// Injected failures fail the matching calls, and clear when set back to ok.
func TestFaults(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, load(t, "default"))
	if err := h.w.SetFault("wix", "zero_orders"); err != nil {
		t.Fatal(err)
	}
	sum, _ := h.pass(t, true)
	if sum.Suspended != 0 || sum.WithheldSuspensions == 0 {
		t.Errorf("zero Wix orders: suspended=%d withheld=%d, want the mass-suspension guard to hold", sum.Suspended, sum.WithheldSuspensions)
	}
	_ = h.w.SetFault("wix", "ok")

	if err := h.w.SetFault("google", "conflict"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.w.Google.CreateUser(ctx, "A", "B", "ab@sandbox.example", "pw", ""); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("create under conflict = %v, want a 409", err)
	}
	if _, err := h.w.Google.ListUsers(ctx); err != nil {
		t.Errorf("conflict mode failed a listing: %v", err)
	}
	if err := h.w.SetFault("unifi", "bogus"); err == nil {
		t.Error("unknown mode accepted")
	}
	if err := h.w.SetFault("unifi", "error"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.w.Door.ListUsers(ctx); err == nil {
		t.Error("unifi error mode let a call through")
	}
	if calls := h.w.Calls.Calls(); len(calls) == 0 || calls[0].Err == "" {
		t.Errorf("call log missing the failed call: %+v", calls[:1])
	}
}

// Mirroring a database a sync pass converged gives a world the next pass
// agrees with: nothing to do.
func TestMirror_RoundTrip(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, load(t, "default"))
	if sum, _ := h.pass(t, true); sum.Errors != 0 {
		t.Fatal(sum.ErrorMessages)
	}
	h.pass(t, false) // refresh the snapshot after the sync

	sc, err := Mirror(ctx, h.st, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if sc.Settings.WorkspaceDomain != DefaultDomain {
		t.Errorf("mirrored domain = %q, want the members' own %q", sc.Settings.WorkspaceDomain, DefaultDomain)
	}
	w2, err := New(MirrorScenario, sc, quiet())
	if err != nil {
		t.Fatal(err)
	}
	set := w2.Settings
	eng := reconcile.New(w2.Wix, w2.Google, w2.Mail, w2.Door, h.st, quiet(), reconcile.Options{
		WorkspaceDomain: set.WorkspaceDomain, BaseAccessPolicyID: set.BaseAccessPolicyID,
		WorkspaceAdminEmail: set.GoogleImpersonate, GoogleRoles: []string{"Intern"}, Now: w2.Clock.Now,
	})
	h2 := &harness{w: w2, st: h.st, eng: eng}
	_, plan := h2.pass(t, false)
	for _, p := range plan {
		t.Errorf("mirror world still plans: %s", p)
	}
}

func TestMirror_EmptyDatabase(t *testing.T) {
	if _, err := Mirror(context.Background(), store.NewMemory(), Settings{}); err == nil {
		t.Error("mirrored an empty database")
	}
}

// Preload refuses to stack scenario rows on an existing database.
func TestPreload_OnlyIntoEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	w, err := New("default", load(t, "default"), quiet())
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory()
	seedRow(t, st)
	if n, err := w.Preload(ctx, st); err != nil || n != 0 {
		t.Errorf("preload into a non-empty db = %d, %v; want 0, nil", n, err)
	}
}

func TestParse_Errors(t *testing.T) {
	for name, raw := range map[string]string{
		"unknown field":   `{"peeple": []}`,
		"bad clock":       `{"clock": "tomorrow"}`,
		"unknown group":   `{"people": [{"first": "A", "last": "B", "unifi": {"groups": ["Nope"]}}]}`,
		"unknown sponsor": `{"people": [{"first": "A", "last": "B", "member": {"sponsor": "nobody"}}]}`,
		"duplicate":       `{"people": [{"first": "A", "last": "B"}, {"first": "A", "last": "B"}]}`,
		"bad status":      `{"people": [{"first": "A", "last": "B", "wix": {"status": "MAYBE"}}]}`,
		"bad access":      `{"people": [{"first": "A", "last": "B", "unifi": {"access": "telepathy"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			sc, err := Parse([]byte(raw))
			if err == nil {
				_, err = New("bad", sc, quiet())
			}
			if err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestClock(t *testing.T) {
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := NewClock(start)
	if d := c.Now().Sub(start); d < 0 || d > time.Minute {
		t.Errorf("clock starts %v from its start", d)
	}
	c.Advance(48 * time.Hour)
	if d := c.Now().Sub(start); d < 48*time.Hour {
		t.Errorf("advance: %v", d)
	}
	c.Reset()
	if d := c.Now().Sub(start); d > time.Minute {
		t.Errorf("reset: %v", d)
	}
}

func TestDefaultGoogleEmail(t *testing.T) {
	if got := defaultGoogleEmail("Mary-Jo", "O'Neil", "x.org"); got != "moneil@x.org" {
		t.Errorf("got %q", got)
	}
}

// An ACTIVE order the clock carries past its end date stays entitled until
// someone decides: renewing moves the end date into the future, canceling
// lapses the member on the next pass.
func TestOverdue_AskThenRenewOrCancel(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, load(t, "empty"))
	seedRow(t, h.st)
	act := func(action string, f url.Values) string {
		t.Helper()
		msg, err := h.w.SandboxAction(ctx, action, f)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return msg
	}
	act("wix-signup", url.Values{"first": {"Ann"}, "last": {"Adams"}, "ends_in_days": {"2"}})
	act("wix-signup", url.Values{"first": {"Ben"}, "last": {"Brown"}, "ends_in_days": {"2"}})
	act("wix-signup", url.Values{"first": {"Cat"}, "last": {"Cole"}}) // open-ended: never overdue
	if sum, _ := h.pass(t, true); sum.Provisioned != 3 {
		t.Fatalf("provisioned %d, want 3", sum.Provisioned)
	}

	msg := act("clock-advance", url.Values{"days": {"3"}})
	if !strings.Contains(msg, "2 active order(s) passed their end date") {
		t.Errorf("advance message = %q", msg)
	}
	v := h.w.SandboxView(ctx)
	if len(v.Overdue) != 2 {
		t.Fatalf("overdue = %+v, want Ann and Ben", v.Overdue)
	}
	// Undecided: still ACTIVE, so nobody lapses.
	if _, plan := h.pass(t, false); has(plan, "deprovision") {
		t.Errorf("an undecided overdue order lapsed: %v", plan)
	}

	act("wix-overdue", url.Values{"order": {v.Overdue[0].ID}, "choice": {"renew-month"}}) // Ann
	act("wix-overdue", url.Values{"order": {v.Overdue[1].ID}, "choice": {"cancel"}})      // Ben
	v = h.w.SandboxView(ctx)
	if len(v.Overdue) != 0 {
		t.Errorf("still overdue: %+v", v.Overdue)
	}
	for _, o := range v.Orders {
		switch o.Name {
		case "Ann Adams":
			if o.Status != "ACTIVE" || !o.EndDate.After(h.w.Clock.Now()) {
				t.Errorf("Ann after renewing: %s until %v", o.Status, o.EndDate)
			}
		case "Ben Brown":
			if o.Status != "CANCELED" {
				t.Errorf("Ben after canceling: %s", o.Status)
			}
		}
	}
	_, plan := h.pass(t, false)
	if !has(plan, "deprovision:Ben Brown") || has(plan, "deprovision:Ann Adams") || has(plan, "deprovision:Cat Cole") {
		t.Errorf("plan = %v, want only Ben to lapse", plan)
	}
	if _, err := h.w.SandboxAction(ctx, "wix-overdue", url.Values{"choice": {"cancel"}}); err == nil {
		t.Error("resolving with nothing overdue succeeded")
	}
}

// "All of them" settles every overdue order at once, and a long jump renews
// by as many periods as it takes to reach the future.
func TestOverdue_RenewAllAfterLongJump(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, load(t, "empty"))
	for _, n := range []string{"Ann", "Ben"} {
		if _, err := h.w.Signup(n, "X", "", "", ptr(1)); err != nil {
			t.Fatal(err)
		}
	}
	h.w.Clock.Advance(100 * 24 * time.Hour)
	if _, err := h.w.SandboxAction(ctx, "wix-overdue", url.Values{"choice": {"renew-month"}}); err != nil {
		t.Fatal(err)
	}
	now := h.w.Clock.Now()
	for _, o := range h.w.SandboxView(ctx).Orders {
		if !o.EndDate.After(now) || o.EndDate.After(now.AddDate(0, 1, 1)) {
			t.Errorf("%s ends %v, want within a month after %v", o.Name, o.EndDate, now)
		}
	}
}

func ptr(n int) *int { return &n }

func TestWaiversScenario_Matches(t *testing.T) {
	h := newHarness(t, load(t, "waivers"))
	if !h.w.WaiversOn() {
		t.Fatal("waivers scenario doesn't turn waivers on")
	}
	ctx := context.Background()
	h.pass(t, false)
	rows, err := h.st.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	statuses, err := h.st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		st := statuses[r.ID]
		got[r.FirstName+" "+r.LastName] = st.WaiverState + " " + st.WaiverID
	}
	for name, want := range map[string]string{
		"Alice Nguyen": "valid waiver-alice-nguyen",
		"Bob Okafor":   "valid waiver-bob-okafor",
		"Carol Petrov": "none ",
		"Dana Reyes":   "underage waiver-dana-reyes",
		"Evan Cole":    "underage waiver-evan-cole",
		"Sam Fox":      "valid waiver-sam-fox",
		"Pat Fox":      "valid waiver-pat-fox",
		"Kid Fox":      "minor waiver-sam-fox",
		"Max Fox":      "minor waiver-sam-fox",
		"Lee Grant":    "valid waiver-lee-grant",
		"Jo Grant":     "none ",
		"Oscar Reyes":  "valid waiver-oscar-reyes",
		"Rita Moss":    "none ",
		"Uma Lin":      "none ",
		"John Smith":   "none ",
		"Nia Hart":     "none ",
		"Lia Grant":    "none ",
		"Ned Park":     "none ",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}

	// Problems: active members who need a waiver, never the suspended one.
	problems := map[string][]string{}
	for _, r := range rows {
		for _, p := range statuses[r.ID].Problems {
			if strings.Contains(p, "waiver") || p == "minor_now_adult" {
				problems[p] = append(problems[p], r.FirstName+" "+r.LastName)
			}
		}
	}
	for code, want := range map[string]string{
		"missing_waiver":  "Carol Petrov, Jo Grant, John Smith, Lia Grant, Nia Hart, Rita Moss, Uma Lin",
		"underage_waiver": "Dana Reyes, Evan Cole",
		"minor_now_adult": "Max Fox",
	} {
		sort.Strings(problems[code])
		if got := strings.Join(problems[code], ", "); got != want {
			t.Errorf("%s = %s, want %s", code, got, want)
		}
	}

	snap, err := h.st.LoadWaivers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range snap.Waivers {
		if w.ID == "waiver-uma-lin" {
			t.Error("a revoked waiver was stored")
		}
		if w.ID == "waiver-sam-fox" && (len(w.Minors) != 2 || w.Minors[0].Adult || !w.Minors[1].Adult) {
			t.Errorf("sam's minors = %+v, want Max (only) now adult", w.Minors)
		}
	}

	// Unmatched entries and suggestions: Jon's waiver for John, Leah for Lia.
	ss, err := h.st.ListWaiverSuggestions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]string{}
	for _, r := range rows {
		byName[r.ID] = r.FirstName + " " + r.LastName
	}
	suggested := map[string]string{}
	for _, s := range ss {
		if s.Kind == domain.WaiverSuggestName {
			suggested[s.WaiverID+"/"+s.MinorName] = byName[s.MemberID]
		}
	}
	if suggested["waiver-jon-smith-waiver/"] != "John Smith" || suggested["waiver-lee-grant/Leah Grant"] != "Lia Grant" {
		t.Errorf("suggestions = %v", suggested)
	}

	// Linking both and exempting Nia clears their problems.
	idOf := map[string]string{}
	for id, n := range byName {
		idOf[n] = id
	}
	for _, l := range []domain.WaiverLink{
		{MemberID: idOf["John Smith"], WaiverID: "waiver-jon-smith-waiver"},
		{MemberID: idOf["Lia Grant"], WaiverID: "waiver-lee-grant", MinorName: "Leah Grant"},
	} {
		if err := h.st.LinkWaiver(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.st.ExemptFromWaiver(ctx, domain.WaiverExemption{MemberID: idOf["Nia Hart"], Reason: "staff"}); err != nil {
		t.Fatal(err)
	}
	h.pass(t, false)
	statuses, _ = h.st.ListMemberStatus(ctx)
	for name, want := range map[string]string{"John Smith": "valid", "Lia Grant": "minor", "Nia Hart": "exempt"} {
		st := statuses[idOf[name]]
		if st.WaiverState != want || len(st.Problems) > 0 && strings.Contains(strings.Join(st.Problems, ","), "waiver") {
			t.Errorf("%s after link/exempt = %s %v", name, st.WaiverState, st.Problems)
		}
	}

	// A WaiverForever outage keeps the last good pull.
	if err := h.w.SetFault("waiverforever", "shrink"); err != nil {
		t.Fatal(err)
	}
	sum, _ := h.pass(t, false)
	if !strings.Contains(strings.Join(sum.ErrorMessages, "\n"), "waiverforever pull withheld") {
		t.Errorf("errors = %v, want the short pull withheld", sum.ErrorMessages)
	}
	if after, _ := h.st.LoadWaivers(ctx); len(after.Waivers) != len(snap.Waivers) {
		t.Errorf("stored %d waivers after a withheld pull, want %d", len(after.Waivers), len(snap.Waivers))
	}
}

// The waiver-pins scenario does what its description promises.
func TestWaiverPinsScenario(t *testing.T) {
	h := newHarness(t, load(t, "waiver-pins"))
	ctx := context.Background()

	_, plan := h.pass(t, false)
	var pins []string
	for _, a := range plan {
		if strings.HasPrefix(a, "set_pin:") {
			pins = append(pins, strings.TrimPrefix(a, "set_pin:"))
		}
	}
	if got := strings.Join(pins, ", "); got != "Alice Nguyen, Dana Reyes, Sam Fox" {
		t.Fatalf("check pass plans PINs for %q", got)
	}
	unusable := func() string {
		rows, _ := h.st.ListAll(ctx)
		statuses, _ := h.st.ListMemberStatus(ctx)
		var out []string
		for _, r := range rows {
			if slices.Contains(statuses[r.ID].Problems, reconcile.ProblemWaiverPINUnusable) {
				out = append(out, r.FirstName)
			}
		}
		sort.Strings(out)
		return strings.Join(out, ", ")
	}
	if got := unusable(); got != "Bob" {
		t.Errorf("waiver_pin_unusable = %q, want Bob", got)
	}

	// A full sync adds Eve, and four PINs trip the guard (limit 3).
	sum, _ := h.pass(t, true)
	if sum.WithheldPINs != 4 || len(h.w.Door.PINsSet) != 0 {
		t.Fatalf("withheld = %d, set = %v; want 4 withheld", sum.WithheldPINs, h.w.Door.PINsSet)
	}

	// The override: three set, Dana's refused (Carol has it).
	sum, err := h.eng.Reconcile(ctx, reconcile.PassOptions{Apply: true, AllowPINs: 4})
	if err != nil {
		t.Fatal(err)
	}
	pinOf := map[string]string{}
	for _, u := range h.w.Door.Users {
		if pin, ok := h.w.Door.PINs[u.ID]; ok {
			pinOf[u.FirstName] = pin
		}
	}
	for name, want := range map[string]string{"Alice": "004821", "Sam": "001357", "Eve": "008642", "Carol": "246810"} {
		if pinOf[name] != want {
			t.Errorf("%s's PIN = %q, want %q", name, pinOf[name], want)
		}
	}
	if _, ok := pinOf["Dana"]; ok || !strings.Contains(strings.Join(sum.ErrorMessages, "\n"), "most likely already in use") {
		t.Errorf("Dana = %q, errors = %v; want her PIN refused", pinOf["Dana"], sum.ErrorMessages)
	}

	_, plan = h.pass(t, true)
	if has(plan, "set_pin:") {
		t.Errorf("PINs still planned: %v", plan)
	}
	if got := unusable(); got != "Bob, Dana" {
		t.Errorf("waiver_pin_unusable = %q, want Bob, Dana", got)
	}
}

// The wix-anomalies scenario does what its description promises: an unknown
// order status withholds every suspension (here two, under the mass limit)
// while provisioning goes ahead, and the bad end date is recorded but keeps
// Carl's access. Once Lena's order is ACTIVE again, Gus's suspension applies.
func TestWixAnomaliesScenario(t *testing.T) {
	h := newHarness(t, load(t, "wix-anomalies"))
	sum, plan := h.pass(t, true)
	if sum.Suspended != 0 || sum.WithheldSuspensions != 2 || sum.Provisioned != 1 {
		t.Errorf("suspended=%d withheld=%d provisioned=%d, want 0/2/1",
			sum.Suspended, sum.WithheldSuspensions, sum.Provisioned)
	}
	if has(plan, "deprovision:Carl") {
		t.Errorf("plan %v suspends Carl; a bad end date should read as open-ended", plan)
	}
	msgs := strings.Join(sum.ErrorMessages, "\n")
	for _, want := range []string{"order-lena-ortiz:SUSPENDED_BY_WIX", `order-carl-jensen:"31/12/2026"`} {
		if !strings.Contains(msgs, want) {
			t.Errorf("errors %q don't name %s", msgs, want)
		}
	}

	if _, err := h.w.SetOrderStatus("order-lena-ortiz", "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	sum, _ = h.pass(t, true)
	if sum.Suspended != 1 || sum.WithheldSuspensions != 0 {
		t.Errorf("after fixing Lena's order: suspended=%d withheld=%d, want 1/0", sum.Suspended, sum.WithheldSuspensions)
	}
}
