// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// OfflinePost receives what an offline bot would have posted to its channel.
// kind is "report" for a pass report (the Notifier) and "outcome" for the
// follow-up to a /doorman check or sync.
type OfflinePost func(kind string, embed *discordgo.MessageEmbed)

// NewOffline builds a bot that never connects to Discord, for sandbox mode:
// Simulate answers commands directly, and everything the bot would have
// posted goes to post instead. Its Notifier (NewNotifier) delivers to post
// too. ctx bounds the bot's lifetime the way Run's does for a real bot: a
// started pass's outcome is awaited on it.
func NewOffline(ctx context.Context, cfg Config, reporter Reporter, sync *Sync, post OfflinePost, log *slog.Logger) (*Bot, error) {
	if reporter == nil {
		return nil, fmt.Errorf("discord: nil reporter")
	}
	if post == nil {
		return nil, fmt.Errorf("discord: nil offline post")
	}
	if log == nil {
		log = slog.Default()
	}
	b := &Bot{
		guildID:      cfg.GuildID,
		channelID:    cfg.ChannelID,
		dashboardURL: cfg.DashboardURL,
		wixSiteID:    cfg.WixSiteID,
		reporter:     reporter,
		sync:         sync,
		log:          log,
		offline:      post,
		ctx:          ctx,
		now:          time.Now,
	}
	b.startedAt = b.now()
	return b, nil
}

// Simulate runs `/doorman <command>` as username would, without Discord, and
// returns the bot's immediate reply. Commands may be top-level ("status",
// "check", "sync") or grouped ("family list", "family pending"). If the command
// started a pass, the outcome arrives later through the offline post as
// "outcome". Only an offline bot (NewOffline) can simulate.
func (b *Bot) Simulate(command, username string) (*discordgo.MessageEmbed, error) {
	if b.offline == nil {
		return nil, fmt.Errorf("discord: Simulate needs an offline bot")
	}
	var handle handler
	parts := strings.Fields(command)
	switch {
	case len(parts) == 1:
		for _, sc := range subcommands {
			if sc.spec.Name == parts[0] {
				handle = sc.handle
			}
		}
	case len(parts) == 2 && parts[0] == "family":
		for _, sc := range familySubcommands {
			if sc.spec.Name == parts[1] {
				fn := sc.handle
				handle = func(b *Bot, ctx context.Context, user *discordgo.User) reply {
					return fn(b, ctx, nil, user)
				}
			}
		}
	}
	if handle == nil {
		return nil, fmt.Errorf("discord: no /%s %s command", rootCommandName, command)
	}
	user := &discordgo.User{ID: "sandbox-" + username, Username: username}
	r := handle(b, b.ctx, user)
	if r.done != nil {
		post := func(_ context.Context, e *discordgo.MessageEmbed) error {
			b.offline("outcome", e)
			return nil
		}
		go b.awaitOutcome(b.ctx, r, nil, post, b.now())
	}
	return r.embed, nil
}
