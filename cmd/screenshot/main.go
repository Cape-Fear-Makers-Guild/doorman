// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command screenshot renders doorman's dashboard pages with headless Chrome and
// saves each as a PNG, so a CI job can attach "what the dashboard actually looks
// like" to a pull request without a reviewer needing to run the server
// themselves.
//
// It hits the fixed routes (/, /members, /families, /problems, /plan, …, and
// /sandbox on a sandbox-mode dashboard) plus detail pages
// discovered from those lists — one /members/{id}, the first member /audit
// links to (its detail page and /audit?member=), one /plan/{runID} for a clean
// pass, and (if they exist) one for a pass that recorded errors and one for a
// pass that failed before planning — against an already-running doorman instance; see
// deploy/docker-compose.demo.yml for a seeded, deterministic target to point
// this at.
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
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// baselineWidth is the fixed viewport width every page is laid out and captured
// at, so wide tables (the members list) get the room they need and every
// screenshot is a consistent width regardless of capture order.
const baselineWidth = 1280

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
	prefix := flag.String("prefix", "", "prefix for every PNG's name, e.g. \"sandbox-\" for a second dashboard's shots")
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
	// The first member the audit log links to has recorded activity, which
	// gives the member page's Activity section (issue #12) rows to show.
	activityMemberID, err := firstLinkMatch(*addr, authHeader, "/audit", memberLinkRE)
	if err != nil {
		return fmt.Errorf("discover a member with activity: %w", err)
	}
	successRunID, erroredRunID, failedRunID, err := planRunIDs(*addr, authHeader)
	if err != nil {
		return fmt.Errorf("discover plan run ids: %w", err)
	}

	pages := []page{
		{"overview", "/"},
		{"members", "/members"},
		{"families", "/families"},
		{"problems", "/problems"},
		{"links", "/links"},
		{"plan", "/plan"},
		{"diagnostics", "/diagnostics"},
		{"audit", "/audit"},
		{"config", "/config"},
		{"styleguide", "/styleguide"},
	}
	// Sandbox mode (issue #145) adds a page; a real dashboard 404s it.
	if reachable(*addr, authHeader, "/sandbox") {
		pages = append(pages, page{"sandbox", "/sandbox"})
	}
	if memberID != "" {
		pages = append(pages, page{"member-detail", "/members/" + memberID})
	}
	if activityMemberID != "" && activityMemberID != memberID {
		pages = append(pages, page{"member-activity", "/members/" + activityMemberID})
		pages = append(pages, page{"member-audit", "/audit?member=" + url.QueryEscape(activityMemberID)})
	}
	if successRunID != "" {
		pages = append(pages, page{"plan-detail", "/plan/" + successRunID})
	}
	if erroredRunID != "" {
		pages = append(pages, page{"plan-detail-errored", "/plan/" + erroredRunID})
	}
	if failedRunID != "" {
		pages = append(pages, page{"plan-detail-failed", "/plan/" + failedRunID})
	}

	for i := range pages {
		pages[i].name = *prefix + pages[i].name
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
		// Hide scrollbars so a scrollbar gutter can't eat into the captured
		// width or perturb the content-height measurement (see captureFullPage).
		chromedp.Flag("hide-scrollbars", true),
		// The chromedp default (30s) has been observed timing out on loaded CI
		// runners even when Chrome eventually starts fine.
		chromedp.StartTimeout(45*time.Second),
	)...)
	defer cancelAlloc()

	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()

	for _, p := range pages {
		url := addr + p.path
		if _, err := chromedp.Call(browserCtx, network.Enable, network.EnableParams{}); err != nil {
			return fmt.Errorf("capture %s: %w", p.path, err)
		}
		if _, err := chromedp.Call(browserCtx, network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{
			Headers: network.Headers{"Authorization": authHeader},
		}); err != nil {
			return fmt.Errorf("capture %s: %w", p.path, err)
		}
		// Pin the viewport width before navigating so the page lays out the
		// same regardless of what the previous capture left behind.
		if _, err := chromedp.Call(browserCtx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             baselineWidth,
			Height:            900,
			DeviceScaleFactor: 1,
		}); err != nil {
			return fmt.Errorf("capture %s: %w", p.path, err)
		}
		if err := chromedp.Do(browserCtx,
			chromedp.Navigate(url),
			chromedp.WaitReady(chromedp.CSS("body")),
			chromedp.Sleep(200*time.Millisecond),
		); err != nil {
			return fmt.Errorf("capture %s: %w", p.path, err)
		}
		buf, err := chromedp.Run(browserCtx, captureFullPage())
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

// captureFullPage screenshots the whole page as a single PNG. It measures the
// real content box at the current (pinned) viewport width, resizes the emulated
// viewport to fit it, and captures beyond the viewport — so a page taller than
// the window renders in one clean image instead of Chrome tiling the viewport
// to fill an over-tall clip (which chromedp.FullScreenshot did on some builds
// when a prior capture had left a mismatched viewport height behind).
func captureFullPage() chromedp.Action[[]byte] {
	return func(ctx context.Context, t *chromedp.Target) ([]byte, error) {
		// getBoundingClientRect().bottom is the true content height, not floored
		// to the viewport the way scrollHeight is, so short pages crop tightly.
		contentW, err := chromedp.Evaluate[float64](`Math.ceil(document.documentElement.scrollWidth)`)(ctx, t)
		if err != nil {
			return nil, err
		}
		contentH, err := chromedp.Evaluate[float64](`Math.ceil(document.body.getBoundingClientRect().bottom)`)(ctx, t)
		if err != nil {
			return nil, err
		}
		w := int64(math.Max(contentW, baselineWidth))
		h := int64(contentH)
		if _, err := cdp.Call(ctx, t, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             w,
			Height:            h,
			DeviceScaleFactor: 1,
		}); err != nil {
			return nil, err
		}
		// quality is ignored for PNG; captureBeyondViewport is what keeps a tall
		// page a single render rather than a tiled one.
		res, err := cdp.Call(ctx, t, cdppage.CaptureScreenshot, cdppage.CaptureScreenshotParams{
			Format:                cdppage.CaptureScreenshotFormatPng,
			CaptureBeyondViewport: new(true),
			Clip:                  &cdppage.Viewport{X: 0, Y: 0, Width: float64(w), Height: contentH, Scale: 1},
		})
		if err != nil {
			return nil, err
		}
		return res.Data, nil
	}
}

var (
	// Anchored on class="rowlink" so this only matches a member row's own link
	// (MemberRows), not the "Add manual member" link to /members/new that now
	// sits above the table (MembersPage).
	memberLinkRE = regexp.MustCompile(`class="rowlink" href="/members/([^"?#]+)"`)
	// Matches one "Recent passes" table row, capturing its run id and the whole
	// row body so the caller can check it for the error badge. (?s) lets .
	// span the row's newlines.
	planRunRowRE = regexp.MustCompile(`(?s)<tr>\s*<td><a class="rowlink" href="/plan/(\d+)".*?</tr>`)
	// badge-bad is only ever rendered in this table for the Errors column
	// (see internal/web/plan.templ), so its presence in a row marks that run
	// as having recorded errors.
	badBadgeRE = regexp.MustCompile(`badge-bad`)
	// failedBadgeRE marks a pass that failed before planning (issue #8).
	failedBadgeRE = regexp.MustCompile(`badge-bad">failed<`)
)

// firstMemberID fetches the members list over plain net/http (no browser
// needed) and returns the id from the first member row link, so the caller has
// a real /members/{id} to screenshot instead of guessing one.
func firstMemberID(addr, authHeader string) (string, error) {
	return firstLinkMatch(addr, authHeader, "/members", memberLinkRE)
}

// planRunIDs scans the plan page's "Recent passes" table (newest first) and
// returns a real reconcile-run id for a clean pass, one that completed with
// errors, and one that failed before planning — so the caller can screenshot
// each kind of /plan/{runID} detail page (issues #51, #8) rather than whichever
// happens to be newest. Any return is "" if no matching row exists.
func planRunIDs(addr, authHeader string) (success, errored, failed string, err error) {
	req, err := http.NewRequest(http.MethodGet, addr+"/plan", nil)
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Authorization", authHeader)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("GET %s: %s", path.Join(addr, "/plan"), resp.Status)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", "", err
	}

	for _, m := range planRunRowRE.FindAllSubmatch(body, -1) {
		id, row := string(m[1]), m[0]
		switch {
		case failedBadgeRE.Match(row):
			if failed == "" {
				failed = id
			}
		case badBadgeRE.Match(row):
			if errored == "" {
				errored = id
			}
		case success == "":
			success = id
		}
		if success != "" && errored != "" && failed != "" {
			break
		}
	}
	return success, errored, failed, nil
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

// reachable reports whether GET path answers 200.
func reachable(addr, authHeader, p string) bool {
	req, err := http.NewRequest(http.MethodGet, addr+p, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", authHeader)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
