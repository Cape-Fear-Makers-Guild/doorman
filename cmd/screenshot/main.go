// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command screenshot renders doorman's dashboard pages with headless Chrome and
// saves each as a PNG, so a CI job can attach "what the dashboard actually looks
// like" to a pull request without a reviewer needing to run the server
// themselves.
//
// It hits the fixed routes (/, /members, /problems, /plan) plus two detail pages
// discovered from those lists — one /members/{id} and one /plan/{runID} — against
// an already-running doorman instance; see deploy/docker-compose.demo.yml for a
// seeded, deterministic target to point this at.
//
// Usage:
//
//	go run ./cmd/screenshot -addr http://localhost:8080 -user admin -pass devpass -out ./screenshots
package main

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "screenshot:", err)
		os.Exit(1)
	}
}

func run() error {
	addr := flag.String("addr", "http://localhost:8080", "base URL of a running doorman dashboard")
	user := flag.String("user", "admin", "HTTP Basic Auth username")
	pass := flag.String("pass", "", "HTTP Basic Auth password")
	out := flag.String("out", "./screenshots", "directory to write PNGs into")
	timeout := flag.Duration("timeout", 180*time.Second, "overall timeout, covering all retry attempts")
	flag.Parse()

	if *pass == "" {
		return fmt.Errorf("-pass is required")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}

	authHeader := "Basic " + base64.StdEncoding.EncodeToString([]byte(*user+":"+*pass))

	memberID, err := firstMemberID(*addr, authHeader)
	if err != nil {
		return fmt.Errorf("discover a member id: %w", err)
	}
	planRunID, err := firstPlanRunID(*addr, authHeader)
	if err != nil {
		return fmt.Errorf("discover a plan run id: %w", err)
	}

	pages := []page{
		{"overview", "/"},
		{"members", "/members"},
		{"problems", "/problems"},
		{"plan", "/plan"},
		{"styleguide", "/styleguide"},
	}
	if memberID != "" {
		pages = append(pages, page{"member-detail", "/members/" + memberID})
	}
	if planRunID != "" {
		pages = append(pages, page{"plan-detail", "/plan/" + planRunID})
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	// Headless Chrome launch/navigation is occasionally flaky on loaded CI
	// runners (slow websocket handshake, or the browser process crashing
	// outright). Retry the whole capture with a fresh browser rather than
	// trying to diagnose/resume a possibly-wedged one.
	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		lastErr = captureAll(ctx, pages, *addr, authHeader, *out)
		if lastErr == nil {
			return nil
		}
		fmt.Fprintf(os.Stderr, "screenshot: attempt %d/%d failed: %v\n", attempt, maxAttempts, lastErr)
	}
	return fmt.Errorf("all %d attempts failed: %w", maxAttempts, lastErr)
}

type page struct {
	name string
	path string
}

// captureAll launches a fresh headless Chrome instance and screenshots every
// page into it, so a failed attempt (crashed browser, wedged handshake) can't
// leave later retries stuck reusing broken browser state.
func captureAll(ctx context.Context, pages []page, addr, authHeader, out string) error {
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, append(
		chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", true),
		chromedp.Flag("disable-gpu", true),
		// CI runners execute this as root, where Chrome's setuid sandbox helper
		// isn't available ("No usable sandbox!"). The page under test is our own
		// localhost server, not untrusted content, so disabling the sandbox here
		// is the standard/expected tradeoff for headless Chrome in CI.
		chromedp.Flag("no-sandbox", true),
		// Hide scrollbars. FullScreenshot resizes the emulated viewport to the
		// page's content height and captures beyond the viewport; a scrollbar
		// perturbs the layout metrics that drive that capture, which on a page
		// taller than the viewport can make some Chrome builds tile/repeat the
		// content (the long /plan page hit this). Hiding scrollbars keeps the
		// capture a single clean render.
		chromedp.Flag("hide-scrollbars", true),
		// The chromedp default (20s) has been observed timing out on loaded CI
		// runners even when Chrome eventually starts fine.
		chromedp.WSURLReadTimeout(45*time.Second),
	)...)
	defer cancelAlloc()

	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()

	for _, p := range pages {
		var buf []byte
		url := addr + p.path
		err := chromedp.Run(browserCtx,
			network.Enable(),
			network.SetExtraHTTPHeaders(network.Headers{"Authorization": authHeader}),
			chromedp.Navigate(url),
			chromedp.WaitReady("body", chromedp.ByQuery),
			// quality must be 100 for chromedp to actually capture PNG; anything
			// less silently switches the format to JPEG.
			chromedp.FullScreenshot(&buf, 100),
		)
		if err != nil {
			return fmt.Errorf("capture %s: %w", p.path, err)
		}
		dest := filepath.Join(out, p.name+".png")
		if err := os.WriteFile(dest, buf, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dest, err)
		}
		fmt.Println("wrote", dest)
	}
	return nil
}

var (
	memberLinkRE = regexp.MustCompile(`href="/members/([^"?#]+)"`)
	// Only numeric run ids — avoids matching the /plan/panel fragment route.
	planRunLinkRE = regexp.MustCompile(`href="/plan/(\d+)"`)
)

// firstMemberID fetches the members list over plain net/http (no browser
// needed) and returns the id from the first member row link, so the caller has
// a real /members/{id} to screenshot instead of guessing one.
func firstMemberID(addr, authHeader string) (string, error) {
	return firstLinkMatch(addr, authHeader, "/members", memberLinkRE)
}

// firstPlanRunID returns a real reconcile-run id from the plan page's history
// table, so the caller has a /plan/{runID} detail page to screenshot.
func firstPlanRunID(addr, authHeader string) (string, error) {
	return firstLinkMatch(addr, authHeader, "/plan", planRunLinkRE)
}

// firstLinkMatch GETs listPath and returns the first capture-group match of re
// in the body, or "" if none (so the caller can skip that detail screenshot).
func firstLinkMatch(addr, authHeader, listPath string, re *regexp.Regexp) (string, error) {
	req, err := http.NewRequest(http.MethodGet, addr+listPath, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", authHeader)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", path.Join(addr, listPath), resp.Status)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	m := re.FindSubmatch(body)
	if m == nil {
		return "", nil // nothing to link to: skip the detail-page screenshot
	}
	return string(m[1]), nil
}
