// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package waiverforever

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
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
	if !strings.Contains(detail, "waivers@example.org") {
		t.Errorf("detail = %q", detail)
	}

	// A renamed field is reported by its configured title.
	c.fields.PIN = "Door PIN"
	if _, err := c.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), `"Door PIN"`) {
		t.Errorf("err = %v, want the missing title named", err)
	}
}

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
		api.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := New("key-123", "tmpl-1", Fields{})
	c.baseURL = srv.URL
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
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
