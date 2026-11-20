// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/onboarding"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Role members (domain.ManagedByUnifi) are people whose access comes from a
// UniFi user group carrying the base access policy — a role, see Roles —
// rather than a Wix subscription. A sync pass creates one for every door user
// in a role that no row claims (planProvisionRoles), converts manual members
// who are in a role (planConvertToRole), and from then on treats them like
// any other entitled member: leaving every role suspends them through the
// ordinary cascade. Their door user always already exists (it's how they got
// into the group), so doorman never creates one. Google is per role: only
// roles listed in UNIFI_GOOGLE_ROLES get an account (planRoleGoogle).

// planProvisionRoles plans (and, applying, performs) a new role member for
// each door user in a role with no member row. A door user whose email
// matches an existing row is left alone: that row's own adopt step links it
// (completeUnifi / planAdopt), after which the role entitles that row instead.
// Each member it creates is recorded in created, keyed by plan index.
func (e *Engine) planProvisionRoles(ctx context.Context, plan []domain.PlannedAction, all []*domain.Member,
	roles Roles, apply bool, withheld string, created map[int]string, sum *Summary) []domain.PlannedAction {
	for _, u := range unclaimedRoleUsers(all, roles) {
		google := e.googleOn() && roles.WantsGoogle(u.ID)
		reason := "in role " + strings.Join(roles.Names(u.ID), ", ") + " with no member yet; links the existing door user"
		switch {
		case google && strings.TrimSpace(u.Email) == "":
			google = false
			reason += "; no Google account (door user has no email to send the welcome to)"
		case google:
			reason += "; creates a Google account"
			if e.welcomeOn() {
				reason += " and sends the welcome email"
			}
		default:
			reason += "; door access only"
		}
		if withheld != "" {
			reason += withheldNote(withheld)
		}
		plan = append(plan, domain.PlannedAction{
			Type:   domain.ActionProvisionRole,
			Label:  strings.TrimSpace(u.FirstName + " " + u.LastName),
			Email:  u.Email,
			Reason: reason,
		})
		if apply {
			var id string
			if e.attempt(&plan[len(plan)-1], sum, func() bool {
				id = e.provisionRoleMember(ctx, u, google, sum)
				return id != ""
			}) {
				sum.Provisioned++
				created[len(plan)-1] = id
			}
		}
	}
	return plan
}

// unclaimedRoleUsers are the door users in a role that no member row claims,
// by UniFi id or by email: each is a role member planProvisionRoles creates.
// A door user whose email matches an existing row is left for that row's own
// adopt step (completeUnifi / planAdopt), after which the role entitles that
// row instead. Empty when the roles couldn't be read.
func unclaimedRoleUsers(all []*domain.Member, roles Roles) []unifi.User {
	if !roles.OK {
		return nil
	}
	claimed := make(map[string]bool, len(all))
	emails := make(map[string]bool, 2*len(all))
	for _, m := range all {
		if m.UnifiUserID != "" {
			claimed[m.UnifiUserID] = true
		}
		for _, em := range []string{m.PersonalEmail, m.GoogleEmail} {
			if em = strings.ToLower(strings.TrimSpace(em)); em != "" {
				emails[em] = true
			}
		}
	}
	var out []unifi.User
	for _, u := range roles.Users {
		if claimed[u.ID] {
			continue
		}
		if em := strings.ToLower(strings.TrimSpace(u.Email)); em != "" && emails[em] {
			continue
		}
		out = append(out, u)
	}
	return out
}

// provisionRoleMember stores a role member linked to door user u, then gives
// it a Google account if google. The row is stored first, door-only, so a
// failed Google create just leaves planRoleGoogle to retry it next pass. A
// deactivated door user is reactivated by the snapshot's drift fix, like any
// entitled member's. Returns the new member's id, or "" on failure.
func (e *Engine) provisionRoleMember(ctx context.Context, u unifi.User, google bool, sum *Summary) string {
	row := &domain.Member{
		UnifiUserID:   u.ID,
		FirstName:     u.FirstName,
		LastName:      u.LastName,
		PersonalEmail: strings.TrimSpace(u.Email),
		ManagedBy:     domain.ManagedByUnifi,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   true, // nothing to welcome a door-only member to
	}
	if err := e.store.Upsert(ctx, row); err != nil {
		e.recordErr(sum, "persist new role member failed", err, "unifi_user_id", u.ID)
		return ""
	}
	e.log.Debug("role member provisioned", "member_id", row.ID, "unifi_user_id", u.ID, "google", google)
	if google {
		e.createRoleGoogle(ctx, row, sum)
	}
	return row.ID
}

// planConvertToRole turns a manual member in a role into a role member. Its
// Google account, if any, stays as it is; it's marked as held open by the
// role only if one of the member's roles gets Google, so a member whose
// account predates their role never loses it to planRoleGoogle.
func (e *Engine) planConvertToRole(ctx context.Context, plan []domain.PlannedAction, row *domain.Member,
	roles Roles, apply bool, sum *Summary) []domain.PlannedAction {
	reason := "manual member in role " + strings.Join(roles.Names(row.UnifiUserID), ", ") +
		"; becomes a role member, so leaving the group revokes access"
	if row.Status != domain.StatusMemberActive {
		reason += " (suspended now; the role reactivates them next pass)"
	}
	plan = append(plan, planAction(domain.ActionConvertToRole, row, reason))
	if !apply {
		return plan
	}
	e.attempt(&plan[len(plan)-1], sum, func() bool {
		row.ManagedBy = domain.ManagedByUnifi
		row.GoogleFromRole = row.GoogleEmail != "" && roles.WantsGoogle(row.UnifiUserID)
		if err := e.store.Upsert(ctx, row); err != nil {
			e.recordErr(sum, "convert manual member to role member failed", err, "member_id", row.ID)
			row.ManagedBy = domain.ManagedByManual
			return false
		}
		return true
	})
	return plan
}

// planRoleGoogle keeps an active role member's Google account in step with
// whether any of their roles is in UNIFI_GOOGLE_ROLES: create one if wanted
// and missing, reactivate one a dropped role had suspended, and suspend one
// that a Google role was holding open once no such role is left. Door access
// is never touched here.
func (e *Engine) planRoleGoogle(ctx context.Context, plan []domain.PlannedAction, row *domain.Member,
	roles Roles, apply bool, sum *Summary) []domain.PlannedAction {
	if !e.googleOn() || !roles.OK {
		return plan
	}
	want := roles.WantsGoogle(row.UnifiUserID)
	switch {
	case want && row.GoogleEmail == "":
		if strings.TrimSpace(row.PersonalEmail) == "" {
			e.log.Debug("role member wants Google but has no personal email; skipped", "member_id", row.ID)
			return plan
		}
		reason := "role " + strings.Join(roles.Names(row.UnifiUserID), ", ") + " gets a Google account"
		if e.welcomeOn() {
			reason += "; sends the welcome email"
		}
		plan = append(plan, planAction(domain.ActionCreateGoogle, row, reason))
		if apply {
			e.attempt(&plan[len(plan)-1], sum, func() bool { return e.createRoleGoogle(ctx, row, sum) })
		}
	case want && !row.GoogleFromRole:
		plan = append(plan, planAction(domain.ActionRestoreGoogle, row,
			"role "+strings.Join(roles.Names(row.UnifiUserID), ", ")+" gets a Google account; reactivate it"))
		if apply {
			e.attempt(&plan[len(plan)-1], sum, func() bool { return e.setRoleGoogle(ctx, row, true, sum) })
		}
	case !want && row.GoogleFromRole:
		plan = append(plan, planAction(domain.ActionSuspendGoogle, row,
			"no longer in a role that gets a Google account; suspend Google, keep door access"))
		if apply {
			e.attempt(&plan[len(plan)-1], sum, func() bool { return e.setRoleGoogle(ctx, row, false, sum) })
		}
	}
	return plan
}

// createRoleGoogle creates a Google account for an existing role member and
// sends the welcome email, mirroring provisionNew's Google leg.
func (e *Engine) createRoleGoogle(ctx context.Context, row *domain.Member, sum *Summary) bool {
	email, err := PickUsername(ctx, row.FirstName, row.LastName, e.opt.WorkspaceDomain, e.dir.UserExists)
	if err != nil {
		e.recordErr(sum, "pick username failed", err, "member_id", row.ID)
		return false
	}
	tempPW := onboarding.GenerateRandomPassword()
	googleID, err := e.createGoogleUser(ctx, row.FirstName, row.LastName, email, tempPW, row.PersonalEmail)
	if err != nil {
		e.recordErr(sum, "create google user failed", err, "email", email, "member_id", row.ID)
		return false
	}
	row.GoogleEmail, row.GoogleUserID, row.GoogleFromRole = email, googleID, true
	row.WelcomeSent = !e.welcomeOn()
	if err := e.store.Upsert(ctx, row); err != nil {
		e.recordErr(sum, "persist role member's google account failed", err, "email", email, "member_id", row.ID)
		return false
	}
	if e.welcomeOn() && e.sendWelcome(ctx, row, email, tempPW) {
		sum.WelcomeSent++
	}
	return true
}

// setRoleGoogle reactivates (on) or suspends (!on) a role member's Google
// account and records that a Google role now holds it open, or doesn't.
func (e *Engine) setRoleGoogle(ctx context.Context, row *domain.Member, on bool, sum *Summary) bool {
	op, call := "google.SuspendUser", e.dir.SuspendUser
	if on {
		op, call = "google.Reactivate", e.dir.Reactivate
	}
	if err := retryErr(ctx, e.log, op, func() error { return call(ctx, row.GoogleEmail) }); err != nil {
		e.recordErr(sum, op+" for role member failed", err, "email", row.GoogleEmail)
		return false
	}
	row.GoogleFromRole = on
	if err := e.store.Upsert(ctx, row); err != nil {
		e.recordErr(sum, "persist role member's google state failed", err, "member_id", row.ID)
		return false
	}
	return true
}
