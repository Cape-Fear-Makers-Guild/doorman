// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sandbox runs doorman against fake Wix, Google Workspace, UniFi
// Access, and Discord (issue #145). A Scenario describes the fake world; World
// holds it, live, in the shared fakes (internal/fakes) the reconcile engine is
// wired to, along with a fake clock, failure injection, and outboxes for what
// the fakes would have sent. The /sandbox dashboard page changes the world
// between passes through World's web.Sandbox implementation.
//
// Only `doorman serve --sandbox` in a binary built with -tags sandbox uses
// this package (see internal/cli/sandbox_on.go), so a production build
// doesn't contain it.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/fakes"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
	"google.golang.org/api/googleapi"
)

// callLogSize is how many fake calls the /sandbox page keeps.
const callLogSize = 300

// World is the live fake world.
type World struct {
	Name     string
	Scenario *Scenario
	Settings Settings // with defaults applied
	Clock    *Clock
	Calls    *fakes.CallLog

	Wix    *fakes.Wix
	Google *fakes.Directory
	Mail   *fakes.Mailer
	Door   *fakes.Door
	// Waivers is the fake WaiverForever. The engine is wired to it only
	// when WaiversOn.
	Waivers *fakes.Waivers

	log *slog.Logger

	mu      sync.Mutex
	faults  map[string]string // system -> mode; absent means "ok"
	discord []discordMessage
	seq     int
	// members are the scenario's rows to preload (see Preload).
	members []domain.Member
	// discordCmd runs a simulated /doorman command; set by the CLI once the
	// offline bot exists (see SetDiscord).
	discordCmd func(ctx context.Context, command string) error
}

// New builds a world from a scenario. name is how the /sandbox page refers to
// it (the scenario's name or path).
func New(name string, sc *Scenario, log *slog.Logger) (*World, error) {
	if log == nil {
		log = slog.Default()
	}
	w := &World{
		Name:     name,
		Scenario: sc,
		Settings: sc.Settings.withDefaults(),
		Clock:    NewClock(sc.StartTime()),
		log:      log,
		faults:   map[string]string{},
	}
	w.Calls = fakes.NewCallLog(callLogSize, w.Clock.Now)
	w.Wix = &fakes.Wix{Strict: true, Hook: w.hook, Log: w.Calls}
	w.Google = &fakes.Directory{Strict: true, Hook: w.hook, Log: w.Calls}
	w.Mail = &fakes.Mailer{Now: w.Clock.Now, Hook: w.hook, Log: w.Calls}
	w.Door = &fakes.Door{Strict: true, Hook: w.hook, Log: w.Calls, NewID: w.newDoorID}
	w.Waivers = &fakes.Waivers{Hook: w.hook, Log: w.Calls}
	if err := w.load(); err != nil {
		return nil, err
	}
	return w, nil
}

// load (re)builds the fakes' state from the scenario, in place: the engine
// holds pointers to these fakes, so they're refilled rather than replaced.
func (w *World) load() error {
	st, err := expand(w.Scenario, w.Settings, w.Clock.Now())
	if err != nil {
		return fmt.Errorf("sandbox scenario %s: %w", w.Name, err)
	}
	w.Wix.Mu.Lock()
	w.Wix.Orders, w.Wix.Members, w.Wix.ZeroOrders = st.orders, st.wixMembers, false
	w.Wix.Mu.Unlock()

	w.Google.Mu.Lock()
	w.Google.Users = st.googleUsers
	w.Google.Created, w.Google.Suspended, w.Google.Reactivated, w.Google.PwReset = nil, nil, nil, nil
	w.Google.Mu.Unlock()

	w.Mail.Mu.Lock()
	w.Mail.Sent, w.Mail.Outbox = nil, nil
	w.Mail.Mu.Unlock()

	w.Door.Mu.Lock()
	w.Door.Users, w.Door.Groups, w.Door.KnownPolicies = st.doorUsers, st.groups, st.policies
	w.Door.Created, w.Door.Policies, w.Door.Deactivated, w.Door.Reactivated = nil, nil, nil, nil
	w.Door.EmailUpdates, w.Door.Ensured, w.Door.PolicyChecks = nil, nil, 0
	w.Door.PINs, w.Door.PINsSet = st.doorPINs, nil
	w.Door.Mu.Unlock()

	w.Waivers.Mu.Lock()
	w.Waivers.Waivers, w.Waivers.Shrink = st.waivers, false
	w.Waivers.Mu.Unlock()

	w.mu.Lock()
	w.members = st.members
	w.faults = map[string]string{}
	w.discord = nil
	w.mu.Unlock()
	return nil
}

// Preload writes the scenario's member rows into st, but only into an empty
// database: rows on top of existing ones would collide with whatever is
// already there. It returns how many rows it wrote.
func (w *World) Preload(ctx context.Context, st store.Store) (int, error) {
	w.mu.Lock()
	rows := append([]domain.Member(nil), w.members...)
	w.mu.Unlock()
	if len(rows) == 0 {
		return 0, nil
	}
	existing, err := st.ListAll(ctx)
	if err != nil {
		return 0, err
	}
	if len(existing) > 0 {
		w.log.Warn("sandbox: database already has members; the scenario's member rows were not loaded",
			"existing", len(existing), "scenario_rows", len(rows))
		return 0, nil
	}
	for i := range rows {
		m := rows[i]
		if err := st.Upsert(ctx, &m); err != nil {
			return i, fmt.Errorf("preload member %s %s: %w", m.FirstName, m.LastName, err)
		}
	}
	return len(rows), nil
}

// WaiversOn reports whether the engine should pull waivers from the fake
// WaiverForever: the scenario's waivers setting, or else whether any person
// has a waiver.
func (w *World) WaiversOn() bool {
	if w.Settings.Waivers != nil {
		return *w.Settings.Waivers
	}
	for _, p := range w.Scenario.People {
		if p.Waiver != nil {
			return true
		}
	}
	return false
}

func (w *World) newDoorID(string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return fmt.Sprintf("uid-new-%04d", w.seq)
}

func (w *World) nextSeq() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return w.seq
}

// ---------------------------------------------------------------- faults ----

// faultModes lists each system's failure modes, in the order the page offers
// them. "ok" is always first.
var faultModes = []struct {
	system, label string
	modes         [][2]string // value, label
}{
	{"wix", "Wix", [][2]string{{"ok", "working"}, {"zero_orders", "returns zero orders"}, {"error", "500 on every call"}}},
	{"google", "Google", [][2]string{{"ok", "working"}, {"conflict", "409 on every create"}, {"error", "503 on every call"}}},
	{"unifi", "UniFi", [][2]string{{"ok", "working"}, {"down", "unreachable"}, {"error", "500 on every call"}}},
	{"mail", "Welcome email", [][2]string{{"ok", "working"}, {"error", "every send fails"}}},
	{"waiverforever", "WaiverForever", [][2]string{{"ok", "working"}, {"shrink", "returns one waiver"}, {"error", "500 on every call"}}},
}

// SetFault sets a system's failure mode.
func (w *World) SetFault(system, mode string) error {
	for _, f := range faultModes {
		if f.system != system {
			continue
		}
		for _, m := range f.modes {
			if m[0] == mode {
				w.mu.Lock()
				if mode == "ok" {
					delete(w.faults, system)
				} else {
					w.faults[system] = mode
				}
				w.mu.Unlock()
				if system == "wix" {
					w.Wix.Mu.Lock()
					w.Wix.ZeroOrders = mode == "zero_orders"
					w.Wix.Mu.Unlock()
				}
				if system == "waiverforever" {
					w.Waivers.Mu.Lock()
					w.Waivers.Shrink = mode == "shrink"
					w.Waivers.Mu.Unlock()
				}
				return nil
			}
		}
		return fmt.Errorf("unknown failure mode %q for %s", mode, system)
	}
	return fmt.Errorf("unknown system %q", system)
}

func (w *World) fault(system string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if m, ok := w.faults[system]; ok {
		return m
	}
	return "ok"
}

// hook is every fake's Hook: it fails calls per the injected failure modes.
// op is "<system>.<Method>".
func (w *World) hook(op string) error {
	system, method, _ := strings.Cut(op, ".")
	switch w.fault(system) {
	case "error":
		switch system {
		case "wix":
			return &wix.APIError{Op: method, Status: http.StatusInternalServerError, Body: "sandbox: injected failure"}
		case "google", "mail":
			return &googleapi.Error{Code: http.StatusServiceUnavailable, Message: "sandbox: injected failure"}
		case "unifi":
			return &unifi.APIError{Op: method, Status: http.StatusInternalServerError, Code: "CODE_SYSTEM_ERROR", Body: "sandbox: injected failure"}
		case "waiverforever":
			return &waiverforever.APIError{Op: method, Status: http.StatusInternalServerError, Body: "sandbox: injected failure"}
		}
	case "conflict":
		if method == "CreateUser" {
			return &googleapi.Error{Code: http.StatusConflict, Message: "Entity already exists. (sandbox: injected)"}
		}
	case "down":
		return errors.New("dial tcp 192.0.2.1:12445: connect: connection refused (sandbox: injected)")
	}
	return nil
}

// --------------------------------------------------------------- controls ----

// Signup adds a Wix member with an ACTIVE order: a new member signing up.
// endsInDays nil means open-ended.
func (w *World) Signup(first, last, email, plan string, endsInDays *int) (string, error) {
	if strings.TrimSpace(first) == "" {
		return "", errors.New("a sign-up needs a first name")
	}
	if email == "" {
		email = slug(first) + "." + slug(last) + "@example.com"
	}
	if plan == "" {
		plan = "Maker Membership"
	}
	n := w.nextSeq()
	id := fmt.Sprintf("wix-signup-%d", n)
	var end *time.Time
	if endsInDays != nil {
		t := w.Clock.Now().AddDate(0, 0, *endsInDays)
		end = &t
	}
	w.Wix.Mu.Lock()
	defer w.Wix.Mu.Unlock()
	if w.Wix.Members == nil {
		w.Wix.Members = map[string]wix.Member{}
	}
	w.Wix.Members[id] = wix.Member{ID: id, FirstName: first, LastName: last, LoginEmail: email}
	w.Wix.Orders = append(w.Wix.Orders, domain.Order{
		ID: fmt.Sprintf("order-signup-%d", n), SubscriptionID: fmt.Sprintf("sub-signup-%d", n),
		Status: domain.StatusActive, PlanName: plan, BuyerMemberID: id, EndDate: end,
	})
	return fmt.Sprintf("%s %s signed up on Wix (%s)", first, last, plan), nil
}

// SetOrder changes a Wix order's status and end date.
func (w *World) SetOrder(orderID, status string, endsInDays *int) (string, error) {
	status = strings.ToUpper(status)
	if !validOrderStatus(status) {
		return "", fmt.Errorf("unknown order status %q", status)
	}
	w.Wix.Mu.Lock()
	defer w.Wix.Mu.Unlock()
	for i := range w.Wix.Orders {
		o := &w.Wix.Orders[i]
		if o.ID != orderID {
			continue
		}
		o.Status = domain.OrderStatus(status)
		o.EndDate = nil
		end := "open-ended"
		if endsInDays != nil {
			t := w.Clock.Now().AddDate(0, 0, *endsInDays)
			o.EndDate = &t
			end = "ending " + t.Format("2006-01-02")
		}
		return fmt.Sprintf("order %s is now %s, %s", orderID, status, end), nil
	}
	return "", fmt.Errorf("no Wix order %q", orderID)
}

// SetOrderStatus changes a Wix order's status, keeping its end date.
func (w *World) SetOrderStatus(orderID, status string) (string, error) {
	status = strings.ToUpper(status)
	if !validOrderStatus(status) {
		return "", fmt.Errorf("unknown order status %q", status)
	}
	w.Wix.Mu.Lock()
	defer w.Wix.Mu.Unlock()
	for i := range w.Wix.Orders {
		if w.Wix.Orders[i].ID == orderID {
			w.Wix.Orders[i].Status = domain.OrderStatus(status)
			return fmt.Sprintf("order %s is now %s", orderID, status), nil
		}
	}
	return "", fmt.Errorf("no Wix order %q", orderID)
}

// Overdue lists the ACTIVE orders whose end date the clock has passed. Real
// Wix would by now have renewed them (a new end date) or not (the order ends);
// the sandbox can't guess which, so it leaves them ACTIVE, which doorman
// treats as entitled, until someone decides on the /sandbox page (see
// ResolveOverdue).
func (w *World) Overdue() []domain.Order {
	now := w.Clock.Now()
	w.Wix.Mu.Lock()
	defer w.Wix.Mu.Unlock()
	var out []domain.Order
	for _, o := range sortedOrders(w.Wix.Orders, w.Wix.Members) {
		if o.Status == domain.StatusActive && o.EndDate != nil && !o.EndDate.After(now) {
			out = append(out, o)
		}
	}
	return out
}

// ResolveOverdue settles overdue orders (orderID, or every overdue order when
// orderID is empty):
//
//   - "renew-month" / "renew-year": the member renewed. The end date moves
//     forward a month (or a year) at a time until it's in the future again.
//   - "cancel": the member didn't renew. The order becomes CANCELED with its
//     end date kept, so doorman sees the paid-through date has passed and
//     the member lapses on the next pass.
func (w *World) ResolveOverdue(orderID, choice string) (string, error) {
	now := w.Clock.Now()
	w.Wix.Mu.Lock()
	defer w.Wix.Mu.Unlock()
	var names []string
	for i := range w.Wix.Orders {
		o := &w.Wix.Orders[i]
		if orderID != "" && o.ID != orderID {
			continue
		}
		if o.Status != domain.StatusActive || o.EndDate == nil || o.EndDate.After(now) {
			if orderID != "" {
				return "", fmt.Errorf("order %s isn't past its end date any more", orderID)
			}
			continue
		}
		switch choice {
		case "renew-month", "renew-year":
			end := *o.EndDate
			for !end.After(now) {
				if choice == "renew-year" {
					end = end.AddDate(1, 0, 0)
				} else {
					end = end.AddDate(0, 1, 0)
				}
			}
			o.EndDate = &end
		case "cancel":
			o.Status = domain.StatusCanceled
		default:
			return "", fmt.Errorf("unknown choice %q", choice)
		}
		m := w.Wix.Members[o.BuyerMemberID]
		names = append(names, strings.TrimSpace(m.FirstName+" "+m.LastName))
	}
	if len(names) == 0 {
		return "", errors.New("no orders are past their end date")
	}
	who := strings.Join(names, ", ")
	switch choice {
	case "cancel":
		return who + ": canceled; they lapse on the next pass", nil
	case "renew-year":
		return who + ": renewed for a year", nil
	default:
		return who + ": renewed for a month", nil
	}
}

// AddGoogle adds a Workspace account doorman didn't create.
func (w *World) AddGoogle(first, last, email string) (string, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "", errors.New("a Workspace account needs an email")
	}
	w.Google.Mu.Lock()
	defer w.Google.Mu.Unlock()
	for _, u := range w.Google.Users {
		if strings.EqualFold(u.PrimaryEmail, email) {
			return "", fmt.Errorf("%s already exists", email)
		}
	}
	w.Google.Users = append(w.Google.Users, googleUser(fmt.Sprintf("gid-added-%d", w.nextSeq()), email, first, last, "", false))
	return "added Workspace account " + email, nil
}

// SetGoogleSuspended suspends or unsuspends a Workspace account.
func (w *World) SetGoogleSuspended(email string, suspended bool) (string, error) {
	w.Google.Mu.Lock()
	defer w.Google.Mu.Unlock()
	for _, u := range w.Google.Users {
		if strings.EqualFold(u.PrimaryEmail, email) {
			u.Suspended = suspended
			if suspended {
				return email + " suspended in Google", nil
			}
			return email + " unsuspended in Google", nil
		}
	}
	return "", fmt.Errorf("no Workspace account %q", email)
}

// AddDoor adds a door user doorman didn't create, optionally in a group.
func (w *World) AddDoor(first, last, email, groupID string) (string, error) {
	if strings.TrimSpace(first) == "" {
		return "", errors.New("a door user needs a first name")
	}
	id := fmt.Sprintf("uid-added-%04d", w.nextSeq())
	u, _ := doorUser(id, first, last, email, unifi.StatusActive, "pin", nil)
	w.Door.Mu.Lock()
	defer w.Door.Mu.Unlock()
	w.Door.Users = append(w.Door.Users, u)
	if groupID != "" {
		g := w.groupLocked(groupID)
		if g == nil {
			return "", fmt.Errorf("no group %q", groupID)
		}
		g.UserIDs = append(g.UserIDs, id)
		return fmt.Sprintf("added door user %s %s to %s", first, last, g.Name), nil
	}
	return fmt.Sprintf("added door user %s %s", first, last), nil
}

// SetDoorStatus activates or deactivates a door user, as someone in the UniFi
// console would.
func (w *World) SetDoorStatus(id, status string) (string, error) {
	status = strings.ToUpper(status)
	if status != unifi.StatusActive && status != unifi.StatusDeactivated {
		return "", fmt.Errorf("unknown door status %q", status)
	}
	w.Door.Mu.Lock()
	defer w.Door.Mu.Unlock()
	for i := range w.Door.Users {
		if w.Door.Users[i].ID == id {
			w.Door.Users[i].Status = status
			return fmt.Sprintf("door user %s is now %s", w.Door.Users[i].FullName, status), nil
		}
	}
	return "", fmt.Errorf("no door user %q", id)
}

// ToggleGroup adds a door user to a group, or removes them if already in it.
func (w *World) ToggleGroup(userID, groupID string) (string, error) {
	w.Door.Mu.Lock()
	defer w.Door.Mu.Unlock()
	g := w.groupLocked(groupID)
	if g == nil {
		return "", fmt.Errorf("no group %q", groupID)
	}
	for i, id := range g.UserIDs {
		if id == userID {
			g.UserIDs = append(g.UserIDs[:i:i], g.UserIDs[i+1:]...)
			return fmt.Sprintf("removed %s from %s", userID, g.Name), nil
		}
	}
	g.UserIDs = append(g.UserIDs, userID)
	return fmt.Sprintf("added %s to %s", userID, g.Name), nil
}

func (w *World) groupLocked(id string) *fakes.Group {
	for i := range w.Door.Groups {
		if w.Door.Groups[i].ID == id {
			return &w.Door.Groups[i]
		}
	}
	return nil
}

// Reset puts the fake world back the way the scenario describes it and
// clears the outboxes and call log. The clock and the database are left
// alone.
func (w *World) Reset() error {
	if err := w.load(); err != nil {
		return err
	}
	w.Calls.Clear()
	return nil
}

// ------------------------------------------------------------- ordering ----

// sortedOrders returns the orders sorted by buyer name.
func sortedOrders(orders []domain.Order, members map[string]wix.Member) []domain.Order {
	out := append([]domain.Order(nil), orders...)
	name := func(o domain.Order) string {
		m := members[o.BuyerMemberID]
		return strings.ToLower(m.FirstName + " " + m.LastName)
	}
	sort.SliceStable(out, func(i, j int) bool { return name(out[i]) < name(out[j]) })
	return out
}
