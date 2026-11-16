// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package google wraps the Google Workspace Admin Directory and Gmail APIs behind
// small, intention-revealing methods. Authentication uses a service account with
// domain-wide delegation, impersonating an automation admin.
package google

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"golang.org/x/oauth2/google"
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
)

// Services bundles the Directory and Gmail clients built from one impersonated
// credential.
type Services struct {
	Directory *admin.Service
	Gmail     *gmail.Service
	// impersonate is the admin/sender account; used as the Gmail "me" identity.
	impersonate string
	// Log receives debug-level paging detail. Nil discards it.
	Log *slog.Logger
}

// NewServices builds impersonated Directory + Gmail clients from a service-account
// JSON key file. subject is the admin to impersonate (domain-wide delegation).
// Requires DWD scopes: admin.directory.user, gmail.send.
func NewServices(ctx context.Context, saJSONPath, subject string) (*Services, error) {
	saJSON, err := os.ReadFile(saJSONPath)
	if err != nil {
		return nil, fmt.Errorf("read service account key: %w", err)
	}

	jwtCfg, err := google.JWTConfigFromJSON(saJSON,
		admin.AdminDirectoryUserScope,
		gmail.GmailSendScope,
	)
	if err != nil {
		return nil, fmt.Errorf("parse service account key: %w", err)
	}
	jwtCfg.Subject = subject // domain-wide delegation impersonation

	httpClient := jwtCfg.Client(ctx)

	dirSvc, err := admin.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, fmt.Errorf("build directory service: %w", err)
	}
	gmailSvc, err := gmail.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, fmt.Errorf("build gmail service: %w", err)
	}

	return &Services{Directory: dirSvc, Gmail: gmailSvc, impersonate: subject}, nil
}

// NewReadOnlyDirectory builds an impersonated Directory client with read-only
// access. Use this for smoke tests and read-only tooling.
// Requires DWD scope: admin.directory.user.readonly.
func NewReadOnlyDirectory(ctx context.Context, saJSONPath, subject string) (*Services, error) {
	saJSON, err := os.ReadFile(saJSONPath)
	if err != nil {
		return nil, fmt.Errorf("read service account key: %w", err)
	}

	jwtCfg, err := google.JWTConfigFromJSON(saJSON, admin.AdminDirectoryUserReadonlyScope)
	if err != nil {
		return nil, fmt.Errorf("parse service account key: %w", err)
	}
	jwtCfg.Subject = subject

	httpClient := jwtCfg.Client(ctx)

	dirSvc, err := admin.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, fmt.Errorf("build directory service: %w", err)
	}

	return &Services{Directory: dirSvc, impersonate: subject}, nil
}
