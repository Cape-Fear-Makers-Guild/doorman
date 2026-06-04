// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package onboarding owns the temp-password generation used during provisioning.
// The password lives only in the provisioning call stack — it is emailed once and
// never persisted (PLAN §9).
package onboarding

import (
	"crypto/rand"
	"math/big"
)

// password character classes, chosen to satisfy Workspace complexity policy while
// avoiding visually ambiguous characters (0/O, 1/l/I).
const (
	lower   = "abcdefghijkmnpqrstuvwxyz"
	upper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	digits  = "23456789"
	symbols = "!@#$%^&*-_=+"
)

// PasswordLength is the generated temp-password length.
const PasswordLength = 24

// GenerateRandomPassword returns a cryptographically random password that includes
// at least one character from each class, then fills the remainder and shuffles.
func GenerateRandomPassword() string {
	classes := []string{lower, upper, digits, symbols}
	all := lower + upper + digits + symbols

	out := make([]byte, 0, PasswordLength)
	// guarantee one from each class
	for _, c := range classes {
		out = append(out, c[randIndex(len(c))])
	}
	for len(out) < PasswordLength {
		out = append(out, all[randIndex(len(all))])
	}
	shuffle(out)
	return string(out)
}

func randIndex(n int) int {
	i, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		// crypto/rand failure is catastrophic and not something to paper over.
		panic("onboarding: crypto/rand failed: " + err.Error())
	}
	return int(i.Int64())
}

func shuffle(b []byte) {
	for i := len(b) - 1; i > 0; i-- {
		j := randIndex(i + 1)
		b[i], b[j] = b[j], b[i]
	}
}
