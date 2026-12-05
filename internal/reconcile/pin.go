// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Door PINs from waivers (docs/plans/waivers.md, step 4). An adult with a
// valid waiver of their own, whose UniFi door user has no PIN, gets the PIN
// from their newest valid waiver, left-padded to six digits. Never anyone
// who already has a PIN (the console would silently replace it), never a
// minor or an exempt member, and never from a stale pull (PINs aren't
// stored, so only a fresh pull has them). The plan and audit log name the
// waiver, never the PIN.

// ProblemWaiverPINUnusable flags an adult with a valid waiver and no UniFi
// PIN whose waiver PIN can't be used: letters, more than six digits, or
// refused by UniFi (most likely another user already has it).
const ProblemWaiverPINUnusable = "waiver_pin_unusable"

// pinFix is a planned set_pin: the member, their waiver, and its PIN. pin is
// sensitive: it goes to UniFi and nowhere else.
type pinFix struct {
	row    *domain.Member
	waiver *domain.Waiver
	pin    string
}

// pinState is the PIN step's decision for one member.
type pinState int

const (
	pinNone     pinState = iota // nothing to do
	pinSet                      // plan a set_pin
	pinUnusable                 // flag waiver_pin_unusable
)

// pinDecision decides the PIN step for one member: door says they should
// have door access (an active member who's entitled, or a manual member), u
// is their UniFi door user (nil when there's none), pins the fresh pull's
// usable PINs by waiver id (nil on a stale pass), and rejected the waivers
// whose PIN UniFi refused for this member. With pinSet, out is the PIN to
// set; with pinUnusable, it's why the PIN can't be used, for the member page.
func pinDecision(m waiverMatch, door bool, u *unifi.User, pins map[string]string, rejected map[string]bool) (state pinState, out string) {
	switch {
	case !door || m.State != domain.WaiverStateValid || m.Waiver == nil || u == nil || u.HasPIN():
		return pinNone, ""
	case rejected[m.Waiver.ID]:
		return pinUnusable, "UniFi refused the waiver's PIN (most likely another user already has it)"
	case !m.Waiver.PINOK:
		return pinUnusable, "the waiver's PIN can't be used (empty, letters, or more than six digits)"
	}
	if pin, ok := pins[m.Waiver.ID]; ok {
		return pinSet, pin
	}
	return pinNone, ""
}

// PINGuardError starts the run's error line when the PIN guard fires.
const PINGuardError = "door PINs withheld by safety guard"

// pinsOff is why set_pin actions aren't applied with WAIVER_PIN_SYNC off.
const pinsOff = "WAIVER_PIN_SYNC is off"

// pinGuard is the mass-change guard for PINs from waivers: a pass that would
// set more PINs than the creation guard's limit (MaxProvisionPerPass, or
// MaxProvisionFraction of the active members) withholds them all, so a
// first backfill, or a pull that matched far more than it should, waits for
// a person to look. allow is their override (PassOptions.AllowPINs).
func (e *Engine) pinGuard(planned, active, allow int) string {
	if planned == 0 || planned <= allow {
		return ""
	}
	limit := max(e.opt.MaxProvisionPerPass, int(float64(active)*e.opt.MaxProvisionFraction))
	if planned > limit {
		return fmt.Sprintf("%d door PINs planned exceeds the safety limit of %d (of %d active members)", planned, limit, active)
	}
	return ""
}

// planPINs plans a set_pin for each fix and, on an applied pass with
// WAIVER_PIN_SYNC on and the guard satisfied, carries them out. active is
// the number of active members, for the guard.
func (e *Engine) planPINs(ctx context.Context, plan []domain.PlannedAction, fixes []pinFix, active int,
	po PassOptions, sum *Summary) ([]domain.PlannedAction, string) {
	var block string
	if e.opt.WaiverPINSync {
		block = e.pinGuard(len(fixes), active, po.AllowPINs)
		e.log.Debug("pin guard evaluated", "planned_pins", len(fixes), "active", active,
			"allow", po.AllowPINs, "withheld", block != "", "reason", block)
		if block != "" {
			e.recordErr(sum, PINGuardError, errors.New(block))
			sum.WithheldPINs = len(fixes)
		}
	}
	apply := po.Apply && e.opt.WaiverPINSync && block == ""
	for _, fix := range fixes {
		reason := fmt.Sprintf("UniFi door user has no PIN; set the PIN from waiver %s (signed %s)",
			fix.waiver.ID, fix.waiver.SignedAt.Format("2006-01-02"))
		switch {
		case !e.opt.WaiverPINSync:
			reason += withheldNote(pinsOff)
		case block != "":
			reason += withheldNote(block)
		}
		plan = append(plan, planAction(domain.ActionSetPIN, fix.row, reason))
		if apply {
			e.attempt(&plan[len(plan)-1], sum, func() bool { return e.setPIN(ctx, fix, sum) })
		}
	}
	return plan, block
}

// setPIN gives a member's door user the PIN from their waiver. When UniFi
// refuses the PIN, the refusal is stored, so later passes flag the member
// (waiver_pin_unusable) rather than trying the same PIN again.
func (e *Engine) setPIN(ctx context.Context, fix pinFix, sum *Summary) bool {
	err := retryErr(ctx, e.log, "unifi.SetPIN", func() error {
		return e.door.SetPIN(ctx, fix.row.UnifiUserID, fix.pin)
	})
	if err == nil {
		e.log.Debug("door pin set from waiver", "member_id", fix.row.ID, "waiver_id", fix.waiver.ID)
		return true
	}
	var ae *unifi.APIError
	if errors.As(err, &ae) && ae.Code == unifi.ErrCodePINRejected {
		rej := domain.WaiverPINRejection{MemberID: fix.row.ID, WaiverID: fix.waiver.ID, At: e.opt.Now(),
			Detail: fmt.Sprintf("UniFi refused it (%s: %s); most likely another user already has this PIN", ae.Code, ae.Body)}
		if rerr := e.store.RecordWaiverPINRejection(ctx, rej); rerr != nil {
			e.recordErr(sum, "record refused waiver pin failed", rerr, "member_id", fix.row.ID, "waiver_id", fix.waiver.ID)
		}
		e.recordErr(sum, "unifi refused the pin from the waiver (most likely already in use); not retrying it", err,
			"member_id", fix.row.ID, "waiver_id", fix.waiver.ID)
		return false
	}
	e.recordErr(sum, "set door pin from waiver failed", err, "member_id", fix.row.ID, "waiver_id", fix.waiver.ID,
		"unifi_user_id", fix.row.UnifiUserID)
	return false
}

// pinRejections indexes the stored PIN rejections: member id -> waiver id.
func pinRejections(rs []domain.WaiverPINRejection) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, r := range rs {
		if out[r.MemberID] == nil {
			out[r.MemberID] = map[string]bool{}
		}
		out[r.MemberID][r.WaiverID] = true
	}
	return out
}
