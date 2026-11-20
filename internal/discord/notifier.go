// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// Notifier posts reconcile pass reports to the bot's channel (issue #118). It
// implements reconcile.Notifier: Notify only queues, and Run delivers on its
// own goroutine, so a slow or unreachable Discord never delays a pass.
//
// Delivery is best effort. A transient failure (network error or 5xx) is
// retried a few times with backoff; Discord's own rate limits (429) and 502s
// are already retried inside discordgo. A rejected request (any other 4xx,
// e.g. a missing channel permission) isn't retried. Every failure is logged.
// What can still lose a report: Discord down for longer than the retries, more
// than queueSize reports backing up, or a restart with reports still queued.
// Each pass's report is a diff against the previous pass, so a lost report is
// not re-sent — hence the Error log line for each one.
type Notifier struct {
	send      func(context.Context, *discordgo.MessageEmbed) error
	wixSiteID string
	// dashboardURL is NotifierConfig.DashboardURL.
	dashboardURL string
	log          *slog.Logger
	queue        chan reconcile.PassReport
	// retryDelays are the waits before each retry; its length is the number
	// of retries. sendTimeout bounds each attempt.
	retryDelays []time.Duration
	sendTimeout time.Duration
}

const queueSize = 32

// NotifierConfig configures a Notifier.
type NotifierConfig struct {
	// WixSiteID (WIX_SITE_ID) lets reports link each member to their Wix
	// subscription. Empty leaves names unlinked.
	WixSiteID string
	// DashboardURL (DASHBOARD_URL) is the dashboard's base URL, so a report
	// can link to its Plan page. Empty names the page without linking it.
	DashboardURL string
}

// NewNotifier builds a Notifier that posts to the bot's configured channel.
// Call its Run to start delivery; reports queued before then wait for it.
//
// Posting uses the REST API, not the gateway connection, so reports are
// delivered even while Bot.Run is still retrying a failed connect.
func (b *Bot) NewNotifier(cfg NotifierConfig) *Notifier {
	return newNotifier(b.postEmbed, cfg, b.log)
}

func (b *Bot) postEmbed(ctx context.Context, embed *discordgo.MessageEmbed) error {
	if b.offline != nil {
		b.offline("report", embed)
		return nil
	}
	_, err := b.session.ChannelMessageSendEmbed(b.channelID, embed, discordgo.WithContext(ctx))
	return err
}

func newNotifier(send func(context.Context, *discordgo.MessageEmbed) error, cfg NotifierConfig, log *slog.Logger) *Notifier {
	if log == nil {
		log = slog.Default()
	}
	return &Notifier{
		send:         send,
		wixSiteID:    cfg.WixSiteID,
		dashboardURL: cfg.DashboardURL,
		log:          log,
		queue:        make(chan reconcile.PassReport, queueSize),
		retryDelays:  []time.Duration{5 * time.Second, 15 * time.Second, 40 * time.Second},
		sendTimeout:  30 * time.Second,
	}
}

// Notify implements reconcile.Notifier. It never blocks: if the queue is full,
// the oldest queued report is dropped to make room.
func (n *Notifier) Notify(r reconcile.PassReport) {
	for {
		select {
		case n.queue <- r:
			return
		default:
		}
		select {
		case old := <-n.queue:
			n.log.Error("discord: report queue full; dropped the oldest report",
				"pass_started_at", old.StartedAt, "queue_size", queueSize)
		default:
			// Run took one in the meantime; try again.
		}
	}
}

// Run delivers queued reports in order until ctx is canceled.
func (n *Notifier) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			if left := len(n.queue); left > 0 {
				n.log.Warn("discord: shutting down with reports not sent", "count", left)
			}
			return
		case r := <-n.queue:
			n.deliver(ctx, r)
		}
	}
}

// deliver posts one report, retrying transient failures.
func (n *Notifier) deliver(ctx context.Context, r reconcile.PassReport) {
	embed := reportEmbed(r, n.wixSiteID, n.dashboardURL)
	for attempt := 0; ; attempt++ {
		sendCtx, cancel := context.WithTimeout(ctx, n.sendTimeout)
		err := n.send(sendCtx, embed)
		cancel()
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			n.log.Warn("discord: shutting down mid-send; report not sent", "pass_started_at", r.StartedAt)
			return
		}
		if !retryable(err) || attempt == len(n.retryDelays) {
			msg := "discord: posting pass report failed; giving up"
			if hint := accessHint(err); hint != "" {
				msg += "; " + hint
			}
			n.log.Error(msg, "pass_started_at", r.StartedAt, "attempts", attempt+1, "retryable", retryable(err), "err", err)
			return
		}
		delay := n.retryDelays[attempt]
		n.log.Warn("discord: posting pass report failed; retrying",
			"pass_started_at", r.StartedAt, "attempt", attempt+1, "retry_in", delay.String(), "err", err)
		select {
		case <-ctx.Done():
			n.log.Warn("discord: shutting down mid-retry; report not sent", "pass_started_at", r.StartedAt)
			return
		case <-time.After(delay):
		}
	}
}

// retryable reports whether a send error might succeed on retry: a network
// failure or a 5xx might, while any other HTTP status (bad token, missing
// permission, malformed message) will fail the same way again.
func retryable(err error) bool {
	var rest *discordgo.RESTError
	if errors.As(err, &rest) && rest.Response != nil {
		return rest.Response.StatusCode >= http.StatusInternalServerError
	}
	return true
}
