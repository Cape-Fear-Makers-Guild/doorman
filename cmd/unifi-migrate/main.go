// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command unifi-migrate copies active door users from one UniFi Access controller
// to another, for the move between buildings. UniFi can import users from CSV but
// can't export them, and the two controllers sit on networks that may not be
// reachable at the same time, so the copy is split in two with a CSV in between:
//
//   - export reads every ACTIVE user from the old controller into users.csv, plus
//     nfc-reenroll.csv, a worklist of NFC cards to re-tap at the new building.
//   - import reads users.csv and registers any user the new controller is
//     missing, assigns the base access policy, and sets PINs from the pin column.
//     It is a dry run unless -apply is passed, and safe to re-run.
//
// PINs can't be copied: the API only returns a PIN's hash. The pin column is for
// PINs the operator already knows; rows left blank get no PIN. NFC card tokens,
// Touch Passes, and face/fingerprint enrollment don't carry over either.
//
// Usage:
//
//	OLD_UNIFI_BASE_URL=https://<old-console>:12445 OLD_UNIFI_BEARER_TOKEN=... \
//	  [UNIFI_TLS_INSECURE=true] go run ./cmd/unifi-migrate export -out users.csv
//
//	NEW_UNIFI_BASE_URL=https://<new-console>:12445 NEW_UNIFI_BEARER_TOKEN=... \
//	  NEW_UNIFI_BASE_ACCESS_POLICY_ID=... [UNIFI_TLS_INSECURE=true] \
//	  go run ./cmd/unifi-migrate import -in users.csv [-apply]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/unifi"
)

const usage = `usage:
  unifi-migrate export -out users.csv [-force]   (reads OLD_UNIFI_* env)
  unifi-migrate import -in users.csv [-apply]    (reads NEW_UNIFI_* env)`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "export":
		err = runExport(os.Args[2:])
	case "import":
		err = runImport(os.Args[2:])
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func runExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	out := fs.String("out", "users.csv", "where to write the users CSV; nfc-reenroll.csv is written beside it")
	force := fs.Bool("force", false, "overwrite -out if it exists (it may already hold PINs you typed in)")
	timeout := fs.Duration("timeout", 2*time.Minute, "overall timeout for reading the controller")
	_ = fs.Parse(args)

	client, err := clientFromEnv("OLD_UNIFI_", nil)
	if err != nil {
		return err
	}
	// Refuse to clobber a sheet that may already have PINs typed into it.
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if *force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(*out, flags, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s already exists (it may hold PINs); pass -force to overwrite", *out)
	}
	if err != nil {
		return err
	}
	defer f.Close()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	fmt.Println("==> reading door users from the old controller…")
	users, err := client.ListUsers(ctx)
	if err != nil {
		os.Remove(*out)
		return err
	}
	active, skipped := activeUsers(users)

	if err := writeUsers(f, active); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}
	nfcPath := filepath.Join(filepath.Dir(*out), "nfc-reenroll.csv")
	if err := writeFile(nfcPath, func(w io.Writer) error { return writeNFC(w, active) }); err != nil {
		return fmt.Errorf("write %s: %w", nfcPath, err)
	}

	var pins, cards, touch int
	for _, u := range active {
		if u.HasPIN() {
			pins++
		}
		cards += len(u.NFCCards)
		if u.HasTouchPass() {
			touch++
		}
	}
	fmt.Printf("    %d active user(s) exported to %s (%d inactive skipped)\n", len(active), *out, skipped)
	fmt.Printf("    %d had a PIN — the API only returns PIN hashes, so fill in the pin column for any you know\n", pins)
	fmt.Printf("    %d NFC card(s) listed in %s — re-tap these at the new building\n", cards, nfcPath)
	fmt.Printf("    %d Touch Pass user(s) — they re-activate the Access app against the new console\n", touch)
	fmt.Println("    Face and fingerprint enrollment isn't exposed by the API; redo it on site.")
	fmt.Println("\nNext: fill in the pin column (keep it formatted as Text), switch networks, then run import.")
	return nil
}

func runImport(args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	in := fs.String("in", "users.csv", "users CSV produced by export")
	doApply := fs.Bool("apply", false, "write to the new controller (default is a dry run)")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall timeout for reading and writing the controller")
	_ = fs.Parse(args)

	var policyID string
	client, err := clientFromEnv("NEW_UNIFI_", func(problems *[]string) {
		if policyID = os.Getenv("NEW_UNIFI_BASE_ACCESS_POLICY_ID"); policyID == "" {
			*problems = append(*problems, "NEW_UNIFI_BASE_ACCESS_POLICY_ID must be set")
		}
	})
	if err != nil {
		return err
	}

	// Validate the whole file before touching the network.
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	rows, err := readUsers(f)
	f.Close()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	fmt.Println("==> checking the base access policy on the new controller…")
	policy, err := client.GetAccessPolicy(ctx, policyID)
	if err != nil {
		return fmt.Errorf("NEW_UNIFI_BASE_ACCESS_POLICY_ID %s: %w", policyID, err)
	}
	fmt.Printf("    %q\n", policy.Name)

	fmt.Println("==> reading door users from the new controller…")
	existing, err := client.ListUsers(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("    %d user(s) already there; %d row(s) in %s\n", len(existing), len(rows), *in)

	plan := buildPlan(rows, existing, policyID)
	printPlan(os.Stdout, plan, policy.Name)

	if !*doApply {
		fmt.Println("\nDry run: nothing was written. Re-run with -apply to make these changes.")
		return nil
	}
	fmt.Println("\n==> applying…")
	if failed := apply(ctx, client, plan, policyID, os.Stdout); failed > 0 {
		return fmt.Errorf("%d row(s) failed; fix the cause and re-run import (completed rows are skipped)", failed)
	}
	fmt.Println("    done")
	return nil
}

// clientFromEnv builds a client from <prefix>BASE_URL and <prefix>BEARER_TOKEN
// plus the shared UNIFI_TLS_INSECURE, collecting every problem (including any
// extra checks) into one error.
func clientFromEnv(prefix string, extra func(problems *[]string)) (*unifi.HTTPClient, error) {
	var problems []string
	baseURL, token := os.Getenv(prefix+"BASE_URL"), os.Getenv(prefix+"BEARER_TOKEN")
	if baseURL == "" {
		problems = append(problems, prefix+"BASE_URL must be set")
	}
	if token == "" {
		problems = append(problems, prefix+"BEARER_TOKEN must be set")
	}
	tlsInsecure := false
	if v := os.Getenv("UNIFI_TLS_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			problems = append(problems, fmt.Sprintf("invalid UNIFI_TLS_INSECURE %q: want true/false", v))
		}
		tlsInsecure = b
	}
	if extra != nil {
		extra(&problems)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return unifi.New(baseURL, token, tlsInsecure), nil
}

func writeFile(path string, fill func(io.Writer) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := fill(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// printPlan groups the plan by outcome. PINs are never printed, only whether one
// will be set.
func printPlan(w io.Writer, plan []Action, policyName string) {
	var register, update, done, skip []Action
	for _, a := range plan {
		switch {
		case a.Skip != "":
			skip = append(skip, a)
		case a.Register:
			register = append(register, a)
		case a.Noop():
			done = append(done, a)
		default:
			update = append(update, a)
		}
	}
	group(w, "REGISTER ON NEW CONTROLLER", register, func(a Action) string { return steps(a) })
	group(w, "UPDATE EXISTING USER", update, func(a Action) string { return steps(a) })
	group(w, "ALREADY MIGRATED", done, func(Action) string { return "" })
	group(w, "SKIPPED", skip, func(a Action) string { return a.Skip })

	var kept, noPIN int
	for _, a := range plan {
		if a.PINKept {
			kept++
		}
		if a.Skip == "" && a.Row.PIN == "" {
			noPIN++
		}
	}
	fmt.Fprintf(w, "\nbase policy: %q\n", policyName)
	fmt.Fprintf(w, "%d row(s) have no PIN in the file and will need one enrolled by hand\n", noPIN)
	if kept > 0 {
		fmt.Fprintf(w, "%d PIN(s) in the file ignored: those users already have a PIN on the new controller\n", kept)
	}
}

func group(w io.Writer, title string, as []Action, detail func(Action) string) {
	if len(as) == 0 {
		return
	}
	fmt.Fprintf(w, "\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Fprintf(w, "║  %s (%d)\n", title, len(as))
	fmt.Fprintf(w, "╚══════════════════════════════════════════════════════════╝\n")
	for _, a := range as {
		if d := detail(a); d != "" {
			fmt.Fprintf(w, "  %-50s %s\n", label(a.Row), d)
		} else {
			fmt.Fprintf(w, "  %s\n", label(a.Row))
		}
	}
}

func label(r Row) string {
	email := r.Email
	if email == "" {
		email = "no email"
	}
	return fmt.Sprintf("%s <%s>", r.name(), email)
}

// steps describes an action's writes, without the PIN value.
func steps(a Action) string {
	var s []string
	if a.Register {
		s = append(s, "register")
	}
	if a.Policy {
		s = append(s, "base policy")
	}
	if a.PIN {
		s = append(s, "PIN: set")
	} else if a.Register {
		s = append(s, "PIN: none")
	}
	return strings.Join(s, ", ")
}
