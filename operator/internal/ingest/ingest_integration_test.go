package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus/testutil"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fleetv1alpha1 "github.com/NilsRuiz/orbit/operator/api/v1alpha1"
	"github.com/NilsRuiz/orbit/operator/internal/metrics"
	"github.com/NilsRuiz/orbit/operator/internal/testenv"
)

var k8s client.Client

func TestMain(m *testing.M) {
	cfg, stop, err := testenv.Start()
	if err != nil {
		println("envtest:", err.Error())
		os.Exit(1)
	}
	scheme := runtime.NewScheme()
	if err := fleetv1alpha1.AddToScheme(scheme); err != nil {
		println("scheme:", err.Error())
		os.Exit(1)
	}
	if k8s, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		println("client:", err.Error())
		os.Exit(1)
	}
	code := m.Run()
	stop()
	os.Exit(code)
}

// hub is an in-process NATS server with the ORBIT_STATUS stream, playing the hub.
type hub struct {
	url string
	nc  *nats.Conn
	js  jetstream.JetStream
}

// startHub starts a hub whose status stream already exists, as hack/scripts/init-hub.sh
// creates it for docker compose.
func startHub(t *testing.T) *hub {
	t.Helper()
	h := startBareHub(t)
	if _, err := h.js.CreateStream(context.Background(), jetstream.StreamConfig{
		Name: StatusStream, Subjects: []string{"orbit.edge.*.status"},
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

// startBareHub starts a hub with JetStream and nothing else, like a fresh cluster.
func startBareHub(t *testing.T) *hub {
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
	return &hub{url: s.ClientURL(), nc: nc, js: js}
}

// clock is a settable time source shared with the ingester.
type clock struct{ ns atomic.Int64 }

func newClock(t time.Time) *clock { c := &clock{}; c.set(t); return c }
func (c *clock) set(t time.Time)  { c.ns.Store(t.UnixNano()) }
func (c *clock) now() time.Time   { return time.Unix(0, c.ns.Load()).UTC() }

// run starts an ingester against h and returns it with its event recorder. It stops at
// the end of the test, or earlier with the returned stop function.
func run(t *testing.T, h *hub, clk *clock) (stop func(), rec *events.FakeRecorder) {
	t.Helper()
	return runWith(t, h, clk, nil)
}

// runWith is run with the ingester adjusted by configure (metrics, a failing client).
func runWith(t *testing.T, h *hub, clk *clock, configure func(*Ingester)) (stop func(), rec *events.FakeRecorder) {
	t.Helper()
	nc, err := nats.Connect(h.url)
	if err != nil {
		t.Fatal(err)
	}
	rec = events.NewFakeRecorder(100)
	in := &Ingester{
		NC:         nc,
		Client:     k8s,
		Recorder:   rec,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:        clk.now,
		SetupRetry: 100 * time.Millisecond,
	}
	if configure != nil {
		configure(in)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := in.Start(ctx); err != nil {
			t.Errorf("Start: %v", err)
		}
	})
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			wg.Wait()
			nc.Close()
		})
	}
	t.Cleanup(stop)
	return stop, rec
}

func heartbeat(t *testing.T, h *hub, subjectNode string, hb Heartbeat) {
	t.Helper()
	b, err := json.Marshal(hb)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.nc.Publish("orbit.edge."+subjectNode+".heartbeat", b); err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, h *hub, st Status) uint64 {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := h.js.Publish(context.Background(), "orbit.edge."+st.NodeID+".status", b)
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

// nodeName returns a node ID unique to this test: all tests share one API server.
func nodeName(t *testing.T, suffix string) string {
	return strings.ToLower(strings.ReplaceAll(t.Name(), "/", "-")) + "-" + suffix
}

func get(t *testing.T, name string) (*fleetv1alpha1.EdgeNode, bool) {
	t.Helper()
	var en fleetv1alpha1.EdgeNode
	err := k8s.Get(context.Background(), client.ObjectKey{Name: name}, &en)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return &en, true
}

// eventually polls cond for up to 5 s. While the ingester subscribes, early heartbeats are
// lost (core NATS), so callers that publish heartbeats do it inside cond.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// registered sends hb for name until the EdgeNode exists, and returns it.
func registered(t *testing.T, h *hub, name string, hb Heartbeat) *fleetv1alpha1.EdgeNode {
	t.Helper()
	hb.NodeID = name
	var en *fleetv1alpha1.EdgeNode
	eventually(t, "EdgeNode "+name, func() bool {
		heartbeat(t, h, name, hb)
		var ok bool
		en, ok = get(t, name)
		return ok
	})
	return en
}

// barrier makes sure every heartbeat published before it was processed: heartbeats are
// handled in order, so once a sentinel node is registered, earlier ones were too.
func barrier(t *testing.T, h *hub) {
	t.Helper()
	registered(t, h, fmt.Sprintf("barrier-%d", time.Now().UnixNano()), Heartbeat{Current: "0.0.0", Phase: "idle"})
}

func drainEvents(rec *events.FakeRecorder) []string {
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

func hasEvent(evs []string, prefix string) bool {
	for _, e := range evs {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

var t0 = time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

func TestHeartbeatRegistersNode(t *testing.T) {
	h := startHub(t)
	_, rec := run(t, h, newClock(t0))
	name := nodeName(t, "sat")

	en := registered(t, h, name, Heartbeat{
		Current: "1.2.0", Phase: "verifying", RolloutID: "r-1",
		Labels: map[string]string{"orbit.io/constellation": "alpha"},
	})

	if want := map[string]string{"orbit.io/constellation": "alpha"}; !maps.Equal(en.Labels, want) {
		t.Errorf("labels = %v, want %v", en.Labels, want)
	}
	eventually(t, "status", func() bool { en, _ = get(t, name); return en.Status.LastSeen != nil })
	s := en.Status
	if s.CurrentVersion != "1.2.0" || s.Phase != "verifying" || s.RolloutID != "r-1" || s.Reachability != fleetv1alpha1.Reachable {
		t.Errorf("status = %+v", s)
	}
	// lastSeen is the hub's reception time, not the agent's clock.
	if !s.LastSeen.Time.Equal(t0) {
		t.Errorf("lastSeen = %v, want %v", s.LastSeen, t0)
	}
	if s.ReachableSince == nil || !s.ReachableSince.Time.Equal(t0) {
		t.Errorf("reachableSince = %v, want %v (first contact)", s.ReachableSince, t0)
	}
	if s.RolloutIDSince == nil || !s.RolloutIDSince.Time.Equal(t0) {
		t.Errorf("rolloutIdSince = %v, want %v (rollout id first reported)", s.RolloutIDSince, t0)
	}
	if evs := drainEvents(rec); !hasEvent(evs, "Normal Registered") {
		t.Errorf("events = %q, want Registered", evs)
	}
}

func TestHeartbeatKeepsHumanLabels(t *testing.T) {
	h := startHub(t)
	name := nodeName(t, "sat")
	if err := k8s.Create(context.Background(), &fleetv1alpha1.EdgeNode{ObjectMeta: metav1.ObjectMeta{
		Name:   name,
		Labels: map[string]string{"team": "ops", "orbit.io/constellation": "alpha", "orbit.io/old": "x"},
	}}); err != nil {
		t.Fatal(err)
	}
	_, rec := run(t, h, newClock(t0))

	want := map[string]string{"team": "ops", "orbit.io/constellation": "beta"}
	eventually(t, "labels synced", func() bool {
		heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.0.0", Phase: "idle",
			Labels: map[string]string{"orbit.io/constellation": "beta", "team": "evil"}})
		en, _ := get(t, name)
		return maps.Equal(en.Labels, want)
	})
	if evs := drainEvents(rec); !hasEvent(evs, "Normal LabelsChanged") {
		t.Errorf("events = %q, want LabelsChanged", evs)
	}
}

func TestHeartbeatIgnoresInvalidMessages(t *testing.T) {
	h := startHub(t)
	run(t, h, newClock(t0))
	spoofed, invalid, garbage := nodeName(t, "spoofed"), "Not_A_Name", nodeName(t, "garbage")
	barrier(t, h) // the ingester is subscribed: the messages below are not lost

	// A node speaking for another one, an ID that cannot name an object, and non-JSON.
	heartbeat(t, h, spoofed, Heartbeat{NodeID: nodeName(t, "other"), Current: "1.0.0"})
	heartbeat(t, h, invalid, Heartbeat{NodeID: invalid, Current: "1.0.0"})
	if err := h.nc.Publish("orbit.edge."+garbage+".heartbeat", []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	barrier(t, h)

	for _, n := range []string{spoofed, nodeName(t, "other"), garbage} {
		if _, ok := get(t, n); ok {
			t.Errorf("EdgeNode %s was created from an invalid heartbeat", n)
		}
	}
}

func TestHeartbeatWriteBudget(t *testing.T) {
	h := startHub(t)
	clk := newClock(t0)
	run(t, h, clk)
	name := nodeName(t, "sat")
	hb := Heartbeat{NodeID: name, Current: "1.0.0", Phase: "idle"}

	en := registered(t, h, name, hb)
	eventually(t, "status", func() bool { en, _ = get(t, name); return en.Status.LastSeen != nil })
	rv := en.ResourceVersion

	// Nothing changed and lastSeen is 10 s old: no write.
	clk.set(t0.Add(10 * time.Second))
	heartbeat(t, h, name, hb)
	barrier(t, h)
	if en, _ = get(t, name); en.ResourceVersion != rv {
		t.Errorf("heartbeat 10s later wrote the EdgeNode (lastSeen %v)", en.Status.LastSeen)
	}

	// A minute later, lastSeen is refreshed.
	clk.set(t0.Add(time.Minute))
	heartbeat(t, h, name, hb)
	barrier(t, h)
	if en, _ = get(t, name); !en.Status.LastSeen.Time.Equal(t0.Add(time.Minute)) {
		t.Errorf("lastSeen = %v, want %v", en.Status.LastSeen, t0.Add(time.Minute))
	}

	// Any other change is written at once, with a fresh lastSeen. A new rollout id
	// records when the node adopted it.
	clk.set(t0.Add(70 * time.Second))
	heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.0.0", Phase: "applying", RolloutID: "r-g1"})
	barrier(t, h)
	en, _ = get(t, name)
	if en.Status.Phase != "applying" || !en.Status.LastSeen.Time.Equal(t0.Add(70*time.Second)) {
		t.Errorf("status = %+v", en.Status)
	}
	if en.Status.RolloutIDSince == nil || !en.Status.RolloutIDSince.Time.Equal(t0.Add(70*time.Second)) {
		t.Errorf("rolloutIdSince = %v, want %v", en.Status.RolloutIDSince, t0.Add(70*time.Second))
	}

	// The same id later does not move it.
	clk.set(t0.Add(3 * time.Minute))
	heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.1.0", Phase: "idle", RolloutID: "r-g1"})
	barrier(t, h)
	if en, _ = get(t, name); !en.Status.RolloutIDSince.Time.Equal(t0.Add(70 * time.Second)) {
		t.Errorf("rolloutIdSince moved to %v on an unchanged rollout id", en.Status.RolloutIDSince)
	}
}

func TestHeartbeatRestoresReachability(t *testing.T) {
	h := startHub(t)
	name := nodeName(t, "sat")
	en := &fleetv1alpha1.EdgeNode{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := k8s.Create(context.Background(), en); err != nil {
		t.Fatal(err)
	}
	en.Status = fleetv1alpha1.EdgeNodeStatus{
		Reachability: fleetv1alpha1.Unreachable, CurrentVersion: "1.0.0", Phase: "idle",
		LastSeen: &metav1.Time{Time: t0.Add(-time.Hour)},
	}
	if err := k8s.Status().Update(context.Background(), en); err != nil {
		t.Fatal(err)
	}
	_, rec := run(t, h, newClock(t0))

	eventually(t, "Reachable", func() bool {
		heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.0.0", Phase: "idle"})
		en, _ := get(t, name)
		return en.Status.Reachability == fleetv1alpha1.Reachable
	})
	if evs := drainEvents(rec); !hasEvent(evs, "Normal ContactRestored") {
		t.Errorf("events = %q, want ContactRestored", evs)
	}
	if en, _ := get(t, name); en.Status.ReachableSince == nil || !en.Status.ReachableSince.Time.Equal(t0) {
		t.Errorf("reachableSince = %v, want %v (back in contact)", en.Status.ReachableSince, t0)
	}
}

func TestStatusEvents(t *testing.T) {
	h := startHub(t)
	// Status events apply only if stored after lastSeen: receive the heartbeat "an hour
	// ago" (stream timestamps are real time).
	_, rec := run(t, h, newClock(time.Now().Add(-time.Hour)))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle"})

	status(t, h, Status{NodeID: name, Phase: "applying", Current: "1.0.0", Target: "1.1.0", RolloutID: "r-1"})
	seq := status(t, h, Status{NodeID: name, Phase: "rolled-back", Current: "1.0.0", RolloutID: "r-1", Message: "unhealthy"})

	var en *fleetv1alpha1.EdgeNode
	eventually(t, "status applied", func() bool {
		en, _ = get(t, name)
		return en.Status.ObservedStatusSeq == int64(seq)
	})
	if en.Status.Phase != "rolled-back" || en.Status.RolloutID != "r-1" {
		t.Errorf("status = %+v", en.Status)
	}
	// The agent reports a rollback with no target (agent known gap): the note must not
	// read "from  to".
	evs := drainEvents(rec)
	if want := `Warning RolledBack Rolled back to 1.0.0 (rollout "r-1"): unhealthy`; !slices.Contains(evs, want) {
		t.Errorf("events = %q, want %q", evs, want)
	}
}

func TestStatusForUnknownNodeIsDropped(t *testing.T) {
	h := startHub(t)
	run(t, h, newClock(t0))
	name := nodeName(t, "ghost")
	status(t, h, Status{NodeID: name, Phase: "idle", Current: "1.0.0"})
	waitConsumed(t, h)
	if _, ok := get(t, name); ok {
		t.Error("a status event created an EdgeNode: only heartbeats register nodes (ADR-0007)")
	}
}

// waitConsumed waits until the operator consumer has acknowledged every status event.
func waitConsumed(t *testing.T, h *hub) {
	t.Helper()
	eventually(t, "status events consumed", func() bool {
		c, err := h.js.Consumer(context.Background(), StatusStream, ConsumerName)
		if err != nil {
			return false
		}
		info, err := c.Info(context.Background())
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.NumRedelivered == 0
	})
}

func TestStatusReplayIsIdempotent(t *testing.T) {
	h := startHub(t)
	clk := newClock(time.Now().Add(-time.Hour))
	stop, _ := run(t, h, clk)
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle"})
	status(t, h, Status{NodeID: name, Phase: "applying", Current: "1.0.0", RolloutID: "r-1"})
	seq := status(t, h, Status{NodeID: name, Phase: "idle", Current: "1.1.0", RolloutID: "r-1"})
	waitConsumed(t, h)
	stop()

	// The node moved on since (a newer state, as a heartbeat would report). Clear
	// lastSeen so that only observedStatusSeq stands between the replay and this state.
	en, _ := get(t, name)
	if en.Status.ObservedStatusSeq != int64(seq) {
		t.Fatalf("observedStatusSeq = %d, want %d", en.Status.ObservedStatusSeq, seq)
	}
	en.Status.Phase, en.Status.CurrentVersion, en.Status.LastSeen = "verifying", "1.2.0", nil
	if err := k8s.Status().Update(context.Background(), en); err != nil {
		t.Fatal(err)
	}

	// Simulate a lost consumer (deleted, or a fresh hub): the next operator replays the
	// whole stream. The EdgeNode must not go back to an older state.
	if err := h.js.DeleteConsumer(context.Background(), StatusStream, ConsumerName); err != nil {
		t.Fatal(err)
	}
	run(t, h, clk)
	waitConsumed(t, h)

	en, _ = get(t, name)
	if en.Status.Phase != "verifying" || en.Status.CurrentVersion != "1.2.0" || en.Status.ObservedStatusSeq != int64(seq) {
		t.Errorf("status after replay = %+v", en.Status)
	}
}

func TestStatusConsumerResumesAfterRestart(t *testing.T) {
	h := startHub(t)
	clk := newClock(time.Now().Add(-time.Hour))
	stop, _ := run(t, h, clk)
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle"})
	waitConsumed(t, h)
	stop()

	// Published while no operator runs: the durable consumer keeps its position.
	seq := status(t, h, Status{NodeID: name, Phase: "verifying", Current: "1.0.0", Target: "1.1.0", RolloutID: "r-2"})
	run(t, h, clk)

	eventually(t, "event published during the restart", func() bool {
		en, _ := get(t, name)
		return en.Status.ObservedStatusSeq == int64(seq) && en.Status.Phase == "verifying"
	})
}

func TestStatusOlderThanLastSeenOnlyAdvancesSequence(t *testing.T) {
	h := startHub(t)
	// The heartbeat is received "in an hour": any status event stored now is older than
	// the state the heartbeat reported, and must not overwrite it.
	run(t, h, newClock(time.Now().Add(time.Hour)))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.1.0", Phase: "idle"})
	seq := status(t, h, Status{NodeID: name, Phase: "applying", Current: "1.0.0", Target: "1.1.0"})
	waitConsumed(t, h)

	en, _ := get(t, name)
	if en.Status.Phase != "idle" || en.Status.CurrentVersion != "1.1.0" || en.Status.ObservedStatusSeq != int64(seq) {
		t.Errorf("status = %+v", en.Status)
	}
}

// A heartbeat received before a status event but applied after it (the two are handled
// concurrently; a write conflict makes the heartbeat retry) must not overwrite the newer
// state with its older one. Found as TestStatusEvents failing on main.
func TestHeartbeatOlderThanLastSeenKeepsTheNewerState(t *testing.T) {
	h := startHub(t)
	// Heartbeats are received "an hour ago", status events are stored now: every
	// heartbeat is older than the status events.
	run(t, h, newClock(time.Now().Add(-time.Hour)))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle"})
	seq := status(t, h, Status{NodeID: name, Phase: "rolled-back", Current: "1.0.0", RolloutID: "r-1", Message: "unhealthy"})
	eventually(t, "status applied", func() bool {
		en, _ := get(t, name)
		return en.Status.ObservedStatusSeq == int64(seq) && en.Status.Phase == "rolled-back"
	})

	heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.0.0", Phase: "idle"})
	barrier(t, h)

	en, _ := get(t, name)
	if en.Status.Phase != "rolled-back" || en.Status.RolloutID != "r-1" {
		t.Errorf("status = %+v, want the status event's rolled-back and r-1 kept", en.Status)
	}
}

// A status event the agent kept during a cut and sent late (ADR-0015) is stored after the
// heartbeats that already reported a newer state: ordered by the agent's sequence, it
// only counts as contact. Ordered by reception time, it would move the node back to
// verifying, and, with ADR-0014, make it Stuck.
func TestLateStatusOlderThanAppliedSeqKeepsTheNewerState(t *testing.T) {
	h := startHub(t)
	run(t, h, newClock(time.Now()))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.1.0", Phase: "idle", RolloutID: "r-1", Epoch: "e1", Seq: 7})
	seq := status(t, h, Status{NodeID: name, Phase: "verifying", Current: "1.0.0", Target: "1.1.0", RolloutID: "r-1", Epoch: "e1", Seq: 6})
	waitConsumed(t, h)

	en, _ := get(t, name)
	if en.Status.Phase != "idle" || en.Status.CurrentVersion != "1.1.0" || en.Status.ObservedStatusSeq != int64(seq) || en.Status.ObservedAgentSeq != 7 {
		t.Errorf("status = %+v, want idle on 1.1.0 kept, the event seen, agent seq 7", en.Status)
	}
}

// A heartbeat sent before a transition but applied after the transition's status event
// must not move the node back, whatever the reception times.
func TestHeartbeatOlderThanAppliedSeqKeepsTheNewerState(t *testing.T) {
	h := startHub(t)
	run(t, h, newClock(time.Now()))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle", Epoch: "e1", Seq: 3})
	seq := status(t, h, Status{NodeID: name, Phase: "rolled-back", Current: "1.0.0", RolloutID: "r-1", Message: "unhealthy", Epoch: "e1", Seq: 5})
	eventually(t, "status applied", func() bool {
		en, _ := get(t, name)
		return en.Status.ObservedStatusSeq == int64(seq) && en.Status.Phase == "rolled-back"
	})

	heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.0.0", Phase: "applying", RolloutID: "r-1", Epoch: "e1", Seq: 4})
	barrier(t, h)

	en, _ := get(t, name)
	if en.Status.Phase != "rolled-back" || en.Status.ObservedAgentSeq != 5 {
		t.Errorf("status = %+v, want rolled-back and agent seq 5 kept", en.Status)
	}
}

// A reinstalled node starts a new epoch, its sequence from 1: its state applies, it is not
// ignored for being "older" than the previous epoch's.
func TestNewAgentEpochStartsOver(t *testing.T) {
	h := startHub(t)
	run(t, h, newClock(time.Now()))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.3.0", Phase: "idle", Epoch: "old", Seq: 40})

	heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.0.0", Phase: "idle", Epoch: "new", Seq: 1})
	eventually(t, "new epoch applied", func() bool {
		en, _ := get(t, name)
		return en.Status.AgentEpoch == "new" && en.Status.ObservedAgentSeq == 1 && en.Status.CurrentVersion == "1.0.0"
	})
}

// A rollback the agent reported late still explains itself: its Event is emitted even
// when a newer state was applied meanwhile.
func TestLateRollbackStillEmitsItsEvent(t *testing.T) {
	h := startHub(t)
	_, rec := run(t, h, newClock(time.Now()))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle", Epoch: "e1", Seq: 9})
	drainEvents(rec)
	status(t, h, Status{NodeID: name, Phase: "rolled-back", Current: "1.0.0", Target: "6.6.6", RolloutID: "r-1", Message: "not healthy within 1m30s", Epoch: "e1", Seq: 8})
	waitConsumed(t, h)

	if evs := drainEvents(rec); !hasEvent(evs, "Warning RolledBack") {
		t.Errorf("events = %v, want the late RolledBack", evs)
	}
	if en, _ := get(t, name); en.Status.Phase != "idle" {
		t.Errorf("phase = %q, want idle kept", en.Status.Phase)
	}
}

// TestFirstContactIsNotARestore covers a race found on the local fleet: the EdgeNode
// controller can mark a just-registered node Unreachable (never seen) before the
// ingester writes its first status. That first contact is not "back in contact".
func TestFirstContactIsNotARestore(t *testing.T) {
	h := startHub(t)
	name := nodeName(t, "sat")
	en := &fleetv1alpha1.EdgeNode{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := k8s.Create(context.Background(), en); err != nil {
		t.Fatal(err)
	}
	en.Status.Reachability = fleetv1alpha1.Unreachable // as the controller sets it, no lastSeen
	if err := k8s.Status().Update(context.Background(), en); err != nil {
		t.Fatal(err)
	}
	_, rec := run(t, h, newClock(t0))

	eventually(t, "Reachable", func() bool {
		heartbeat(t, h, name, Heartbeat{NodeID: name, Current: "1.0.0", Phase: "idle"})
		en, _ := get(t, name)
		return en.Status.Reachability == fleetv1alpha1.Reachable
	})
	if evs := drainEvents(rec); hasEvent(evs, "Normal ContactRestored") {
		t.Errorf("events = %q, want no ContactRestored on first contact", evs)
	}
}

func TestIngesterCreatesTheStatusStream(t *testing.T) {
	h := startBareHub(t)
	run(t, h, newClock(time.Now().Add(-time.Hour)))
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle"})

	ctx := context.Background()
	var stream jetstream.Stream
	eventually(t, "stream "+StatusStream, func() bool {
		var err error
		stream, err = h.js.Stream(ctx, StatusStream)
		return err == nil
	})
	cfg := stream.CachedInfo().Config
	if !slices.Equal(cfg.Subjects, []string{"orbit.edge.*.status"}) || cfg.Storage != jetstream.FileStorage ||
		cfg.Retention != jetstream.LimitsPolicy || cfg.MaxAge != 7*24*time.Hour {
		t.Errorf("stream config = subjects %v, storage %v, retention %v, max age %v; want orbit.edge.*.status, file, limits, 168h",
			cfg.Subjects, cfg.Storage, cfg.Retention, cfg.MaxAge)
	}

	seq := status(t, h, Status{NodeID: name, Phase: "applying", Current: "1.0.0", Target: "1.1.0", RolloutID: "r-1"})
	eventually(t, "status applied", func() bool {
		en, _ := get(t, name)
		return en.Status.ObservedStatusSeq == int64(seq)
	})
}

func TestIngesterKeepsAnExistingStream(t *testing.T) {
	h := startHub(t) // created beforehand, as by hack/scripts/init-hub.sh
	name := nodeName(t, "sat")
	status(t, h, Status{NodeID: name, Phase: "idle", Current: "1.0.0"})

	run(t, h, newClock(time.Now().Add(-time.Hour)))
	ctx := context.Background()
	eventually(t, "stream updated to the operator's config", func() bool {
		stream, err := h.js.Stream(ctx, StatusStream)
		if err != nil {
			t.Fatal(err)
		}
		info, err := stream.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.State.Msgs != 1 {
			t.Fatalf("stream holds %d messages after the operator started, want the 1 published before", info.State.Msgs)
		}
		return info.Config.MaxAge == 7*24*time.Hour
	})
}

// failingGets fails every Get while fail is set: the API server is unavailable.
type failingGets struct {
	client.Client
	fail atomic.Bool
}

func (c *failingGets) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if c.fail.Load() {
		return apierrors.NewServiceUnavailable("test: API server down")
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func statusMessages(m *metrics.Metrics, result string) float64 {
	return testutil.ToFloat64(m.StatusMessages.WithLabelValues(result))
}

// The status ingestion SLI (ADR-0011): every status message is counted once by result.
func TestStatusMessagesAreCountedByResult(t *testing.T) {
	h := startHub(t)
	m := metrics.New()
	flaky := &failingGets{Client: k8s}
	runWith(t, h, newClock(time.Now().Add(-time.Hour)), func(in *Ingester) {
		in.Metrics = m
		in.Client = flaky
	})
	name := nodeName(t, "sat")
	registered(t, h, name, Heartbeat{Current: "1.0.0", Phase: "idle"})

	status(t, h, Status{NodeID: name, Phase: "applying", Current: "1.0.0", Target: "1.1.0", RolloutID: "r-1"})
	// Invalid for good: a payload naming another node than its subject, and bad JSON.
	other, err := json.Marshal(Status{NodeID: name + "-other", Phase: "idle"})
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{other, []byte("{not json")} {
		if _, err := h.js.Publish(context.Background(), "orbit.edge."+name+".status", data); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "1 ok and 2 invalid", func() bool {
		return statusMessages(m, metrics.StatusOK) == 1 && statusMessages(m, metrics.StatusInvalid) == 2
	})

	// The API server is down: the message is retried, then applied once it is back.
	flaky.fail.Store(true)
	seq := status(t, h, Status{NodeID: name, Phase: "idle", Current: "1.1.0", RolloutID: "r-1"})
	eventually(t, "a retry", func() bool { return statusMessages(m, metrics.StatusRetry) >= 1 })
	flaky.fail.Store(false)
	deadline := time.Now().Add(15 * time.Second) // redelivery waits nakDelay
	for statusMessages(m, metrics.StatusOK) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("ok = %v, want 2 after the retry", statusMessages(m, metrics.StatusOK))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if en, _ := get(t, name); en.Status.ObservedStatusSeq != int64(seq) {
		t.Errorf("observed seq = %d, want %d", en.Status.ObservedStatusSeq, seq)
	}
}
