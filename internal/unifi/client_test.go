// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package unifi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

	c := New(srv.URL, "tok", nil)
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

	c := New(srv.URL, "tok", nil)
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

	c := New(srv.URL, "tok", nil)
	_, err := c.ListUsers(context.Background())
	if err == nil {
		t.Fatal("ListUsers: want error, got nil")
	}
	if !IsAPIError(err) {
		t.Fatalf("IsAPIError = false for %v", err)
	}
}

func TestUpdateUserEmailSendsOnlyTheEmail(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprint(w, `{"code":"SUCCESS"}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", nil)
	if err := c.UpdateUserEmail(context.Background(), "abc", "jane@example.com"); err != nil {
		t.Fatalf("UpdateUserEmail: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/api/v1/developer/users/abc" {
		t.Errorf("got %s %s, want PUT /api/v1/developer/users/abc", gotMethod, gotPath)
	}
	// Only the email: anything else in the body would overwrite live fields.
	if len(gotBody) != 1 || gotBody["user_email"] != "jane@example.com" {
		t.Errorf("body = %v, want just user_email=jane@example.com", gotBody)
	}
}

func TestSetPIN(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	reply := `{"code":"SUCCESS","msg":"success"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprint(w, reply)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", nil)
	if err := c.SetPIN(context.Background(), "abc", "009725"); err != nil {
		t.Fatalf("SetPIN: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/api/v1/developer/users/abc/pin_codes" {
		t.Errorf("got %s %s, want PUT /api/v1/developer/users/abc/pin_codes", gotMethod, gotPath)
	}
	// A string, so leading zeros survive.
	if len(gotBody) != 1 || gotBody["pin_code"] != "009725" {
		t.Errorf("body = %v, want just pin_code=\"009725\"", gotBody)
	}

	// What our console sends for a PIN another user has (HTTP 200).
	reply = `{"code":"CODE_SYSTEM_ERROR","msg":"Server system error."}`
	err := c.SetPIN(context.Background(), "abc", "009725")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodePINRejected {
		t.Fatalf("SetPIN on a taken PIN = %v, want an APIError with code %s", err, ErrCodePINRejected)
	}
	if strings.Contains(err.Error(), "009725") {
		t.Errorf("error %q contains the PIN", err)
	}
}

// The same refusal, should the console send it with an error status.
func TestSetPINRefusedWithErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"code":"CODE_SYSTEM_ERROR","msg":"Server system error."}`)
	}))
	defer srv.Close()
	err := New(srv.URL, "tok", nil).SetPIN(context.Background(), "abc", "009725")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodePINRejected || ae.Status != http.StatusInternalServerError {
		t.Fatalf("SetPIN = %v, want an APIError with status 500 and code %s", err, ErrCodePINRejected)
	}
}

func TestGetAccessPolicy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/developer/access_policies/p1" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"code":"SUCCESS","data":{"id":"p1","name":"Members"}}`)
	}))
	defer srv.Close()

	p, err := New(srv.URL, "tok", nil).GetAccessPolicy(context.Background(), "p1")
	if err != nil {
		t.Fatalf("GetAccessPolicy: %v", err)
	}
	if p.ID != "p1" || p.Name != "Members" {
		t.Errorf("got %+v", p)
	}
}

// TestUserGroups decodes the group list and a group's members using the
// shapes a real controller returned (trimmed).
func TestUserGroups(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/developer/user_groups":
			fmt.Fprint(w, `{"code":"SUCCESS","msg":"success","data":[{
				"full_name":"CFMG 2.0 NVR / Wired Wizards Mentor","id":"g1",
				"name":"Wired Wizards Mentor","up_id":"root","up_ids":["root"]}]}`)
		case "/api/v1/developer/user_groups/g1/users/all":
			fmt.Fprint(w, `{"code":"SUCCESS","msg":"success","data":[{
				"id":"u1","first_name":"Sammy","last_name":"Varga","full_name":"Sammy Varga",
				"status":"ACTIVE","user_email":"sammy@example.com","email":"","username":""}]}`)
		case "/api/v1/developer/user_groups/g1/access_policies":
			fmt.Fprint(w, `{"code":"SUCCESS","msg":"success","data":[{
				"id":"p1","name":"Full Access","resources":[{"id":"dg1","type":"door_group"}],
				"schedule_id":"s1"}]}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", nil)
	policies, err := c.ListUserGroupPolicies(context.Background(), "g1")
	if err != nil {
		t.Fatalf("ListUserGroupPolicies: %v", err)
	}
	if len(policies) != 1 || policies[0] != (AccessPolicy{ID: "p1", Name: "Full Access"}) {
		t.Fatalf("policies = %+v, want [Full Access p1]", policies)
	}
	groups, err := c.ListUserGroups(context.Background())
	if err != nil {
		t.Fatalf("ListUserGroups: %v", err)
	}
	want := UserGroup{ID: "g1", Name: "Wired Wizards Mentor", FullName: "CFMG 2.0 NVR / Wired Wizards Mentor", UpID: "root"}
	if len(groups) != 1 || groups[0] != want {
		t.Fatalf("groups = %+v, want [%+v]", groups, want)
	}
	users, err := c.ListUserGroupUsers(context.Background(), "g1")
	if err != nil {
		t.Fatalf("ListUserGroupUsers: %v", err)
	}
	if len(users) != 1 || users[0].ID != "u1" {
		t.Fatalf("users = %+v, want one user u1", users)
	}
}
