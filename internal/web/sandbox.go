// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Sandbox is the control surface of sandbox mode (internal/sandbox, built only
// with -tags sandbox): it reports the fake Wix/Google/UniFi world and changes
// it between passes. Config.Sandbox is nil in every real deployment, which
// hides the SANDBOX banner, the Sandbox nav link, and every /sandbox route.
type Sandbox interface {
	// SandboxView is the fake world as the /sandbox page shows it.
	SandboxView(ctx context.Context) SandboxView
	// SandboxAction applies one named change from a /sandbox form (advance
	// the clock, cancel a Wix order, inject a failure, …), returning a short
	// message saying what it did.
	SandboxAction(ctx context.Context, action string, form url.Values) (string, error)
}

// SandboxView is everything the /sandbox page renders.
type SandboxView struct {
	Scenario    string
	Description string
	Now         time.Time
	// ClockOffset is how far the fake clock is from real time.
	ClockOffset time.Duration
	Faults      []SandboxFault
	Orders      []SandboxOrder
	// Overdue are ACTIVE orders the fake clock has carried past their end
	// date: the page asks whether each renewed or not.
	Overdue []SandboxOrder
	Google  []SandboxGoogleUser
	Door    []SandboxDoorUser
	Groups  []SandboxGroup
	Welcome []SandboxWelcome
	Discord []SandboxDiscordMessage
	Calls   []SandboxCall
}

// SandboxFault is one system's injected failure mode.
type SandboxFault struct {
	System  string // "wix" | "google" | "unifi" | "mail"
	Label   string
	Current string
	Options []SandboxOption
}

// SandboxOption is one choice in a <select>.
type SandboxOption struct {
	Value, Label string
}

// SandboxOrder is one fake Wix order and its buyer.
type SandboxOrder struct {
	ID, MemberID, Name, Email, Plan, Status string
	EndDate                                 *time.Time
}

// SandboxGoogleUser is one fake Workspace account.
type SandboxGoogleUser struct {
	Email, Name string
	Suspended   bool
}

// SandboxDoorUser is one fake UniFi door user.
type SandboxDoorUser struct {
	ID, Name, Email, Status string
	Groups                  []string
	HasPolicy               bool
	Access                  string // "PIN", "NFC", "Touch Pass", or "none"
}

// SandboxGroup is one fake UniFi user group.
type SandboxGroup struct {
	ID, Name string
	Role     bool
	Members  int
}

// SandboxWelcome is one welcome email the fake mailer captured. The temporary
// password is shown here only; it never reaches the database.
type SandboxWelcome struct {
	At                         time.Time
	To, Username, TempPassword string
}

// SandboxDiscordMessage is one message the bot would have posted.
type SandboxDiscordMessage struct {
	At          time.Time
	Kind        string // "reply" (to a simulated command) | "report" (a pass report) | "outcome"
	Command     string // the simulated command, for replies
	Title       string
	Description string
	Color       string // CSS color, "" for none
	Fields      []SandboxField
	Footer      string
}

// SandboxField is one embed field.
type SandboxField struct {
	Name, Value string
}

// SandboxCall is one call the fakes received.
type SandboxCall struct {
	At                   time.Time
	System, Op, Arg, Err string
}

// sandboxBannerText is the persistent banner every page shows in sandbox mode.
const sandboxBannerText = "SANDBOX: fake Wix, Google, UniFi, and Discord. Nothing here touches production."

func (s *Server) handleSandbox(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Sandbox == nil {
		http.NotFound(w, r)
		return
	}
	v := s.cfg.Sandbox.SandboxView(r.Context())
	s.render(w, r, s.sandboxPage(v, r.URL.Query().Get("msg"), r.URL.Query().Get("err")))
}

func (s *Server) handleSandboxAction(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Sandbox == nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	action := r.PathValue("action")
	msg, err := s.cfg.Sandbox.SandboxAction(r.Context(), action, r.PostForm)
	q := url.Values{}
	if err != nil {
		q.Set("err", err.Error())
	} else {
		// Not audited: this changes the fake world, not a member. The call
		// log on the page shows what the fakes saw.
		q.Set("msg", msg)
	}
	http.Redirect(w, r, "/sandbox?"+q.Encode()+"#"+r.PostForm.Get("anchor"), http.StatusSeeOther)
}

// offsetText describes how far the fake clock is from real time: "30d 2h
// ahead", "3h behind".
func offsetText(d time.Duration) string {
	dir := "ahead"
	if d < 0 {
		dir, d = "behind", -d
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%dd %dh %s", days, hours, dir)
	case days > 0:
		return fmt.Sprintf("%dd %s", days, dir)
	case hours > 0:
		return fmt.Sprintf("%dh %s", hours, dir)
	default:
		return fmt.Sprintf("%dm %s", int(d.Minutes()), dir)
	}
}
