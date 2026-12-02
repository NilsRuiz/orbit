// Package metrics exports the fleet's metrics, derived on the hub from what agents report
// (ADR-0011). Counters and the delivery histogram are fed by the ingester and the Rollout
// controller; per-object gauges are read from the cache at scrape time (FleetCollector).
//
// They are the SLIs of the SLOs: an update never leaves a node broken
// (orbit_node_updates_total), reachable nodes get their desired state quickly
// (orbit_desired_delivery_seconds), the hub processes status messages
// (orbit_status_messages_total).
package metrics

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Results of orbit_status_messages_total.
const (
	// StatusOK: applied, or dropped on purpose (replay, unknown node).
	StatusOK = "ok"
	// StatusInvalid: rejected for good (no metadata, bad JSON, wrong node).
	StatusInvalid = "invalid"
	// StatusRetry: could not be applied now, redelivered later.
	StatusRetry = "retry"
)

// Outcomes of orbit_node_updates_total: how a node's update for one rollout run ended.
const (
	// UpdateSucceeded: the node runs the target version.
	UpdateSucceeded = "succeeded"
	// UpdateRolledBack: the version was unhealthy and the node went back to the previous
	// one by itself. Healthy for the "never brick" SLO: that is the safety net working.
	UpdateRolledBack = "rolled_back"
	// UpdateStuck: the node acknowledged the run but neither converged nor rolled back
	// within the health gate's timeout. The "never brick" SLO's bad event.
	UpdateStuck = "stuck"
)

// Metrics holds the operator's counters and the bookkeeping that counts each node's
// outcome once per rollout run. A nil *Metrics is valid and records nothing.
type Metrics struct {
	StatusMessages  *prometheus.CounterVec
	NodeUpdates     *prometheus.CounterVec
	DesiredDelivery prometheus.Histogram

	mu   sync.Mutex
	runs map[string]*run // by Rollout name: only its current run is kept
}

// run tracks one rollout run: which nodes were already counted.
type run struct {
	id string
	// priming: this run started before this process (operator restart or new leader).
	// Outcomes and acknowledgements seen during its first evaluation are marked as seen
	// without being counted: they may have been counted by the previous process. Outcomes
	// reached while no operator ran are lost, never counted twice.
	priming   bool
	outcome   map[string]bool
	delivered map[string]bool
}

// New returns the metrics, every label value initialised at zero so that rates and
// alerts see the series before the first event.
func New() *Metrics {
	m := &Metrics{
		StatusMessages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "orbit_status_messages_total",
			Help: "Agent status messages handled by the hub, by result (ok, invalid, retry).",
		}, []string{"result"}),
		NodeUpdates: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "orbit_node_updates_total",
			Help: "Node updates of a rollout run, by outcome (succeeded, rolled_back, stuck).",
		}, []string{"result"}),
		DesiredDelivery: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "orbit_desired_delivery_seconds",
			Help: "From a desired state written for a reachable node to the agent acknowledging it.",
			// The delivery SLO's threshold (30 s) is a bucket boundary.
			Buckets: []float64{1, 2, 5, 10, 15, 30, 60, 120, 300, 900},
		}),
		runs: map[string]*run{},
	}
	for _, r := range []string{StatusOK, StatusInvalid, StatusRetry} {
		m.StatusMessages.WithLabelValues(r)
	}
	for _, r := range []string{UpdateSucceeded, UpdateRolledBack, UpdateStuck} {
		m.NodeUpdates.WithLabelValues(r)
	}
	return m
}

// Collectors returns what to register.
func (m *Metrics) Collectors() []prometheus.Collector {
	return []prometheus.Collector{m.StatusMessages, m.NodeUpdates, m.DesiredDelivery}
}

// StatusMessage counts one status message handled with result.
func (m *Metrics) StatusMessage(result string) {
	if m == nil {
		return
	}
	m.StatusMessages.WithLabelValues(result).Inc()
}

// BeginRun starts an evaluation of rollout's run runID. fresh: this evaluation's reconcile
// started the run, so nothing about it can have been counted before.
func (m *Metrics) BeginRun(rollout, runID string, fresh bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[rollout]; r != nil && r.id == runID {
		return
	}
	m.runs[rollout] = &run{id: runID, priming: !fresh, outcome: map[string]bool{}, delivered: map[string]bool{}}
}

// EndRun ends an evaluation: from now on, new outcomes of the run are counted.
func (m *Metrics) EndRun(rollout string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[rollout]; r != nil {
		r.priming = false
	}
}

// NodeOutcome counts node's outcome in rollout's run runID, once.
func (m *Metrics) NodeOutcome(rollout, runID, node, outcome string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[rollout]
	if r == nil || r.id != runID || r.outcome[node] {
		return
	}
	r.outcome[node] = true
	if !r.priming {
		m.NodeUpdates.WithLabelValues(outcome).Inc()
	}
}

// NodeAcknowledged records, once, how long node took to acknowledge rollout's run runID.
func (m *Metrics) NodeAcknowledged(rollout, runID, node string, after time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[rollout]
	if r == nil || r.id != runID || r.delivered[node] {
		return
	}
	r.delivered[node] = true
	if !r.priming {
		m.DesiredDelivery.Observe(max(after, 0).Seconds())
	}
}

// Forget drops what is kept about a deleted rollout.
func (m *Metrics) Forget(rollout string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.runs, rollout)
}
