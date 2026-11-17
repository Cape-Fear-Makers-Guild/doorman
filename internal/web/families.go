// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
)

// familiesView is everything the /families page needs: one familyView per
// member that sponsors anyone, the orphaned dependents whose sponsor row is
// gone entirely, and the active filter (so the form can re-render it).
type familiesView struct {
	Families []familyView
	// Orphans are members whose SponsorID points at no member row at all —
	// there's no sponsor to hang them under, so they get their own section.
	// A SponsorID pointing at a row that exists but can't sponsor (not
	// Wix-managed) still renders under that row, flagged, instead.
	Orphans []memberView
	// TotalFamilies and TotalOrphans are the unfiltered counts, so the page
	// can say "showing 2 of 7" when a filter is active.
	TotalFamilies, TotalOrphans int
	Query                       string
	ProblemsOnly                bool
}

// Filtered reports whether a search or the problems-only toggle is narrowing
// the lists.
func (fv familiesView) Filtered() bool {
	return fv.Query != "" || fv.ProblemsOnly
}

// familyView is one sponsor and everyone whose entitlement rides on them.
type familyView struct {
	Sponsor memberView
	// SponsorValid mirrors domain.CanSponsor: false when the row SponsorID
	// points at exists but isn't Wix-managed, so every dependent under it
	// resolves to not entitled (sponsor_missing).
	SponsorValid bool
	Dependents   []familyMember
	Flags        []familyFlag
}

// familyMember is one row under a sponsor.
type familyMember struct {
	memberView
	// Fallback is true for a Wix-managed member with its own (possibly
	// lapsed) order that also carries this SponsorID: it loses access only
	// when both its own order and the sponsor's lapse.
	Fallback bool
	// SponsorsFamily is true when this member is itself the root of another
	// family on the page (only possible for a Fallback member, since a
	// sponsor must be Wix-managed), so the row can link down to it.
	SponsorsFamily bool
}

// familyFlag is a family-level problem shown on the family card's header.
type familyFlag struct {
	Class, Text string
}

// HasProblems reports whether the family needs a look: any family-level flag
// (invalid or unentitled sponsor, plan ending soon) or any member with
// snapshot problems of their own.
func (f familyView) HasProblems() bool {
	if len(f.Flags) > 0 || len(f.Sponsor.Status.Problems) > 0 {
		return true
	}
	for _, d := range f.Dependents {
		if len(d.Status.Problems) > 0 {
			return true
		}
	}
	return false
}

// familyAnchor is the in-page id of a sponsor's family card, used by the
// member detail page's "view family" links.
func familyAnchor(sponsorID string) string {
	return "family-" + sponsorID
}

// familyHref links to a sponsor's family card on /families, or to the
// orphans section when the sponsor row is gone (sponsorExists false).
func familyHref(sponsorID string, sponsorExists bool) string {
	if !sponsorExists {
		return "/families#orphans"
	}
	return "/families#" + familyAnchor(sponsorID)
}

// buildFamilies groups views (as returned by memberViews, already sorted by
// name) into sponsor → dependents trees plus orphans. Pure, so the grouping
// and flagging rules are unit-testable without a server.
func buildFamilies(views []memberView) familiesView {
	byID := make(map[string]memberView, len(views))
	for _, v := range views {
		byID[v.Member.ID] = v
	}
	children := make(map[string][]memberView)
	var fv familiesView
	for _, v := range views {
		sid := v.Member.SponsorID
		if sid == "" {
			continue
		}
		if _, ok := byID[sid]; !ok {
			fv.Orphans = append(fv.Orphans, v)
			continue
		}
		children[sid] = append(children[sid], v)
	}
	// Walk views (not the children map) so families come out in the same
	// name order as everything else.
	for _, v := range views {
		deps := children[v.Member.ID]
		if len(deps) == 0 {
			continue
		}
		f := familyView{Sponsor: v, SponsorValid: domain.CanSponsor(v.Member) == nil}
		for _, d := range deps {
			f.Dependents = append(f.Dependents, familyMember{
				memberView:     d,
				Fallback:       d.Member.ManagedBy != domain.ManagedByFamily,
				SponsorsFamily: len(children[d.Member.ID]) > 0,
			})
		}
		f.Flags = familyFlags(f)
		fv.Families = append(fv.Families, f)
	}
	fv.TotalFamilies, fv.TotalOrphans = len(fv.Families), len(fv.Orphans)
	return fv
}

// familyFlags derives the family card's header warnings from the sponsor's
// row and cached snapshot.
func familyFlags(f familyView) []familyFlag {
	var flags []familyFlag
	sp := f.Sponsor
	if !f.SponsorValid {
		flags = append(flags, familyFlag{"bad", "Sponsor isn't Wix-managed, so dependents aren't covered"})
		return flags
	}
	if sp.HasStatus && !sp.Status.WixEntitled {
		flags = append(flags, familyFlag{"bad", "Sponsor not entitled, so dependents relying on this plan are suspended"})
		return flags
	}
	for _, p := range sp.Status.Problems {
		if p == "wix_ending_soon" {
			text := "Sponsor's plan is ending soon"
			if sp.Status.WixEndDate != nil {
				text = "Sponsor's plan ends " + sp.Status.WixEndDate.Local().Format("2006-01-02")
			}
			flags = append(flags, familyFlag{"warn", text})
		}
	}
	return flags
}

// filter narrows fv in place to families/orphans matching q (case-insensitive
// substring of any member's name or email) and, when problemsOnly, to
// families that need a look. Orphans always count as problems.
func (fv *familiesView) filter(q string, problemsOnly bool) {
	fv.Query, fv.ProblemsOnly = q, problemsOnly
	q = strings.ToLower(q)
	matches := func(v memberView) bool {
		if q == "" {
			return true
		}
		hay := strings.ToLower(v.Member.FirstName + " " + v.Member.LastName + " " +
			v.Member.PersonalEmail + " " + v.Member.GoogleEmail)
		return strings.Contains(hay, q)
	}
	fams := fv.Families[:0:0]
	for _, f := range fv.Families {
		if problemsOnly && !f.HasProblems() {
			continue
		}
		ok := matches(f.Sponsor)
		for _, d := range f.Dependents {
			ok = ok || matches(d.memberView)
		}
		if ok {
			fams = append(fams, f)
		}
	}
	fv.Families = fams
	orphans := fv.Orphans[:0:0]
	for _, o := range fv.Orphans {
		if matches(o) {
			orphans = append(orphans, o)
		}
	}
	fv.Orphans = orphans
}

// orphanCount is the number of members whose SponsorID points at no member
// row at all — the Overview tile's figure, matching /families' orphans
// section.
func orphanCount(members []*domain.Member) int {
	ids := make(map[string]bool, len(members))
	for _, m := range members {
		ids[m.ID] = true
	}
	n := 0
	for _, m := range members {
		if m.SponsorID != "" && !ids[m.SponsorID] {
			n++
		}
	}
	return n
}

// handleFamilies renders /families. Filtering is server-side via ?q= and
// ?problems=1 so a filtered view is bookmarkable; the page's filter form
// re-requests this same route with htmx and swaps just the results.
func (s *Server) handleFamilies(w http.ResponseWriter, r *http.Request) {
	views, err := s.memberViews(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fv := buildFamilies(views)
	fv.filter(strings.TrimSpace(r.URL.Query().Get("q")), r.URL.Query().Get("problems") == "1")
	s.render(w, r, s.FamiliesPage(fv))
}

// memberName is a member's display name, or "(no name)" for a row with
// neither name on file (see the Problems page's "no name on file" section).
func memberName(v memberView) string {
	if n := strings.TrimSpace(v.Member.FirstName + " " + v.Member.LastName); n != "" {
		return n
	}
	return "(no name)"
}

// accessBadge is the (class, text) pill for a member's own Google/UniFi
// access state (Member.Status), shown beside the entitlement badge on
// /families so "entitled but still suspended" (or the reverse) reads as two
// distinct facts rather than two ambiguous "active" pills.
func accessBadge(status string) (class, text string) {
	if status == domain.StatusMemberActive {
		return "ok", "access active"
	}
	return "bad", "access suspended"
}
