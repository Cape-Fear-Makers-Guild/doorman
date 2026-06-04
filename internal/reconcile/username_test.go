// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"testing"
)

func TestPickUsername(t *testing.T) {
	ctx := context.Background()

	t.Run("no collision", func(t *testing.T) {
		got, err := PickUsername(ctx, "Jane", "Smith", "cfmakers.com",
			func(context.Context, string) (bool, error) { return false, nil })
		if err != nil {
			t.Fatal(err)
		}
		if got != "jsmith@cfmakers.com" {
			t.Errorf("got %q, want jsmith@cfmakers.com", got)
		}
	})

	t.Run("strips non-alphanumeric and lowercases", func(t *testing.T) {
		got, _ := PickUsername(ctx, "Mary-Jane", "O'Brien", "cfmakers.com",
			func(context.Context, string) (bool, error) { return false, nil })
		if got != "mobrien@cfmakers.com" {
			t.Errorf("got %q, want mobrien@cfmakers.com", got)
		}
	})

	t.Run("increments on collision", func(t *testing.T) {
		taken := map[string]bool{
			"jsmith@cfmakers.com":  true,
			"jsmith2@cfmakers.com": true,
		}
		got, _ := PickUsername(ctx, "John", "Smith", "cfmakers.com",
			func(_ context.Context, email string) (bool, error) { return taken[email], nil })
		if got != "jsmith3@cfmakers.com" {
			t.Errorf("got %q, want jsmith3@cfmakers.com", got)
		}
	})
}
