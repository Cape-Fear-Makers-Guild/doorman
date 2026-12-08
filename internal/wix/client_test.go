// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package wix

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
)

// newTestClient points the client at the test server's URLs so we can assert the
// real URL/query/header construction.
func newTestClient(srv *httptest.Server) *HTTPClient {
	c := New("test-api-key", "test-site-id")
	c.http = srv.Client()
	c.ordersURL = srv.URL + "/orders"
	c.membersURL = srv.URL + "/members/"
	return c
}

func TestListEntitlementOrders_RequestShapeAndPaging(t *testing.T) {
	page := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "test-api-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("wix-site-id"); got != "test-site-id" {
			t.Errorf("wix-site-id = %q", got)
		}
		q := r.URL.Query()
		want := []string{"ACTIVE", "CANCELED", "PAUSED", "ENDED", "PENDING"}
		if statuses := q["orderStatuses"]; !equalSlice(statuses, want) {
			t.Errorf("orderStatuses = %v, want %v", statuses, want)
		}
		// Second page must have offset=2 (count of orders from first page).
		if page == 1 && q.Get("offset") != "2" {
			t.Errorf("second page offset = %q, want 2", q.Get("offset"))
		}
		w.Header().Set("Content-Type", "application/json")
		if page == 0 {
			page++
			w.Write([]byte(`{
				"orders":[
					{"id":"o1","subscriptionId":"sub-1","status":"ACTIVE","buyer":{"memberId":"m1"},"planName":"Maker"},
					{"id":"o2","status":"CANCELED","endDate":"2026-12-31T00:00:00Z","buyer":{"memberId":"m2"},"planName":"Maker"}
				],
				"pagingMetadata":{"count":2,"total":3,"hasNext":true,"cursors":{"next":"cursor-abc"}}
			}`))
			return
		}
		w.Write([]byte(`{
			"orders":[{"id":"o3","status":"ACTIVE","buyer":{"memberId":"m3"},"planName":"Pro"}],
			"pagingMetadata":{"count":1,"total":3,"hasNext":false,"cursors":{}}
		}`))
	}))
	defer srv.Close()

	c := newTestClient(srv)
	orders, err := c.ListEntitlementOrders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(orders) != 3 {
		t.Fatalf("got %d orders across pages, want 3", len(orders))
	}
	if orders[0].Status != domain.StatusActive || orders[0].BuyerMemberID != "m1" {
		t.Errorf("order[0] decoded wrong: %+v", orders[0])
	}
	// subscriptionId is distinct from id (issue #64's Wix deep link is keyed on
	// it, not on the order's own id) — assert it decodes into its own field
	// rather than getting confused with/overwritten by ID.
	if orders[0].SubscriptionID != "sub-1" || orders[0].ID != "o1" {
		t.Errorf("order[0] SubscriptionID/ID = %q/%q, want sub-1/o1", orders[0].SubscriptionID, orders[0].ID)
	}
	if orders[1].EndDate == nil {
		t.Errorf("canceled order should have an end date")
	}
	if orders[1].PlanName != "Maker" {
		t.Errorf("plan name decode wrong: %q", orders[1].PlanName)
	}
}

func TestGetMember_Decode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"member":{"id":"m1","loginEmail":"jane@personal.com","contact":{"firstName":"Jane","lastName":"Smith","emails":["alt@personal.com"]}}}`))
	}))
	defer srv.Close()

	c := newTestClient(srv)
	m, err := c.GetMember(context.Background(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if m.FirstName != "Jane" || m.LastName != "Smith" {
		t.Errorf("name decode wrong: %+v", m)
	}
	if m.PersonalEmail() != "jane@personal.com" {
		t.Errorf("personal email = %q, want login email", m.PersonalEmail())
	}
}

func TestAPIError_NoCredentialsLeaked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"message":"forbidden"}`))
	}))
	defer srv.Close()

	c := newTestClient(srv)
	_, err := c.ListEntitlementOrders(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if got := err.Error(); !contains(got, "403") || contains(got, "test-api-key") {
		t.Errorf("error must include status but not the api key: %q", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func equalSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Wix saying hasNext=false while total exceeds what we received means the list
// is truncated; returning it would read as "everyone else lapsed".
func TestListEntitlementOrders_TruncatedTotalIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"orders":[{"id":"o1","status":"ACTIVE","buyer":{"memberId":"m1"}}],
			"pagingMetadata":{"count":1,"total":50,"hasNext":false}}`))
	}))
	defer srv.Close()
	if _, err := newTestClient(srv).ListEntitlementOrders(context.Background()); err == nil {
		t.Fatal("expected truncation error")
	}
}

// TestListEntitlementOrders_BadEndDateFlagged (issue #9): an end date that
// doesn't parse leaves EndDate nil but keeps the raw value, so the sync pass
// can record it instead of silently reading the order as open-ended.
func TestListEntitlementOrders_BadEndDateFlagged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
			"orders":[
				{"id":"o1","status":"CANCELED","endDate":"31/12/2026","buyer":{"memberId":"m1"}},
				{"id":"o2","status":"CANCELED","endDate":"2026-12-31T00:00:00Z","buyer":{"memberId":"m2"}},
				{"id":"o3","status":"ACTIVE","endDate":"","buyer":{"memberId":"m3"}}
			],
			"pagingMetadata":{"count":3,"total":3,"hasNext":false,"cursors":{}}
		}`))
	}))
	defer srv.Close()

	orders, err := newTestClient(srv).ListEntitlementOrders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(orders) != 3 {
		t.Fatalf("got %d orders, want 3", len(orders))
	}
	if orders[0].EndDate != nil || orders[0].BadEndDate != "31/12/2026" {
		t.Errorf("o1 EndDate=%v BadEndDate=%q, want nil and the raw value", orders[0].EndDate, orders[0].BadEndDate)
	}
	if orders[1].EndDate == nil || orders[1].BadEndDate != "" {
		t.Errorf("o2 EndDate=%v BadEndDate=%q, want parsed and no flag", orders[1].EndDate, orders[1].BadEndDate)
	}
	if orders[2].EndDate != nil || orders[2].BadEndDate != "" {
		t.Errorf("o3 EndDate=%v BadEndDate=%q, want open-ended and no flag", orders[2].EndDate, orders[2].BadEndDate)
	}
}
