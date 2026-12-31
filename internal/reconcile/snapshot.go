// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
)

// nameFix is a Wix-managed member row whose stored name disagrees with its
// current Wix contact name — ReconcileOnce plans (and, when applying, persists)
// an ActionUpdateName for these; snapshot itself never writes to a member row.
type nameFix struct {
	row                 *domain.Member
	firstName, lastName string
}

// waiverInput is the waivers a pass matches against. ok is false when
// waivers are off or have never been pulled, so no member gets a state.
type waiverInput struct {
	ok bool
	// stale is set when this pass's pull failed or was withheld and waivers
	// is the last good pull: members keep the waiver problems they already
	// had, and nobody gains a new one on old data.
	stale   bool
	waivers []domain.Waiver
	// pins is the fresh pull's usable PINs by waiver id (nil on a stale
	// pass): see pullWaivers. Never logged or stored.
	pins map[string]string
	// addrs is the fresh pull's postal addresses by waiver id (nil on a stale
	// pass): see pullWaivers. Used in memory for fuzzy family matching only,
	// never logged or stored.
	addrs map[string]waiverforever.Address
}

// policyFix is an active, door-entitled member whose live UniFi user lacks the
// base access policy. The user is carried so the repair can add the policy
// without dropping any the user already has.
type policyFix struct {
	row  *domain.Member
	user unifi.User
}

// snapshot rebuilds the cached cross-system status the web dashboard reads:
// per-member live status (member_status) and entries with no correlating member
// row at all (unmatched_entries). It makes no mutating calls to Wix or
// UniFi, and writes nothing to a member row itself — so a failure here is
// logged and counted but never aborts the reconcile pass. It returns the
// resolved Wix members keyed by id (used to enrich provision-action labels
// back in ReconcileOnce), which may be nil if resolution or a later step
// failed, the entitled, active rows whose UniFi door user has drifted inactive
// (used by ReconcileOnce to plan reactivating them), and Wix-managed rows
// whose stored name disagrees with their current Wix contact name (used by
// ReconcileOnce to plan/apply an ActionUpdateName). unifiOK reports whether
// unifiUsers is a successful listing of the controller; only then is a stored
// UnifiUserID missing from it flagged stale_unifi_id (a failed listing leaves
// unifiUsers empty, which would otherwise flag every member). roles is this
// pass's UniFi user groups (see LoadRoles), and waivers this pass's signed
// waivers, matched to members for the dashboard's Waiver card.
func (e *Engine) snapshot(ctx context.Context, orders []domain.Order, unifiUsers []unifi.User, unifiOK bool, roles Roles,
	waivers waiverInput, sum *Summary) (map[string]audit.WixMember, []*domain.Member, []nameFix, []policyFix, []pinFix, []WaiverPromptNotice) {
	now := e.opt.Now()
	var driftFixes []*domain.Member
	var nameFixes []nameFix
	var policyFixes []policyFix
	var pinFixes []pinFix

	wixMembers, err := audit.ResolveWixMembers(ctx, e.wix, orders, func(o domain.Order) bool {
		return IsEntitled(o, now)
	})
	if err != nil {
		e.recordErr(sum, "snapshot: resolve wix members failed", err)
		return nil, nil, nil, nil, nil, nil
	}
	byWixID := make(map[string]audit.WixMember, len(wixMembers))
	for _, m := range wixMembers {
		byWixID[m.ID] = m
	}

	// Per-buyer order status/end-date for display and for Resolve's own-OR-sponsor
	// entitlement rule.
	idx := IndexOrders(orders, now)

	e.log.Debug("wix members resolved", "members", len(wixMembers),
		"entitled", countIf(wixMembers, func(m audit.WixMember) bool { return m.Entitled }))

	byUnifiID := make(map[string]unifi.User, len(unifiUsers))
	for _, u := range unifiUsers {
		byUnifiID[u.ID] = u
	}
	unifiProblems := make(map[string][]audit.Problem)
	classified := audit.Classify(unifiUsers, e.opt.OrgEmailDomain, e.opt.BaseAccessPolicyID)
	for _, p := range audit.ProblemOrder {
		for _, u := range classified[p] {
			unifiProblems[u.ID] = append(unifiProblems[u.ID], p)
		}
	}

	members, err := e.store.ListAll(ctx)
	if err != nil {
		e.recordErr(sum, "snapshot: list members failed", err)
		return byWixID, nil, nil, nil, nil, nil
	}

	endingSoon := time.Duration(e.opt.EndingSoonDays) * 24 * time.Hour
	statuses := make([]domain.MemberStatus, 0, len(members))
	matchedWixID := make(map[string]bool, len(members))
	matchedUnifiID := make(map[string]bool, len(members))
	byID := make(map[string]*domain.Member, len(members))
	for _, row := range members {
		byID[row.ID] = row
	}

	var waiverMatches map[string]waiverMatch
	var savedSuggestions []domain.WaiverSuggestion
	if waivers.ok {
		man, err := e.loadWaiverManual(ctx)
		if err != nil {
			// Without the links and exemptions, matching would flag members
			// a person has already sorted out: skip waivers this pass.
			e.recordErr(sum, "snapshot: load waiver links and exemptions failed", err)
			waivers.ok = false
		} else {
			var unmatched []unmatchedWaiver
			waiverMatches, unmatched = matchWaivers(members, func(row *domain.Member) []string {
				var unifiEmail string
				if uu, ok := byUnifiID[row.UnifiUserID]; ok && row.UnifiUserID != "" {
					unifiEmail = uu.Email
				}
				return memberEmails(byWixID[row.WixMemberID].Emails, row.PersonalEmail, unifiEmail)
			}, waivers.waivers, man)
			suggestions := waiverSuggestions(members, waiverMatches, unmatched)
			nameMatched := map[string]bool{}
			for _, g := range suggestions {
				if g.Kind == domain.WaiverSuggestName && g.MinorName == "" {
					nameMatched[g.WaiverID] = true
				}
			}
			eligibleSponsors := activeFamilySponsors(members, idx, byWixID, e.opt.FamilyPlanNames)
			var prevSuggestions []domain.WaiverSuggestion
			if waivers.stale {
				if ps, perr := e.store.ListWaiverSuggestions(ctx); perr != nil {
					e.recordErr(sum, "snapshot: load previous waiver suggestions failed", perr)
				} else {
					prevSuggestions = ps
				}
			}
			suggestions = append(suggestions, familyWaiverSuggestions(
				members, waiverMatches, unmatched, nameMatched, eligibleSponsors,
				waivers.addrs, prevSuggestions, waivers.stale)...)
			savedSuggestions = suggestions
			if err := e.store.SaveWaiverSuggestions(ctx, suggestions); err != nil {
				e.recordErr(sum, "snapshot: save waiver suggestions failed", err)
			}
			e.log.Debug("waivers matched", "waivers", len(waivers.waivers), "by_state", waiverCounts(waiverMatches),
				"links", len(man.links), "exemptions", len(man.exempt), "unmatched", len(unmatched))
		}
	}
	// PINs UniFi has refused. Without them, a refused PIN would be tried
	// again and not flagged: plan no PINs this pass.
	var pinRejected map[string]map[string]bool
	if waivers.ok {
		rs, err := e.store.ListWaiverPINRejections(ctx)
		if err != nil {
			e.recordErr(sum, "snapshot: list refused waiver pins failed", err)
			waivers.pins = nil
		}
		pinRejected = pinRejections(rs)
	}
	// On a stale pass a waiver problem is kept only where last pass had it.
	var hadWaiverProblem map[string]map[string]bool
	if waivers.ok && waivers.stale {
		prev, err := e.store.ListMemberStatus(ctx)
		if err != nil {
			e.recordErr(sum, "snapshot: list previous member status failed", err)
		}
		hadWaiverProblem = make(map[string]map[string]bool, len(prev))
		for id, st := range prev {
			for _, p := range st.Problems {
				if hadWaiverProblem[id] == nil {
					hadWaiverProblem[id] = map[string]bool{}
				}
				hadWaiverProblem[id][p] = true
			}
		}
	}

	look := LookupIn(byID)
	for _, row := range members {
		st := domain.MemberStatus{MemberID: row.ID, SnapshotAt: now}
		if m, ok := waiverMatches[row.ID]; ok {
			st.WaiverState, st.WaiverVia = m.State, m.Via
			if m.Waiver != nil {
				signed := m.Waiver.SignedAt
				st.WaiverID, st.WaiverSignedAt = m.Waiver.ID, &signed
			}
		}
		var problems []string

		if row.ManagedBy == domain.ManagedByFamily {
			// entitled(family member) := entitled(sponsor); a missing or
			// ineligible sponsor is surfaced as a problem and treated as
			// not-entitled rather than left orphaned-active (issue #57).
			ent := Resolve(row, look, idx, roles, now, endingSoon)
			st.WixEntitled = ent.Entitled
			if ent.SponsorMissing {
				problems = append(problems, "sponsor_missing")
			}
			if ent.HasSponsorOrder {
				st.WixOrderStatus = string(ent.SponsorOrder.Status)
				st.WixSubscriptionID = ent.SponsorOrder.SubscriptionID
				st.WixEndDate = ent.SponsorOrder.EndDate
			}
			if ent.Sponsor != nil {
				if wm, ok := byWixID[ent.Sponsor.WixMemberID]; ok {
					st.WixPlanName = wm.PlanName
				}
			}
			if ent.EndingSoon {
				problems = append(problems, "wix_ending_soon")
			}
			if !st.WixEntitled && row.Status == domain.StatusMemberActive {
				problems = append(problems, "unentitled_still_active")
			}
		} else if row.WixMemberID != "" {
			// entitled(member) := entitled(own orders) OR entitled(sponsor) — a
			// Wix-managed row can carry a SponsorID as a fallback too (see
			// LinkExistingDependent). WixOrderStatus/WixEndDate/WixPlanName stay
			// this member's own regardless of which side entitles — so the
			// dashboard still shows their own (possibly lapsed) Wix history, not
			// the sponsor's.
			ent := Resolve(row, look, idx, roles, now, endingSoon)
			st.WixEntitled = ent.Entitled
			if ent.HasOwn {
				matchedWixID[row.WixMemberID] = true
				st.WixOrderStatus = string(ent.Own.Status)
				st.WixSubscriptionID = ent.Own.SubscriptionID
				st.WixEndDate = ent.Own.EndDate
			}
			if wm, ok := byWixID[row.WixMemberID]; ok {
				st.WixPlanName = wm.PlanName
				// Wix is the source of truth for name; a row only ever gets its
				// name at link/provision time (see LinkAccounts, provisionNew), so
				// a later edit in Wix — or a link made before the contact had a
				// name at all — needs this to ever catch up.
				if wm.FirstName != "" || wm.LastName != "" {
					if wm.FirstName != row.FirstName || wm.LastName != row.LastName {
						nameFixes = append(nameFixes, nameFix{row: row, firstName: wm.FirstName, lastName: wm.LastName})
					}
				}
			}
			if ent.EndingSoon {
				problems = append(problems, "wix_ending_soon")
			}
			if !st.WixEntitled && row.Status == domain.StatusMemberActive {
				problems = append(problems, "unentitled_still_active")
			}
		} else if row.ManagedBy == domain.ManagedByUnifi {
			// entitled(role member) := in a role. With the groups unreadable
			// this pass, say nothing rather than flag everyone.
			ent := Resolve(row, look, idx, roles, now, endingSoon)
			st.WixEntitled = ent.Entitled || ent.RoleUnknown
			if !st.WixEntitled && row.Status == domain.StatusMemberActive {
				problems = append(problems, "unentitled_still_active")
			}
		}

		if row.UnifiUserID != "" {
			if uu, ok := byUnifiID[row.UnifiUserID]; ok {
				matchedUnifiID[row.UnifiUserID] = true
				st.UnifiExists = true
				st.UnifiStatus = uu.Status
				st.UnifiRole = roles.Display(uu.ID)
				st.UnifiHasPIN = uu.HasPIN()
				st.UnifiHasNFC = uu.HasNFC()
				st.UnifiHasTouchPass = uu.HasTouchPass()
				// A role's group carries the base policy for its members.
				inRole := roles.Has(uu.ID)
				st.UnifiHasPolicy = e.opt.BaseAccessPolicyID == "" || inRole || uu.HasPolicy(e.opt.BaseAccessPolicyID)
				// Repair a missing base policy only for a member meant to have door
				// access; an unentitled active row is about to be suspended, so
				// don't fix what is being revoked. A deactivated user is handled by
				// the drift fix first.
				if e.opt.BaseAccessPolicyID != "" && row.Status == domain.StatusMemberActive &&
					uu.Status == unifi.StatusActive && !st.UnifiHasPolicy &&
					(st.WixEntitled || row.ManagedBy == domain.ManagedByManual) {
					policyFixes = append(policyFixes, policyFix{row: row, user: uu})
				}
				if row.Status == domain.StatusMemberActive && uu.Status != unifi.StatusActive {
					problems = append(problems, "unifi_inactive_drift")
					// Only entitled members get their door access restored
					// automatically; an unentitled active row is a separate
					// problem (unentitled_still_active) that the deprovision
					// step corrects on its own, deactivating UniFi to match.
					// A role member counts as entitled while the groups are
					// unreadable only so it isn't flagged; that's no basis
					// for reactivating anything.
					if st.WixEntitled && (row.ManagedBy != domain.ManagedByUnifi || roles.OK) {
						driftFixes = append(driftFixes, row)
					}
				}
				for _, p := range unifiProblems[uu.ID] {
					if p == audit.MissingPolicy && inRole {
						continue
					}
					problems = append(problems, p.Code())
				}
			} else if unifiOK {
				// A stored id the controller doesn't know — e.g. after moving
				// to a new controller, which assigns every user a new id. Any
				// status or ManagedBy: deprovision/reactivate fail on it too.
				problems = append(problems, "stale_unifi_id")
			}
		} else if row.Status == domain.StatusMemberActive {
			problems = append(problems, "missing_unifi_account")
		}

		if m, ok := waiverMatches[row.ID]; ok {
			if p := waiverProblem(m, row, st.WixEntitled); p != "" &&
				(!waivers.stale || hadWaiverProblem[row.ID][p]) {
				problems = append(problems, p)
			}
			var door *unifi.User
			if uu, ok := byUnifiID[row.UnifiUserID]; ok && row.UnifiUserID != "" {
				door = &uu
			}
			doorAccess := row.Status == domain.StatusMemberActive &&
				(st.WixEntitled || row.ManagedBy == domain.ManagedByManual)
			switch state, out := pinDecision(m, doorAccess, door, waivers.pins, pinRejected[row.ID]); state {
			case pinSet:
				pinFixes = append(pinFixes, pinFix{row: row, waiver: m.Waiver, pin: out})
			case pinUnusable:
				if !waivers.stale || hadWaiverProblem[row.ID][ProblemWaiverPINUnusable] {
					problems = append(problems, ProblemWaiverPINUnusable)
					st.WaiverVia += "; " + out
				}
			}
		}

		st.Problems = problems
		statuses = append(statuses, st)
	}

	// Orphans: Wix/UniFi entries with no correlating member row at all.
	var unmatched []domain.UnmatchedEntry
	for _, m := range wixMembers {
		if matchedWixID[m.ID] {
			continue
		}
		if m.Entitled {
			unmatched = append(unmatched, domain.UnmatchedEntry{
				Source: "wix", Problem: "entitled_not_provisioned", Label: m.Name,
				Email: m.Email, Detail: m.PlanName, ExternalID: m.ID,
				FirstName: m.FirstName, LastName: m.LastName, SnapshotAt: now,
			})
		} else if bo, ok := idx.For(m.ID); ok && bo.Status == domain.StatusCanceled {
			unmatched = append(unmatched, domain.UnmatchedEntry{
				Source: "wix", Problem: "wix_canceled_unlinked", Label: m.Name,
				Email: m.Email, Detail: m.PlanName, ExternalID: m.ID,
				FirstName: m.FirstName, LastName: m.LastName, SnapshotAt: now,
			})
		}
	}
	for _, u := range unifiUsers {
		if matchedUnifiID[u.ID] {
			continue
		}
		problem := "orphan_inactive_door"
		if u.IsActive() {
			problem = "orphan_active_door"
		}
		unmatched = append(unmatched, domain.UnmatchedEntry{
			Source: "unifi", Problem: problem, Label: audit.DisplayName(u),
			Email: u.Email, ExternalID: u.ID,
			FirstName: u.FirstName, LastName: u.LastName, SnapshotAt: now,
		})
	}

	probCounts := make(map[string]int)
	for _, st := range statuses {
		for _, p := range st.Problems {
			probCounts[p]++
		}
	}
	e.log.Debug("snapshot built", "members", len(statuses), "members_with_problems",
		countIf(statuses, func(st domain.MemberStatus) bool { return len(st.Problems) > 0 }),
		"problems", probCounts, "drift_fixes", len(driftFixes), "name_fixes", len(nameFixes), "policy_fixes", len(policyFixes),
		"pin_fixes", len(pinFixes),
		"unmatched", countBy(unmatched, func(u domain.UnmatchedEntry) string { return u.Source + "/" + u.Problem }))

	if err := e.store.SaveSnapshot(ctx, statuses, unmatched); err != nil {
		e.recordErr(sum, "snapshot: save failed", err)
	}

	var prompts []WaiverPromptNotice
	if waivers.ok && !waivers.stale && len(savedSuggestions) > 0 {
		existing, perr := e.store.ListWaiverPrompts(ctx)
		if perr != nil {
			e.recordErr(sum, "snapshot: list waiver prompts failed", perr)
		} else {
			statusByID := make(map[string]domain.MemberStatus, len(statuses))
			for _, st := range statuses {
				statusByID[st.MemberID] = st
			}
			prompts = buildWaiverPromptNotices(waivers.waivers, savedSuggestions, existing, byID, statusByID)
		}
	}
	return byWixID, driftFixes, nameFixes, policyFixes, pinFixes, prompts
}

// buildWaiverPromptNotices turns freshly computed suggestions into Discord
// prompt notices for unmatched adult waivers that have no entry in
// waiver_prompts yet (neither baselined, notified, dismissed, nor linked).
func buildWaiverPromptNotices(
	waivers []domain.Waiver,
	suggestions []domain.WaiverSuggestion,
	existing map[string]domain.WaiverPrompt,
	byID map[string]*domain.Member,
	statusByID map[string]domain.MemberStatus,
) []WaiverPromptNotice {
	byWaiver := make(map[string]domain.Waiver, len(waivers))
	for _, w := range waivers {
		byWaiver[w.ID] = w
	}

	grouped := map[string][]domain.WaiverSuggestion{}
	for _, g := range suggestions {
		if g.MinorName != "" || g.MemberID == "" {
			continue
		}
		if _, seen := existing[g.WaiverID]; seen {
			continue
		}
		switch g.Kind {
		case domain.WaiverSuggestName, domain.WaiverSuggestFamilyAddress, domain.WaiverSuggestFamilyLastName:
			grouped[g.WaiverID] = append(grouped[g.WaiverID], g)
		}
	}

	var notices []WaiverPromptNotice
	for waiverID, gs := range grouped {
		w, ok := byWaiver[waiverID]
		if !ok || w.Age != domain.WaiverAgeAdult {
			continue
		}
		// Pick the highest-priority kind present for this waiver:
		// name (typo for existing member) > family_address > family_lastname.
		kind := ""
		for _, want := range []string{
			domain.WaiverSuggestName,
			domain.WaiverSuggestFamilyAddress,
			domain.WaiverSuggestFamilyLastName,
		} {
			for _, g := range gs {
				if g.Kind == want {
					kind = want
					break
				}
			}
			if kind != "" {
				break
			}
		}
		if kind == "" {
			continue
		}
		var cands []WaiverPromptCandidate
		for _, g := range gs {
			if g.Kind != kind {
				continue
			}
			m, ok := byID[g.MemberID]
			if !ok {
				continue
			}
			st := statusByID[m.ID]
			plan := st.WixPlanName
			if plan == "" {
				plan = m.PlanName
			}
			cands = append(cands, WaiverPromptCandidate{
				MemberID:          m.ID,
				Name:              strings.TrimSpace(m.FirstName + " " + m.LastName),
				Email:             m.PersonalEmail,
				PlanName:          plan,
				WixSubscriptionID: st.WixSubscriptionID,
				Score:             g.Score,
			})
		}
		if len(cands) == 0 {
			continue
		}
		notices = append(notices, WaiverPromptNotice{
			WaiverID:   w.ID,
			SignerName: signerName(&w),
			Email:      w.Email,
			SignedAt:   w.SignedAt,
			Kind:       kind,
			Candidates: cands,
		})
	}
	sort.Slice(notices, func(i, j int) bool {
		if !notices[i].SignedAt.Equal(notices[j].SignedAt) {
			return notices[i].SignedAt.Before(notices[j].SignedAt)
		}
		return notices[i].WaiverID < notices[j].WaiverID
	})
	return notices
}

// activeFamilySponsors returns the member IDs of currently entitled Wix
// members on a family membership plan (IsFamilyPlan).
func activeFamilySponsors(members []*domain.Member, idx Orders, byWixID map[string]audit.WixMember, configuredPlans []string) map[string]bool {
	out := map[string]bool{}
	for _, row := range members {
		if domain.CanSponsor(row) != nil || row.WixMemberID == "" {
			continue
		}
		bo, ok := idx.For(row.WixMemberID)
		if !ok || !bo.Entitled {
			continue
		}
		plan := bo.PlanName
		if plan == "" {
			plan = byWixID[row.WixMemberID].PlanName
		}
		if plan == "" {
			plan = row.PlanName
		}
		if IsFamilyPlan(plan, configuredPlans) {
			out[row.ID] = true
		}
	}
	return out
}
