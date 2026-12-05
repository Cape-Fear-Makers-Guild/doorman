// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package waiverforever

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Waiver statuses.
const (
	StatusApproved = "approved"
	StatusPending  = "pending"
	StatusRevoked  = "revoked"
)

// Waiver is one signed waiver, with the fields doorman reads pulled out by
// title. DOB, Address, and PIN are sensitive: callers use them during a pass
// and never store or log them.
type Waiver struct {
	ID         string
	TrackingID string
	Status     string
	SignedAt   time.Time // zero unless approved
	First      string
	Last       string
	Email      string
	DOB        Date
	Address    Address
	PIN        string // raw, as typed; see NormalizePIN
	Minors     []Minor
}

// Minor is one person listed in a waiver's minors section (a container field).
type Minor struct {
	First string
	Last  string
	DOB   Date
}

// Date is a calendar date. OK is false when the field was missing or
// unreadable.
type Date struct {
	Year  int
	Month time.Month
	Day   int
	OK    bool
}

// Address is a postal address field.
type Address struct {
	Line1, Line2, City, State, Zip string
}

// AdultOn reports whether someone born on d was 18 or older on the calendar
// day of t (in t's location). The 18th birthday itself counts as adult. A
// Feb 29 birthday turns 18 on Mar 1 in a non-leap year.
func (d Date) AdultOn(t time.Time) bool {
	if !d.OK {
		return false
	}
	eighteen := time.Date(d.Year+18, d.Month, d.Day, 0, 0, 0, 0, t.Location())
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	return !day.Before(eighteen)
}

// NormalizePIN turns a PIN typed into the waiver form into a six-digit door
// PIN: spaces and dashes are dropped, what's left must be 1–6 digits, and it's
// left-padded with zeros ("4821" → "004821"). ok is false for anything else
// (letters, more than six digits, empty).
func NormalizePIN(raw string) (pin string, ok bool) {
	s := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, raw)
	if len(s) == 0 || len(s) > 6 {
		return "", false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return strings.Repeat("0", 6-len(s)) + s, true
}

// --- wire types ---

type wireWaiver struct {
	ID         flexString  `json:"id"`
	TrackingID flexString  `json:"tracking_id"`
	Status     string      `json:"status"`
	SignedAt   json.Number `json:"signed_at"`
	Data       []wireField `json:"data"`
}

// wireField is one filled-in field. Only the keys doorman reads are mapped;
// which ones are present depends on Type.
type wireField struct {
	Title string          `json:"title"`
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
	// name_field
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	// date_field
	Year  flexString `json:"year"`
	Month flexString `json:"month"`
	Day   flexString `json:"day"`
	// address_field
	FirstLine  string     `json:"first_line"`
	SecondLine string     `json:"second_line"`
	City       string     `json:"city"`
	State      string     `json:"state"`
	Zipcode    flexString `json:"zipcode"`
	// container_field: one list of fields per entry (per minor)
	ResultList resultList `json:"result_list"`
}

// resultList is a container field's entries. Signed waivers send a list of
// entries, each a list of fields, as the docs show. Other shapes have been
// seen too (the template's sample waiver sends an object), so it also
// accepts a flat list of fields (one entry), an object of entries keyed by
// index, or a single field object, and reads anything else as no entries
// rather than failing the whole response: a minors section doorman can't
// read must never stop it reading the waiver itself.
type resultList [][]wireField

func (r *resultList) UnmarshalJSON(b []byte) error {
	*r = nil
	var groups [][]wireField
	if json.Unmarshal(b, &groups) == nil {
		*r = groups
		return nil
	}
	var flat []wireField
	if json.Unmarshal(b, &flat) == nil {
		if len(flat) > 0 {
			*r = [][]wireField{flat}
		}
		return nil
	}
	var keyed map[string]json.RawMessage
	if json.Unmarshal(b, &keyed) != nil {
		return nil
	}
	// A single field object ({"title": …, "type": …}).
	if _, ok := keyed["type"]; ok {
		var f wireField
		if json.Unmarshal(b, &f) == nil {
			*r = [][]wireField{{f}}
		}
		return nil
	}
	// Entries keyed by index ({"0": [...], "1": [...]}), in key order.
	keys := make([]string, 0, len(keyed))
	for k := range keyed {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, ea := strconv.Atoi(keys[i])
		c, ec := strconv.Atoi(keys[j])
		if ea == nil && ec == nil {
			return a < c
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		var entry resultList
		if json.Unmarshal(keyed[k], &entry) == nil {
			*r = append(*r, entry...)
		}
	}
	return nil
}

// flexString accepts a JSON string or number (ids and date parts are
// documented as one and shown as the other); any other value reads as "".
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*f = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if json.Unmarshal(b, &n) == nil {
		*f = flexString(n.String())
		return nil
	}
	// Anything else (an object, a list, a bool) reads as empty rather than
	// failing the whole response.
	*f = ""
	return nil
}

// text returns a field's value as a string. A number (a number_field, such as
// the door PIN) comes back as its literal digits, never through a float, so
// 123456 stays "123456". Anything else (an object, a list, a bool) is "".
func (f wireField) text() string {
	var s string
	if json.Unmarshal(f.Value, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(f.Value, &n) == nil {
		return n.String()
	}
	return ""
}

// parse pulls the configured fields out of a wire waiver.
func (c *HTTPClient) parse(ww wireWaiver) Waiver {
	w := Waiver{ID: string(ww.ID), TrackingID: string(ww.TrackingID), Status: strings.ToLower(ww.Status)}
	if n, err := ww.SignedAt.Int64(); err == nil && n > 0 {
		w.SignedAt = time.Unix(n, 0).UTC()
	} else if f, err := ww.SignedAt.Float64(); err == nil && f > 0 {
		w.SignedAt = time.Unix(int64(f), 0).UTC()
	}
	byTitle := map[string]wireField{}
	for _, f := range ww.Data {
		t := normTitle(f.Title)
		if _, dup := byTitle[t]; !dup && t != "" {
			byTitle[t] = f
		}
		if f.Type == "container_field" {
			for _, group := range byEntry(f.ResultList) {
				if m, ok := parseMinor(group); ok {
					w.Minors = append(w.Minors, m)
				}
			}
		}
	}
	if f, ok := byTitle[normTitle(c.fields.Name)]; ok {
		w.First, w.Last = parseName(f)
	}
	if f, ok := byTitle[normTitle(c.fields.Email)]; ok {
		w.Email = f.text()
	}
	if f, ok := byTitle[normTitle(c.fields.DOB)]; ok {
		w.DOB = parseDate(f)
	}
	if f, ok := byTitle[normTitle(c.fields.Address)]; ok {
		w.Address = Address{Line1: f.FirstLine, Line2: f.SecondLine, City: f.City, State: f.State, Zip: string(f.Zipcode)}
		if w.Address == (Address{}) {
			w.Address.Line1 = f.text()
		}
	}
	if f, ok := byTitle[normTitle(c.fields.PIN)]; ok {
		w.PIN = f.text()
	}
	return w
}

// byEntry returns a container's groups one per entry (per minor). The docs
// show one group per entry, but signed waivers have been seen grouped by
// question instead: [[name₁, name₂], [dob₁, dob₂]]. The two are told apart
// by the question-grouped layout's shape: every group holds one question
// (all its fields share a title) and no two groups hold the same one. Those
// are transposed into entries, by position. A per-entry layout with one
// question per entry repeats the title across groups, so it's left alone.
func byEntry(groups [][]wireField) [][]wireField {
	seen := map[string]bool{}
	width := 0
	for _, g := range groups {
		if len(g) == 0 {
			return groups
		}
		t := normTitle(g[0].Title)
		for _, f := range g[1:] {
			if normTitle(f.Title) != t {
				return groups
			}
		}
		if seen[t] {
			return groups
		}
		seen[t] = true
		width = max(width, len(g))
	}
	// One group of one field reads the same either way.
	if len(groups) == 0 || (len(groups) == 1 && width == 1) {
		return groups
	}
	out := make([][]wireField, width)
	for _, g := range groups {
		for i, f := range g {
			out[i] = append(out[i], f)
		}
	}
	return out
}

// parseMinor reads one entry of a minors container: its first name field and
// its first date field.
func parseMinor(group []wireField) (Minor, bool) {
	var m Minor
	var named, dated bool
	for _, f := range group {
		switch {
		case f.Type == "name_field" && !named:
			m.First, m.Last = parseName(f)
			named = m.First != "" || m.Last != ""
		case f.Type == "date_field" && !dated:
			m.DOB = parseDate(f)
			dated = m.DOB.OK
		}
	}
	return m, named
}

// parseName reads a name field: first/last parts if present, else the value
// split at its last space.
func parseName(f wireField) (first, last string) {
	first, last = strings.TrimSpace(f.FirstName), strings.TrimSpace(f.LastName)
	if first != "" || last != "" {
		return first, last
	}
	v := strings.Join(strings.Fields(f.text()), " ")
	if i := strings.LastIndex(v, " "); i > 0 {
		return v[:i], v[i+1:]
	}
	return v, ""
}

// dateLayouts are the free-text date formats accepted for a short-answer DOB.
// Two-digit years are left out on purpose: they're ambiguous, and an
// unreadable DOB is flagged rather than guessed.
var dateLayouts = []string{
	"2006-1-2", "1/2/2006", "1-2-2006", "1.2.2006",
	"January 2, 2006", "January 2 2006", "Jan 2, 2006", "Jan 2 2006",
	"2 January 2006", "2 Jan 2006", "20060102",
}

// parseDate reads a date field's year/month/day parts, or else a free-text
// value in one of dateLayouts.
func parseDate(f wireField) Date {
	y, ey := strconv.Atoi(strings.TrimSpace(string(f.Year)))
	mo, em := strconv.Atoi(strings.TrimSpace(string(f.Month)))
	d, ed := strconv.Atoi(strings.TrimSpace(string(f.Day)))
	if ey == nil && em == nil && ed == nil {
		return validDate(y, mo, d)
	}
	v := strings.Join(strings.Fields(f.text()), " ")
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, v); err == nil {
			return validDate(t.Year(), int(t.Month()), t.Day())
		}
	}
	return Date{}
}

// validDate builds a Date, rejecting impossible ones (Feb 30, year 0).
func validDate(y, m, d int) Date {
	if y < 1900 || y > 2200 || m < 1 || m > 12 || d < 1 {
		return Date{}
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Day() != d {
		return Date{}
	}
	return Date{Year: y, Month: time.Month(m), Day: d, OK: true}
}
