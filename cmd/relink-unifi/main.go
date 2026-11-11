// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command relink-unifi remaps doorman's stored UniFi user ids onto a new UniFi
// Access controller. It is a one-off for the building move: unifi-migrate copied
// the door users to the new controller with the same emails, but the new
// controller assigned every user a new id, so each members.unifi_user_id is
// stale (the dashboard flags these as stale_unifi_id). Once the move is done
// this command can be deleted.
//
// For each member whose stored id isn't on the controller it finds the new
// user by personal email, else (only with -include-name-matches) by a full name
// exactly one controller user has. Ambiguous matches, and users another member
// already points at, are skipped and reported, never guessed. Members with no
// id, or an id already on the controller, are left alone, so re-running is safe.
//
// It is a dry run unless -apply is passed. -apply takes doorman's lock on
// $STATE_DB_PATH.lock (so stop a check/sync doorman first; a viewer can stay
// up), backs the database up to <db>.bak-<timestamp>, then updates only
// unifi_user_id and writes one audit-log row per change. The token needs only
// People & Groups View.
//
// Cutover:
//
//  1. Stop doorman and copy doorman.db somewhere safe.
//  2. Point UNIFI_BASE_URL, UNIFI_BEARER_TOKEN and UNIFI_BASE_ACCESS_POLICY_ID
//     at the new controller. Don't run sync mode until step 4: deprovision and
//     reactivate fail on stale ids.
//  3. Run relink-unifi, review, then re-run with -apply. Add
//     -include-name-matches only after reviewing those proposals.
//  4. Start doorman in check mode and confirm no stale_unifi_id problems remain
//     on the dashboard; fix any leftovers by hand.
//  5. Switch to sync mode.
//
// Usage:
//
//	UNIFI_BASE_URL=https://<new-console>:12445 UNIFI_BEARER_TOKEN=... \
//	  [UNIFI_TLS_INSECURE=true] go run ./cmd/relink-unifi \
//	  [-db doorman.db] [-include-name-matches] [-apply]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("relink-unifi", flag.ExitOnError)
	dbPath := fs.String("db", os.Getenv("STATE_DB_PATH"), "doorman SQLite database (default $STATE_DB_PATH)")
	doApply := fs.Bool("apply", false, "write the relinks (default is a dry run)")
	includeName := fs.Bool("include-name-matches", false, "also relink members matched only by full name")
	timeout := fs.Duration("timeout", 2*time.Minute, "overall timeout for reading the controller")
	_ = fs.Parse(args)

	client, err := clientFromEnv(*dbPath)
	if err != nil {
		return err
	}
	// OpenSQLite would create an empty database at a mistyped path.
	if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("-db: %w", err)
	}

	if *doApply {
		release, err := store.LockExclusive(*dbPath)
		if err != nil {
			return fmt.Errorf("%w\nstop the check/sync doorman before -apply", err)
		}
		defer release()
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	fmt.Fprintf(w, "==> reading members from %s…\n", *dbPath)
	st, err := store.OpenSQLite(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	members, err := st.ListAll(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "    %d member(s)\n", len(members))

	fmt.Fprintln(w, "==> reading door users from the controller…")
	users, err := client.ListUsers(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "    %d user(s)\n", len(users))

	plan := planRelink(members, users, Options{IncludeNameMatches: *includeName})
	printPlan(w, plan)

	if !*doApply {
		fmt.Fprintln(w, "\nDry run: nothing was written. Re-run with -apply to make the relinks above.")
		return nil
	}
	if len(plan.Relink) == 0 {
		fmt.Fprintln(w, "\nNothing to apply.")
		return nil
	}

	backup := *dbPath + ".bak-" + time.Now().UTC().Format("20060102T150405.000000Z")
	fmt.Fprintf(w, "\n==> backing up the database to %s…\n", backup)
	if err := st.BackupTo(ctx, backup); err != nil {
		return err
	}

	fmt.Fprintln(w, "==> applying…")
	var done, failed int
	for _, c := range plan.Relink {
		if err := apply(ctx, st, c); err != nil {
			fmt.Fprintf(w, "    FAILED %s: %v\n", label(c.Member), err)
			failed++
			continue
		}
		done++
	}
	fmt.Fprintf(w, "    %d relinked\n", done)
	if failed > 0 {
		return fmt.Errorf("%d relink(s) failed; fix the cause and re-run (completed ones are skipped)", failed)
	}
	return nil
}

// apply writes one change: the narrow id update, then its audit row.
func apply(ctx context.Context, st *store.SQLite, c Change) error {
	if err := st.SetUnifiUserID(ctx, c.Member.ID, c.User.ID); err != nil {
		return err
	}
	return st.RecordAuditEntry(ctx, domain.AuditEntry{
		Actor:    "relink-unifi",
		Action:   "relink_unifi",
		TargetID: c.Member.ID,
		Detail:   fmt.Sprintf("unifi_user_id %s → %s (matched by %s)", c.Member.UnifiUserID, c.User.ID, c.Tier),
	})
}

// clientFromEnv builds a client from UNIFI_BASE_URL, UNIFI_BEARER_TOKEN and
// UNIFI_TLS_INSECURE, collecting every problem (and a missing -db) into one
// error.
func clientFromEnv(dbPath string) (*unifi.HTTPClient, error) {
	var problems []string
	if dbPath == "" {
		problems = append(problems, "-db or STATE_DB_PATH must be set")
	}
	baseURL, token := os.Getenv("UNIFI_BASE_URL"), os.Getenv("UNIFI_BEARER_TOKEN")
	if baseURL == "" {
		problems = append(problems, "UNIFI_BASE_URL must be set")
	}
	if token == "" {
		problems = append(problems, "UNIFI_BEARER_TOKEN must be set")
	}
	tlsInsecure := false
	if v := os.Getenv("UNIFI_TLS_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			problems = append(problems, fmt.Sprintf("invalid UNIFI_TLS_INSECURE %q: want true/false", v))
		}
		tlsInsecure = b
	}
	if len(problems) > 0 {
		return nil, errors.New("invalid configuration:\n  - " + strings.Join(problems, "\n  - "))
	}
	return unifi.New(baseURL, token, tlsInsecure), nil
}

func printPlan(w io.Writer, p Plan) {
	change := func(c Change) string {
		return fmt.Sprintf("%s → %s  [%s]", c.Member.UnifiUserID, c.User.ID, c.Tier)
	}
	group(w, "RELINK", len(p.Relink))
	for _, c := range p.Relink {
		fmt.Fprintf(w, "  %-50s %s\n", label(c.Member), change(c))
	}
	group(w, "NAME MATCHES, NOT APPLIED (pass -include-name-matches)", len(p.NameOnly))
	for _, c := range p.NameOnly {
		fmt.Fprintf(w, "  %-50s %s  (%s)\n", label(c.Member), change(c), audit.DisplayName(c.User)+" <"+orNone(c.User.Email)+">")
	}
	group(w, "SKIPPED", len(p.Skipped))
	for _, s := range p.Skipped {
		fmt.Fprintf(w, "  %-50s %s\n", label(s.Member), s.Reason)
	}
	group(w, "STILL STALE (NO MATCH ON CONTROLLER)", len(p.NoMatch))
	for _, m := range p.NoMatch {
		fmt.Fprintf(w, "  %-50s old id %s\n", label(m), m.UnifiUserID)
	}
	group(w, "ORPHAN CONTROLLER USERS (NO MEMBER POINTS AT THEM)", len(p.Orphans))
	for _, u := range p.Orphans {
		fmt.Fprintf(w, "  %-50s %s %s\n", audit.DisplayName(u)+" <"+orNone(u.Email)+">", u.ID, u.Status)
	}

	fmt.Fprintf(w, "\n%d to relink, %d name match(es) held back, %d skipped, %d still stale, %d orphan controller user(s)\n",
		len(p.Relink), len(p.NameOnly), len(p.Skipped), len(p.NoMatch), len(p.Orphans))
	fmt.Fprintf(w, "untouched: %d already on the controller, %d with no UniFi id\n", p.Valid, p.Empty)
}

func group(w io.Writer, title string, n int) {
	if n == 0 {
		return
	}
	fmt.Fprintf(w, "\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Fprintf(w, "║  %s (%d)\n", title, n)
	fmt.Fprintf(w, "╚══════════════════════════════════════════════════════════╝\n")
}

func label(m *domain.Member) string {
	return fmt.Sprintf("%s <%s>", memberName(m), orNone(m.PersonalEmail))
}

func orNone(email string) string {
	if email == "" {
		return "no email"
	}
	return email
}
