// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package waiverforever is a thin, read-only REST client for the WaiverForever
// open API (https://docs.waiverforever.com). Each sync pass pulls every
// approved waiver for one template; the API has no search by email, so a full
// pull is the only way to match waivers to members.
//
// Signed waivers carry their filled-in fields as a list of {title, type,
// value…}. The docs promise only the title as a field's identity, so fields
// are picked out by title (see Fields), and Ping checks that the template
// still has every title doorman reads.
package waiverforever

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	defaultBaseURL = "https://api.waiverforever.com"
	// perPage is the page size asked of waiver/search. The docs give a
	// default of 10 and no maximum; paging follows the server's own
	// per_page, so a smaller cap on its side only means more pages.
	perPage = 100
	// maxPages bounds a pull, so a server that never reports a total can't
	// loop forever: 1000 pages is far beyond any plausible waiver count.
	maxPages = 1000
)

// Fields are the template field titles doorman reads, compared
// case-insensitively after trimming.
type Fields struct {
	Name    string
	DOB     string
	Email   string
	Address string
	PIN     string
}

// DefaultFields are the titles on our template.
func DefaultFields() Fields {
	return Fields{
		Name:    "Name",
		DOB:     "DOB",
		Email:   "Email",
		Address: "Address",
		PIN:     "Select a six-digit numeric PIN number for door access",
	}
}

// required are the titles matching can't work without: Ping fails when
// one is missing.
func (f Fields) required() []string { return []string{f.Name, f.DOB, f.Email} }

// Client reads waivers from WaiverForever.
type Client interface {
	// ListApproved returns every approved waiver for the configured template.
	ListApproved(ctx context.Context) ([]Waiver, error)
	// Ping checks the API key and that the template has every field doorman
	// reads. It returns a one-line description for the diagnostics page.
	Ping(ctx context.Context) (string, error)
}

// HTTPClient is the concrete REST client.
type HTTPClient struct {
	apiKey     string
	templateID string
	fields     Fields
	baseURL    string
	http       *http.Client
	// Log receives debug-level paging detail. Nil discards it.
	Log *slog.Logger
}

// New returns a client for one template. apiKey is sent on every request and
// must never be logged. Empty titles in fields fall back to DefaultFields.
func New(apiKey, templateID string, fields Fields) *HTTPClient {
	def := DefaultFields()
	for _, p := range []struct {
		dst *string
		def string
	}{
		{&fields.Name, def.Name}, {&fields.DOB, def.DOB}, {&fields.Email, def.Email},
		{&fields.Address, def.Address}, {&fields.PIN, def.PIN},
	} {
		if strings.TrimSpace(*p.dst) == "" {
			*p.dst = p.def
		}
	}
	return &HTTPClient{
		apiKey:     apiKey,
		templateID: templateID,
		fields:     fields,
		baseURL:    defaultBaseURL,
		http:       &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *HTTPClient) debug(msg string, args ...any) {
	if c.Log != nil {
		c.Log.Debug(msg, args...)
	}
}

// APIError carries the status and body of a failed call. It never includes the
// API key.
type APIError struct {
	Op     string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("waiverforever %s: status %d: %s", e.Op, e.Status, e.Body)
}

// envelope is the API's response wrapper: {result, msg, data}.
type envelope struct {
	Result *bool           `json:"result"`
	Msg    string          `json:"msg"`
	Data   json.RawMessage `json:"data"`
}

// do sends one request and returns the response body.
func (c *HTTPClient) do(ctx context.Context, op, method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("waiverforever %s: %w", op, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{Op: op, Status: resp.StatusCode, Body: truncate(string(raw), 500)}
	}
	return raw, nil
}

// unwrap decodes the envelope and returns its data. A body with no "result"
// key isn't wrapped (the docs show getSampleWaiver both ways), so it's
// returned whole.
func unwrap(op string, raw []byte) (json.RawMessage, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("waiverforever %s: decode: %w", op, err)
	}
	if env.Result == nil {
		return raw, nil
	}
	if !*env.Result {
		return nil, &APIError{Op: op, Status: http.StatusOK, Body: env.Msg}
	}
	return env.Data, nil
}

type searchRequest struct {
	TemplateIDs []string `json:"template_ids"`
	Status      string   `json:"status"`
	Page        int      `json:"page"`
	PerPage     int      `json:"per_page"`
}

type searchData struct {
	Waivers []wireWaiver `json:"waivers"`
	Page    int          `json:"page"`
	PerPage int          `json:"per_page"`
	Total   int          `json:"total"`
}

// ListApproved pages through waiver/search for the template's approved
// waivers. Callers treat a waiver's absence as "never signed", so a list
// shorter than the reported total is an error, not a partial result.
func (c *HTTPClient) ListApproved(ctx context.Context) ([]Waiver, error) {
	wires, err := c.searchAll(ctx)
	if err != nil {
		return nil, err
	}
	var out []Waiver
	seen := map[string]bool{}
	for _, ww := range wires {
		w := c.parse(ww)
		// The filter is in the request; this guards against a server that
		// ignores it.
		if w.Status != StatusApproved || seen[w.ID] {
			continue
		}
		seen[w.ID] = true
		out = append(out, w)
	}
	c.debug("waiverforever waivers listed", "received", len(wires), "approved", len(out))
	return out, nil
}

// searchAll pages through waiver/search for the template's approved
// waivers, as sent.
func (c *HTTPClient) searchAll(ctx context.Context) ([]wireWaiver, error) {
	var out []wireWaiver
	total := -1
	for page := 1; ; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("waiverforever search: gave up after %d pages", maxPages)
		}
		raw, err := c.do(ctx, "search", http.MethodPost, "/openapi/v1/waiver/search", searchRequest{
			TemplateIDs: []string{c.templateID}, Status: StatusApproved, Page: page, PerPage: perPage,
		})
		if err != nil {
			return nil, err
		}
		data, err := unwrap("search", raw)
		if err != nil {
			return nil, err
		}
		var sd searchData
		if err := json.Unmarshal(data, &sd); err != nil {
			return nil, fmt.Errorf("waiverforever search: decode page %d: %w", page, err)
		}
		total = sd.Total
		out = append(out, sd.Waivers...)
		c.debug("waiverforever search page", "page", page, "received", len(sd.Waivers), "total", sd.Total)
		if len(sd.Waivers) == 0 || len(out) >= total {
			break
		}
	}
	if len(out) < total {
		return nil, fmt.Errorf("waiverforever search: truncated result: received %d waivers but total is %d", len(out), total)
	}
	return out, nil
}

// Ping checks the key (auth/userInfo) and that the template's waivers have a
// field with every title doorman reads: a renamed field would otherwise
// silently match nothing. It checks the fields across the newest approved
// waivers by signing date, which is what sync passes actually read (one
// signer may leave an optional field out, so it's their union; search's own
// order isn't documented, so it pulls them all and sorts), and falls back to the
// template's sample waiver (getSampleWaiver) only when there are no approved
// waivers yet: the sample's shape has been seen to differ from a signed
// waiver's.
func (c *HTTPClient) Ping(ctx context.Context) (string, error) {
	raw, err := c.do(ctx, "userInfo", http.MethodGet, "/openapi/v1/auth/userInfo", nil)
	if err != nil {
		return "", err
	}
	data, err := unwrap("userInfo", raw)
	if err != nil {
		return "", err
	}
	var user struct {
		Username string `json:"username"`
	}
	_ = json.Unmarshal(data, &user)

	w, source, err := c.recentOrSample(ctx)
	if err != nil {
		return "", err
	}
	if missing := missingTitles(w, c.fields.required()); len(missing) > 0 {
		return "", fmt.Errorf("the %s for template %s have no field titled %s%s; their fields are titled %s "+
			"(set WAIVERFOREVER_FIELD_* to match)", source, c.templateID, quoteJoin(missing),
			closestHints(missing, w), fieldTitles(w))
	}
	detail := fmt.Sprintf("the %s for template %s have every field doorman needs", source, c.templateID)
	for _, opt := range []struct{ title, feature, env string }{
		{c.fields.PIN, "door PINs from waivers", "WAIVERFOREVER_FIELD_PIN"},
		{c.fields.Address, "family suggestions from addresses", "WAIVERFOREVER_FIELD_ADDRESS"},
	} {
		if missing := missingTitles(w, []string{opt.title}); len(missing) > 0 {
			detail += fmt.Sprintf("; no field titled %q%s, so %s won't work (set %s if it's titled differently)",
				opt.title, closestHints(missing, w), opt.feature, opt.env)
		}
	}
	if user.Username != "" {
		detail = "account " + user.Username + "; " + detail
	}
	return detail, nil
}

// pingRecent is how many of the newest approved waivers Ping reads the
// fields of.
const pingRecent = 20

// recentOrSample returns the fields of the newest approved waivers, merged
// into one wireWaiver (each title once), or the template's sample waiver
// when there are none, and which it was.
func (c *HTTPClient) recentOrSample(ctx context.Context) (wireWaiver, string, error) {
	all, err := c.searchAll(ctx)
	if err != nil {
		return wireWaiver{}, "", err
	}
	signed := make([]time.Time, len(all))
	for i := range all {
		signed[i] = c.parse(all[i]).SignedAt
	}
	idx := make([]int, len(all))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return signed[idx[a]].After(signed[idx[b]]) })
	if len(idx) > pingRecent {
		idx = idx[:pingRecent]
	}
	if len(idx) > 0 {
		var merged wireWaiver
		seen := map[string]bool{}
		for _, k := range idx {
			w := all[k]
			for _, f := range w.Data {
				if t := normTitle(f.Title); t != "" && !seen[t] {
					seen[t] = true
					merged.Data = append(merged.Data, f)
				}
			}
		}
		return merged, fmt.Sprintf("%d most recently signed approved waivers", len(idx)), nil
	}

	raw, err := c.do(ctx, "getSampleWaiver", http.MethodGet,
		"/openapi/v1/template/"+url.PathEscape(c.templateID)+"/getSampleWaiver", nil)
	if err != nil {
		return wireWaiver{}, "", err
	}
	data, err := unwrap("getSampleWaiver", raw)
	if err != nil {
		return wireWaiver{}, "", err
	}
	var sample wireWaiver
	if err := json.Unmarshal(data, &sample); err != nil {
		return wireWaiver{}, "", fmt.Errorf("waiverforever getSampleWaiver: decode: %w", err)
	}
	return sample, "sample waiver", nil
}

// fieldTitles lists a waiver's field titles for an error message: template
// labels, never values. "none" when it has no fields at all.
func fieldTitles(w wireWaiver) string {
	var titles []string
	for _, f := range w.Data {
		if t := strings.TrimSpace(f.Title); t != "" {
			titles = append(titles, t)
		}
	}
	if len(titles) == 0 {
		return "(none: no fields could be read)"
	}
	return quoteJoin(titles)
}

// closestHints names, for each missing title, the found title sharing the
// most words with it (words of four letters or more, plus "pin" and "dob"),
// as ` (closest: "Door PIN number" for "PIN number for door")`. A single
// shared word is too weak to suggest. "" when nothing is close.
func closestHints(missing []string, w wireWaiver) string {
	words := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		}) {
			if len(f) >= 4 || f == "pin" || f == "dob" {
				out[f] = true
			}
		}
		return out
	}
	var hints []string
	for _, m := range missing {
		want := words(m)
		best, bestScore := "", 0
		for _, f := range w.Data {
			score := 0
			for wd := range words(f.Title) {
				if want[wd] {
					score++
				}
			}
			if score >= 2 && score > bestScore {
				best, bestScore = strings.TrimSpace(f.Title), score
			}
		}
		if best != "" {
			hints = append(hints, fmt.Sprintf("%q for %q", best, m))
		}
	}
	if len(hints) == 0 {
		return ""
	}
	return " (closest: " + strings.Join(hints, "; ") + ")"
}

// missingTitles reports which configured titles the waiver has no field for.
func missingTitles(w wireWaiver, titles []string) []string {
	have := map[string]bool{}
	for _, f := range w.Data {
		have[normTitle(f.Title)] = true
	}
	var missing []string
	for _, t := range titles {
		if !have[normTitle(t)] {
			missing = append(missing, t)
		}
	}
	return missing
}

func normTitle(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func quoteJoin(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
