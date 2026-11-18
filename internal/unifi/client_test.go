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

func TestUpdateUserEmailSendsOnlyTheEmail(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprint(w, `{"code":"SUCCESS"}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", false)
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

func TestRegisterUserSendsFullFieldSet(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprint(w, `{"code":"SUCCESS","data":{"id":"new-id"}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", false)
	id, err := c.RegisterUser(context.Background(), NewUser{
		FirstName: "Jane", LastName: "Doe", Email: "jane@example.com",
		EmployeeNumber: "42", OnboardTime: 1689150139,
	})
	if err != nil {
		t.Fatalf("RegisterUser: %v", err)
	}
	if id != "new-id" {
		t.Errorf("id = %q, want new-id", id)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/developer/users" {
		t.Errorf("got %s %s, want POST /api/v1/developer/users", gotMethod, gotPath)
	}
	want := map[string]any{
		"first_name": "Jane", "last_name": "Doe", "user_email": "jane@example.com",
		"employee_number": "42", "onboard_time": float64(1689150139),
	}
	if fmt.Sprint(gotBody) != fmt.Sprint(want) {
		t.Errorf("body = %v, want %v", gotBody, want)
	}
}

func TestRegisterUserOmitsEmptyOptionalFields(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprint(w, `{"code":"SUCCESS","data":{"id":"x"}}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", false)
	if _, err := c.RegisterUser(context.Background(), NewUser{FirstName: "A", LastName: "B"}); err != nil {
		t.Fatalf("RegisterUser: %v", err)
	}
	if len(gotBody) != 2 {
		t.Errorf("body = %v, want only first_name and last_name", gotBody)
	}
}

func TestAssignPIN(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprint(w, `{"code":"SUCCESS","msg":"success"}`)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", false)
	if err := c.AssignPIN(context.Background(), "abc", "012345"); err != nil {
		t.Fatalf("AssignPIN: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/api/v1/developer/users/abc/pin_codes" {
		t.Errorf("got %s %s, want PUT /api/v1/developer/users/abc/pin_codes", gotMethod, gotPath)
	}
	// Sent as a string so leading zeros survive.
	if len(gotBody) != 1 || gotBody["pin_code"] != "012345" {
		t.Errorf("body = %v, want just pin_code=012345", gotBody)
	}
}

func TestUserDecodesMigrationFields(t *testing.T) {
	raw := `{"id":"u1","employee_number":"7","onboard_time":1689047588,"phone":"555",
		"nfc_cards":[{"id":"100001","token":"d278","type":"ua_card"}]}`
	var u User
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	if u.EmployeeNumber != "7" || u.OnboardTime != 1689047588 || u.Phone != "555" {
		t.Errorf("got %+v", u)
	}
	if len(u.NFCCards) != 1 || u.NFCCards[0].ID != "100001" || u.NFCCards[0].Token != "d278" || u.NFCCards[0].Type != "ua_card" {
		t.Errorf("nfc = %+v", u.NFCCards)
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

	p, err := New(srv.URL, "tok", false).GetAccessPolicy(context.Background(), "p1")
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

	c := New(srv.URL, "tok", false)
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
