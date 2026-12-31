// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// This file is the bot's only write surface (issue #122): /doorman check and
// /doorman sync start a pass. It is deliberately separate from Reporter and
// Store, which stay read-only, so the ability to change anything shows up in
// the wiring (cli/serve.go passes a *Sync) rather than hiding behind a
// widened read interface.

// Runner starts a sync pass. *reconcile.Runner satisfies it; it is the same
// path the dashboard's Plan page buttons use.
type Runner interface {
	// Start begins a pass in the background. started is false if one is
	// already in flight (nothing new starts). If started, done receives the
	// pass's outcome once, when it ends.
	Start(apply bool) (done <-chan reconcile.Outcome, started bool)
}

// AuditLog records who triggered an applied pass. *store.SQLite and
// *store.Memory satisfy it.
type AuditLog interface {
	RecordAuditEntry(ctx context.Context, entry domain.AuditEntry) error
}

// Sync is what the bot needs to start passes. A nil *Sync (viewer mode, where
// this process runs no passes) makes both commands say so instead.
type Sync struct {
	Runner Runner
	Audit  AuditLog
}

// auditAction matches the dashboard's "Run full sync" button, so the audit log
// reads the same whichever surface started the pass.
const auditAction = "plan.reconcile"

// editWindow is how long after the interaction the bot still edits its reply.
// Discord's interaction token lasts 15 minutes; the margin covers clock skew and
// the time the edit request itself takes.
const editWindow = 14 * time.Minute

// reply is a handler's answer: the embed (and optional interactive components)
// to post now and, for a pass that started, where its outcome will arrive.
type reply struct {
	embed      *discordgo.MessageEmbed
	components []discordgo.MessageComponent
	ephemeral  bool
	// done is non-nil when a pass started; respond then edits the reply into
	// the outcome once it arrives.
	done  <-chan reconcile.Outcome
	apply bool
}

func (b *Bot) checkCommand(ctx context.Context, user *discordgo.User) reply {
	return b.startPass(ctx, user, false)
}

func (b *Bot) syncCommand(ctx context.Context, user *discordgo.User) reply {
	return b.startPass(ctx, user, true)
}

// startPass answers /doorman check (apply=false) and /doorman sync
// (apply=true).
//
// An applied pass runs even in check mode: the run mode only governs the
// periodic loop, and this is a manual, one-off pass, the same as the
// dashboard's "Run full sync" button.
func (b *Bot) startPass(ctx context.Context, user *discordgo.User, apply bool) reply {
	if b.sync == nil {
		return reply{embed: viewerModeEmbed(apply)}
	}
	done, started := b.sync.Runner.Start(apply)
	if !started {
		return reply{embed: alreadyRunningEmbed(apply)}
	}
	b.log.Info("discord: pass started", "apply", apply, "by", actor(user))
	// Only an applied pass is worth auditing, as on the dashboard: a read-only
	// check changes nothing. What the pass did is in reconcile_runs.
	if apply && b.sync.Audit != nil {
		err := b.sync.Audit.RecordAuditEntry(ctx, domain.AuditEntry{
			Actor: actor(user), Action: auditAction, Detail: "triggered a full sync pass from Discord",
		})
		if err != nil {
			// The pass is already running; failing the reply wouldn't stop it.
			b.log.Error("discord: record audit entry failed", "action", auditAction, "err", err)
		}
	}
	return reply{embed: startedEmbed(apply), done: done, apply: apply}
}

// actor names a Discord user for the audit log. The username is what a person
// recognises; the ID is what stays the same if they rename.
func actor(u *discordgo.User) string {
	if u == nil {
		return "discord:unknown"
	}
	return "discord:" + u.Username + " (" + u.ID + ")"
}

// interactionUser is who invoked the command. In a guild Discord sets Member
// (with its User); User is set only in DMs, which the command doesn't allow,
// but it is checked as a fallback.
func interactionUser(i *discordgo.InteractionCreate) *discordgo.User {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User
	}
	return i.User
}

// awaitOutcome waits for a started pass to end, then reports how it went. It
// runs on its own goroutine, after the reply has been sent.
//
// It only reads the outcome; nothing here can affect the pass, which runs on
// the runner's own goroutine and context. If shutdown comes first, it gives up
// quietly: the pass's own report (notifier.go) still covers what it did.
func (b *Bot) awaitOutcome(ctx context.Context, r reply, edit, post func(context.Context, *discordgo.MessageEmbed) error, ackedAt time.Time) {
	defer func() {
		if p := recover(); p != nil {
			b.log.Error("discord: outcome handler panicked", "panic", p)
		}
	}()
	select {
	case out := <-r.done:
		canEdit := edit != nil && b.now().Sub(ackedAt) < editWindow
		b.deliverOutcome(ctx, outcomeEmbed(r.apply, out, b.wixSiteID, b.dashboardURL), canEdit, edit, post)
	case <-ctx.Done():
	}
}

// deliverOutcome edits the original reply into the outcome when it still can,
// and otherwise (too late, or the edit failed) posts it to the channel as a
// new message.
func (b *Bot) deliverOutcome(ctx context.Context, embed *discordgo.MessageEmbed, canEdit bool, edit, post func(context.Context, *discordgo.MessageEmbed) error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if canEdit {
		err := edit(ctx, embed)
		if err == nil {
			return
		}
		b.log.Warn("discord: editing reply with pass outcome failed; posting it instead", "err", err)
	}
	if err := post(ctx, embed); err != nil {
		b.log.Error("discord: posting pass outcome failed", "err", err)
	}
}
