// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/option"
)

// newDirectory wires a Services whose Directory client talks to the given test
// handler instead of the real Admin SDK endpoint.
func newDirectory(t *testing.T, h http.HandlerFunc) *Services {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	dir, err := admin.NewService(context.Background(),
		option.WithHTTPClient(srv.Client()),
		option.WithEndpoint(srv.URL))
	if err != nil {
		t.Fatalf("admin.NewService: %v", err)
	}
	return &Services{Directory: dir, impersonate: "admin@cfmakers.com"}
}

// writeJSON is a small helper for the fake Admin SDK responses.
func writeJSON(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	io.WriteString(w, body)
}

func TestCreateUser_RequestAndResponse(t *testing.T) {
	var gotBody admin.User
	svc := newDirectory(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if !strings.Contains(r.URL.Path, "/users") {
			t.Errorf("path = %q, want it to contain /users", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		writeJSON(w, http.StatusOK, `{"id":"dir-id-42","primaryEmail":"jsmith@cfmakers.com"}`)
	})

	id, err := svc.CreateUser(context.Background(),
		"Jane", "Smith", "jsmith@cfmakers.com", "TempPass123!", "jane@personal.com")
	if err != nil {
		t.Fatal(err)
	}
	if id != "dir-id-42" {
		t.Errorf("id = %q, want dir-id-42", id)
	}
	if gotBody.PrimaryEmail != "jsmith@cfmakers.com" {
		t.Errorf("PrimaryEmail = %q", gotBody.PrimaryEmail)
	}
	if gotBody.Name == nil || gotBody.Name.GivenName != "Jane" || gotBody.Name.FamilyName != "Smith" {
		t.Errorf("Name = %+v", gotBody.Name)
	}
	if gotBody.Password != "TempPass123!" {
		t.Errorf("Password not sent through: %q", gotBody.Password)
	}
	if !gotBody.ChangePasswordAtNextLogin {
		t.Error("ChangePasswordAtNextLogin should be true")
	}
	if gotBody.RecoveryEmail != "jane@personal.com" {
		t.Errorf("RecoveryEmail = %q", gotBody.RecoveryEmail)
	}
}

func TestCreateUser_OmitsEmptyRecoveryEmail(t *testing.T) {
	var gotBody admin.User
	svc := newDirectory(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		writeJSON(w, http.StatusOK, `{"id":"x"}`)
	})
	if _, err := svc.CreateUser(context.Background(), "A", "B", "ab@cfmakers.com", "pw", ""); err != nil {
		t.Fatal(err)
	}
	if gotBody.RecoveryEmail != "" {
		t.Errorf("RecoveryEmail = %q, want empty", gotBody.RecoveryEmail)
	}
}

func TestCreateUser_ErrorWrapsEmail(t *testing.T) {
	svc := newDirectory(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusConflict, `{"error":{"code":409,"message":"duplicate"}}`)
	})
	_, err := svc.CreateUser(context.Background(), "A", "B", "dupe@cfmakers.com", "pw", "")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "dupe@cfmakers.com") {
		t.Errorf("error should name the email: %v", err)
	}
}

func TestSetPassword(t *testing.T) {
	var gotBody admin.User
	svc := newDirectory(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method = %s, want PUT (Users.Update)", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		writeJSON(w, http.StatusOK, `{"id":"x"}`)
	})
	if err := svc.SetPassword(context.Background(), "jsmith@cfmakers.com", "NewPass1!"); err != nil {
		t.Fatal(err)
	}
	if gotBody.Password != "NewPass1!" || !gotBody.ChangePasswordAtNextLogin {
		t.Errorf("update body = %+v", gotBody)
	}
}

func TestSuspendAndReactivate_ForceSendsSuspended(t *testing.T) {
	tests := []struct {
		name      string
		call      func(*Services) error
		wantField bool // expected Suspended value in the raw JSON
	}{
		{
			name:      "suspend",
			call:      func(s *Services) error { return s.SuspendUser(context.Background(), "u@cfmakers.com") },
			wantField: true,
		},
		{
			name:      "reactivate",
			call:      func(s *Services) error { return s.Reactivate(context.Background(), "u@cfmakers.com") },
			wantField: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var raw map[string]any
			svc := newDirectory(t, func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&raw)
				writeJSON(w, http.StatusOK, `{"id":"x"}`)
			})
			if err := tt.call(svc); err != nil {
				t.Fatal(err)
			}
			// ForceSendFields must make Suspended appear in the payload even when
			// it's the zero value (false) — otherwise reactivate would be a no-op.
			got, ok := raw["suspended"]
			if !ok {
				t.Fatalf("suspended field not sent; body = %v", raw)
			}
			if got != tt.wantField {
				t.Errorf("suspended = %v, want %v", got, tt.wantField)
			}
		})
	}
}

func TestUserExists(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    bool
		wantErr bool
	}{
		{"found", http.StatusOK, `{"id":"x","primaryEmail":"u@cfmakers.com"}`, true, false},
		{"not found", http.StatusNotFound, `{"error":{"code":404,"message":"not found"}}`, false, false},
		{"server error", http.StatusInternalServerError, `{"error":{"code":500,"message":"boom"}}`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newDirectory(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("method = %s, want GET", r.Method)
				}
				writeJSON(w, tt.status, tt.body)
			})
			got, err := svc.UserExists(context.Background(), "u@cfmakers.com")
			if tt.wantErr != (err != nil) {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("exists = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListUsers_Paginates(t *testing.T) {
	page := 0
	svc := newDirectory(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("customer"); got != "my_customer" {
			t.Errorf("customer = %q, want my_customer", got)
		}
		switch page {
		case 0:
			page++
			// hand back a nextPageToken so the client fetches a second page
			writeJSON(w, http.StatusOK, `{"users":[{"id":"u1"},{"id":"u2"}],"nextPageToken":"tok2"}`)
		default:
			if got := r.URL.Query().Get("pageToken"); got != "tok2" {
				t.Errorf("pageToken = %q, want tok2", got)
			}
			writeJSON(w, http.StatusOK, `{"users":[{"id":"u3"}]}`)
		}
	})

	users, err := svc.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 3 {
		t.Fatalf("got %d users across pages, want 3", len(users))
	}
	if users[0].Id != "u1" || users[2].Id != "u3" {
		t.Errorf("unexpected user ids: %q, %q", users[0].Id, users[2].Id)
	}
}
