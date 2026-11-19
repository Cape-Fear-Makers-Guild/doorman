// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

func TestReportEmbed_AppliedChangesLinkToWix(t *testing.T) {
	e := reportEmbed(reconcile.PassReport{Apply: true, Changed: []domain.PlannedAction{
		{Type: domain.ActionDeprovision, Label: "Zed Zee", Reason: "no longer entitled; suspend",
			Email: "zed@example.com", WixSubscriptionID: "sub-z"},
		{Type: domain.ActionProvision, Label: "Amy Aye", Reason: "entitled Wix member with no account yet",
			Email: "amy@example.com"},
	}}, "site-1", "")

	if e.Title != "Sync pass (applied)" || e.Color != accentColor {
		t.Errorf("title/color = %q/%x", e.Title, e.Color)
	}
	want := "**Changes** (2)\n" +
		"• Amy Aye — provisioned: entitled Wix member with no account yet\n" +
		"• [Zed Zee](https://manage.wix.com/dashboard/site-1/subscriptions/sub-z) — suspended: no longer entitled; suspend"
	if e.Description != want {
		t.Errorf("description =\n%s\nwant\n%s", e.Description, want)
	}
	if strings.Contains(e.Description, "@example.com") {
		t.Error("report must not carry member emails")
	}
}

func TestReportEmbed_NoSiteIDMeansNoLinks(t *testing.T) {
	e := reportEmbed(reconcile.PassReport{Apply: true, Changed: []domain.PlannedAction{
		{Type: domain.ActionDeprovision, Label: "Zed", WixSubscriptionID: "sub-z"},
	}}, "", "")
	if strings.Contains(e.Description, "](") {
		t.Errorf("linked without a site id: %s", e.Description)
	}
}

func TestReportEmbed_ReadOnlySections(t *testing.T) {
	e := reportEmbed(reconcile.PassReport{
		NowPending:      []domain.PlannedAction{{Type: domain.ActionReactivate, Label: "Back Again"}},
		NoLongerPending: []domain.PlannedAction{{Type: domain.ActionDeprovision, WixMemberID: "wix-9"}},
		PlanEmpty:       true,
	}, "", "")
	want := "**Now pending** (1)\n• Back Again — reactivate\n\n" +
		"**No longer pending** (1)\n• Wix member wix-9 — suspend\n\n" +
		"The plan is empty: nothing is pending."
	if e.Title != "Sync pass (read-only)" || e.Description != want {
		t.Errorf("got %q:\n%s\nwant\n%s", e.Title, e.Description, want)
	}
}

func TestReportEmbed_ErrorsFailureAndRecovery(t *testing.T) {
	e := reportEmbed(reconcile.PassReport{Apply: true, Failed: true, Errors: []string{"wix read failed: 401"}}, "", "")
	if e.Title != "Sync pass failed (applied)" || e.Color != badColor {
		t.Errorf("failed: title/color = %q/%x", e.Title, e.Color)
	}
	if want := "**Errors** (1)\n• wix read failed: 401"; e.Description != want {
		t.Errorf("failed: description = %q, want %q", e.Description, want)
	}

	e = reportEmbed(reconcile.PassReport{Recovered: true}, "", "")
	if e.Color != goodColor || !strings.Contains(e.Description, "Recovered") {
		t.Errorf("recovered: color=%x description=%q", e.Color, e.Description)
	}
}

func TestReportEmbed_CapsListsAtFifteen(t *testing.T) {
	var actions []domain.PlannedAction
	for i := range 20 {
		actions = append(actions, domain.PlannedAction{Type: domain.ActionDeprovision, Label: fmt.Sprintf("Member %02d", i)})
	}
	e := reportEmbed(reconcile.PassReport{NowPending: actions}, "", "")
	lines := strings.Split(e.Description, "\n")
	if got := len(lines); got != 1+15+1 {
		t.Errorf("lines = %d, want heading + 15 + overflow:\n%s", got, e.Description)
	}
	if last := lines[len(lines)-1]; last != "+5 more" {
		t.Errorf("overflow line = %q, want \"+5 more\"", last)
	}
	if !strings.HasPrefix(lines[0], "**Now pending** (20)") {
		t.Errorf("heading should count all 20: %q", lines[0])
	}
}

func TestReportEmbed_ShrinksListsToFitDiscordLimit(t *testing.T) {
	long := strings.Repeat("x", 500)
	var actions []domain.PlannedAction
	for i := range 40 {
		actions = append(actions, domain.PlannedAction{Type: domain.ActionDeprovision,
			Label: fmt.Sprintf("Member %02d", i), Reason: long, WixSubscriptionID: "sub-" + long[:40]})
	}
	errs := make([]string, 40)
	for i := range errs {
		errs[i] = fmt.Sprintf("error %02d: %s", i, long)
	}
	e := reportEmbed(reconcile.PassReport{NowPending: actions, NoLongerPending: actions, Errors: errs}, "site", "")
	if len(e.Description) > maxDescription {
		t.Fatalf("description is %d bytes, over Discord's %d", len(e.Description), maxDescription)
	}
	// Shrunk by listing fewer, not by cutting the message off mid-line.
	if strings.HasSuffix(e.Description, "…") {
		t.Errorf("description was truncated rather than shortened:\n%s", e.Description)
	}
	if !strings.Contains(e.Description, "**Errors** (40)") {
		t.Errorf("errors section lost:\n%s", e.Description)
	}
}

func TestReportEmbed_EscapesMarkdown(t *testing.T) {
	e := reportEmbed(reconcile.PassReport{Apply: true, Changed: []domain.PlannedAction{
		{Type: domain.ActionProvision, Label: "*Bob* [x](http://evil)", WixSubscriptionID: "s"},
	}}, "site", "")
	want := `• [\*Bob\* \[x\]\(http://evil\)](https://manage.wix.com/dashboard/site/subscriptions/s) — provisioned`
	if !strings.Contains(e.Description, want) {
		t.Errorf("description = %q, want it to contain %q", e.Description, want)
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate(short) = %q", got)
	}
	got := truncate("héllo wörld", 7)
	if len(got) > 7 || !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, "hé") {
		t.Errorf("truncate = %q (%d bytes)", got, len(got))
	}
}

// A safety guard that fired leads the report with what it withheld and a
// link to the Plan page, where a person can override it (issue #114).
func TestReportEmbed_SafetyGuardLinksPlanPage(t *testing.T) {
	r := reconcile.PassReport{
		Apply: true, WithheldCreations: 84,
		Errors: []string{reconcile.CreateGuardError + ": the members database is empty but 84 members would be created"},
	}
	e := reportEmbed(r, "", "https://doorman.example.ts.net/")
	want := "**Safety guard:** withheld 84 creations. If they're real, apply them anyway from the [Plan page](https://doorman.example.ts.net/plan)."
	if !strings.HasPrefix(e.Description, want) {
		t.Errorf("description =\n%s\nwant it to start with\n%s", e.Description, want)
	}
	if !strings.Contains(e.Description, "members database is empty") {
		t.Error("the guard's reason should still be in the error list")
	}
	if e.Color != badColor {
		t.Errorf("color = %#x, want bad", e.Color)
	}

	r.WithheldSuspensions = 1
	if e := reportEmbed(r, "", ""); !strings.Contains(e.Description,
		"withheld 84 creations and 1 suspension. If they're real, apply them anyway from the dashboard's Plan page.") {
		t.Errorf("without DASHBOARD_URL: description = %q", e.Description)
	}
}
