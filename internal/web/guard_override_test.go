// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// Tests for overriding a safety guard from the Plan page (issue #114).

func saveGuardedRun(t *testing.T, st interface {
	SaveReconcileRun(context.Context, domain.ReconcileRun, []domain.PlannedAction) error
}, creations, suspensions int) {
	t.Helper()
	run := domain.ReconcileRun{
		StartedAt: time.Now().Add(-time.Minute), DryRun: true, Errors: 1,
		WithheldCreations: creations, WithheldSuspensions: suspensions,
	}
	if creations > 0 {
		run.ErrorMessages = append(run.ErrorMessages,
			reconcile.CreateGuardError+": the members database is empty but 84 members would be created")
	}
	if suspensions > 0 {
		run.ErrorMessages = append(run.ErrorMessages,
			reconcile.SuspendGuardError+": 12 suspensions planned exceeds the safety limit of 5 (of 40 active members)")
	}
	if err := st.SaveReconcileRun(context.Background(), run, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPlanPanel_OffersOverrideForWithheldActions(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	saveGuardedRun(t, st, 84, 12)

	status, body := getBody(t, ts.URL, "/plan")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	for _, want := range []string{
		"A safety guard withheld changes",
		"the members database is empty but 84 members would be created",
		"Apply 84 withheld creations anyway",
		`hx-vals="{&#34;creations&#34;:&#34;84&#34;}"`,
		"Apply 12 withheld suspensions anyway",
		`hx-vals="{&#34;suspensions&#34;:&#34;12&#34;}"`,
		"hx-confirm=",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("plan page missing %q", want)
		}
	}
}

func TestPlanPanel_NoOverrideWithoutWithheldOrRunner(t *testing.T) {
	t.Run("nothing withheld", func(t *testing.T) {
		ts, st := newTestServerWith(t, &fakeReconciler{})
		saveGuardedRun(t, st, 0, 0)
		if _, body := getBody(t, ts.URL, "/plan"); strings.Contains(body, "safety guard withheld") {
			t.Error("guard notice shown with nothing withheld")
		}
	})
	t.Run("viewer mode", func(t *testing.T) {
		ts, st := newTestServerWith(t, nil)
		saveGuardedRun(t, st, 84, 0)
		_, body := getBody(t, ts.URL, "/plan")
		if !strings.Contains(body, "safety guard withheld") {
			t.Error("viewer mode should still explain what was withheld")
		}
		if strings.Contains(body, "/plan/override") {
			t.Error("viewer mode can't run passes, so it mustn't offer the override")
		}
	})
}

func TestPlanOverride_TriggersPassAndAudits(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)

	status, _ := postForm(t, ts.URL, "/plan/override", url.Values{"creations": {"84"}})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	got := fr.passes()
	want := reconcile.PassOptions{Apply: true, AllowCreations: 84}
	if len(got) != 1 || got[0] != want {
		t.Errorf("passes = %+v, want [%+v]", got, want)
	}
	entries, err := st.ListAuditEntries(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Action != "plan.override" || !strings.Contains(entries[0].Detail, "up to 84 creations") {
		t.Errorf("audit = %+v, want one plan.override naming 84 creations", entries)
	}

	if status, _ := postForm(t, ts.URL, "/plan/override", url.Values{"suspensions": {"12"}}); status != http.StatusOK {
		t.Fatalf("suspensions status = %d", status)
	}
	if got := fr.passes(); len(got) != 2 || got[1] != (reconcile.PassOptions{Apply: true, AllowSuspensions: 12}) {
		t.Errorf("passes = %+v, want a second pass allowing 12 suspensions", got)
	}

	if status, _ := postForm(t, ts.URL, "/plan/override", url.Values{"pins": {"31"}}); status != http.StatusOK {
		t.Fatalf("pins status = %d", status)
	}
	if got := fr.passes(); len(got) != 3 || got[2] != (reconcile.PassOptions{Apply: true, AllowPINs: 31}) {
		t.Errorf("passes = %+v, want a third pass allowing 31 PINs", got)
	}
	entries, _ = st.ListAuditEntries(context.Background(), 10)
	if len(entries) != 3 || !strings.Contains(entries[0].Detail, "up to 31 door PINs") {
		t.Errorf("audit = %+v, want the newest naming 31 door PINs", entries)
	}
}

func TestPlanPanel_OffersOverrideForWithheldPINs(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	run := domain.ReconcileRun{
		StartedAt: time.Now().Add(-time.Minute), DryRun: true, Errors: 1, WithheldPINs: 31,
		ErrorMessages: []string{reconcile.PINGuardError + ": 31 door PINs planned exceeds the safety limit of 5 (of 40 active members)"},
	}
	if err := st.SaveReconcileRun(context.Background(), run, nil); err != nil {
		t.Fatal(err)
	}
	_, body := getBody(t, ts.URL, "/plan")
	for _, want := range []string{
		"A safety guard withheld changes",
		"31 door PINs planned exceeds the safety limit",
		"Set 31 withheld door PINs anyway",
		`hx-vals="{&#34;pins&#34;:&#34;31&#34;}"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("plan page missing %q", want)
		}
	}
}

func TestPlanOverride_RejectsBadCounts(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	for _, form := range []url.Values{
		{},
		{"creations": {"0"}},
		{"creations": {"-3"}},
		{"creations": {"lots"}},
		{"suspensions": {"1.5"}},
		{"pins": {"-1"}},
	} {
		if status, _ := postForm(t, ts.URL, "/plan/override", form); status != http.StatusBadRequest {
			t.Errorf("form %v: status = %d, want 400", form, status)
		}
	}
	if got := fr.passes(); len(got) != 0 {
		t.Errorf("passes = %+v, want none", got)
	}
	assertNoAudit(t, st)
}

func TestPlanOverride_NoReconciler(t *testing.T) {
	ts, _ := newTestServerWith(t, nil)
	if status, _ := postForm(t, ts.URL, "/plan/override", url.Values{"creations": {"5"}}); status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
}
