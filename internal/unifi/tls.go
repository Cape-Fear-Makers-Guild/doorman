// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package unifi

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// TLSOptions selects how the client checks the console's certificate. The
// zero value uses ordinary verification against the system roots.
//
// A UniFi Access console serves a certificate signed by a private
// "UniFi-Access-CA" that it doesn't send, with no subject alternative names, so
// ordinary verification can never pass, not even with that CA in RootCAs (Go
// matches hostnames only against SANs). PinCertPath is the fix: the console's
// own certificate, accepted only when the console presents exactly it.
type TLSOptions struct {
	// PinCertPath is a PEM file holding the certificate the console must present.
	// It may hold several, any of which is accepted (to roll over to a new one).
	PinCertPath string
	// InsecureSkipVerify turns off certificate checking entirely, so anyone on
	// the network path can read the bearer token. For lab consoles only.
	InsecureSkipVerify bool
}

// legacyInsecureEnv is the boolean that used to turn verification off. It is
// rejected if set, so a leftover value can't quietly mean anything.
const legacyInsecureEnv = "UNIFI_TLS_INSECURE"

// TLSOptionsFromEnv reads UNIFI_TLS_PIN_CERT_PATH and
// UNIFI_TLS_INSECURE_SKIP_VERIFY and returns every problem with them, rather
// than stopping at the first.
func TLSOptionsFromEnv() (TLSOptions, []string) {
	var o TLSOptions
	var problems []string
	o.PinCertPath = os.Getenv("UNIFI_TLS_PIN_CERT_PATH")
	const skipName = "UNIFI_TLS_INSECURE_SKIP_VERIFY"
	if v := os.Getenv(skipName); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			problems = append(problems, fmt.Sprintf("invalid %s %q: want true/false", skipName, v))
		}
		o.InsecureSkipVerify = b
	}
	if os.Getenv(legacyInsecureEnv) != "" {
		problems = append(problems, LegacyInsecureProblem())
	}
	if o.PinCertPath != "" && o.InsecureSkipVerify {
		problems = append(problems, "UNIFI_TLS_PIN_CERT_PATH and "+skipName+" are mutually exclusive")
	}
	return o, problems
}

// LegacyInsecureProblem is the startup error for a set UNIFI_TLS_INSECURE.
func LegacyInsecureProblem() string {
	return legacyInsecureEnv + " was removed: pin the console's certificate with UNIFI_TLS_PIN_CERT_PATH " +
		"(see README \"Pinning the UniFi console certificate\"), or for a lab console set UNIFI_TLS_INSECURE_SKIP_VERIFY=true"
}

// Config builds the tls.Config the client dials with. It reads and parses the
// pinned certificate, so a missing or malformed file fails here, at startup,
// rather than on the first request.
func (o TLSOptions) Config() (*tls.Config, error) {
	switch {
	case o.PinCertPath != "" && o.InsecureSkipVerify:
		return nil, errors.New("unifi: a pinned certificate and InsecureSkipVerify are mutually exclusive")
	case o.InsecureSkipVerify:
		return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}, nil //nolint:gosec // explicit lab-only opt-in
	case o.PinCertPath == "":
		return &tls.Config{MinVersion: tls.VersionTLS12}, nil
	}
	pemBytes, err := os.ReadFile(o.PinCertPath)
	if err != nil {
		return nil, fmt.Errorf("unifi: read pinned certificate: %w", err)
	}
	pins, err := parsePins(pemBytes)
	if err != nil {
		return nil, fmt.Errorf("unifi: %s: %w", o.PinCertPath, err)
	}
	return pinnedConfig(pins, o.PinCertPath), nil
}

// parsePins returns the DER bytes of every CERTIFICATE block in pemBytes.
func parsePins(pemBytes []byte) ([][]byte, error) {
	var pins [][]byte
	for rest := pemBytes; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, fmt.Errorf("parse certificate: %w", err)
		}
		pins = append(pins, block.Bytes)
	}
	if len(pins) == 0 {
		return nil, errors.New("no PEM CERTIFICATE block found")
	}
	return pins, nil
}

// pinnedConfig accepts a connection only when the server's leaf certificate is
// byte-for-byte one of pins. Go's own chain and hostname checks are off, as
// they can't pass for a UniFi console (see TLSOptions); the pin replaces them,
// and is stricter: it trusts one certificate, not whatever a CA signs.
func pinnedConfig(pins [][]byte, source string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // VerifyConnection checks the pin instead
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("unifi: console presented no certificate")
			}
			leaf := cs.PeerCertificates[0].Raw
			for _, p := range pins {
				if bytes.Equal(leaf, p) {
					return nil
				}
			}
			return fmt.Errorf("unifi: console certificate (sha256 %s) does not match the pinned certificate in %s",
				Fingerprint(leaf), source)
		},
	}
}

// Fingerprint is a certificate's SHA-256 in the colon-separated hex form
// openssl prints, for comparing against `openssl x509 -fingerprint -sha256`.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	var b strings.Builder
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}
