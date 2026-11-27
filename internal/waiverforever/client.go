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

// titles lists the configured titles in a stable order, for Ping.
func (f Fields) titles() []string { return []string{f.Name, f.DOB, f.Email, f.Address, f.PIN} }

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
	var out []Waiver
	seen := map[string]bool{}
	received, total := 0, -1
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
		received += len(sd.Waivers)
		for _, ww := range sd.Waivers {
			w := c.parse(ww)
			// The filter is in the request; this guards against a server
			// that ignores it.
			if w.Status != StatusApproved || seen[w.ID] {
				continue
			}
			seen[w.ID] = true
			out = append(out, w)
		}
		c.debug("waiverforever search page", "page", page, "received", len(sd.Waivers), "total", sd.Total)
		if len(sd.Waivers) == 0 || received >= total {
			break
		}
	}
	if received < total {
		return nil, fmt.Errorf("waiverforever search: truncated result: received %d waivers but total is %d", received, total)
	}
	c.debug("waiverforever waivers listed", "received", received, "approved", len(out))
	return out, nil
}

// Ping checks the key (auth/userInfo) and the template's field titles
// (getSampleWaiver). A renamed field would otherwise silently match nothing.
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

	raw, err = c.do(ctx, "getSampleWaiver", http.MethodGet,
		"/openapi/v1/template/"+url.PathEscape(c.templateID)+"/getSampleWaiver", nil)
	if err != nil {
		return "", err
	}
	data, err = unwrap("getSampleWaiver", raw)
	if err != nil {
		return "", err
	}
	var sample wireWaiver
	if err := json.Unmarshal(data, &sample); err != nil {
		return "", fmt.Errorf("waiverforever getSampleWaiver: decode: %w", err)
	}
	if missing := c.missingTitles(sample); len(missing) > 0 {
		return "", fmt.Errorf("template %s has no field titled %s (set WAIVERFOREVER_FIELD_* to match the template)",
			c.templateID, quoteJoin(missing))
	}
	detail := fmt.Sprintf("template %s has every field doorman reads", c.templateID)
	if user.Username != "" {
		detail = "account " + user.Username + "; " + detail
	}
	return detail, nil
}

// missingTitles reports which configured titles the waiver has no field for.
func (c *HTTPClient) missingTitles(w wireWaiver) []string {
	have := map[string]bool{}
	for _, f := range w.Data {
		have[normTitle(f.Title)] = true
	}
	var missing []string
	for _, t := range c.fields.titles() {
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
