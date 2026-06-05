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
