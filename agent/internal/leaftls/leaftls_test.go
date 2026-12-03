package leaftls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func newCA(t *testing.T) CA {
	t.Helper()
	ca, err := NewCA(now)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func parse(t *testing.T, certPEM []byte) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode(certPEM)
	if b == nil {
		t.Fatal("not PEM")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// verify checks cert as a satellite does: chained to the CA, for the address it dialled.
func verify(cert *x509.Certificate, ca CA, dialled string, at time.Time) error {
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	_, err := cert.Verify(x509.VerifyOptions{
		Roots: roots, DNSName: dialled, CurrentTime: at,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	return err
}

// The hub's certificate verifies for each address it was issued for, chained to its CA,
// as a server only; not for another address, not past its validity, not under another CA.
func TestHubCertificateVerifies(t *testing.T) {
	ca := newCA(t)
	certPEM, keyPEM, err := ca.IssueHub([]string{"10.10.0.2", "34.76.1.2", "orbit-hub"}, now)
	if err != nil {
		t.Fatal(err)
	}
	cert := parse(t, certPEM)
	for _, addr := range []string{"10.10.0.2", "34.76.1.2", "orbit-hub"} {
		if err := verify(cert, ca, addr, now.Add(time.Hour)); err != nil {
			t.Errorf("dialled %s: %v", addr, err)
		}
	}
	if err := verify(cert, ca, "10.10.0.3", now); err == nil {
		t.Error("verified for an address it was not issued for")
	}
	if err := verify(cert, ca, "10.10.0.2", now.Add(HubValidity+time.Hour)); err == nil {
		t.Error("verified after its validity")
	}
	if err := verify(cert, newCA(t), "10.10.0.2", now); err == nil {
		t.Error("verified under another CA")
	}
	if cert.IsCA || len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("hub certificate: CA=%v, ext key usage %v, want a server certificate only", cert.IsCA, cert.ExtKeyUsage)
	}
	// The pair loads as a TLS server certificate (what NATS does with its files).
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Errorf("certificate and key do not pair: %v", err)
	}
}

func TestHubCertificateNeedsAnAddress(t *testing.T) {
	ca := newCA(t)
	if _, _, err := ca.IssueHub(nil, now); err == nil {
		t.Error("issued without any address")
	}
	if _, _, err := ca.IssueHub([]string{"10.10.0.2", " "}, now); err == nil {
		t.Error("issued with an empty address")
	}
}

// The hub's certificate never outlives its CA.
func TestHubCertificateNeverOutlivesTheCA(t *testing.T) {
	ca := newCA(t)
	late := ca.Cert.NotAfter.Add(-24 * time.Hour)
	certPEM, _, err := ca.IssueHub([]string{"10.10.0.2"}, late)
	if err != nil {
		t.Fatal(err)
	}
	if c := parse(t, certPEM); c.NotAfter.After(ca.Cert.NotAfter) {
		t.Errorf("hub certificate until %s, CA until %s", c.NotAfter, ca.Cert.NotAfter)
	}
}

// The CA saved then loaded issues certificates its saved certificate verifies; saving it
// again is refused, the key file is private.
func TestCASaveLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	ca := newCA(t)
	if err := ca.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := newCA(t).Save(dir); err == nil || !strings.Contains(err.Error(), "not replaced") {
		t.Errorf("second save: %v, want refused", err)
	}
	info, err := os.Stat(filepath.Join(dir, CAKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("CA key mode %v, want 0600", info.Mode().Perm())
	}
	loaded, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	certPEM, _, err := loaded.IssueHub([]string{"10.10.0.2"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := verify(parse(t, certPEM), ca, "10.10.0.2", now); err != nil {
		t.Errorf("certificate from the loaded CA: %v", err)
	}
}
