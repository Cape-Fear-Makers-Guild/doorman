// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

func TestAgo(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name string
		t    time.Time
		want string
	}{
		{"just now", now.Add(-30 * time.Second), "just now"},
		{"minutes", now.Add(-5 * time.Minute), "5m"},
		{"hours", now.Add(-3 * time.Hour), "3h"},
		{"days", now.Add(-50 * time.Hour), "2d"},
		{"boundary minute", now.Add(-90 * time.Second), "1m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ago(tt.t); got != tt.want {
				t.Errorf("ago(%v) = %q, want %q", tt.t, got, tt.want)
			}
		})
	}
}

func TestProblemLabels(t *testing.T) {
	// Known codes map to friendly text; unknown codes pass through verbatim.
	got := problemLabels([]string{"no_access_method", "totally_unknown_code"})
	want := []string{"No access method", "totally_unknown_code"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("problemLabels[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	if got := problemLabels(nil); len(got) != 0 {
		t.Errorf("problemLabels(nil) = %v, want empty", got)
	}
}

func TestBadge_EscapesUntrustedText(t *testing.T) {
	// The badge helper returns template.HTML (marked safe), so it MUST escape its
	// inputs itself — otherwise an attacker-controlled status string would inject
	// markup straight into the page.
	got := string(badge(`x" onmouseover="alert(1)`, `<script>alert(1)</script>`))
	if strings.Contains(got, "<script>") {
		t.Errorf("badge did not escape text: %q", got)
	}
	if strings.Contains(got, `onmouseover="alert(1)"`) {
		t.Errorf("badge did not escape class: %q", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Errorf("badge output missing escaped text: %q", got)
	}
}

func TestWixBadge(t *testing.T) {
	end := time.Now()
	tests := []struct {
		name string
		v    memberView
		want string
	}{
		{
			name: "manual member",
			v:    memberView{Member: &domain.Member{ManagedBy: domain.ManagedByManual}},
			want: "N/A (manual)",
		},
		{
			name: "no snapshot yet",
			v:    memberView{Member: &domain.Member{ManagedBy: domain.ManagedByWix}, HasStatus: false},
			want: "unknown",
		},
		{
			name: "unentitled with order status",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: false, WixOrderStatus: "CANCELED"},
			},
			want: "CANCELED",
		},
		{
			name: "unentitled with no order status",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: false},
			},
			want: "unentitled",
		},
		{
			name: "entitled ending soon",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: true, WixEndDate: &end, Problems: []string{"wix_ending_soon"}},
			},
			want: "ending soon",
		},
		{
			name: "entitled active",
			v: memberView{
				Member:    &domain.Member{ManagedBy: domain.ManagedByWix},
				HasStatus: true,
				Status:    domain.MemberStatus{WixEntitled: true},
			},
			want: "active",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(wixBadge(tt.v)); !strings.Contains(got, tt.want) {
				t.Errorf("wixBadge = %q, want it to contain %q", got, tt.want)
			}
		})
	}
}

func TestGoogleBadge(t *testing.T) {
	tests := []struct {
		name string
		v    memberView
		want string
	}{
		{"no status", memberView{}, "none"},
		{"exists false", memberView{HasStatus: true, Status: domain.MemberStatus{GoogleExists: false}}, "none"},
		{"suspended", memberView{HasStatus: true, Status: domain.MemberStatus{GoogleExists: true, GoogleSuspended: true}}, "suspended"},
		{"active", memberView{HasStatus: true, Status: domain.MemberStatus{GoogleExists: true}}, "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(googleBadge(tt.v)); !strings.Contains(got, tt.want) {
				t.Errorf("googleBadge = %q, want it to contain %q", got, tt.want)
			}
		})
	}
}

func TestUnifiBadge(t *testing.T) {
	tests := []struct {
		name string
		v    memberView
		want string
	}{
		{"no status", memberView{}, "none"},
		{"exists false", memberView{HasStatus: true, Status: domain.MemberStatus{UnifiExists: false}}, "none"},
		{"deactivated", memberView{HasStatus: true, Status: domain.MemberStatus{UnifiExists: true, UnifiStatus: "DEACTIVATED"}}, "deactivated"},
		{"active", memberView{HasStatus: true, Status: domain.MemberStatus{UnifiExists: true, UnifiStatus: unifi.StatusActive}}, "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(unifiBadge(tt.v)); !strings.Contains(got, tt.want) {
				t.Errorf("unifiBadge = %q, want it to contain %q", got, tt.want)
			}
		})
	}
}
