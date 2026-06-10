// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package unifi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListUsersPaginates(t *testing.T) {
	// Two pages: a full page of 100, then a short page of 1.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/developer/users" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer tok")
		}
		page := r.URL.Query().Get("page_num")
		var users []User
		switch page {
		case "1":
			for i := 0; i < 100; i++ {
				users = append(users, User{ID: fmt.Sprintf("u%d", i), Status: StatusActive})
			}
		case "2":
			users = []User{{ID: "u100", Status: StatusDeactivated}}
		default:
			t.Errorf("unexpected page_num %q", page)
		}
		data, _ := json.Marshal(users)
		json.NewEncoder(w).Encode(map[string]any{"code": "SUCCESS", "data": json.RawMessage(data)})
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", false)
	users, err := c.ListUsers(context.Background())
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(users) != 101 {
		t.Fatalf("got %d users, want 101", len(users))
	}
	if users[100].ID != "u100" || users[100].Status != StatusDeactivated {
		t.Errorf("last user = %+v, want u100/DEACTIVATED", users[100])
	}
}

func TestGetUserDecodesPoliciesAndPIN(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/developer/users/abc" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"code":"SUCCESS","data":{
			"id":"abc","first_name":"Ada","last_name":"Lovelace","status":"ACTIVE",
			"access_policy_ids":["p1"],
			"access_policies":[{"id":"p1","name":"Base"}],
			"pin_code":{"token":"hashed"}}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", false)
	u, err := c.GetUser(context.Background(), "abc")
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if !u.HasPolicy("p1") {
		t.Error("HasPolicy(p1) = false, want true")
	}
	if u.HasPolicy("p2") {
		t.Error("HasPolicy(p2) = true, want false")
	}
	if !u.HasPIN() {
		t.Error("HasPIN() = false, want true")
	}
}

func TestHasPINEmptyShapes(t *testing.T) {
	for _, raw := range []string{"", `""`, "null", "{}"} {
		u := User{PINCode: json.RawMessage(raw)}
		if u.HasPIN() {
			t.Errorf("HasPIN() = true for pin_code %q, want false", raw)
		}
	}
}

func TestErrorEnvelopeBecomesAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"code":"CODE_PARAMS_INVALID","msg":"bad params"}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", false)
	_, err := c.ListUsers(context.Background())
	if err == nil {
		t.Fatal("ListUsers: want error, got nil")
	}
	if !IsAPIError(err) {
		t.Fatalf("IsAPIError = false for %v", err)
	}
}
