// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
)

func TestBuildMIME(t *testing.T) {
	raw := buildMIME("to@x.com", "from@y.com", "Hi there", "line one\r\nline two")

	// Headers and the mandatory blank line before the body.
	for _, want := range []string{
		"From: from@y.com\r\n",
		"To: to@x.com\r\n",
		"Subject: Hi there\r\n",
		"MIME-Version: 1.0\r\n",
		"Content-Type: text/plain; charset=\"UTF-8\"\r\n",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("MIME missing header %q\n---\n%s", want, raw)
		}
	}
	if !strings.Contains(raw, "\r\n\r\nline one\r\nline two") {
		t.Errorf("MIME body not separated by blank line:\n%s", raw)
	}
}

func TestSendWelcome_EmptyPersonalEmail(t *testing.T) {
	// No network client needed: the guard fires before any Gmail call.
	svc := &Services{impersonate: "admin@cfmakers.com"}
	err := svc.SendWelcome(context.Background(), "", "jsmith", "TempPass1!")
	if err == nil {
		t.Fatal("expected an error for an empty personal email")
	}
	if !strings.Contains(err.Error(), "no personal email") {
		t.Errorf("error = %q, want it to explain the missing email", err.Error())
	}
}

func TestSendWelcome_SendsMessage(t *testing.T) {
	var got gmail.Message
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if !strings.Contains(r.URL.Path, "/messages/send") {
			t.Errorf("path = %q, want it to hit messages/send", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("decode message: %v", err)
		}
		writeJSON(w, http.StatusOK, `{"id":"msg-1"}`)
	}))
	defer srv.Close()

	gsvc, err := gmail.NewService(context.Background(),
		option.WithHTTPClient(srv.Client()),
		option.WithEndpoint(srv.URL))
	if err != nil {
		t.Fatalf("gmail.NewService: %v", err)
	}
	svc := &Services{Gmail: gsvc, impersonate: "admin@cfmakers.com"}

	if err := svc.SendWelcome(context.Background(), "jane@personal.com", "jsmith", "TempPass1!"); err != nil {
		t.Fatal(err)
	}

	// The raw message is URL-safe base64; decode it back and check content.
	decoded, err := base64.URLEncoding.DecodeString(got.Raw)
	if err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	mime := string(decoded)
	for _, want := range []string{
		"To: jane@personal.com",
		"From: admin@cfmakers.com",
		"Username: jsmith",
		"Temporary password: TempPass1!",
	} {
		if !strings.Contains(mime, want) {
			t.Errorf("welcome MIME missing %q\n---\n%s", want, mime)
		}
	}
}
