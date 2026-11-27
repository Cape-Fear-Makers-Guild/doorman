// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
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
// no new waiver problems.
func (e *Engine) pullWaivers(ctx context.Context, sum *Summary) (snap domain.WaiverSnapshot, ok, stale bool) {
	if e.waivers == nil {
		return snap, false, false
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
		return prev, !prev.PulledAt.IsZero(), true
	}
	now := e.opt.Now()
	next := domain.WaiverSnapshot{PulledAt: now, Waivers: make([]domain.Waiver, 0, len(pulled))}
	for _, w := range pulled {
		next.Waivers = append(next.Waivers, storedWaiver(w, now))
	}
	if n, was := len(next.Waivers), len(prev.Waivers); was >= waiverShrinkFloor && n < was/2 {
		e.recordErr(sum, "waiverforever pull withheld; using the last good pull",
			fmt.Errorf("pulled %d approved waivers, fewer than half the %d stored", n, was),
			"last_pull", fmtPulled(prev.PulledAt))
		return prev, true, true
	}
	if err := e.store.SaveWaivers(ctx, next); err != nil {
		e.recordErr(sum, "save waivers failed", err)
	}
	e.log.Debug("waivers pulled", "approved", len(next.Waivers), "previous", len(prev.Waivers),
		"by_age", countBy(next.Waivers, func(w domain.Waiver) string { return w.Age }))
	return next, true, false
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

// waiverMatch is one member's waiver standing.
type waiverMatch struct {
	State  string // domain.WaiverState*
	Waiver *domain.Waiver
	Via    string
	// MinorNowAdult is set for WaiverStateMinor when the minor has turned 18
	// since the waiver listing them was signed.
	MinorNowAdult bool
}

// matchWaivers decides each member's waiver standing. emailsFor gives a
// member's emails in the order to try them (normalized). The rules, from
// docs/plans/waivers.md:
//
//   - A member's own waivers are those under the first of their emails that
//     has any. A waiver claimed by several members (a shared family email)
//     goes to the one whose name matches the signer's, or to no one.
//   - Own waivers signed at 18 or older make the member valid.
//   - Otherwise a family dependent is covered as a minor when a valid waiver
//     owned by their sponsor, or by another member of the family, lists
//     their name.
//   - Otherwise own waivers that aren't valid make them underage, and no
//     waiver at all leaves them none.
func matchWaivers(rows []*domain.Member, emailsFor func(*domain.Member) []string, waivers []domain.Waiver) map[string]waiverMatch {
	byEmail := map[string][]*domain.Waiver{}
	for i := range waivers {
		w := &waivers[i]
		if w.Email != "" {
			byEmail[w.Email] = append(byEmail[w.Email], w)
		}
	}

	// Claims: each member claims every waiver under their first email that
	// has any.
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
				claimants[w.ID] = append(claimants[w.ID], row)
			}
			break
		}
	}

	// One waiver, one adult.
	own := map[string][]*domain.Waiver{}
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
			own[cs[0].ID] = append(own[cs[0].ID], w)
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
		if w := newest(own[row.ID], true); w != nil {
			out[row.ID] = waiverMatch{State: domain.WaiverStateValid, Waiver: w, Via: "matched on " + claimedVia[row.ID]}
		}
	}

	// Family minors: a dependent with no valid waiver of their own, listed on
	// a valid waiver owned by someone in their family.
	families := map[string][]*domain.Member{} // sponsor id -> sponsor and dependents
	byID := make(map[string]*domain.Member, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
		if row.SponsorID != "" {
			families[row.SponsorID] = append(families[row.SponsorID], row)
		}
	}
	for sponsorID, deps := range families {
		if s, ok := byID[sponsorID]; ok {
			families[sponsorID] = append(deps, s)
		}
	}
	for _, row := range rows {
		if row.SponsorID == "" {
			continue
		}
		if _, done := out[row.ID]; done {
			continue
		}
		var best *domain.Waiver
		var signer *domain.Member
		var nowAdult bool
		for _, adult := range families[row.SponsorID] {
			if adult.ID == row.ID {
				continue
			}
			for _, w := range own[adult.ID] {
				if w.Age != domain.WaiverAgeAdult {
					continue
				}
				listed, grown := listsMinor(w, row)
				if !listed {
					continue
				}
				if best == nil || w.SignedAt.After(best.SignedAt) {
					best, signer, nowAdult = w, adult, grown
				}
			}
		}
		if best != nil {
			via := "listed as a minor on " + strings.TrimSpace(signer.FirstName+" "+signer.LastName) + "'s waiver"
			if nowAdult {
				via += "; has turned 18 since"
			}
			out[row.ID] = waiverMatch{State: domain.WaiverStateMinor, Waiver: best, Via: via, MinorNowAdult: nowAdult}
		}
	}

	for _, row := range rows {
		if _, done := out[row.ID]; done {
			continue
		}
		if w := newest(own[row.ID], false); w != nil {
			via := "matched on " + claimedVia[row.ID]
			if w.Age == domain.WaiverAgeUnknown {
				via += "; date of birth unreadable"
			} else {
				via += "; signed under 18"
			}
			out[row.ID] = waiverMatch{State: domain.WaiverStateUnderage, Waiver: w, Via: via}
			continue
		}
		via := "no email on file"
		if emails := emailsFor(row); len(emails) > 0 {
			via = "no waiver under " + strings.Join(emails, ", ")
		}
		out[row.ID] = waiverMatch{State: domain.WaiverStateNone, Via: via}
	}
	return out
}

// listsMinor reports whether w lists row by name in its minors section, and
// whether that minor has turned 18 since (as of the pull).
func listsMinor(w *domain.Waiver, row *domain.Member) (listed, nowAdult bool) {
	for _, m := range w.Minors {
		if sameName(m.Name, row.FirstName+" "+row.LastName) {
			return true, m.Adult
		}
	}
	return false, false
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
	case m.State == domain.WaiverStateNone:
		return ProblemMissingWaiver
	case m.State == domain.WaiverStateUnderage:
		return ProblemUnderageWaiver
	case m.State == domain.WaiverStateMinor && m.MinorNowAdult:
		return ProblemMinorNowAdult
	}
	return ""
}

// sameName compares two names after normalizing (normName).
func sameName(a, b string) bool {
	na, nb := normName(a), normName(b)
	return na != "" && na == nb
}

// normName lowercases a name, drops punctuation, and collapses whitespace:
// "O'Brien,  Mary-Kate " and "obrien marykate" compare equal.
func normName(s string) string {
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
