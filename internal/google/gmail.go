// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"google.golang.org/api/gmail/v1"
)

// SendWelcome sends the onboarding email — new username + temp password + a note
// that it must be changed on first login — to the member's personal inbox, as the
// impersonated automation account. This is the primary onboarding delivery (PLAN §9).
func (s *Services) SendWelcome(ctx context.Context, toPersonal, username, tempPassword string) error {
	if toPersonal == "" {
		return fmt.Errorf("send welcome: no personal email on file")
	}

	subject := "Welcome to CF Makers — your account is ready"
	body := strings.Join([]string{
		"Welcome to CF Makers!",
		"",
		"Your Google Workspace account has been created:",
		"",
		"    Username: " + username,
		"    Temporary password: " + tempPassword,
		"",
		"You'll be prompted to set a new password the first time you log in.",
		"Sign in at https://accounts.google.com using the username above.",
		"",
		"See you in the space,",
		"The CF Makers automation",
	}, "\r\n")

	raw := buildMIME(toPersonal, s.impersonate, subject, body)
	msg := &gmail.Message{Raw: base64.URLEncoding.EncodeToString([]byte(raw))}

	if _, err := s.Gmail.Users.Messages.Send("me", msg).Context(ctx).Do(); err != nil {
		return fmt.Errorf("send welcome to %s: %w", toPersonal, err)
	}
	return nil
}

func buildMIME(to, from, subject, body string) string {
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: " + subject + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n")
	b.WriteString("\r\n")
	b.WriteString(body)
	return b.String()
}
