// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// Waiver links and exemptions (docs/plans/waivers.md, step 3). They write
// only doorman's own tables (waiver_links, waiver_exemptions); nothing in
// WaiverForever, Wix, or UniFi changes. The member's Waiver status
// and the Problems page catch up on the next sync pass; the confirmation
// says to run a check from the Plan page for that.

// waiverEntryView is one unmatched waiver entry: a waiver whose signer
// matched no member, or a minor listed on one who covers no member.
type waiverEntryView struct {
	WaiverID  string
	MinorName string // "" for the signer
	Signer    string
	Email     string
	SignedAt  time.Time
	Age       string // domain.WaiverAge*
	// Suggestions are members whose name nearly matches, closest first.
	Suggestions []waiverSuggestView
	// FamilySuggestions are active Family-plan sponsors whose household address
	// or last name matched this unmatched adult waiver.
	FamilySuggestions []waiverFamilySuggestView
	// distance is the entry's name distance from the member a link page is
	// for (unused elsewhere).
	distance int
}

type waiverFamilySuggestView struct {
	SponsorID string
	Name      string
	Kind      string // domain.WaiverSuggestFamilyAddress | domain.WaiverSuggestFamilyLastName
}

// Who is the person the entry is for: the minor, or the signer.
func (e waiverEntryView) Who() string {
	if e.MinorName != "" {
		return e.MinorName
	}
	return e.Signer
}

type waiverSuggestView struct {
	MemberID string
	Name     string
}

// waiverLinkView is one of a member's manual waiver links, for the member
// page.
type waiverLinkView struct {
	WaiverID  string
	MinorName string
	Signer    string // "" when the waiver is no longer in the pull
	LinkedBy  string
	LinkedAt  time.Time
}

// unmatchedWaivers builds the unmatched entries from the last pass's
// suggestions and the stored waivers. Links and exemptions made since that
// pass are applied here, so the list is current without waiting for the
// next one: an entry linked by hand is left out, and so is any suggestion of
// a member who is already linked to a waiver or exempt. (An unlink brings an
// entry back only if the last pass listed it.)
func (s *Server) unmatchedWaivers(r *http.Request) ([]waiverEntryView, error) {
	ctx := r.Context()
	ss, err := s.store.ListWaiverSuggestions(ctx)
	if err != nil {
		return nil, err
	}
	if len(ss) == 0 {
		return nil, nil
	}
	snap, err := s.store.LoadWaivers(ctx)
	if err != nil {
		return nil, err
	}
	waivers := make(map[string]domain.Waiver, len(snap.Waivers))
	for _, w := range snap.Waivers {
		waivers[w.ID] = w
	}
	members, err := s.store.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(members))
	for _, m := range members {
		names[m.ID] = strings.TrimSpace(m.FirstName + " " + m.LastName)
	}
	links, err := s.store.ListWaiverLinks(ctx)
	if err != nil {
		return nil, err
	}
	exemptions, err := s.store.ListWaiverExemptions(ctx)
	if err != nil {
		return nil, err
	}
	prompts, err := s.store.ListWaiverPrompts(ctx)
	if err != nil {
		return nil, err
	}
	linkedEntry := map[string]bool{} // waiver id + normalized minor name
	sorted := map[string]bool{}      // members linked or exempt: no longer suggested
	for _, l := range links {
		linkedEntry[l.WaiverID+"\x00"+reconcile.NormName(l.MinorName)] = true
		sorted[l.MemberID] = true
	}
	for _, e := range exemptions {
		sorted[e.MemberID] = true
	}

	var out []waiverEntryView
	index := map[string]int{}
	for _, g := range ss {
		w, ok := waivers[g.WaiverID]
		if !ok || linkedEntry[g.WaiverID+"\x00"+reconcile.NormName(g.MinorName)] {
			continue
		}
		if g.MinorName == "" && prompts[g.WaiverID].Status == domain.WaiverPromptDismissed {
			continue
		}
		key := g.WaiverID + "\x00" + g.MinorName
		i, seen := index[key]
		if !seen {
			i = len(out)
			index[key] = i
			out = append(out, waiverEntryView{
				WaiverID: w.ID, MinorName: g.MinorName, Signer: strings.TrimSpace(w.FirstName + " " + w.LastName),
				Email: w.Email, SignedAt: w.SignedAt, Age: w.Age,
			})
		}
		switch g.Kind {
		case domain.WaiverSuggestName:
			if !sorted[g.MemberID] {
				if name, ok := names[g.MemberID]; ok {
					out[i].Suggestions = append(out[i].Suggestions, waiverSuggestView{MemberID: g.MemberID, Name: name})
				}
			}
		case domain.WaiverSuggestFamilyAddress, domain.WaiverSuggestFamilyLastName:
			if name, ok := names[g.MemberID]; ok {
				out[i].FamilySuggestions = append(out[i].FamilySuggestions, waiverFamilySuggestView{
					SponsorID: g.MemberID, Name: name, Kind: g.Kind,
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		hasI := len(out[i].Suggestions) > 0 || len(out[i].FamilySuggestions) > 0
		hasJ := len(out[j].Suggestions) > 0 || len(out[j].FamilySuggestions) > 0
		if hasI != hasJ {
			return hasI
		}
		return strings.ToLower(out[i].Who()) < strings.ToLower(out[j].Who())
	})
	return out, nil
}

// memberWaiverData loads a member's manual links and exemption for the
// member page.
func (s *Server) memberWaiverData(r *http.Request, memberID string) ([]waiverLinkView, *domain.WaiverExemption, error) {
	ctx := r.Context()
	links, err := s.store.ListWaiverLinks(ctx)
	if err != nil {
		return nil, nil, err
	}
	snap, err := s.store.LoadWaivers(ctx)
	if err != nil {
		return nil, nil, err
	}
	signers := make(map[string]string, len(snap.Waivers))
	for _, w := range snap.Waivers {
		signers[w.ID] = strings.TrimSpace(w.FirstName + " " + w.LastName)
	}
	var out []waiverLinkView
	for _, l := range links {
		if l.MemberID == memberID {
			out = append(out, waiverLinkView{WaiverID: l.WaiverID, MinorName: l.MinorName,
				Signer: signers[l.WaiverID], LinkedBy: l.LinkedBy, LinkedAt: l.LinkedAt})
		}
	}
	exemptions, err := s.store.ListWaiverExemptions(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range exemptions {
		if e.MemberID == memberID {
			return out, &e, nil
		}
	}
	return out, nil, nil
}

// waiverLinkPageView is the "Link a waiver" page for one member.
type waiverLinkPageView struct {
	Member  *domain.Member
	Entries []waiverEntryView
}

// handleWaiverLinkForm lists the unmatched waiver entries a member could be
// linked to: those suggested for them first, then by how close the name is.
func (s *Server) handleWaiverLinkForm(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	m, ok := s.lookupMember(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	entries, err := s.unmatchedWaivers(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	target := reconcile.NormName(m.FirstName + " " + m.LastName)
	for i := range entries {
		entries[i].distance = reconcile.EditDistance(target, reconcile.NormName(entries[i].Who()))
		for _, sg := range entries[i].Suggestions {
			if sg.MemberID == m.ID {
				entries[i].distance = -1
			}
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].distance < entries[j].distance })
	s.render(w, r, s.WaiverLinkPage(waiverLinkPageView{Member: m, Entries: entries}))
}

// waiverReturn is where a waiver action redirects: the Links page when it
// came from there, else the member page.
func waiverReturn(r *http.Request, memberID string) string {
	if r.FormValue("return") == "links" {
		return "/links"
	}
	return "/members/" + memberID
}

// redirectAfterWaiver redirects with a notice (see waiverNotice).
func (s *Server) redirectAfterWaiver(w http.ResponseWriter, r *http.Request, memberID, done string) {
	q := url.Values{"waiver": {done}}
	http.Redirect(w, r, waiverReturn(r, memberID)+"?"+q.Encode(), http.StatusSeeOther)
}

var waiverNoticeText = map[string]string{
	"linked":        "Waiver linked.",
	"family_linked": "Family member added and waiver linked.",
	"unlinked":      "Waiver link removed.",
	"exempted":      "Exempted from the waiver requirement.",
	"unexempted":    "Waiver exemption removed.",
}

// waiverNotice turns redirectAfterWaiver's query into the confirmation shown
// above the page, or "".
func waiverNotice(r *http.Request) string {
	q := r.URL.Query()
	msg, ok := waiverNoticeText[q.Get("waiver")]
	if !ok {
		return ""
	}
	return msg + " The member's Waiver status and the Problems page update on the next sync pass; " +
		"run a check from the Plan page to update them now."
}

// handleWaiverLink links a member to a waiver: as its signer, or (with
// minor_name) as a minor listed on it. The waiver must be in the last good
// pull, and the minor on it. A waiver's signer, or one minor on it, can be
// linked to one member only.
func (s *Server) handleWaiverLink(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	m, ok := s.lookupMember(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	ctx := r.Context()
	waiverID := strings.TrimSpace(r.FormValue("waiver_id"))
	minor := strings.TrimSpace(r.FormValue("minor_name"))
	snap, err := s.store.LoadWaivers(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var wv *domain.Waiver
	for i := range snap.Waivers {
		if snap.Waivers[i].ID == waiverID {
			wv = &snap.Waivers[i]
		}
	}
	if wv == nil {
		http.Error(w, "that waiver isn't in the last pull from WaiverForever (revoked, or the page is stale): reload the page", http.StatusConflict)
		return
	}
	if minor != "" {
		found := false
		for _, mn := range wv.Minors {
			if mn.Name == minor {
				found = true
			}
		}
		if !found {
			http.Error(w, "that waiver doesn't list a minor by that name", http.StatusBadRequest)
			return
		}
	}
	links, err := s.store.ListWaiverLinks(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, l := range links {
		if l.WaiverID == waiverID && l.MemberID != m.ID && reconcile.NormName(l.MinorName) == reconcile.NormName(minor) {
			other := "another member"
			if o, err := s.store.GetByID(ctx, l.MemberID); err == nil {
				other = memberLabel(o)
			}
			http.Error(w, fmt.Sprintf("that waiver entry is already linked to %s: unlink it there first", other), http.StatusConflict)
			return
		}
	}
	actor, _, _ := r.BasicAuth()
	if err := s.store.LinkWaiver(ctx, domain.WaiverLink{MemberID: m.ID, WaiverID: waiverID, MinorName: minor,
		LinkedBy: actor, LinkedAt: s.now()}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.recordAudit(r, "waiver.link", m.ID, fmt.Sprintf("linked %s to %s", memberLabel(m), waiverEntryLabel(wv, minor)))
	_ = s.store.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{
		WaiverID: waiverID, Status: domain.WaiverPromptLinked, ActedBy: actor, ActedAt: s.now(),
	})
	s.redirectAfterWaiver(w, r, m.ID, "linked")
}

// handleWaiverFamilyLink provisions a brand-new family dependent under sponsor
// {id} from an unmatched adult waiver and links the waiver to them.
func (s *Server) handleWaiverFamilyLink(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	sv, ok := s.lookupSponsor(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	ctx := r.Context()
	waiverID := strings.TrimSpace(r.FormValue("waiver_id"))
	snap, err := s.store.LoadWaivers(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var wv *domain.Waiver
	for i := range snap.Waivers {
		if snap.Waivers[i].ID == waiverID {
			wv = &snap.Waivers[i]
		}
	}
	if wv == nil {
		http.Error(w, "that waiver isn't in the last pull from WaiverForever (revoked, or the page is stale): reload the page", http.StatusConflict)
		return
	}
	first, last := wv.FirstName, wv.LastName
	if first == "" {
		first = "(unknown)"
	}
	if last == "" {
		last = "(unknown)"
	}
	dep, err := s.reconciler.Do(ctx, reconcile.ProvisionDependent(reconcile.DependentOptions{
		SponsorID: sv.Member.ID, First: first, Last: last, PersonalEmail: wv.Email, WithUnifi: true,
	}))
	if err != nil {
		if errors.Is(err, reconcile.ErrBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	actor, _, _ := r.BasicAuth()
	now := s.now()
	if err := s.store.LinkWaiver(ctx, domain.WaiverLink{
		MemberID: dep.ID, WaiverID: wv.ID, LinkedBy: actor, LinkedAt: now,
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_ = s.store.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{
		WaiverID: wv.ID, Status: domain.WaiverPromptLinked, ActedBy: actor, ActedAt: now,
	})
	s.recordAudit(r, "member.create_dependent", dep.ID,
		fmt.Sprintf("created family dependent %s from %s, sponsored by %s",
			memberLabel(dep), waiverEntryLabel(wv, ""), memberLabel(sv.Member)))
	s.redirectAfterWaiver(w, r, sv.Member.ID, "family_linked")
}

// waiverEntryLabel describes a waiver (or a minor on it) for the audit log:
// names, id, and signing date only.
func waiverEntryLabel(w *domain.Waiver, minor string) string {
	signer := strings.TrimSpace(w.FirstName + " " + w.LastName)
	desc := fmt.Sprintf("waiver %s signed by %s on %s", w.ID, signer, w.SignedAt.UTC().Format("2006-01-02"))
	if minor != "" {
		return "minor " + minor + " on " + desc
	}
	return desc
}

func (s *Server) handleWaiverUnlink(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	m, ok := s.lookupMember(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	waiverID := strings.TrimSpace(r.FormValue("waiver_id"))
	if waiverID == "" {
		http.Error(w, "waiver_id required", http.StatusBadRequest)
		return
	}
	if err := s.store.UnlinkWaiver(r.Context(), m.ID, waiverID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.recordAudit(r, "waiver.unlink", m.ID, fmt.Sprintf("unlinked waiver %s from %s", waiverID, memberLabel(m)))
	s.redirectAfterWaiver(w, r, m.ID, "unlinked")
}

func (s *Server) handleWaiverExempt(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	m, ok := s.lookupMember(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	reason := strings.Join(strings.Fields(r.FormValue("reason")), " ")
	if reason == "" {
		http.Error(w, "an exemption needs a reason", http.StatusBadRequest)
		return
	}
	actor, _, _ := r.BasicAuth()
	if err := s.store.ExemptFromWaiver(r.Context(), domain.WaiverExemption{MemberID: m.ID, Reason: reason,
		ExemptedBy: actor, ExemptedAt: s.now()}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.recordAudit(r, "waiver.exempt", m.ID, fmt.Sprintf("exempted %s from the waiver requirement: %s", memberLabel(m), reason))
	s.redirectAfterWaiver(w, r, m.ID, "exempted")
}

func (s *Server) handleWaiverUnexempt(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	m, ok := s.lookupMember(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if err := s.store.RemoveWaiverExemption(r.Context(), m.ID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.recordAudit(r, "waiver.unexempt", m.ID, fmt.Sprintf("removed %s's waiver exemption", memberLabel(m)))
	s.redirectAfterWaiver(w, r, m.ID, "unexempted")
}
