// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Role members (domain.ManagedByUnifi) are people whose access comes from a
// UniFi user group carrying the base access policy — a role, see Roles —
// rather than a Wix subscription. A sync pass creates one for every door user
// in a role that no row claims (planProvisionRoles), converts manual members
// who are in a role (planConvertToRole), and from then on treats them like
// any other entitled member: leaving every role suspends them through the
// ordinary cascade. Their door user always already exists (it's how they got
// into the group), so doorman never creates one.

// planProvisionRoles plans (and, applying, performs) a new role member for
// each door user in a role with no member row. A door user whose email
// matches an existing row is left alone: that row's own adopt step links it
// (completeUnifi / planAdopt), after which the role entitles that row instead.
// Each member it creates is recorded in created, keyed by plan index.
func (e *Engine) planProvisionRoles(ctx context.Context, plan []domain.PlannedAction, all []*domain.Member,
	roles Roles, apply bool, withheld string, created map[int]string, sum *Summary) []domain.PlannedAction {
	for _, u := range unclaimedRoleUsers(all, roles) {
		reason := "in role " + strings.Join(roles.Names(u.ID), ", ") + " with no member yet; links the existing door user"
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
				id = e.provisionRoleMember(ctx, u, sum)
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
	emails := make(map[string]bool, len(all))
	for _, m := range all {
		if m.UnifiUserID != "" {
			claimed[m.UnifiUserID] = true
		}
		if em := strings.ToLower(strings.TrimSpace(m.PersonalEmail)); em != "" {
			emails[em] = true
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

// provisionRoleMember stores a role member linked to door user u. A
// deactivated door user is reactivated by the snapshot's drift fix, like any
// entitled member's. Returns the new member's id, or "" on failure.
func (e *Engine) provisionRoleMember(ctx context.Context, u unifi.User, sum *Summary) string {
	row := &domain.Member{
		UnifiUserID:   u.ID,
		FirstName:     u.FirstName,
		LastName:      u.LastName,
		PersonalEmail: strings.TrimSpace(u.Email),
		ManagedBy:     domain.ManagedByUnifi,
		Status:        domain.StatusMemberActive,
	}
	if err := e.store.Upsert(ctx, row); err != nil {
		e.recordErr(sum, "persist new role member failed", err, "unifi_user_id", u.ID)
		return ""
	}
	e.log.Debug("role member provisioned", "member_id", row.ID, "unifi_user_id", u.ID)
	return row.ID
}

// planConvertToRole turns a manual member in a role into a role member.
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
		if err := e.store.Upsert(ctx, row); err != nil {
			e.recordErr(sum, "convert manual member to role member failed", err, "member_id", row.ID)
			row.ManagedBy = domain.ManagedByManual
			return false
		}
		return true
	})
	return plan
}
