package obs

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/NilsRuiz/orbit/agent/internal/state"
)

type fakeSource struct {
	st        state.State
	rollbacks uint64
	inFlight  time.Time
}

func (f *fakeSource) State() state.State       { return f.st }
func (f *fakeSource) Rollbacks() uint64        { return f.rollbacks }
func (f *fakeSource) InFlightSince() time.Time { return f.inFlight }

var t0 = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func newServer(src *fakeSource, now *time.Time) *Server {
	return &Server{Source: src, HeartbeatEvery: 10 * time.Second, VerifyTimeout: 90 * time.Second,
		Now: func() time.Time { return *now }}
}

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	return rr.Code, rr.Body.String()
}

func TestLiveness(t *testing.T) {
	cases := []struct {
		name     string
		ready    bool
		lastBeat time.Duration // before now; 0: never beat
		inFlight time.Duration // running for; 0: none
		want     int
	}{
		{name: "starting", want: http.StatusOK},
		{name: "starting, Resume hung", inFlight: 90*time.Second + HangMargin + time.Second, want: http.StatusServiceUnavailable},
		{name: "running, beating", ready: true, lastBeat: 5 * time.Second, want: http.StatusOK},
		// A satellite out of range: heartbeats are not sent, but the loop still ticks.
		{name: "link down, loop alive", ready: true, lastBeat: 10 * time.Second, want: http.StatusOK},
		{name: "a normal verify", ready: true, lastBeat: time.Second, inFlight: 90 * time.Second, want: http.StatusOK},
		// Past the verify timeout but within the margin: rolling back, reporting.
		{name: "a rollback after the verify", ready: true, lastBeat: time.Second, inFlight: 90*time.Second + time.Minute, want: http.StatusOK},
		{name: "reconcile hung", ready: true, lastBeat: time.Second, inFlight: 90*time.Second + HangMargin + time.Second, want: http.StatusServiceUnavailable},
		{name: "heartbeat loop stalled", ready: true, lastBeat: 31 * time.Second, want: http.StatusServiceUnavailable},
		{name: "ready, first beat not due yet", ready: true, want: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := t0
			src := &fakeSource{}
			s := newServer(src, &now)
			if tc.ready {
				now = t0.Add(-time.Minute)
				if tc.lastBeat == 0 {
					now = t0.Add(-time.Second) // just became ready
				}
				s.SetReady()
				now = t0
			}
			if tc.lastBeat != 0 {
				now = t0.Add(-tc.lastBeat)
				s.Beat()
				now = t0
			}
			if tc.inFlight != 0 {
				src.inFlight = t0.Add(-tc.inFlight)
			}
			if code, body := get(t, s.Handler(), "/healthz"); code != tc.want {
				t.Errorf("/healthz = %d %q, want %d", code, body, tc.want)
			}
		})
	}
}

func TestReadiness(t *testing.T) {
	now := t0
	s := newServer(&fakeSource{}, &now)
	h := s.Handler()
	if code, _ := get(t, h, "/readyz"); code != http.StatusServiceUnavailable {
		t.Errorf("/readyz before start-up = %d, want 503", code)
	}
	s.SetReady()
	if code, _ := get(t, h, "/readyz"); code != http.StatusOK {
		t.Errorf("/readyz after start-up = %d, want 200", code)
	}
}

func TestMetrics(t *testing.T) {
	src := &fakeSource{st: state.State{Current: "1.0.0", Pending: "1.1.0", Phase: state.PhaseVerifying}, rollbacks: 2}
	want := `
# HELP orbit_agent_phase 1 for the agent's current phase, 0 for the others.
# TYPE orbit_agent_phase gauge
orbit_agent_phase{phase="applying"} 0
orbit_agent_phase{phase="idle"} 0
orbit_agent_phase{phase="rolled-back"} 0
orbit_agent_phase{phase="verifying"} 1
# HELP orbit_agent_rollbacks_total Rollbacks made by this agent process (dead man's switch, failed apply, interrupted transition).
# TYPE orbit_agent_rollbacks_total counter
orbit_agent_rollbacks_total 2
# HELP orbit_agent_version_info Always 1: the running version, and the version being applied (empty when idle).
# TYPE orbit_agent_version_info gauge
orbit_agent_version_info{current="1.0.0",target="1.1.0"} 1
`
	if err := testutil.CollectAndCompare(&collector{src: src}, strings.NewReader(want)); err != nil {
		t.Error(err)
	}

	// Served on /metrics, with the Go runtime's metrics.
	now := t0
	code, body := get(t, newServer(src, &now).Handler(), "/metrics")
	if code != http.StatusOK || !strings.Contains(body, `orbit_agent_phase{phase="verifying"} 1`) ||
		!strings.Contains(body, "go_goroutines") {
		t.Errorf("/metrics = %d, body without the agent's or Go's metrics:\n%s", code, body)
	}
}

func TestRunServesUntilCancelled(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	s := &Server{Source: &fakeSource{}, HeartbeatEvery: time.Second, VerifyTimeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, addr, slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("/healthz = %d, want 200", resp.StatusCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server not up: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil after cancel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
