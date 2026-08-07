// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web serves the read-only member dashboard: cross-system status
// (Wix/Google/UniFi) and flagged problems, formatted for a browser. It never
// calls Wix, Google, or UniFi itself — that data is cached by the reconcile
// engine's snapshot step (internal/reconcile) every pass, so the dashboard
// process needs no third-party credentials at all. It otherwise only reads
// from store.Store, with one exception: it appends an audit_log row (via
// store.Store.RecordAuditEntry) for every mutation it drives, recording who
// used the dashboard's write actions and when (see audit.go).
package web

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"log/slog"
	"net/http"

	"github.com/a-h/templ"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
)

// static/htmx.min.js is vendored from htmx v2.0.4
// (https://raw.githubusercontent.com/bigskysoftware/htmx/v2.0.4/dist/htmx.min.js,
// sha256 e209dda5c8235479f3166defc7750e1dbcd5a5c1808b7792fc2e6733768fb447), not
// pulled from a CDN — this is a self-hosted, possibly air-gapped door system.
//
//go:embed static/*
var staticFS embed.FS

// Config configures the dashboard HTTP server.
type Config struct {
	// Username/Password gate every page with HTTP Basic Auth. Both are required;
	// New rejects an empty Password (see cli/serve.go: the server simply isn't
	// started rather than exposed unauthenticated).
	Username string
	Password string
	// Mode is the process's run mode ("viewer", "check", or "sync" — see
	// config.Mode), shown as a badge in the header. Empty renders no badge.
	Mode string
}

// Reconciler is the reconcile surface the dashboard drives: kick off a pass
// (read-only or applying), report whether one is in flight, and apply a confirmed
// account link. It's satisfied by *reconcile.Runner. Nil in dashboard-only mode
// (no credentials), which hides the trigger buttons — and, since that process
// doesn't own the state database, blocks every write.
type Reconciler interface {
	Trigger(apply bool) bool
	Running() bool
	// ApplyEnabled reports whether this process may mutate Google/UniFi via the
	// periodic/triggered reconcile loop.
	ApplyEnabled() bool
	// LinkApplyEnabled reports whether the /links page may mutate UniFi, gating
	// the links that need a UniFi email correction. Independent of ApplyEnabled.
	LinkApplyEnabled() bool
	// Link adopts pre-existing accounts into a member row (see /links).
	Link(ctx context.Context, req domain.LinkRequest) error
	// LinkFamily adopts pre-existing accounts into a family-managed dependent
	// row tied to a sponsor's entitlement (see /links' family tier).
	LinkFamily(ctx context.Context, req domain.FamilyLinkRequest) error
	// CreateManualMember provisions a new manual member (see /members/new).
	CreateManualMember(ctx context.Context, opt reconcile.ManualOptions) (*domain.Member, error)
	// CreateFamilyDependent provisions a new family-plan dependent under a Wix
	// sponsor (see /members/{id}/new-dependent).
	CreateFamilyDependent(ctx context.Context, opt reconcile.DependentOptions) (*domain.Member, error)
	// LinkExistingDependent converts an already-existing manual member into a
	// family dependent of a Wix sponsor (see /members/{id}/link-existing).
	LinkExistingDependent(ctx context.Context, sponsorID, memberID string) (*domain.Member, error)
	// UpdateManualMember edits a manual member's name/personal email (see
	// /members/{id}/edit).
	UpdateManualMember(ctx context.Context, id string, opt reconcile.ManualUpdateOptions) (*domain.Member, error)
	// DeprovisionManualMember suspends a manual member's Google/UniFi access,
	// leaving their row in place (see /members/{id}/deprovision).
	DeprovisionManualMember(ctx context.Context, id string) error
	// ReactivateManualMember restores a deprovisioned manual member's
	// Google/UniFi access (see /members/{id}/reactivate).
	ReactivateManualMember(ctx context.Context, id string) error
	// DeleteManualMember permanently removes a manual member's row, without
	// touching Google/UniFi (see /members/{id}/delete).
	DeleteManualMember(ctx context.Context, id string) error
	// ResendWelcome resets a member's Google password and re-sends the welcome
	// email on demand (any managed_by — see /members/{id}/resend-welcome).
	ResendWelcome(ctx context.Context, id string) error
	// Diagnose runs the read-only connectivity probes for the Diagnostics page
	// (see /diagnostics).
	Diagnose(ctx context.Context) []domain.Check
}

// Server serves the dashboard.
type Server struct {
	store      store.Store
	cfg        Config
	reconciler Reconciler // nil when serving read-only with no credentials
	log        *slog.Logger
}

// New builds a Server. reconciler may be nil: the dashboard then serves read-only
// off the cached data with the /plan trigger buttons hidden. A nil log defaults
// to slog.Default(); it's used only to report a failed audit-log write (see
// audit.go), never to fail the mutation that triggered it.
func New(st store.Store, cfg Config, reconciler Reconciler, log *slog.Logger) (*Server, error) {
	if log == nil {
		log = slog.Default()
	}
	return &Server{store: st, cfg: cfg, reconciler: reconciler, log: log}, nil
}

// Handler returns the auth-wrapped HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleOverview)
	mux.HandleFunc("GET /overview/panel", s.handleOverviewPanel)
	mux.HandleFunc("GET /members", s.handleMembers)
	mux.HandleFunc("GET /members/rows", s.handleMemberRows)
	mux.HandleFunc("GET /members/new", s.handleNewMemberForm)
	mux.HandleFunc("POST /members/new", s.handleCreateManualMember)
	mux.HandleFunc("GET /members/{id}", s.handleMemberDetail)
	mux.HandleFunc("GET /members/{id}/edit", s.handleEditMemberForm)
	mux.HandleFunc("POST /members/{id}/edit", s.handleUpdateManualMember)
	mux.HandleFunc("GET /members/{id}/new-dependent", s.handleNewDependentForm)
	mux.HandleFunc("POST /members/{id}/new-dependent", s.handleCreateFamilyDependent)
	mux.HandleFunc("GET /members/{id}/link-existing", s.handleLinkExistingForm)
	mux.HandleFunc("POST /members/{id}/link-existing", s.handleLinkExistingSubmit)
	mux.HandleFunc("POST /members/{id}/deprovision", s.handleDeprovisionManualMember)
	mux.HandleFunc("POST /members/{id}/reactivate", s.handleReactivateManualMember)
	mux.HandleFunc("POST /members/{id}/delete", s.handleDeleteManualMember)
	mux.HandleFunc("POST /members/{id}/resend-welcome", s.handleResendWelcomeMember)
	mux.HandleFunc("GET /problems", s.handleProblems)
	mux.HandleFunc("GET /links", s.handleLinks)
	mux.HandleFunc("POST /links/apply", s.handleLinkApply)
	mux.HandleFunc("POST /links/apply-bulk", s.handleLinkApplyBulk)
	mux.HandleFunc("GET /plan", s.handlePlan)
	mux.HandleFunc("GET /plan/panel", s.handlePlanPanel)
	mux.HandleFunc("GET /plan/{runID}", s.handlePlanDetail)
	mux.HandleFunc("POST /plan/check", s.handlePlanCheck)
	mux.HandleFunc("POST /plan/reconcile", s.handlePlanReconcile)
	mux.HandleFunc("GET /diagnostics", s.handleDiagnostics)
	mux.HandleFunc("POST /diagnostics/run", s.handleDiagnosticsRun)
	mux.HandleFunc("GET /audit", s.handleAudit)
	mux.HandleFunc("GET /styleguide", s.handleStyleGuide)
	mux.Handle("GET /static/", staticHandler())

	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(s.handleCSRFRejected))
	return s.basicAuth(csrf.Handler(mux))
}

// staticHandler serves the embedded static assets (currently just vendored
// htmx) with a long, immutable cache lifetime — the file path only ever
// changes by bumping the pinned version in this package.
func staticHandler() http.Handler {
	fileServer := http.FileServerFS(staticFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		fileServer.ServeHTTP(w, r)
	})
}

// basicAuth gates every request with a single shared username/password, compared
// in constant time to avoid a timing side channel. This is a deliberately simple
// v1 (see https://github.com/Cape-Fear-Makers-Guild/doorman/issues/20 for the
// planned switch to Workspace-restricted Google OAuth).
func (s *Server) basicAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		validUser := subtle.ConstantTimeCompare([]byte(user), []byte(s.cfg.Username)) == 1
		validPass := subtle.ConstantTimeCompare([]byte(pass), []byte(s.cfg.Password)) == 1
		if !ok || !validUser || !validPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="doorman"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleCSRFRejected logs a rejected cross-origin mutation (a forged request,
// or a reverse proxy not forwarding the original Host header — see the
// deployment note in README.md) before responding like the library's default
// deny handler would.
func (s *Server) handleCSRFRejected(w http.ResponseWriter, r *http.Request) {
	s.log.Warn("csrf: rejected cross-origin request", "method", r.Method, "path", r.URL.Path, "origin", r.Header.Get("Origin"))
	http.Error(w, "cross-origin request rejected", http.StatusForbidden)
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, c templ.Component) {
	s.renderStatus(w, r, http.StatusOK, c)
}

// renderStatus is render with an explicit status code, for pages that re-render
// with a non-200 (e.g. the manual member form redisplaying a validation error
// as 400 rather than a silent 200).
func (s *Server) renderStatus(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	// Render into a buffer first: a mid-render failure would otherwise emit
	// partial HTML plus an implicit 200, and the following http.Error would then
	// try (and fail) to set a second status. Buffering keeps the response clean —
	// either the whole page or a clean 500, never a half-written 200.
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		http.Error(w, "render error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}
