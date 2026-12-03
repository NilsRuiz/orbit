// Package obs serves the agent's health and metrics endpoints on its own node (#101,
// ADR-0011): /healthz for the liveness probe, /readyz for readiness, /metrics for local
// Prometheus scrapes. The hub does not scrape them: the fleet's metrics come from the
// operator.
//
// Liveness means the agent's own loops are not hung. A link outage to the hub is not
// unhealthy: a satellite out of range is normal (ADR-0002), and restarting the agent
// would not bring the link back.
package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/NilsRuiz/orbit/agent/internal/state"
)

// HangMargin is how much longer than the verify timeout a Reconcile may run before the
// agent is considered hung: applying, verifying (up to the verify timeout), rolling back
// and reporting all fit in it.
const HangMargin = 2 * time.Minute

// stalledBeats is how many heartbeat intervals the heartbeat loop may miss.
const stalledBeats = 3

// Source is what the endpoints read: the reconciler.
type Source interface {
	State() state.State
	Rollbacks() uint64
	InFlightSince() time.Time
}

// Queue is the status outbox, for its length.
type Queue interface{ Len() int }

// Server holds the agent's liveness signals and serves the endpoints.
type Server struct {
	Source Source
	// Outbox, if set, exports the statuses waiting for the hub.
	Outbox         Queue
	HeartbeatEvery time.Duration
	VerifyTimeout  time.Duration
	// Now is the clock; time.Now by default.
	Now func() time.Time

	readySince atomic.Int64 // UnixNano when start-up finished, 0 before
	lastBeat   atomic.Int64 // UnixNano of the heartbeat loop's last tick
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SetReady marks local start-up as finished: state loaded, interrupted transition resumed,
// running version re-asserted. Nothing that needs the hub link.
func (s *Server) SetReady() { s.readySince.Store(s.now().UnixNano()) }

// Beat records a tick of the heartbeat loop, whether the heartbeat was sent or not: the
// loop is alive even when the link is down.
func (s *Server) Beat() { s.lastBeat.Store(s.now().UnixNano()) }

// Live returns nil if the agent's loops are alive, or why they are not.
func (s *Server) Live() error {
	now := s.now()
	if since := s.Source.InFlightSince(); !since.IsZero() {
		if d := now.Sub(since); d > s.VerifyTimeout+HangMargin {
			return fmt.Errorf("reconcile running for %s, longer than the verify timeout %s + %s",
				d.Round(time.Second), s.VerifyTimeout, HangMargin)
		}
	}
	ready := s.readySince.Load()
	if ready == 0 {
		return nil // starting: only a hung Reconcile or Resume above is unhealthy
	}
	last := max(s.lastBeat.Load(), ready)
	if d := now.Sub(time.Unix(0, last)); d > stalledBeats*s.HeartbeatEvery {
		return fmt.Errorf("heartbeat loop stalled for %s (interval %s)", d.Round(time.Second), s.HeartbeatEvery)
	}
	return nil
}

// Ready returns nil once start-up is finished.
func (s *Server) Ready() error {
	if s.readySince.Load() == 0 {
		return errors.New("starting")
	}
	return nil
}

// Handler serves /healthz, /readyz and /metrics.
func (s *Server) Handler() http.Handler {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		&collector{src: s.Source, outbox: s.Outbox})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", check(s.Live))
	mux.HandleFunc("GET /readyz", check(s.Ready))
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return mux
}

func check(f func() error) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := f(); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintln(w, err)
			return
		}
		_, _ = fmt.Fprintln(w, "ok")
	}
}

// Run serves the endpoints on addr until ctx is done.
func (s *Server) Run(ctx context.Context, addr string, log *slog.Logger) error {
	srv := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("health and metrics endpoints", "addr", addr)
	select {
	case err := <-errc:
		return fmt.Errorf("health and metrics endpoints: %w", err)
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("health and metrics endpoints: %w", err)
		}
		return nil
	}
}

var (
	phaseDesc = prometheus.NewDesc("orbit_agent_phase",
		"1 for the agent's current phase, 0 for the others.", []string{"phase"}, nil)
	rollbacksDesc = prometheus.NewDesc("orbit_agent_rollbacks_total",
		"Rollbacks made by this agent process (dead man's switch, failed apply, interrupted transition).", nil, nil)
	versionDesc = prometheus.NewDesc("orbit_agent_version_info",
		"Always 1: the running version, and the version being applied (empty when idle).", []string{"current", "target"}, nil)
	outboxDesc = prometheus.NewDesc("orbit_agent_status_outbox",
		"Status events waiting for the hub's acknowledgement (ADR-0015): above 0 while the link is down or slow.", nil, nil)
)

var phases = []state.Phase{state.PhaseIdle, state.PhaseApplying, state.PhaseVerifying, state.PhaseRolledBack}

// collector reads the reconciler at scrape time.
type collector struct {
	src    Source
	outbox Queue
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- phaseDesc
	ch <- rollbacksDesc
	ch <- versionDesc
	if c.outbox != nil {
		ch <- outboxDesc
	}
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	st := c.src.State()
	for _, p := range phases {
		v := 0.0
		if st.Phase == p {
			v = 1
		}
		ch <- prometheus.MustNewConstMetric(phaseDesc, prometheus.GaugeValue, v, string(p))
	}
	ch <- prometheus.MustNewConstMetric(rollbacksDesc, prometheus.CounterValue, float64(c.src.Rollbacks()))
	ch <- prometheus.MustNewConstMetric(versionDesc, prometheus.GaugeValue, 1, st.Current, st.Pending)
	if c.outbox != nil {
		ch <- prometheus.MustNewConstMetric(outboxDesc, prometheus.GaugeValue, float64(c.outbox.Len()))
	}
}
