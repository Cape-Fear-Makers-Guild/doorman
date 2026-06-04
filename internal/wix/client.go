// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package wix is a thin REST client for the Wix Pricing Plans and Members APIs.
// Wix is the billing source of truth; this client only reads.
package wix

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

const (
	defaultOrdersURL  = "https://www.wixapis.com/pricing-plans/v2/orders"
	defaultMembersURL = "https://www.wixapis.com/members/v1/members/"
	pageLimit         = 50
)

// Client reads membership state from Wix.
type Client interface {
	// ListEntitlementOrders returns all ACTIVE and CANCELED orders, paged.
	ListEntitlementOrders(ctx context.Context) ([]domain.Order, error)
	// GetMember returns name + emails for a Wix member id.
	GetMember(ctx context.Context, memberID string) (Member, error)
}

// HTTPClient is the concrete REST client. The base URLs are fields (not constants)
// so tests can point them at an httptest server.
type HTTPClient struct {
	apiKey     string
	siteID     string
	ordersURL  string
	membersURL string
	http       *http.Client
}

// New returns a Wix client. apiKey and siteID are sent on every request and must
// never be logged.
func New(apiKey, siteID string) *HTTPClient {
	return &HTTPClient{
		apiKey:     apiKey,
		siteID:     siteID,
		ordersURL:  defaultOrdersURL,
		membersURL: defaultMembersURL,
		http:       &http.Client{Timeout: 30 * time.Second},
	}
}

// APIError carries the status and body of a non-2xx response for logging. It
// deliberately never includes request credentials.
type APIError struct {
	Op     string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("wix %s: status %d: %s", e.Op, e.Status, e.Body)
}

func (c *HTTPClient) do(ctx context.Context, op, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.apiKey)
	req.Header.Set("wix-site-id", c.siteID)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("wix %s: %w", op, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Op: op, Status: resp.StatusCode, Body: string(body)}
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("wix %s: decode: %w", op, err)
		}
	}
	return nil
}

func (c *HTTPClient) ListEntitlementOrders(ctx context.Context) ([]domain.Order, error) {
	var all []domain.Order
	offset := 0
	for {
		q := url.Values{}
		q.Add("orderStatuses", "ACTIVE")
		q.Add("orderStatuses", "CANCELED")
		q.Set("paging.limit", strconv.Itoa(pageLimit))
		q.Set("paging.offset", strconv.Itoa(offset))

		var page ordersResponse
		if err := c.do(ctx, "ListOrders", c.ordersURL+"?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		for _, o := range page.Orders {
			all = append(all, toDomainOrder(o))
		}
		if !page.PagingMetadata.HasNext || len(page.Orders) == 0 {
			break
		}
		offset += len(page.Orders)
	}
	return all, nil
}

func (c *HTTPClient) GetMember(ctx context.Context, memberID string) (Member, error) {
	var resp memberResponse
	if err := c.do(ctx, "GetMember", c.membersURL+url.PathEscape(memberID), &resp); err != nil {
		return Member{}, err
	}
	m := Member{
		ID:         resp.Member.ID,
		FirstName:  resp.Member.Contact.FirstName,
		LastName:   resp.Member.Contact.LastName,
		LoginEmail: resp.Member.LoginEmail,
		Contacts:   resp.Member.Contact.Emails,
	}
	return m, nil
}

// PersonalEmail returns the best personal email for the member: the login email if
// present, otherwise the first contact email.
func (m Member) PersonalEmail() string {
	if m.LoginEmail != "" {
		return m.LoginEmail
	}
	if len(m.Contacts) > 0 {
		return m.Contacts[0]
	}
	return ""
}

func toDomainOrder(o wixOrder) domain.Order {
	d := domain.Order{
		ID:            o.ID,
		Status:        domain.OrderStatus(o.Status),
		PlanName:      o.PricingPlan.Name,
		BuyerMemberID: o.Buyer.MemberID,
	}
	if o.EndDate != nil && *o.EndDate != "" {
		if t, err := time.Parse(time.RFC3339, *o.EndDate); err == nil {
			d.EndDate = &t
		}
	}
	return d
}
