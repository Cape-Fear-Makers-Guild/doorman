// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// This file formats a reconcile pass report (issue #118). Like view.go it is a
// pure function of its input, so what the channel sees is tested directly.

const (
	// maxListed caps each list in a report; the rest are summarised as
	// "+N more" (the dashboard's plan page has the full list).
	maxListed = 15
	// maxReasonLen and maxErrorLen keep one long line from crowding out the
	// others within Discord's description limit.
	maxReasonLen = 160
	maxErrorLen  = 300
	// maxDescription is Discord's limit on an embed description.
	maxDescription = 4096
	// goodColor is the dashboard's --good green, used for a recovery.
	goodColor = 0x1a7f37
)

// actionVerbs gives each action type its wording in a report: what an applied
// pass did, and what a read-only pass would do. The order is the display order,
// matching the dashboard's plan page.
var actionVerbs = []struct{ typ, done, pending string }{
	{domain.ActionProvision, "provisioned", "provision"},
	{domain.ActionProvisionRole, "added role member from UniFi group", "add role member from UniFi group"},
	{domain.ActionConvertToRole, "converted manual member to role member", "convert manual member to role member"},
	{domain.ActionReactivate, "reactivated", "reactivate"},
	{domain.ActionCompleteUnifi, "created missing UniFi door user", "create missing UniFi door user"},
	{domain.ActionAdoptUnifi, "linked existing UniFi door user", "link existing UniFi door user"},
	{domain.ActionFixUnifiDrift, "restored UniFi door access", "restore UniFi door access"},
	{domain.ActionFixUnifiPolicy, "assigned missing UniFi access policy", "assign missing UniFi access policy"},
	{domain.ActionUpdateName, "updated name from Wix", "update name from Wix"},
	{domain.ActionSetPIN, "set door PIN from waiver", "set door PIN from waiver"},
	{domain.ActionCreateGoogle, "created Google account for role", "create Google account for role"},
	{domain.ActionRestoreGoogle, "reactivated Google account for role", "reactivate Google account for role"},
	{domain.ActionSuspendGoogle, "suspended Google account (role, door kept)", "suspend Google account (role, door kept)"},
	{domain.ActionDeprovision, "suspended", "suspend"},
	{domain.ActionResendWelcome, "resent welcome email", "resend welcome email"},
}

// listLimits are the list lengths reportEmbed tries in turn: maxListed, then
// shorter, until the description fits. Fifteen linked lines with long reasons
// in each of three lists would be several times Discord's limit.
var listLimits = []int{maxListed, 10, 5, 3, 1}

// reportEmbed renders a pass report. wixSiteID enables links to each member's
// Wix subscription, and dashboardURL a link to the dashboard's Plan page;
// empty disables them.
func reportEmbed(r reconcile.PassReport, wixSiteID, dashboardURL string) *discordgo.MessageEmbed {
	var desc string
	for _, limit := range listLimits {
		if desc = reportDescription(r, wixSiteID, dashboardURL, limit); len(desc) <= maxDescription {
			break
		}
	}

	mode := "applied"
	if !r.Apply {
		mode = "read-only"
	}
	title := "Sync pass (" + mode + ")"
	color := accentColor
	switch {
	case r.Failed:
		title = "Sync pass failed (" + mode + ")"
		color = badColor
	case len(r.Errors) > 0:
		color = badColor
	case r.Recovered:
		color = goodColor
	}
	return &discordgo.MessageEmbed{
		Title:       title,
		Color:       color,
		Description: truncate(desc, maxDescription), // backstop; the limits above make it rare
		Timestamp:   r.StartedAt.UTC().Format(time.RFC3339),
	}
}

// reportDescription is the report body with each list capped at limit lines.
func reportDescription(r reconcile.PassReport, wixSiteID, dashboardURL string, limit int) string {
	var sections []string
	if g := guardLine(r.WithheldCreations, r.WithheldSuspensions, r.WithheldPINs, dashboardURL); g != "" {
		sections = append(sections, g)
	}
	if r.Apply {
		if len(r.Changed) > 0 {
			sections = append(sections, actionSection("Changes", r.Changed, true, wixSiteID, limit))
		}
	} else {
		if len(r.NowPending) > 0 {
			sections = append(sections, actionSection("Now pending", r.NowPending, false, wixSiteID, limit))
		}
		if len(r.NoLongerPending) > 0 {
			sections = append(sections, actionSection("No longer pending", r.NoLongerPending, false, wixSiteID, limit))
		}
		if r.PlanEmpty {
			sections = append(sections, "The plan is empty: nothing is pending.")
		}
	}
	if len(r.Errors) > 0 {
		sections = append(sections, errorSection(r.Errors, limit))
	}
	if r.Recovered {
		sections = append(sections, "**Recovered:** the pass completed with no errors.")
	}
	return strings.Join(sections, "\n\n")
}

// guardLine summarises what the safety guards withheld (issue #114) and where
// a person can override them. Empty when nothing was withheld. Why the guard
// fired is in the pass's error list (and the Plan page).
func guardLine(creations, suspensions, pins int, dashboardURL string) string {
	var parts []string
	if creations > 0 {
		parts = append(parts, plural(creations, "creation"))
	}
	if suspensions > 0 {
		parts = append(parts, plural(suspensions, "suspension"))
	}
	if pins > 0 {
		parts = append(parts, plural(pins, "door PIN"))
	}
	if len(parts) == 0 {
		return ""
	}
	return "**Safety guard:** withheld " + strings.Join(parts, " and ") +
		". If they're real, apply them anyway from " + planPageLink(dashboardURL) + "."
}

// planPageLink names the dashboard's Plan page, as a link when the
// dashboard's URL (DASHBOARD_URL) is configured.
func planPageLink(dashboardURL string) string {
	if dashboardURL == "" {
		return "the dashboard's Plan page"
	}
	return "the [Plan page](" + strings.TrimRight(dashboardURL, "/") + "/plan)"
}

// actionSection lists actions under a heading, grouped in display order.
func actionSection(heading string, actions []domain.PlannedAction, done bool, wixSiteID string, limit int) string {
	ordered := slices.Clone(actions)
	slices.SortStableFunc(ordered, func(a, b domain.PlannedAction) int {
		if d := verbIndex(a.Type) - verbIndex(b.Type); d != 0 {
			return d
		}
		return strings.Compare(strings.ToLower(who(a)), strings.ToLower(who(b)))
	})
	lines := []string{fmt.Sprintf("**%s** (%d)", heading, len(ordered))}
	for i, a := range ordered {
		if i == limit {
			lines = append(lines, fmt.Sprintf("+%d more", len(ordered)-limit))
			break
		}
		lines = append(lines, actionLine(a, done, wixSiteID))
	}
	return strings.Join(lines, "\n")
}

// actionLine is one person and what's being done to them, e.g.
// "• [Jane Doe](https://manage.wix.com/…) — suspend: no longer entitled".
// The name links to the member's Wix subscription when there is one, since
// that's where the reason can be checked. Emails are left out: a name (or, with
// none, the Wix member id) is enough to identify someone.
func actionLine(a domain.PlannedAction, done bool, wixSiteID string) string {
	name := escape(who(a))
	if url := domain.WixSubscriptionURL(wixSiteID, a.WixSubscriptionID); url != "" {
		name = "[" + name + "](" + url + ")"
	}
	line := "• " + name + " — " + verb(a.Type, done)
	if a.Reason != "" {
		line += ": " + escape(truncate(a.Reason, maxReasonLen))
	}
	return line
}

func errorSection(errs []string, limit int) string {
	lines := []string{fmt.Sprintf("**Errors** (%d)", len(errs))}
	for i, e := range errs {
		if i == limit {
			lines = append(lines, fmt.Sprintf("+%d more", len(errs)-limit))
			break
		}
		lines = append(lines, "• "+escape(truncate(e, maxErrorLen)))
	}
	return strings.Join(lines, "\n")
}

// who names the person an action is about: their name, else whichever id the
// action carries.
func who(a domain.PlannedAction) string {
	switch {
	case strings.TrimSpace(a.Label) != "":
		return strings.TrimSpace(a.Label)
	case a.WixMemberID != "":
		return "Wix member " + a.WixMemberID
	default:
		return "member " + a.MemberID
	}
}

func verbIndex(typ string) int {
	for i, v := range actionVerbs {
		if v.typ == typ {
			return i
		}
	}
	return len(actionVerbs)
}

func verb(typ string, done bool) string {
	for _, v := range actionVerbs {
		if v.typ == typ {
			if done {
				return v.done
			}
			return v.pending
		}
	}
	return typ
}

// markdownEscaper backslash-escapes everything Discord markdown would interpret in a name,
// reason, or error line.
var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, `*`, `\*`, `_`, `\_`, "`", "\\`", `~`, `\~`, `|`, `\|`,
	`>`, `\>`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`, `#`, `\#`,
)

// escape makes text render literally, so a name like "*Bob*" or an error with
// brackets can't restyle the message or forge a link.
func escape(s string) string { return markdownEscaper.Replace(s) }

// truncate shortens s to at most n bytes, ending in "…", without splitting a
// UTF-8 character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const ellipsis = "…"
	cut := n - len(ellipsis)
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
