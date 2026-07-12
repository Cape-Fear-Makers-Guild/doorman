// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package domain holds the core types shared across Doorman: members, orders,
// and the entitlement enums. These types are deliberately free of any I/O or
// vendor-specific concerns so the reconcile engine can be unit-tested in isolation.
package domain

import "time"

// ManagedBy distinguishes Wix-driven members from manually-created ones.
const (
	ManagedByWix    = "wix"
	ManagedByManual = "manual"
)

// Member status values.
const (
	StatusMemberActive    = "active"
	StatusMemberSuspended = "suspended"
)

// Member is one person, correlated across Wix, Google Workspace, and UniFi Access.
// It is the in-memory shape of a row in the state store.
type Member struct {
	ID            string // internal UUID primary key
	WixMemberID   string // empty for manual members
	GoogleEmail   string // generated flast@<domain>
	GoogleUserID  string // Directory immutable id
	UnifiUserID   string // UniFi identity id
	FirstName     string
	LastName      string
	PersonalEmail string // recoveryEmail + welcome-email target
	PlanName      string
	ManagedBy     string // ManagedByWix | ManagedByManual
	Status        string // StatusMemberActive | StatusMemberSuspended
	WelcomeSent   bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// OrderStatus mirrors the Wix pricing-plans order lifecycle.
type OrderStatus string

const (
	StatusActive    OrderStatus = "ACTIVE"
	StatusCanceled  OrderStatus = "CANCELED"
	StatusPaused    OrderStatus = "PAUSED"
	StatusEnded     OrderStatus = "ENDED"
	StatusDraft     OrderStatus = "DRAFT"
	StatusPending   OrderStatus = "PENDING"
	StatusUndefined OrderStatus = "UNDEFINED"
)

// Order is a single Wix pricing-plan order. Entitlement is computed from these.
type Order struct {
	ID            string
	Status        OrderStatus
	PlanName      string
	BuyerMemberID string
	EndDate       *time.Time // nil = valid until canceled (lifetime / open-ended)
}

// MemberStatus is the cached, cross-system live status for one member, rebuilt
// wholesale by the reconcile engine's read-only snapshot step every pass. The web
// dashboard reads this instead of calling Wix/Google/UniFi itself.
type MemberStatus struct {
	MemberID          string
	WixOrderStatus    string // "" for manual members (no Wix order at all)
	WixPlanName       string
	WixEndDate        *time.Time
	WixEntitled       bool
	GoogleExists      bool
	GoogleSuspended   bool
	UnifiExists       bool
	UnifiStatus       string
	UnifiHasPIN       bool
	UnifiHasNFC       bool
	UnifiHasTouchPass bool
	UnifiHasPolicy    bool
	Problems          []string // problem codes, e.g. "no_access_method"
	SnapshotAt        time.Time
}

// UnmatchedEntry is a Wix/Google/UniFi record found during the snapshot pass that
// has no corresponding Member row at all (an orphan, or an entitlement not yet
// provisioned).
type UnmatchedEntry struct {
	Source     string // "wix" | "google" | "unifi"
	Problem    string // e.g. "orphan_active_door", "entitled_not_provisioned"
	Label      string
	Email      string
	Detail     string
	SnapshotAt time.Time
}

// ReconcileRun is one row of persisted reconcile-pass history, driving the
// dashboard's health view.
type ReconcileRun struct {
	ID          int64 // store-assigned; 0 until persisted
	StartedAt   time.Time
	Duration    time.Duration
	Entitled    int
	Provisioned int
	Reactivated int
	Suspended   int
	WelcomeSent int
	Errors      int
	// DryRun marks a read-only pass: it read every system and recorded this plan
	// but mutated nothing. A full (applied) pass has DryRun=false.
	DryRun bool
}

// PlanActionType enumerates the mutations a reconcile pass can plan.
const (
	ActionProvision     = "provision"
	ActionReactivate    = "reactivate"
	ActionCompleteUnifi = "complete_unifi"
	ActionDeprovision   = "deprovision"
	ActionResendWelcome = "resend_welcome"
)

// PlannedAction is one intended mutation computed during a reconcile pass. On a
// read-only pass these describe what a full reconcile would do; on an applied
// pass they record what it did. Persisted against the ReconcileRun that produced
// them (see store.ListPlanActions).
type PlannedAction struct {
	Type        string // one of the Action* constants
	MemberID    string // internal member id ("" for provision — no row yet)
	WixMemberID string // set for provision
	Label       string // display name (resolved Wix name for provision)
	Email       string
	Reason      string // human-readable why
}
