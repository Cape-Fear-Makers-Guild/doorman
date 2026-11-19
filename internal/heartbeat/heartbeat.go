// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package heartbeat pings a dead-man's-switch service (healthchecks.io or
// similar) after each scheduled sync pass, so an off-box monitor notices when
// doorman stops running passes: power or network loss, a crash-looping
// container, or a hung loop. Everything else that reports on doorman runs on
// the same box, and goes quiet in exactly those cases.
package heartbeat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultTimeout bounds a single ping. A slow monitor must never hold up the
// sync loop.
const DefaultTimeout = 10 * time.Second

// Pinger reports pass outcomes to a heartbeat URL. The zero value and a nil
// *Pinger are both disabled, and every method is then a no-op.
type Pinger struct {
	url    string
	client *http.Client
	log    *slog.Logger
}

// New returns a Pinger for rawURL, or nil (disabled) if rawURL is empty. The
// URL embeds the check's secret, so it is never logged.
func New(rawURL string, log *slog.Logger) *Pinger {
	rawURL = strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if rawURL == "" {
		return nil
	}
	if log == nil {
		log = slog.Default()
	}
	return &Pinger{url: rawURL, client: &http.Client{Timeout: DefaultTimeout}, log: log}
}

// Enabled reports whether a heartbeat URL is configured.
func (p *Pinger) Enabled() bool { return p != nil && p.url != "" }

// Success reports a clean pass: a GET to the URL itself.
func (p *Pinger) Success(ctx context.Context) { p.ping(ctx, "", "success") }

// Fail reports a pass that ended in errors: a GET to the URL's /fail endpoint,
// so the service alerts now instead of after its grace period.
func (p *Pinger) Fail(ctx context.Context) { p.ping(ctx, "/fail", "fail") }

// ping is best effort: a failure is logged (without the URL) and otherwise
// ignored, so it never fails or delays the pass beyond DefaultTimeout.
func (p *Pinger) ping(ctx context.Context, suffix, kind string) {
	if !p.Enabled() {
		return
	}
	// Detached from ctx's cancellation so the ping for the pass that just
	// finished still goes out during shutdown; the client timeout bounds it.
	ctx = context.WithoutCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url+suffix, nil)
	if err != nil {
		p.log.Warn("heartbeat ping not sent", "kind", kind, "err", redact(err))
		return
	}
	resp, err := p.client.Do(req)
	if err != nil {
		p.log.Warn("heartbeat ping failed", "kind", kind, "err", redact(err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		p.log.Warn("heartbeat ping rejected", "kind", kind, "status", resp.StatusCode)
		return
	}
	p.log.Debug("heartbeat ping sent", "kind", kind)
}

// redact strips the request URL from a *url.Error, which net/http wraps around
// every transport error and whose message would otherwise leak the secret.
func redact(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s: %w", uerr.Op, uerr.Err)
	}
	return err
}
