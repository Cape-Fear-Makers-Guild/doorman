// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// This file is the bot's presentation layer, mirroring internal/web's split
// between handlers.go (gather) and view.go (format). Everything here is a pure
// function of a Snapshot, which is what keeps the formatting decisions — and
// their tests — independent of both the store and the gateway.

const (
	// accentColor is the dashboard's teal brand accent (--accent, see
	// STYLEGUIDE.md) so a /status reply reads as the same product as the web UI.
	accentColor = 0x0d9488
	// badColor is the dashboard's --bad red, used when /status can't answer.
	badColor = 0xcf222e
)

// statusEmbed renders a Snapshot as the embed posted back to Discord.
func statusEmbed(s Snapshot) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title: "Doorman status",
		Color: accentColor,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "Bot", Value: botLine(s)},
			{Name: "Mode", Value: modeLine(s), Inline: true},
			{Name: "Members", Value: membersLine(s), Inline: true},
			{Name: "Last reconcile pass", Value: lastRunLine(s)},
		},
	}
}

// errorEmbed is the reply when the store read failed. It deliberately carries no
// detail: the reply lands in a channel, while the underlying error can name the
// database path or driver internals, so that goes to the log instead.
func errorEmbed() *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title:       "Doorman status",
		Color:       badColor,
		Description: "Couldn't read Doorman's state. Check the service logs.",
	}
}

// botLine describes the bot itself: how long it's been up, the round-trip to
// Discord, and which build is running.
func botLine(s Snapshot) string {
	parts := []string{"up " + humanDuration(s.Uptime)}
	// Discard an implausible latency rather than print it. discordgo computes
	// this as (last ack - last send) with no synchronisation, and just after a
	// connect the ack is refreshed while the send timestamp is still zero, which
	// briefly renders as a duration measured in centuries.
	if s.GatewayLatency > 0 && s.GatewayLatency < time.Minute {
		parts = append(parts, fmt.Sprintf("gateway %dms", s.GatewayLatency.Milliseconds()))
	}
	parts = append(parts, s.Version)
	return strings.Join(parts, " · ")
}

// modeLine reports the run mode and, in check/sync mode, whether a pass is in
// flight right now.
func modeLine(s Snapshot) string {
	mode := s.Mode
	if mode == "" {
		mode = "unknown"
	}
	if s.Reconciling {
		return mode + " · reconciling now"
	}
	return mode
}

func membersLine(s Snapshot) string {
	parts := []string{fmt.Sprintf("%d active of %d", s.ActiveMembers, s.Members)}
	if s.Problems > 0 {
		parts = append(parts, plural(s.Problems, "problem"))
	}
	if s.Unmatched > 0 {
		parts = append(parts, plural(s.Unmatched, "unmatched record"))
	}
	return strings.Join(parts, " · ")
}

// lastRunLine summarises the most recent reconcile pass: when it ran, whether it
// applied or was read-only, what it did, and how many actions it left pending.
func lastRunLine(s Snapshot) string {
	line := completedRunLine(s)
	if s.LatestFailure != nil {
		// No detail: like errorEmbed, the error text can carry internals, and
		// the dashboard shows it.
		line = fmt.Sprintf("latest pass failed %s ago — see the dashboard\nlast completed: %s",
			humanDuration(s.LatestFailureAge), line)
	}
	return line
}

// completedRunLine summarises the latest pass that completed.
func completedRunLine(s Snapshot) string {
	if s.LastRun == nil {
		// Viewer mode reads a database some other process writes, so "no pass
		// yet" there means a different thing than it does under check/sync.
		if s.Mode == "viewer" {
			return "none recorded — in viewer mode, passes are run by another process"
		}
		return "none yet"
	}
	run := *s.LastRun
	kind := "applied"
	if run.DryRun {
		kind = "read-only"
	}
	errs := "no errors"
	if run.Errors > 0 {
		errs = plural(run.Errors, "error")
	}
	return fmt.Sprintf("%s ago · %s · %s\n%d entitled · %d provisioned · %d reactivated · %d suspended · %d welcomed\n%s",
		humanDuration(s.LastRunAge), kind, errs,
		run.Entitled, run.Provisioned, run.Reactivated, run.Suspended, run.WelcomeSent,
		plural(s.PendingActions, "pending action"))
}

// humanDuration renders a duration at one significant unit ("42s", "6m", "2h",
// "3d"). It is close to the dashboard's `ago` helper (internal/web/view.go) but
// deliberately not identical: `ago` collapses anything under a minute to "just
// now", which reads wrong for an uptime ("up just now").
func humanDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
