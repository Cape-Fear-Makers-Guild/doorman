// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package store is the cross-system correlation table: one row per person, joining
// Wix membership to the provisioned Google and UniFi identities. The Store
// interface keeps the reconcile engine testable against an in-memory fake.
package store

import (
	"context"
	"errors"

	"github.com/cfmakers/doorman/internal/domain"
)

// ErrNotFound is returned by the Get* methods when no matching row exists.
var ErrNotFound = errors.New("member not found")

// Store persists the correlation rows. Implementations must be safe for use by a
// single reconcile loop (this is a single-instance service).
type Store interface {
	// GetByWixID returns the member with the given Wix member id, or ErrNotFound.
	GetByWixID(ctx context.Context, wixID string) (*domain.Member, error)
	// GetByEmail returns the member with the given Google email, or ErrNotFound.
	GetByEmail(ctx context.Context, email string) (*domain.Member, error)
	// GetByID returns the member with the given internal id, or ErrNotFound. Used
	// to resolve a family dependent's SponsorID to the sponsor's own row.
	GetByID(ctx context.Context, id string) (*domain.Member, error)
	// Upsert inserts or updates a member, keyed by ID. It assigns ID/CreatedAt for
	// new rows and refreshes UpdatedAt on every call.
	Upsert(ctx context.Context, m *domain.Member) error
	// Delete removes a member row by ID. Deleting a nonexistent ID is not an
	// error, matching Upsert's "keyed by ID" style.
	Delete(ctx context.Context, id string) error
	// ListManagedActive returns active rows managed by the given system. The
	// reconcile diff calls this with ManagedByWix; manual and family rows are
	// structurally excluded so they can never be auto-deprovisioned by the
	// Wix-order diff (family rows are deprovisioned by the separate sponsor
	// cascade instead — see reconcile.Engine.ReconcileOnce).
	ListManagedActive(ctx context.Context, managedBy string) ([]*domain.Member, error)
	// ListByManagedBy returns every row (any status) managed by the given system.
	// Unlike ListManagedActive this isn't status-filtered — the family-dependent
	// cascade needs suspended rows too, to reactivate them when their sponsor
	// regains entitlement.
	ListByManagedBy(ctx context.Context, managedBy string) ([]*domain.Member, error)
	// SetStatus updates only the status (and UpdatedAt) for a row.
	SetStatus(ctx context.Context, id, status string) error
	// ClearStaleUnifiID empties a row's UniFi user id and, in the same
	// transaction, drops "stale_unifi_id" from its cached problems, so the
	// dashboard stops listing it before the next pass refreshes the snapshot
	// (a row with no id can't have a stale one). Returns ErrNotFound if no
	// row has that id.
	ClearStaleUnifiID(ctx context.Context, id string) error
	// MarkWelcomeSent flags the welcome email as delivered.
	MarkWelcomeSent(ctx context.Context, id string) error
	// ListWelcomePending returns active rows whose welcome email has not been sent,
	// driving the automatic re-send.
	ListWelcomePending(ctx context.Context) ([]*domain.Member, error)
	// ListAll returns every member row, for the dashboard's member list.
	ListAll(ctx context.Context) ([]*domain.Member, error)

	// SaveSnapshot atomically replaces the cached cross-system status used by the
	// web dashboard: one MemberStatus per member plus the current unmatched
	// (orphan) entries. Called once per reconcile pass; never touches Wix,
	// Google, or UniFi itself.
	SaveSnapshot(ctx context.Context, statuses []domain.MemberStatus, unmatched []domain.UnmatchedEntry) error
	// ListMemberStatus returns the latest cached status for every member, keyed
	// by member id. Members with no snapshot yet (e.g. just provisioned, before
	// the next pass) are simply absent from the map.
	ListMemberStatus(ctx context.Context) (map[string]domain.MemberStatus, error)
	// ListUnmatched returns the latest cached orphan/unmatched entries,
	// including dismissed ones (with Dismissed set).
	ListUnmatched(ctx context.Context) ([]domain.UnmatchedEntry, error)
	// DismissUnmatched records a dismissal for the entry identified by
	// (source, externalID, problem). Dismissing twice is not an error. The
	// dismissal is pruned by the first SaveSnapshot that no longer contains
	// a matching entry.
	DismissUnmatched(ctx context.Context, source, externalID, problem string) error
	// RestoreUnmatched removes a dismissal. Restoring an entry that isn't
	// dismissed is not an error.
	RestoreUnmatched(ctx context.Context, source, externalID, problem string) error

	// SaveReconcileRun appends one reconcile-pass history row together with the
	// pending actions that pass computed, atomically. The actions are stored
	// against the new run so plan history is kept per pass (see ListPlanActions).
	SaveReconcileRun(ctx context.Context, run domain.ReconcileRun, actions []domain.PlannedAction) error
	// ListReconcileRuns returns the most recent runs, newest first, capped at
	// limit. Each run's ID is populated.
	ListReconcileRuns(ctx context.Context, limit int) ([]domain.ReconcileRun, error)
	// ListPlanActions returns the planned actions recorded for a specific pass.
	ListPlanActions(ctx context.Context, runID int64) ([]domain.PlannedAction, error)

	// RecordAuditEntry appends one audit-log row for a mutation made from the
	// dashboard or Discord, or applied by a sync pass.
	// entry.At defaults to time.Now().UTC() if zero.
	RecordAuditEntry(ctx context.Context, entry domain.AuditEntry) error
	// ListAuditEntries returns the most recent audit-log rows, newest first,
	// capped at limit.
	ListAuditEntries(ctx context.Context, limit int) ([]domain.AuditEntry, error)
	// ListAuditEntriesForTargets returns the most recent audit-log rows whose
	// target_id is one of targetIDs, newest first, capped at limit. Empty ids
	// are ignored, so it returns nothing when no id is given: a row with no
	// target belongs to no one.
	ListAuditEntriesForTargets(ctx context.Context, targetIDs []string, limit int) ([]domain.AuditEntry, error)

	// SaveWaivers replaces the stored waivers with a new good pull, recording
	// when it was taken.
	SaveWaivers(ctx context.Context, snap domain.WaiverSnapshot) error
	// LoadWaivers returns the last good pull. Its PulledAt is zero when there
	// has never been one.
	LoadWaivers(ctx context.Context) (domain.WaiverSnapshot, error)

	// ListWaiverLinks returns every manual waiver link.
	ListWaiverLinks(ctx context.Context) ([]domain.WaiverLink, error)
	// LinkWaiver records a manual waiver link, replacing any link between the
	// same member and waiver.
	LinkWaiver(ctx context.Context, l domain.WaiverLink) error
	// UnlinkWaiver removes a manual waiver link. Removing one that doesn't
	// exist is not an error.
	UnlinkWaiver(ctx context.Context, memberID, waiverID string) error
	// ListWaiverExemptions returns every waiver exemption.
	ListWaiverExemptions(ctx context.Context) ([]domain.WaiverExemption, error)
	// ExemptFromWaiver records (or replaces) a member's waiver exemption.
	ExemptFromWaiver(ctx context.Context, e domain.WaiverExemption) error
	// RemoveWaiverExemption removes a member's exemption. Removing one that
	// doesn't exist is not an error.
	RemoveWaiverExemption(ctx context.Context, memberID string) error
	// ListWaiverPINRejections returns every waiver PIN UniFi refused.
	ListWaiverPINRejections(ctx context.Context) ([]domain.WaiverPINRejection, error)
	// RecordWaiverPINRejection records (or refreshes) that UniFi refused the
	// PIN from a member's waiver.
	RecordWaiverPINRejection(ctx context.Context, r domain.WaiverPINRejection) error
	// SaveWaiverSuggestions replaces the unmatched waiver entries and their
	// suggestions with a pass's.
	SaveWaiverSuggestions(ctx context.Context, ss []domain.WaiverSuggestion) error
	// ListWaiverSuggestions returns the last pass's unmatched waiver entries
	// and suggestions.
	ListWaiverSuggestions(ctx context.Context) ([]domain.WaiverSuggestion, error)

	// Close releases any underlying resources.
	Close() error
}
