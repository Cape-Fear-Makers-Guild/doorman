// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/config"
	"github.com/cfmakers/doorman/internal/discord"
	"github.com/cfmakers/doorman/internal/heartbeat"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/web"
	"github.com/spf13/cobra"
)

// serveCmd builds `doorman serve`: the web dashboard, the periodic reconcile
// loop in check/sync mode (see config.LoadForServe and the Mode type), and —
// when DISCORD_BOT_TOKEN is set — the Discord bot. The dashboard and the bot
// only ever read from the store; neither calls Wix, Google, or UniFi, so a
// viewer-mode deployment needs no third-party credentials at all.
func (a *app) serveCmd() *cobra.Command {
	var mode string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the web dashboard (plus sync passes in check/sync mode, and the Discord bot if configured)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Stamped before the store is opened and migrated so "uptime" means
			// what a reader expects: how long serve has been running.
			startedAt := time.Now()
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			// a.cfg.Mode/a.cfg.Apply are already fully resolved by
			// PersistentPreRunE (config.LoadForServe), which is why the --mode
			// flag isn't read again here — it only needs to exist so cobra can
			// parse it and root.go's PersistentPreRunE can pull its value.

			if a.cfg.Sandbox {
				if err := sandboxImpl.Prepare(a); err != nil {
					return err
				}
			}

			st, err := store.OpenSQLite(a.cfg.StateDBPath)
			if err != nil {
				return err
			}
			defer st.Close()

			// check/sync mode: build the engine + runner so the dashboard can
			// trigger passes and the periodic loop can run. viewer mode: the
			// dashboard is read-only off whatever another process wrote (runner
			// nil, trigger buttons hidden), even if credentials happen to be set —
			// Mode, not HasIntegrationConfig, decides. Only this branch mutates the
			// store, so only it needs the exclusive lock — a viewer-mode serve is
			// meant to read a database another process is writing.
			var (
				d  *deps
				sb *sandboxEnv
			)
			if a.cfg.Mode != config.ModeViewer {
				release, lockErr := store.LockExclusive(a.cfg.StateDBPath)
				if lockErr != nil {
					return lockErr
				}
				defer release()

				if a.cfg.Sandbox {
					// Fakes instead of clients (issue #145); see sandbox_on.go.
					sb, err = sandboxImpl.Build(ctx, a, st)
					if err == nil {
						d = sb.deps
					}
				} else {
					d, err = a.buildWithStore(ctx, st)
				}
				if err != nil {
					return err
				}

				// A wrong UNIFI_BASE_ACCESS_POLICY_ID creates door users with no
				// access, so refuse to mutate anything on it. Only a definitive
				// "no such policy" counts; a flaky controller is left to the
				// per-pass check.
				if _, perr := d.engine.ValidateBasePolicy(ctx); perr != nil {
					switch {
					case errors.Is(perr, reconcile.ErrPolicyInvalid) && a.cfg.Mode == config.ModeSync:
						return fmt.Errorf("UNIFI_BASE_ACCESS_POLICY_ID %q is not a valid UniFi access policy: %w",
							a.cfg.UnifiBaseAccessPolicyID, perr)
					case errors.Is(perr, reconcile.ErrPolicyInvalid):
						a.log.Error("UNIFI_BASE_ACCESS_POLICY_ID is not a valid UniFi access policy; new members would get no door access",
							"policy_id", a.cfg.UnifiBaseAccessPolicyID, "err", perr)
					default:
						a.log.Warn("could not validate UNIFI_BASE_ACCESS_POLICY_ID at startup", "err", perr)
					}
				}
			}

			// Hold the runner as the interface type: assigning a typed nil
			// *reconcile.Runner into the web.Reconciler param would make a non-nil
			// interface (Go's typed-nil gotcha) and defeat the nil check that hides
			// the trigger buttons. Leaving this nil in viewer mode keeps it a true
			// nil interface.
			var reconciler web.Reconciler
			if d != nil {
				reconciler = d.runner
			}
			webCfg := web.Config{
				Username:        a.cfg.WebUsername,
				Password:        a.cfg.WebPassword,
				Mode:            string(a.cfg.Mode),
				UnifiConsoleURL: a.cfg.UnifiConsoleURL,
				WixSiteID:       a.cfg.WixSiteID,
				Settings:        webSettings(a.cfg),
			}
			if sb != nil {
				webCfg.Now = sb.now
				webCfg.Sandbox = sb.web
			}
			webSrv, err := web.New(st, webCfg, reconciler, a.log)
			if err != nil {
				return err
			}

			// Bound how long a client may hold a connection open so a handful of
			// slow/idle peers can't exhaust the server (Slowloris). The dashboard
			// serves small, quick pages, so these can be generous but finite.
			httpServer := &http.Server{
				Addr:              a.cfg.WebAddr,
				Handler:           webSrv.Handler(),
				ReadHeaderTimeout: 5 * time.Second,
				ReadTimeout:       15 * time.Second,
				WriteTimeout:      30 * time.Second,
				IdleTimeout:       60 * time.Second,
			}

			// The Discord bot is optional and connects outbound only, so it works
			// the same behind the shop's NAT as it does from a laptop. It gets a
			// read-only view of the store (discord.Store), so it can report on
			// member state but never change it.
			if sb != nil {
				if err := a.startOfflineBot(ctx, st, d, sb, startedAt); err != nil {
					return err
				}
			} else if missing := missingDiscordConfig(a.cfg); len(missing) == 0 {
				// In viewer mode there's no runner to ask, so leave Running nil and
				// let the bot report "not reconciling" rather than claim a pass this
				// process would never run.
				var running func() bool
				if d != nil {
					running = func() bool { return d.runner.Status().Running }
				}
				reporter := discord.NewReporter(st, discord.ReporterConfig{
					Mode:      string(a.cfg.Mode),
					StartedAt: startedAt,
					Running:   running,
				})
				// The bot's one write capability: starting a sync pass from
				// /doorman check and /doorman sync (issue #122), through the same
				// runner as the dashboard's buttons. Viewer mode has no runner,
				// so it passes nil and the bot says it can't run passes.
				var sync *discord.Sync
				if d != nil {
					sync = &discord.Sync{Runner: d.runner, Audit: st}
				}
				// A malformed token is a configuration error, so fail fast the way
				// config.Load does — this is not the "Discord is down" case, which
				// Run handles by retrying.
				bot, err := discord.New(
					discord.Config{
						Token:     a.cfg.DiscordBotToken,
						GuildID:   a.cfg.DiscordGuildID,
						ChannelID: a.cfg.DiscordChannelID,
						// Links the Plan page from guard notices (issue #114).
						DashboardURL: a.cfg.DashboardURL,
						WixSiteID:    a.cfg.WixSiteID,
					},
					reporter, sync, a.log)
				if err != nil {
					return err
				}
				// Post each pass's changes and errors to the channel (issue
				// #118). Only a process that runs passes has any to report.
				// SetNotifier must precede the first pass, which it does: the
				// reconcile loop and the dashboard's trigger buttons both start
				// below.
				if d != nil {
					notifier := bot.NewNotifier(discord.NotifierConfig{
						WixSiteID: a.cfg.WixSiteID, DashboardURL: a.cfg.DashboardURL,
					})
					d.engine.SetNotifier(notifier)
					go func() {
						defer func() {
							if r := recover(); r != nil {
								a.log.Error("discord notifier panicked", "panic", r)
							}
						}()
						notifier.Run(ctx)
					}()
				}
				go func() {
					// Run retries connection failures internally, so reaching here
					// means something unrecoverable. Log and let the dashboard and
					// reconcile loop carry on regardless: a Discord problem must
					// never take the door system with it. The recover covers the
					// same promise against a panic, which would otherwise kill the
					// whole process.
					defer func() {
						if r := recover(); r != nil {
							a.log.Error("discord bot panicked", "panic", r)
						}
					}()
					if err := bot.Run(ctx); err != nil {
						a.log.Error("discord bot stopped", "err", err)
					}
				}()
			} else if len(missing) < len(discordVars) {
				// Some but not all: the operator was clearly reaching for a bot, so
				// say why they didn't get one. All of them missing is just a
				// deployment that doesn't use Discord, and needs no comment.
				a.log.Warn("discord bot not started: incomplete configuration",
					"missing", strings.Join(missing, ", "))
			}

			if d != nil {
				logIntegrations(a.log, a.cfg)
				a.log.Info("doorman serve starting: dashboard + reconcile",
					"addr", a.cfg.WebAddr, "mode", a.cfg.Mode, "poll_interval", a.cfg.PollInterval.String(), "apply", a.cfg.Apply,
					"integrations", liveIntegrations(a.cfg))
				go a.reconcileLoop(ctx, d, a.cfg.Apply)
			} else {
				a.log.Info("doorman serve starting: dashboard only, viewer mode "+
					"(the cache reflects whatever the last reconcile pass, run elsewhere, "+
					"wrote to this database)",
					"addr", a.cfg.WebAddr, "mode", a.cfg.Mode)
			}

			go func() {
				<-ctx.Done()
				a.log.Info("doorman shutting down")
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = httpServer.Shutdown(shutdownCtx)
			}()

			if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				return err
			}

			// ctx (the runner's base context) is cancelled by now, so any in-flight
			// reconcile pass — periodic or UI-triggered — is unwinding. Wait for it to
			// reach a clean boundary before exiting rather than killing it mid-pass.
			if d != nil {
				waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				d.runner.Wait(waitCtx)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&mode, "mode", "", "run mode: viewer, check, or sync (default: viewer)")
	if sandboxImpl != nil {
		sandboxImpl.Flags(cmd)
	}
	return cmd
}

// webSettings converts the resolved configuration for the dashboard's Config
// page. Describe has already redacted the secrets.
func webSettings(cfg *config.Config) []web.Setting {
	var out []web.Setting
	for _, st := range cfg.Describe() {
		out = append(out, web.Setting{Name: st.Name, Value: st.Value, Source: st.Source, Secret: st.Secret})
	}
	return out
}

// startOfflineBot is sandbox mode's Discord: a bot that never connects, whose
// commands the /sandbox page runs and whose posts (replies, pass reports)
// land in the page's Discord outbox. It exercises the same Reporter, Sync,
// Notifier, and views a real bot does.
func (a *app) startOfflineBot(ctx context.Context, st store.Store, d *deps, sb *sandboxEnv, startedAt time.Time) error {
	reporter := discord.NewReporter(st, discord.ReporterConfig{
		Mode:      string(a.cfg.Mode),
		StartedAt: startedAt,
		Running:   func() bool { return d.runner.Status().Running },
	})
	bot, err := discord.NewOffline(ctx, discord.Config{DashboardURL: a.cfg.DashboardURL, WixSiteID: a.cfg.WixSiteID}, reporter,
		&discord.Sync{Runner: d.runner, Audit: st}, sb.post, a.log)
	if err != nil {
		return err
	}
	notifier := bot.NewNotifier(discord.NotifierConfig{WixSiteID: a.cfg.WixSiteID, DashboardURL: a.cfg.DashboardURL})
	d.engine.SetNotifier(notifier)
	go notifier.Run(ctx)
	sb.attachBot(func(command string) (*discordgo.MessageEmbed, error) {
		return bot.Simulate(command, "sandbox")
	})
	return nil
}

// discordVars are the env vars the Discord bot needs, in the order they're
// reported. All of them are required together; see missingDiscordConfig.
var discordVars = []string{"DISCORD_BOT_TOKEN", "DISCORD_GUILD_ID", "DISCORD_CHANNEL_ID"}

// missingDiscordConfig returns the names of the Discord settings that are unset,
// empty meaning "start the bot". The bot needs all three — the token to connect,
// and the guild and channel to know who may talk to it — so a partial
// configuration starts no bot at all rather than one with its access controls
// half-applied. It is never a startup error: serve's job is the dashboard and
// the reconcile loop, and neither should be held up by a chat integration.
func missingDiscordConfig(cfg *config.Config) []string {
	var missing []string
	for _, v := range []struct{ name, val string }{
		{"DISCORD_BOT_TOKEN", cfg.DiscordBotToken},
		{"DISCORD_GUILD_ID", cfg.DiscordGuildID},
		{"DISCORD_CHANNEL_ID", cfg.DiscordChannelID},
	} {
		if strings.TrimSpace(v.val) == "" {
			missing = append(missing, v.name)
		}
	}
	return missing
}

// liveIntegrations names what the reconcile loop will actually do under the
// GOOGLE_PROVISIONING/WELCOME_EMAIL switches, for the startup log line (issue
// #120): e.g. "wix, unifi, google, welcome_email". Wix (read) and UniFi are
// always live; the welcome email only counts when Google is on too, since it
// delivers a Google login.
func liveIntegrations(cfg *config.Config) string {
	live := []string{"wix", "unifi"}
	if cfg.GoogleProvisioning {
		live = append(live, "google")
	}
	if cfg.WelcomeEmailLive() {
		live = append(live, "welcome_email")
	}
	return strings.Join(live, ", ")
}

// logIntegrations reports the provisioning switches at startup, and complains
// loudly about WELCOME_EMAIL=on with GOOGLE_PROVISIONING=off: there is no
// Google login to send, so no welcome email will go out despite the setting.
// That's a warning, not a startup error — UniFi-only is a legitimate way to
// run, and the contradictory switch is harmless once it's been pointed out.
func logIntegrations(log *slog.Logger, cfg *config.Config) {
	if !cfg.GoogleProvisioning && cfg.WelcomeEmail {
		log.Error("WELCOME_EMAIL=on has no effect while GOOGLE_PROVISIONING=off: the welcome email "+
			"delivers a Google login, so none will be sent; set WELCOME_EMAIL=off to silence this",
			"google_provisioning", cfg.GoogleProvisioning, "welcome_email", cfg.WelcomeEmail)
	}
	if !cfg.GoogleProvisioning {
		log.Warn("Google provisioning is off: new members get a UniFi door user only, and no Google " +
			"account is created, suspended, or reactivated by the reconcile loop")
	} else if !cfg.WelcomeEmail {
		log.Warn("welcome email is off: new members are not emailed their Google login, and no pass " +
			"resets a password to retry one")
	}
}

// reconcileLoop runs a reconcile pass immediately, then on POLL_INTERVAL, until
// ctx is canceled. Each successful pass pings HEARTBEAT_URL when one is set.
func (a *app) reconcileLoop(ctx context.Context, d *deps, apply bool) {
	hb := heartbeat.New(a.cfg.HeartbeatURL, a.log)
	if hb.Enabled() {
		a.log.Info("heartbeat enabled: each scheduled sync pass pings HEARTBEAT_URL")
	}
	a.tick(ctx, d, apply, hb)
	ticker := time.NewTicker(a.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.tick(ctx, d, apply, hb)
		}
	}
}

// tick runs one scheduled pass and pings the heartbeat only if it finished with
// no errors at all. A failed pass sends nothing: the Discord bot already reports
// it, and the heartbeat's job is to alert once successes stop for a while.
func (a *app) tick(ctx context.Context, d *deps, apply bool, hb *heartbeat.Pinger) {
	sum, err := d.runner.RunSync(ctx, apply)
	if err != nil {
		a.log.Error("reconcile cycle failed", "err", err)
		return
	}
	if sum.Errors == 0 && ctx.Err() == nil {
		hb.Ping(ctx)
	}
}
