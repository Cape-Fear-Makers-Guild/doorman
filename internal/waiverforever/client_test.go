// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package waiverforever

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeAPI serves the testdata fixtures and records the search requests.
type fakeAPI struct {
	t        *testing.T
	searches []searchRequest
	sample   string // fixture for getSampleWaiver
	status   int    // non-zero: every response has this status
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Api-Key") != "key-123" {
		http.Error(w, `{"result": false, "msg": "invalid api key"}`, http.StatusForbidden)
		return
	}
	if f.status != 0 {
		http.Error(w, `{"result": false, "msg": "nope"}`, f.status)
		return
	}
	serve := func(name string) {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.t.Fatal(err)
		}
		w.Write(b)
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/openapi/v1/waiver/search":
		var req searchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.t.Fatal(err)
		}
		f.searches = append(f.searches, req)
		serve(map[int]string{1: "search_page1.json", 2: "search_page2.json"}[req.Page])
	case r.URL.Path == "/openapi/v1/auth/userInfo":
		serve("userinfo.json")
	case r.URL.Path == "/openapi/v1/template/tmpl-1/getSampleWaiver":
		serve(f.sample)
	default:
		http.NotFound(w, r)
	}
}

func newTestClient(t *testing.T, api *fakeAPI, key string) *HTTPClient {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	c := New(key, "tmpl-1", Fields{})
	c.baseURL = srv.URL
	return c
}

func TestListApprovedPagesAndExtractsFields(t *testing.T) {
	api := &fakeAPI{t: t}
	c := newTestClient(t, api, "key-123")
	got, err := c.ListApproved(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(api.searches) != 2 {
		t.Fatalf("searches = %d, want 2 (paging up to total)", len(api.searches))
	}
	for i, s := range api.searches {
		if s.Status != "approved" || len(s.TemplateIDs) != 1 || s.TemplateIDs[0] != "tmpl-1" || s.Page != i+1 {
			t.Errorf("search %d = %+v", i, s)
		}
	}
	if len(got) != 3 {
		t.Fatalf("got %d waivers, want 3", len(got))
	}

	alice := got[0]
	if alice.ID != "wv-alice" || alice.TrackingID != "trk-alice" || alice.First != "Alice" || alice.Last != "Nguyen" {
		t.Errorf("alice identity = %+v", alice)
	}
	if alice.Email != "Alice.Nguyen@Example.com" {
		t.Errorf("alice email = %q (trimmed, not yet normalized)", alice.Email)
	}
	if want := (Date{1990, time.March, 14, true}); alice.DOB != want {
		t.Errorf("alice DOB = %+v, want %+v", alice.DOB, want)
	}
	if !alice.SignedAt.Equal(time.Unix(1735732800, 0)) {
		t.Errorf("alice signed_at = %v", alice.SignedAt)
	}
	if alice.Address.City != "Wilmington" || alice.Address.Zip != "28401" {
		t.Errorf("alice address = %+v", alice.Address)
	}
	if alice.PIN != "4821" {
		t.Errorf("alice PIN = %q", alice.PIN)
	}
	if len(alice.Minors) != 2 {
		t.Fatalf("alice minors = %+v", alice.Minors)
	}
	if m := alice.Minors[0]; m.First != "Kai" || m.Last != "Nguyen" || !m.DOB.OK || m.DOB.Year != 2015 {
		t.Errorf("minor 0 = %+v", m)
	}
	if m := alice.Minors[1]; m.First != "Mai" || m.Last != "Nguyen" || m.DOB.OK {
		t.Errorf("minor 1 (name from value, no DOB) = %+v", m)
	}

	bob := got[1]
	if bob.ID != "4242" {
		t.Errorf("numeric id = %q, want \"4242\"", bob.ID)
	}
	if bob.First != "Bob" || bob.Last != "Okafor" {
		t.Errorf("short-answer name, title case-insensitive = %q %q", bob.First, bob.Last)
	}
	if want := (Date{1985, time.July, 4, true}); bob.DOB != want {
		t.Errorf("short-answer DOB = %+v, want %+v", bob.DOB, want)
	}
	if bob.PIN != "12a456" {
		t.Errorf("bob PIN = %q", bob.PIN)
	}

	if carol := got[2]; carol.DOB.OK {
		t.Errorf("unreadable DOB parsed as %+v", carol.DOB)
	}
}

func TestListApprovedForbidden(t *testing.T) {
	c := newTestClient(t, &fakeAPI{t: t}, "wrong-key")
	_, err := c.ListApproved(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
		t.Fatalf("err = %v, want a 403 APIError", err)
	}
	if strings.Contains(err.Error(), "wrong-key") {
		t.Errorf("error leaks the API key: %v", err)
	}
}

func TestListApprovedTruncated(t *testing.T) {
	// A server that says total 5 but runs dry after 3 is a partial list.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req searchRequest
		json.NewDecoder(r.Body).Decode(&req)
		if req.Page == 1 {
			w.Write([]byte(`{"result":true,"msg":"","data":{"page":1,"per_page":100,"total":5,"waivers":[{"id":"a","status":"approved"},{"id":"b","status":"approved"},{"id":"c","status":"approved"}]}}`))
			return
		}
		w.Write([]byte(`{"result":true,"msg":"","data":{"page":2,"per_page":100,"total":5,"waivers":[]}}`))
	}))
	defer srv.Close()
	c := New("k", "t", Fields{})
	c.baseURL = srv.URL
	if _, err := c.ListApproved(context.Background()); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("err = %v, want truncated", err)
	}
}

func TestListApprovedResultFalse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"result":false,"msg":"template not found","data":null}`))
	}))
	defer srv.Close()
	c := New("k", "t", Fields{})
	c.baseURL = srv.URL
	if _, err := c.ListApproved(context.Background()); err == nil || !strings.Contains(err.Error(), "template not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestPing(t *testing.T) {
	c := newTestClient(t, &fakeAPI{t: t, sample: "sample.json"}, "key-123")
	detail, err := c.Ping(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Bob's waiver has no Address field but Alice's does: the titles are
	// checked across the page, so one signer's blank doesn't fail it.
	if !strings.Contains(detail, "waivers@example.org") || !strings.Contains(detail, "3 most recently signed approved waivers") {
		t.Errorf("detail = %q", detail)
	}

	// A missing optional field (the PIN) is a note on a passing check.
	c.fields.PIN = "Door PIN"
	detail, err = c.Ping(context.Background())
	if err != nil || !strings.Contains(detail, `no field titled "Door PIN"`) || !strings.Contains(detail, "so door PINs from waivers won't work") || strings.Contains(detail, "addresses") {
		t.Errorf("missing PIN: detail = %q, err = %v, want a passing check with a note", detail, err)
	}

	// A missing required field fails, naming it and listing what was found.
	c.fields.DOB = "Birthday"
	_, err = c.Ping(context.Background())
	if err == nil || !strings.Contains(err.Error(), `no field titled "Birthday";`) ||
		!strings.Contains(err.Error(), `"Select a six-digit numeric PIN number for door access"`) {
		t.Errorf("err = %v, want the missing title named and the found ones listed", err)
	}
}

func TestPingUnreadableSample(t *testing.T) {
	// No approved waivers, and a sample whose fields sit somewhere doorman
	// doesn't look: the error says no fields could be read.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "userInfo"):
			w.Write([]byte(`{"result":true,"msg":"","data":{"username":"u"}}`))
		case strings.HasSuffix(r.URL.Path, "/search"):
			w.Write([]byte(emptySearch))
		default:
			w.Write([]byte(`{"waiver":{"data":[{"title":"Name","type":"name_field"}]}}`))
		}
	}))
	defer srv.Close()
	c := New("k", "t", Fields{})
	c.baseURL = srv.URL
	_, err := c.Ping(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sample waiver") || !strings.Contains(err.Error(), "no fields could be read") {
		t.Errorf("err = %v", err)
	}
}

// emptySearch is a search result with no waivers: Ping then falls back to
// the template's sample waiver.
const emptySearch = `{"result":true,"msg":"success","data":{"page":1,"per_page":20,"total":0,"waivers":[]}}`

func TestPingWrappedSample(t *testing.T) {
	// The docs show getSampleWaiver both bare and wrapped; accept both.
	b, err := os.ReadFile("testdata/sample.json")
	if err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{t: t}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getSampleWaiver") {
			w.Write([]byte(`{"result":true,"msg":"success","data":` + string(b) + `}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/search") {
			w.Write([]byte(emptySearch))
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := New("key-123", "tmpl-1", Fields{})
	c.baseURL = srv.URL
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The PIN question is a number_field, so its value arrives as a JSON number
// (and loses any leading zeros, which NormalizePIN pads back). It must read
// as its literal digits, never through a float.
func TestFieldTextReadsNumbers(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`"4821"`, "4821"},
		{`" 4821 "`, "4821"},
		{`9725`, "9725"},
		{`123456`, "123456"},
		{`1234567`, "1234567"}, // too long: NormalizePIN rejects it
		{`12.5`, "12.5"},       // not digits: NormalizePIN rejects it
		{`null`, ""},
		{`{}`, ""},
		{`true`, ""},
	} {
		if got := (wireField{Value: json.RawMessage(tc.raw)}).text(); got != tc.want {
			t.Errorf("text(%s) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if pin, ok := NormalizePIN((wireField{Value: json.RawMessage(`9725`)}).text()); pin != "009725" || !ok {
		t.Errorf("number 9725 normalizes to %q, %v; want 009725", pin, ok)
	}
}

func TestNormalizePIN(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"4821", "004821", true},
		{"0042", "000042", true},
		{"12 34 56", "123456", true},
		{"12-34-56", "123456", true},
		{"123456", "123456", true},
		{"1234567", "", false},
		{"12a456", "", false},
		{"", "", false},
		{" - ", "", false},
		{"１２３", "", false}, // full-width digits aren't 0-9
	} {
		got, ok := NormalizePIN(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizePIN(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestAdultOn(t *testing.T) {
	d := Date{2008, time.November, 27, true}
	day := func(y int, m time.Month, dd, h int) time.Time { return time.Date(y, m, dd, h, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		at   time.Time
		want bool
	}{
		{day(2026, time.November, 26, 23), false},
		{day(2026, time.November, 27, 0), true}, // the 18th birthday counts
		{day(2026, time.November, 27, 15), true},
		{day(2030, time.January, 1, 0), true},
	} {
		if got := d.AdultOn(tc.at); got != tc.want {
			t.Errorf("AdultOn(%v) = %v, want %v", tc.at, got, tc.want)
		}
	}
	if (Date{}).AdultOn(day(2050, 1, 1, 0)) {
		t.Error("an unknown DOB must never count as adult")
	}
	leap := Date{2008, time.February, 29, true}
	if leap.AdultOn(day(2026, time.February, 28, 12)) || !leap.AdultOn(day(2026, time.March, 1, 0)) {
		t.Error("a Feb 29 birthday turns 18 on Mar 1 in a non-leap year")
	}
}

func TestParseDateLayouts(t *testing.T) {
	for in, ok := range map[string]bool{
		"1985-07-04": true, "7/4/1985": true, "07-04-1985": true, "July 4, 1985": true,
		"Jul 4 1985": true, "4 July 1985": true, "19850704": true,
		"7/4/85": false, "2/30/1990": false, "": false, "yesterday": false,
	} {
		raw, _ := json.Marshal(in)
		got := parseDate(wireField{Value: raw})
		if got.OK != ok {
			t.Errorf("parseDate(%q).OK = %v, want %v", in, got.OK, ok)
		}
	}
}

func TestResultListShapes(t *testing.T) {
	kid := `{"type":"name_field","title":"Name","first_name":"Kid","last_name":"Fox"}`
	for _, tc := range []struct {
		name, json string
		minors     int
	}{
		{"list of entries (documented)", `[[` + kid + `],[` + kid + `]]`, 2},
		{"flat list: one entry", `[` + kid + `]`, 1},
		{"single field object", kid, 1},
		{"entries keyed by index", `{"1":[` + kid + `],"0":[` + kid + `]}`, 2},
		{"empty object (template sample)", `{}`, 0},
		{"null", `null`, 0},
		{"something else entirely", `{"min":0,"max":5,"fields":"x"}`, 0},
		{"a string", `"n/a"`, 0},
	} {
		raw := `{"id":"w","status":"approved","signed_at":1,"data":[{"title":"Minors","type":"container_field","result_list":` + tc.json + `}]}`
		var ww wireWaiver
		if err := json.Unmarshal([]byte(raw), &ww); err != nil {
			t.Errorf("%s: decode failed: %v", tc.name, err)
			continue
		}
		if got := New("k", "t", Fields{}).parse(ww).Minors; len(got) != tc.minors {
			t.Errorf("%s: %d minors, want %d", tc.name, len(got), tc.minors)
		}
	}
}

// Signed waivers have been seen grouping the minors container by question
// rather than by minor: every name, then every birthdate.
func TestMinorsGroupedByQuestion(t *testing.T) {
	name := func(first string) string {
		return `{"type":"name_field","title":"Name of Minor","first_name":"` + first + `","last_name":"Fox","value":"` + first + ` Fox","id":0}`
	}
	dob := func(y string) string {
		return `{"type":"date_field","title":"Birthdate of Minor","day":"1","month":"2","year":"` + y + `","format":"MM/DD/YYYY","id":1}`
	}
	for _, tc := range []struct {
		name, json string
		want       []Minor
	}{
		{"two minors", `[[` + name("Ada") + `,` + name("Bo") + `],[` + dob("2014") + `,` + dob("2017") + `]]`,
			[]Minor{{"Ada", "Fox", Date{2014, 2, 1, true}}, {"Bo", "Fox", Date{2017, 2, 1, true}}}},
		{"one minor", `[[` + name("Ada") + `],[` + dob("2014") + `]]`,
			[]Minor{{"Ada", "Fox", Date{2014, 2, 1, true}}}},
		{"birthdate left off the second", `[[` + name("Ada") + `,` + name("Bo") + `],[` + dob("2014") + `]]`,
			[]Minor{{"Ada", "Fox", Date{2014, 2, 1, true}}, {"Bo", "Fox", Date{}}}},
		{"grouped by minor (documented) is unchanged", `[[` + name("Ada") + `,` + dob("2014") + `],[` + name("Bo") + `,` + dob("2017") + `]]`,
			[]Minor{{"Ada", "Fox", Date{2014, 2, 1, true}}, {"Bo", "Fox", Date{2017, 2, 1, true}}}},
	} {
		raw := `{"id":"w","status":"approved","signed_at":1,"data":[{"title":"Minors","type":"container_field","result_list":` + tc.json + `}]}`
		var ww wireWaiver
		if err := json.Unmarshal([]byte(raw), &ww); err != nil {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
		got := New("k", "t", Fields{}).parse(ww).Minors
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: minors = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestSampleWithOddShapesStillPings(t *testing.T) {
	sample := `{"id":"sample","status":"approved","signed_at":0,"data":[
		{"id":1,"title":"Name","type":"name_field","first_name":"","last_name":""},
		{"id":2,"title":"DOB","type":"date_field","year":{},"month":null,"day":[]},
		{"id":3,"title":"Email","type":"email_field","value":""},
		{"id":4,"title":"Address","type":"address_field","zipcode":{}},
		{"id":5,"title":"Select a six-digit numeric PIN number for door access","type":"short_answer_field","value":""},
		{"id":6,"title":"Minors","type":"container_field","result_list":{}}]}`
	api := &fakeAPI{t: t}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getSampleWaiver") {
			w.Write([]byte(sample))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/search") {
			w.Write([]byte(emptySearch))
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := New("key-123", "tmpl-1", Fields{})
	c.baseURL = srv.URL
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPingNewestBySigningDate(t *testing.T) {
	// The server lists oldest first, and the PIN question was added to the
	// template later: 25 old waivers without it, then 3 new ones with it.
	field := func(title string) string { return `{"title":"` + title + `","type":"short_answer_field","value":""}` }
	base := field("Name") + "," + field("DOB") + "," + field("Email") + "," + field("Address")
	var ws []string
	for i := range 28 {
		data := base
		if i >= 25 {
			data += "," + field("Select a six-digit numeric PIN number for door access")
		}
		ws = append(ws, fmt.Sprintf(`{"id":"w%d","status":"approved","signed_at":%d,"data":[%s]}`, i, 1700000000+i*86400, data))
	}
	page := func(n int) string {
		lo, hi := (n-1)*10, min(n*10, len(ws))
		if lo >= len(ws) {
			return `{"result":true,"msg":"","data":{"page":` + strconv.Itoa(n) + `,"per_page":10,"total":28,"waivers":[]}}`
		}
		return `{"result":true,"msg":"","data":{"page":` + strconv.Itoa(n) + `,"per_page":10,"total":28,"waivers":[` +
			strings.Join(ws[lo:hi], ",") + `]}}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "userInfo"):
			w.Write([]byte(`{"result":true,"msg":"","data":{"username":"u"}}`))
		case strings.HasSuffix(r.URL.Path, "/search"):
			var req searchRequest
			json.NewDecoder(r.Body).Decode(&req)
			w.Write([]byte(page(req.Page)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New("k", "t", Fields{})
	c.baseURL = srv.URL
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping = %v, want the newest waivers (which have the PIN field) to pass", err)
	}

	// A title that's close but not exact gets a hint.
	c.fields.PIN = "Select a six-digit PIN for the door"
	detail, err := c.Ping(context.Background())
	if err != nil || !strings.Contains(detail, `closest: "Select a six-digit numeric PIN number for door access" for "Select a six-digit PIN for the door"`) {
		t.Errorf("detail = %q, err = %v, want a closest-title hint", detail, err)
	}
}

func TestClosestHintsNeedTwoWords(t *testing.T) {
	w := wireWaiver{Data: []wireField{
		{Title: "I understand that failure to follow them may result in loss of access."},
		{Title: "Door access PIN"},
	}}
	if got := closestHints([]string{"Select a six-digit numeric PIN number for door access"}, w); got !=
		` (closest: "Door access PIN" for "Select a six-digit numeric PIN number for door access")` {
		t.Errorf("hint = %q", got)
	}
	w.Data = w.Data[:1] // only one shared word ("access"): no hint
	if got := closestHints([]string{"Select a six-digit numeric PIN number for door access"}, w); got != "" {
		t.Errorf("hint on one shared word = %q", got)
	}
}
