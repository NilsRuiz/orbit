// Package leaftls issues the certificates of the hub's leaf port (ADR-0016): an offline CA,
// kept with the NATS operator keys (ADR-0010), and the hub's server certificate it signs.
// Satellites trust the CA's certificate, which is public. No I/O but the CA's files.
package leaftls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Validity of the certificates. The hub's is renewed with `orbit-creds tls-hub`.
const (
	CAValidity  = 5 * 365 * 24 * time.Hour
	HubValidity = 365 * 24 * time.Hour
	// clockSkew backdates NotBefore: a satellite whose clock is a little behind still
	// accepts a certificate issued just now.
	clockSkew = 5 * time.Minute
)

// Files of the CA in the keys directory.
const (
	CACertFile = "leaf-ca.crt"
	CAKeyFile  = "leaf-ca.key"
)

// CA is the leaf CA: its certificate (public) and its private key (offline).
type CA struct {
	Cert *x509.Certificate
	Key  *ecdsa.PrivateKey
}

// NewCA creates a self-signed CA, valid from now.
func NewCA(now time.Time) (CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CA{}, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return CA{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Orbit leaf CA", Organization: []string{"Orbit"}},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(CAValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true, // signs the hub's certificate, no intermediate
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return CA{}, fmt.Errorf("create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return CA{}, err
	}
	return CA{Cert: cert, Key: key}, nil
}

// IssueHub returns the hub's server certificate and private key, PEM-encoded, for sans:
// IP addresses or DNS names, as the satellites dial the hub (e.g. its internal and public
// leaf addresses). A satellite checks the address it dialled against them.
func (ca CA) IssueHub(sans []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	if len(sans) == 0 {
		return nil, nil, errors.New("no subject alternative name: a satellite could not verify the hub")
	}
	var ips []net.IP
	var dns []string
	for _, s := range sans {
		s = strings.TrimSpace(s)
		switch ip := net.ParseIP(s); {
		case ip != nil:
			ips = append(ips, ip)
		case s != "":
			dns = append(dns, s)
		default:
			return nil, nil, errors.New("empty subject alternative name")
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate hub key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}
	notAfter := now.Add(HubValidity)
	if notAfter.After(ca.Cert.NotAfter) {
		notAfter = ca.Cert.NotAfter // never outlive the CA
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "orbit-hub", Organization: []string{"Orbit"}},
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  ips,
		DNSNames:     dns,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("create hub certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

// CertPEM is the CA's certificate, PEM-encoded: public, given to every satellite.
func (ca CA) CertPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})
}

// Save writes the CA into dir. An existing CA is never replaced: every satellite trusts it.
func (ca CA) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(ca.Key)
	if err != nil {
		return err
	}
	files := []struct {
		name string
		data []byte
	}{
		{CAKeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})},
		{CACertFile, ca.CertPEM()},
	}
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists: the leaf CA is not replaced (every satellite trusts it)", path)
		}
	}
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the administrator's own -keys directory
		if err != nil {
			return fmt.Errorf("create %s: %w", path, err)
		}
		_, werr := out.Write(f.data)
		cerr := out.Close()
		if err := errors.Join(werr, cerr); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	return nil
}

// LoadCA reads the CA saved in dir.
func LoadCA(dir string) (CA, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, CACertFile)) //nolint:gosec // the administrator's own -keys directory
	if err != nil {
		return CA{}, fmt.Errorf("read %s (run orbit-creds tls-ca first?): %w", CACertFile, err)
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, CAKeyFile)) //nolint:gosec // the administrator's own -keys directory
	if err != nil {
		return CA{}, fmt.Errorf("read %s: %w", CAKeyFile, err)
	}
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return CA{}, errors.New("leaf CA files are not PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return CA{}, fmt.Errorf("parse %s: %w", CACertFile, err)
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return CA{}, fmt.Errorf("parse %s: %w", CAKeyFile, err)
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return CA{}, fmt.Errorf("%s is not an ECDSA key", CAKeyFile)
	}
	return CA{Cert: cert, Key: key}, nil
}

func newSerial() (*big.Int, error) {
	s, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("serial number: %w", err)
	}
	return s, nil
}
