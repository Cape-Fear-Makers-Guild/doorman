// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// stubReporter stands in for the store so the /status handler's success and
// failure paths can both be driven without a database or a gateway connection.
type stubReporter struct {
	snap Snapshot
	err  error
}

func (s stubReporter) Snapshot(context.Context) (Snapshot, error) { return s.snap, s.err }

func testBot(t *testing.T, r Reporter) *Bot {
	t.Helper()
	b, err := New(Config{Token: "t", GuildID: "g", ChannelID: "c"}, r, nil, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b
}

func TestNewRejectsBadConfig(t *testing.T) {
	if _, err := New(Config{}, stubReporter{}, nil, testLogger()); err == nil {
		t.Error("New with an empty token succeeded, want an error")
	}
	if _, err := New(Config{Token: "   "}, stubReporter{}, nil, testLogger()); err == nil {
		t.Error("New with a whitespace-only token succeeded, want an error")
	}
	if _, err := New(Config{Token: "t"}, nil, nil, testLogger()); err == nil {
		t.Error("New with a nil reporter succeeded, want an error")
	}
	// A nil logger must be defaulted, not left to panic on the first log call
	// (matching web.New).
	if _, err := New(Config{Token: "t"}, stubReporter{}, nil, nil); err != nil {
		t.Errorf("New with a nil logger: %v", err)
	}
}

func TestNormalizeToken(t *testing.T) {
	cases := []struct{ in, want string }{
		{"abc.def", "Bot abc.def"},
		{"Bot abc.def", "Bot abc.def"}, // already prefixed: don't double it
		{"abc.def\n", "Bot abc.def"},   // trailing newline from a pasted .env
		{"  abc.def  ", "Bot abc.def"},
		{"", ""},
		{"   ", ""},
	}
	for _, c := range cases {
		if got := normalizeToken(c.in); got != c.want {
			t.Errorf("normalizeToken(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// The bot answers interactions only. Requesting a privileged intent would let it
// read every message in the guild, so pin the handshake it sends.
func TestNewRequestsNoIntents(t *testing.T) {
	b := testBot(t, stubReporter{})
	if b.session.Identify.Intents != 0 {
		t.Errorf("Intents = %d, want none", b.session.Identify.Intents)
	}
}

// Discord rejects a malformed registration at connect time rather than compile
// time, which would leave the bot silently unable to answer anything.
func TestRootCommandIsWellFormed(t *testing.T) {
	root := rootCommand()
	if n := len(root.Description); n == 0 || n > 100 {
		t.Errorf("description is %d chars, want 1..100", n)
	}
	// Keep the bot out of DMs: /doorman is for the ops channel, and a DM-capable
	// command is reachable by anyone who can find the app.
	if root.Contexts == nil || len(*root.Contexts) != 1 || (*root.Contexts)[0] != discordgo.InteractionContextGuild {
		t.Error("root command is not restricted to guilds")
	}
	if len(root.Options) != len(subcommands)+1 {
		t.Errorf("registered %d options for %d subcommands + 1 family group", len(root.Options), len(subcommands))
	}

	if len(subcommands) == 0 {
		t.Fatal("no subcommands registered")
	}
	for _, sc := range subcommands {
		if sc.spec.Name != strings.ToLower(sc.spec.Name) || strings.Contains(sc.spec.Name, " ") {
			t.Errorf("subcommand %q must be lowercase with no spaces", sc.spec.Name)
		}
		if n := len(sc.spec.Description); n == 0 || n > 100 {
			t.Errorf("subcommand %q description is %d chars, want 1..100", sc.spec.Name, n)
		}
		if sc.spec.Type != discordgo.ApplicationCommandOptionSubCommand {
			t.Errorf("subcommand %q has type %v, want a subcommand", sc.spec.Name, sc.spec.Type)
		}
		// Dispatch resolves through this same table, so a subcommand that
		// registers without a handler would be accepted and then ignored.
		if sc.handle == nil {
			t.Errorf("subcommand %q has no handler", sc.spec.Name)
		}
	}
	for _, sc := range familySubcommands {
		if sc.spec.Name != strings.ToLower(sc.spec.Name) || strings.Contains(sc.spec.Name, " ") {
			t.Errorf("family subcommand %q must be lowercase with no spaces", sc.spec.Name)
		}
		if n := len(sc.spec.Description); n == 0 || n > 100 {
			t.Errorf("family subcommand %q description is %d chars, want 1..100", sc.spec.Name, n)
		}
		if sc.spec.Type != discordgo.ApplicationCommandOptionSubCommand {
			t.Errorf("family subcommand %q has type %v, want a subcommand", sc.spec.Name, sc.spec.Type)
		}
		if sc.handle == nil {
			t.Errorf("family subcommand %q has no handler", sc.spec.Name)
		}
	}
}

// Every registered subcommand must be reachable through the dispatcher, and
// nothing else may be. This is what stops a rename from producing a command
// Discord offers but the bot refuses.
func TestLookupResolvesEverySubcommand(t *testing.T) {
	for _, sc := range subcommands {
		data := discordgo.ApplicationCommandInteractionData{
			Name:    rootCommandName,
			Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: sc.spec.Name}},
		}
		if lookup(data) == nil {
			t.Errorf("lookup(%s %s) = nil, want its handler", rootCommandName, sc.spec.Name)
		}
	}
	for _, sc := range familySubcommands {
		data := discordgo.ApplicationCommandInteractionData{
			Name: rootCommandName,
			Options: []*discordgo.ApplicationCommandInteractionDataOption{{
				Name:    "family",
				Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: sc.spec.Name}},
			}},
		}
		if lookup(data) == nil {
			t.Errorf("lookup(%s family %s) = nil, want its handler", rootCommandName, sc.spec.Name)
		}
	}

	unknown := []discordgo.ApplicationCommandInteractionData{
		{Name: rootCommandName, Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "nope"}}},
		{Name: rootCommandName}, // bare /doorman with no subcommand
		{Name: "status", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "status"}}},
	}
	for _, data := range unknown {
		if lookup(data) != nil {
			t.Errorf("lookup(%+v) resolved, want nil", data)
		}
	}
}

// The channel gate is fail-closed: an unconfigured channel must answer nothing,
// rather than falling open to the whole guild.
func TestAllows(t *testing.T) {
	cases := []struct {
		name                 string
		botGuild, botChannel string
		gotGuild, gotChannel string
		want                 bool
	}{
		{"configured channel", "g", "c", "g", "c", true},
		{"another channel", "g", "c", "g", "other", false},
		{"another guild", "g", "c", "other", "c", false},
		{"no channel configured", "g", "", "g", "c", false},
		{"no channel configured, none supplied", "g", "", "g", "", false},
		{"any guild when unscoped", "", "c", "whatever", "c", true},
	}
	for _, c := range cases {
		b := &Bot{guildID: c.botGuild, channelID: c.botChannel}
		if got := b.allows(c.gotGuild, c.gotChannel); got != c.want {
			t.Errorf("%s: allows(%q, %q) = %v, want %v", c.name, c.gotGuild, c.gotChannel, got, c.want)
		}
	}
}

// /status must always produce something to say. A store that errors is the
// interesting case: if this path ever returned no embed, Discord would show
// "the application did not respond" and the operator would learn nothing.
func TestStatusEmbedAlwaysAnswers(t *testing.T) {
	t.Run("store failure", func(t *testing.T) {
		b := testBot(t, stubReporter{err: errors.New("disk on fire")})
		e := b.statusEmbed(context.Background())
		if e == nil {
			t.Fatal("no embed returned")
		}
		if e.Color != badColor {
			t.Errorf("color = %#x, want the error colour %#x", e.Color, badColor)
		}
		// The reply lands in a channel; the underlying error can name the
		// database path, so it must stay in the logs.
		if strings.Contains(e.Description, "disk on fire") {
			t.Errorf("description leaks the internal error: %q", e.Description)
		}
		if e.Description == "" {
			t.Error("error embed says nothing at all")
		}
	})

	t.Run("success", func(t *testing.T) {
		b := testBot(t, stubReporter{snap: Snapshot{
			Mode: "sync", Version: "abc1234", Members: 2, ActiveMembers: 1,
		}})
		b.startedAt = time.Now().Add(-3 * time.Hour)

		e := b.statusEmbed(context.Background())
		if e.Color != accentColor {
			t.Errorf("color = %#x, want %#x", e.Color, accentColor)
		}
		var body strings.Builder
		for _, f := range e.Fields {
			body.WriteString(f.Name + " " + f.Value + "\n")
		}
		// Uptime comes from the bot's own clock, not the reporter's snapshot.
		for _, want := range []string{"sync", "1 active of 2", "abc1234", "up 3h"} {
			if !strings.Contains(body.String(), want) {
				t.Errorf("embed missing %q; got:\n%s", want, body.String())
			}
		}
	})
}

func TestMissingPostPermissions(t *testing.T) {
	all := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks)
	cases := []struct {
		perms int64
		want  string
	}{
		{all, ""},
		{discordgo.PermissionAdministrator, ""},
		{0, "View Channel, Send Messages, Embed Links"},
		{discordgo.PermissionViewChannel | discordgo.PermissionSendMessages, "Embed Links"},
	}
	for _, c := range cases {
		if got := strings.Join(missingPostPermissions(c.perms), ", "); got != c.want {
			t.Errorf("missingPostPermissions(%b) = %q, want %q", c.perms, got, c.want)
		}
	}
}

func TestAccessHint(t *testing.T) {
	coded := func(code int) error {
		return &discordgo.RESTError{
			Response: &http.Response{StatusCode: http.StatusForbidden},
			Message:  &discordgo.APIErrorMessage{Code: code},
		}
	}
	if accessHint(coded(discordgo.ErrCodeMissingAccess)) == "" ||
		accessHint(coded(discordgo.ErrCodeMissingPermissions)) == "" {
		t.Error("missing access/permissions should carry the grant hint")
	}
	if accessHint(coded(discordgo.ErrCodeUnknownChannel)) != "" || accessHint(errors.New("network")) != "" {
		t.Error("unrelated errors should carry no hint")
	}
}
