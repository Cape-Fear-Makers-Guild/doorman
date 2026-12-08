// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// This file formats the replies to /doorman check and /doorman sync. Like
// view.go, everything here is a pure function of its arguments.

// passName is how a reply names the pass: a "check" changes nothing, a "sync
// pass" applies.
func passName(apply bool) string {
	if apply {
		return "Sync pass"
	}
	return "Check"
}

func startedEmbed(apply bool) *discordgo.MessageEmbed {
	desc := "Running a read-only check. Nothing in Google or UniFi will change. I'll update this message when it's done."
	if apply {
		desc = "Running a full sync pass. It will apply changes to Google and UniFi. I'll update this message when it's done."
	}
	return &discordgo.MessageEmbed{Title: passName(apply) + " started", Color: accentColor, Description: desc}
}

func alreadyRunningEmbed(apply bool) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title:       passName(apply) + " not started",
		Color:       accentColor,
		Description: "A pass is already running, so nothing new was started. Try again when it's done (`/doorman status` shows whether one is running).",
	}
}

func viewerModeEmbed(apply bool) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title:       passName(apply) + " not started",
		Color:       badColor,
		Description: "This Doorman is running in viewer mode, so it can't run passes. Passes are run by another process.",
	}
}

// outcomeEmbed is what the reply becomes once the pass ends: the counts and,
// for a check, who a full sync would change. wixSiteID links each name to the member's Wix subscription,
// and dashboardURL links the Plan page; empty disables them.
func outcomeEmbed(apply bool, out reconcile.Outcome, wixSiteID, dashboardURL string) *discordgo.MessageEmbed {
	name := passName(apply)
	if out.Err != nil {
		// No detail: the error can carry internals (see errorEmbed). The
		// dashboard and the service logs have it.
		return &discordgo.MessageEmbed{
			Title:       name + " failed",
			Color:       badColor,
			Description: "The pass couldn't run. See the dashboard's Plan page or the service logs.",
		}
	}
	s := out.Summary
	color := accentColor
	if s.Errors > 0 {
		color = badColor
	}
	var desc string
	for _, limit := range listLimits {
		if desc = outcomeDescription(apply, s, wixSiteID, dashboardURL, limit); len(desc) <= maxDescription {
			break
		}
	}
	return &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("%s finished in %s", name, humanDuration(s.Duration)),
		Color:       color,
		Description: truncate(desc, maxDescription), // backstop; the limits above make it rare
	}
}

// outcomeDescription is the outcome's body with the list of people capped at
// limit lines.
func outcomeDescription(apply bool, s reconcile.Summary, wixSiteID, dashboardURL string, limit int) string {
	lines := []string{outcomeCounts(apply, s)}
	if s.Errors > 0 {
		lines = append(lines, plural(s.Errors, "error")+". See "+planPageLink(dashboardURL)+".")
	}
	if g := guardLine(s.WithheldCreations, s.WithheldSuspensions, s.WithheldPINs, dashboardURL); g != "" {
		lines = append(lines, g)
	}
	sections := []string{strings.Join(lines, "\n")}
	// An applied pass's pass report (notifier.go) already names who changed,
	// so only a check lists people here.
	if !apply && len(s.Plan) > 0 {
		sections = append(sections, actionSection("Pending", s.Plan, false, wixSiteID, limit))
	}
	return strings.Join(sections, "\n\n")
}

// outcomeCounts says what the pass did (applied) or would do (check), listing
// only the non-zero counts.
func outcomeCounts(apply bool, s reconcile.Summary) string {
	counts := []struct {
		n          int
		did, would string
	}{
		{s.Provisioned, "provisioned", "provision"},
		{s.Reactivated, "reactivated", "reactivate"},
		{s.Suspended, "suspended", "suspend"},
		{s.WelcomeSent, "welcomed", "welcome"},
	}
	var parts []string
	for _, c := range counts {
		if c.n == 0 {
			continue
		}
		if apply {
			parts = append(parts, fmt.Sprintf("%s %d", c.did, c.n))
		} else {
			parts = append(parts, fmt.Sprintf("%s %d", c.would, c.n))
		}
	}
	entitled := plural(s.Entitled, "entitled member")
	switch {
	case len(parts) == 0 && apply:
		return entitled + ". Nothing needed changing."
	case len(parts) == 0:
		return entitled + ". A full sync would change nothing."
	case apply:
		return entitled + ". " + capitalize(strings.Join(parts, " · ")) + "."
	default:
		return entitled + ". A full sync would " + strings.Join(parts, " · ") + "."
	}
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
