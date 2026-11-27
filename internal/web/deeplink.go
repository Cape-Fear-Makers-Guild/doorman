// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/url"

	"github.com/cfmakers/doorman/internal/domain"
)

// consoleLinks holds the operator-console identifiers the member detail page
// deep-links into (issue #64). A zero field disables that provider's link
// entirely — the page never renders a link it can't be sure resolves, per
// the issue's own "omit rather than guess" fallback.
type consoleLinks struct {
	// WixSiteID is config.Config.WixSiteID.
	WixSiteID string
	// UnifiConsoleURL is config.Config.UnifiConsoleURL, already trimmed of a
	// trailing slash.
	UnifiConsoleURL string
}

// wixURL builds a member's Wix subscription URL: manage.wix.com's
// per-subscription dashboard page, confirmed against a real CF Makers Wix
// site. Wix keys this page on the subscription id (MemberStatus.
// WixSubscriptionID) — distinct from both the member id (a Wix member id
// turned out to open neither this page nor the Contacts/CRM page checked as
// an alternative) and the order's own id (see wix.wixOrder.SubscriptionID) —
// so there's no way to link a member with no order at all
// (canceled-and-never-renewed, or a family/manual row riding on someone
// else's entitlement with no order of their own). Empty when the member has
// no order on file or this process has no WixSiteID configured.
func (c consoleLinks) wixURL(subscriptionID string) string {
	return domain.WixSubscriptionURL(c.WixSiteID, subscriptionID)
}

// unifiURL builds a member's UniFi Access console URL: the console's own
// "/access/admins/users?userId=<id>" page, confirmed against a real UniFi
// Access console — the userId query param is exactly the Access API user id
// we already store as Member.UnifiUserID. Empty when either the member has
// no UniFi account or this process has no console URL configured.
func (c consoleLinks) unifiURL(m *domain.Member) string {
	if m.UnifiUserID == "" || c.UnifiConsoleURL == "" {
		return ""
	}
	return c.UnifiConsoleURL + "/access/admins/users?userId=" + m.UnifiUserID
}

// waiverURL is a signed waiver's page in the WaiverForever web app, from a
// real example ("https://app.waiverforever.com/get_signed_doc/<id>"). It's
// keyed on what looks like the API's waiver id (domain.Waiver.ID), the same
// ten-characters-and-a-timestamp format; the docs use the tracking id only
// for pending waivers. It opens only for someone logged in to WaiverForever.
// Empty when there's no waiver.
func waiverURL(waiverID string) string {
	if waiverID == "" {
		return ""
	}
	return "https://app.waiverforever.com/get_signed_doc/" + url.PathEscape(waiverID)
}
