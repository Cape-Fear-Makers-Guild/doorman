// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package unifi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// consoleServer is a TLS server standing in for the console. httptest's
// certificate, like the console's, doesn't verify against the system roots.
func consoleServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"code": "SUCCESS", "data": map[string]any{"id": "p1", "name": "Base"}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// otherCert is a freshly generated self-signed certificate: one the console
// doesn't present. (Every httptest server shares one built-in certificate, so a
// second server wouldn't do.)
func otherCert(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "unifi.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// writePEM writes the given DER certificates to one PEM file.
func writePEM(t *testing.T, certs ...[]byte) string {
	t.Helper()
	var b strings.Builder
	for _, der := range certs {
		pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	path := filepath.Join(t.TempDir(), "console.pem")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func call(t *testing.T, srv *httptest.Server, o TLSOptions) error {
	t.Helper()
	cfg, err := o.Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	_, err = New(srv.URL, "tok", cfg).GetAccessPolicy(context.Background(), "p1")
	return err
}

func TestPinnedCertAccepted(t *testing.T) {
	srv := consoleServer(t)
	if err := call(t, srv, TLSOptions{PinCertPath: writePEM(t, srv.Certificate().Raw)}); err != nil {
		t.Fatalf("pinned console rejected: %v", err)
	}
}

func TestPinnedCertWrongFailsClosed(t *testing.T) {
	srv := consoleServer(t)
	err := call(t, srv, TLSOptions{PinCertPath: writePEM(t, otherCert(t))})
	if err == nil {
		t.Fatal("a console presenting a different certificate was accepted")
	}
	want := Fingerprint(srv.Certificate().Raw)
	if !strings.Contains(err.Error(), "does not match the pinned certificate") || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v; want a pin mismatch naming %s", err, want)
	}
}

func TestPinnedCertAnyOfSeveral(t *testing.T) {
	srv := consoleServer(t)
	if err := call(t, srv, TLSOptions{PinCertPath: writePEM(t, otherCert(t), srv.Certificate().Raw)}); err != nil {
		t.Fatalf("console matching the second pinned certificate rejected: %v", err)
	}
}

func TestDefaultVerificationRejectsConsole(t *testing.T) {
	if err := call(t, consoleServer(t), TLSOptions{}); err == nil {
		t.Fatal("ordinary verification accepted an untrusted certificate")
	}
}

func TestInsecureSkipVerifyAcceptsAnything(t *testing.T) {
	if err := call(t, consoleServer(t), TLSOptions{InsecureSkipVerify: true}); err != nil {
		t.Fatalf("skip-verify rejected the console: %v", err)
	}
}

func TestConfigErrors(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "not.pem")
	os.WriteFile(notPEM, []byte("hello"), 0o600)
	for name, o := range map[string]TLSOptions{
		"missing file": {PinCertPath: filepath.Join(dir, "nope.pem")},
		"no PEM":       {PinCertPath: notPEM},
		"both":         {PinCertPath: notPEM, InsecureSkipVerify: true},
	} {
		if _, err := o.Config(); err == nil {
			t.Errorf("%s: Config succeeded; want an error", name)
		}
	}
}

func TestTLSOptionsFromEnv(t *testing.T) {
	clear := func() {
		for _, k := range []string{"UNIFI_TLS_INSECURE", "UNIFI_TLS_PIN_CERT_PATH", "UNIFI_TLS_INSECURE_SKIP_VERIFY"} {
			t.Setenv(k, "")
		}
	}

	clear()
	t.Setenv("UNIFI_TLS_PIN_CERT_PATH", "/x.pem")
	if o, p := TLSOptionsFromEnv(); len(p) != 0 || o.PinCertPath != "/x.pem" {
		t.Errorf("pin: got %+v, %v", o, p)
	}

	clear()
	t.Setenv("UNIFI_TLS_INSECURE", "true")
	if _, p := TLSOptionsFromEnv(); !slices.Contains(p, LegacyInsecureProblem()) {
		t.Errorf("legacy UNIFI_TLS_INSECURE not refused: %v", p)
	}

	clear()
	t.Setenv("UNIFI_TLS_PIN_CERT_PATH", "/x.pem")
	t.Setenv("UNIFI_TLS_INSECURE_SKIP_VERIFY", "true")
	if _, p := TLSOptionsFromEnv(); len(p) != 1 || !strings.Contains(p[0], "mutually exclusive") {
		t.Errorf("pin + skip-verify: got %v", p)
	}

	clear()
	t.Setenv("UNIFI_TLS_INSECURE_SKIP_VERIFY", "yes please")
	if _, p := TLSOptionsFromEnv(); len(p) != 1 || !strings.Contains(p[0], "want true/false") {
		t.Errorf("bad bool: got %v", p)
	}
}

func TestFingerprintFormat(t *testing.T) {
	fp := Fingerprint([]byte("x"))
	if len(fp) != 95 || strings.Count(fp, ":") != 31 || fp != strings.ToUpper(fp) {
		t.Errorf("Fingerprint = %q; want openssl's AA:BB:… form", fp)
	}
}
