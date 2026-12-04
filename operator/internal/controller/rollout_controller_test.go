package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	fleetv1alpha1 "github.com/NilsRuiz/orbit/operator/api/v1alpha1"
	"github.com/NilsRuiz/orbit/operator/internal/desired"
	"github.com/NilsRuiz/orbit/operator/internal/metrics"
	"github.com/NilsRuiz/orbit/operator/internal/rollout"
)

const (
	badVersion = "6.6.6"
	// hangVersion never converges: the agent reports applying, and keeps talking.
	hangVersion = "7.7.7"
)

// startKV runs an in-process NATS hub with the orbit-desired bucket.
func startKV(t *testing.T) jetstream.KeyValue {
	t.Helper()
	s, err := server.NewServer(&server.Options{
		Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoLog: true, NoSigs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	go s.Start()
	if !s.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server not ready")
	}
	t.Cleanup(s.Shutdown)
	nc, err := nats.Connect(s.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(context.Background(), jetstream.KeyValueConfig{Bucket: desired.Bucket, History: 5})
	if err != nil {
		t.Fatal(err)
	}
	kvServers.Store(kv, js)
	return kv
}

// simAgents plays the agents: each desired state written to the bucket moves the node's
// EdgeNode status as the real agent and ingester would. badVersion rolls back. An
// offline node ignores the bucket until it comes back, then applies the latest value. A
// node on hangVersion keeps sending heartbeats (its lastSeen moves), as a real agent does
// from a loop separate from its update. A node marked leaveAfterAck acknowledges its next
// run (verifying), then goes out of range at once, before it can report a result.
type simAgents struct {
	t             *testing.T
	ctx           context.Context
	mu            sync.Mutex
	offline       map[string]bool
	leaveAfterAck map[string]bool
	latest        map[string]desired.Value
	wg            sync.WaitGroup
}

func startSimAgents(t *testing.T, kv jetstream.KeyValue, offline ...string) *simAgents {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	sim := &simAgents{t: t, ctx: ctx, offline: map[string]bool{}, leaveAfterAck: map[string]bool{},
		latest: map[string]desired.Value{}}
	for _, n := range offline {
		sim.offline[n] = true
	}
	w, err := kv.WatchAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for e := range w.Updates() {
			if e == nil || e.Operation() != jetstream.KeyValuePut {
				continue
			}
			var v desired.Value
			if err := json.Unmarshal(e.Value(), &v); err != nil {
				continue
			}
			sim.mu.Lock()
			sim.latest[e.Key()] = v
			off := sim.offline[e.Key()]
			sim.mu.Unlock()
			if !off {
				sim.apply(e.Key(), v)
			}
		}
	})
	t.Cleanup(func() { cancel(); _ = w.Stop(); wg.Wait(); sim.wg.Wait() })
	return sim
}

// heartbeats moves node's lastSeen every 200 ms while it is in range and its latest
// desired version is still v: a hung update whose agent keeps talking.
func (s *simAgents) heartbeats(node, v string) {
	s.wg.Go(func() {
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-tick.C:
			}
			s.mu.Lock()
			still := !s.offline[node] && s.latest[node].Version == v
			s.mu.Unlock()
			if !still {
				return
			}
			_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
				en := &fleetv1alpha1.EdgeNode{}
				if err := k8s.Get(s.ctx, client.ObjectKey{Name: node}, en); err != nil {
					return err
				}
				en.Status.LastSeen = &metav1.Time{Time: time.Now()}
				return k8s.Status().Update(s.ctx, en)
			})
		}
	})
}

func (s *simAgents) apply(node string, v desired.Value) {
	s.mu.Lock()
	leave := s.leaveAfterAck[node]
	if leave {
		s.leaveAfterAck[node] = false
		s.offline[node] = true
	}
	s.mu.Unlock()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		en := &fleetv1alpha1.EdgeNode{}
		if err := k8s.Get(context.Background(), client.ObjectKey{Name: node}, en); err != nil {
			return err
		}
		en.Status.Reachability = fleetv1alpha1.Reachable
		en.Status.LastSeen = &metav1.Time{Time: time.Now()} // as the ingester writes it
		if en.Status.RolloutID != v.RolloutID {
			en.Status.RolloutIDSince = &metav1.Time{Time: time.Now()}
		}
		en.Status.RolloutID = v.RolloutID
		switch {
		case leave:
			en.Status.Phase = "verifying" // its last word before leaving range
		case v.Version == badVersion:
			en.Status.Phase = "rolled-back" // dead man's switch: current is unchanged
		case v.Version == hangVersion:
			en.Status.Phase = "applying"
		default:
			en.Status.Phase, en.Status.CurrentVersion = "idle", v.Version
		}
		return k8s.Status().Update(context.Background(), en)
	})
	if err != nil {
		s.t.Errorf("sim agent %s: %v", node, err)
	}
	if v.Version == hangVersion && !leave {
		s.heartbeats(node, v.Version)
	}
}

// online brings an offline node back in range: it reports, then applies the latest value.
func (s *simAgents) online(node string) {
	s.mu.Lock()
	s.offline[node] = false
	v, ok := s.latest[node]
	s.mu.Unlock()
	// As the ingester reports a return in range: Reachable, with a new contact period.
	en := &fleetv1alpha1.EdgeNode{}
	if err := k8s.Get(context.Background(), client.ObjectKey{Name: node}, en); err != nil {
		s.t.Fatal(err)
	}
	en.Status.Reachability = fleetv1alpha1.Reachable
	en.Status.ReachableSince = &metav1.Time{Time: time.Now()}
	if err := k8s.Status().Update(context.Background(), en); err != nil {
		s.t.Fatal(err)
	}
	if ok {
		s.apply(node, v)
	}
}

// resume ends a short link cut: the node never became Unreachable (that takes
// 2 × contactInterval), so its contact period does not restart; it just applies the
// latest desired state.
func (s *simAgents) resume(node string) {
	s.mu.Lock()
	s.offline[node] = false
	v, ok := s.latest[node]
	s.mu.Unlock()
	if ok {
		s.apply(node, v)
	}
}

// startRolloutManager runs a manager with the Rollout controller against kv.
func startRolloutManager(t *testing.T, kv jetstream.KeyValue) *events.FakeRecorder {
	t.Helper()
	return startRolloutManagerWith(t, kv, nil)
}

// startRolloutManagerWith is startRolloutManager recording into m (nil: no metrics).
func startRolloutManagerWith(t *testing.T, kv jetstream.KeyValue, m *metrics.Metrics) *events.FakeRecorder {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := fleetv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Controller:             config.Controller{SkipNameValidation: new(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := events.NewFakeRecorder(1000)
	st, err := desired.Open(context.Background(), kvJetStream(t, kv))
	if err != nil {
		t.Fatal(err)
	}
	r := &RolloutReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Recorder:  rec,
		Store:     func(context.Context) (DesiredStore, error) { return st, nil },
		Metrics:   m,
	}
	if err := r.SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := mgr.Start(ctx); err != nil {
			t.Errorf("manager: %v", err)
		}
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	return rec
}

// kvJetStream returns a JetStream context on the server behind kv.
var kvServers sync.Map // jetstream.KeyValue -> jetstream.JetStream

func kvJetStream(t *testing.T, kv jetstream.KeyValue) jetstream.JetStream {
	t.Helper()
	js, ok := kvServers.Load(kv)
	if !ok {
		t.Fatal("unknown KV: create it with startKV")
	}
	return js.(jetstream.JetStream)
}

// fleetWithNodes creates a Fleet and n EdgeNodes on version 1.0.0, idle and reachable
// unless listed in unreachable. Names are unique to the test.
func fleetWithNodes(t *testing.T, n int, unreachable ...string) (fleet string, nodes []string) {
	t.Helper()
	key := testLabel(t)
	prefix := strings.TrimPrefix(key, "orbit.io/")
	fleet = prefix
	createFleet(t, fleet, metav1.LabelSelector{MatchLabels: map[string]string{key: "x"}})
	for i := range n {
		name := fmt.Sprintf("%s-%d", prefix, i+1)
		nodes = append(nodes, name)
		en := &fleetv1alpha1.EdgeNode{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{key: "x"}}}
		if err := k8s.Create(context.Background(), en); err != nil {
			t.Fatal(err)
		}
		reach := fleetv1alpha1.Reachable
		if slices.Contains(unreachable, name) {
			reach = fleetv1alpha1.Unreachable
		}
		en.Status = fleetv1alpha1.EdgeNodeStatus{Reachability: reach, Phase: "idle", CurrentVersion: "1.0.0",
			LastSeen: &metav1.Time{Time: time.Now()}}
		if err := k8s.Status().Update(context.Background(), en); err != nil {
			t.Fatal(err)
		}
	}
	return fleet, nodes
}

func createRollout(t *testing.T, name, fleet, target string, percents []int32, paused bool) {
	t.Helper()
	ro := &fleetv1alpha1.Rollout{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: fleetv1alpha1.RolloutSpec{
			FleetRef: fleet, TargetVersion: target, Paused: paused,
			HealthGate: fleetv1alpha1.HealthGate{Timeout: metav1.Duration{Duration: 2 * time.Second}},
		},
	}
	for _, p := range percents {
		ro.Spec.Waves = append(ro.Spec.Waves, fleetv1alpha1.Wave{Percent: p})
	}
	if err := k8s.Create(context.Background(), ro); err != nil {
		t.Fatal(err)
	}
}

func rolloutStatus(t *testing.T, name string) fleetv1alpha1.RolloutStatus {
	t.Helper()
	ro := &fleetv1alpha1.Rollout{}
	if err := k8s.Get(context.Background(), client.ObjectKey{Name: name}, ro); err != nil {
		t.Fatal(err)
	}
	return ro.Status
}

func waitRollout(t *testing.T, name, what string, cond func(fleetv1alpha1.RolloutStatus) bool) fleetv1alpha1.RolloutStatus {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		s := rolloutStatus(t, name)
		if cond(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("rollout %s: timed out waiting for %s; status %+v", name, what, s)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func desiredOf(t *testing.T, kv jetstream.KeyValue, node string) (desired.Value, bool) {
	t.Helper()
	e, err := kv.Get(context.Background(), node)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return desired.Value{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var v desired.Value
	if err := json.Unmarshal(e.Value(), &v); err != nil {
		t.Fatal(err)
	}
	return v, true
}

// recordedEvents drains the recorder: each event as "<type> <reason> <note>".
func recordedEvents(rec *events.FakeRecorder) []string {
	var out []string
	for {
		select {
		case e := <-rec.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func eventReasons(rec *events.FakeRecorder) []string {
	return reasonsOf(recordedEvents(rec))
}

func reasonsOf(evs []string) []string {
	var out []string
	for _, e := range evs {
		if f := strings.Fields(e); len(f) >= 2 {
			out = append(out, f[1])
		}
	}
	return out
}

// containsText reports whether one of the events' text contains s.
func containsText(evs []string, s string) bool {
	return slices.ContainsFunc(evs, func(e string) bool { return strings.Contains(e, s) })
}

func phaseIs(p fleetv1alpha1.RolloutPhase) func(fleetv1alpha1.RolloutStatus) bool {
	return func(s fleetv1alpha1.RolloutStatus) bool { return s.Phase == p }
}

func TestRolloutGoodVersionSucceeds(t *testing.T) {
	kv := startKV(t)
	rec := startRolloutManager(t, kv)
	startSimAgents(t, kv)
	fleet, nodes := fleetWithNodes(t, 10)
	createRollout(t, "good", fleet, "1.1.0", []int32{10, 50, 100}, false)

	s := waitRollout(t, "good", "Succeeded", phaseIs(fleetv1alpha1.RolloutSucceeded))
	if s.Updated != 10 || s.Failed != 0 || s.Pending != 0 || s.CurrentWave != 2 || s.RolloutID != "good-g1" {
		t.Errorf("status = %+v", s)
	}
	if c := meta.FindStatusCondition(s.Conditions, fleetv1alpha1.RolloutReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Ready = %+v, want True", c)
	}
	for _, n := range nodes {
		if v, _ := desiredOf(t, kv, n); v.Version != "1.1.0" || v.RolloutID != "good-g1" || v.PreviousVersion != "1.0.0" {
			t.Errorf("desired state of %s = %+v", n, v)
		}
	}
	evs := recordedEvents(rec)
	reasons := reasonsOf(evs)
	for _, want := range []string{"WaveStarted", "WavePromoted", "Succeeded"} {
		if !slices.Contains(reasons, want) {
			t.Errorf("events %v, want %s", reasons, want)
		}
	}
	// Messages count waves from 1 (status.currentWave stays an index from 0).
	for _, want := range []string{"Wave 1 of 3 started", "Wave 3 of 3 started", "Wave 1 passed the health gate",
		"Wave 2 passed the health gate"} {
		if !containsText(evs, want) {
			t.Errorf("events %v, want one with %q", evs, want)
		}
	}
	if containsText(evs, "Wave 0") {
		t.Errorf("events %v: a wave numbered 0", evs)
	}
}

func TestRolloutBadVersionHaltsAtFirstWave(t *testing.T) {
	kv := startKV(t)
	rec := startRolloutManager(t, kv)
	startSimAgents(t, kv)
	fleet, nodes := fleetWithNodes(t, 10)
	createRollout(t, "bad", fleet, badVersion, []int32{10, 50, 100}, false)

	s := waitRollout(t, "bad", "Halted", phaseIs(fleetv1alpha1.RolloutHalted))
	if s.CurrentWave != 0 || s.Failed != 1 || s.Updated != 0 {
		t.Errorf("status = %+v", s)
	}
	if c := meta.FindStatusCondition(s.Conditions, fleetv1alpha1.RolloutReady); c == nil || c.Reason != fleetv1alpha1.ReasonGateFailed {
		t.Errorf("Ready = %+v, want reason %s", c, fleetv1alpha1.ReasonGateFailed)
	}

	canary := rollout.PlanWaves(nodes, []int32{10, 50, 100}, "bad")[0][0]
	for _, n := range nodes {
		v, ok := desiredOf(t, kv, n)
		switch {
		case n == canary:
			// Reverted to the version it ran before the rollout.
			if v != (desired.Value{Version: "1.0.0", RolloutID: "bad-g1" + desired.RevertSuffix}) {
				t.Errorf("canary %s desired state = %+v, want the revert", n, v)
			}
		case ok:
			t.Errorf("node %s of a later wave was written: %+v", n, v)
		}
	}
	if reasons := eventReasons(rec); !slices.Contains(reasons, "Halted") {
		t.Errorf("events %v, want Halted", reasons)
	}
	if c := meta.FindStatusCondition(s.Conditions, fleetv1alpha1.RolloutReady); c == nil ||
		!strings.HasPrefix(c.Message, "wave 1 failed the health gate") {
		t.Errorf("Ready = %+v, want a message starting with %q", c, "wave 1 failed the health gate")
	}
}

func TestRolloutUnreachableNodeStaysPending(t *testing.T) {
	kv := startKV(t)
	startRolloutManager(t, kv)
	key := strings.TrimPrefix(testLabel(t), "orbit.io/")
	// Pick the offline node in the first wave: the plan is deterministic.
	names := make([]string, 0, 4)
	for i := range 4 {
		names = append(names, fmt.Sprintf("%s-%d", key, i+1))
	}
	offline := rollout.PlanWaves(names, []int32{50, 100}, "pending")[0][0]
	sim := startSimAgents(t, kv, offline)
	fleet, _ := fleetWithNodes(t, 4, offline)
	createRollout(t, "pending", fleet, "1.1.0", []int32{50, 100}, false)

	// The gate promotes wave 0 without the unreachable node, and the last wave does not
	// complete while it is pending, even after the gate timeout (2 s).
	waitRollout(t, "pending", "last wave waiting", func(s fleetv1alpha1.RolloutStatus) bool {
		c := meta.FindStatusCondition(s.Conditions, fleetv1alpha1.RolloutReady)
		return s.CurrentWave == 1 && c != nil && c.Reason == fleetv1alpha1.ReasonWaitingPending
	})
	time.Sleep(3 * time.Second)
	s := rolloutStatus(t, "pending")
	if s.Phase != fleetv1alpha1.RolloutProgressing || s.Pending != 1 || s.Failed != 0 || s.Updated != 3 {
		t.Errorf("status with a node out of range = %+v", s)
	}
	if v, _ := desiredOf(t, kv, offline); v.Version != "1.1.0" {
		t.Errorf("the offline node's desired state was not written: %+v", v)
	}

	sim.online(offline)
	s = waitRollout(t, "pending", "Succeeded", phaseIs(fleetv1alpha1.RolloutSucceeded))
	if s.Updated != 4 || s.Pending != 0 {
		t.Errorf("status = %+v", s)
	}
}

func TestRolloutPauseHoldsAndResumes(t *testing.T) {
	kv := startKV(t)
	rec := startRolloutManager(t, kv)
	startSimAgents(t, kv)
	fleet, nodes := fleetWithNodes(t, 3)
	createRollout(t, "paused", fleet, "1.1.0", []int32{50, 100}, true)

	waitRollout(t, "paused", "Paused", phaseIs(fleetv1alpha1.RolloutPaused))
	if evs := recordedEvents(rec); !containsText(evs, "Promotion paused at wave 1 (spec.paused)") {
		t.Errorf("events %v, want the pause at wave 1", evs)
	}
	time.Sleep(500 * time.Millisecond)
	for _, n := range nodes {
		if v, ok := desiredOf(t, kv, n); ok {
			t.Errorf("paused rollout wrote %s: %+v", n, v)
		}
	}

	ro := &fleetv1alpha1.Rollout{}
	if err := k8s.Get(context.Background(), client.ObjectKey{Name: "paused"}, ro); err != nil {
		t.Fatal(err)
	}
	ro.Spec.Paused = false
	if err := k8s.Update(context.Background(), ro); err != nil {
		t.Fatal(err)
	}
	// Unpausing changes the generation, not the run: same rollout id.
	s := waitRollout(t, "paused", "Succeeded", phaseIs(fleetv1alpha1.RolloutSucceeded))
	if s.RolloutID != "paused-g1" || s.Updated != 3 {
		t.Errorf("status = %+v", s)
	}
}

func TestRolloutNewTargetStartsANewRun(t *testing.T) {
	kv := startKV(t)
	startRolloutManager(t, kv)
	startSimAgents(t, kv)
	fleet, nodes := fleetWithNodes(t, 3)
	createRollout(t, "release", fleet, "1.1.0", []int32{100}, false)
	waitRollout(t, "release", "first run Succeeded", phaseIs(fleetv1alpha1.RolloutSucceeded))

	ro := &fleetv1alpha1.Rollout{}
	if err := k8s.Get(context.Background(), client.ObjectKey{Name: "release"}, ro); err != nil {
		t.Fatal(err)
	}
	ro.Spec.TargetVersion = "1.2.0"
	if err := k8s.Update(context.Background(), ro); err != nil {
		t.Fatal(err)
	}
	s := waitRollout(t, "release", "second run Succeeded", func(s fleetv1alpha1.RolloutStatus) bool {
		return s.RolloutID == "release-g2" && s.Phase == fleetv1alpha1.RolloutSucceeded
	})
	if s.TargetVersion != "1.2.0" || s.Updated != 3 {
		t.Errorf("status = %+v", s)
	}
	for _, n := range nodes {
		if v, _ := desiredOf(t, kv, n); v.Version != "1.2.0" || v.PreviousVersion != "1.1.0" {
			t.Errorf("desired state of %s = %+v", n, v)
		}
	}
}

func TestRolloutWaitsForItsFleet(t *testing.T) {
	kv := startKV(t)
	startRolloutManager(t, kv)
	startSimAgents(t, kv)
	createRollout(t, "early", "fleet-created-later", "1.1.0", []int32{100}, false)

	waitRollout(t, "early", "FleetNotFound", func(s fleetv1alpha1.RolloutStatus) bool {
		c := meta.FindStatusCondition(s.Conditions, fleetv1alpha1.RolloutReady)
		return s.Phase == fleetv1alpha1.RolloutPending && c != nil && c.Reason == fleetv1alpha1.ReasonFleetNotFound
	})
	// Creating the fleet wakes the rollout (Fleet watch), no polling.
	createFleet(t, "fleet-created-later", metav1.LabelSelector{MatchLabels: map[string]string{testLabel(t): "x"}})
	waitRollout(t, "early", "Succeeded on an empty fleet", phaseIs(fleetv1alpha1.RolloutSucceeded))
}

func TestRolloutStuckNodeHalts(t *testing.T) {
	kv := startKV(t)
	startRolloutManager(t, kv)
	startSimAgents(t, kv)
	fleet, _ := fleetWithNodes(t, 2)
	createRollout(t, "stuck", fleet, hangVersion, []int32{50, 100}, false)

	// The canary keeps reporting "applying" past the gate timeout (2 s): stuck, failed.
	s := waitRollout(t, "stuck", "Halted", phaseIs(fleetv1alpha1.RolloutHalted))
	c := meta.FindStatusCondition(s.Conditions, fleetv1alpha1.RolloutReady)
	if s.CurrentWave != 0 || c == nil || !strings.Contains(c.Message, "1 stuck") {
		t.Errorf("status = %+v", s)
	}
}

// TestRolloutSilentNodeIsNotStuck: a node that left range just before the wave (still
// Reachable: Unreachable takes 2 × contactInterval) must not halt the rollout at the
// gate timeout. Seen on the k3d demo.
func TestRolloutSilentNodeIsNotStuck(t *testing.T) {
	kv := startKV(t)
	startRolloutManager(t, kv)
	key := strings.TrimPrefix(testLabel(t), "orbit.io/")
	names := []string{key + "-1", key + "-2"}
	silent := rollout.PlanWaves(names, []int32{50, 100}, "silent")[0][0]
	sim := startSimAgents(t, kv, silent) // ignores the bucket, but is still Reachable
	fleet, _ := fleetWithNodes(t, 2)
	en := &fleetv1alpha1.EdgeNode{}
	if err := k8s.Get(context.Background(), client.ObjectKey{Name: silent}, en); err != nil {
		t.Fatal(err)
	}
	en.Status.LastSeen = &metav1.Time{Time: time.Now().Add(-30 * time.Second)}
	if err := k8s.Status().Update(context.Background(), en); err != nil {
		t.Fatal(err)
	}
	createRollout(t, "silent", fleet, "1.1.0", []int32{50, 100}, false)

	time.Sleep(4 * time.Second) // 2 × the gate timeout
	if s := rolloutStatus(t, "silent"); s.Phase != fleetv1alpha1.RolloutProgressing || s.Pending != 1 {
		t.Errorf("silent canary: status = %+v, want Progressing with 1 pending", s)
	}
	sim.online(silent)
	waitRollout(t, "silent", "Succeeded", phaseIs(fleetv1alpha1.RolloutSucceeded))
}

// TestRolloutShortCutAfterTheTimeout: a node cut for less than 2 × contactInterval stays
// Reachable. Back after the gate timeout, it starts applying: it must get the full
// timeout from then, not be stuck at once and reverted mid-apply. Seen on the k3d demo.
func TestRolloutShortCutAfterTheTimeout(t *testing.T) {
	kv := startKV(t)
	startRolloutManager(t, kv)
	key := strings.TrimPrefix(testLabel(t), "orbit.io/")
	names := []string{key + "-1", key + "-2"}
	canary := rollout.PlanWaves(names, []int32{50, 100}, "shortcut")[0][0]
	sim := startSimAgents(t, kv, canary)
	fleet, _ := fleetWithNodes(t, 2)
	createRollout(t, "shortcut", fleet, hangVersion, []int32{50, 100}, false)

	time.Sleep(3 * time.Second) // past the gate timeout (2 s), the canary silent
	if s := rolloutStatus(t, "shortcut"); s.Phase != fleetv1alpha1.RolloutProgressing {
		t.Fatalf("before the canary is back: status = %+v", s)
	}
	sim.resume(canary) // starts applying, and hangs
	time.Sleep(time.Second)
	if s := rolloutStatus(t, "shortcut"); s.Phase != fleetv1alpha1.RolloutProgressing {
		t.Errorf("canary applying for 1 s of its 2 s timeout: status = %+v, want Progressing", s)
	}
	// It does hang: stuck once its own timeout has passed.
	waitRollout(t, "shortcut", "Halted", phaseIs(fleetv1alpha1.RolloutHalted))
}

// TestRolloutNodeSilentWhileVerifyingIsNotStuck replays chaos experiment E4 (#157,
// docs/postmortems/2026-12-03-cut-while-verifying.md): the canary acknowledges a good
// release, then leaves range while it verifies. Past the gate timeout it is silent, not
// stuck (ADR-0014): the rollout must wait for it, not halt and revert it. Back in range on
// the target, it succeeds.
func TestRolloutNodeSilentWhileVerifyingIsNotStuck(t *testing.T) {
	kv := startKV(t)
	startRolloutManager(t, kv)
	key := strings.TrimPrefix(testLabel(t), "orbit.io/")
	names := []string{key + "-1", key + "-2"}
	canary := rollout.PlanWaves(names, []int32{50, 100}, "leaves")[0][0]
	sim := startSimAgents(t, kv)
	sim.mu.Lock()
	sim.leaveAfterAck[canary] = true
	sim.mu.Unlock()
	fleet, _ := fleetWithNodes(t, 2)
	createRollout(t, "leaves", fleet, "1.1.0", []int32{50, 100}, false)

	time.Sleep(5 * time.Second) // 2.5 × the gate timeout (2 s), the canary silent
	s := rolloutStatus(t, "leaves")
	if s.Phase != fleetv1alpha1.RolloutProgressing || s.Pending != 1 || s.Failed != 0 {
		t.Fatalf("canary silent since it acknowledged: status = %+v, want Progressing, 1 pending, 0 failed", s)
	}
	sim.resume(canary) // back in range: healthy on the target
	waitRollout(t, "leaves", "Succeeded", phaseIs(fleetv1alpha1.RolloutSucceeded))
}

func nodeUpdates(m *metrics.Metrics, outcome string) float64 {
	return testutil.ToFloat64(m.NodeUpdates.WithLabelValues(outcome))
}

func deliveries(t *testing.T, m *metrics.Metrics) uint64 {
	t.Helper()
	var d dto.Metric
	if err := m.DesiredDelivery.(prometheus.Metric).Write(&d); err != nil {
		t.Fatal(err)
	}
	return d.GetHistogram().GetSampleCount()
}

// The "never brick" and delivery SLIs (ADR-0011) count each node's update once.
func TestRolloutMetricsCountEachNodeOnce(t *testing.T) {
	kv := startKV(t)
	m := metrics.New()
	startRolloutManagerWith(t, kv, m)
	startSimAgents(t, kv)
	fleet, _ := fleetWithNodes(t, 4)
	createRollout(t, "metrics-good", fleet, "1.1.0", []int32{50, 100}, false)
	waitRollout(t, "metrics-good", "Succeeded", phaseIs(fleetv1alpha1.RolloutSucceeded))

	if got := nodeUpdates(m, metrics.UpdateSucceeded); got != 4 {
		t.Errorf("succeeded = %v, want 4", got)
	}
	if got := nodeUpdates(m, metrics.UpdateRolledBack) + nodeUpdates(m, metrics.UpdateStuck); got != 0 {
		t.Errorf("rolled_back + stuck = %v, want 0", got)
	}
	if got := deliveries(t, m); got != 4 {
		t.Errorf("delivery samples = %d, want 4", got)
	}
}

func TestRolloutMetricsCountARollback(t *testing.T) {
	kv := startKV(t)
	m := metrics.New()
	startRolloutManagerWith(t, kv, m)
	startSimAgents(t, kv)
	fleet, _ := fleetWithNodes(t, 4)
	createRollout(t, "metrics-bad", fleet, badVersion, []int32{25, 100}, false)
	waitRollout(t, "metrics-bad", "Halted", phaseIs(fleetv1alpha1.RolloutHalted))

	// The canary rolled back by itself: healthy for the "never brick" SLO.
	if got := nodeUpdates(m, metrics.UpdateRolledBack); got != 1 {
		t.Errorf("rolled_back = %v, want 1", got)
	}
	if got := nodeUpdates(m, metrics.UpdateSucceeded) + nodeUpdates(m, metrics.UpdateStuck); got != 0 {
		t.Errorf("succeeded + stuck = %v, want 0", got)
	}
}

func TestRolloutMetricsCountAStuckNode(t *testing.T) {
	kv := startKV(t)
	m := metrics.New()
	startRolloutManagerWith(t, kv, m)
	startSimAgents(t, kv)
	fleet, _ := fleetWithNodes(t, 2)
	createRollout(t, "metrics-stuck", fleet, hangVersion, []int32{50, 100}, false)
	waitRollout(t, "metrics-stuck", "Halted", phaseIs(fleetv1alpha1.RolloutHalted))

	// Acknowledged, never converged, never rolled back: the "never brick" SLO's bad event.
	if got := nodeUpdates(m, metrics.UpdateStuck); got != 1 {
		t.Errorf("stuck = %v, want 1", got)
	}
}

// record counts only nodes that adopted the run: a node already on the target never adopts
// it (the agent ignores a desired state equal to its version), it was not updated. Tested
// directly: the simulated agents of the envtest tests adopt every run.
func TestRecordCountsOnlyNodesThatAdoptedTheRun(t *testing.T) {
	m := metrics.New()
	start := time.Now()
	x := &rolloutRun{
		r:     &RolloutReconciler{Metrics: m},
		ro:    &fleetv1alpha1.Rollout{ObjectMeta: metav1.ObjectMeta{Name: "r"}},
		st:    &fleetv1alpha1.RolloutStatus{RolloutID: "r-g2", WaveStartTime: &metav1.Time{Time: start}},
		fresh: true,
	}
	m.BeginRun("r", "r-g2", true)
	acked := &metav1.Time{Time: start.Add(3 * time.Second)}
	// Already on the target, still on an earlier run's id.
	x.record("old", fleetv1alpha1.EdgeNodeStatus{RolloutID: "r-g1", RolloutIDSince: acked}, rollout.Succeeded)
	x.record("new", fleetv1alpha1.EdgeNodeStatus{RolloutID: "r-g2", RolloutIDSince: acked}, rollout.Succeeded)
	m.EndRun("r")

	if got := nodeUpdates(m, metrics.UpdateSucceeded); got != 1 {
		t.Errorf("succeeded = %v, want 1 (the node that adopted the run)", got)
	}
	if got := deliveries(t, m); got != 1 {
		t.Errorf("delivery samples = %d, want 1", got)
	}
}

// Delivery counts from the later of the wave's start and the node's return in range: a
// node out of range when its wave started is not late for that.
func TestRecordMeasuresDeliveryFromTheReturnInRange(t *testing.T) {
	m := metrics.New()
	start := time.Now()
	x := &rolloutRun{
		r:  &RolloutReconciler{Metrics: m},
		ro: &fleetv1alpha1.Rollout{ObjectMeta: metav1.ObjectMeta{Name: "r"}},
		st: &fleetv1alpha1.RolloutStatus{RolloutID: "r-g1", WaveStartTime: &metav1.Time{Time: start}},
	}
	m.BeginRun("r", "r-g1", true)
	x.record("sat-1", fleetv1alpha1.EdgeNodeStatus{
		RolloutID:      "r-g1",
		ReachableSince: &metav1.Time{Time: start.Add(10 * time.Minute)},
		RolloutIDSince: &metav1.Time{Time: start.Add(10*time.Minute + 4*time.Second)},
	}, rollout.InProgress)
	m.EndRun("r")

	var d dto.Metric
	if err := m.DesiredDelivery.(prometheus.Metric).Write(&d); err != nil {
		t.Fatal(err)
	}
	if got := d.GetHistogram().GetSampleSum(); got != 4 {
		t.Errorf("delivery = %vs, want 4s (from the return in range, not the wave start)", got)
	}
}
