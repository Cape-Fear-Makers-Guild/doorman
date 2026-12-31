// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// PromptStore persists Discord prompt state so each matched waiver is posted
// once and its message/suggested ids are remembered for button clicks.
type PromptStore interface {
	ListWaiverPrompts(ctx context.Context) (map[string]domain.WaiverPrompt, error)
	UpsertWaiverPrompt(ctx context.Context, p domain.WaiverPrompt) error
}

// Notifier posts reconcile pass reports and waiver prompt cards to the bot's
// channel (issue #118). It implements reconcile.Notifier: Notify only queues,
// and Run delivers on its own goroutine, so a slow or unreachable Discord
// never delays a pass.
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
	send        func(context.Context, *discordgo.MessageEmbed) error
	sendComplex func(context.Context, *discordgo.MessageEmbed, []discordgo.MessageComponent) (channelID, messageID string, err error)
	prompts     PromptStore
	wixSiteID   string
	// dashboardURL is NotifierConfig.DashboardURL.
	dashboardURL string
	log          *slog.Logger
	queue        chan reconcile.PassReport
	// retryDelays are the waits before each retry; its length is the number
	// of retries. sendTimeout bounds each attempt.
	retryDelays []time.Duration
	sendTimeout time.Duration

	mu          sync.Mutex
	sentPrompts map[string]bool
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
	// Prompts records posted waiver prompt cards so they aren't re-sent on
	// later passes. Defaults to the bot's Family store when attached.
	Prompts PromptStore
}

// NewNotifier builds a Notifier that posts to the bot's configured channel.
// Call its Run to start delivery; reports queued before then wait for it.
//
// Posting uses the REST API, not the gateway connection, so reports are
// delivered even while Bot.Run is still retrying a failed connect.
func (b *Bot) NewNotifier(cfg NotifierConfig) *Notifier {
	if cfg.Prompts == nil && b.family != nil {
		cfg.Prompts = b.family.Store
	}
	n := newNotifier(b.postEmbed, cfg, b.log)
	n.sendComplex = b.postComplex
	return n
}

func (b *Bot) postEmbed(ctx context.Context, embed *discordgo.MessageEmbed) error {
	if b.offline != nil {
		b.offline("report", embed)
		return nil
	}
	_, err := b.session.ChannelMessageSendEmbed(b.channelID, embed, discordgo.WithContext(ctx))
	return err
}

func (b *Bot) postComplex(ctx context.Context, embed *discordgo.MessageEmbed, comps []discordgo.MessageComponent) (string, string, error) {
	if b.offline != nil {
		copyEmbed := *embed
		if labels := componentLabels(comps); len(labels) > 0 {
			copyEmbed.Footer = &discordgo.MessageEmbedFooter{Text: "Actions: " + strings.Join(labels, " | ")}
		}
		b.offline("prompt", &copyEmbed)
		return "sandbox", "offline-prompt", nil
	}
	msg, err := b.session.ChannelMessageSendComplex(b.channelID, &discordgo.MessageSend{
		Embeds:     []*discordgo.MessageEmbed{embed},
		Components: comps,
	}, discordgo.WithContext(ctx))
	if err != nil {
		return "", "", err
	}
	return b.channelID, msg.ID, nil
}

func componentLabels(comps []discordgo.MessageComponent) []string {
	var labels []string
	for _, c := range comps {
		row, ok := c.(discordgo.ActionsRow)
		if !ok {
			continue
		}
		for _, inner := range row.Components {
			switch v := inner.(type) {
			case discordgo.Button:
				labels = append(labels, "["+v.Label+"]")
			case discordgo.SelectMenu:
				labels = append(labels, "["+v.Placeholder+"]")
			}
		}
	}
	return labels
}

func newNotifier(send func(context.Context, *discordgo.MessageEmbed) error, cfg NotifierConfig, log *slog.Logger) *Notifier {
	if log == nil {
		log = slog.Default()
	}
	return &Notifier{
		send:         send,
		prompts:      cfg.Prompts,
		wixSiteID:    cfg.WixSiteID,
		dashboardURL: cfg.DashboardURL,
		log:          log,
		queue:        make(chan reconcile.PassReport, queueSize),
		retryDelays:  []time.Duration{5 * time.Second, 15 * time.Second, 40 * time.Second},
		sendTimeout:  30 * time.Second,
		sentPrompts:  map[string]bool{},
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

// deliver posts one report (when it has pass-level summary news) and any new
// waiver prompt cards, retrying transient failures.
func (n *Notifier) deliver(ctx context.Context, r reconcile.PassReport) {
	if r.HasPassSummary() {
		embed := reportEmbed(r, n.wixSiteID, n.dashboardURL)
		n.sendWithRetry(ctx, "pass report", r.StartedAt, func(sendCtx context.Context) error {
			return n.send(sendCtx, embed)
		})
	}
	for _, p := range r.NewWaiverPrompts {
		if ctx.Err() != nil {
			return
		}
		n.deliverPrompt(ctx, p, r.StartedAt)
	}
}

func (n *Notifier) deliverPrompt(ctx context.Context, p reconcile.WaiverPromptNotice, startedAt time.Time) {
	if n.alreadySentPrompt(ctx, p.WaiverID) {
		return
	}
	embed, comps := waiverPromptMessage(p, n.wixSiteID, n.dashboardURL)
	var chID, msgID string
	ok := n.sendWithRetry(ctx, "waiver prompt", startedAt, func(sendCtx context.Context) error {
		if n.sendComplex != nil {
			var err error
			chID, msgID, err = n.sendComplex(sendCtx, embed, comps)
			return err
		}
		return n.send(sendCtx, embed)
	})
	if !ok {
		return
	}
	n.mu.Lock()
	n.sentPrompts[p.WaiverID] = true
	n.mu.Unlock()
	if n.prompts != nil {
		suggestedID := ""
		if len(p.Candidates) == 1 {
			suggestedID = p.Candidates[0].MemberID
		}
		if err := n.prompts.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{
			WaiverID:          p.WaiverID,
			Status:            domain.WaiverPromptNotified,
			DiscordChannelID:  chID,
			DiscordMessageID:  msgID,
			SuggestedMemberID: suggestedID,
			MatchKind:         p.Kind,
			CreatedAt:         time.Now().UTC(),
		}); err != nil {
			n.log.Error("discord: recording waiver prompt state failed", "waiver_id", p.WaiverID, "err", err)
		}
	}
}

func (n *Notifier) alreadySentPrompt(ctx context.Context, waiverID string) bool {
	n.mu.Lock()
	seen := n.sentPrompts[waiverID]
	n.mu.Unlock()
	if seen {
		return true
	}
	if n.prompts == nil {
		return false
	}
	prompts, err := n.prompts.ListWaiverPrompts(ctx)
	if err != nil {
		return false
	}
	_, exists := prompts[waiverID]
	return exists
}

func (n *Notifier) sendWithRetry(ctx context.Context, label string, startedAt time.Time, fn func(context.Context) error) bool {
	for attempt := 0; ; attempt++ {
		sendCtx, cancel := context.WithTimeout(ctx, n.sendTimeout)
		err := fn(sendCtx)
		cancel()
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			n.log.Warn("discord: shutting down mid-send; "+label+" not sent", "pass_started_at", startedAt)
			return false
		}
		if !retryable(err) || attempt == len(n.retryDelays) {
			msg := "discord: posting " + label + " failed; giving up"
			if hint := accessHint(err); hint != "" {
				msg += "; " + hint
			}
			n.log.Error(msg, "pass_started_at", startedAt, "attempts", attempt+1, "retryable", retryable(err), "err", err)
			return false
		}
		delay := n.retryDelays[attempt]
		n.log.Warn("discord: posting "+label+" failed; retrying",
			"pass_started_at", startedAt, "attempt", attempt+1, "retry_in", delay.String(), "err", err)
		select {
		case <-ctx.Done():
			n.log.Warn("discord: shutting down mid-retry; "+label+" not sent", "pass_started_at", startedAt)
			return false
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
