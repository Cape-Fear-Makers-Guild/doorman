// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package sandbox

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/fakes"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
	"github.com/google/uuid"
	admin "google.golang.org/api/admin/directory/v1"
)

// state is a scenario expanded into the fakes' world, plus the member rows to
// preload. It is plain data: World copies it into the live fakes.
type state struct {
	orders      []domain.Order
	wixMembers  map[string]wix.Member
	googleUsers []*admin.User
	doorUsers   []unifi.User
	groups      []fakes.Group
	policies    map[string]string
	members     []domain.Member
	waivers     []waiverforever.Waiver
	doorPINs    map[string]string // user id -> PIN, for PersonUnifi.PIN
}

// expand turns a scenario into state, resolving relative dates against now
// and the defaults in settings (already withDefaults). It checks references
// (groups, sponsors) and duplicate ids, so a broken scenario fails at startup.
func expand(sc *Scenario, set Settings, now time.Time) (*state, error) {
	st := &state{
		wixMembers: map[string]wix.Member{},
		policies:   map[string]string{set.BaseAccessPolicyID: DefaultPolicyName},
		doorPINs:   map[string]string{},
	}
	for _, p := range sc.Unifi.Policies {
		st.policies[p.ID] = p.Name
	}

	// Groups first: people refer to them by name.
	groupByName := map[string]int{}
	for _, g := range sc.Unifi.Groups {
		if g.Name == "" {
			return nil, fmt.Errorf("unifi group with no name")
		}
		if _, dup := groupByName[strings.ToLower(g.Name)]; dup {
			return nil, fmt.Errorf("unifi group %q declared twice", g.Name)
		}
		id := g.ID
		if id == "" {
			id = "group-" + slug(g.Name)
		}
		var pol []string
		if g.Role {
			pol = append(pol, set.BaseAccessPolicyID)
		}
		pol = append(pol, g.Policies...)
		groupByName[strings.ToLower(g.Name)] = len(st.groups)
		st.groups = append(st.groups, fakes.Group{
			UserGroup: unifi.UserGroup{ID: id, Name: g.Name, FullName: g.Name},
			PolicyIDs: pol,
		})
	}
	joinGroups := func(who, userID string, names []string) error {
		for _, n := range names {
			i, ok := groupByName[strings.ToLower(n)]
			if !ok {
				return fmt.Errorf("%s: unknown unifi group %q (declare it under unifi.groups)", who, n)
			}
			st.groups[i].UserIDs = append(st.groups[i].UserIDs, userID)
		}
		return nil
	}

	endDate := func(days *int, status string) *time.Time {
		if days != nil {
			t := now.AddDate(0, 0, *days)
			return &t
		}
		if status == string(domain.StatusCanceled) || status == string(domain.StatusEnded) {
			t := now.AddDate(0, 0, -30)
			return &t
		}
		return nil
	}

	// Raw sections.
	for _, m := range sc.Wix.Members {
		st.wixMembers[m.ID] = wix.Member{ID: m.ID, FirstName: m.First, LastName: m.Last, LoginEmail: m.Email}
	}
	for _, o := range sc.Wix.Orders {
		status := strings.ToUpper(o.Status)
		ord := domain.Order{ID: o.ID, SubscriptionID: o.SubscriptionID, Status: domain.OrderStatus(status),
			PlanName: o.Plan, BuyerMemberID: o.Buyer, EndDate: endDate(o.EndsInDays, status)}
		if o.EndDate != nil {
			t := *o.EndDate
			ord.EndDate = &t
		}
		if ord.SubscriptionID == "" {
			ord.SubscriptionID = "sub-" + o.ID
		}
		st.orders = append(st.orders, ord)
	}
	for _, g := range sc.Google.Users {
		id := g.ID
		if id == "" {
			id = "gid-" + g.Email
		}
		st.googleUsers = append(st.googleUsers, googleUser(id, g.Email, g.First, g.Last, g.RecoveryEmail, g.Suspended))
	}
	for _, u := range sc.Unifi.Users {
		du, err := doorUser(u.ID, u.First, u.Last, u.Email, u.Status, u.Access, u.Policies)
		if err != nil {
			return nil, fmt.Errorf("unifi user %s: %w", u.ID, err)
		}
		st.doorUsers = append(st.doorUsers, du)
		if err := joinGroups("unifi user "+u.ID, u.ID, u.Groups); err != nil {
			return nil, err
		}
	}
	memberIDs := map[string]string{} // scenario member id or person key -> row id
	for _, r := range sc.Members {
		m := memberFromRow(r)
		if r.ID != "" {
			memberIDs[r.ID] = m.ID
		}
		st.members = append(st.members, m)
	}

	// People.
	keys := map[string]bool{}
	type pending struct {
		idx     int
		sponsor string
		who     string
	}
	var sponsors []pending
	for _, p := range sc.People {
		key := p.Key
		if key == "" {
			key = slug(p.First + "-" + p.Last)
		}
		who := fmt.Sprintf("person %q", key)
		if key == "" {
			return nil, fmt.Errorf("a person has no name and no key")
		}
		if keys[key] {
			return nil, fmt.Errorf("%s appears twice (give one a distinct key)", who)
		}
		keys[key] = true
		email := p.Email
		if email == "" {
			email = slug(p.First) + "." + slug(p.Last) + "@example.com"
		}

		var (
			wixID, plan, googleEmail, googleID, unifiID string
		)
		if w := p.Wix; w != nil {
			wixID = "wix-" + key
			plan = w.Plan
			if plan == "" {
				plan = "Maker Membership"
			}
			st.wixMembers[wixID] = wix.Member{ID: wixID, FirstName: p.First, LastName: p.Last, LoginEmail: email,
				Contacts: append([]string(nil), w.Contacts...)}
			status := strings.ToUpper(w.Status)
			if status == "" {
				status = string(domain.StatusActive)
			}
			if status != "NONE" {
				if !validOrderStatus(status) {
					return nil, fmt.Errorf("%s: unknown wix status %q", who, w.Status)
				}
				st.orders = append(st.orders, domain.Order{
					ID: "order-" + key, SubscriptionID: "sub-" + key, Status: domain.OrderStatus(status),
					PlanName: plan, BuyerMemberID: wixID, EndDate: endDate(w.EndsInDays, status),
				})
			}
		}
		if g := p.Google; g != nil {
			googleEmail = g.Email
			if googleEmail == "" {
				googleEmail = defaultGoogleEmail(p.First, p.Last, set.WorkspaceDomain)
			}
			googleID = "gid-" + key
			st.googleUsers = append(st.googleUsers, googleUser(googleID, googleEmail, p.First, p.Last, email, g.Suspended))
		}
		if u := p.Unifi; u != nil {
			unifiID = "uid-" + key
			doorEmail := email
			switch u.Email {
			case "":
			case "-":
				doorEmail = ""
			default:
				doorEmail = u.Email
			}
			var pol []string
			if !u.NoPolicy {
				pol = []string{set.BaseAccessPolicyID}
			}
			access := u.Access
			if u.PIN != "" {
				if pin, ok := waiverforever.NormalizePIN(u.PIN); !ok || pin != u.PIN {
					return nil, fmt.Errorf("%s: unifi pin %q: want six digits", who, u.PIN)
				}
				if access != "" && access != "pin" {
					return nil, fmt.Errorf("%s: unifi pin with access %q: a pin means access \"pin\"", who, access)
				}
				for id, have := range st.doorPINs {
					if have == u.PIN {
						return nil, fmt.Errorf("%s: unifi pin %s is already %s's", who, u.PIN, id)
					}
				}
				st.doorPINs[unifiID] = u.PIN
			}
			du, err := doorUser(unifiID, p.First, p.Last, doorEmail, u.Status, access, pol)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", who, err)
			}
			st.doorUsers = append(st.doorUsers, du)
			if err := joinGroups(who, unifiID, u.Groups); err != nil {
				return nil, err
			}
		}
		if wv := p.Waiver; wv != nil {
			w, err := scenarioWaiver(key, p, email, *wv, now)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", who, err)
			}
			st.waivers = append(st.waivers, w)
		}
		if mb := p.Member; mb != nil {
			managed := mb.ManagedBy
			if managed == "" {
				managed = domain.ManagedByManual
				if p.Wix != nil {
					managed = domain.ManagedByWix
				}
			}
			switch managed {
			case domain.ManagedByWix, domain.ManagedByManual, domain.ManagedByFamily, domain.ManagedByUnifi:
			default:
				return nil, fmt.Errorf("%s: unknown managed_by %q", who, managed)
			}
			status := mb.Status
			if status == "" {
				status = domain.StatusMemberActive
			}
			if status != domain.StatusMemberActive && status != domain.StatusMemberSuspended {
				return nil, fmt.Errorf("%s: member status %q: want active or suspended", who, status)
			}
			m := domain.Member{
				ID: uuid.NewString(), WixMemberID: wixID, FirstName: p.First, LastName: p.Last,
				PersonalEmail: email, PlanName: plan, ManagedBy: managed, Status: status,
				WelcomeSent: !mb.WelcomePending,
			}
			unlinked := map[string]bool{}
			for _, u := range mb.Unlinked {
				unlinked[strings.ToLower(u)] = true
			}
			if googleEmail != "" && !unlinked["google"] {
				m.GoogleEmail, m.GoogleUserID = googleEmail, googleID
			}
			if unifiID != "" && !unlinked["unifi"] {
				m.UnifiUserID = unifiID
			}
			memberIDs[key] = m.ID
			if mb.Sponsor != "" {
				sponsors = append(sponsors, pending{idx: len(st.members), sponsor: mb.Sponsor, who: who})
			}
			st.members = append(st.members, m)
		}
	}
	for _, sp := range sponsors {
		id, ok := memberIDs[sp.sponsor]
		if !ok {
			return nil, fmt.Errorf("%s: sponsor %q is not a person with a member block", sp.who, sp.sponsor)
		}
		st.members[sp.idx].SponsorID = id
	}
	// Raw rows' sponsor ids name other raw rows (or people).
	for i := range st.members {
		if sid := st.members[i].SponsorID; sid != "" {
			if mapped, ok := memberIDs[sid]; ok {
				st.members[i].SponsorID = mapped
			}
		}
	}
	return st, nil
}

// scenarioWaiver builds a person's waiver, dating it relative to now.
func scenarioWaiver(key string, p Person, email string, wv PersonWaiver, now time.Time) (waiverforever.Waiver, error) {
	status := strings.ToLower(wv.Status)
	switch status {
	case "":
		status = waiverforever.StatusApproved
	case waiverforever.StatusApproved, waiverforever.StatusPending, waiverforever.StatusRevoked:
	default:
		return waiverforever.Waiver{}, fmt.Errorf("waiver status %q: want approved, pending, or revoked", wv.Status)
	}
	daysAgo, age := 30, 30
	if wv.SignedDaysAgo != nil {
		daysAgo = *wv.SignedDaysAgo
	}
	if wv.Age != nil {
		age = *wv.Age
	}
	signed := now.AddDate(0, 0, -daysAgo)
	w := waiverforever.Waiver{
		ID: "waiver-" + key, TrackingID: "trk-" + key, Status: status,
		First: p.First, Last: p.Last, Email: email, PIN: wv.PIN,
		Address: waiverforever.Address{Line1: wv.Address},
	}
	if status == waiverforever.StatusApproved {
		w.SignedAt = signed
	}
	if wv.First != "" {
		w.First = wv.First
	}
	if wv.Last != "" {
		w.Last = wv.Last
	}
	if wv.Email != "" {
		w.Email = wv.Email
	}
	switch wv.DOB {
	case "":
		// Born a month before their birthday so the age is exact on the day
		// of signing: `age` years and about 30 days old.
		w.DOB = dateOf(signed.AddDate(-age, -1, 0))
	case "unreadable":
	default:
		return waiverforever.Waiver{}, fmt.Errorf("waiver dob %q: want \"\" or \"unreadable\"", wv.DOB)
	}
	for _, m := range wv.Minors {
		w.Minors = append(w.Minors, waiverforever.Minor{First: m.First, Last: m.Last,
			DOB: dateOf(now.AddDate(-m.Age, -1, 0))})
	}
	return w, nil
}

func dateOf(t time.Time) waiverforever.Date {
	return waiverforever.Date{Year: t.Year(), Month: t.Month(), Day: t.Day(), OK: true}
}

func memberFromRow(r MemberRow) domain.Member {
	id := r.ID
	if id == "" || uuid.Validate(id) != nil {
		id = uuid.NewString()
	}
	status := r.Status
	if status == "" {
		status = domain.StatusMemberActive
	}
	return domain.Member{
		ID: id, WixMemberID: r.WixMemberID, GoogleEmail: r.GoogleEmail, GoogleUserID: r.GoogleUserID,
		UnifiUserID: r.UnifiUserID, FirstName: r.First, LastName: r.Last, PersonalEmail: r.PersonalEmail,
		PlanName: r.PlanName, ManagedBy: r.ManagedBy, SponsorID: r.SponsorID, GoogleFromRole: r.GoogleFromRole,
		Status: status, WelcomeSent: !r.WelcomePending,
	}
}

func googleUser(id, email, first, last, recovery string, suspended bool) *admin.User {
	return &admin.User{
		Id: id, PrimaryEmail: email, RecoveryEmail: recovery, Suspended: suspended,
		Name: &admin.UserName{GivenName: first, FamilyName: last, FullName: strings.TrimSpace(first + " " + last)},
	}
}

// doorUser builds a UniFi user. access is "pin" (default), "nfc",
// "touch_pass", or "none".
func doorUser(id, first, last, email, status, access string, policies []string) (unifi.User, error) {
	status = strings.ToUpper(status)
	if status == "" {
		status = unifi.StatusActive
	}
	if status != unifi.StatusActive && status != unifi.StatusDeactivated {
		return unifi.User{}, fmt.Errorf("unifi status %q: want ACTIVE or DEACTIVATED", status)
	}
	u := unifi.User{
		ID: id, FirstName: first, LastName: last, FullName: strings.TrimSpace(first + " " + last),
		Email: email, Status: status, AccessPolicyIDs: append([]string(nil), policies...),
	}
	switch strings.ToLower(access) {
	case "", "pin":
		u.PINCode = json.RawMessage(`{"token":"sandbox"}`)
	case "nfc":
		u.NFCCards = []unifi.NFCCard{{ID: "card-" + id, Token: "sandbox", Type: "ua_card", Status: "ACTIVE"}}
	case "touch_pass":
		u.TouchPass = &unifi.TouchPass{ID: "tp-" + id, Status: "ACTIVE"}
	case "none":
	default:
		return unifi.User{}, fmt.Errorf("access %q: want pin, nfc, touch_pass, or none", access)
	}
	return u, nil
}

func validOrderStatus(s string) bool {
	switch domain.OrderStatus(s) {
	case domain.StatusActive, domain.StatusCanceled, domain.StatusPaused, domain.StatusEnded,
		domain.StatusDraft, domain.StatusPending:
		return true
	}
	return false
}

// defaultGoogleEmail is the "flast@domain" shape doorman itself generates.
func defaultGoogleEmail(first, last, domainName string) string {
	f := slug(first)
	if f != "" {
		f = f[:1]
	}
	return strings.ReplaceAll(f+slug(last), "-", "") + "@" + domainName
}

// slug lowercases s and keeps letters and digits, joining runs of anything
// else with a single dash.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) && r < unicode.MaxASCII || unicode.IsDigit(r) {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimSuffix(b.String(), "-")
}
