// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/fakes"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
)

func TestMatchWaivers(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	adult := func(id, first, last, email string, days int, minors ...string) domain.Waiver {
		w := domain.Waiver{ID: id, FirstName: first, LastName: last, Email: email,
			SignedAt: t0.AddDate(0, 0, days), Age: domain.WaiverAgeAdult}
		for _, m := range minors {
			w.Minors = append(w.Minors, domain.WaiverMinor{Name: m})
		}
		return w
	}
	row := func(id, first, last string, emails ...string) *domain.Member {
		return &domain.Member{ID: id, FirstName: first, LastName: last, PersonalEmail: strings.Join(emails, ",")}
	}
	dep := func(id, first, last, sponsor string, emails ...string) *domain.Member {
		r := row(id, first, last, emails...)
		r.SponsorID = sponsor
		return r
	}
	// PersonalEmail carries the ordered email list for the test.
	emailsFor := func(r *domain.Member) []string {
		if r.PersonalEmail == "" {
			return nil
		}
		return strings.Split(r.PersonalEmail, ",")
	}

	type want struct{ state, waiver string }
	for _, tc := range []struct {
		name    string
		rows    []*domain.Member
		waivers []domain.Waiver
		want    map[string]want
	}{
		{
			name:    "first email with any waiver wins",
			rows:    []*domain.Member{row("a", "Ann", "Lee", "login@x", "contact@x")},
			waivers: []domain.Waiver{adult("w1", "Ann", "Lee", "contact@x", 0), adult("w2", "Ann", "Lee", "login@x", -5)},
			want:    map[string]want{"a": {domain.WaiverStateValid, "w2"}},
		},
		{
			name:    "falls through to a contact email",
			rows:    []*domain.Member{row("a", "Ann", "Lee", "login@x", "contact@x")},
			waivers: []domain.Waiver{adult("w1", "Ann", "Lee", "contact@x", 0)},
			want:    map[string]want{"a": {domain.WaiverStateValid, "w1"}},
		},
		{
			name: "newest valid waiver is the one shown",
			rows: []*domain.Member{row("a", "Ann", "Lee", "ann@x")},
			waivers: []domain.Waiver{adult("old", "Ann", "Lee", "ann@x", 0), adult("new", "Ann", "Lee", "ann@x", 30),
				{ID: "newer-underage", Email: "ann@x", SignedAt: t0.AddDate(0, 0, 60), Age: domain.WaiverAgeMinor}},
			want: map[string]want{"a": {domain.WaiverStateValid, "new"}},
		},
		{
			name: "only underage or unreadable DOB waivers",
			rows: []*domain.Member{row("a", "Ann", "Lee", "ann@x"), row("b", "Bo", "Kim", "bo@x")},
			waivers: []domain.Waiver{
				{ID: "w1", Email: "ann@x", Age: domain.WaiverAgeMinor},
				{ID: "w2", Email: "bo@x", Age: domain.WaiverAgeUnknown},
			},
			want: map[string]want{"a": {domain.WaiverStateUnderage, "w1"}, "b": {domain.WaiverStateUnderage, "w2"}},
		},
		{
			name:    "no waiver",
			rows:    []*domain.Member{row("a", "Ann", "Lee", "ann@x"), row("b", "Bo", "Kim")},
			waivers: []domain.Waiver{adult("w1", "Zed", "Q", "zed@x", 0)},
			want:    map[string]want{"a": {domain.WaiverStateNone, ""}, "b": {domain.WaiverStateNone, ""}},
		},
		{
			name: "shared email goes to the member whose name matches",
			rows: []*domain.Member{row("s", "Sam", "Fox", "fam@x"), dep("p", "Pat", "Fox", "s", "fam@x")},
			waivers: []domain.Waiver{
				adult("ws", "Sam", "Fox", "fam@x", 0),
				adult("wp", "pat", "FOX", "fam@x", 1),
			},
			want: map[string]want{"s": {domain.WaiverStateValid, "ws"}, "p": {domain.WaiverStateValid, "wp"}},
		},
		{
			name:    "shared email with no name match goes to no one",
			rows:    []*domain.Member{row("s", "Sam", "Fox", "fam@x"), dep("p", "Pat", "Fox", "s", "fam@x")},
			waivers: []domain.Waiver{adult("w", "Alex", "Fox", "fam@x", 0)},
			want:    map[string]want{"s": {domain.WaiverStateNone, ""}, "p": {domain.WaiverStateNone, ""}},
		},
		{
			name: "minor on the sponsor's waiver",
			rows: []*domain.Member{row("s", "Sam", "Fox", "sam@x"), dep("k", "Kid", "Fox", "s")},
			waivers: []domain.Waiver{
				adult("ws", "Sam", "Fox", "sam@x", 0, "Other Child", "kid  fox"),
			},
			want: map[string]want{"s": {domain.WaiverStateValid, "ws"}, "k": {domain.WaiverStateMinor, "ws"}},
		},
		{
			name: "minor on another family adult's waiver",
			rows: []*domain.Member{row("s", "Sam", "Fox", "sam@x"), dep("p", "Pat", "Fox", "s", "pat@x"), dep("k", "Kid", "Fox", "s")},
			waivers: []domain.Waiver{
				adult("ws", "Sam", "Fox", "sam@x", 0),
				adult("wp", "Pat", "Fox", "pat@x", 0, "Kid Fox"),
			},
			want: map[string]want{"k": {domain.WaiverStateMinor, "wp"}},
		},
		{
			name: "a near-miss minor name doesn't count",
			rows: []*domain.Member{row("s", "Sam", "Fox", "sam@x"), dep("k", "Kidd", "Fox", "s")},
			waivers: []domain.Waiver{
				adult("ws", "Sam", "Fox", "sam@x", 0, "Kid Fox"),
			},
			want: map[string]want{"k": {domain.WaiverStateNone, ""}},
		},
		{
			name: "a minor on an outsider's waiver doesn't count",
			rows: []*domain.Member{row("s", "Sam", "Fox", "sam@x"), dep("k", "Kid", "Fox", "s"), row("o", "Oz", "Oak", "oz@x")},
			waivers: []domain.Waiver{
				adult("wo", "Oz", "Oak", "oz@x", 0, "Kid Fox"),
			},
			want: map[string]want{"k": {domain.WaiverStateNone, ""}},
		},
		{
			name: "a minor on an underage signer's waiver doesn't count",
			rows: []*domain.Member{row("s", "Sam", "Fox", "sam@x"), dep("k", "Kid", "Fox", "s")},
			waivers: []domain.Waiver{
				{ID: "ws", FirstName: "Sam", LastName: "Fox", Email: "sam@x", Age: domain.WaiverAgeUnknown,
					Minors: []domain.WaiverMinor{{Name: "Kid Fox"}}},
			},
			want: map[string]want{"s": {domain.WaiverStateUnderage, "ws"}, "k": {domain.WaiverStateNone, ""}},
		},
		{
			name: "an underage dependent listed on a parent's waiver is covered as a minor",
			rows: []*domain.Member{row("s", "Sam", "Fox", "sam@x"), dep("k", "Kid", "Fox", "s", "kid@x")},
			waivers: []domain.Waiver{
				adult("ws", "Sam", "Fox", "sam@x", 0, "Kid Fox"),
				{ID: "wk", FirstName: "Kid", LastName: "Fox", Email: "kid@x", Age: domain.WaiverAgeMinor},
			},
			want: map[string]want{"k": {domain.WaiverStateMinor, "ws"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := matchWaivers(tc.rows, emailsFor, tc.waivers, waiverManual{})
			for id, w := range tc.want {
				g := got[id]
				var gotID string
				if g.Waiver != nil {
					gotID = g.Waiver.ID
				}
				if g.State != w.state || gotID != w.waiver {
					t.Errorf("member %s = %s/%s (%s), want %s/%s", id, g.State, gotID, g.Via, w.state, w.waiver)
				}
			}
		})
	}
}

func TestMemberEmailsOrder(t *testing.T) {
	got := memberEmails([]string{"login@x", "c1@x", "LOGIN@x"}, " Personal@X ", "door@x")
	want := []string{"login@x", "c1@x", "personal@x", "door@x"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("memberEmails = %v, want %v", got, want)
	}
}

func TestStoredWaiverDropsSensitiveFields(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	w := waiverforever.Waiver{
		ID: "w1", SignedAt: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC),
		First: "Ann", Last: "Lee", Email: " Ann@X.com ",
		DOB:     waiverforever.Date{Year: 2008, Month: time.November, Day: 27, OK: true}, // 18 today
		Address: waiverforever.Address{Line1: "1 Main St"},
		PIN:     "4821",
		Minors: []waiverforever.Minor{
			{First: "Kid", Last: "Lee", DOB: waiverforever.Date{Year: 2015, Month: 1, Day: 1, OK: true}},
			{First: "Big", Last: "Lee", DOB: waiverforever.Date{Year: 2008, Month: 10, Day: 1, OK: true}},
		},
	}
	got := storedWaiver(w, now)
	if got.Email != "ann@x.com" || got.Age != domain.WaiverAgeAdult || !got.PINOK {
		t.Errorf("stored = %+v", got)
	}
	if len(got.Minors) != 2 || got.Minors[0].Adult || !got.Minors[1].Adult {
		t.Errorf("minors = %+v", got.Minors)
	}

	w.DOB.Day = 28 // 18 tomorrow
	w.PIN = "12a456"
	if got := storedWaiver(w, now); got.Age != domain.WaiverAgeMinor || got.PINOK {
		t.Errorf("signed the day before turning 18 = %+v", got)
	}
	w.DOB = waiverforever.Date{}
	if got := storedWaiver(w, now); got.Age != domain.WaiverAgeUnknown {
		t.Errorf("unreadable DOB = %+v", got)
	}
}

// waiverEngine builds an engine with one Wix member, Jane, and a fake
// WaiverForever, logging into buf.
func waiverEngine(t *testing.T, buf *bytes.Buffer) (*Engine, *fakes.Waivers, store.Store) {
	t.Helper()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@login.com",
				Contacts: []string{"jane@contact.com"}},
		},
	}
	st := store.NewMemory()
	seedBystander(st)
	eng := New(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st,
		slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), Options{
			WorkspaceDomain: "cfmakers.com", BaseAccessPolicyID: "policy-base",
			Now: func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
		})
	wf := &fakes.Waivers{}
	eng.SetWaivers(wf)
	return eng, wf, st
}

// forbidden is a non-retryable pull failure, so tests don't sit through
// backoff.
var forbidden = &waiverforever.APIError{Op: "search", Status: 403, Body: "invalid api key"}

func janeStatus(t *testing.T, st store.Store) domain.MemberStatus {
	t.Helper()
	ctx := context.Background()
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatal(err)
	}
	all, err := st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return all[row.ID]
}

func TestReconcile_WaiverMatchedOnContactEmail(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, st := waiverEngine(t, &logs)
	wf.Waivers = []waiverforever.Waiver{
		{ID: "w-jane", Status: "approved", SignedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
			First: "Jane", Last: "Smith", Email: "Jane@Contact.com",
			DOB: waiverforever.Date{Year: 1990, Month: 2, Day: 3, OK: true},
			PIN: "918273", Address: waiverforever.Address{Line1: "77 Sunset Strip"}},
		{ID: "w-pending", Status: "pending", Email: "jane@login.com"},
	}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	js := janeStatus(t, st)
	if js.WaiverState != domain.WaiverStateValid || js.WaiverID != "w-jane" || js.WaiverVia != "matched on jane@contact.com" {
		t.Fatalf("jane = %+v", js)
	}
	snap, _ := st.LoadWaivers(ctx)
	if len(snap.Waivers) != 1 || snap.PulledAt.IsZero() {
		t.Fatalf("stored waivers = %+v (pending ones never count)", snap)
	}
	for _, secret := range []string{"918273", "1990", "Sunset"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain %q", secret)
		}
	}
}

func TestReconcile_WaiverPullFailureKeepsLastGood(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, st := waiverEngine(t, &logs)
	wf.Waivers = []waiverforever.Waiver{{ID: "w-jane", SignedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
		First: "Jane", Last: "Smith", Email: "jane@login.com", DOB: waiverforever.Date{Year: 1990, Month: 2, Day: 3, OK: true}}}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	first, _ := st.LoadWaivers(ctx)

	wf.Hook = func(string) error { return forbidden }
	sum, err := eng.ReconcileOnce(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(sum.ErrorMessages, "\n"), "waiverforever pull failed") {
		t.Errorf("errors = %v", sum.ErrorMessages)
	}
	if js := janeStatus(t, st); js.WaiverState != domain.WaiverStateValid {
		t.Errorf("jane after failed pull = %+v, want still valid from the last good pull", js)
	}
	after, _ := st.LoadWaivers(ctx)
	if !after.PulledAt.Equal(first.PulledAt) {
		t.Errorf("a failed pull replaced the stored one")
	}
}

func TestReconcile_WaiverNeverPulled(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, st := waiverEngine(t, &logs)
	wf.Hook = func(string) error { return forbidden }
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if js := janeStatus(t, st); js.WaiverState != "" {
		t.Errorf("jane = %+v, want no waiver state without any good pull", js)
	}
}

func TestReconcile_WaiverShrinkWithheld(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, st := waiverEngine(t, &logs)
	for i := range waiverShrinkFloor {
		wf.Waivers = append(wf.Waivers, waiverforever.Waiver{ID: string(rune('a' + i)), Email: "x" + string(rune('a'+i)) + "@x"})
	}
	wf.Waivers[len(wf.Waivers)-1].Email = "jane@login.com"
	wf.Waivers[len(wf.Waivers)-1].DOB = waiverforever.Date{Year: 1990, Month: 1, Day: 1, OK: true}
	wf.Waivers[len(wf.Waivers)-1].SignedAt = time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	wf.Shrink = true
	sum, err := eng.ReconcileOnce(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(sum.ErrorMessages, "\n"), "withheld") {
		t.Errorf("errors = %v, want the pull withheld", sum.ErrorMessages)
	}
	if snap, _ := st.LoadWaivers(ctx); len(snap.Waivers) != waiverShrinkFloor {
		t.Errorf("stored %d waivers, want the last good %d", len(snap.Waivers), waiverShrinkFloor)
	}
	if js := janeStatus(t, st); js.WaiverState != domain.WaiverStateValid {
		t.Errorf("jane = %+v", js)
	}
}

func TestDiagnose_WaiverForever(t *testing.T) {
	var logs bytes.Buffer
	eng, wf, _ := waiverEngine(t, &logs)
	find := func() *domain.Check {
		for _, c := range eng.Diagnose(context.Background()) {
			if c.Name == "WaiverForever" {
				return &c
			}
		}
		return nil
	}
	if c := find(); c == nil || !c.OK {
		t.Fatalf("check = %+v", c)
	}
	wf.Hook = func(string) error { return errors.New("template has no field titled \"DOB\"") }
	if c := find(); c == nil || c.OK || !strings.Contains(c.Detail, "DOB") {
		t.Fatalf("check = %+v", c)
	}
}

func TestMatchWaivers_MinorNowAdultAndNoneVia(t *testing.T) {
	rows := []*domain.Member{
		{ID: "s", FirstName: "Sam", LastName: "Fox", PersonalEmail: "sam@x"},
		{ID: "k", FirstName: "Kid", LastName: "Fox", SponsorID: "s"},
		{ID: "m", FirstName: "Max", LastName: "Fox", SponsorID: "s"},
		{ID: "z", FirstName: "Zed", LastName: "Q", PersonalEmail: "zed@x"},
	}
	waivers := []domain.Waiver{{ID: "ws", FirstName: "Sam", LastName: "Fox", Email: "sam@x", Age: domain.WaiverAgeAdult,
		Minors: []domain.WaiverMinor{{Name: "Kid Fox"}, {Name: "Max Fox", Adult: true}}}}
	got, _ := matchWaivers(rows, func(r *domain.Member) []string { return memberEmails(nil, r.PersonalEmail, "") }, waivers, waiverManual{})
	if got["k"].MinorNowAdult || !got["m"].MinorNowAdult || !strings.Contains(got["m"].Via, "turned 18") {
		t.Errorf("kid = %+v, max = %+v", got["k"], got["m"])
	}
	if got["z"].Via != "no waiver under zed@x" {
		t.Errorf("zed via = %q", got["z"].Via)
	}
}

func TestWaiverProblem(t *testing.T) {
	active := func(managedBy string) *domain.Member {
		return &domain.Member{ManagedBy: managedBy, Status: domain.StatusMemberActive}
	}
	suspended := &domain.Member{ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended}
	none := waiverMatch{State: domain.WaiverStateNone}
	for _, tc := range []struct {
		name     string
		m        waiverMatch
		row      *domain.Member
		entitled bool
		want     string
	}{
		{"entitled, no waiver", none, active(domain.ManagedByWix), true, ProblemMissingWaiver},
		{"role member, no waiver", none, active(domain.ManagedByUnifi), true, ProblemMissingWaiver},
		{"manual member needs one too", none, active(domain.ManagedByManual), false, ProblemMissingWaiver},
		{"unentitled active: a different problem", none, active(domain.ManagedByWix), false, ""},
		{"suspended: not a to-do", none, suspended, true, ""},
		{"underage", waiverMatch{State: domain.WaiverStateUnderage}, active(domain.ManagedByWix), true, ProblemUnderageWaiver},
		{"minor now adult", waiverMatch{State: domain.WaiverStateMinor, MinorNowAdult: true}, active(domain.ManagedByFamily), true, ProblemMinorNowAdult},
		{"minor", waiverMatch{State: domain.WaiverStateMinor}, active(domain.ManagedByFamily), true, ""},
		{"valid", waiverMatch{State: domain.WaiverStateValid}, active(domain.ManagedByWix), true, ""},
	} {
		if got := waiverProblem(tc.m, tc.row, tc.entitled); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func hasProblem(st domain.MemberStatus, code string) bool {
	for _, p := range st.Problems {
		if p == code {
			return true
		}
	}
	return false
}

func TestReconcile_MissingWaiverProblem(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, st := waiverEngine(t, &logs)
	wf.Waivers = []waiverforever.Waiver{{ID: "other", Email: "someone@else.com"}}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if js := janeStatus(t, st); !hasProblem(js, ProblemMissingWaiver) {
		t.Fatalf("jane = %+v, want missing_waiver", js)
	}

	// She signs: the problem clears on the next pass.
	wf.Waivers = append(wf.Waivers, waiverforever.Waiver{ID: "w-jane", Email: "jane@login.com",
		SignedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), DOB: waiverforever.Date{Year: 1990, Month: 1, Day: 1, OK: true}})
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if js := janeStatus(t, st); hasProblem(js, ProblemMissingWaiver) {
		t.Fatalf("jane = %+v, want no waiver problem once signed", js)
	}
}

func TestReconcile_StalePassRaisesNoNewWaiverProblems(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, st := waiverEngine(t, &logs)
	jane := waiverforever.Waiver{ID: "w-jane", Email: "jane@login.com",
		SignedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), DOB: waiverforever.Date{Year: 1990, Month: 1, Day: 1, OK: true}}
	wf.Waivers = []waiverforever.Waiver{jane}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	// Bob joins while WaiverForever is down: he has no waiver in the last
	// good pull, but a stale pass doesn't flag him.
	w := eng.wix.(*fakeWix)
	w.Orders = append(w.Orders, domain.Order{ID: "o2", Status: domain.StatusActive, BuyerMemberID: "wix-2", PlanName: "Maker"})
	w.Members["wix-2"] = wix.Member{ID: "wix-2", FirstName: "Bob", LastName: "Ray", LoginEmail: "bob@x.com"}
	wf.Hook = func(string) error { return forbidden }
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	bob, err := st.GetByWixID(ctx, "wix-2")
	if err != nil {
		t.Fatal(err)
	}
	all, _ := st.ListMemberStatus(ctx)
	if hasProblem(all[bob.ID], ProblemMissingWaiver) {
		t.Errorf("bob flagged on a stale pass: %+v", all[bob.ID])
	}

	// Back up: now he's flagged. Down again: he stays flagged.
	wf.Hook = nil
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	all, _ = st.ListMemberStatus(ctx)
	if !hasProblem(all[bob.ID], ProblemMissingWaiver) {
		t.Errorf("bob not flagged after a good pull: %+v", all[bob.ID])
	}
	wf.Hook = func(string) error { return forbidden }
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	all, _ = st.ListMemberStatus(ctx)
	if !hasProblem(all[bob.ID], ProblemMissingWaiver) {
		t.Errorf("bob's problem dropped on a stale pass: %+v", all[bob.ID])
	}
	if hasProblem(janeStatus(t, st), ProblemMissingWaiver) {
		t.Error("jane flagged")
	}
}

func TestMatchWaivers_LinksExemptionsUnmatched(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []*domain.Member{
		{ID: "john", FirstName: "John", LastName: "Smith", PersonalEmail: "john@x"},
		{ID: "ann", FirstName: "Ann", LastName: "Lee", PersonalEmail: "ann@x"},
		{ID: "sam", FirstName: "Sam", LastName: "Fox", PersonalEmail: "sam@x"},
		{ID: "kidd", FirstName: "Kidd", LastName: "Fox", SponsorID: "sam"},
		{ID: "boss", FirstName: "Pat", LastName: "Boss"},
	}
	waivers := []domain.Waiver{
		{ID: "jon", FirstName: "Jon", LastName: "Smith", Email: "jsmith1987@x", Age: domain.WaiverAgeAdult, SignedAt: t0},
		// Ann's email waiver, which a link hands to John instead.
		{ID: "ann-old", FirstName: "Ann", LastName: "Lee", Email: "ann@x", Age: domain.WaiverAgeAdult, SignedAt: t0},
		{ID: "sam", FirstName: "Sam", LastName: "Fox", Email: "sam@x", Age: domain.WaiverAgeAdult, SignedAt: t0,
			Minors: []domain.WaiverMinor{{Name: "Kid Fox"}, {Name: "Nobody Fox"}}},
		{ID: "stray", FirstName: "Zed", LastName: "Quux", Email: "zed@x", Age: domain.WaiverAgeAdult, SignedAt: t0},
	}
	emailsFor := func(r *domain.Member) []string { return memberEmails(nil, r.PersonalEmail, "") }
	idOf := func(m waiverMatch) string {
		if m.Waiver == nil {
			return ""
		}
		return m.Waiver.ID
	}

	// No manual data: Jon's waiver is unmatched and suggested for John;
	// Kid Fox on Sam's waiver is a near miss for Kidd.
	got, unmatched := matchWaivers(rows, emailsFor, waivers, waiverManual{})
	if got["john"].State != domain.WaiverStateNone || got["kidd"].State != domain.WaiverStateNone {
		t.Fatalf("john = %+v, kidd = %+v", got["john"], got["kidd"])
	}
	var entries []string
	for _, u := range unmatched {
		entries = append(entries, u.Waiver.ID+"/"+u.MinorName)
	}
	if want := "jon/ sam/Kid Fox sam/Nobody Fox stray/"; strings.Join(entries, " ") != want {
		t.Errorf("unmatched = %v, want %s", entries, want)
	}
	sugg := map[string]string{}
	for _, s := range waiverSuggestions(rows, got, unmatched) {
		if s.Kind == domain.WaiverSuggestName {
			sugg[s.WaiverID+"/"+s.MinorName] += s.MemberID
		}
	}
	if sugg["jon/"] != "john" || sugg["sam/Kid Fox"] != "kidd" || sugg["stray/"] != "" {
		t.Errorf("suggestions = %v", sugg)
	}

	// Links: Jon's waiver to John as signer, Ann's to John too (taking it
	// from Ann), Kid Fox to Kidd as a minor. Pat is exempt.
	man := waiverManual{
		links: []domain.WaiverLink{
			{MemberID: "john", WaiverID: "jon"},
			{MemberID: "kidd", WaiverID: "sam", MinorName: "Kid Fox"},
			{MemberID: "john", WaiverID: "ann-old"},
			{MemberID: "john", WaiverID: "revoked-since"},
		},
		exempt: map[string]domain.WaiverExemption{"boss": {MemberID: "boss", Reason: "staff"}},
	}
	got, unmatched = matchWaivers(rows, emailsFor, waivers, man)
	for id, want := range map[string]string{
		"john": domain.WaiverStateValid, "ann": domain.WaiverStateNone,
		"kidd": domain.WaiverStateMinor, "boss": domain.WaiverStateExempt,
	} {
		if got[id].State != want {
			t.Errorf("%s = %+v, want %s", id, got[id], want)
		}
	}
	if !strings.Contains(got["john"].Via, "linked by hand") || idOf(got["kidd"]) != "sam" ||
		!strings.Contains(got["kidd"].Via, "linked by hand as a minor on Sam Fox's waiver") || got["boss"].Via != "exempt: staff" {
		t.Errorf("via: john %q, kidd %q, boss %q", got["john"].Via, got["kidd"].Via, got["boss"].Via)
	}
	entries = nil
	for _, u := range unmatched {
		entries = append(entries, u.Waiver.ID+"/"+u.MinorName)
	}
	if want := "sam/Nobody Fox stray/"; strings.Join(entries, " ") != want {
		t.Errorf("unmatched after links = %v, want %s", entries, want)
	}
	if waiverProblem(got["boss"], &domain.Member{ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}, false) != "" {
		t.Error("an exempt member was flagged")
	}
}

func TestEditDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"jon smith", "john smith", 1}, {"", "abc", 3}, {"kitten", "sitting", 3}, {"same", "same", 0}, {"zoë", "zoe", 1},
	} {
		if got := EditDistance(tc.a, tc.b); got != tc.want {
			t.Errorf("EditDistance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestReconcile_WaiverLinkAndExemption(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	eng, wf, st := waiverEngine(t, &logs)
	wf.Waivers = []waiverforever.Waiver{{ID: "w-typo", First: "Jane", Last: "Smyth", Email: "jane@typo.com",
		SignedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), DOB: waiverforever.Date{Year: 1990, Month: 1, Day: 1, OK: true}}}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	js := janeStatus(t, st)
	if !hasProblem(js, ProblemMissingWaiver) {
		t.Fatalf("jane = %+v", js)
	}
	ss, _ := st.ListWaiverSuggestions(ctx)
	var suggested bool
	for _, s := range ss {
		suggested = suggested || (s.WaiverID == "w-typo" && s.MemberID == js.MemberID)
	}
	if !suggested {
		t.Fatalf("suggestions = %+v, want w-typo suggested for jane", ss)
	}

	if err := st.LinkWaiver(ctx, domain.WaiverLink{MemberID: js.MemberID, WaiverID: "w-typo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if js := janeStatus(t, st); js.WaiverState != domain.WaiverStateValid || hasProblem(js, ProblemMissingWaiver) {
		t.Fatalf("jane after link = %+v", js)
	}
	if ss, _ := st.ListWaiverSuggestions(ctx); len(ss) != 0 {
		t.Errorf("suggestions after link = %+v", ss)
	}

	if err := st.UnlinkWaiver(ctx, js.MemberID, "w-typo"); err != nil {
		t.Fatal(err)
	}
	if err := st.ExemptFromWaiver(ctx, domain.WaiverExemption{MemberID: js.MemberID, Reason: "board member"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if js := janeStatus(t, st); js.WaiverState != domain.WaiverStateExempt || len(js.Problems) > 0 && hasProblem(js, ProblemMissingWaiver) {
		t.Fatalf("jane exempt = %+v", js)
	}
}
