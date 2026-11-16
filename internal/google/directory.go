// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
)

// CreateUser provisions a new Workspace user with a temp password the member must
// change on first login, and a recovery email pointing at their personal address.
// Returns the immutable Directory user id.
func (s *Services) CreateUser(ctx context.Context, first, last, email, tempPassword, recoveryEmail string) (string, error) {
	u := &admin.User{
		PrimaryEmail: email,
		Name: &admin.UserName{
			GivenName:  first,
			FamilyName: last,
		},
		Password:                  tempPassword,
		ChangePasswordAtNextLogin: true,
	}
	if recoveryEmail != "" {
		u.RecoveryEmail = recoveryEmail
	}

	created, err := s.Directory.Users.Insert(u).Context(ctx).Do()
	if err != nil {
		return "", fmt.Errorf("create user %s: %w", email, err)
	}
	return created.Id, nil
}

// SetPassword resets a user's password (used by the welcome re-send path, since the
// original temp password is never persisted).
func (s *Services) SetPassword(ctx context.Context, email, password string) error {
	_, err := s.Directory.Users.Update(email, &admin.User{
		Password:                  password,
		ChangePasswordAtNextLogin: true,
	}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("set password for %s: %w", email, err)
	}
	return nil
}

// SuspendUser suspends a user (cuts access without deleting — PLAN §7).
func (s *Services) SuspendUser(ctx context.Context, email string) error {
	_, err := s.Directory.Users.Update(email, &admin.User{
		Suspended:       true,
		ForceSendFields: []string{"Suspended"},
	}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("suspend user %s: %w", email, err)
	}
	return nil
}

// Reactivate un-suspends a previously suspended user. Suspended:false is the zero
// value, so ForceSendFields is required for it to be sent.
func (s *Services) Reactivate(ctx context.Context, email string) error {
	_, err := s.Directory.Users.Update(email, &admin.User{
		Suspended:       false,
		ForceSendFields: []string{"Suspended"},
	}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("reactivate user %s: %w", email, err)
	}
	return nil
}

// UserExists reports whether a user with the given email exists. A 404 is a
// definitive "no"; other errors propagate.
func (s *Services) UserExists(ctx context.Context, email string) (bool, error) {
	_, err := s.Directory.Users.Get(email).Context(ctx).Do()
	if err == nil {
		return true, nil
	}
	var gerr *googleapi.Error
	if errors.As(err, &gerr) && gerr.Code == http.StatusNotFound {
		return false, nil
	}
	return false, fmt.Errorf("get user %s: %w", email, err)
}

// LookupUserID returns the immutable Directory user id for an email. Used to adopt
// an account after a create returns 409 Conflict (a prior, lost-response create
// already succeeded). A 404 surfaces as a wrapped error so the caller can tell
// "not found" apart from success.
func (s *Services) LookupUserID(ctx context.Context, email string) (string, error) {
	u, err := s.Directory.Users.Get(email).Context(ctx).Do()
	if err != nil {
		return "", fmt.Errorf("lookup user %s: %w", email, err)
	}
	return u.Id, nil
}

// ListUsers returns all users in the domain, paginating automatically.
func (s *Services) ListUsers(ctx context.Context) ([]*admin.User, error) {
	var users []*admin.User
	call := s.Directory.Users.List().Customer("my_customer").MaxResults(500).Context(ctx)
	pages := 0
	if err := call.Pages(ctx, func(page *admin.Users) error {
		users = append(users, page.Users...)
		pages++
		if s.Log != nil {
			s.Log.Debug("google users page", "page", pages, "received", len(page.Users), "total_so_far", len(users))
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	return users, nil
}
