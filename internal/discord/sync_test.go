// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// stubRunner stands in for reconcile.Runner: busy refuses every Start, and
// calls records the apply flag of each pass started.
type stubRunner struct {
	busy  bool
	calls []bool
	done  chan reconcile.Outcome
}

func (r *stubRunner) Start(apply bool) (<-chan reconcile.Outcome, bool) {
	if r.busy {
		return nil, false
	}
	r.calls = append(r.calls, apply)
	r.done = make(chan reconcile.Outcome, 1)
	return r.done, true
}

type stubAudit struct {
	entries []domain.AuditEntry
	err     error
}

func (a *stubAudit) RecordAuditEntry(_ context.Context, e domain.AuditEntry) error {
	if a.err != nil {
		return a.err
	}
	a.entries = append(a.entries, e)
	return nil
}

var testUser = &discordgo.User{ID: "42", Username: "jane"}

func syncBot(t *testing.T, s *Sync) *Bot {
	t.Helper()
	b, err := New(Config{Token: "t", GuildID: "g", ChannelID: "c"}, stubReporter{}, s, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b
}

// The truth table for /doorman check and /doorman sync: whether a pass starts,
// whether it's audited, and what the reply says.
func TestStartPass(t *testing.T) {
	cases := []struct {
		name        string
		viewer      bool
		busy        bool
		apply       bool
		wantStarted bool
		wantAudit   bool
		wantTitle   string
	}{
		{"check", false, false, false, true, false, "Check started"},
		{"sync", false, false, true, true, true, "Sync pass started"},
		{"check while running", false, true, false, false, false, "Check not started"},
		{"sync while running", false, true, true, false, false, "Sync pass not started"},
		{"check in viewer mode", true, false, false, false, false, "Check not started"},
		{"sync in viewer mode", true, false, true, false, false, "Sync pass not started"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runner := &stubRunner{busy: c.busy}
			audit := &stubAudit{}
			s := &Sync{Runner: runner, Audit: audit}
			if c.viewer {
				s = nil
			}
			b := syncBot(t, s)

			handle := (*Bot).checkCommand
			if c.apply {
				handle = (*Bot).syncCommand
			}
			r := handle(b, context.Background(), testUser)

			if r.embed == nil || r.embed.Title != c.wantTitle {
				t.Errorf("reply = %+v, want title %q", r.embed, c.wantTitle)
			}
			if started := len(runner.calls) == 1; started != c.wantStarted {
				t.Errorf("started = %v, want %v", started, c.wantStarted)
			}
			if c.wantStarted && runner.calls[0] != c.apply {
				t.Errorf("Start(apply=%v), want apply=%v", runner.calls[0], c.apply)
			}
			// respond only waits for an outcome when a pass started.
			if (r.done != nil) != c.wantStarted {
				t.Errorf("reply has done channel = %v, want %v", r.done != nil, c.wantStarted)
			}
			if audited := len(audit.entries) == 1; audited != c.wantAudit {
				t.Errorf("audited = %v, want %v", audited, c.wantAudit)
			}
			if c.wantAudit {
				e := audit.entries[0]
				if e.Actor != "discord:jane (42)" || e.Action != "plan.reconcile" {
					t.Errorf("audit entry = %+v", e)
				}
			}
		})
	}
}

// A failed audit write is logged, not turned into a failed reply: the pass is
// already running by then.
func TestStartPassAuditFailureStillReportsStarted(t *testing.T) {
	b := syncBot(t, &Sync{Runner: &stubRunner{}, Audit: &stubAudit{err: errors.New("locked")}})
	r := b.syncCommand(context.Background(), testUser)
	if r.embed.Title != "Sync pass started" || r.done == nil {
		t.Errorf("reply = %q (done=%v), want a started reply", r.embed.Title, r.done != nil)
	}
}

func TestActor(t *testing.T) {
	if got := actor(testUser); got != "discord:jane (42)" {
		t.Errorf("actor = %q", got)
	}
	if got := actor(nil); got != "discord:unknown" {
		t.Errorf("actor(nil) = %q", got)
	}
	member := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{Member: &discordgo.Member{User: testUser}}}
	if interactionUser(member) != testUser {
		t.Error("guild interaction: want the member's user")
	}
	dm := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{User: testUser}}
	if interactionUser(dm) != testUser {
		t.Error("DM interaction: want the user")
	}
}

func TestOutcomeEmbed(t *testing.T) {
	cases := []struct {
		name      string
		apply     bool
		out       reconcile.Outcome
		wantTitle string
		wantColor int
		want      []string
		notWant   []string
	}{
		{
			name: "applied with changes", apply: true,
			out:       reconcile.Outcome{Summary: reconcile.Summary{Entitled: 40, Provisioned: 2, Suspended: 1, Duration: 12 * time.Second}},
			wantTitle: "Sync pass finished in 12s", wantColor: accentColor,
			want: []string{"40 entitled members", "Provisioned 2 · suspended 1"}, notWant: []string{"reactivated", "error"},
		},
		{
			name: "applied, nothing to do", apply: true,
			out:       reconcile.Outcome{Summary: reconcile.Summary{Entitled: 1}},
			wantTitle: "Sync pass finished in 0s", wantColor: accentColor,
			want: []string{"1 entitled member.", "Nothing needed changing"},
		},
		{
			name: "check with pending", apply: false,
			out:       reconcile.Outcome{Summary: reconcile.Summary{Entitled: 3, Provisioned: 1, Reactivated: 2}},
			wantTitle: "Check finished in 0s", wantColor: accentColor,
			want: []string{"A full sync would provision 1 · reactivate 2."},
		},
		{
			name: "check names who", apply: false,
			out: reconcile.Outcome{Summary: reconcile.Summary{Entitled: 102, Provisioned: 1, Suspended: 1, Plan: []domain.PlannedAction{
				{Type: domain.ActionDeprovision, Label: "Dana Lapsed", Reason: "no longer entitled"},
				{Type: domain.ActionProvision, Label: "Nora New", Reason: "entitled Wix member with no account yet"},
			}}},
			wantTitle: "Check finished in 0s", wantColor: accentColor,
			want: []string{
				"A full sync would provision 1 · suspend 1.",
				"**Pending** (2)\n• Nora New — provision: entitled Wix member with no account yet\n• Dana Lapsed — suspend: no longer entitled",
			},
		},
		{
			name: "applied leaves names to the pass report", apply: true,
			out: reconcile.Outcome{Summary: reconcile.Summary{Entitled: 5, Suspended: 1, Errors: 1, Plan: []domain.PlannedAction{
				{Type: domain.ActionDeprovision, Label: "Dana Lapsed", Done: true},
				{Type: domain.ActionProvision, Label: "Nora New"},
			}}},
			wantTitle: "Sync pass finished in 0s", wantColor: badColor,
			want: []string{"Suspended 1"}, notWant: []string{"Dana", "Nora"},
		},
		{
			name: "check, nothing pending", apply: false,
			out:       reconcile.Outcome{Summary: reconcile.Summary{Entitled: 3}},
			wantTitle: "Check finished in 0s", wantColor: accentColor,
			want: []string{"A full sync would change nothing."},
		},
		{
			name: "completed with errors", apply: true,
			out:       reconcile.Outcome{Summary: reconcile.Summary{Entitled: 3, Errors: 2, ErrorMessages: []string{"secret /var/db path"}}},
			wantTitle: "Sync pass finished in 0s", wantColor: badColor,
			want: []string{"2 errors"}, notWant: []string{"secret"},
		},
		{
			name: "safety guard withheld creations", apply: true,
			out: reconcile.Outcome{Summary: reconcile.Summary{Entitled: 90, Errors: 1, WithheldCreations: 84,
				ErrorMessages: []string{"creations withheld by safety guard: ..."}}},
			wantTitle: "Sync pass finished in 0s", wantColor: badColor,
			want: []string{"**Safety guard:** withheld 84 creations", "the dashboard's Plan page"},
		},
		{
			name: "pass failed", apply: true,
			out:       reconcile.Outcome{Err: errors.New("wix read failed: token=abc")},
			wantTitle: "Sync pass failed", wantColor: badColor,
			want: []string{"Plan page"}, notWant: []string{"token"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := outcomeEmbed(c.apply, c.out, "", "")
			if e.Title != c.wantTitle {
				t.Errorf("title = %q, want %q", e.Title, c.wantTitle)
			}
			if e.Color != c.wantColor {
				t.Errorf("color = %#x, want %#x", e.Color, c.wantColor)
			}
			for _, w := range c.want {
				if !strings.Contains(e.Description, w) {
					t.Errorf("description missing %q; got %q", w, e.Description)
				}
			}
			// Error text stays in the logs: it can name paths or tokens.
			for _, w := range c.notWant {
				if strings.Contains(e.Description, w) {
					t.Errorf("description contains %q; got %q", w, e.Description)
				}
			}
		})
	}
}

// recorder captures where an outcome was delivered.
type recorder struct {
	edits, posts int
	editErr      error
}

func (r *recorder) edit(context.Context, *discordgo.MessageEmbed) error { r.edits++; return r.editErr }
func (r *recorder) post(context.Context, *discordgo.MessageEmbed) error { r.posts++; return nil }

func TestAwaitOutcomeDelivery(t *testing.T) {
	cases := []struct {
		name      string
		noReply   bool          // the initial reply failed, so there's nothing to edit
		elapsed   time.Duration // time from the interaction to the pass ending
		editErr   error
		wantEdits int
		wantPosts int
	}{
		{"edits the reply", false, time.Minute, nil, 1, 0},
		{"posts when the edit fails", false, time.Minute, errors.New("unknown webhook"), 1, 1},
		{"posts once the token has expired", false, 20 * time.Minute, nil, 0, 1},
		{"posts when there was no reply", true, time.Minute, nil, 0, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := syncBot(t, nil)
			start := time.Now()
			b.now = func() time.Time { return start.Add(c.elapsed) }
			rec := &recorder{editErr: c.editErr}
			done := make(chan reconcile.Outcome, 1)
			done <- reconcile.Outcome{}
			edit := rec.edit
			if c.noReply {
				edit = nil
			}
			b.awaitOutcome(context.Background(), reply{done: done, apply: true}, edit, rec.post, start)
			if rec.edits != c.wantEdits || rec.posts != c.wantPosts {
				t.Errorf("edits=%d posts=%d, want edits=%d posts=%d", rec.edits, rec.posts, c.wantEdits, c.wantPosts)
			}
		})
	}
}

// At shutdown, awaitOutcome gives up instead of blocking on a pass that the
// runner is still unwinding.
func TestAwaitOutcomeStopsOnShutdown(t *testing.T) {
	b := syncBot(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := &recorder{}
	b.awaitOutcome(ctx, reply{done: make(chan reconcile.Outcome)}, rec.edit, rec.post, time.Now())
	if rec.edits+rec.posts != 0 {
		t.Errorf("delivered after shutdown: edits=%d posts=%d", rec.edits, rec.posts)
	}
}

// A long plan is cut down to fit Discord's description limit, with the rest
// summarised.
func TestOutcomeEmbedFitsLongPlan(t *testing.T) {
	var plan []domain.PlannedAction
	for i := 0; i < 200; i++ {
		plan = append(plan, domain.PlannedAction{Type: domain.ActionDeprovision,
			Label: strings.Repeat("x", 40), Reason: strings.Repeat("r", maxReasonLen)})
	}
	e := outcomeEmbed(false, reconcile.Outcome{Summary: reconcile.Summary{Suspended: 200, Plan: plan}}, "", "")
	if len(e.Description) > maxDescription {
		t.Fatalf("description is %d bytes, over %d", len(e.Description), maxDescription)
	}
	if !strings.Contains(e.Description, "more") {
		t.Errorf("want a +N more line; got %q", e.Description)
	}
}
