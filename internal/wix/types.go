// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package wix

// DTOs mirroring the subset of the Wix Pricing Plans + Members REST responses
// Doorman consumes. Only fields we actually use are mapped.

// Member is the public shape returned by GetMember: name + contact emails.
type Member struct {
	ID         string
	FirstName  string
	LastName   string
	LoginEmail string
	Contacts   []string // additional contact emails, best-effort
}

// --- wire types (internal) ---

type ordersResponse struct {
	Orders         []wixOrder       `json:"orders"`
	PagingMetadata pagingMetadataV2 `json:"pagingMetadata"`
}

type wixOrder struct {
	ID      string  `json:"id"`
	Status  string  `json:"status"`
	EndDate *string `json:"endDate"` // RFC3339; absent/null = open-ended
	Buyer   struct {
		MemberID string `json:"memberId"`
	} `json:"buyer"`
	PricingPlan struct {
		Name string `json:"name"`
	} `json:"pricingPlan"`
}

type pagingMetadataV2 struct {
	Count          int     `json:"count"`
	Offset         int     `json:"offset"`
	Total          int     `json:"total"`
	HasNext        bool    `json:"hasNext"`
	TooManyToCount bool    `json:"tooManyToCount"`
	Cursors        cursors `json:"cursors"`
}

type cursors struct {
	Next string `json:"next"`
	Prev string `json:"prev"`
}

type memberResponse struct {
	Member struct {
		ID      string `json:"id"`
		Contact struct {
			FirstName string   `json:"firstName"`
			LastName  string   `json:"lastName"`
			Emails    []string `json:"emails"`
		} `json:"contact"`
		LoginEmail string `json:"loginEmail"`
	} `json:"member"`
}
