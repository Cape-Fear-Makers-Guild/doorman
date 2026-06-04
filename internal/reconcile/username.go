// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"strings"
)

// ExistsFunc reports whether a fully-qualified email already exists in the
// directory. PickUsername uses it to resolve collisions.
type ExistsFunc func(ctx context.Context, email string) (bool, error)

// PickUsername builds a first-initial + last-name address (e.g. "jsmith"),
// stripped to [a-z0-9], and appends an incrementing suffix until it finds a free
// address in the domain. The final address is persisted by the caller and never
// recomputed from the name later (names can change).
func PickUsername(ctx context.Context, first, last, domain string, exists ExistsFunc) (string, error) {
	base := sanitize(initial(first) + last)
	if base == "" {
		return "", fmt.Errorf("cannot derive username from first=%q last=%q", first, last)
	}

	candidate := base
	for i := 2; ; i++ {
		email := candidate + "@" + domain
		taken, err := exists(ctx, email)
		if err != nil {
			return "", fmt.Errorf("collision check for %s: %w", email, err)
		}
		if !taken {
			return email, nil
		}
		candidate = fmt.Sprintf("%s%d", base, i)
	}
}

func initial(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}

// sanitize lowercases and keeps only [a-z0-9].
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}
