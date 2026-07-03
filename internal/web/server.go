// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web serves the read-only member dashboard: cross-system status
// (Wix/Google/UniFi) and flagged problems, formatted for a browser. It only ever
// reads from store.Store — it never calls Wix, Google, or UniFi itself. That data
// is cached by the reconcile engine's snapshot step (internal/reconcile) every
// pass, so the dashboard process needs no third-party credentials at all.
package web

import (
	"bytes"
	"crypto/subtle"
	"embed"
	"html/template"
	"net/http"

	"github.com/cfmakers/doorman/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

// Config configures the dashboard HTTP server.
type Config struct {
	// Username/Password gate every page with HTTP Basic Auth. Both are required;
	// New rejects an empty Password (see cli/serve.go: the server simply isn't
	// started rather than exposed unauthenticated).
	Username string
	Password string
}

// Server serves the dashboard.
type Server struct {
	store store.Store
	cfg   Config
	tmpl  *template.Template
}

// New builds a Server. The template set is parsed once at startup.
func New(st store.Store, cfg Config) (*Server, error) {
	tmpl, err := template.New("").Funcs(templateFuncs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Server{store: st, cfg: cfg, tmpl: tmpl}, nil
}

// Handler returns the auth-wrapped HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleOverview)
	mux.HandleFunc("GET /members", s.handleMembers)
	mux.HandleFunc("GET /members/{id}", s.handleMemberDetail)
	mux.HandleFunc("GET /problems", s.handleProblems)
	return s.basicAuth(mux)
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

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	// Render into a buffer first: a mid-render failure would otherwise emit
	// partial HTML plus an implicit 200, and the following http.Error would then
	// try (and fail) to set a second status. Buffering keeps the response clean —
	// either the whole page or a clean 500, never a half-written 200.
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "render error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}
