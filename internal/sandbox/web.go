// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package sandbox

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/web"
)

var _ web.Sandbox = (*World)(nil)

// discordMessage is one message the offline bot would have posted.
type discordMessage = web.SandboxDiscordMessage

// discordOutboxSize caps the Discord outbox.
const discordOutboxSize = 100

// PostDiscord records a message the offline bot would have posted. It is the
// discord.OfflinePost the CLI hands the bot.
func (w *World) PostDiscord(kind string, e *discordgo.MessageEmbed) {
	w.recordDiscord(kind, "", e)
}

func (w *World) recordDiscord(kind, command string, e *discordgo.MessageEmbed) {
	if e == nil {
		return
	}
	m := discordMessage{At: w.Clock.Now(), Kind: kind, Command: command, Title: e.Title, Description: e.Description}
	if e.Color != 0 {
		m.Color = fmt.Sprintf("#%06x", e.Color&0xffffff)
	}
	for _, f := range e.Fields {
		m.Fields = append(m.Fields, web.SandboxField{Name: f.Name, Value: f.Value})
	}
	if e.Footer != nil {
		m.Footer = e.Footer.Text
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.discord = append(w.discord, m)
	if len(w.discord) > discordOutboxSize {
		w.discord = append([]discordMessage(nil), w.discord[len(w.discord)-discordOutboxSize:]...)
	}
}

// SetDiscord connects the /sandbox page's command buttons to the offline bot:
// simulate runs one /doorman command and returns the bot's reply.
func (w *World) SetDiscord(simulate func(command string) (*discordgo.MessageEmbed, error)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.discordCmd = func(_ context.Context, command string) error {
		reply, err := simulate(command)
		if err != nil {
			return err
		}
		w.recordDiscord("reply", command, reply)
		return nil
	}
}

// SandboxView implements web.Sandbox.
func (w *World) SandboxView(context.Context) web.SandboxView {
	v := web.SandboxView{
		Scenario:    w.Name,
		Description: w.Scenario.Description,
		Now:         w.Clock.Now(),
		ClockOffset: w.Clock.Offset().Round(time.Minute),
	}
	for _, f := range faultModes {
		fv := web.SandboxFault{System: f.system, Label: f.label, Current: w.fault(f.system)}
		for _, m := range f.modes {
			fv.Options = append(fv.Options, web.SandboxOption{Value: m[0], Label: m[1]})
		}
		v.Faults = append(v.Faults, fv)
	}

	for _, o := range w.Overdue() {
		v.Overdue = append(v.Overdue, w.orderView(o))
	}

	w.Wix.Mu.Lock()
	for _, o := range sortedOrders(w.Wix.Orders, w.Wix.Members) {
		v.Orders = append(v.Orders, w.orderViewLocked(o))
	}
	w.Wix.Mu.Unlock()

	w.Google.Mu.Lock()
	for _, u := range w.Google.Users {
		g := web.SandboxGoogleUser{Email: u.PrimaryEmail, Suspended: u.Suspended}
		if u.Name != nil {
			g.Name = u.Name.FullName
		}
		v.Google = append(v.Google, g)
	}
	w.Google.Mu.Unlock()
	sort.Slice(v.Google, func(i, j int) bool { return v.Google[i].Email < v.Google[j].Email })

	w.Door.Mu.Lock()
	groupsOf := map[string][]string{}
	for _, g := range w.Door.Groups {
		role := false
		for _, p := range g.PolicyIDs {
			if p == w.Settings.BaseAccessPolicyID {
				role = true
			}
		}
		v.Groups = append(v.Groups, web.SandboxGroup{ID: g.ID, Name: g.Name, Role: role, Members: len(g.UserIDs)})
		for _, id := range g.UserIDs {
			groupsOf[id] = append(groupsOf[id], g.Name)
		}
	}
	for _, u := range w.Door.Users {
		access := "none"
		switch {
		case u.HasPIN():
			access = "PIN"
		case u.HasNFC():
			access = "NFC"
		case u.HasTouchPass():
			access = "Touch Pass"
		}
		v.Door = append(v.Door, web.SandboxDoorUser{ID: u.ID, Name: u.FullName, Email: u.Email, Status: u.Status,
			Groups: groupsOf[u.ID], HasPolicy: u.HasPolicy(w.Settings.BaseAccessPolicyID), Access: access})
	}
	w.Door.Mu.Unlock()
	sort.Slice(v.Door, func(i, j int) bool { return strings.ToLower(v.Door[i].Name) < strings.ToLower(v.Door[j].Name) })

	w.Mail.Mu.Lock()
	for i := len(w.Mail.Outbox) - 1; i >= 0; i-- {
		m := w.Mail.Outbox[i]
		v.Welcome = append(v.Welcome, web.SandboxWelcome{At: m.At, To: m.To, Username: m.Username, TempPassword: m.TempPassword})
	}
	w.Mail.Mu.Unlock()

	w.mu.Lock()
	for i := len(w.discord) - 1; i >= 0; i-- {
		v.Discord = append(v.Discord, w.discord[i])
	}
	w.mu.Unlock()

	for _, c := range w.Calls.Calls() {
		v.Calls = append(v.Calls, web.SandboxCall{At: c.At, System: c.System, Op: c.Op, Arg: c.Arg, Err: c.Err})
		if len(v.Calls) == 150 {
			break
		}
	}
	return v
}

// SandboxAction implements web.Sandbox: one named change from a /sandbox form.
func (w *World) SandboxAction(ctx context.Context, action string, f url.Values) (string, error) {
	get := func(k string) string { return strings.TrimSpace(f.Get(k)) }
	switch action {
	case "clock-advance":
		days, err := strconv.Atoi(get("days"))
		if err != nil || days == 0 {
			return "", fmt.Errorf("days: want a non-zero whole number")
		}
		w.Clock.Advance(time.Duration(days) * 24 * time.Hour)
		msg := fmt.Sprintf("clock moved %+d days to %s; run a pass to see what doorman makes of it",
			days, w.Clock.Now().Format("2006-01-02"))
		if n := len(w.Overdue()); n > 0 {
			msg += fmt.Sprintf(". %d active order(s) passed their end date: decide below whether they renewed", n)
		}
		return msg, nil
	case "wix-overdue":
		return w.ResolveOverdue(get("order"), get("choice"))
	case "clock-reset":
		w.Clock.Reset()
		return "clock reset to " + w.Clock.Now().Format("2006-01-02 15:04"), nil
	case "fault":
		if err := w.SetFault(get("system"), get("mode")); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is now: %s", get("system"), get("mode")), nil
	case "wix-signup":
		days, err := optionalDays(get("ends_in_days"))
		if err != nil {
			return "", err
		}
		return w.Signup(get("first"), get("last"), get("email"), get("plan"), days)
	case "wix-order":
		if get("ends_in_days") == "keep" {
			return w.SetOrderStatus(get("order"), get("status"))
		}
		days, err := optionalDays(get("ends_in_days"))
		if err != nil {
			return "", err
		}
		return w.SetOrder(get("order"), get("status"), days)
	case "google-add":
		return w.AddGoogle(get("first"), get("last"), get("email"))
	case "google-suspend":
		return w.SetGoogleSuspended(get("email"), get("suspended") == "true")
	case "door-add":
		return w.AddDoor(get("first"), get("last"), get("email"), get("group"))
	case "door-status":
		return w.SetDoorStatus(get("id"), get("status"))
	case "group-toggle":
		return w.ToggleGroup(get("user"), get("group"))
	case "discord":
		w.mu.Lock()
		run := w.discordCmd
		w.mu.Unlock()
		if run == nil {
			return "", fmt.Errorf("the Discord simulator isn't wired up")
		}
		cmd := get("command")
		if err := run(ctx, cmd); err != nil {
			return "", err
		}
		return "ran /doorman " + cmd + "; see the Discord outbox", nil
	case "reset":
		if err := w.Reset(); err != nil {
			return "", err
		}
		return "fake world reset to scenario " + w.Name, nil
	}
	return "", fmt.Errorf("unknown sandbox action %q", action)
}

// orderView is one order for the page; it takes the Wix lock.
func (w *World) orderView(o domain.Order) web.SandboxOrder {
	w.Wix.Mu.Lock()
	defer w.Wix.Mu.Unlock()
	return w.orderViewLocked(o)
}

func (w *World) orderViewLocked(o domain.Order) web.SandboxOrder {
	m := w.Wix.Members[o.BuyerMemberID]
	ov := web.SandboxOrder{ID: o.ID, MemberID: o.BuyerMemberID, Name: strings.TrimSpace(m.FirstName + " " + m.LastName),
		Email: m.LoginEmail, Plan: o.PlanName, Status: string(o.Status)}
	if o.EndDate != nil {
		t := *o.EndDate
		ov.EndDate = &t
	}
	return ov
}

func optionalDays(s string) (*int, error) {
	if s == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil, fmt.Errorf("ends in days: want a whole number, or blank for open-ended")
	}
	return &n, nil
}
