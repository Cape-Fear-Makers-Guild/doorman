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
	"log/slog"
	"net/http"
	"net/url"
	"os"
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
	// ListEntitlementOrders returns all orders in any non-draft status, paged.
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
	// Verbose prints each outgoing request URL (never credentials) to stderr.
	Verbose bool
	// Log receives debug-level paging detail. Nil discards it.
	Log *slog.Logger
}

func (c *HTTPClient) debug(msg string, args ...any) {
	if c.Log != nil {
		c.Log.Debug(msg, args...)
	}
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
	if c.Verbose {
		fmt.Fprintf(os.Stderr, "wix %s: GET %s\n", op, rawURL)
	}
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

var orderStatuses = []string{"ACTIVE", "CANCELED", "PAUSED", "ENDED", "PENDING"}

func (c *HTTPClient) ListEntitlementOrders(ctx context.Context) ([]domain.Order, error) {
	var all []domain.Order
	seen := make(map[string]struct{})
	offset := 0
	pages := 0
	for {
		q := url.Values{}
		for _, s := range orderStatuses {
			q.Add("orderStatuses", s)
		}
		q.Set("limit", fmt.Sprintf("%d", pageLimit))
		q.Set("offset", fmt.Sprintf("%d", offset))

		var page ordersResponse
		if err := c.do(ctx, "ListOrders", c.ordersURL+"?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		for _, o := range page.Orders {
			if _, dup := seen[o.ID]; !dup {
				seen[o.ID] = struct{}{}
				all = append(all, toDomainOrder(o))
			}
		}
		if c.Verbose {
			m := page.PagingMetadata
			fmt.Fprintf(os.Stderr, "  paging: count=%d offset=%d total=%d hasNext=%v\n",
				m.Count, offset, m.Total, m.HasNext)
		}
		pages++
		c.debug("wix orders page", "page", pages, "offset", offset, "received", len(page.Orders),
			"count", page.PagingMetadata.Count, "total", page.PagingMetadata.Total,
			"has_next", page.PagingMetadata.HasNext, "too_many_to_count", page.PagingMetadata.TooManyToCount)
		offset += len(page.Orders)
		if !page.PagingMetadata.HasNext || len(page.Orders) == 0 {
			// Wix says there is nothing more, but if it also reported a total
			// larger than what we received the list is truncated. Callers treat
			// absence from this list as "no longer entitled", so fail loudly
			// instead of returning a partial list.
			m := page.PagingMetadata
			if !m.TooManyToCount && m.Total > offset {
				return nil, fmt.Errorf("wix ListOrders: truncated result: received %d orders but total is %d", offset, m.Total)
			}
			break
		}
	}
	c.debug("wix orders listed", "pages", pages, "received", offset, "unique_orders", len(all))
	return all, nil
}

func (c *HTTPClient) GetMember(ctx context.Context, memberID string) (Member, error) {
	var resp memberResponse
	// fieldsets=FULL is required to get contact (name, emails) and loginEmail.
	// Without it Wix returns only the PUBLIC fieldset (id + profile slug).
	rawURL := c.membersURL + url.PathEscape(memberID) + "?fieldsets=FULL"
	if err := c.do(ctx, "GetMember", rawURL, &resp); err != nil {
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
		ID:             o.ID,
		SubscriptionID: o.SubscriptionID,
		Status:         domain.OrderStatus(o.Status),
		PlanName:       o.PlanName,
		BuyerMemberID:  o.Buyer.MemberID,
	}
	if o.EndDate != nil && *o.EndDate != "" {
		if t, err := time.Parse(time.RFC3339, *o.EndDate); err == nil {
			d.EndDate = &t
		} else {
			d.BadEndDate = *o.EndDate
		}
	}
	return d
}
