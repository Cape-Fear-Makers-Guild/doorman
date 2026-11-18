// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package unifi is a REST client for the UniFi Access developer API. It creates
// and deactivates door users and assigns the base access policy. PIN management is
// intentionally left manual (PLAN §8): AssignPIN exists only for the one-off
// controller migration in cmd/unifi-migrate, and the reconcile engine never
// calls it.
package unifi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Status values for UniFi door users.
const (
	StatusActive      = "ACTIVE"
	StatusDeactivated = "DEACTIVATED"
)

// Client manages UniFi Access door users.
type Client interface {
	CreateUser(ctx context.Context, first, last, email string) (string, error)
	AssignPolicy(ctx context.Context, userID, policyID string) error
	Deactivate(ctx context.Context, userID string) error
	Reactivate(ctx context.Context, userID string) error
	UpdateUserEmail(ctx context.Context, userID, email string) error
}

// HTTPClient is the concrete UniFi Access client.
type HTTPClient struct {
	baseURL string
	token   string
	http    *http.Client
	// Log receives debug-level paging detail. Nil discards it.
	Log *slog.Logger
}

// New builds a UniFi client. If tlsInsecure is true, server-cert verification is
// skipped (for self-signed console certs); prefer pinning a CA in production.
func New(baseURL, token string, tlsInsecure bool) *HTTPClient {
	return &HTTPClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: tlsInsecure}, //nolint:gosec // opt-in for self-signed labs
			},
		},
	}
}

// APIError carries the status/envelope for logging without leaking the token.
type APIError struct {
	Op     string
	Status int
	Code   string
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("unifi %s: status %d code %q: %s", e.Op, e.Status, e.Code, e.Body)
}

// do issues a request and unwraps the {"code":"SUCCESS","data":...} envelope into
// out (which may be nil).
func (c *HTTPClient) do(ctx context.Context, op, method, path string, reqBody, out any) error {
	var body io.Reader
	if reqBody != nil {
		buf, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("unifi %s: encode: %w", op, err)
		}
		body = bytes.NewReader(buf)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("unifi %s: %w", op, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Op: op, Status: resp.StatusCode, Body: string(raw)}
	}

	var env envelope
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("unifi %s: decode envelope: %w", op, err)
		}
		if env.Code != "" && env.Code != "SUCCESS" {
			return &APIError{Op: op, Status: resp.StatusCode, Code: env.Code, Body: env.Msg}
		}
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("unifi %s: decode data: %w", op, err)
		}
	}
	return nil
}

func (c *HTTPClient) CreateUser(ctx context.Context, first, last, email string) (string, error) {
	var data User
	err := c.do(ctx, "CreateUser", http.MethodPost, "/api/v1/developer/users",
		createUserRequest{FirstName: first, LastName: last, Email: email}, &data)
	if err != nil {
		return "", err
	}
	return data.ID, nil
}

// RegisterUser creates a door user with the full registration field set
// (employee number and onboarding date as well as name and email), returning
// its id. CreateUser covers the engine's narrower needs.
func (c *HTTPClient) RegisterUser(ctx context.Context, u NewUser) (string, error) {
	var data User
	if err := c.do(ctx, "RegisterUser", http.MethodPost, "/api/v1/developer/users", u, &data); err != nil {
		return "", err
	}
	return data.ID, nil
}

// AssignPIN sets a door user's PIN. The API only ever returns a PIN's hash, so
// the plaintext must come from the caller. Only cmd/unifi-migrate uses this;
// doorman itself leaves PINs to manual enrollment.
func (c *HTTPClient) AssignPIN(ctx context.Context, userID, pin string) error {
	return c.do(ctx, "AssignPIN", http.MethodPut,
		"/api/v1/developer/users/"+userID+"/pin_codes",
		pinRequest{PINCode: pin}, nil)
}

func (c *HTTPClient) AssignPolicy(ctx context.Context, userID, policyID string) error {
	return c.do(ctx, "AssignPolicy", http.MethodPut,
		"/api/v1/developer/users/"+userID+"/access_policies",
		policyRequest{AccessPolicyIDs: []string{policyID}}, nil)
}

// EnsurePolicy gives user policyID in addition to whatever policies it already
// has. The access_policies endpoint is a PUT of the full id list, so sending
// just [policyID] (as AssignPolicy does for a brand-new user) could strip
// existing policies; this sends the union instead. user must be a fresh read.
func (c *HTTPClient) EnsurePolicy(ctx context.Context, user User, policyID string) error {
	ids := UnionPolicyIDs(user, policyID)
	return c.do(ctx, "EnsurePolicy", http.MethodPut,
		"/api/v1/developer/users/"+user.ID+"/access_policies",
		policyRequest{AccessPolicyIDs: ids}, nil)
}

// UnionPolicyIDs returns user's current policy ids (from either the id list or
// the expanded policies) plus extra, deduplicated, existing ones first.
func UnionPolicyIDs(user User, extra string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range user.AccessPolicyIDs {
		add(id)
	}
	for _, p := range user.AccessPolicies {
		add(p.ID)
	}
	add(extra)
	return out
}

func (c *HTTPClient) Deactivate(ctx context.Context, userID string) error {
	return c.do(ctx, "Deactivate", http.MethodPut,
		"/api/v1/developer/users/"+userID,
		statusRequest{Status: StatusDeactivated}, nil)
}

func (c *HTTPClient) Reactivate(ctx context.Context, userID string) error {
	return c.do(ctx, "Reactivate", http.MethodPut,
		"/api/v1/developer/users/"+userID,
		statusRequest{Status: StatusActive}, nil)
}

// UpdateUserEmail rewrites a door user's email address, leaving every other field
// alone. Used when adopting an account that predates doorman and whose address
// doesn't match the member's — the same PUT endpoint as Deactivate, with only the
// email in the body.
func (c *HTTPClient) UpdateUserEmail(ctx context.Context, userID, email string) error {
	return c.do(ctx, "UpdateUserEmail", http.MethodPut,
		"/api/v1/developer/users/"+userID,
		emailRequest{Email: email}, nil)
}

// GetUser fetches a door user by id, with access policies expanded. Used by
// Diagnose's UniFi probe as a read-only connectivity check (a not-found
// APIError still proves the console is reachable and the token valid) and by
// unifi-check to verify mutations round-trip.
func (c *HTTPClient) GetUser(ctx context.Context, userID string) (User, error) {
	var data User
	err := c.do(ctx, "GetUser", http.MethodGet,
		"/api/v1/developer/users/"+userID+"?expand[]=access_policy", nil, &data)
	if err != nil {
		return User{}, err
	}
	return data, nil
}

// GetAccessPolicy fetches one access policy by id. unifi-migrate uses it as a
// preflight so a wrong policy id fails before any user is written.
func (c *HTTPClient) GetAccessPolicy(ctx context.Context, policyID string) (AccessPolicy, error) {
	var data AccessPolicy
	err := c.do(ctx, "GetAccessPolicy", http.MethodGet,
		"/api/v1/developer/access_policies/"+policyID, nil, &data)
	if err != nil {
		return AccessPolicy{}, err
	}
	return data, nil
}

// ListUsers fetches every door user, paginating until a short page. Policies are
// expanded so callers see resolved policy names, not just ids.
func (c *HTTPClient) ListUsers(ctx context.Context) ([]User, error) {
	const pageSize = 100
	var all []User
	for page := 1; ; page++ {
		var batch []User
		path := fmt.Sprintf("/api/v1/developer/users?page_num=%d&page_size=%d&expand[]=access_policy",
			page, pageSize)
		if err := c.do(ctx, "ListUsers", http.MethodGet, path, nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if c.Log != nil {
			c.Log.Debug("unifi users page", "page", page, "received", len(batch), "total_so_far", len(all))
		}
		if len(batch) < pageSize {
			return all, nil
		}
	}
}

// ListUserGroups fetches every user group. The endpoint isn't paginated.
func (c *HTTPClient) ListUserGroups(ctx context.Context) ([]UserGroup, error) {
	var data []UserGroup
	if err := c.do(ctx, "ListUserGroups", http.MethodGet, "/api/v1/developer/user_groups", nil, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// ListUserGroupUsers fetches every door user in one user group. The users
// come back without credentials or policies (no pin_code, nfc_cards, or
// access_policies), so only their ids and names are meaningful.
func (c *HTTPClient) ListUserGroupUsers(ctx context.Context, groupID string) ([]User, error) {
	var data []User
	if err := c.do(ctx, "ListUserGroupUsers", http.MethodGet,
		"/api/v1/developer/user_groups/"+groupID+"/users/all", nil, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// ListUserGroupPolicies fetches the access policies assigned to a user group
// itself (as distinct from those assigned to its users one by one).
func (c *HTTPClient) ListUserGroupPolicies(ctx context.Context, groupID string) ([]AccessPolicy, error) {
	var data []AccessPolicy
	if err := c.do(ctx, "ListUserGroupPolicies", http.MethodGet,
		"/api/v1/developer/user_groups/"+groupID+"/access_policies", nil, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// IsAPIError reports whether err is a server-side UniFi APIError (as opposed to a
// transport/connection error). Doctor treats the former as "reached the console".
func IsAPIError(err error) bool {
	var ae *APIError
	return errors.As(err, &ae)
}
