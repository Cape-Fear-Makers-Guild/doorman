// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package discord runs Doorman's Discord bot: a gateway (WebSocket) client that
// answers slash commands from the guild's private ops channel. It connects
// outbound only — no inbound port, public URL, or tunnel — so the same code runs
// from a laptop during development and from the on-prem box in production.
//
// The bot reads the state store through a read-only view of it (see Store)
// rather than the full store.Store, so "/status never mutates" is structural
// rather than a promise in a comment. Its one way to change anything is
// starting a sync pass (/doorman check and /doorman sync), through the
// separate, narrow Sync handed to New (sync.go). It also posts sync pass
// reports handed to it by the engine (notifier.go); those arrive as data, not
// store access.
//
// The package is split the way internal/web is: this file is the transport and
// command dispatch, reporter.go gathers the data, and view.go formats it;
// notifier.go and report_view.go are the same split for pass reports, and
// sync.go and sync_view.go for starting a pass.
package discord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// Config configures the bot. A zero Token means the bot is disabled entirely —
// cli/serve.go simply never constructs one.
type Config struct {
	// Token is the bot token from the Discord developer portal
	// (DISCORD_BOT_TOKEN). Secret; never log it.
	Token string
	// GuildID scopes the bot to a single guild: commands are registered against
	// just that guild (where they appear instantly, rather than taking up to an
	// hour to propagate globally), and interactions arriving from anywhere else
	// are refused. Leaving it empty registers globally, which makes the commands
	// usable from every guild the app is installed to — see README.
	GuildID string
	// ChannelID confines the bot to one channel. Unlike GuildID, it is
	// fail-closed: an empty ChannelID refuses every interaction rather than
	// allowing any, so a misconfiguration can never silently widen who can talk
	// to Doorman. cli/serve.go rejects the combination at startup, so in practice
	// this branch only guards against a caller that skipped that check.
	ChannelID string
	// DashboardURL (DASHBOARD_URL) is the dashboard's base URL, so a reply can
	// link to its Plan page. Empty names the page without linking it.
	DashboardURL string
	// WixSiteID (WIX_SITE_ID) lets a pass's reply link each member to their
	// Wix subscription. Empty leaves the names unlinked.
	WixSiteID string
}

// Bot is the running gateway client. Construct with New, then call Run.
type Bot struct {
	// guildID is Config.GuildID; the token is deliberately not retained past
	// New, so the secret isn't reachable from a %+v of a Bot.
	guildID      string
	channelID    string
	dashboardURL string
	wixSiteID    string
	reporter     Reporter
	// sync is nil in viewer mode, where this process runs no passes.
	sync *Sync
	// family wires family-linking commands and interactive waiver prompt cards.
	family  *Family
	log     *slog.Logger
	session *discordgo.Session

	// ctx is Run's context, stored so command handlers — which discordgo invokes
	// on its own goroutines, with no context of their own — can inherit
	// cancellation at shutdown instead of outliving the store they read. Written
	// once before Open (see Run), which is what makes the cross-goroutine read
	// safe.
	ctx       context.Context
	startedAt time.Time
	// now is time.Now, swapped out in tests.
	now func() time.Time
	// offline is set on a bot built by NewOffline (sandbox mode): there is no
	// session, and channel posts go here instead.
	offline OfflinePost
}

// rootCommandName is the single top-level slash command everything hangs off:
// `/doorman <subcommand>`. One namespaced command rather than a scatter of
// top-level verbs keeps Doorman's surface together in Discord's picker and
// leaves room to grow.
const rootCommandName = "doorman"

// subcommand is one `/doorman <name>`: its Discord registration plus the handler
// that answers it. Pairing them means a renamed subcommand can't register
// successfully and then be silently refused by the dispatcher.
type subcommand struct {
	spec   *discordgo.ApplicationCommandOption
	handle handler
}

// handler answers one subcommand. user is who invoked it.
type handler func(b *Bot, ctx context.Context, user *discordgo.User) reply

// guildOnly restricts a command to guilds, keeping it out of DMs with the bot.
var guildOnly = []discordgo.InteractionContextType{discordgo.InteractionContextGuild}

// subcommands is everything `/doorman` can do. Registration is a wholesale
// overwrite (see Run), so removing one here removes it from Discord on the next
// start.
var subcommands = []subcommand{{
	spec: &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        "status",
		Description: "Show Doorman's status: bot health, run mode, last sync pass, member counts",
	},
	handle: (*Bot).statusCommand,
}, {
	spec: &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        "check",
		Description: "Run a read-only check: see what a full sync would change, without changing anything",
	},
	handle: (*Bot).checkCommand,
}, {
	spec: &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        "sync",
		Description: "Run a full sync pass now: apply changes to UniFi Access",
	},
	handle: (*Bot).syncCommand,
}}

// familySubcommand is one `/doorman family <name>`: registered under the
// "family" SubCommandGroup so related actions stay grouped cleanly.
type familySubcommand struct {
	spec   *discordgo.ApplicationCommandOption
	handle func(b *Bot, ctx context.Context, opts []*discordgo.ApplicationCommandInteractionDataOption, user *discordgo.User) reply
}

var familySubcommands = []familySubcommand{{
	spec: &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        "link",
		Description: "Link an unmatched waiver or existing member to an active Family plan",
		Options: []*discordgo.ApplicationCommandOption{{
			Type:         discordgo.ApplicationCommandOptionString,
			Name:         "person",
			Description:  "Unmatched waiver or lapsed/manual member to add (pick from autocomplete)",
			Required:     true,
			Autocomplete: true,
		}, {
			Type:         discordgo.ApplicationCommandOptionString,
			Name:         "sponsor",
			Description:  "Active Family-plan sponsor (pick from autocomplete)",
			Required:     true,
			Autocomplete: true,
		}},
	},
	handle: (*Bot).familyLinkCommand,
}, {
	spec: &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        "pending",
		Description: "List recent unmatched adult waivers to link to a Family plan",
	},
	handle: (*Bot).familyPendingCommand,
}, {
	spec: &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommand,
		Name:        "list",
		Description: "Show active Family-plan sponsors and their linked dependents",
		Options: []*discordgo.ApplicationCommandOption{{
			Type:         discordgo.ApplicationCommandOptionString,
			Name:         "sponsor",
			Description:  "Optional sponsor to filter by (pick from autocomplete)",
			Required:     false,
			Autocomplete: true,
		}},
	},
	handle: (*Bot).familyListCommand,
}}

// rootCommand builds the registration payload from subcommands and command
// groups, so registration and dispatch can never drift apart.
func rootCommand() *discordgo.ApplicationCommand {
	opts := make([]*discordgo.ApplicationCommandOption, 0, len(subcommands)+1)
	for _, sc := range subcommands {
		opts = append(opts, sc.spec)
	}
	famOpts := make([]*discordgo.ApplicationCommandOption, len(familySubcommands))
	for i, sc := range familySubcommands {
		famOpts[i] = sc.spec
	}
	opts = append(opts, &discordgo.ApplicationCommandOption{
		Type:        discordgo.ApplicationCommandOptionSubCommandGroup,
		Name:        "family",
		Description: "Link and view Family-plan members",
		Options:     famOpts,
	})
	return &discordgo.ApplicationCommand{
		Name:        rootCommandName,
		Description: "Doorman membership sync",
		Contexts:    &guildOnly,
		Options:     opts,
	}
}

// New builds a bot against the given reporter. sync is the bot's write surface
// for /doorman check and /doorman sync; pass nil in viewer mode, and both
// commands then say this process can't run passes. New does not touch the
// network; Run does.
func New(cfg Config, reporter Reporter, sync *Sync, log *slog.Logger) (*Bot, error) {
	if reporter == nil {
		return nil, errors.New("discord: nil reporter")
	}
	if log == nil {
		log = slog.Default()
	}
	token := normalizeToken(cfg.Token)
	if token == "" {
		return nil, errors.New("discord: empty bot token")
	}

	session, err := discordgo.New(token)
	if err != nil {
		return nil, fmt.Errorf("discord: new session: %w", err)
	}
	// The bot answers interactions and nothing else: no message content, no
	// member list, no presence. Requesting the narrowest intent keeps it out of
	// Discord's privileged-intent review and means it cannot read channel
	// messages even by accident.
	session.Identify.Intents = discordgo.IntentsNone

	b := &Bot{
		guildID:      cfg.GuildID,
		channelID:    cfg.ChannelID,
		dashboardURL: cfg.DashboardURL,
		wixSiteID:    cfg.WixSiteID,
		reporter:     reporter,
		sync:         sync,
		log:          log,
		session:      session,
		now:          time.Now,
	}
	session.AddHandler(b.onInteraction)
	session.AddHandler(b.onReady)
	return b, nil
}

// normalizeToken prepares a configured token for discordgo. It trims first,
// because a token pasted into .env or a compose file often arrives with a
// trailing newline that would otherwise surface as a baffling 401 at connect
// time rather than as a config problem at startup. discordgo then wants the
// token prefixed with its type; "Bot " is the only one Doorman uses, and an
// already-prefixed value is tolerated so an operator who copied the portal's
// "Bot <token>" string verbatim isn't silently rejected. Returns "" for a token
// that is empty or only whitespace.
func normalizeToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	if strings.HasPrefix(token, "Bot ") {
		return token
	}
	return "Bot " + token
}

// connectBackoff bounds how fast Run retries a failed connect, and how slowly it
// eventually settles. The on-prem box routinely boots before its WAN link is up,
// so "the gateway was unreachable at startup" must be a transient condition the
// bot recovers from on its own, not one that leaves it dead until someone
// notices and restarts the service.
const (
	connectBackoffMin = 2 * time.Second
	connectBackoffMax = 5 * time.Minute
)

// Run connects to the gateway, registers the slash commands, and blocks until
// ctx is canceled. A failed connect is retried with capped exponential backoff
// rather than returned: discordgo reconnects on its own only *after* one
// successful Open, so without this a network blip at startup would disable the
// bot permanently.
//
// Registered commands are deliberately left in place across restarts — they're
// per-application state, not per-connection, and tearing them down on shutdown
// would make every restart a window where /status doesn't exist.
func (b *Bot) Run(ctx context.Context) error {
	// Publish ctx and the start time before Open, not after: Open is what spawns
	// the goroutines that dispatch interactions, so writing these first gives the
	// handlers' reads a happens-before edge instead of racing them.
	b.ctx = ctx
	b.startedAt = b.now()

	backoff := connectBackoffMin
	for {
		err := b.connect()
		if err == nil {
			<-ctx.Done()
			b.log.Info("discord: shutting down")
			if closeErr := b.session.Close(); closeErr != nil {
				b.log.Warn("discord: closing gateway", "err", closeErr)
			}
			return nil
		}

		// Close whatever half-open state a failed attempt left behind, so the
		// next Open starts clean. It errors when there's no connection to close,
		// which is the common case here and not worth reporting.
		_ = b.session.Close()

		b.log.Warn("discord: connect failed, retrying", "err", err, "retry_in", backoff.String())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > connectBackoffMax {
			backoff = connectBackoffMax
		}
	}
}

// connect performs one attempt: open the gateway and register the commands.
func (b *Bot) connect() error {
	if err := b.session.Open(); err != nil {
		return fmt.Errorf("open gateway: %w", err)
	}
	// Open returns nil even if the first gateway packet wasn't READY, in which
	// case State.User is nil and the registration below would panic.
	if b.session.State == nil || b.session.State.User == nil {
		return errors.New("gateway connected but sent no READY")
	}

	// Overwrite rather than create-each: this is idempotent across restarts and
	// prunes commands dropped from `commands` in a past release, where a plain
	// create would leave them behind forever.
	specs := []*discordgo.ApplicationCommand{rootCommand()}
	if _, err := b.session.ApplicationCommandBulkOverwrite(b.session.State.User.ID, b.guildID, specs); err != nil {
		return fmt.Errorf("register commands: %w", err)
	}

	scope := "global"
	if b.guildID != "" {
		scope = "guild " + b.guildID
	}
	b.log.Info("discord: ready",
		"user", b.session.State.User.Username,
		"command", "/"+rootCommandName,
		"subcommands", len(subcommands),
		"scope", scope,
		"channel", b.channelID)
	b.checkChannelAccess(b.session.State.User.ID)
	return nil
}

// postPermissions are what the bot needs in its channel to post pass reports.
// /status needs none of them (interaction replies bypass channel permissions),
// so a missing one only shows up when the first report fails — this check
// surfaces it at startup instead.
var postPermissions = []struct {
	bit  int64
	name string
}{
	{discordgo.PermissionViewChannel, "View Channel"},
	{discordgo.PermissionSendMessages, "Send Messages"},
	{discordgo.PermissionEmbedLinks, "Embed Links"},
}

// checkChannelAccess logs a warning if the bot can't post pass reports to its
// channel. It is advisory only: a failure here never stops the bot.
func (b *Bot) checkChannelAccess(botUserID string) {
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()
	perms, err := b.session.UserChannelPermissions(botUserID, b.channelID, discordgo.WithContext(ctx))
	if err != nil {
		if hint := accessHint(err); hint != "" {
			b.log.Warn("discord: bot cannot post pass reports to its channel; "+hint, "channel", b.channelID, "err", err)
		} else {
			b.log.Warn("discord: could not check the bot's channel permissions", "channel", b.channelID, "err", err)
		}
		return
	}
	if missing := missingPostPermissions(perms); len(missing) > 0 {
		b.log.Warn("discord: bot cannot post pass reports to its channel; "+grantHint,
			"channel", b.channelID, "missing", strings.Join(missing, ", "))
	}
}

// missingPostPermissions names the postPermissions absent from perms.
// Administrator implies them all.
func missingPostPermissions(perms int64) []string {
	if perms&discordgo.PermissionAdministrator != 0 {
		return nil
	}
	var missing []string
	for _, p := range postPermissions {
		if perms&p.bit == 0 {
			missing = append(missing, p.name)
		}
	}
	return missing
}

// grantHint says how to fix a bot that can't post. A private channel is the
// usual cause: the bot's server-wide role doesn't reach into it.
const grantHint = "in the channel's settings (Edit Channel → Permissions), add the bot or its role " +
	"and allow View Channel, Send Messages, and Embed Links"

// accessHint returns grantHint for the two errors Discord gives a bot that
// lacks access to the channel (50001 Missing Access: it can't see the channel;
// 50013 Missing Permissions: it can't post there), or "" for anything else.
func accessHint(err error) string {
	var rest *discordgo.RESTError
	if errors.As(err, &rest) && rest.Message != nil {
		switch rest.Message.Code {
		case discordgo.ErrCodeMissingAccess, discordgo.ErrCodeMissingPermissions:
			return grantHint
		}
	}
	return ""
}

func (b *Bot) onReady(_ *discordgo.Session, r *discordgo.Ready) {
	b.log.Info("discord: gateway connected", "user", r.User.Username, "guilds", len(r.Guilds))
}

// onInteraction dispatches an application-command interaction to its handler.
//
// discordgo runs every handler on a bare goroutine and the library contains no
// recover() of its own, so an unhandled panic here would take down the whole
// doorman process — the door system dying because of a Discord code path. The
// recover is what actually enforces "a Discord problem must never take Doorman
// with it"; the error returns elsewhere only cover the failures we anticipated.
func (b *Bot) onInteraction(s *discordgo.Session, i *discordgo.InteractionCreate) {
	defer func() {
		if r := recover(); r != nil {
			b.log.Error("discord: handler panicked", "panic", r)
		}
	}()

	if !b.allows(i.GuildID, i.ChannelID) {
		b.log.Warn("discord: ignoring interaction from outside the configured channel",
			"guild", i.GuildID, "channel", i.ChannelID)
		return
	}

	switch i.Type {
	case discordgo.InteractionApplicationCommand:
		handle := lookup(i.ApplicationCommandData())
		if handle == nil {
			// Only reachable from a stale registration. Leaving it unanswered surfaces
			// as "the application did not respond" in Discord, which is more visible
			// than a reply that hides the mismatch.
			b.log.Warn("discord: unknown command", "command", i.ApplicationCommandData().Name)
			return
		}
		b.respond(s, i, handle)
	case discordgo.InteractionApplicationCommandAutocomplete:
		b.onAutocomplete(s, i)
	case discordgo.InteractionMessageComponent:
		b.onComponent(s, i)
	case discordgo.InteractionModalSubmit:
		b.onModalSubmit(s, i)
	}
}

// allows reports whether an interaction from this guild and channel may be
// answered.
//
// The channel check is fail-closed: an unset ChannelID allows nothing. That's
// the opposite of the guild check, which treats "unset" as "registered
// globally, so any guild", and it's deliberate — a forgotten channel setting
// should shut the bot up, never quietly open it to the whole server.
func (b *Bot) allows(guildID, channelID string) bool {
	if b.channelID == "" || channelID != b.channelID {
		return false
	}
	// Defence in depth behind the guild-scoped registration: if the commands were
	// ever registered globally (GuildID unset) the app would answer from any
	// guild it's installed to, so refuse anything from outside the configured one.
	if b.guildID != "" && guildID != b.guildID {
		return false
	}
	return true
}

// lookup resolves an interaction to its subcommand handler, or nil if the
// command isn't one we registered.
func lookup(data discordgo.ApplicationCommandInteractionData) handler {
	if data.Name != rootCommandName || len(data.Options) == 0 {
		return nil
	}
	top := data.Options[0]
	for _, sc := range subcommands {
		if sc.spec.Name == top.Name {
			return sc.handle
		}
	}
	if top.Name == "family" && len(top.Options) > 0 {
		sub := top.Options[0]
		for _, sc := range familySubcommands {
			if sc.spec.Name == sub.Name {
				opts := sub.Options
				fn := sc.handle
				return func(b *Bot, ctx context.Context, user *discordgo.User) reply {
					return fn(b, ctx, opts, user)
				}
			}
		}
	}
	return nil
}

// respond acknowledges the interaction immediately, then edits the real answer
// in once the handler has it.
//
// Discord expires an unacknowledged interaction after three seconds. The store
// this reads is opened with SetMaxOpenConns(1) and shares that single connection
// with the dashboard and the reconcile writer's multi-statement transactions, so
// a read that is normally instant can queue behind a pass. Deferring first turns
// that from "the command visibly fails" into "the reply takes a moment", and
// gives the handler the full 15-minute follow-up window instead of three seconds.
//
// If the handler started a pass, the reply is later edited into the pass's
// outcome (see awaitOutcome).
func (b *Bot) respond(s *discordgo.Session, i *discordgo.InteractionCreate, handle handler) {
	ackedAt := b.now()
	err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	})
	if err != nil {
		// Nothing further will land if the ack failed, so don't do the work.
		b.log.Error("discord: acknowledging interaction", "err", err)
		return
	}

	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	r := handle(b, ctx, interactionUser(i))

	params := &discordgo.WebhookParams{
		Embeds:     []*discordgo.MessageEmbed{r.embed},
		Components: r.components,
	}
	if r.ephemeral {
		params.Flags = discordgo.MessageFlagsEphemeral
	}
	msg, err := s.FollowupMessageCreate(i.Interaction, true, params)
	if err != nil {
		b.log.Error("discord: sending response", "err", err)
	}
	if r.done == nil {
		return
	}
	// Without a reply to edit, the outcome is posted as a new message instead.
	var edit func(context.Context, *discordgo.MessageEmbed) error
	if msg != nil {
		edit = func(ctx context.Context, e *discordgo.MessageEmbed) error {
			_, err := s.FollowupMessageEdit(i.Interaction, msg.ID, &discordgo.WebhookEdit{
				Embeds: &[]*discordgo.MessageEmbed{e},
			}, discordgo.WithContext(ctx))
			return err
		}
	}
	// A pass can outlast this handler by many minutes, so wait on a separate
	// goroutine rather than holding discordgo's.
	go b.awaitOutcome(ctx, r, edit, b.postEmbed, ackedAt)
}

func (b *Bot) statusCommand(ctx context.Context, _ *discordgo.User) reply {
	return reply{embed: b.statusEmbed(ctx)}
}

// statusEmbed answers /status. It returns the embed rather than sending it, so
// the whole decision — including the failure path — is testable without a
// gateway connection.
func (b *Bot) statusEmbed(ctx context.Context) *discordgo.MessageEmbed {
	snap, err := b.reporter.Snapshot(ctx)
	if err != nil {
		// The detail goes to the operator's logs, not into a channel: it wraps
		// driver errors that can carry the database path and other internals.
		b.log.Error("discord: /status snapshot failed", "err", err)
		return errorEmbed()
	}
	snap.Uptime = b.now().Sub(b.startedAt)
	if b.session != nil {
		snap.GatewayLatency = b.session.HeartbeatLatency()
	}
	return statusEmbed(snap)
}
