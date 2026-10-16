// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/unifi"
)

type fakeWriter struct {
	calls       []string
	registerErr map[string]error // by email
}

func (f *fakeWriter) RegisterUser(_ context.Context, u unifi.NewUser) (string, error) {
	f.calls = append(f.calls, "register "+u.Email)
	if err := f.registerErr[u.Email]; err != nil {
		return "", err
	}
	return "id-" + u.Email, nil
}

func (f *fakeWriter) AssignPolicy(_ context.Context, id, policy string) error {
	f.calls = append(f.calls, "policy "+id+" "+policy)
	return nil
}

func (f *fakeWriter) AssignPIN(_ context.Context, id, _ string) error {
	f.calls = append(f.calls, "pin "+id)
	return nil
}

func TestApplyContinuesPastFailures(t *testing.T) {
	plan := []Action{
		{Row: Row{Email: "bad@x", FirstName: "B", LastName: "Ad"}, Register: true, Policy: true},
		{Row: Row{Email: "new@x", FirstName: "N", LastName: "Ew", PIN: "1234"}, Register: true, Policy: true, PIN: true},
		{Row: Row{Email: "old@x"}, UserID: "u9", Policy: true},
		{Row: Row{Email: "done@x"}, UserID: "u8"},
		{Row: Row{Email: "amb@x"}, Skip: "ambiguous"},
	}
	w := &fakeWriter{registerErr: map[string]error{"bad@x": errors.New("boom")}}
	var out bytes.Buffer
	failed := apply(context.Background(), w, plan, "base", &out)

	if failed != 1 {
		t.Errorf("failed = %d, want 1", failed)
	}
	want := []string{
		"register bad@x",
		"register new@x", "policy id-new@x base", "pin id-new@x",
		"policy u9 base",
	}
	if strings.Join(w.calls, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %q\nwant  %q", w.calls, want)
	}
	if strings.Contains(out.String(), "1234") {
		t.Error("PIN printed in output")
	}
}
