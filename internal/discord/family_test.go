// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
)

func TestWaiverPromptMessage_NameMismatchIncludesWixAndWaiverLinks(t *testing.T) {
	notice := reconcile.WaiverPromptNotice{
		WaiverID:   "wv-jon",
		SignerName: "Jon Smith",
		Email:      "jsmith1987@example.com",
		SignedAt:   time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
		Kind:       domain.WaiverSuggestName,
		Candidates: []reconcile.WaiverPromptCandidate{{
			MemberID:          "m-john",
			Name:              "John Smith",
			Email:             "john.smith@example.com",
			PlanName:          "Maker Membership",
			WixSubscriptionID: "sub-john",
		}},
	}
	embed, comps := waiverPromptMessage(notice, "site-1", "https://doorman.ts.net")
	if !strings.Contains(embed.Title, "typo") {
		t.Errorf("title = %q, want typo mention", embed.Title)
	}
	for _, want := range []string{
		"https://app.waiverforever.com/get_signed_doc/wv-jon",
		"https://manage.wix.com/dashboard/site-1/subscriptions/sub-john",
		"jsmith1987@example.com",
		"john.smith@example.com",
	} {
		if !strings.Contains(embed.Description, want) {
			t.Errorf("description missing %q:\n%s", want, embed.Description)
		}
	}
	if len(comps) != 1 {
		t.Fatalf("got %d component rows, want 1", len(comps))
	}
	row := comps[0].(discordgo.ActionsRow)
	if len(row.Components) != 3 {
		t.Fatalf("got %d buttons, want 3", len(row.Components))
	}
	btn0 := row.Components[0].(discordgo.Button)
	if btn0.CustomID != "wv:link:wv-jon" || !strings.Contains(btn0.Label, "John Smith") {
		t.Errorf("primary button = %+v", btn0)
	}

	// Non-Wix member falls back to dashboard member URL.
	notice.Candidates[0].WixSubscriptionID = ""
	embed2, _ := waiverPromptMessage(notice, "site-1", "https://doorman.ts.net")
	if !strings.Contains(embed2.Description, "https://doorman.ts.net/members/m-john") {
		t.Errorf("expected dashboard fallback link, got:\n%s", embed2.Description)
	}
}

func TestWaiverPromptMessage_FamilyAddressAndLastName(t *testing.T) {
	base := reconcile.WaiverPromptNotice{
		WaiverID:   "wv-alex",
		SignerName: "Alex Rivera",
		Email:      "alex@example.com",
		SignedAt:   time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
		Kind:       domain.WaiverSuggestFamilyAddress,
		Candidates: []reconcile.WaiverPromptCandidate{{
			MemberID:          "m-sam",
			Name:              "Sam Fox",
			PlanName:          "Family Membership",
			WixSubscriptionID: "sub-sam",
			Score:             1.0,
		}},
	}
	addrEmbed, addrComps := waiverPromptMessage(base, "site-1", "")
	if !strings.Contains(addrEmbed.Description, "same address") ||
		!strings.Contains(addrEmbed.Description, "https://app.waiverforever.com/get_signed_doc/wv-alex") ||
		!strings.Contains(addrEmbed.Description, "https://manage.wix.com/dashboard/site-1/subscriptions/sub-sam") {
		t.Errorf("unexpected address card description:\n%s", addrEmbed.Description)
	}
	btn := addrComps[0].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if btn.Style != discordgo.SuccessButton || btn.CustomID != "fam:ok:wv-alex" {
		t.Errorf("address confirm button = %+v", btn)
	}

	// Last-name fallback uses secondary button style.
	base.Kind = domain.WaiverSuggestFamilyLastName
	lnEmbed, lnComps := waiverPromptMessage(base, "site-1", "")
	if !strings.Contains(lnEmbed.Description, "same last name") {
		t.Errorf("expected last-name note, got:\n%s", lnEmbed.Description)
	}
	btnLN := lnComps[0].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if btnLN.Style != discordgo.SecondaryButton {
		t.Errorf("last-name confirm button style = %v, want Secondary", btnLN.Style)
	}

	// Multiple candidates render a StringSelectMenu + action buttons.
	base.Candidates = append(base.Candidates, reconcile.WaiverPromptCandidate{
		MemberID: "m-pat", Name: "Pat Fox", PlanName: "Family Membership",
	})
	_, multiComps := waiverPromptMessage(base, "site-1", "")
	if len(multiComps) != 2 {
		t.Fatalf("multi-candidate card rows = %d, want 2", len(multiComps))
	}
	sel := multiComps[0].(discordgo.ActionsRow).Components[0].(discordgo.SelectMenu)
	if sel.CustomID != "fam:pick:wv-alex" || len(sel.Options) != 2 {
		t.Errorf("multi-candidate select = %+v", sel)
	}
}

func TestNotifier_DeliversAndDeduplicatesWaiverPrompts(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	f := &fakeSend{}
	var complexCount int
	n := newNotifier(f.send, NotifierConfig{Prompts: st, WixSiteID: "site-1"}, testLogger())
	n.retryDelays = []time.Duration{time.Millisecond}
	n.sendComplex = func(_ context.Context, e *discordgo.MessageEmbed, comps []discordgo.MessageComponent) (string, string, error) {
		complexCount++
		return "ch-ops", "msg-123", nil
	}

	rep := reconcile.PassReport{
		StartedAt: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC),
		NewWaiverPrompts: []reconcile.WaiverPromptNotice{{
			WaiverID:   "wv-alex",
			SignerName: "Alex Rivera",
			Email:      "alex@example.com",
			Kind:       domain.WaiverSuggestFamilyAddress,
			Candidates: []reconcile.WaiverPromptCandidate{{MemberID: "m-sam", Name: "Sam Fox", PlanName: "Family Membership"}},
		}},
	}
	n.deliver(ctx, rep)
	// No pass summary was sent because HasPassSummary() is false.
	if calls, _ := f.counts(); calls != 0 {
		t.Errorf("summary send calls = %d, want 0", calls)
	}
	if complexCount != 1 {
		t.Fatalf("complexCount = %d, want 1", complexCount)
	}
	prompts, _ := st.ListWaiverPrompts(ctx)
	wp := prompts["wv-alex"]
	if wp.Status != domain.WaiverPromptNotified || wp.DiscordMessageID != "msg-123" || wp.SuggestedMemberID != "m-sam" {
		t.Errorf("recorded prompt = %+v", wp)
	}

	// Delivering the same prompt again is a no-op.
	n.deliver(ctx, rep)
	if complexCount != 1 {
		t.Errorf("duplicate prompt was sent: complexCount = %d, want 1", complexCount)
	}
}

func setupFamilyBot(t *testing.T, applyEnabled bool) (*Bot, *store.Memory, *[]reconcile.Op, *[]bool) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	sam := &domain.Member{
		ID: "m-sam", WixMemberID: "wix-sam", FirstName: "Sam", LastName: "Fox",
		PersonalEmail: "sam@example.com", PlanName: "Family Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	bob := &domain.Member{
		ID: "m-bob", WixMemberID: "wix-bob", FirstName: "Bob", LastName: "Reed",
		PersonalEmail: "bob@example.com", PlanName: "Maker Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	lapsed := &domain.Member{
		ID: "m-lapsed", WixMemberID: "wix-lapsed", FirstName: "Taylor", LastName: "Kim",
		PersonalEmail: "taylor@example.com", PlanName: "Maker Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended,
	}
	john := &domain.Member{
		ID: "m-john", WixMemberID: "wix-john", FirstName: "John", LastName: "Smith",
		PersonalEmail: "john@example.com", PlanName: "Maker Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	for _, m := range []*domain.Member{sam, bob, lapsed, john} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.SaveSnapshot(ctx, []domain.MemberStatus{
		{MemberID: "m-sam", WixEntitled: true, WixPlanName: "Family Membership", WixSubscriptionID: "sub-sam"},
		{MemberID: "m-bob", WixEntitled: true, WixPlanName: "Maker Membership", WixSubscriptionID: "sub-bob"},
		{MemberID: "m-lapsed", WixEntitled: false, WixPlanName: "Maker Membership"},
		{MemberID: "m-john", WixEntitled: true, WixPlanName: "Maker Membership", WaiverState: domain.WaiverStateNone},
	}, nil)
	_ = st.SaveWaivers(ctx, domain.WaiverSnapshot{
		PulledAt: now,
		Waivers: []domain.Waiver{
			{ID: "wv-alex", SignedAt: now.Add(-time.Hour), FirstName: "Alex", LastName: "Rivera", Email: "alex@example.com", Age: domain.WaiverAgeAdult},
			{ID: "wv-jon", SignedAt: now.Add(-2 * time.Hour), FirstName: "Jon", LastName: "Smith", Email: "jon@other.com", Age: domain.WaiverAgeAdult},
			{ID: "wv-minor", SignedAt: now.Add(-3 * time.Hour), FirstName: "Teen", LastName: "Guest", Email: "teen@example.com", Age: domain.WaiverAgeMinor},
		},
	})

	var ops []reconcile.Op
	var syncApplies []bool
	b := testBot(t, stubReporter{})
	b.now = func() time.Time { return now }
	b.SetFamily(&Family{
		Store: st,
		Do: func(_ context.Context, op reconcile.Op) (*domain.Member, error) {
			ops = append(ops, op)
			switch op.Kind {
			case reconcile.OpProvisionDependent:
				opt := op.Args.(reconcile.DependentOptions)
				dep := &domain.Member{
					ID: "m-new-dep", FirstName: opt.First, LastName: opt.Last,
					PersonalEmail: opt.PersonalEmail, SponsorID: opt.SponsorID,
					ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive,
				}
				_ = st.Upsert(ctx, dep)
				return dep, nil
			case reconcile.OpLinkExistingDependent:
				args := op.Args.(reconcile.LinkExistingArgs)
				m, _ := st.GetByID(ctx, args.MemberID)
				m.SponsorID = args.SponsorID
				_ = st.Upsert(ctx, m)
				return m, nil
			}
			return nil, nil
		},
		StartSync: func(apply bool) (<-chan reconcile.Outcome, bool) {
			syncApplies = append(syncApplies, apply)
			ch := make(chan reconcile.Outcome, 1)
			return ch, true
		},
		ApplyEnabled: func() bool { return applyEnabled },
		Audit:        st,
	})
	return b, st, &ops, &syncApplies
}

func TestFamilyLinkWaiverAndAutoSync(t *testing.T) {
	ctx := context.Background()
	b, st, ops, syncApplies := setupFamilyBot(t, true)
	alice := &discordgo.User{ID: "42", Username: "alice"}

	// Linking to an Individual-plan member is rejected.
	bad := b.linkWaiverToFamily(ctx, "wv-alex", "m-bob", alice)
	if !bad.ephemeral || !strings.Contains(bad.embed.Title, "not eligible") {
		t.Fatalf("expected non-family sponsor rejection, got %+v", bad)
	}

	// Linking to active Family-plan sponsor provisions dependent, links waiver,
	// writes audit log, marks prompt linked, and triggers full sync.
	res := b.linkWaiverToFamily(ctx, "wv-alex", "m-sam", alice)
	if res.ephemeral || res.embed.Color != goodColor {
		t.Fatalf("unexpected link result: %+v", res)
	}
	if len(*ops) != 1 || (*ops)[0].Kind != reconcile.OpProvisionDependent {
		t.Fatalf("ops = %+v, want 1 ProvisionDependent", *ops)
	}
	opt := (*ops)[0].Args.(reconcile.DependentOptions)
	if !opt.WithUnifi || opt.SponsorID != "m-sam" || opt.First != "Alex" || opt.PersonalEmail != "alex@example.com" {
		t.Errorf("DependentOptions = %+v", opt)
	}
	if len(*syncApplies) != 1 || !(*syncApplies)[0] {
		t.Errorf("expected full sync (apply=true) started, got %v", *syncApplies)
	}
	links, _ := st.ListWaiverLinks(ctx)
	if len(links) != 1 || links[0].WaiverID != "wv-alex" || links[0].MemberID != "m-new-dep" {
		t.Errorf("waiver links = %+v", links)
	}
	prompts, _ := st.ListWaiverPrompts(ctx)
	if prompts["wv-alex"].Status != domain.WaiverPromptLinked {
		t.Errorf("prompt status = %+v, want linked", prompts["wv-alex"])
	}
	audits, _ := st.ListAuditEntries(ctx, 10)
	if len(audits) != 1 || audits[0].Actor != "discord:alice (42)" || audits[0].Action != "member.create_dependent" {
		t.Errorf("audits = %+v", audits)
	}
}

func TestFamilyLinkWaiver_ErrBusyAndViewerMode(t *testing.T) {
	ctx := context.Background()
	b, _, _, _ := setupFamilyBot(t, true)
	alice := &discordgo.User{ID: "42", Username: "alice"}

	b.family.Do = func(context.Context, reconcile.Op) (*domain.Member, error) {
		return nil, reconcile.ErrBusy
	}
	busy := b.linkWaiverToFamily(ctx, "wv-alex", "m-sam", alice)
	if !busy.ephemeral || !strings.Contains(busy.embed.Title, "in progress") {
		t.Errorf("expected ephemeral ErrBusy reply, got %+v", busy)
	}

	b.family.Do = nil
	viewer := b.linkWaiverToFamily(ctx, "wv-alex", "m-sam", alice)
	if !viewer.ephemeral || !strings.Contains(viewer.embed.Description, "viewer mode") {
		t.Errorf("expected viewer-mode rejection, got %+v", viewer)
	}
}

func TestLinkWaiverToMemberAndDismiss(t *testing.T) {
	ctx := context.Background()
	b, st, _, syncApplies := setupFamilyBot(t, true)
	alice := &discordgo.User{ID: "42", Username: "alice"}

	res := b.linkWaiverToMember(ctx, "wv-jon", "m-john", alice)
	if res.ephemeral || res.embed.Color != goodColor {
		t.Fatalf("unexpected direct waiver link result: %+v", res)
	}
	links, _ := st.ListWaiverLinks(ctx)
	if len(links) != 1 || links[0].MemberID != "m-john" || links[0].WaiverID != "wv-jon" {
		t.Errorf("waiver links = %+v", links)
	}
	if len(*syncApplies) != 1 || !(*syncApplies)[0] {
		t.Errorf("expected sync pass triggered, got %v", *syncApplies)
	}

	dis := b.dismissWaiverPrompt(ctx, "wv-alex", alice)
	if dis.ephemeral || dis.embed.Color != mutedColor {
		t.Fatalf("unexpected dismiss result: %+v", dis)
	}
	prompts, _ := st.ListWaiverPrompts(ctx)
	if prompts["wv-alex"].Status != domain.WaiverPromptDismissed {
		t.Errorf("prompt = %+v, want dismissed", prompts["wv-alex"])
	}
}

func TestFamilyAutocompleteAndSlashCommands(t *testing.T) {
	ctx := context.Background()
	b, _, ops, _ := setupFamilyBot(t, false)
	alice := &discordgo.User{ID: "42", Username: "alice"}

	// Sponsor autocomplete returns ONLY active Family-plan sponsor (Sam, not Bob or lapsed).
	spChoices := b.autocompleteChoices(ctx, discordgo.ApplicationCommandInteractionData{
		Name: rootCommandName,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "family",
			Options: []*discordgo.ApplicationCommandInteractionDataOption{{
				Name: "link",
				Options: []*discordgo.ApplicationCommandInteractionDataOption{{
					Name: "sponsor", Type: discordgo.ApplicationCommandOptionString, Value: "", Focused: true,
				}},
			}},
		}},
	})
	if len(spChoices) != 1 || spChoices[0].Value != "m-sam" {
		t.Fatalf("sponsor autocomplete = %+v, want only m-sam", spChoices)
	}

	// Person autocomplete returns unmatched adult waivers (not minors) + lapsed Wix member.
	personChoices := b.autocompleteChoices(ctx, discordgo.ApplicationCommandInteractionData{
		Name: rootCommandName,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "family",
			Options: []*discordgo.ApplicationCommandInteractionDataOption{{
				Name: "link",
				Options: []*discordgo.ApplicationCommandInteractionDataOption{{
					Name: "person", Type: discordgo.ApplicationCommandOptionString, Value: "", Focused: true,
				}},
			}},
		}},
	})
	vals := map[string]bool{}
	for _, c := range personChoices {
		vals[c.Value.(string)] = true
	}
	if !vals["w:wv-alex"] || !vals["w:wv-jon"] || !vals["m:m-lapsed"] || vals["w:wv-minor"] {
		t.Errorf("person autocomplete values = %+v", vals)
	}

	// Substring filter narrows person autocomplete.
	filtered := b.autocompleteChoices(ctx, discordgo.ApplicationCommandInteractionData{
		Name: rootCommandName,
		Options: []*discordgo.ApplicationCommandInteractionDataOption{{
			Name: "family",
			Options: []*discordgo.ApplicationCommandInteractionDataOption{{
				Name: "link",
				Options: []*discordgo.ApplicationCommandInteractionDataOption{{
					Name: "person", Type: discordgo.ApplicationCommandOptionString, Value: "tayl", Focused: true,
				}},
			}},
		}},
	})
	if len(filtered) != 1 || filtered[0].Value != "m:m-lapsed" {
		t.Errorf("filtered person autocomplete = %+v, want m:m-lapsed", filtered)
	}

	// /doorman family link rejects raw un-autocompleted text.
	badReply := b.familyLinkCommand(ctx, []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "person", Type: discordgo.ApplicationCommandOptionString, Value: "Alex Rivera"},
		{Name: "sponsor", Type: discordgo.ApplicationCommandOptionString, Value: "m-sam"},
	}, alice)
	if !badReply.ephemeral {
		t.Errorf("expected ephemeral error for raw text, got %+v", badReply)
	}

	// /doorman family link with existing member calls LinkExistingDependent.
	okReply := b.familyLinkCommand(ctx, []*discordgo.ApplicationCommandInteractionDataOption{
		{Name: "person", Type: discordgo.ApplicationCommandOptionString, Value: "m:m-lapsed"},
		{Name: "sponsor", Type: discordgo.ApplicationCommandOptionString, Value: "m-sam"},
	}, alice)
	if okReply.ephemeral || okReply.embed.Color != goodColor {
		t.Errorf("unexpected existing-member link reply: %+v", okReply)
	}
	if len(*ops) != 1 || (*ops)[0].Kind != reconcile.OpLinkExistingDependent {
		t.Errorf("ops = %+v, want LinkExistingDependent", *ops)
	}

	// /doorman family pending & /doorman family list.
	pend := b.familyPendingCommand(ctx, nil, alice)
	if len(pend.components) != 1 || !strings.Contains(pend.embed.Description, "Alex Rivera") {
		t.Errorf("pending reply = %+v", pend)
	}
	list := b.familyListCommand(ctx, nil, alice)
	if !strings.Contains(list.embed.Description, "Sam Fox") || !strings.Contains(list.embed.Description, "Taylor Kim") {
		t.Errorf("list reply = %+v", list.embed.Description)
	}
}
