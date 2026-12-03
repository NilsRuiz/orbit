package main

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tls-ca then tls-hub: the hub's certificate and key are written with mode 0600 and pair;
// the CA is never replaced; a private key is never printed (-out-key is required).
func TestTLSCommands(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys")
	out := t.TempDir()
	if err := run([]string{"tls-ca", "-keys", keys}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"tls-ca", "-keys", keys}); err == nil {
		t.Error("a second tls-ca replaced the CA")
	}
	certFile, privFile := filepath.Join(out, "hub-cert"), filepath.Join(out, "hub-private")
	if err := run([]string{"tls-hub", "-keys", keys, "-san", "10.10.0.2,orbit-hub", "-out-cert", certFile}); err == nil ||
		!strings.Contains(err.Error(), "-out-key") {
		t.Errorf("tls-hub without -out-key: %v, want refused", err)
	}
	if err := run([]string{"tls-hub", "-keys", keys, "-san", "10.10.0.2,orbit-hub", "-out-cert", certFile, "-out-key", privFile}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{certFile, privFile} {
		info, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", filepath.Base(f), info.Mode().Perm())
		}
	}
	if _, err := tls.LoadX509KeyPair(certFile, privFile); err != nil {
		t.Errorf("hub certificate and key do not pair: %v", err)
	}
}
