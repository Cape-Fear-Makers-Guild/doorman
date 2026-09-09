// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
)

func TestConsoleLinks_WixURL(t *testing.T) {
	tests := []struct {
		name           string
		c              consoleLinks
		subscriptionID string
		want           string
	}{
		{
			name:           "happy path",
			c:              consoleLinks{WixSiteID: "site-abc"},
			subscriptionID: "sub-123",
			want:           "https://manage.wix.com/dashboard/site-abc/subscriptions/sub-123",
		},
		{
			name:           "no order on file",
			c:              consoleLinks{WixSiteID: "site-abc"},
			subscriptionID: "",
			want:           "",
		},
		{
			name:           "no site id configured",
			c:              consoleLinks{},
			subscriptionID: "sub-123",
			want:           "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.wixURL(tt.subscriptionID); got != tt.want {
				t.Errorf("wixURL = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestConsoleLinks_UnifiURL(t *testing.T) {
	tests := []struct {
		name   string
		c      consoleLinks
		member *domain.Member
		want   string
	}{
		{
			name:   "happy path",
			c:      consoleLinks{UnifiConsoleURL: "https://unifi.ui.com/consoles/abc123"},
			member: &domain.Member{UnifiUserID: "d1c0244b-3999-4dfd-8fa9-2b6329479477"},
			want:   "https://unifi.ui.com/consoles/abc123/access/admins/users?userId=d1c0244b-3999-4dfd-8fa9-2b6329479477",
		},
		{
			name:   "no unifi account",
			c:      consoleLinks{UnifiConsoleURL: "https://unifi.ui.com/consoles/abc123"},
			member: &domain.Member{UnifiUserID: ""},
			want:   "",
		},
		{
			name:   "no console url configured",
			c:      consoleLinks{},
			member: &domain.Member{UnifiUserID: "d1c0244b-3999-4dfd-8fa9-2b6329479477"},
			want:   "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.unifiURL(tt.member); got != tt.want {
				t.Errorf("unifiURL = %q, want %q", got, tt.want)
			}
		})
	}
}
