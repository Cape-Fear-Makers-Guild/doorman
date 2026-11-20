// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/cfmakers/doorman/internal/discord"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/web"
	"github.com/spf13/cobra"
)

// sandboxer is sandbox mode's hook into `doorman serve` (issue #145). Only a
// binary built with -tags sandbox has one (sandbox_on.go sets sandboxImpl);
// in every other build it is nil, `serve` has no --sandbox flag, and none of
// the sandbox code is linked in.
type sandboxer interface {
	// Flags registers --sandbox and --scenario on serve.
	Flags(cmd *cobra.Command)
	// Prepare runs after config loads and before the store opens: it picks
	// a throwaway database when STATE_DB_PATH isn't set.
	Prepare(a *app) error
	// Build loads the scenario into fakes, preloads its member rows, and
	// builds the engine and runner against the fakes.
	Build(ctx context.Context, a *app, st store.Store) (*sandboxEnv, error)
}

// sandboxEnv is a built sandbox: the fake-backed deps, plus what the
// dashboard and the offline Discord bot need from the fake world.
type sandboxEnv struct {
	deps *deps
	// web is the /sandbox page's control surface.
	web web.Sandbox
	// now is the fake clock.
	now func() time.Time
	// post receives everything the offline bot would have posted.
	post discord.OfflinePost
	// attachBot hands the offline bot to the world, for the /sandbox page's
	// command buttons.
	attachBot func(simulate func(command string) (*discordgo.MessageEmbed, error))
}

// sandboxImpl is nil unless built with -tags sandbox.
var sandboxImpl sandboxer
