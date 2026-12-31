// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// FamilyStore is the store slice the Discord family-linking flows need.
// *store.SQLite and *store.Memory satisfy it.
type FamilyStore interface {
	ListAll(ctx context.Context) ([]*domain.Member, error)
	ListMemberStatus(ctx context.Context) (map[string]domain.MemberStatus, error)
	LoadWaivers(ctx context.Context) (domain.WaiverSnapshot, error)
	ListWaiverLinks(ctx context.Context) ([]domain.WaiverLink, error)
	ListWaiverSuggestions(ctx context.Context) ([]domain.WaiverSuggestion, error)
	ListWaiverPrompts(ctx context.Context) (map[string]domain.WaiverPrompt, error)
	LinkWaiver(ctx context.Context, l domain.WaiverLink) error
	UpsertWaiverPrompt(ctx context.Context, p domain.WaiverPrompt) error
}

// Family wires Discord family-linking interactions and /doorman family commands.
// In viewer mode Do is nil, so read-only commands (/doorman family list) still
// work while mutating actions refuse cleanly.
type Family struct {
	Store        FamilyStore
	Do           func(ctx context.Context, op reconcile.Op) (*domain.Member, error)
	StartSync    func(apply bool) (<-chan reconcile.Outcome, bool)
	ApplyEnabled func() bool
	Audit        AuditLog
	FamilyPlans  []string
}

// SetFamily attaches family-linking capabilities to b. Call before Run.
func (b *Bot) SetFamily(f *Family) { b.family = f }

// familyActionResult is the outcome of one Discord family/waiver mutation.
type familyActionResult struct {
	embed         *discordgo.MessageEmbed
	ephemeral     bool
	origChannelID string
	origMessageID string
	done          <-chan reconcile.Outcome
	apply         bool
}

func (b *Bot) activeFamilySponsors(ctx context.Context) ([]sponsorOption, error) {
	if b.family == nil || b.family.Store == nil {
		return nil, nil
	}
	members, err := b.family.Store.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	statuses, err := b.family.Store.ListMemberStatus(ctx)
	if err != nil {
		return nil, err
	}
	depCount := map[string]int{}
	for _, m := range members {
		if m.SponsorID != "" {
			depCount[m.SponsorID]++
		}
	}
	var out []sponsorOption
	for _, m := range members {
		if domain.CanSponsor(m) != nil {
			continue
		}
		st, hasStatus := statuses[m.ID]
		entitled := m.Status == domain.StatusMemberActive
		plan := m.PlanName
		if hasStatus {
			entitled = st.WixEntitled
			if st.WixPlanName != "" {
				plan = st.WixPlanName
			}
		}
		if !entitled || !reconcile.IsFamilyPlan(plan, b.family.FamilyPlans) {
			continue
		}
		out = append(out, sponsorOption{
			MemberID:          m.ID,
			Name:              memberDisplayName(m),
			Email:             m.PersonalEmail,
			PlanName:          plan,
			WixSubscriptionID: st.WixSubscriptionID,
			DependentCount:    depCount[m.ID],
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (b *Bot) unmatchedAdultWaivers(ctx context.Context, includeDismissed bool) ([]unmatchedWaiverOption, error) {
	if b.family == nil || b.family.Store == nil {
		return nil, nil
	}
	snap, err := b.family.Store.LoadWaivers(ctx)
	if err != nil {
		return nil, err
	}
	links, err := b.family.Store.ListWaiverLinks(ctx)
	if err != nil {
		return nil, err
	}
	statuses, err := b.family.Store.ListMemberStatus(ctx)
	if err != nil {
		return nil, err
	}
	prompts, err := b.family.Store.ListWaiverPrompts(ctx)
	if err != nil {
		return nil, err
	}
	suggs, err := b.family.Store.ListWaiverSuggestions(ctx)
	if err != nil {
		return nil, err
	}
	members, err := b.family.Store.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(members))
	for _, m := range members {
		names[m.ID] = memberDisplayName(m)
	}

	used := map[string]bool{}
	for _, l := range links {
		if l.MinorName == "" {
			used[l.WaiverID] = true
		}
	}
	for _, st := range statuses {
		if st.WaiverID != "" && st.WaiverState != domain.WaiverStateMinor {
			used[st.WaiverID] = true
		}
	}

	// Best hint per waiver from last pass's suggestions.
	hintByWaiver := map[string]struct{ kind, target string }{}
	for _, g := range suggs {
		if g.MinorName != "" || g.MemberID == "" {
			continue
		}
		if _, exists := hintByWaiver[g.WaiverID]; exists && g.Kind != domain.WaiverSuggestFamilyAddress {
			continue
		}
		target := names[g.MemberID]
		if target == "" {
			continue
		}
		switch g.Kind {
		case domain.WaiverSuggestFamilyAddress:
			hintByWaiver[g.WaiverID] = struct{ kind, target string }{g.Kind, "same address as " + target}
		case domain.WaiverSuggestFamilyLastName:
			hintByWaiver[g.WaiverID] = struct{ kind, target string }{g.Kind, "same last name as " + target}
		case domain.WaiverSuggestName:
			hintByWaiver[g.WaiverID] = struct{ kind, target string }{g.Kind, "possible typo for " + target}
		}
	}

	type row struct {
		opt      unmatchedWaiverOption
		signedAt time.Time
	}
	var rows []row
	for _, w := range snap.Waivers {
		if w.Age != domain.WaiverAgeAdult || used[w.ID] {
			continue
		}
		p := prompts[w.ID]
		if p.Status == domain.WaiverPromptLinked {
			continue
		}
		dismissed := p.Status == domain.WaiverPromptDismissed
		if dismissed && !includeDismissed {
			continue
		}
		signed := "unknown date"
		if !w.SignedAt.IsZero() {
			signed = w.SignedAt.Format("Jan 2")
		}
		hint := hintByWaiver[w.ID]
		rows = append(rows, row{
			opt: unmatchedWaiverOption{
				WaiverID:        w.ID,
				SignerName:      waiverDisplayName(w),
				Email:           w.Email,
				SignedAt:        signed,
				Dismissed:       dismissed,
				MatchKind:       hint.kind,
				SuggestedTarget: hint.target,
			},
			signedAt: w.SignedAt,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].opt.Dismissed != rows[j].opt.Dismissed {
			return !rows[i].opt.Dismissed
		}
		if !rows[i].signedAt.Equal(rows[j].signedAt) {
			return rows[i].signedAt.After(rows[j].signedAt)
		}
		return rows[i].opt.SignerName < rows[j].opt.SignerName
	})
	out := make([]unmatchedWaiverOption, len(rows))
	for i, r := range rows {
		out[i] = r.opt
	}
	return out, nil
}

func (b *Bot) eligibleExistingMembers(ctx context.Context) ([]existingMemberOption, error) {
	if b.family == nil || b.family.Store == nil {
		return nil, nil
	}
	members, err := b.family.Store.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	statuses, err := b.family.Store.ListMemberStatus(ctx)
	if err != nil {
		return nil, err
	}
	var out []existingMemberOption
	for _, m := range members {
		if !domain.Allows(m, domain.MutateBecomeDependent) {
			continue
		}
		if m.ManagedBy == domain.ManagedByManual {
			out = append(out, existingMemberOption{
				MemberID: m.ID, Name: memberDisplayName(m), Email: m.PersonalEmail, Note: "manual member",
			})
			continue
		}
		if m.SponsorID != "" {
			continue
		}
		entitled := m.Status != domain.StatusMemberSuspended
		if st, ok := statuses[m.ID]; ok {
			entitled = st.WixEntitled
		}
		if entitled {
			continue
		}
		out = append(out, existingMemberOption{
			MemberID: m.ID, Name: memberDisplayName(m), Email: m.PersonalEmail, Note: "lapsed Wix member",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// linkWaiverToFamily provisions a new family dependent from waiverID under
// sponsorID, links their waiver, updates waiver_prompts, records an audit row,
// and starts a follow-up sync pass.
func (b *Bot) linkWaiverToFamily(ctx context.Context, waiverID, sponsorID string, user *discordgo.User) familyActionResult {
	if b.family == nil || b.family.Do == nil {
		return familyActionResult{
			embed:     familyErrorEmbed("Can't link family member", "This Doorman is running in viewer mode, so it can't make changes."),
			ephemeral: true,
		}
	}
	w, ok, err := b.findWaiver(ctx, waiverID)
	if err != nil {
		b.log.Error("discord: load waivers failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	if !ok {
		return familyActionResult{embed: familyErrorEmbed("Waiver not found", "That waiver isn't in the latest pull from WaiverForever (it may have been revoked)."), ephemeral: true}
	}
	if taken, err := b.waiverAlreadyMatched(ctx, waiverID); err != nil {
		b.log.Error("discord: check waiver match failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	} else if taken {
		return familyActionResult{embed: familyErrorEmbed("Already handled", "That waiver is already linked to a member."), ephemeral: true}
	}
	sponsor, ok, err := b.findEligibleSponsor(ctx, sponsorID)
	if err != nil {
		b.log.Error("discord: load sponsors failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	if !ok {
		return familyActionResult{embed: familyErrorEmbed("Sponsor not eligible", "That member is not an active Family-plan sponsor."), ephemeral: true}
	}

	first, last := w.FirstName, w.LastName
	if first == "" || last == "" {
		// ProvisionDependent requires both first and last name; split single-word
		// fallback safely so a quirky waiver name doesn't fail unhelpfully.
		if first == "" {
			first = "(unknown)"
		}
		if last == "" {
			last = "(unknown)"
		}
	}

	dep, err := b.family.Do(ctx, reconcile.ProvisionDependent(reconcile.DependentOptions{
		SponsorID:     sponsor.MemberID,
		First:         first,
		Last:          last,
		PersonalEmail: w.Email,
		WithUnifi:     true,
	}))
	if err != nil {
		if errors.Is(err, reconcile.ErrBusy) {
			return familyActionResult{embed: familyErrorEmbed("Sync pass in progress", "A sync pass is running right now — try again in a moment."), ephemeral: true}
		}
		b.log.Error("discord: provision dependent failed", "waiver_id", waiverID, "sponsor_id", sponsorID, "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't provision the family member. Check the service logs."), ephemeral: true}
	}

	now := b.now()
	who := actor(user)
	if err := b.family.Store.LinkWaiver(ctx, domain.WaiverLink{
		MemberID: dep.ID, WaiverID: w.ID, LinkedBy: who, LinkedAt: now,
	}); err != nil {
		b.log.Error("discord: link waiver after provision failed", "member_id", dep.ID, "waiver_id", w.ID, "err", err)
	}

	prompts, _ := b.family.Store.ListWaiverPrompts(ctx)
	prev := prompts[w.ID]
	if err := b.family.Store.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{
		WaiverID: w.ID, Status: domain.WaiverPromptLinked, ActedBy: who, ActedAt: now,
	}); err != nil {
		b.log.Error("discord: mark waiver prompt linked failed", "waiver_id", w.ID, "err", err)
	}

	if b.family.Audit != nil {
		_ = b.family.Audit.RecordAuditEntry(ctx, domain.AuditEntry{
			Actor:    who,
			Action:   "member.create_dependent",
			TargetID: dep.ID,
			Detail:   fmt.Sprintf("created family dependent %s from waiver %s, sponsored by %s (via Discord)", memberDisplayName(dep), w.ID, sponsor.Name),
		})
	}

	syncMode := b.family.ApplyEnabled != nil && b.family.ApplyEnabled()
	var done <-chan reconcile.Outcome
	var started bool
	if b.family.StartSync != nil {
		done, started = b.family.StartSync(syncMode)
	}
	return familyActionResult{
		embed:         linkedFamilyEmbed(memberDisplayName(dep), sponsor.Name, userLabel(user), true, started, syncMode),
		origChannelID: prev.DiscordChannelID,
		origMessageID: prev.DiscordMessageID,
		done:          done,
		apply:         syncMode,
	}
}

// linkExistingMemberToFamily links an already-existing manual or lapsed-Wix
// member row to an active Family-plan sponsor via LinkExistingDependent.
func (b *Bot) linkExistingMemberToFamily(ctx context.Context, memberID, sponsorID string, user *discordgo.User) familyActionResult {
	if b.family == nil || b.family.Do == nil {
		return familyActionResult{
			embed:     familyErrorEmbed("Can't link family member", "This Doorman is running in viewer mode, so it can't make changes."),
			ephemeral: true,
		}
	}
	sponsor, ok, err := b.findEligibleSponsor(ctx, sponsorID)
	if err != nil {
		b.log.Error("discord: load sponsors failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	if !ok {
		return familyActionResult{embed: familyErrorEmbed("Sponsor not eligible", "That member is not an active Family-plan sponsor."), ephemeral: true}
	}
	dep, err := b.family.Do(ctx, reconcile.LinkExistingDependent(sponsor.MemberID, memberID))
	if err != nil {
		if errors.Is(err, reconcile.ErrBusy) {
			return familyActionResult{embed: familyErrorEmbed("Sync pass in progress", "A sync pass is running right now — try again in a moment."), ephemeral: true}
		}
		b.log.Error("discord: link existing dependent failed", "member_id", memberID, "sponsor_id", sponsorID, "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", escape(err.Error())), ephemeral: true}
	}
	who := actor(user)
	if b.family.Audit != nil {
		_ = b.family.Audit.RecordAuditEntry(ctx, domain.AuditEntry{
			Actor:    who,
			Action:   "member.link_existing_dependent",
			TargetID: dep.ID,
			Detail:   fmt.Sprintf("linked existing member %s as a family dependent of %s (via Discord)", memberDisplayName(dep), sponsor.Name),
		})
	}
	syncMode := b.family.ApplyEnabled != nil && b.family.ApplyEnabled()
	var done <-chan reconcile.Outcome
	var started bool
	if b.family.StartSync != nil {
		done, started = b.family.StartSync(syncMode)
	}
	return familyActionResult{
		embed: linkedFamilyEmbed(memberDisplayName(dep), sponsor.Name, userLabel(user), false, started, syncMode),
		done:  done,
		apply: syncMode,
	}
}

// linkWaiverToMember links an unmatched waiver directly to an existing member
// (used for name/email typo mismatch cards).
func (b *Bot) linkWaiverToMember(ctx context.Context, waiverID, memberID string, user *discordgo.User) familyActionResult {
	if b.family == nil || b.family.Do == nil {
		return familyActionResult{
			embed:     familyErrorEmbed("Can't link waiver", "This Doorman is running in viewer mode, so it can't make changes."),
			ephemeral: true,
		}
	}
	w, ok, err := b.findWaiver(ctx, waiverID)
	if err != nil {
		b.log.Error("discord: load waivers failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	if !ok {
		return familyActionResult{embed: familyErrorEmbed("Waiver not found", "That waiver isn't in the latest pull from WaiverForever."), ephemeral: true}
	}
	members, err := b.family.Store.ListAll(ctx)
	if err != nil {
		b.log.Error("discord: list members failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	var target *domain.Member
	for _, m := range members {
		if m.ID == memberID {
			target = m
			break
		}
	}
	if target == nil {
		return familyActionResult{embed: familyErrorEmbed("Member not found", "That member no longer exists."), ephemeral: true}
	}
	links, err := b.family.Store.ListWaiverLinks(ctx)
	if err != nil {
		b.log.Error("discord: list waiver links failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	for _, l := range links {
		if l.WaiverID == waiverID && l.MinorName == "" && l.MemberID != memberID {
			return familyActionResult{embed: familyErrorEmbed("Already linked", "That waiver is already linked to another member."), ephemeral: true}
		}
	}

	now := b.now()
	who := actor(user)
	if err := b.family.Store.LinkWaiver(ctx, domain.WaiverLink{
		MemberID: target.ID, WaiverID: w.ID, LinkedBy: who, LinkedAt: now,
	}); err != nil {
		b.log.Error("discord: link waiver failed", "err", err)
		return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't save the waiver link. Check the service logs."), ephemeral: true}
	}
	prompts, _ := b.family.Store.ListWaiverPrompts(ctx)
	prev := prompts[w.ID]
	_ = b.family.Store.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{
		WaiverID: w.ID, Status: domain.WaiverPromptLinked, ActedBy: who, ActedAt: now,
	})
	if b.family.Audit != nil {
		_ = b.family.Audit.RecordAuditEntry(ctx, domain.AuditEntry{
			Actor:    who,
			Action:   "waiver.link",
			TargetID: target.ID,
			Detail:   fmt.Sprintf("linked %s to waiver %s signed by %s (via Discord)", memberDisplayName(target), w.ID, waiverDisplayName(w)),
		})
	}

	syncMode := b.family.ApplyEnabled != nil && b.family.ApplyEnabled()
	var done <-chan reconcile.Outcome
	var started bool
	if b.family.StartSync != nil {
		done, started = b.family.StartSync(syncMode)
	}
	return familyActionResult{
		embed:         linkedWaiverEmbed(waiverDisplayName(w), memberDisplayName(target), userLabel(user), started, syncMode),
		origChannelID: prev.DiscordChannelID,
		origMessageID: prev.DiscordMessageID,
		done:          done,
		apply:         syncMode,
	}
}

func (b *Bot) dismissWaiverPrompt(ctx context.Context, waiverID string, user *discordgo.User) familyActionResult {
	if b.family == nil || b.family.Do == nil {
		return familyActionResult{
			embed:     familyErrorEmbed("Can't dismiss waiver", "This Doorman is running in viewer mode, so it can't make changes."),
			ephemeral: true,
		}
	}
	name := waiverID
	if w, ok, err := b.findWaiver(ctx, waiverID); err == nil && ok {
		name = waiverDisplayName(w)
	}
	now := b.now()
	who := actor(user)
	if err := b.family.Store.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{
		WaiverID: waiverID, Status: domain.WaiverPromptDismissed, ActedBy: who, ActedAt: now,
	}); err != nil {
		b.log.Error("discord: dismiss waiver prompt failed", "waiver_id", waiverID, "err", err)
		return familyActionResult{embed: familyErrorEmbed("Dismiss failed", "Couldn't save the dismissal. Check the service logs."), ephemeral: true}
	}
	if b.family.Audit != nil {
		_ = b.family.Audit.RecordAuditEntry(ctx, domain.AuditEntry{
			Actor:    who,
			Action:   "waiver.prompt_dismiss",
			TargetID: waiverID,
			Detail:   fmt.Sprintf("dismissed unmatched waiver %s (%s) from Discord", waiverID, name),
		})
	}
	return familyActionResult{embed: dismissedPromptEmbed(name, userLabel(user))}
}

func (b *Bot) findWaiver(ctx context.Context, waiverID string) (domain.Waiver, bool, error) {
	snap, err := b.family.Store.LoadWaivers(ctx)
	if err != nil {
		return domain.Waiver{}, false, err
	}
	for _, w := range snap.Waivers {
		if w.ID == waiverID {
			return w, true, nil
		}
	}
	return domain.Waiver{}, false, nil
}

func (b *Bot) waiverAlreadyMatched(ctx context.Context, waiverID string) (bool, error) {
	links, err := b.family.Store.ListWaiverLinks(ctx)
	if err != nil {
		return false, err
	}
	for _, l := range links {
		if l.WaiverID == waiverID && l.MinorName == "" {
			return true, nil
		}
	}
	statuses, err := b.family.Store.ListMemberStatus(ctx)
	if err != nil {
		return false, err
	}
	for _, st := range statuses {
		if st.WaiverID == waiverID && st.WaiverState != domain.WaiverStateMinor {
			return true, nil
		}
	}
	return false, nil
}

func (b *Bot) findEligibleSponsor(ctx context.Context, sponsorID string) (sponsorOption, bool, error) {
	sponsors, err := b.activeFamilySponsors(ctx)
	if err != nil {
		return sponsorOption{}, false, err
	}
	for _, sp := range sponsors {
		if sp.MemberID == sponsorID {
			return sp, true, nil
		}
	}
	return sponsorOption{}, false, nil
}

// --- Discord interaction handlers (components, modals, autocomplete, slash commands) ---

func (b *Bot) onComponent(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.MessageComponentData()
	cid := data.CustomID
	user := interactionUser(i)
	ctx := b.bgCtx()

	switch {
	case strings.HasPrefix(cid, "fam:ok:"):
		waiverID := strings.TrimPrefix(cid, "fam:ok:")
		b.handleCardAction(s, i, func() familyActionResult {
			if b.family == nil || b.family.Store == nil {
				return familyActionResult{embed: familyErrorEmbed("Can't link family member", "This Doorman is running in viewer mode."), ephemeral: true}
			}
			prompts, err := b.family.Store.ListWaiverPrompts(ctx)
			if err != nil {
				return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state."), ephemeral: true}
			}
			spID := prompts[waiverID].SuggestedMemberID
			if spID == "" {
				return familyActionResult{embed: familyErrorEmbed("Suggestion expired", "Use **Pick another sponsor** or `/doorman family link`."), ephemeral: true}
			}
			return b.linkWaiverToFamily(ctx, waiverID, spID, user)
		})

	case strings.HasPrefix(cid, "fam:pick:"):
		waiverID := strings.TrimPrefix(cid, "fam:pick:")
		if len(data.Values) == 0 {
			return
		}
		spID := data.Values[0]
		b.handleCardAction(s, i, func() familyActionResult {
			return b.linkWaiverToFamily(ctx, waiverID, spID, user)
		})

	case strings.HasPrefix(cid, "wv:link:"):
		waiverID := strings.TrimPrefix(cid, "wv:link:")
		b.handleCardAction(s, i, func() familyActionResult {
			if b.family == nil || b.family.Store == nil {
				return familyActionResult{embed: familyErrorEmbed("Can't link waiver", "This Doorman is running in viewer mode."), ephemeral: true}
			}
			prompts, err := b.family.Store.ListWaiverPrompts(ctx)
			if err != nil {
				return familyActionResult{embed: familyErrorEmbed("Link failed", "Couldn't read Doorman's state."), ephemeral: true}
			}
			memberID := prompts[waiverID].SuggestedMemberID
			if memberID == "" {
				return familyActionResult{embed: familyErrorEmbed("Suggestion expired", "Link this waiver from the dashboard or `/doorman family link`."), ephemeral: true}
			}
			return b.linkWaiverToMember(ctx, waiverID, memberID, user)
		})

	case strings.HasPrefix(cid, "wv:pick:"):
		waiverID := strings.TrimPrefix(cid, "wv:pick:")
		if len(data.Values) == 0 {
			return
		}
		memberID := data.Values[0]
		b.handleCardAction(s, i, func() familyActionResult {
			return b.linkWaiverToMember(ctx, waiverID, memberID, user)
		})

	case strings.HasPrefix(cid, "fam:ignore:"):
		waiverID := strings.TrimPrefix(cid, "fam:ignore:")
		b.handleCardAction(s, i, func() familyActionResult {
			return b.dismissWaiverPrompt(ctx, waiverID, user)
		})

	case strings.HasPrefix(cid, "fam:other:"):
		waiverID := strings.TrimPrefix(cid, "fam:other:")
		origMsgID := ""
		if i.Message != nil {
			origMsgID = i.Message.ID
		}
		b.openSponsorPicker(s, i, waiverID, origMsgID)

	case cid == "fam:pend":
		if len(data.Values) == 0 {
			return
		}
		waiverID := data.Values[0]
		b.openSponsorPicker(s, i, waiverID, "")

	case strings.HasPrefix(cid, "fam:sel:"):
		waiverID, origMsgID := splitPipe(strings.TrimPrefix(cid, "fam:sel:"))
		if len(data.Values) == 0 {
			return
		}
		spID := data.Values[0]
		b.handleEphemeralPick(s, i, origMsgID, func() familyActionResult {
			return b.linkWaiverToFamily(ctx, waiverID, spID, user)
		})
	}
}

func (b *Bot) openSponsorPicker(s *discordgo.Session, i *discordgo.InteractionCreate, waiverID, origMsgID string) {
	ctx := b.bgCtx()
	if b.family == nil || b.family.Do == nil {
		b.respondEphemeral(s, i, familyErrorEmbed("Can't link family member", "This Doorman is running in viewer mode, so it can't make changes."), nil)
		return
	}
	sponsors, err := b.activeFamilySponsors(ctx)
	if err != nil {
		b.log.Error("discord: list family sponsors failed", "err", err)
		b.respondEphemeral(s, i, familyErrorEmbed("Couldn't load sponsors", "Check the service logs."), nil)
		return
	}
	if len(sponsors) == 0 {
		b.respondEphemeral(s, i, familyErrorEmbed("No active family sponsors", "No active Family-plan Wix sponsors were found."), nil)
		return
	}
	if len(sponsors) <= maxSelectOptions {
		b.respondEphemeral(s, i, &discordgo.MessageEmbed{
			Title:       "Pick a family sponsor",
			Color:       accentColor,
			Description: "Choose which active Family-plan sponsor to link this waiver under:",
		}, sponsorPickerComponents(waiverID, origMsgID, sponsors))
		return
	}
	// > 25 active family sponsors: show a 1-field search modal.
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: sponsorSearchModal(waiverID, origMsgID),
	}); err != nil {
		b.log.Error("discord: opening sponsor search modal failed", "err", err)
	}
}

func (b *Bot) onModalSubmit(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ModalSubmitData()
	if !strings.HasPrefix(data.CustomID, "fam:modal:") {
		return
	}
	waiverID, origMsgID := splitPipe(strings.TrimPrefix(data.CustomID, "fam:modal:"))
	query := strings.ToLower(strings.TrimSpace(modalFieldValue(data, "query")))

	sponsors, err := b.activeFamilySponsors(b.bgCtx())
	if err != nil {
		b.log.Error("discord: modal sponsor lookup failed", "err", err)
		b.respondEphemeral(s, i, familyErrorEmbed("Couldn't load sponsors", "Check the service logs."), nil)
		return
	}
	var filtered []sponsorOption
	for _, sp := range sponsors {
		hay := strings.ToLower(sp.Name + " " + sp.Email)
		if query == "" || strings.Contains(hay, query) {
			filtered = append(filtered, sp)
		}
	}
	if len(filtered) == 0 {
		b.respondEphemeral(s, i, familyErrorEmbed("No matches", fmt.Sprintf("No active Family-plan sponsors matched %q.", query)), nil)
		return
	}
	note := "Choose a sponsor below:"
	if len(filtered) > maxSelectOptions {
		note = fmt.Sprintf("Showing first %d of %d matches — refine your search or use `/doorman family link`:", maxSelectOptions, len(filtered))
		filtered = filtered[:maxSelectOptions]
	}
	b.respondEphemeral(s, i, &discordgo.MessageEmbed{
		Title:       "Matching family sponsors",
		Color:       accentColor,
		Description: note,
	}, sponsorPickerComponents(waiverID, origMsgID, filtered))
}

// handleCardAction runs an action clicked directly on a channel prompt card.
// On success it edits the card in-place and clears buttons; on ephemeral errors
// (e.g. ErrBusy) it leaves the card intact and sends an ephemeral follow-up.
func (b *Bot) handleCardAction(s *discordgo.Session, i *discordgo.InteractionCreate, fn func() familyActionResult) {
	ackedAt := b.now()
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredMessageUpdate,
	}); err != nil {
		b.log.Error("discord: deferring component update", "err", err)
		return
	}
	res := fn()
	if res.ephemeral {
		_, err := s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
			Embeds: []*discordgo.MessageEmbed{res.embed},
			Flags:  discordgo.MessageFlagsEphemeral,
		})
		if err != nil {
			b.log.Error("discord: sending ephemeral component error", "err", err)
		}
		return
	}
	empty := []discordgo.MessageComponent{}
	_, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Embeds:     &[]*discordgo.MessageEmbed{res.embed},
		Components: &empty,
	})
	if err != nil {
		b.log.Error("discord: editing card after action", "err", err)
	}
	if res.done != nil {
		go b.awaitOutcome(b.bgCtx(), reply{done: res.done, apply: res.apply}, nil, b.postEmbed, ackedAt)
	}
}

// handleEphemeralPick handles a selection inside an ephemeral sponsor picker:
// updates the ephemeral picker message, clears buttons on the original channel
// prompt card (when origMsgID or res.origMessageID is set), and awaits any sync.
func (b *Bot) handleEphemeralPick(s *discordgo.Session, i *discordgo.InteractionCreate, origMsgID string, fn func() familyActionResult) {
	ackedAt := b.now()
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredMessageUpdate,
	}); err != nil {
		b.log.Error("discord: deferring ephemeral select", "err", err)
		return
	}
	res := fn()
	empty := []discordgo.MessageComponent{}
	if _, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Embeds:     &[]*discordgo.MessageEmbed{res.embed},
		Components: &empty,
	}); err != nil {
		b.log.Error("discord: editing ephemeral picker", "err", err)
	}
	if res.ephemeral {
		return
	}
	// Also update the original channel card so nobody else clicks it.
	chID := res.origChannelID
	if chID == "" {
		chID = i.ChannelID
	}
	msgID := origMsgID
	if msgID == "" {
		msgID = res.origMessageID
	}
	if chID != "" && msgID != "" {
		b.clearChannelCard(s, chID, msgID, res.embed)
	}
	if res.done != nil {
		go b.awaitOutcome(b.bgCtx(), reply{done: res.done, apply: res.apply}, nil, b.postEmbed, ackedAt)
	}
}

func (b *Bot) clearChannelCard(s *discordgo.Session, channelID, messageID string, embed *discordgo.MessageEmbed) {
	if s == nil || channelID == "" || messageID == "" {
		return
	}
	empty := []discordgo.MessageComponent{}
	if _, err := s.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel:    channelID,
		ID:         messageID,
		Embeds:     &[]*discordgo.MessageEmbed{embed},
		Components: &empty,
	}); err != nil {
		b.log.Warn("discord: clearing original prompt card failed", "channel", channelID, "message", messageID, "err", err)
	}
}

func (b *Bot) respondEphemeral(s *discordgo.Session, i *discordgo.InteractionCreate, embed *discordgo.MessageEmbed, comps []discordgo.MessageComponent) {
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds:     []*discordgo.MessageEmbed{embed},
			Components: comps,
			Flags:      discordgo.MessageFlagsEphemeral,
		},
	}); err != nil {
		b.log.Error("discord: sending ephemeral response", "err", err)
	}
}

// --- Autocomplete ---

func (b *Bot) onAutocomplete(s *discordgo.Session, i *discordgo.InteractionCreate) {
	choices := b.autocompleteChoices(b.bgCtx(), i.ApplicationCommandData())
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionApplicationCommandAutocompleteResult,
		Data: &discordgo.InteractionResponseData{Choices: choices},
	}); err != nil {
		b.log.Error("discord: sending autocomplete choices", "err", err)
	}
}

// autocompleteChoices computes up to 25 live choices for a focused option on
// /doorman family <subcommand>. Pure over the store so it's directly testable.
func (b *Bot) autocompleteChoices(ctx context.Context, data discordgo.ApplicationCommandInteractionData) []*discordgo.ApplicationCommandOptionChoice {
	if data.Name != rootCommandName || len(data.Options) == 0 || data.Options[0].Name != "family" {
		return nil
	}
	group := data.Options[0]
	if len(group.Options) == 0 {
		return nil
	}
	sub := group.Options[0]
	var focusedName, query string
	for _, opt := range sub.Options {
		if opt.Focused {
			focusedName = opt.Name
			query = strings.ToLower(strings.TrimSpace(opt.StringValue()))
			break
		}
	}
	switch focusedName {
	case "sponsor":
		return b.autocompleteSponsors(ctx, query)
	case "person":
		return b.autocompletePeople(ctx, query)
	}
	return nil
}

func (b *Bot) autocompleteSponsors(ctx context.Context, query string) []*discordgo.ApplicationCommandOptionChoice {
	sponsors, err := b.activeFamilySponsors(ctx)
	if err != nil {
		b.log.Error("discord: autocomplete sponsors failed", "err", err)
		return nil
	}
	var out []*discordgo.ApplicationCommandOptionChoice
	for _, sp := range sponsors {
		hay := strings.ToLower(sp.Name + " " + sp.Email + " " + sp.PlanName)
		if query != "" && !strings.Contains(hay, query) {
			continue
		}
		label := fmt.Sprintf("%s — %s", sp.Name, sp.PlanName)
		if sp.DependentCount > 0 {
			label += fmt.Sprintf(" (%s)", plural(sp.DependentCount, "dependent"))
		}
		out = append(out, &discordgo.ApplicationCommandOptionChoice{
			Name:  truncate(label, maxSelectLabel),
			Value: sp.MemberID,
		})
		if len(out) == maxSelectOptions {
			break
		}
	}
	return out
}

func (b *Bot) autocompletePeople(ctx context.Context, query string) []*discordgo.ApplicationCommandOptionChoice {
	var out []*discordgo.ApplicationCommandOptionChoice

	waivers, err := b.unmatchedAdultWaivers(ctx, true)
	if err != nil {
		b.log.Error("discord: autocomplete waivers failed", "err", err)
	}
	for _, w := range waivers {
		hay := strings.ToLower(w.SignerName + " " + w.Email)
		if query != "" && !strings.Contains(hay, query) {
			continue
		}
		label := fmt.Sprintf("%s — waiver %s", w.SignerName, w.SignedAt)
		if w.Email != "" {
			label += " (" + w.Email + ")"
		}
		if w.Dismissed {
			label += " [dismissed]"
		}
		out = append(out, &discordgo.ApplicationCommandOptionChoice{
			Name:  truncate(label, maxSelectLabel),
			Value: "w:" + w.WaiverID,
		})
		if len(out) == maxSelectOptions {
			return out
		}
	}

	existing, err := b.eligibleExistingMembers(ctx)
	if err != nil {
		b.log.Error("discord: autocomplete existing members failed", "err", err)
	}
	for _, m := range existing {
		hay := strings.ToLower(m.Name + " " + m.Email)
		if query != "" && !strings.Contains(hay, query) {
			continue
		}
		label := fmt.Sprintf("%s — %s", m.Name, m.Note)
		if m.Email != "" {
			label += " (" + m.Email + ")"
		}
		out = append(out, &discordgo.ApplicationCommandOptionChoice{
			Name:  truncate(label, maxSelectLabel),
			Value: "m:" + m.MemberID,
		})
		if len(out) == maxSelectOptions {
			break
		}
	}
	return out
}

// --- /doorman family <link|pending|list> command handlers ---

func (b *Bot) familyLinkCommand(ctx context.Context, opts []*discordgo.ApplicationCommandInteractionDataOption, user *discordgo.User) reply {
	personVal := strings.TrimSpace(optionString(opts, "person"))
	sponsorID := strings.TrimSpace(optionString(opts, "sponsor"))
	if sponsorID == "" || (!strings.HasPrefix(personVal, "w:") && !strings.HasPrefix(personVal, "m:")) {
		return reply{
			embed:     familyErrorEmbed("Pick from autocomplete", "Select both **person** and **sponsor** from the autocomplete suggestions so Doorman gets the exact record."),
			ephemeral: true,
		}
	}
	var res familyActionResult
	if strings.HasPrefix(personVal, "w:") {
		res = b.linkWaiverToFamily(ctx, strings.TrimPrefix(personVal, "w:"), sponsorID, user)
	} else {
		res = b.linkExistingMemberToFamily(ctx, strings.TrimPrefix(personVal, "m:"), sponsorID, user)
	}
	if !res.ephemeral && res.origChannelID != "" && res.origMessageID != "" {
		b.clearChannelCard(b.session, res.origChannelID, res.origMessageID, res.embed)
	}
	return reply{embed: res.embed, ephemeral: res.ephemeral, done: res.done, apply: res.apply}
}

func (b *Bot) familyPendingCommand(ctx context.Context, _ []*discordgo.ApplicationCommandInteractionDataOption, _ *discordgo.User) reply {
	if b.family == nil || b.family.Store == nil {
		return reply{embed: familyErrorEmbed("Pending waivers", "Family linking isn't configured on this Doorman instance."), ephemeral: true}
	}
	items, err := b.unmatchedAdultWaivers(ctx, false)
	if err != nil {
		b.log.Error("discord: /doorman family pending failed", "err", err)
		return reply{embed: familyErrorEmbed("Pending waivers", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	embed, comps := familyPendingMessage(items, b.wixSiteID)
	return reply{embed: embed, components: comps}
}

func (b *Bot) familyListCommand(ctx context.Context, opts []*discordgo.ApplicationCommandInteractionDataOption, _ *discordgo.User) reply {
	if b.family == nil || b.family.Store == nil {
		return reply{embed: familyErrorEmbed("Active family plans", "Family linking isn't configured on this Doorman instance."), ephemeral: true}
	}
	sponsors, err := b.activeFamilySponsors(ctx)
	if err != nil {
		b.log.Error("discord: /doorman family list sponsors failed", "err", err)
		return reply{embed: familyErrorEmbed("Active family plans", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	members, err := b.family.Store.ListAll(ctx)
	if err != nil {
		b.log.Error("discord: /doorman family list members failed", "err", err)
		return reply{embed: familyErrorEmbed("Active family plans", "Couldn't read Doorman's state. Check the service logs."), ephemeral: true}
	}
	filterID := strings.TrimSpace(optionString(opts, "sponsor"))
	depsBySponsor := map[string][]string{}
	for _, m := range members {
		if m.SponsorID != "" {
			depsBySponsor[m.SponsorID] = append(depsBySponsor[m.SponsorID], memberDisplayName(m))
		}
	}
	var summaries []familySummary
	for _, sp := range sponsors {
		if filterID != "" && sp.MemberID != filterID {
			continue
		}
		deps := depsBySponsor[sp.MemberID]
		sort.Strings(deps)
		summaries = append(summaries, familySummary{Sponsor: sp, Dependents: deps})
	}
	return reply{embed: familyListEmbed(summaries, b.wixSiteID)}
}

func (b *Bot) bgCtx() context.Context {
	if b.ctx != nil {
		return b.ctx
	}
	return context.Background()
}

func memberDisplayName(m *domain.Member) string {
	if n := strings.TrimSpace(m.FirstName + " " + m.LastName); n != "" {
		return n
	}
	if m.PersonalEmail != "" {
		return m.PersonalEmail
	}
	return m.ID
}

func waiverDisplayName(w domain.Waiver) string {
	if n := strings.TrimSpace(w.FirstName + " " + w.LastName); n != "" {
		return n
	}
	if w.Email != "" {
		return w.Email
	}
	return w.ID
}

func userLabel(u *discordgo.User) string {
	if u == nil || u.Username == "" {
		return "unknown"
	}
	return "@" + u.Username
}

func splitPipe(s string) (a, b string) {
	if i := strings.IndexByte(s, '|'); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

func optionString(opts []*discordgo.ApplicationCommandInteractionDataOption, name string) string {
	for _, o := range opts {
		if o.Name == name {
			return o.StringValue()
		}
	}
	return ""
}

func modalFieldValue(data discordgo.ModalSubmitInteractionData, customID string) string {
	for _, comp := range data.Components {
		row, ok := comp.(*discordgo.ActionsRow)
		if !ok {
			if r, ok2 := comp.(discordgo.ActionsRow); ok2 {
				row = &r
			} else {
				continue
			}
		}
		for _, inner := range row.Components {
			switch ti := inner.(type) {
			case *discordgo.TextInput:
				if ti.CustomID == customID {
					return ti.Value
				}
			case discordgo.TextInput:
				if ti.CustomID == customID {
					return ti.Value
				}
			}
		}
	}
	return ""
}
