// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package onboarding

import (
	"strings"
	"testing"
)

// classes mirrors the character sets used by GenerateRandomPassword so the tests
// can assert the Workspace complexity guarantee (one of each) independently.
var classes = map[string]string{
	"lower":   lower,
	"upper":   upper,
	"digits":  digits,
	"symbols": symbols,
}

func TestGenerateRandomPassword_LengthAndComplexity(t *testing.T) {
	all := lower + upper + digits + symbols

	// Run many times: the shuffle and fill are random, so a single pass could
	// pass by luck. Every generated password must satisfy every invariant.
	for i := 0; i < 2000; i++ {
		pw := GenerateRandomPassword()

		if len(pw) != PasswordLength {
			t.Fatalf("length = %d, want %d (pw=%q)", len(pw), PasswordLength, pw)
		}

		for _, r := range pw {
			if !strings.ContainsRune(all, r) {
				t.Fatalf("password %q contains disallowed character %q", pw, r)
			}
		}

		for name, set := range classes {
			if !strings.ContainsAny(pw, set) {
				t.Fatalf("password %q has no %s character", pw, name)
			}
		}
	}
}

func TestGenerateRandomPassword_AvoidsAmbiguousChars(t *testing.T) {
	// The class constants deliberately drop visually ambiguous glyphs; guard that
	// property so a future edit to the sets can't silently reintroduce them.
	const ambiguous = "0O1lI"
	for i := 0; i < 2000; i++ {
		if pw := GenerateRandomPassword(); strings.ContainsAny(pw, ambiguous) {
			t.Fatalf("password %q contains an ambiguous character from %q", pw, ambiguous)
		}
	}
}

func TestGenerateRandomPassword_IsRandom(t *testing.T) {
	// Two consecutive passwords colliding would mean the CSPRNG isn't being used;
	// across a batch, all values should be distinct.
	const n = 500
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		pw := GenerateRandomPassword()
		if _, dup := seen[pw]; dup {
			t.Fatalf("duplicate password generated: %q", pw)
		}
		seen[pw] = struct{}{}
	}
}

func TestRandIndex_InBounds(t *testing.T) {
	for n := 1; n <= 64; n++ {
		for i := 0; i < 100; i++ {
			if got := randIndex(n); got < 0 || got >= n {
				t.Fatalf("randIndex(%d) = %d, out of [0,%d)", n, got, n)
			}
		}
	}
}

func TestShuffle_PreservesMultiset(t *testing.T) {
	// Shuffling must be a permutation: same characters, same counts, only reordered.
	orig := []byte("abcdefghijklmnopqrstuvwx")
	b := make([]byte, len(orig))
	copy(b, orig)
	shuffle(b)

	if len(b) != len(orig) {
		t.Fatalf("length changed: %d != %d", len(b), len(orig))
	}
	count := func(s []byte) map[byte]int {
		m := make(map[byte]int)
		for _, c := range s {
			m[c]++
		}
		return m
	}
	before, after := count(orig), count(b)
	for c, n := range before {
		if after[c] != n {
			t.Fatalf("byte %q count changed: %d -> %d", c, n, after[c])
		}
	}
}
