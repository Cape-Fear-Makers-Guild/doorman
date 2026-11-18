// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"

	"github.com/cfmakers/doorman/internal/domain"
)

// OpKind identifies which engine mutation an Op defers, for tests, audit
// detail and logging.
type OpKind string

const (
	OpLinkAccounts          OpKind = "link_accounts"
	OpLinkFamily            OpKind = "link_family"
	OpLinkExistingDependent OpKind = "link_existing_dependent"
	OpRemoveFromFamily      OpKind = "remove_from_family"
	OpProvisionManual       OpKind = "provision_manual"
	OpProvisionDependent    OpKind = "provision_dependent"
	OpUpdateManual          OpKind = "update_manual"
	OpDeprovisionManual     OpKind = "deprovision_manual"
	OpReactivateManual      OpKind = "reactivate_manual"
	OpDeleteManual          OpKind = "delete_manual"
	OpResendWelcome         OpKind = "resend_welcome"
	OpClearStaleUnifi       OpKind = "clear_stale_unifi"
	OpClearStaleUnifiMany   OpKind = "clear_stale_unifi_many"
)

// Op is one engine mutation, described well enough to assert on and deferred
// so the Runner decides when it runs (see Runner.Do). Kind and Args exist for
// tests, audit detail and logging; run does the work. Only LinkAccounts,
// LinkFamily, ResendWelcome and ClearStaleUnifiMany return a nil member —
// every other op returns the row it acted on (DeleteManual returns it as it
// was, since the row no longer exists in the store by the time run returns),
// so a caller can build an audit label without a lookup of its own.
type Op struct {
	Kind OpKind
	Args any
	// run performs the mutation. linksApply is the Runner's LINKS_APPLY gate,
	// consumed only by the LinkAccounts op (every other op ignores it).
	run func(ctx context.Context, e *Engine, linksApply bool) (*domain.Member, error)
}

// UpdateManualArgs is the Args value for the UpdateManual op.
type UpdateManualArgs struct {
	ID  string
	Opt ManualUpdateOptions
}

// LinkExistingArgs is the Args value for the LinkExistingDependent op.
type LinkExistingArgs struct {
	SponsorID string
	MemberID  string
}

// LinkAccounts adopts pre-existing Google/UniFi accounts into a Wix member's
// row (see Engine.LinkAccounts). The optional UniFi email correction is
// gated on the Runner's LINKS_APPLY setting, not on Args.
func LinkAccounts(req domain.LinkRequest) Op {
	return Op{Kind: OpLinkAccounts, Args: req,
		run: func(ctx context.Context, e *Engine, linksApply bool) (*domain.Member, error) {
			return nil, e.LinkAccounts(ctx, req, linksApply)
		}}
}

// LinkFamily adopts pre-existing Google/UniFi accounts into a family-managed
// dependent row (see Engine.LinkFamily).
func LinkFamily(req domain.FamilyLinkRequest) Op {
	return Op{Kind: OpLinkFamily, Args: req,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return nil, e.LinkFamily(ctx, req)
		}}
}

// LinkExistingDependent converts an existing member row into a family
// dependent of the given sponsor (see Engine.LinkExistingDependent).
func LinkExistingDependent(sponsorID, memberID string) Op {
	args := LinkExistingArgs{SponsorID: sponsorID, MemberID: memberID}
	return Op{Kind: OpLinkExistingDependent, Args: args,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.LinkExistingDependent(ctx, sponsorID, memberID)
		}}
}

// RemoveFromFamily detaches a member from its sponsor (see
// Engine.RemoveFromFamily).
func RemoveFromFamily(id string) Op {
	return Op{Kind: OpRemoveFromFamily, Args: id,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.RemoveFromFamily(ctx, id)
		}}
}

// ProvisionManual creates a new out-of-band member (see Engine.ProvisionManual).
func ProvisionManual(opt ManualOptions) Op {
	return Op{Kind: OpProvisionManual, Args: opt,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.ProvisionManual(ctx, opt)
		}}
}

// ProvisionDependent creates a brand-new family-plan dependent under a Wix
// sponsor (see Engine.ProvisionDependent).
func ProvisionDependent(opt DependentOptions) Op {
	return Op{Kind: OpProvisionDependent, Args: opt,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.ProvisionDependent(ctx, opt)
		}}
}

// UpdateManual edits a manual/family member's name/personal email/role (see
// Engine.UpdateManual).
func UpdateManual(id string, opt ManualUpdateOptions) Op {
	args := UpdateManualArgs{ID: id, Opt: opt}
	return Op{Kind: OpUpdateManual, Args: args,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.UpdateManual(ctx, id, opt)
		}}
}

// DeprovisionManual suspends a manual member's Google/UniFi access (see
// Engine.DeprovisionManual).
func DeprovisionManual(id string) Op {
	return Op{Kind: OpDeprovisionManual, Args: id,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.DeprovisionManual(ctx, id)
		}}
}

// ReactivateManual restores a deprovisioned manual member's Google/UniFi
// access (see Engine.ReactivateManual).
func ReactivateManual(id string) Op {
	return Op{Kind: OpReactivateManual, Args: id,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.ReactivateManual(ctx, id)
		}}
}

// DeleteManual permanently removes a manual/family member's row (see
// Engine.DeleteManual).
func DeleteManual(id string) Op {
	return Op{Kind: OpDeleteManual, Args: id,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.DeleteManual(ctx, id)
		}}
}

// ResendWelcome resets a member's Google password and re-sends the welcome
// email on demand (see Engine.ResendWelcome).
func ResendWelcome(id string) Op {
	return Op{Kind: OpResendWelcome, Args: id,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return nil, e.ResendWelcome(ctx, id)
		}}
}

// ClearStaleUnifi drops a member's UniFi user id that the controller no
// longer has (see Engine.ClearStaleUnifi). Returns the row as it was before
// the clear.
func ClearStaleUnifi(id string) Op {
	return Op{Kind: OpClearStaleUnifi, Args: id,
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			return e.ClearStaleUnifi(ctx, id)
		}}
}

// ClearStaleUnifiManyArgs is the Args value for the ClearStaleUnifiMany op.
// An Op returns at most one member, so the batch result is written to *Out.
type ClearStaleUnifiManyArgs struct {
	IDs []string
	Out *ClearStaleUnifiResult
}

// ClearStaleUnifiMany clears the stale UniFi ids of a batch of members (see
// Engine.ClearStaleUnifiMany), writing the result to *out. The op itself
// returns a nil member.
func ClearStaleUnifiMany(ids []string, out *ClearStaleUnifiResult) Op {
	return Op{Kind: OpClearStaleUnifiMany, Args: ClearStaleUnifiManyArgs{IDs: ids, Out: out},
		run: func(ctx context.Context, e *Engine, _ bool) (*domain.Member, error) {
			res, err := e.ClearStaleUnifiMany(ctx, ids)
			*out = res
			return nil, err
		}}
}
