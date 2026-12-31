// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"fmt"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

const (
	// warnColor is amber, used for lower-confidence or mismatch prompts.
	warnColor = 0xd97706
	// mutedColor is slate grey, used for dismissed prompts.
	mutedColor = 0x6b7280
	// maxButtonLabel is Discord's 80-character limit for button labels.
	maxButtonLabel = 80
	// maxSelectLabel is Discord's 100-character limit for select option labels
	// and autocomplete choice names.
	maxSelectLabel = 100
	// maxSelectOptions is Discord's cap on options in one StringSelectMenu and
	// choices in one autocomplete response.
	maxSelectOptions = 25
)

// sponsorOption is one eligible active Family-plan sponsor for pickers and
// autocomplete.
type sponsorOption struct {
	MemberID          string
	Name              string
	Email             string
	PlanName          string
	WixSubscriptionID string
	DependentCount    int
}

// unmatchedWaiverOption is one unmatched adult waiver eligible to be linked
// from Discord (/doorman family link or /doorman family pending).
type unmatchedWaiverOption struct {
	WaiverID        string
	SignerName      string
	Email           string
	SignedAt        string
	Dismissed       bool
	MatchKind       string
	SuggestedTarget string // human-readable hint if a suggestion exists
}

// existingMemberOption is a manual or lapsed-Wix member eligible to become a
// family dependent via /doorman family link.
type existingMemberOption struct {
	MemberID string
	Name     string
	Email    string
	Note     string // e.g. "lapsed Wix member" or "manual member"
}

// familySummary is one active Family-plan sponsor and their dependents, for
// /doorman family list.
type familySummary struct {
	Sponsor    sponsorOption
	Dependents []string
}

// waiverPromptMessage renders one proactive Discord prompt card (embed +
// action components) for a newly matched unmatched adult waiver.
func waiverPromptMessage(p reconcile.WaiverPromptNotice, wixSiteID, dashboardURL string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	switch p.Kind {
	case domain.WaiverSuggestName:
		return nameMismatchCard(p, wixSiteID, dashboardURL)
	default:
		return familyMatchCard(p, wixSiteID)
	}
}

func nameMismatchCard(p reconcile.WaiverPromptNotice, wixSiteID, dashboardURL string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	waiverLink := linkOrEscape(p.SignerName, domain.WaiverURL(p.WaiverID))
	waiverMeta := formatWaiverMeta(p.Email, p.SignedAt)

	lines := []string{
		fmt.Sprintf("**Waiver:** %s (%s)", waiverLink, waiverMeta),
	}
	if len(p.Candidates) == 1 {
		c := p.Candidates[0]
		lines = append(lines, fmt.Sprintf("**Existing member (no waiver):** %s%s",
			memberLink(c, wixSiteID, dashboardURL), formatCandidateEmail(c.Email)))
	} else {
		lines = append(lines, "**Existing members (no waiver):**")
		for _, c := range p.Candidates {
			lines = append(lines, "• "+memberLink(c, wixSiteID, dashboardURL)+formatCandidateEmail(c.Email))
		}
	}
	lines = append(lines, "",
		"Emails didn't match, so Doorman skipped family suggestions. Check both links to fix any typo, or link this waiver directly:")

	embed := &discordgo.MessageEmbed{
		Title:       "Unmatched waiver — possible typo for existing member",
		Color:       warnColor,
		Description: truncate(strings.Join(lines, "\n"), maxDescription),
	}

	var rows []discordgo.MessageComponent
	if len(p.Candidates) == 1 {
		c := p.Candidates[0]
		rows = append(rows, discordgo.ActionsRow{
			Components: []discordgo.MessageComponent{
				discordgo.Button{
					Label:    truncate("Link waiver to "+c.Name, maxButtonLabel),
					Style:    discordgo.PrimaryButton,
					CustomID: "wv:link:" + p.WaiverID,
				},
				discordgo.Button{
					Label:    "Link as family member instead",
					Style:    discordgo.SecondaryButton,
					CustomID: "fam:other:" + p.WaiverID,
				},
				discordgo.Button{
					Label:    "Dismiss",
					Style:    discordgo.SecondaryButton,
					CustomID: "fam:ignore:" + p.WaiverID,
				},
			},
		})
	} else {
		opts := make([]discordgo.SelectMenuOption, 0, min(len(p.Candidates), maxSelectOptions))
		for i, c := range p.Candidates {
			if i >= maxSelectOptions {
				break
			}
			opts = append(opts, discordgo.SelectMenuOption{
				Label:       truncate(c.Name, maxSelectLabel),
				Value:       c.MemberID,
				Description: truncate(c.Email, maxSelectLabel),
			})
		}
		rows = append(rows,
			discordgo.ActionsRow{
				Components: []discordgo.MessageComponent{
					discordgo.SelectMenu{
						MenuType:    discordgo.StringSelectMenu,
						CustomID:    "wv:pick:" + p.WaiverID,
						Placeholder: "Link waiver to an existing member...",
						Options:     opts,
					},
				},
			},
			discordgo.ActionsRow{
				Components: []discordgo.MessageComponent{
					discordgo.Button{
						Label:    "Link as family member instead",
						Style:    discordgo.SecondaryButton,
						CustomID: "fam:other:" + p.WaiverID,
					},
					discordgo.Button{
						Label:    "Dismiss",
						Style:    discordgo.SecondaryButton,
						CustomID: "fam:ignore:" + p.WaiverID,
					},
				},
			},
		)
	}
	return embed, rows
}

func familyMatchCard(p reconcile.WaiverPromptNotice, wixSiteID string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	isAddress := p.Kind == domain.WaiverSuggestFamilyAddress
	waiverLink := linkOrEscape(p.SignerName, domain.WaiverURL(p.WaiverID))
	waiverMeta := formatWaiverMeta(p.Email, p.SignedAt)

	reason := "*same last name (address didn't match)*"
	color := warnColor
	confirmStyle := discordgo.SecondaryButton
	if isAddress {
		reason = "**same address**"
		color = accentColor
		confirmStyle = discordgo.SuccessButton
	}

	lines := []string{fmt.Sprintf("**%s** (%s)", waiverLink, waiverMeta)}
	if len(p.Candidates) == 1 {
		c := p.Candidates[0]
		spLink := linkOrEscape(c.Name, domain.WixSubscriptionURL(wixSiteID, c.WixSubscriptionID))
		planNote := ""
		if c.PlanName != "" {
			planNote = " (" + escape(c.PlanName) + ")"
		}
		prefix := "Possible match:"
		if isAddress {
			prefix = "Matches"
		}
		lines = append(lines, fmt.Sprintf("%s **%s**%s — %s", prefix, spLink, planNote, reason))
	} else {
		lines = append(lines, fmt.Sprintf("Possible family sponsors (%s):", reason))
		for _, c := range p.Candidates {
			spLink := linkOrEscape(c.Name, domain.WixSubscriptionURL(wixSiteID, c.WixSubscriptionID))
			if c.PlanName != "" {
				lines = append(lines, fmt.Sprintf("• %s (%s)", spLink, escape(c.PlanName)))
			} else {
				lines = append(lines, "• "+spLink)
			}
		}
	}

	embed := &discordgo.MessageEmbed{
		Title:       "Possible family member",
		Color:       color,
		Description: truncate(strings.Join(lines, "\n"), maxDescription),
	}

	var rows []discordgo.MessageComponent
	if len(p.Candidates) == 1 {
		c := p.Candidates[0]
		rows = append(rows, discordgo.ActionsRow{
			Components: []discordgo.MessageComponent{
				discordgo.Button{
					Label:    truncate("Add to "+c.Name+"'s family", maxButtonLabel),
					Style:    confirmStyle,
					CustomID: "fam:ok:" + p.WaiverID,
				},
				discordgo.Button{
					Label:    "Pick another sponsor",
					Style:    discordgo.SecondaryButton,
					CustomID: "fam:other:" + p.WaiverID,
				},
				discordgo.Button{
					Label:    "Not a member",
					Style:    discordgo.DangerButton,
					CustomID: "fam:ignore:" + p.WaiverID,
				},
			},
		})
	} else {
		opts := make([]discordgo.SelectMenuOption, 0, min(len(p.Candidates), maxSelectOptions))
		for i, c := range p.Candidates {
			if i >= maxSelectOptions {
				break
			}
			opts = append(opts, discordgo.SelectMenuOption{
				Label:       truncate(c.Name, maxSelectLabel),
				Value:       c.MemberID,
				Description: truncate(c.PlanName, maxSelectLabel),
			})
		}
		rows = append(rows,
			discordgo.ActionsRow{
				Components: []discordgo.MessageComponent{
					discordgo.SelectMenu{
						MenuType:    discordgo.StringSelectMenu,
						CustomID:    "fam:pick:" + p.WaiverID,
						Placeholder: "Choose family sponsor...",
						Options:     opts,
					},
				},
			},
			discordgo.ActionsRow{
				Components: []discordgo.MessageComponent{
					discordgo.Button{
						Label:    "Pick another sponsor",
						Style:    discordgo.SecondaryButton,
						CustomID: "fam:other:" + p.WaiverID,
					},
					discordgo.Button{
						Label:    "Not a member",
						Style:    discordgo.DangerButton,
						CustomID: "fam:ignore:" + p.WaiverID,
					},
				},
			},
		)
	}
	return embed, rows
}

func sponsorPickerComponents(waiverID, origMsgID string, sponsors []sponsorOption) []discordgo.MessageComponent {
	opts := make([]discordgo.SelectMenuOption, 0, min(len(sponsors), maxSelectOptions))
	for i, sp := range sponsors {
		if i >= maxSelectOptions {
			break
		}
		desc := sp.PlanName
		if sp.DependentCount > 0 {
			desc = fmt.Sprintf("%s · %s", sp.PlanName, plural(sp.DependentCount, "dependent"))
		}
		opts = append(opts, discordgo.SelectMenuOption{
			Label:       truncate(sp.Name, maxSelectLabel),
			Value:       sp.MemberID,
			Description: truncate(desc, maxSelectLabel),
		})
	}
	return []discordgo.MessageComponent{
		discordgo.ActionsRow{
			Components: []discordgo.MessageComponent{
				discordgo.SelectMenu{
					MenuType:    discordgo.StringSelectMenu,
					CustomID:    "fam:sel:" + waiverID + "|" + origMsgID,
					Placeholder: "Select an active Family-plan sponsor...",
					Options:     opts,
				},
			},
		},
	}
}

func sponsorSearchModal(waiverID, origMsgID string) *discordgo.InteractionResponseData {
	return &discordgo.InteractionResponseData{
		CustomID: "fam:modal:" + waiverID + "|" + origMsgID,
		Title:    "Find Family-plan sponsor",
		Components: []discordgo.MessageComponent{
			discordgo.ActionsRow{
				Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    "query",
						Label:       "Sponsor name or email",
						Style:       discordgo.TextInputShort,
						Placeholder: "e.g. Fox",
						Required:    true,
						MinLength:   1,
						MaxLength:   60,
					},
				},
			},
		},
	}
}

func linkedFamilyEmbed(dependentName, sponsorName, who string, createdDoor, startedSync, syncMode bool) *discordgo.MessageEmbed {
	action := fmt.Sprintf("Added **%s** to **%s**'s family", escape(dependentName), escape(sponsorName))
	if !createdDoor {
		action = fmt.Sprintf("Linked **%s** to **%s**'s family", escape(dependentName), escape(sponsorName))
	}
	lines := []string{action + " (by " + escape(who) + ")."}
	switch {
	case syncMode && startedSync:
		lines = append(lines, "Running a full sync pass now so door access and PIN update right away.")
	case syncMode && !startedSync:
		lines = append(lines, "A sync pass is already running — door access and PIN will update on the next pass.")
	case !syncMode && startedSync:
		lines = append(lines, "Running a read-only check to refresh status. Run `/doorman sync` to apply door changes.")
	default:
		lines = append(lines, "Run `/doorman sync` to apply door changes.")
	}
	return &discordgo.MessageEmbed{
		Title:       "Family member linked",
		Color:       goodColor,
		Description: strings.Join(lines, "\n"),
	}
}

func linkedWaiverEmbed(waiverName, memberName, who string, startedSync, syncMode bool) *discordgo.MessageEmbed {
	lines := []string{
		fmt.Sprintf("Linked **%s**'s waiver to **%s** (by %s).", escape(waiverName), escape(memberName), escape(who)),
	}
	switch {
	case syncMode && startedSync:
		lines = append(lines, "Running a full sync pass now so their waiver status and door PIN update right away.")
	case syncMode && !startedSync:
		lines = append(lines, "A sync pass is already running — their door PIN will update on the next pass.")
	default:
		lines = append(lines, "Run `/doorman sync` to apply their door PIN.")
	}
	return &discordgo.MessageEmbed{
		Title:       "Waiver linked",
		Color:       goodColor,
		Description: strings.Join(lines, "\n"),
	}
}

func dismissedPromptEmbed(waiverName, who string) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title:       "Waiver dismissed",
		Color:       mutedColor,
		Description: fmt.Sprintf("Dismissed **%s** (by %s). You can still link them later with `/doorman family link`.", escape(waiverName), escape(who)),
	}
}

func familyErrorEmbed(title, msg string) *discordgo.MessageEmbed {
	return &discordgo.MessageEmbed{
		Title:       title,
		Color:       badColor,
		Description: msg,
	}
}

func familyPendingMessage(items []unmatchedWaiverOption, wixSiteID string) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	if len(items) == 0 {
		return &discordgo.MessageEmbed{
			Title:       "Pending unmatched waivers",
			Color:       goodColor,
			Description: "No pending unmatched adult waivers right now.",
		}, nil
	}
	const limit = 10
	shown := items
	if len(shown) > limit {
		shown = shown[:limit]
	}
	lines := make([]string, 0, len(shown)+2)
	opts := make([]discordgo.SelectMenuOption, 0, len(shown))
	for _, it := range shown {
		link := linkOrEscape(it.SignerName, domain.WaiverURL(it.WaiverID))
		meta := it.SignedAt
		if it.Email != "" {
			meta = "`" + escape(it.Email) + "` · " + meta
		}
		hint := ""
		if it.SuggestedTarget != "" {
			hint = " — " + escape(it.SuggestedTarget)
		}
		lines = append(lines, fmt.Sprintf("• %s (%s)%s", link, meta, hint))

		desc := it.SignedAt
		if it.Email != "" {
			desc = it.Email + " · " + it.SignedAt
		}
		opts = append(opts, discordgo.SelectMenuOption{
			Label:       truncate(it.SignerName, maxSelectLabel),
			Value:       it.WaiverID,
			Description: truncate(desc, maxSelectLabel),
		})
	}
	if len(items) > limit {
		lines = append(lines, fmt.Sprintf("\n+%d more — use `/doorman family link` to search all.", len(items)-limit))
	}
	embed := &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("Pending unmatched waivers (%d)", len(items)),
		Color:       accentColor,
		Description: truncate(strings.Join(lines, "\n"), maxDescription),
	}
	comps := []discordgo.MessageComponent{
		discordgo.ActionsRow{
			Components: []discordgo.MessageComponent{
				discordgo.SelectMenu{
					MenuType:    discordgo.StringSelectMenu,
					CustomID:    "fam:pend",
					Placeholder: "Pick a waiver to link to a family...",
					Options:     opts,
				},
			},
		},
	}
	return embed, comps
}

func familyListEmbed(families []familySummary, wixSiteID string) *discordgo.MessageEmbed {
	if len(families) == 0 {
		return &discordgo.MessageEmbed{
			Title:       "Active family plans",
			Color:       accentColor,
			Description: "No active Family-plan sponsors found.",
		}
	}
	lines := make([]string, 0, len(families))
	for _, f := range families {
		sp := linkOrEscape(f.Sponsor.Name, domain.WixSubscriptionURL(wixSiteID, f.Sponsor.WixSubscriptionID))
		if len(f.Dependents) == 0 {
			lines = append(lines, fmt.Sprintf("**%s** (%s) — *no dependents linked yet*", sp, escape(f.Sponsor.PlanName)))
			continue
		}
		escaped := make([]string, len(f.Dependents))
		for i, d := range f.Dependents {
			escaped[i] = escape(d)
		}
		lines = append(lines, fmt.Sprintf("**%s** (%s) — %s", sp, escape(f.Sponsor.PlanName), strings.Join(escaped, ", ")))
	}
	return &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("Active family plans (%d)", len(families)),
		Color:       accentColor,
		Description: truncate(strings.Join(lines, "\n"), maxDescription),
	}
}

func linkOrEscape(label, href string) string {
	esc := escape(label)
	if href == "" {
		return esc
	}
	return "[" + esc + "](" + href + ")"
}

func memberLink(c reconcile.WaiverPromptCandidate, wixSiteID, dashboardURL string) string {
	if url := domain.WixSubscriptionURL(wixSiteID, c.WixSubscriptionID); url != "" {
		return "[" + escape(c.Name) + "](" + url + ")"
	}
	if dashboardURL != "" && c.MemberID != "" {
		return "[" + escape(c.Name) + "](" + strings.TrimRight(dashboardURL, "/") + "/members/" + c.MemberID + ")"
	}
	return escape(c.Name)
}

func formatCandidateEmail(email string) string {
	if email == "" {
		return ""
	}
	return " (`" + escape(email) + "`)"
}

func formatWaiverMeta(email string, signedAt interface{ Format(string) string; IsZero() bool }) string {
	var parts []string
	if email != "" {
		parts = append(parts, "`"+escape(email)+"`")
	}
	if !signedAt.IsZero() {
		parts = append(parts, "signed "+signedAt.Format("Jan 2"))
	}
	if len(parts) == 0 {
		return "no email"
	}
	return strings.Join(parts, " · ")
}
