// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package heartbeat pings a dead-man's-switch service (healthchecks.io or
// similar) after each successful scheduled sync pass, so an off-box monitor
// notices when doorman goes too long without one — whatever the cause: power or
// network loss, a crash-looping container, a hung loop, or a pass that keeps
// failing. It is the slow catch-all; the Discord bot reports individual pass
// errors as they happen. Everything else that reports on doorman runs on the
// same box, and goes quiet when the box does.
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

// Ping reports a successful pass with a GET to the URL. It is best effort: a
// failure is logged (without the URL) and otherwise ignored, so it never fails
// the pass or delays it beyond DefaultTimeout. Nothing is ever sent for a
// failed pass; the service alerts once successes stop arriving.
func (p *Pinger) Ping(ctx context.Context) {
	if !p.Enabled() {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		p.log.Warn("heartbeat ping not sent", "err", redact(err))
		return
	}
	resp, err := p.client.Do(req)
	if err != nil {
		p.log.Warn("heartbeat ping failed", "err", redact(err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		p.log.Warn("heartbeat ping rejected", "status", resp.StatusCode)
		return
	}
	p.log.Debug("heartbeat ping sent")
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
