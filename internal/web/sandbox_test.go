// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/store"
)

var past = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

type fakeSandbox struct {
	actions []string
}

func (f *fakeSandbox) SandboxView(context.Context) SandboxView {
	return SandboxView{
		Scenario: "unit", Description: "a test world", Now: time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC),
		ClockOffset: 72 * time.Hour,
		Orders:      []SandboxOrder{{ID: "o1", Name: "Ann Adams", Status: "ACTIVE", Plan: "Maker"}},
		Overdue:     []SandboxOrder{{ID: "o1", Name: "Ann Adams", Status: "ACTIVE", Plan: "Maker", EndDate: &past}},
		Welcome:     []SandboxWelcome{{To: "ann@example.com", Username: "aadams@x", TempPassword: "pw-123"}},
		Discord:     []SandboxDiscordMessage{{Kind: "report", Title: "Sync pass", Color: "#2ecc71"}},
	}
}

func (f *fakeSandbox) SandboxAction(_ context.Context, action string, form url.Values) (string, error) {
	f.actions = append(f.actions, action+":"+form.Get("days"))
	if action == "boom" {
		return "", errors.New("it broke")
	}
	return "did " + action, nil
}

func newSandboxServer(t *testing.T, sb Sandbox) *httptest.Server {
	t.Helper()
	srv, err := New(store.NewMemory(), Config{Username: "admin", Password: "secret", Sandbox: sb,
		Settings: []Setting{{Name: "WEB_PASSWORD", Value: "set", Source: "env", Secret: true}, {Name: "POLL_INTERVAL", Value: "10m0s", Source: "default"}}},
		nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// A real deployment has no /sandbox route and no banner.
func TestSandbox_HiddenOutsideSandboxMode(t *testing.T) {
	ts, _ := newTestServer(t)
	if code, _ := getBody(t, ts.URL, "/sandbox"); code != http.StatusNotFound {
		t.Errorf("/sandbox = %d, want 404", code)
	}
	_, body := getBody(t, ts.URL, "/")
	if strings.Contains(body, `class="sandbox-banner"`) || strings.Contains(body, `href="/sandbox"`) {
		t.Error("a real dashboard shows sandbox chrome")
	}
}

func TestSandbox_BannerAndPage(t *testing.T) {
	ts := newSandboxServer(t, &fakeSandbox{})
	_, body := getBody(t, ts.URL, "/")
	if !strings.Contains(body, sandboxBannerText) || !strings.Contains(body, "[SANDBOX]") {
		t.Error("overview lacks the SANDBOX banner and title")
	}
	code, body := getBody(t, ts.URL, "/sandbox")
	if code != http.StatusOK {
		t.Fatalf("/sandbox = %d", code)
	}
	for _, want := range []string{"Ann Adams", "pw-123", "3d ahead", "border-left-color: #2ecc71", "a test world",
		"1 active Wix order is past its end date", `action="/sandbox/wix-overdue"`, `value="renew-month"`, `value="cancel"`} {
		if !strings.Contains(body, want) {
			t.Errorf("/sandbox lacks %q", want)
		}
	}
}

func TestSandbox_ActionRedirectsWithMessage(t *testing.T) {
	sb := &fakeSandbox{}
	ts := newSandboxServer(t, sb)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(action string) *http.Response {
		req, _ := http.NewRequest("POST", ts.URL+"/sandbox/"+action, strings.NewReader("days=7&anchor=clock"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth("admin", "secret")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := post("clock-advance"); resp.StatusCode != http.StatusSeeOther ||
		!strings.Contains(resp.Header.Get("Location"), "msg=did+clock-advance") || !strings.HasSuffix(resp.Header.Get("Location"), "#clock") {
		t.Errorf("redirect = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := post("boom"); !strings.Contains(resp.Header.Get("Location"), "err=it+broke") {
		t.Errorf("error redirect = %s", resp.Header.Get("Location"))
	}
	if len(sb.actions) != 2 || sb.actions[0] != "clock-advance:7" {
		t.Errorf("actions = %v", sb.actions)
	}
}

func TestConfigPage(t *testing.T) {
	ts := newSandboxServer(t, nil)
	code, body := getBody(t, ts.URL, "/config")
	if code != http.StatusOK || !strings.Contains(body, "POLL_INTERVAL") || !strings.Contains(body, "10m0s") {
		t.Errorf("/config = %d", code)
	}
}
