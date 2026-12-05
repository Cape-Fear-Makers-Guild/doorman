// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package fakes holds stateful, in-memory stand-ins for Wix, Google Workspace
// (directory + welcome mailer), UniFi Access, and WaiverForever. They satisfy the reconcile
// engine's consumer-defined interfaces (reconcile.WixClient, Directory,
// Mailer, DoorAccess) and are shared by the engine's unit tests and by
// sandbox mode (internal/sandbox), so both exercise one implementation.
//
// Each fake keeps two kinds of state:
//
//   - The world: the orders, accounts, and door users a real system would
//     hold. Mutating calls change it (CreateUser adds a user, Deactivate
//     flips its status, and so on), so a later read sees the change.
//   - Recorders (Created, Suspended, Deactivated, …): what was called, in
//     order, for tests to assert on. They never feed back into reads.
//
// By default a fake is lenient, the way unit tests want it: acting on an id or
// email it has never heard of succeeds. Strict makes it behave like the real
// API instead — 404 for an unknown id, 409 for a duplicate create — which is
// what sandbox mode sets.
//
// Hook, when set, runs before every call and can fail it (sandbox mode's
// failure injection). Log, when set, receives one entry per call.
package fakes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
)

// Call is one recorded call to a fake.
type Call struct {
	At     time.Time
	System string // "wix" | "google" | "mail" | "unifi" | "waiverforever"
	Op     string // method name, e.g. "CreateUser"
	Arg    string // the call's main argument (an id or email), "" for listings
	Err    string // "" on success
}

// CallLog collects calls across every fake that shares it, newest last,
// capped at Max entries (oldest dropped). Safe for concurrent use.
type CallLog struct {
	Max int
	Now func() time.Time

	mu    sync.Mutex
	calls []Call
}

// NewCallLog returns a log keeping the newest max calls.
func NewCallLog(max int, now func() time.Time) *CallLog {
	if now == nil {
		now = time.Now
	}
	return &CallLog{Max: max, Now: now}
}

func (l *CallLog) record(system, op, arg string, err error) {
	if l == nil {
		return
	}
	c := Call{At: l.Now(), System: system, Op: op, Arg: arg}
	if err != nil {
		c.Err = err.Error()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, c)
	if l.Max > 0 && len(l.calls) > l.Max {
		l.calls = append([]Call(nil), l.calls[len(l.calls)-l.Max:]...)
	}
}

// Clear empties the log.
func (l *CallLog) Clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = nil
}

// Calls returns a copy of the log, newest first.
func (l *CallLog) Calls() []Call {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Call, len(l.calls))
	for i, c := range l.calls {
		out[len(l.calls)-1-i] = c
	}
	return out
}

// Hook runs before a fake's call; a non-nil error fails the call without
// touching state. op is "<system>.<Method>", e.g. "unifi.ListUsers".
type Hook func(op string) error

func runHook(h Hook, system, op string) error {
	if h == nil {
		return nil
	}
	return h(system + "." + op)
}

// ---------------------------------------------------------------- Wix ----

// Wix is a fake Wix pricing-plans + members API.
type Wix struct {
	Mu      sync.Mutex
	Orders  []domain.Order
	Members map[string]wix.Member
	// ZeroOrders makes ListEntitlementOrders succeed with no orders at all,
	// the outage shape the mass-suspension guard exists for.
	ZeroOrders bool
	Strict     bool
	Hook       Hook
	Log        *CallLog
}

func (f *Wix) ListEntitlementOrders(context.Context) ([]domain.Order, error) {
	if err := runHook(f.Hook, "wix", "ListEntitlementOrders"); err != nil {
		f.Log.record("wix", "ListEntitlementOrders", "", err)
		return nil, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Log.record("wix", "ListEntitlementOrders", "", nil)
	if f.ZeroOrders {
		return nil, nil
	}
	return append([]domain.Order(nil), f.Orders...), nil
}

func (f *Wix) GetMember(_ context.Context, id string) (wix.Member, error) {
	if err := runHook(f.Hook, "wix", "GetMember"); err != nil {
		f.Log.record("wix", "GetMember", id, err)
		return wix.Member{}, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	m, ok := f.Members[id]
	if !ok && f.Strict {
		err := &wix.APIError{Op: "get member", Status: http.StatusNotFound, Body: "member not found"}
		f.Log.record("wix", "GetMember", id, err)
		return wix.Member{}, err
	}
	f.Log.record("wix", "GetMember", id, nil)
	return m, nil
}

// ------------------------------------------------------------- Google ----

// Directory is a fake Google Workspace directory.
type Directory struct {
	Mu sync.Mutex
	// Users is the directory: what ListUsers returns and UserExists and
	// LookupUserID search. CreateUser appends to it; SuspendUser and
	// Reactivate flip Suspended on the matching entry.
	Users []*admin.User

	// Recorders.
	Created     []string
	Suspended   []string
	Reactivated []string
	PwReset     []string

	// CreateErr, if set, fails CreateUser without recording a create.
	CreateErr error
	// UsersAfterConflict, if set, is appended to Users when CreateUser fails
	// with CreateErr: the account a 409 is about, which UserExists didn't see
	// beforehand (a lost-response create).
	UsersAfterConflict []*admin.User
	Strict             bool
	Hook               Hook
	Log                *CallLog
}

// NewDirectory returns an empty fake directory.
func NewDirectory() *Directory { return &Directory{} }

func (f *Directory) find(email string) *admin.User {
	for _, u := range f.Users {
		if strings.EqualFold(u.PrimaryEmail, email) {
			return u
		}
	}
	return nil
}

func googleErr(code int, msg string) error {
	return &googleapi.Error{Code: code, Message: msg}
}

// call is the shared prologue: run the hook, take the lock. The returned
// done records the call (with whatever error the body produced) and unlocks.
func (f *Directory) call(op, arg string) (done func(error) error, err error) {
	if err := runHook(f.Hook, "google", op); err != nil {
		f.Log.record("google", op, arg, err)
		return nil, err
	}
	f.Mu.Lock()
	return func(err error) error {
		f.Log.record("google", op, arg, err)
		f.Mu.Unlock()
		return err
	}, nil
}

func (f *Directory) CreateUser(_ context.Context, first, last, email, _, recovery string) (string, error) {
	done, err := f.call("CreateUser", email)
	if err != nil {
		return "", err
	}
	if f.CreateErr != nil {
		f.Users = append(f.Users, f.UsersAfterConflict...)
		f.UsersAfterConflict = nil
		return "", done(f.CreateErr)
	}
	if f.Strict && f.find(email) != nil {
		return "", done(googleErr(http.StatusConflict, "Entity already exists."))
	}
	id := "gid-" + email
	f.Users = append(f.Users, &admin.User{
		Id: id, PrimaryEmail: email, RecoveryEmail: recovery,
		Name: &admin.UserName{GivenName: first, FamilyName: last, FullName: strings.TrimSpace(first + " " + last)},
	})
	f.Created = append(f.Created, email)
	return id, done(nil)
}

func (f *Directory) LookupUserID(_ context.Context, email string) (string, error) {
	done, err := f.call("LookupUserID", email)
	if err != nil {
		return "", err
	}
	if u := f.find(email); u != nil {
		return u.Id, done(nil)
	}
	return "", done(fmt.Errorf("lookup user %s: %w", email, googleErr(http.StatusNotFound, "Resource Not Found: userKey")))
}

func (f *Directory) SetPassword(_ context.Context, email, _ string) error {
	done, err := f.call("SetPassword", email)
	if err != nil {
		return err
	}
	if f.Strict && f.find(email) == nil {
		return done(googleErr(http.StatusNotFound, "Resource Not Found: userKey"))
	}
	f.PwReset = append(f.PwReset, email)
	return done(nil)
}

func (f *Directory) setSuspended(op, email string, suspended bool, rec *[]string) error {
	done, err := f.call(op, email)
	if err != nil {
		return err
	}
	u := f.find(email)
	if u == nil && f.Strict {
		return done(googleErr(http.StatusNotFound, "Resource Not Found: userKey"))
	}
	if u != nil {
		u.Suspended = suspended
	}
	*rec = append(*rec, email)
	return done(nil)
}

func (f *Directory) SuspendUser(_ context.Context, email string) error {
	return f.setSuspended("SuspendUser", email, true, &f.Suspended)
}

func (f *Directory) Reactivate(_ context.Context, email string) error {
	return f.setSuspended("Reactivate", email, false, &f.Reactivated)
}

func (f *Directory) UserExists(_ context.Context, email string) (bool, error) {
	done, err := f.call("UserExists", email)
	if err != nil {
		return false, err
	}
	return f.find(email) != nil, done(nil)
}

func (f *Directory) ListUsers(context.Context) ([]*admin.User, error) {
	done, err := f.call("ListUsers", "")
	if err != nil {
		return nil, err
	}
	out := make([]*admin.User, len(f.Users))
	for i, u := range f.Users {
		c := *u
		out[i] = &c
	}
	return out, done(nil)
}

// --------------------------------------------------------------- Mail ----

// Welcome is one welcome email the fake mailer "sent".
type Welcome struct {
	At           time.Time
	To           string
	Username     string
	TempPassword string
}

// Mailer is a fake welcome-email sender. It records each email instead of
// sending it.
type Mailer struct {
	Mu     sync.Mutex
	Sent   []string // recipient per call, for tests
	Outbox []Welcome
	Now    func() time.Time
	Hook   Hook
	Log    *CallLog
}

func (f *Mailer) SendWelcome(_ context.Context, to, username, tempPassword string) error {
	if err := runHook(f.Hook, "mail", "SendWelcome"); err != nil {
		f.Log.record("mail", "SendWelcome", to, err)
		return err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	now := time.Now
	if f.Now != nil {
		now = f.Now
	}
	f.Sent = append(f.Sent, to)
	f.Outbox = append(f.Outbox, Welcome{At: now(), To: to, Username: username, TempPassword: tempPassword})
	f.Log.record("mail", "SendWelcome", to, nil)
	return nil
}

// -------------------------------------------------------------- UniFi ----

// Group is a UniFi Access user group: the ids of the door users in it, and
// the access policies assigned to the group itself (a role carries the base
// one).
type Group struct {
	unifi.UserGroup
	UserIDs   []string
	PolicyIDs []string
}

// Door is a fake UniFi Access controller.
type Door struct {
	Mu sync.Mutex
	// Users is every door user: what ListUsers returns. CreateUser appends to
	// it; Deactivate/Reactivate, AssignPolicy/EnsurePolicy, and
	// UpdateUserEmail change the matching entry.
	Users  []unifi.User
	Groups []Group
	// KnownPolicies names the access policies GetAccessPolicy knows, by id.
	// When empty, every id is valid and named PolicyName (the lenient default).
	KnownPolicies map[string]string
	PolicyName    string

	// Recorders.
	Created      []string
	Policies     []string // policy id per AssignPolicy call
	Deactivated  []string
	Reactivated  []string
	EmailUpdates []string   // "id=email" per UpdateUserEmail call
	Ensured      [][]string // policy ids sent by each EnsurePolicy call (the union)
	PolicyChecks int        // number of GetAccessPolicy calls
	PINsSet      []string   // user id per successful SetPIN call (never the PIN)
	// PINs is each user's PIN, by user id, as SetPIN set it. A user listed
	// in Users with a PINCode but not here has a PIN nobody knows. Like the
	// real console, SetPIN refuses a PIN another user in PINs already has.
	PINs map[string]string

	// Injected failures.
	CreateErr error // fails CreateUser without recording a create
	// UsersAfterConflict, if set, replaces Users when CreateUser fails with
	// CreateErr: the user UniFi's 409 is about, which the pre-create listing
	// didn't have (a lost-response create, or one made in the console).
	UsersAfterConflict []unifi.User
	UpdateErr          error // fails UpdateUserEmail without recording
	GetUserErr         error // fails GetUser
	ListErr            error // fails ListUsers
	PolicyErr          error // fails GetAccessPolicy
	AssignErr          error // fails AssignPolicy without recording
	EnsureErr          error // fails EnsurePolicy
	GroupsErr          error // fails ListUserGroups
	PINErr             error // fails SetPIN

	Strict bool
	Hook   Hook
	Log    *CallLog
	// NewID, when set, mints the id for a created user; the default is
	// "uid-<email>".
	NewID func(email string) string
}

func unifiNotFound(op string) error {
	return &unifi.APIError{Op: op, Status: http.StatusNotFound, Code: "CODE_NOT_EXISTS", Body: "not found"}
}

func (f *Door) call(op, arg string) (done func(error) error, err error) {
	if err := runHook(f.Hook, "unifi", op); err != nil {
		f.Log.record("unifi", op, arg, err)
		return nil, err
	}
	f.Mu.Lock()
	return func(err error) error {
		f.Log.record("unifi", op, arg, err)
		f.Mu.Unlock()
		return err
	}, nil
}

func (f *Door) find(id string) *unifi.User {
	for i := range f.Users {
		if f.Users[i].ID == id {
			return &f.Users[i]
		}
	}
	return nil
}

func (f *Door) GetAccessPolicy(_ context.Context, id string) (unifi.AccessPolicy, error) {
	done, err := f.call("GetAccessPolicy", id)
	if err != nil {
		return unifi.AccessPolicy{}, err
	}
	f.PolicyChecks++
	if f.PolicyErr != nil {
		return unifi.AccessPolicy{}, done(f.PolicyErr)
	}
	if len(f.KnownPolicies) > 0 {
		name, ok := f.KnownPolicies[id]
		if !ok {
			return unifi.AccessPolicy{}, done(unifiNotFound("get access policy"))
		}
		return unifi.AccessPolicy{ID: id, Name: name}, done(nil)
	}
	return unifi.AccessPolicy{ID: id, Name: f.PolicyName}, done(nil)
}

func (f *Door) EnsurePolicy(_ context.Context, u unifi.User, policyID string) error {
	done, err := f.call("EnsurePolicy", u.ID)
	if err != nil {
		return err
	}
	if f.EnsureErr != nil {
		return done(f.EnsureErr)
	}
	ids := unifi.UnionPolicyIDs(u, policyID)
	if known := f.find(u.ID); known != nil {
		known.AccessPolicyIDs = ids
	} else if f.Strict {
		return done(unifiNotFound("ensure policy"))
	}
	f.Ensured = append(f.Ensured, ids)
	return done(nil)
}

func (f *Door) UpdateUserEmail(_ context.Context, id, email string) error {
	done, err := f.call("UpdateUserEmail", id)
	if err != nil {
		return err
	}
	if f.UpdateErr != nil {
		return done(f.UpdateErr)
	}
	if u := f.find(id); u != nil {
		u.Email = email
	} else if f.Strict {
		return done(unifiNotFound("update user"))
	}
	f.EmailUpdates = append(f.EmailUpdates, id+"="+email)
	return done(nil)
}

func (f *Door) CreateUser(_ context.Context, first, last, email string) (string, error) {
	done, err := f.call("CreateUser", email)
	if err != nil {
		return "", err
	}
	if f.CreateErr != nil {
		if f.UsersAfterConflict != nil {
			f.Users = f.UsersAfterConflict
		}
		return "", done(f.CreateErr)
	}
	if f.Strict && email != "" {
		for _, u := range f.Users {
			if strings.EqualFold(u.Email, email) {
				return "", done(&unifi.APIError{Op: "create user", Status: http.StatusConflict,
					Code: "CODE_USER_EMAIL_ALREADY_EXISTS", Body: "email already in use"})
			}
		}
	}
	id := "uid-" + email
	if f.NewID != nil {
		id = f.NewID(email)
	}
	f.Users = append(f.Users, unifi.User{
		ID: id, FirstName: first, LastName: last, FullName: strings.TrimSpace(first + " " + last),
		Email: email, Status: unifi.StatusActive,
	})
	f.Created = append(f.Created, email)
	return id, done(nil)
}

// SetPIN gives a user a PIN. Like our console, it replaces one the user
// already has, and refuses (CODE_SYSTEM_ERROR, HTTP 200) a PIN another user
// already has.
func (f *Door) SetPIN(_ context.Context, userID, pin string) error {
	done, err := f.call("SetPIN", userID)
	if err != nil {
		return err
	}
	if f.PINErr != nil {
		return done(f.PINErr)
	}
	for id, have := range f.PINs {
		if have == pin && id != userID {
			return done(&unifi.APIError{Op: "SetPIN", Status: http.StatusOK,
				Code: unifi.ErrCodePINRejected, Body: "Server system error."})
		}
	}
	u := f.find(userID)
	if u == nil {
		if f.Strict {
			return done(unifiNotFound("set pin"))
		}
	} else {
		u.PINCode = json.RawMessage(`{"token":"fake-pin-` + userID + `"}`)
	}
	if f.PINs == nil {
		f.PINs = map[string]string{}
	}
	f.PINs[userID] = pin
	f.PINsSet = append(f.PINsSet, userID)
	return done(nil)
}

func (f *Door) AssignPolicy(_ context.Context, userID, policyID string) error {
	done, err := f.call("AssignPolicy", userID)
	if err != nil {
		return err
	}
	if f.AssignErr != nil {
		return done(f.AssignErr)
	}
	if u := f.find(userID); u != nil {
		u.AccessPolicyIDs = []string{policyID} // the real call replaces the set
	} else if f.Strict {
		return done(unifiNotFound("assign policy"))
	}
	f.Policies = append(f.Policies, policyID)
	return done(nil)
}

func (f *Door) setStatus(op, id, status string, rec *[]string) error {
	done, err := f.call(op, id)
	if err != nil {
		return err
	}
	if u := f.find(id); u != nil {
		u.Status = status
	} else if f.Strict {
		return done(unifiNotFound(strings.ToLower(op)))
	}
	*rec = append(*rec, id)
	return done(nil)
}

func (f *Door) Deactivate(_ context.Context, id string) error {
	return f.setStatus("Deactivate", id, unifi.StatusDeactivated, &f.Deactivated)
}

func (f *Door) Reactivate(_ context.Context, id string) error {
	return f.setStatus("Reactivate", id, unifi.StatusActive, &f.Reactivated)
}

func (f *Door) ListUsers(context.Context) ([]unifi.User, error) {
	done, err := f.call("ListUsers", "")
	if err != nil {
		return nil, err
	}
	if f.ListErr != nil {
		return nil, done(f.ListErr)
	}
	return append([]unifi.User(nil), f.Users...), done(nil)
}

func (f *Door) ListUserGroups(context.Context) ([]unifi.UserGroup, error) {
	done, err := f.call("ListUserGroups", "")
	if err != nil {
		return nil, err
	}
	if f.GroupsErr != nil {
		return nil, done(f.GroupsErr)
	}
	var out []unifi.UserGroup
	for _, g := range f.Groups {
		out = append(out, g.UserGroup)
	}
	return out, done(nil)
}

func (f *Door) group(id string) *Group {
	for i := range f.Groups {
		if f.Groups[i].ID == id {
			return &f.Groups[i]
		}
	}
	return nil
}

func (f *Door) ListUserGroupPolicies(_ context.Context, id string) ([]unifi.AccessPolicy, error) {
	done, err := f.call("ListUserGroupPolicies", id)
	if err != nil {
		return nil, err
	}
	g := f.group(id)
	if g == nil {
		if f.Strict {
			return nil, done(unifiNotFound("list user group policies"))
		}
		return nil, done(nil)
	}
	var out []unifi.AccessPolicy
	for _, p := range g.PolicyIDs {
		out = append(out, unifi.AccessPolicy{ID: p, Name: f.KnownPolicies[p]})
	}
	return out, done(nil)
}

func (f *Door) ListUserGroupUsers(_ context.Context, id string) ([]unifi.User, error) {
	done, err := f.call("ListUserGroupUsers", id)
	if err != nil {
		return nil, err
	}
	g := f.group(id)
	if g == nil {
		if f.Strict {
			return nil, done(unifiNotFound("list user group users"))
		}
		return nil, done(nil)
	}
	var out []unifi.User
	for _, uid := range g.UserIDs {
		u := unifi.User{ID: uid, Status: unifi.StatusActive}
		if known := f.find(uid); known != nil {
			u = *known
		}
		out = append(out, u)
	}
	return out, done(nil)
}

func (f *Door) GetUser(_ context.Context, id string) (unifi.User, error) {
	done, err := f.call("GetUser", id)
	if err != nil {
		return unifi.User{}, err
	}
	if f.GetUserErr != nil {
		return unifi.User{}, done(f.GetUserErr)
	}
	if u := f.find(id); u != nil {
		return *u, done(nil)
	}
	if !f.Strict {
		return unifi.User{}, done(nil)
	}
	return unifi.User{}, done(unifiNotFound("get user"))
}

// ------------------------------------------------------- WaiverForever ----

// Waivers is a fake WaiverForever API: a list of signed waivers for one
// template.
type Waivers struct {
	Mu      sync.Mutex
	Waivers []waiverforever.Waiver
	// Shrink makes ListApproved succeed with only the first waiver (or
	// none), the outage shape the waiver shrink guard exists for.
	Shrink bool
	Hook   Hook
	Log    *CallLog
}

// ListApproved returns the approved waivers, like waiver/search with
// status=approved.
func (f *Waivers) ListApproved(context.Context) ([]waiverforever.Waiver, error) {
	if err := runHook(f.Hook, "waiverforever", "ListApproved"); err != nil {
		f.Log.record("waiverforever", "ListApproved", "", err)
		return nil, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Log.record("waiverforever", "ListApproved", "", nil)
	var out []waiverforever.Waiver
	for _, w := range f.Waivers {
		if w.Status == "" || w.Status == waiverforever.StatusApproved {
			w.Status = waiverforever.StatusApproved
			w.Minors = append([]waiverforever.Minor(nil), w.Minors...)
			out = append(out, w)
		}
	}
	if f.Shrink && len(out) > 1 {
		out = out[:1]
	}
	return out, nil
}

// Ping always succeeds unless the hook fails it.
func (f *Waivers) Ping(context.Context) (string, error) {
	if err := runHook(f.Hook, "waiverforever", "Ping"); err != nil {
		f.Log.record("waiverforever", "Ping", "", err)
		return "", err
	}
	f.Log.record("waiverforever", "Ping", "", nil)
	return "fake WaiverForever; template has every field doorman reads", nil
}
