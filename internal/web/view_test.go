// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/link"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/unifi"
)

func TestAgo(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name string
		t    time.Time
		want string
	}{
		{"just now", now.Add(-30 * time.Second), "just now"},
		{"minutes", now.Add(-5 * time.Minute), "5m"},
		{"hours", now.Add(-3 * time.Hour), "3h"},
		{"days", now.Add(-50 * time.Hour), "2d"},
		{"boundary minute", now.Add(-90 * time.Second), "1m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ago(context.Background(), tt.t); got != tt.want {
				t.Errorf("ago(%v) = %q, want %q", tt.t, got, tt.want)
			}
		})
	}
}

// ago reads the clock from the request context, so a fake clock (sandbox
// mode) moves "x ago" with it.
func TestAgo_UsesContextClock(t *testing.T) {
	fake := time.Date(2030, 1, 10, 0, 0, 0, 0, time.UTC)
	ctx := context.WithValue(context.Background(), clockKey{}, func() time.Time { return fake })
	if got := ago(ctx, fake.Add(-72*time.Hour)); got != "3d" {
		t.Errorf("ago = %q, want 3d", got)
	}
}

func TestProblemLabels(t *testing.T) {
	// Known codes map to friendly text; unknown codes pass through verbatim.
	got := problemLabels([]string{"no_access_method", "totally_unknown_code"})
	want := []string{"No access method", "totally_unknown_code"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("problemLabels[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	if got := problemLabels(nil); len(got) != 0 {
		t.Errorf("problemLabels(nil) = %v, want empty", got)
	}
}

func TestLinkConfirm_WarnsAboutDeactivationForCanceledWixMember(t *testing.T) {
	c := link.Candidate{
		Wix: domain.UnmatchedEntry{Label: "Jane Doe", Problem: "wix_canceled_unlinked"},
	}
	got := linkConfirm(c)
	if !strings.Contains(got, "canceled") || !strings.Contains(got, "suspend") || !strings.Contains(got, "remove UniFi door access") {
		t.Errorf("linkConfirm = %q, want a deactivation warning", got)
	}

	// Every other tier keeps the existing "only updates doorman's own records" copy.
	ordinary := link.Candidate{Wix: domain.UnmatchedEntry{Label: "Jane Doe", Problem: "entitled_not_provisioned"}}
	if got := linkConfirm(ordinary); !strings.Contains(got, "only updates doorman's own records") {
		t.Errorf("linkConfirm = %q, want the ordinary link copy", got)
	}
}

func TestLinkSides_FlagsEachSidesOwnStatus(t *testing.T) {
	c := link.Candidate{
		Wix:    domain.UnmatchedEntry{Label: "Jane Doe", Problem: "wix_canceled_unlinked"},
		Google: &domain.UnmatchedEntry{Label: "Jane Doe", Problem: "orphan_account_suspended"},
		Unifi:  &domain.UnmatchedEntry{Label: "Jane Doe", Problem: "orphan_inactive_door"},
	}
	sides := linkSides(c)
	want := map[string]string{"Wix": "canceled", "Google": "suspended", "UniFi": "deactivated"}
	for _, s := range sides {
		if want[s.System] != s.BadgeText {
			t.Errorf("%s badge = %q, want %q", s.System, s.BadgeText, want[s.System])
		}
		if s.BadgeText != "" && s.BadgeClass == "" {
			t.Errorf("%s has badge text %q but no badge class", s.System, s.BadgeText)
		}
	}

	// The ordinary (non-flagged) state gets no badge at all.
	ordinary := link.Candidate{
		Wix:    domain.UnmatchedEntry{Label: "Jane Doe", Problem: "entitled_not_provisioned"},
		Google: &domain.UnmatchedEntry{Label: "Jane Doe", Problem: "orphan_account"},
		Unifi:  &domain.UnmatchedEntry{Label: "Jane Doe", Problem: "orphan_active_door"},
	}
	for _, s := range linkSides(ordinary) {
		if s.BadgeText != "" {
			t.Errorf("%s: want no badge for the ordinary state, got %q", s.System, s.BadgeText)
		}
	}
}

func TestFamilySides_LinksTheSponsorOnly(t *testing.T) {
	c := link.FamilyCandidate{
		SponsorID:   "sp1",
		SponsorName: "Jane Doe",
		Google:      &domain.UnmatchedEntry{Label: "jane.doe", Email: "jane@example.com"},
		Unifi:       &domain.UnmatchedEntry{Label: "Jane Doe"},
	}
	sides := familySides(c)
	for _, s := range sides {
		if s.System == "Sponsor" {
			if s.Href != "/members/sp1" {
				t.Errorf("Sponsor Href = %q, want /members/sp1", s.Href)
			}
		} else if s.Href != "" {
			t.Errorf("%s side has Href %q, want none — only the sponsor names a member row", s.System, s.Href)
		}
	}
}

func TestAuditViews_LinksOnlyMemberActionsAgainstLiveMembers(t *testing.T) {
	memberIDs := map[string]bool{"m1": true}
	entries := []domain.AuditEntry{
		{Action: "member.create", TargetID: "m1"},      // still exists → linked
		{Action: "member.delete", TargetID: "m1-gone"}, // deleted → no link
		{Action: "link.apply", TargetID: "wix-123"},    // TargetID is a Wix id, not a member id
		{Action: "link.apply", TargetID: "m1"},         // family tier: TargetID happens to be a member id, but action isn't "member.*"
		{Action: "plan.reconcile", TargetID: ""},
	}
	got := auditViews(entries, memberIDs)
	want := []string{"m1", "", "", "", ""}
	for i, v := range got {
		if v.MemberID != want[i] {
			t.Errorf("entry %d (%s, target %q): MemberID = %q, want %q", i, entries[i].Action, entries[i].TargetID, v.MemberID, want[i])
		}
	}
}

func TestAuditViews_MarksFailedAndWithheldRows(t *testing.T) {
	entries := []domain.AuditEntry{
		{Actor: reconcile.AuditActor, Action: "member.deprovision_failed", TargetID: "m1"},
		{Actor: reconcile.AuditActor, Action: reconcile.AuditSuspensionsWithheld},
		{Actor: reconcile.AuditActor, Action: reconcile.AuditCreationsWithheld},
		{Actor: reconcile.AuditActor, Action: "member.deprovision", TargetID: "m1"},
		{Actor: "admin", Action: "plan.override"},
	}
	got := auditViews(entries, map[string]bool{"m1": true})
	want := []string{"failed", "withheld", "withheld", "", ""}
	for i, v := range got {
		if v.Outcome != want[i] {
			t.Errorf("%s: Outcome = %q, want %q", entries[i].Action, v.Outcome, want[i])
		}
	}
	if got[0].MemberID != "m1" {
		t.Errorf("a failure on an existing member should still link to it, got %q", got[0].MemberID)
	}
}

func TestOutcomeSummary(t *testing.T) {
	a := func(outcome string) domain.PlannedAction { return domain.PlannedAction{Outcome: outcome} }
	for _, tc := range []struct {
		actions []domain.PlannedAction
		want    string
	}{
		{nil, ""},
		{[]domain.PlannedAction{a(""), a("")}, ""}, // read-only, or saved before outcomes
		{[]domain.PlannedAction{a(domain.OutcomeApplied), a(domain.OutcomeApplied)}, "This pass applied 2."},
		{[]domain.PlannedAction{a(domain.OutcomeFailed), a(domain.OutcomeFailed)}, "This pass applied 0; 2 failed."},
		{[]domain.PlannedAction{a(domain.OutcomeApplied), a(domain.OutcomeFailed), a(domain.OutcomeNotAttempted)},
			"This pass applied 1; 1 failed; 1 not attempted."},
	} {
		if got := outcomeSummary(tc.actions); got != tc.want {
			t.Errorf("outcomeSummary(%v) = %q, want %q", tc.actions, got, tc.want)
		}
	}
}

func TestPlanActionGroups_ResultColumnOnlyWithOutcomes(t *testing.T) {
	render := func(actions []domain.PlannedAction) string {
		var buf bytes.Buffer
		if err := planActionGroups(groupActions(actions), nil).Render(context.Background(), &buf); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	readOnly := render([]domain.PlannedAction{{Type: domain.ActionResendWelcome, Label: "Jo"}})
	if strings.Contains(readOnly, "<th>Result</th>") {
		t.Error("read-only plan shows a Result column")
	}
	applied := render([]domain.PlannedAction{
		{Type: domain.ActionResendWelcome, Label: "Jo", Outcome: domain.OutcomeFailed, Err: "send failed: 503"},
	})
	for _, want := range []string{"<th>Result</th>", "failed", "send failed: 503"} {
		if !strings.Contains(applied, want) {
			t.Errorf("applied plan missing %q", want)
		}
	}
}

func TestBadge_EscapesUntrustedText(t *testing.T) {
	// wixBadge/googleBadge/unifiBadge can hand the badge component
	// attacker-controlled text (e.g. a raw Wix order status) — templ must
	// escape it at render time, since badge() builds no markup itself.
	var buf bytes.Buffer
	if err := badge(`x" onmouseover="alert(1)`, `<script>alert(1)</script>`).Render(context.Background(), &buf); err != nil {
		t.Fatalf("Render: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "<script>") {
		t.Errorf("badge did not escape text: %q", got)
	}
	if strings.Contains(got, `onmouseover="alert(1)"`) {
		t.Errorf("badge did not escape class: %q", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("badge output missing escaped text: %q", got)
	}
}

func TestWixBadge(t *testing.T) {
	end := time.Now()
	tests := []struct {
		name      string
		v         memberView
		wantClass string
		wantText  string
	}{
		{
			name:      "manual member",
			v:         memberView{Member: &domain.Member{ManagedBy: domain.ManagedByManual}},
			wantClass: "muted",
			wantText:  "N/A (manual)",
		},
		{
			name:      "no snapshot yet",
			v:         memberView{Member: &domain.Member{ManagedBy: domain.ManagedByWix}, HasStatus: false},
			wantClass: "muted",
			wantText:  "unknown",
		},
		{
			name: "unentitled with order status",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: false, WixOrderStatus: "CANCELED"},
			},
			wantClass: "bad",
			wantText:  "CANCELED",
		},
		{
			name: "unentitled with no order status",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: false},
			},
			wantClass: "bad",
			wantText:  "unentitled",
		},
		{
			name: "paused keeps access but says so",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: true, WixOrderStatus: "PAUSED"},
			},
			wantClass: "warn",
			wantText:  "paused (access kept)",
		},
		{
			name: "entitled ending soon",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: true, WixEndDate: &end, Problems: []string{"wix_ending_soon"}},
			},
			wantClass: "warn",
			wantText:  "ending soon",
		},
		{
			name: "entitled active",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: true},
			},
			wantClass: "ok",
			wantText:  "active",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			class, text := wixBadge(tt.v)
			if class != tt.wantClass || text != tt.wantText {
				t.Errorf("wixBadge = (%q, %q), want (%q, %q)", class, text, tt.wantClass, tt.wantText)
			}
		})
	}
}

func TestGoogleBadge(t *testing.T) {
	tests := []struct {
		name      string
		v         memberView
		wantClass string
		wantText  string
	}{
		{"no status", memberView{}, "muted", "none"},
		{"exists false", memberView{HasStatus: true, Status: domain.MemberStatus{GoogleExists: false}}, "muted", "none"},
		{"suspended", memberView{HasStatus: true, Status: domain.MemberStatus{GoogleExists: true, GoogleSuspended: true}}, "bad", "suspended"},
		{"active", memberView{HasStatus: true, Status: domain.MemberStatus{GoogleExists: true}}, "ok", "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			class, text := googleBadge(tt.v)
			if class != tt.wantClass || text != tt.wantText {
				t.Errorf("googleBadge = (%q, %q), want (%q, %q)", class, text, tt.wantClass, tt.wantText)
			}
		})
	}
}

func TestDependentStatusBadge(t *testing.T) {
	tests := []struct {
		name      string
		status    string
		wantClass string
		wantText  string
	}{
		{"active", domain.StatusMemberActive, "ok", "active"},
		{"suspended", domain.StatusMemberSuspended, "bad", "suspended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			class, text := dependentStatusBadge(tt.status)
			if class != tt.wantClass || text != tt.wantText {
				t.Errorf("dependentStatusBadge(%q) = (%q, %q), want (%q, %q)", tt.status, class, text, tt.wantClass, tt.wantText)
			}
		})
	}
}

func TestUnifiBadge(t *testing.T) {
	tests := []struct {
		name      string
		v         memberView
		wantClass string
		wantText  string
	}{
		{"no status", memberView{}, "muted", "none"},
		{"exists false", memberView{HasStatus: true, Status: domain.MemberStatus{UnifiExists: false}}, "muted", "none"},
		{"deactivated", memberView{HasStatus: true, Status: domain.MemberStatus{UnifiExists: true, UnifiStatus: "DEACTIVATED"}}, "bad", "deactivated"},
		{"active", memberView{HasStatus: true, Status: domain.MemberStatus{UnifiExists: true, UnifiStatus: unifi.StatusActive}}, "ok", "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			class, text := unifiBadge(tt.v)
			if class != tt.wantClass || text != tt.wantText {
				t.Errorf("unifiBadge = (%q, %q), want (%q, %q)", class, text, tt.wantClass, tt.wantText)
			}
		})
	}
}
