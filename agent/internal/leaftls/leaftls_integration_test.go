package leaftls

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// hubWithTLS runs a hub whose leaf port requires TLS with a certificate issued by ca for
// 127.0.0.1, as the hubs' configuration does (gitops/platform/nats-hub,
// hack/compose/nats/hub.conf).
func hubWithTLS(t *testing.T, ca CA) (*server.Server, int) {
	t.Helper()
	certPEM, keyPEM, err := ca.IssueHub([]string{"127.0.0.1"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	hub := runServer(t, &server.Options{
		LeafNode: server.LeafNodeOpts{
			Host: "127.0.0.1", Port: port,
			TLSConfig:  &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12},
			TLSTimeout: 2,
		},
	})
	return hub, port
}

// leaf runs a leaf node dialling the hub's leaf port; trust nil means no TLS.
func leaf(t *testing.T, port int, trust *x509.Certificate) {
	t.Helper()
	u, err := url.Parse("nats-leaf://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	remote := &server.RemoteLeafOpts{URLs: []*url.URL{u}}
	if trust != nil {
		roots := x509.NewCertPool()
		roots.AddCert(trust)
		remote.TLS = true
		remote.TLSConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		remote.TLSTimeout = 2
	}
	runServer(t, &server.Options{LeafNode: server.LeafNodeOpts{Remotes: []*server.RemoteLeafOpts{remote}, ReconnectInterval: 200 * time.Millisecond}})
}

// The hub's leaf port accepts a satellite that trusts the leaf CA, and refuses one that
// trusts another CA or does not speak TLS (ADR-0016).
func TestLeafPortRequiresTLSFromTheLeafCA(t *testing.T) {
	ca, err := NewCA(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewCA(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		trust   *x509.Certificate
		connect bool
	}{
		{"trusts the leaf CA", ca.Cert, true},
		{"trusts another CA", other.Cert, false},
		{"no TLS", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub, port := hubWithTLS(t, ca)
			leaf(t, port, tt.trust)
			// 3 s: many redials at 200 ms; a refused leaf never gets in.
			connected := eventually(3*time.Second, func() bool { return hub.NumLeafNodes() == 1 })
			if connected != tt.connect {
				t.Errorf("leaf connected = %v, want %v", connected, tt.connect)
			}
		})
	}
}

func runServer(t *testing.T, opts *server.Options) *server.Server {
	t.Helper()
	opts.Host, opts.Port, opts.NoLog, opts.NoSigs = "127.0.0.1", -1, true, true
	s, err := server.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go s.Start()
	if !s.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server not ready")
	}
	t.Cleanup(s.Shutdown)
	return s
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func eventually(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}
