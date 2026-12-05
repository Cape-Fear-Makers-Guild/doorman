// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/fakes"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
)

func TestPINDecision(t *testing.T) {
	adult := &domain.Waiver{ID: "w1", Age: domain.WaiverAgeAdult, PINOK: true}
	badPIN := &domain.Waiver{ID: "w2", Age: domain.WaiverAgeAdult}
	valid := waiverMatch{State: domain.WaiverStateValid, Waiver: adult}
	noPIN := &unifi.User{ID: "u1"}
	hasPIN := &unifi.User{ID: "u1", PINCode: json.RawMessage(`{"token":"x"}`)}
	pins := map[string]string{"w1": "004821"}

	for _, tc := range []struct {
		name     string
		m        waiverMatch
		door     bool
		u        *unifi.User
		pins     map[string]string
		rejected map[string]bool
		want     pinState
	}{
		{"valid waiver, no PIN", valid, true, noPIN, pins, nil, pinSet},
		{"already has a PIN", valid, true, hasPIN, pins, nil, pinNone},
		{"no door access", valid, false, noPIN, pins, nil, pinNone},
		{"no door user", valid, true, nil, pins, nil, pinNone},
		{"stale pass: no PINs", valid, true, noPIN, nil, nil, pinNone},
		{"covered as a minor", waiverMatch{State: domain.WaiverStateMinor, Waiver: adult}, true, noPIN, pins, nil, pinNone},
		{"exempt", waiverMatch{State: domain.WaiverStateExempt}, true, noPIN, pins, nil, pinNone},
		{"underage", waiverMatch{State: domain.WaiverStateUnderage, Waiver: adult}, true, noPIN, pins, nil, pinNone},
		{"no waiver", waiverMatch{State: domain.WaiverStateNone}, true, noPIN, pins, nil, pinNone},
		{"unusable PIN", waiverMatch{State: domain.WaiverStateValid, Waiver: badPIN}, true, noPIN, pins, nil, pinUnusable},
		{"unusable PIN on a stale pass", waiverMatch{State: domain.WaiverStateValid, Waiver: badPIN}, true, noPIN, nil, nil, pinUnusable},
		{"refused by UniFi", valid, true, noPIN, pins, map[string]bool{"w1": true}, pinUnusable},
		{"refused, but has a PIN now", valid, true, hasPIN, pins, map[string]bool{"w1": true}, pinNone},
		{"an older waiver was refused", valid, true, noPIN, pins, map[string]bool{"w0": true}, pinSet},
	} {
		got, out := pinDecision(tc.m, tc.door, tc.u, tc.pins, tc.rejected)
		if got != tc.want {
			t.Errorf("%s: pinDecision = %v, want %v", tc.name, got, tc.want)
		}
		if got == pinSet && out != "004821" {
			t.Errorf("%s: pin = %q", tc.name, out)
		}
	}
}

// pinEngine is waiverEngine with the fake door returned and WAIVER_PIN_SYNC
// set as given.
func pinEngine(t *testing.T, logs *bytes.Buffer, sync bool) (*Engine, *fakes.Waivers, *fakeDoor, store.Store) {
	t.Helper()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@login.com"},
		},
	}
	st := store.NewMemory()
	seedBystander(st)
	door := &fakeDoor{}
	eng := New(w, newFakeDir(), &fakeMail{}, door, st,
		slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})), Options{
			WorkspaceDomain: "cfmakers.com", BaseAccessPolicyID: "policy-base", WaiverPINSync: sync,
			Now: func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
		})
	wf := &fakes.Waivers{}
	eng.SetWaivers(wf)
	return eng, wf, door, st
}

func janeWaiver(id, pin string) waiverforever.Waiver {
	return waiverforever.Waiver{ID: id, SignedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
		First: "Jane", Last: "Smith", Email: "jane@login.com",
		DOB: waiverforever.Date{Year: 1990, Month: 2, Day: 3, OK: true}, PIN: pin}
}

// lastPlan returns the newest pass's planned actions of type typ.
func lastPlan(t *testing.T, st store.Store, typ string) []domain.PlannedAction {
	t.Helper()
	ctx := context.Background()
	runs, err := st.ListReconcileRuns(ctx, 1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	all, err := st.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.PlannedAction
	for _, a := range all {
		if a.Type == typ {
			out = append(out, a)
		}
	}
	return out
}

func TestReconcile_SetPINFromWaiver(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, door, st := pinEngine(t, &logs, false)
	wf.Waivers = []waiverforever.Waiver{janeWaiver("w-jane", "4821")}

	// WAIVER_PIN_SYNC off: provisioned, and the PIN is only planned.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	acts := lastPlan(t, st, domain.ActionSetPIN)
	if len(acts) != 1 || !strings.Contains(acts[0].Reason, "waiver w-jane") ||
		!strings.Contains(acts[0].Reason, "WITHHELD: WAIVER_PIN_SYNC is off") ||
		acts[0].Outcome != domain.OutcomeNotAttempted {
		t.Fatalf("set_pin with sync off = %+v", acts)
	}
	if len(door.PINsSet) != 0 {
		t.Fatalf("PINs set with sync off: %v", door.PINsSet)
	}

	// On: the next applied pass sets it, padded.
	eng.opt.WaiverPINSync = true
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := door.PINs[row.UnifiUserID]; got != "004821" {
		t.Fatalf("jane's PIN = %q, want 004821", got)
	}
	if acts := lastPlan(t, st, domain.ActionSetPIN); len(acts) != 1 || acts[0].Outcome != domain.OutcomeApplied {
		t.Fatalf("set_pin = %+v", acts)
	}
	entries, _ := st.ListAuditEntries(ctx, 50)
	var audited bool
	for _, e := range entries {
		if e.Action == "member.set_pin" && e.TargetID == row.ID && strings.Contains(e.Detail, "w-jane") {
			audited = true
		}
		if strings.Contains(e.Detail, "4821") {
			t.Errorf("audit entry has the PIN: %+v", e)
		}
	}
	if !audited {
		t.Errorf("no member.set_pin audit entry naming the waiver: %+v", entries)
	}

	// She has a PIN now: nothing more to do.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if acts := lastPlan(t, st, domain.ActionSetPIN); len(acts) != 0 {
		t.Fatalf("set_pin planned again: %+v", acts)
	}
	if len(door.PINsSet) != 1 {
		t.Errorf("SetPIN calls = %v, want one", door.PINsSet)
	}
	if strings.Contains(logs.String(), "4821") {
		t.Error("logs contain the PIN")
	}
}

func TestReconcile_SetPINNeverOverwrites(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, door, st := pinEngine(t, &logs, true)
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	// Jane's door user gets a PIN by hand, and then she signs.
	door.Users[0].PINCode = json.RawMessage(`{"token":"set-by-hand"}`)
	wf.Waivers = []waiverforever.Waiver{janeWaiver("w-jane", "4821")}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if acts := lastPlan(t, st, domain.ActionSetPIN); len(acts) != 0 || len(door.PINsSet) != 0 {
		t.Fatalf("set_pin for a user with a PIN: %+v, calls %v", acts, door.PINsSet)
	}
	if hasProblem(janeStatus(t, st), ProblemWaiverPINUnusable) {
		t.Error("flagged a member who has a PIN")
	}
}

func TestReconcile_RefusedPINIsFlaggedNotRetried(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, door, st := pinEngine(t, &logs, true)
	door.PINs = map[string]string{"someone-else": "004821"}
	wf.Waivers = []waiverforever.Waiver{janeWaiver("w-jane", "4821")}

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if acts := lastPlan(t, st, domain.ActionSetPIN); len(acts) != 1 || acts[0].Outcome != domain.OutcomeFailed {
		t.Fatalf("set_pin = %+v, want one failed", acts)
	}
	if !strings.Contains(strings.Join(sum.ErrorMessages, "\n"), "most likely already in use") {
		t.Errorf("errors = %v", sum.ErrorMessages)
	}
	rs, _ := st.ListWaiverPINRejections(ctx)
	if len(rs) != 1 || rs[0].WaiverID != "w-jane" || strings.Contains(rs[0].Detail, "4821") {
		t.Fatalf("rejections = %+v", rs)
	}

	// Next pass: flagged, and not tried again.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if acts := lastPlan(t, st, domain.ActionSetPIN); len(acts) != 0 {
		t.Fatalf("refused PIN planned again: %+v", acts)
	}
	js := janeStatus(t, st)
	if !hasProblem(js, ProblemWaiverPINUnusable) || !strings.Contains(js.WaiverVia, "UniFi refused") {
		t.Fatalf("jane = %+v, want waiver_pin_unusable saying UniFi refused it", js)
	}

	// A new waiver with another PIN is tried.
	newer := janeWaiver("w-jane-2", "5130")
	newer.SignedAt = newer.SignedAt.AddDate(0, 0, 10)
	wf.Waivers = append(wf.Waivers, newer)
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	row, _ := st.GetByWixID(ctx, "wix-1")
	if door.PINs[row.UnifiUserID] != "005130" {
		t.Fatalf("PINs = %v, want the newer waiver's", door.PINs)
	}
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if hasProblem(janeStatus(t, st), ProblemWaiverPINUnusable) {
		t.Error("still flagged after getting a PIN")
	}
	if strings.Contains(logs.String(), "4821") || strings.Contains(logs.String(), "5130") {
		t.Error("logs contain a PIN")
	}
}

func TestReconcile_UnusableWaiverPIN(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, door, st := pinEngine(t, &logs, true)
	wf.Waivers = []waiverforever.Waiver{janeWaiver("w-jane", "12a456")}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if acts := lastPlan(t, st, domain.ActionSetPIN); len(acts) != 0 || len(door.PINsSet) != 0 {
		t.Fatalf("set_pin for an unusable PIN: %+v", acts)
	}
	js := janeStatus(t, st)
	if !hasProblem(js, ProblemWaiverPINUnusable) || !strings.Contains(js.WaiverVia, "can't be used") {
		t.Fatalf("jane = %+v, want waiver_pin_unusable", js)
	}
}

func TestReconcile_NoPINOnStalePass(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, door, st := pinEngine(t, &logs, false)
	wf.Waivers = []waiverforever.Waiver{janeWaiver("w-jane", "4821")}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	// WaiverForever goes down: the last good pull has no PINs.
	eng.opt.WaiverPINSync = true
	wf.Hook = func(string) error { return forbidden }
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if acts := lastPlan(t, st, domain.ActionSetPIN); len(acts) != 0 || len(door.PINsSet) != 0 {
		t.Fatalf("set_pin on a stale pass: %+v", acts)
	}
}

func TestReconcile_PINGuard(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, door, st := pinEngine(t, &logs, false)
	w := eng.wix.(*fakeWix)
	const n = 7 // over MaxProvisionPerPass (5)
	for i := 2; i <= n; i++ {
		id, email := fmt.Sprintf("wix-%d", i), fmt.Sprintf("m%d@x.com", i)
		w.Orders = append(w.Orders, domain.Order{ID: fmt.Sprintf("o%d", i), Status: domain.StatusActive, BuyerMemberID: id})
		w.Members[id] = wix.Member{ID: id, FirstName: "M", LastName: fmt.Sprint(i), LoginEmail: email}
		wv := janeWaiver(fmt.Sprintf("w-%d", i), fmt.Sprintf("%06d", 100000+i))
		wv.First, wv.Last, wv.Email = "M", fmt.Sprint(i), email
		wf.Waivers = append(wf.Waivers, wv)
	}
	wf.Waivers = append(wf.Waivers, janeWaiver("w-jane", "4821"))
	if _, err := eng.Reconcile(ctx, PassOptions{Apply: true, AllowCreations: n}); err != nil {
		t.Fatal(err)
	}

	eng.opt.WaiverPINSync = true
	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.WithheldPINs != n || len(door.PINsSet) != 0 {
		t.Fatalf("withheld = %d, set = %v; want all %d withheld", sum.WithheldPINs, door.PINsSet, n)
	}
	runs, _ := st.ListReconcileRuns(ctx, 1)
	if runs[0].WithheldPINs != n {
		t.Errorf("run withheld_pins = %d", runs[0].WithheldPINs)
	}
	for _, a := range lastPlan(t, st, domain.ActionSetPIN) {
		if !strings.Contains(a.Reason, "WITHHELD: 7 door PINs planned exceeds the safety limit") {
			t.Errorf("reason = %q", a.Reason)
		}
	}
	entries, _ := st.ListAuditEntries(ctx, 50)
	var tripped bool
	for _, e := range entries {
		tripped = tripped || e.Action == AuditPINsWithheld
	}
	if !tripped {
		t.Error("no plan.pins_withheld audit entry")
	}

	// A person approves them.
	if _, err := eng.Reconcile(ctx, PassOptions{Apply: true, AllowPINs: n}); err != nil {
		t.Fatal(err)
	}
	if len(door.PINsSet) != n {
		t.Fatalf("set = %v, want %d after the override", door.PINsSet, n)
	}
}
