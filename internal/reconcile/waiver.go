// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/waiverforever"
)

// WaiverSource is the WaiverForever surface the engine needs.
type WaiverSource interface {
	ListApproved(ctx context.Context) ([]waiverforever.Waiver, error)
	Ping(ctx context.Context) (string, error)
}

// SetWaivers turns on the waiver step: each pass pulls approved waivers,
// keeps the last good pull, and matches waivers to members. Call it before
// the first pass. Nil (the default) leaves waivers out entirely.
func (e *Engine) SetWaivers(src WaiverSource) { e.waivers = src }

// waiverShrinkFloor is the smallest stored pull the shrink guard protects:
// below it, a pull that loses half its waivers may be ordinary revocations.
const waiverShrinkFloor = 5

// pullWaivers pulls approved waivers and, when the pull looks sound, replaces
// the stored copy with it. It returns the waivers this pass should match
// against: the new pull, or the last good one when the pull failed or was
// withheld. ok is false when there's nothing to match against at all
// (waivers off, or never pulled successfully). stale is true when the pull
// failed or was withheld and snap is the last good pull: such a pass raises
// no new waiver problems. pins holds each usable PIN from a fresh pull,
// normalized, by waiver id; addrs holds each non-empty address from a fresh
// pull, by waiver id. Both are nil on a stale pass, since neither PINs nor
// addresses are ever stored or logged: they live only for the pass.
func (e *Engine) pullWaivers(ctx context.Context, sum *Summary) (snap domain.WaiverSnapshot, pins map[string]string, addrs map[string]waiverforever.Address, ok, stale bool) {
	if e.waivers == nil {
		return snap, nil, nil, false, false
	}
	prev, err := e.store.LoadWaivers(ctx)
	if err != nil {
		e.recordErr(sum, "load stored waivers failed", err)
	}
	pulled, err := retry(ctx, e.log, "waiverforever.ListApproved", func() ([]waiverforever.Waiver, error) {
		return e.waivers.ListApproved(ctx)
	})
	if err != nil {
		e.recordErr(sum, "waiverforever pull failed; using the last good pull", err,
			"last_pull", fmtPulled(prev.PulledAt))
		return prev, nil, nil, !prev.PulledAt.IsZero(), true
	}
	now := e.opt.Now()
	next := domain.WaiverSnapshot{PulledAt: now, Waivers: make([]domain.Waiver, 0, len(pulled))}
	pins = make(map[string]string, len(pulled))
	addrs = make(map[string]waiverforever.Address, len(pulled))
	for _, w := range pulled {
		next.Waivers = append(next.Waivers, storedWaiver(w, now))
		if pin, usable := waiverforever.NormalizePIN(w.PIN); usable {
			pins[w.ID] = pin
		}
		if w.Address != (waiverforever.Address{}) {
			addrs[w.ID] = w.Address
		}
	}
	if n, was := len(next.Waivers), len(prev.Waivers); was >= waiverShrinkFloor && n < was/2 {
		e.recordErr(sum, "waiverforever pull withheld; using the last good pull",
			fmt.Errorf("pulled %d approved waivers, fewer than half the %d stored", n, was),
			"last_pull", fmtPulled(prev.PulledAt))
		return prev, nil, nil, true, true
	}
	if err := e.store.SaveWaivers(ctx, next); err != nil {
		e.recordErr(sum, "save waivers failed", err)
	}
	e.log.Debug("waivers pulled", "approved", len(next.Waivers), "previous", len(prev.Waivers),
		"by_age", countBy(next.Waivers, func(w domain.Waiver) string { return w.Age }))
	return next, pins, addrs, true, false
}

func fmtPulled(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format(time.RFC3339)
}

// storedWaiver keeps what matching needs from a pulled waiver and drops the
// rest: the PIN becomes a usable/unusable flag, and the date of birth an age.
// The address is left out entirely.
func storedWaiver(w waiverforever.Waiver, now time.Time) domain.Waiver {
	d := domain.Waiver{
		ID: w.ID, TrackingID: w.TrackingID, SignedAt: w.SignedAt,
		FirstName: w.First, LastName: w.Last, Email: audit.NormEmail(w.Email),
		Age: domain.WaiverAgeUnknown,
	}
	if w.DOB.OK {
		d.Age = domain.WaiverAgeMinor
		if w.DOB.AdultOn(w.SignedAt.In(now.Location())) {
			d.Age = domain.WaiverAgeAdult
		}
	}
	_, d.PINOK = waiverforever.NormalizePIN(w.PIN)
	for _, m := range w.Minors {
		d.Minors = append(d.Minors, domain.WaiverMinor{
			Name:  strings.TrimSpace(m.First + " " + m.Last),
			Adult: m.DOB.AdultOn(now),
		})
	}
	return d
}

// loadWaiverManual reads the manual waiver links and exemptions.
func (e *Engine) loadWaiverManual(ctx context.Context) (waiverManual, error) {
	links, err := e.store.ListWaiverLinks(ctx)
	if err != nil {
		return waiverManual{}, err
	}
	exemptions, err := e.store.ListWaiverExemptions(ctx)
	if err != nil {
		return waiverManual{}, err
	}
	man := waiverManual{links: links, exempt: make(map[string]domain.WaiverExemption, len(exemptions))}
	for _, ex := range exemptions {
		man.exempt[ex.MemberID] = ex
	}
	return man, nil
}

// waiverMatch is one member's waiver standing.
type waiverMatch struct {
	State  string // domain.WaiverState*
	Waiver *domain.Waiver
	Via    string
	// MinorNowAdult is set for WaiverStateMinor when the minor has turned 18
	// since the waiver listing them was signed.
	MinorNowAdult bool
}

// waiverManual is the hand-made side of matching: manual waiver links and
// exemptions.
type waiverManual struct {
	links  []domain.WaiverLink
	exempt map[string]domain.WaiverExemption // by member id
}

// unmatchedWaiver is a waiver entry no member matched: the waiver's signer
// (MinorName "") or a minor listed on a valid waiver.
type unmatchedWaiver struct {
	Waiver    *domain.Waiver
	MinorName string
}

// minorKey identifies a minor entry on a waiver.
func minorKey(waiverID, name string) string { return waiverID + "\x00" + NormName(name) }

// matchWaivers decides each member's waiver standing, and which waiver
// entries matched no one. emailsFor gives a member's emails in the order to
// try them (normalized). The rules, from docs/plans/waivers.md:
//
//   - An exempt member is exempt, whatever their waivers say.
//   - A manual link as signer makes the waiver that member's own, and takes
//     it away from email matching.
//   - Otherwise a member's own waivers are those under the first of their
//     emails that has any. A waiver claimed by several members (a shared
//     family email) goes to the one whose name matches the signer's, or to
//     no one.
//   - Own waivers signed at 18 or older make the member valid.
//   - Otherwise a member is covered as a minor when a valid waiver lists
//     them: one linked to them by hand as a minor, or (for a family
//     dependent) one owned by their sponsor or another member of the family
//     that lists their exact name.
//   - Otherwise own waivers that aren't valid make them underage, and no
//     waiver at all leaves them none.
func matchWaivers(rows []*domain.Member, emailsFor func(*domain.Member) []string, waivers []domain.Waiver,
	man waiverManual) (map[string]waiverMatch, []unmatchedWaiver) {
	byWaiverID := make(map[string]*domain.Waiver, len(waivers))
	byEmail := map[string][]*domain.Waiver{}
	for i := range waivers {
		w := &waivers[i]
		byWaiverID[w.ID] = w
		if w.Email != "" {
			byEmail[w.Email] = append(byEmail[w.Email], w)
		}
	}
	byID := make(map[string]*domain.Member, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}

	// Manual links to waivers in this pull (a link to a revoked waiver
	// simply doesn't count).
	own := map[string][]*domain.Waiver{}  // member id -> own waivers
	via := map[string]map[string]string{} // member id -> waiver id -> how
	linkedSigner := map[string]bool{}     // waiver id -> linked as someone's own
	type minorLink struct {
		w    *domain.Waiver
		name string
	}
	minorLinks := map[string][]minorLink{} // member id -> minor links
	addOwn := func(memberID string, w *domain.Waiver, how string) {
		own[memberID] = append(own[memberID], w)
		if via[memberID] == nil {
			via[memberID] = map[string]string{}
		}
		via[memberID][w.ID] = how
	}
	for _, l := range man.links {
		w, ok := byWaiverID[l.WaiverID]
		if !ok || byID[l.MemberID] == nil {
			continue
		}
		if l.MinorName != "" {
			minorLinks[l.MemberID] = append(minorLinks[l.MemberID], minorLink{w, l.MinorName})
			continue
		}
		if !linkedSigner[w.ID] {
			linkedSigner[w.ID] = true
			addOwn(l.MemberID, w, "linked by hand")
		}
	}

	// Email claims: each member claims every waiver under their first email
	// that has any. Waivers linked by hand are already taken.
	claimedVia := map[string]string{}          // member id -> email
	claimants := map[string][]*domain.Member{} // waiver id -> members
	for _, row := range rows {
		for _, email := range emailsFor(row) {
			ws := byEmail[email]
			if len(ws) == 0 {
				continue
			}
			claimedVia[row.ID] = email
			for _, w := range ws {
				if !linkedSigner[w.ID] {
					claimants[w.ID] = append(claimants[w.ID], row)
				}
			}
			break
		}
	}

	// One waiver, one adult.
	usedSigner := map[string]bool{}
	for id := range linkedSigner {
		usedSigner[id] = true
	}
	for i := range waivers {
		w := &waivers[i]
		cs := claimants[w.ID]
		if len(cs) > 1 {
			var named []*domain.Member
			for _, c := range cs {
				if sameName(c.FirstName+" "+c.LastName, w.FirstName+" "+w.LastName) {
					named = append(named, c)
				}
			}
			cs = named
		}
		if len(cs) == 1 {
			addOwn(cs[0].ID, w, "matched on "+claimedVia[cs[0].ID])
			usedSigner[w.ID] = true
		}
	}

	// Each member's newest valid waiver, and newest of any age.
	newest := func(ws []*domain.Waiver, validOnly bool) *domain.Waiver {
		var best *domain.Waiver
		for _, w := range ws {
			if validOnly && w.Age != domain.WaiverAgeAdult {
				continue
			}
			if best == nil || w.SignedAt.After(best.SignedAt) {
				best = w
			}
		}
		return best
	}

	out := make(map[string]waiverMatch, len(rows))
	for _, row := range rows {
		if ex, ok := man.exempt[row.ID]; ok {
			out[row.ID] = waiverMatch{State: domain.WaiverStateExempt, Via: "exempt: " + ex.Reason}
			continue
		}
		if w := newest(own[row.ID], true); w != nil {
			out[row.ID] = waiverMatch{State: domain.WaiverStateValid, Waiver: w, Via: via[row.ID][w.ID]}
		}
	}

	// Minors. A minor entry counts as used once it names a family member or
	// is linked by hand, even if that member is covered some other way, so
	// it isn't offered as unmatched.
	families := map[string][]*domain.Member{} // sponsor id -> sponsor and dependents
	for _, row := range rows {
		if row.SponsorID != "" {
			families[row.SponsorID] = append(families[row.SponsorID], row)
		}
	}
	for sponsorID, deps := range families {
		if sp, ok := byID[sponsorID]; ok {
			families[sponsorID] = append(deps, sp)
		}
	}
	usedMinor := map[string]bool{}
	for _, row := range rows {
		var best *domain.Waiver
		var how string
		var nowAdult bool
		consider := func(w *domain.Waiver, name, by string, grown bool) {
			usedMinor[minorKey(w.ID, name)] = true
			if w.Age != domain.WaiverAgeAdult {
				return
			}
			if best == nil || w.SignedAt.After(best.SignedAt) {
				best, how, nowAdult = w, by, grown
			}
		}
		for _, ml := range minorLinks[row.ID] {
			grown := false
			for _, m := range ml.w.Minors {
				if sameName(m.Name, ml.name) {
					grown = m.Adult
				}
			}
			consider(ml.w, ml.name, "linked by hand as a minor on "+signerName(ml.w)+"'s waiver", grown)
		}
		if row.SponsorID != "" {
			for _, adult := range families[row.SponsorID] {
				if adult.ID == row.ID {
					continue
				}
				for _, w := range own[adult.ID] {
					for _, m := range w.Minors {
						if sameName(m.Name, row.FirstName+" "+row.LastName) {
							consider(w, m.Name, "listed as a minor on "+
								strings.TrimSpace(adult.FirstName+" "+adult.LastName)+"'s waiver", m.Adult)
						}
					}
				}
			}
		}
		if _, done := out[row.ID]; done || best == nil {
			continue
		}
		if nowAdult {
			how += "; has turned 18 since"
		}
		out[row.ID] = waiverMatch{State: domain.WaiverStateMinor, Waiver: best, Via: how, MinorNowAdult: nowAdult}
	}

	for _, row := range rows {
		if _, done := out[row.ID]; done {
			continue
		}
		if w := newest(own[row.ID], false); w != nil {
			how := via[row.ID][w.ID]
			if w.Age == domain.WaiverAgeUnknown {
				how += "; date of birth unreadable"
			} else {
				how += "; signed under 18"
			}
			out[row.ID] = waiverMatch{State: domain.WaiverStateUnderage, Waiver: w, Via: how}
			continue
		}
		how := "no email on file"
		if emails := emailsFor(row); len(emails) > 0 {
			how = "no waiver under " + strings.Join(emails, ", ")
		}
		out[row.ID] = waiverMatch{State: domain.WaiverStateNone, Via: how}
	}

	var unmatched []unmatchedWaiver
	for i := range waivers {
		w := &waivers[i]
		if !usedSigner[w.ID] {
			unmatched = append(unmatched, unmatchedWaiver{Waiver: w})
		}
		if w.Age != domain.WaiverAgeAdult {
			continue
		}
		for _, m := range w.Minors {
			if !usedMinor[minorKey(w.ID, m.Name)] {
				unmatched = append(unmatched, unmatchedWaiver{Waiver: w, MinorName: m.Name})
			}
		}
	}
	return out, unmatched
}

// signerName is the name signed on a waiver.
func signerName(w *domain.Waiver) string {
	if n := strings.TrimSpace(w.FirstName + " " + w.LastName); n != "" {
		return n
	}
	return "an unnamed signer"
}

// maxSuggestDistance is how far apart (in edits) two normalized names may be
// for one to be suggested for the other. maxSuggestions caps the members
// suggested per entry.
const (
	maxSuggestDistance = 2
	maxSuggestions     = 3
)

// waiverSuggestions lists each unmatched entry, plus the members it might
// belong to: those still needing a waiver (no valid waiver of their own and
// not covered or exempt) whose name is within maxSuggestDistance edits.
func waiverSuggestions(rows []*domain.Member, matches map[string]waiverMatch, unmatched []unmatchedWaiver) []domain.WaiverSuggestion {
	var out []domain.WaiverSuggestion
	for _, u := range unmatched {
		out = append(out, domain.WaiverSuggestion{WaiverID: u.Waiver.ID, MinorName: u.MinorName, Kind: domain.WaiverSuggestUnmatched})
		name := u.MinorName
		if name == "" {
			name = u.Waiver.FirstName + " " + u.Waiver.LastName
		}
		target := NormName(name)
		if target == "" {
			continue
		}
		type cand struct {
			id   string
			dist int
		}
		var cands []cand
		for _, row := range rows {
			if st := matches[row.ID].State; st != domain.WaiverStateNone && st != domain.WaiverStateUnderage {
				continue
			}
			if d := EditDistance(target, NormName(row.FirstName+" "+row.LastName)); d <= maxSuggestDistance {
				cands = append(cands, cand{row.ID, d})
			}
		}
		sort.Slice(cands, func(i, j int) bool {
			if cands[i].dist != cands[j].dist {
				return cands[i].dist < cands[j].dist
			}
			return cands[i].id < cands[j].id
		})
		for i, c := range cands {
			if i == maxSuggestions {
				break
			}
			out = append(out, domain.WaiverSuggestion{WaiverID: u.Waiver.ID, MinorName: u.MinorName,
				MemberID: c.id, Kind: domain.WaiverSuggestName, Score: float64(c.dist)})
		}
	}
	return out
}

// familyWaiverSuggestions matches unmatched adult signers to eligible active
// Family-plan sponsors: first by in-memory fuzzy address matching (highest
// confidence), falling back to shared last name when address matching finds
// nothing. Waivers already suggested as a near-name match for an existing
// waiverless member (nameMatchedWaivers) are skipped so Doorman doesn't suggest
// creating a duplicate dependent for a typo'd existing member. On a stale pass
// (no live addresses in memory), prior address suggestions are preserved for
// still-unmatched waivers whose sponsor is still eligible.
func familyWaiverSuggestions(
	rows []*domain.Member,
	matches map[string]waiverMatch,
	unmatched []unmatchedWaiver,
	nameMatchedWaivers map[string]bool,
	eligibleSponsors map[string]bool,
	addrs map[string]waiverforever.Address,
	prev []domain.WaiverSuggestion,
	stale bool,
) []domain.WaiverSuggestion {
	if len(eligibleSponsors) == 0 {
		return nil
	}

	// Index each eligible sponsor's household addresses (from the sponsor's and
	// any existing dependent's valid matched waivers) and household last names.
	sponsorAddrs := make(map[string][]normAddress, len(eligibleSponsors))
	sponsorLastNames := make(map[string]map[string]bool, len(eligibleSponsors))
	for _, row := range rows {
		spID := ""
		switch {
		case eligibleSponsors[row.ID]:
			spID = row.ID
		case row.SponsorID != "" && eligibleSponsors[row.SponsorID]:
			spID = row.SponsorID
		default:
			continue
		}
		if ln := NormName(row.LastName); ln != "" {
			if sponsorLastNames[spID] == nil {
				sponsorLastNames[spID] = map[string]bool{}
			}
			sponsorLastNames[spID][ln] = true
		}
		if !stale && len(addrs) > 0 {
			if m, ok := matches[row.ID]; ok && m.State == domain.WaiverStateValid && m.Waiver != nil {
				if raw, hasAddr := addrs[m.Waiver.ID]; hasAddr {
					sponsorAddrs[spID] = append(sponsorAddrs[spID], parseAddress(raw))
				}
			}
		}
	}

	prevAddr := map[string][]domain.WaiverSuggestion{}
	if stale {
		for _, g := range prev {
			if g.Kind == domain.WaiverSuggestFamilyAddress && g.MinorName == "" && eligibleSponsors[g.MemberID] {
				prevAddr[g.WaiverID] = append(prevAddr[g.WaiverID], g)
			}
		}
	}

	var out []domain.WaiverSuggestion
	for _, u := range unmatched {
		if u.MinorName != "" || u.Waiver.Age != domain.WaiverAgeAdult {
			continue
		}
		if nameMatchedWaivers[u.Waiver.ID] {
			continue
		}

		// Tier 1: fuzzy address match.
		var addrHits []domain.WaiverSuggestion
		if stale {
			addrHits = prevAddr[u.Waiver.ID]
		} else if raw, ok := addrs[u.Waiver.ID]; ok {
			wa := parseAddress(raw)
			type cand struct {
				sponsorID string
				score     float64
			}
			var cands []cand
			for spID, spAddrs := range sponsorAddrs {
				best := 0.0
				for _, sa := range spAddrs {
					if sc, matched := matchAddress(wa, sa); matched && sc > best {
						best = sc
					}
				}
				if best > 0 {
					cands = append(cands, cand{spID, best})
				}
			}
			sort.Slice(cands, func(i, j int) bool {
				if cands[i].score != cands[j].score {
					return cands[i].score > cands[j].score
				}
				return cands[i].sponsorID < cands[j].sponsorID
			})
			for i, c := range cands {
				if i == maxSuggestions {
					break
				}
				addrHits = append(addrHits, domain.WaiverSuggestion{
					WaiverID: u.Waiver.ID, MemberID: c.sponsorID,
					Kind: domain.WaiverSuggestFamilyAddress, Score: c.score,
				})
			}
		}
		if len(addrHits) > 0 {
			out = append(out, addrHits...)
			continue
		}

		// Tier 2: last-name fallback.
		ln := NormName(u.Waiver.LastName)
		if ln == "" {
			continue
		}
		var spIDs []string
		for spID, names := range sponsorLastNames {
			if names[ln] {
				spIDs = append(spIDs, spID)
			}
		}
		sort.Strings(spIDs)
		for i, spID := range spIDs {
			if i == maxSuggestions {
				break
			}
			out = append(out, domain.WaiverSuggestion{
				WaiverID: u.Waiver.ID, MemberID: spID,
				Kind: domain.WaiverSuggestFamilyLastName, Score: 0.5,
			})
		}
	}
	return out
}

// EditDistance is the Levenshtein distance between a and b, in runes.
func EditDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// Waiver problem codes (member_status.problems).
const (
	ProblemMissingWaiver  = "missing_waiver"
	ProblemUnderageWaiver = "underage_waiver"
	ProblemMinorNowAdult  = "minor_now_adult"
)

// waiverProblem is the problem a member's waiver match raises, or "". Only
// active members who need door access are checked: entitled ones, and
// manual members (who have door access with no entitlement to resolve).
func waiverProblem(m waiverMatch, row *domain.Member, entitled bool) string {
	if row.Status != domain.StatusMemberActive || (!entitled && row.ManagedBy != domain.ManagedByManual) {
		return ""
	}
	switch {
	case m.State == domain.WaiverStateExempt:
		return ""
	case m.State == domain.WaiverStateNone:
		return ProblemMissingWaiver
	case m.State == domain.WaiverStateUnderage:
		return ProblemUnderageWaiver
	case m.State == domain.WaiverStateMinor && m.MinorNowAdult:
		return ProblemMinorNowAdult
	}
	return ""
}

// sameName compares two names after normalizing (NormName).
func sameName(a, b string) bool {
	na, nb := NormName(a), NormName(b)
	return na != "" && na == nb
}

// NormName lowercases a name, drops punctuation, and collapses whitespace:
// "O'Brien,  Mary-Kate " and "obrien marykate" compare equal.
func NormName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// memberEmails returns a member's emails in the order a waiver match tries
// them: their Wix login email and then each Wix contact email (wixEmails,
// already in that order), then the member row's personal email, then their
// UniFi user's email. Normalized and de-duplicated.
func memberEmails(wixEmails []string, personal, unifiEmail string) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range append(append([]string{}, wixEmails...), personal, unifiEmail) {
		if n := audit.NormEmail(e); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// waiverCounts summarizes matches for the debug log.
func waiverCounts(m map[string]waiverMatch) map[string]int {
	out := map[string]int{}
	for _, v := range m {
		out[v.State]++
	}
	return out
}
