// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/cfmakers/doorman/internal/unifi"
)

// importColumns are the users.csv columns import reads. infoColumns follow them
// for the operator's benefit (deciding whose PIN to fill in) and are ignored on
// import, as is any other column a spreadsheet adds.
var (
	importColumns = []string{"email", "first_name", "last_name", "employee_number", "onboard_time", "pin"}
	infoColumns   = []string{"old_had_pin", "nfc_cards", "touch_pass"}
)

// PINs are 4–8 digits on UniFi Access.
const (
	minPINLen = 4
	maxPINLen = 8
)

// Row is one user to import, as read from users.csv.
type Row struct {
	Line           int // CSV line number, for messages
	Email          string
	FirstName      string
	LastName       string
	EmployeeNumber string
	OnboardTime    int64
	PIN            string
}

func (r Row) name() string { return strings.TrimSpace(r.FirstName + " " + r.LastName) }

// activeUsers keeps the ACTIVE door users, sorted by name so the exported sheet
// is easy to work through, and counts the rest.
func activeUsers(users []unifi.User) (active []unifi.User, skipped int) {
	for _, u := range users {
		if u.IsActive() {
			active = append(active, u)
		} else {
			skipped++
		}
	}
	sort.SliceStable(active, func(i, j int) bool {
		a, b := active[i], active[j]
		if !strings.EqualFold(a.LastName, b.LastName) {
			return strings.ToLower(a.LastName) < strings.ToLower(b.LastName)
		}
		return strings.ToLower(a.FirstName) < strings.ToLower(b.FirstName)
	})
	return active, skipped
}

// writeUsers writes users.csv with an empty pin column for the operator to fill in.
func writeUsers(w io.Writer, users []unifi.User) error {
	cw := csv.NewWriter(w)
	_ = cw.Write(append(append([]string{}, importColumns...), infoColumns...))
	for _, u := range users {
		onboard := ""
		if u.OnboardTime > 0 {
			onboard = strconv.FormatInt(u.OnboardTime, 10)
		}
		var cards []string
		for _, c := range u.NFCCards {
			cards = append(cards, c.ID)
		}
		_ = cw.Write([]string{
			u.Email, u.FirstName, u.LastName, u.EmployeeNumber, onboard, "",
			yesNo(u.HasPIN()), strings.Join(cards, " "), yesNo(u.HasTouchPass()),
		})
	}
	cw.Flush()
	return cw.Error()
}

// writeNFC writes the re-tap worklist: one row per NFC card on an exported user.
// Card tokens are deliberately left out — they're the old controller's hashes and
// mean nothing to the new one.
func writeNFC(w io.Writer, users []unifi.User) error {
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"name", "email", "display_id", "alias", "card_type"})
	for _, u := range users {
		for _, c := range u.NFCCards {
			_ = cw.Write([]string{strings.TrimSpace(u.FirstName + " " + u.LastName), u.Email, c.ID, c.Alias, c.Type})
		}
	}
	cw.Flush()
	return cw.Error()
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// readUsers parses and validates users.csv in full, reporting every problem at
// once so a hand-edited file can be fixed in one pass.
func readUsers(r io.Reader) ([]Row, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1 // spreadsheets drop trailing empty cells
	records, err := cr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse csv: %w", err)
	}
	if len(records) == 0 {
		return nil, errors.New("csv is empty")
	}

	col := map[string]int{}
	for i, h := range records[0] {
		if i == 0 {
			h = strings.TrimPrefix(h, "\uFEFF") // Excel's UTF-8 BOM
		}
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	var problems []string
	for _, c := range importColumns {
		if _, ok := col[c]; !ok {
			problems = append(problems, fmt.Sprintf("missing column %q", c))
		}
	}
	if len(problems) > 0 {
		return nil, joinProblems(problems)
	}

	var rows []Row
	seen := map[string]int{} // lowercased email → line
	for i, rec := range records[1:] {
		line := i + 2
		get := func(name string) string {
			if j := col[name]; j < len(rec) {
				return strings.TrimSpace(rec[j])
			}
			return ""
		}
		row := Row{
			Line:           line,
			Email:          get("email"),
			FirstName:      get("first_name"),
			LastName:       get("last_name"),
			EmployeeNumber: get("employee_number"),
			PIN:            get("pin"),
		}
		onboard := get("onboard_time")
		if row.Email == "" && row.FirstName == "" && row.LastName == "" && row.PIN == "" {
			continue // blank spreadsheet row
		}

		if row.FirstName == "" || row.LastName == "" {
			problems = append(problems, fmt.Sprintf("line %d: first_name and last_name are required", line))
		}
		if onboard != "" {
			t, err := strconv.ParseInt(onboard, 10, 64)
			if err != nil || t < 0 {
				problems = append(problems, fmt.Sprintf("line %d: onboard_time %q is not a unix timestamp", line, onboard))
			}
			row.OnboardTime = t
		}
		if msg := checkPIN(row.PIN); msg != "" {
			problems = append(problems, fmt.Sprintf("line %d (%s): %s", line, row.name(), msg))
		}
		if row.Email != "" {
			key := strings.ToLower(row.Email)
			if prev, ok := seen[key]; ok {
				problems = append(problems, fmt.Sprintf("line %d: email %s already used on line %d", line, row.Email, prev))
			}
			seen[key] = line
		}
		rows = append(rows, row)
	}
	if len(problems) > 0 {
		return nil, joinProblems(problems)
	}
	return rows, nil
}

// checkPIN returns why pin is unusable, or "" if it's blank or valid. Messages
// never echo the PIN itself.
func checkPIN(pin string) string {
	if pin == "" {
		return ""
	}
	for _, r := range pin {
		if r < '0' || r > '9' {
			return "pin must contain only digits"
		}
	}
	if len(pin) < minPINLen {
		return fmt.Sprintf("pin has %d digits, want %d–%d (a spreadsheet may have stripped leading zeros — format the column as Text)",
			len(pin), minPINLen, maxPINLen)
	}
	if len(pin) > maxPINLen {
		return fmt.Sprintf("pin has %d digits, want %d–%d", len(pin), minPINLen, maxPINLen)
	}
	return ""
}

func joinProblems(problems []string) error {
	return fmt.Errorf("invalid users.csv:\n  - %s", strings.Join(problems, "\n  - "))
}
