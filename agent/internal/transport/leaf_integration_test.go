package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/NilsRuiz/orbit/agent/internal/outbox"
	"github.com/NilsRuiz/orbit/agent/internal/payload"
	"github.com/NilsRuiz/orbit/agent/internal/reconcile"
	"github.com/NilsRuiz/orbit/agent/internal/state"
)

// convergenceBound is the maximum accepted time between the leaf↔hub link coming back
// and the agent running the version published during the cut (#16: 10–15 s measured).
const convergenceBound = 20 * time.Second

// linkProxy plays the "space link" between a leaf node and the hub: a TCP relay that can
// be cut cleanly (open connections closed, new ones refused), or lose the link silently,
// as a radio does: bytes stop flowing in one or both directions and nobody closes anything.
//
// While a direction is paused, the bytes read from its source are held, not forwarded:
// resuming forwards them late (TCP retransmitting once the link is back), drop discards
// them with the connections (a side declaring the connection stale).
type linkProxy struct {
	ln     net.Listener
	target string

	mu    sync.Mutex
	down  bool                  // clean cut: new connections refused
	held  map[bool][]byte       // per direction, bytes read while paused
	pause map[bool]bool         // per direction, paused
	conns map[net.Conn]struct{} // every open connection, both sides
	dsts  map[bool][]net.Conn   // per direction, the destinations of the open relays
	wg    sync.WaitGroup
}

// Directions of the link.
const (
	toHub  = true  // leaf → hub
	toLeaf = false // hub → leaf
)

func newLinkProxy(t *testing.T, target string) *linkProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &linkProxy{
		ln: ln, target: target, conns: map[net.Conn]struct{}{},
		held: map[bool][]byte{}, pause: map[bool]bool{}, dsts: map[bool][]net.Conn{},
	}
	p.wg.Add(1)
	go p.acceptLoop()
	t.Cleanup(p.close)
	return p
}

func (p *linkProxy) addr() string { return p.ln.Addr().String() }

func (p *linkProxy) acceptLoop() {
	defer p.wg.Done()
	for {
		in, err := p.ln.Accept()
		if err != nil {
			return // listener closed
		}
		p.mu.Lock()
		if p.down {
			p.mu.Unlock()
			_ = in.Close() // link cut: refuse
			continue
		}
		out, err := net.Dial("tcp", p.target)
		if err != nil {
			p.mu.Unlock()
			_ = in.Close()
			continue
		}
		p.conns[in], p.conns[out] = struct{}{}, struct{}{}
		p.dsts[toHub] = append(p.dsts[toHub], out)
		p.dsts[toLeaf] = append(p.dsts[toLeaf], in)
		p.wg.Add(2)
		p.mu.Unlock()
		go p.pipe(toHub, out, in)
		go p.pipe(toLeaf, in, out)
	}
}

// pipe relays src to dst in one direction, holding the bytes while that direction is
// paused; when either side fails, both are closed.
func (p *linkProxy) pipe(dir bool, dst, src net.Conn) {
	defer p.wg.Done()
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			p.mu.Lock()
			var werr error
			if p.pause[dir] {
				p.held[dir] = append(p.held[dir], buf[:n]...)
			} else {
				_, werr = dst.Write(buf[:n])
			}
			p.mu.Unlock()
			if werr != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	_ = dst.Close()
	_ = src.Close()
	p.mu.Lock()
	delete(p.conns, dst)
	delete(p.conns, src)
	p.mu.Unlock()
}

func (p *linkProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = true
	for c := range p.conns {
		_ = c.Close()
	}
}

func (p *linkProxy) restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = false
}

// silence pauses both directions: a silent radio loss, every connection left open.
func (p *linkProxy) silence() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pause[toHub], p.pause[toLeaf] = true, true
}

// resume forwards what one direction held, late, then lets its bytes flow again. With one
// relay open (the test's single leaf connection), the held bytes all belong to it.
func (p *linkProxy) resume(dir bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if held := p.held[dir]; len(held) > 0 {
		for _, dst := range p.dsts[dir] {
			if _, ok := p.conns[dst]; ok {
				_, _ = dst.Write(held)
			}
		}
	}
	p.held[dir], p.pause[dir] = nil, false
}

// drop closes every connection and discards what was held: a side declared the silent
// connection stale. The link is up again for the next connection.
func (p *linkProxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		_ = c.Close()
	}
	p.held = map[bool][]byte{}
	p.pause = map[bool]bool{}
	p.dsts = map[bool][]net.Conn{}
}

// heldContains reports whether one direction holds the given bytes.
func (p *linkProxy) heldContains(dir bool, b string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return bytes.Contains(p.held[dir], []byte(b))
}

func (p *linkProxy) close() {
	_ = p.ln.Close()
	p.cut()
	p.wg.Wait()
}

// freePort reserves a random local port for a listener the server API does not expose.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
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

func eventually(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}

// edge is the edge topology of the leaf tests: an agent connected to its local leaf node,
// which reaches the hub's JetStream through a linkProxy.
type edge struct {
	t      *testing.T
	ctx    context.Context
	link   *linkProxy
	hub    *server.Server
	kv     jetstream.KeyValue
	status jetstream.Stream    // ORBIT_STATUS, on the hub
	js     jetstream.JetStream // straight to the hub, never through the link
	nc     *NATS
	rec    *reconcile.Reconciler

	watchClosed atomic.Bool
}

const edgeNode = "sat-1"

// newEdge starts the hub, the leaf, the agent and its desired-state watch. Everything stops
// with the test.
func newEdge(t *testing.T) *edge {
	t.Helper()
	// Hub: JetStream in domain "hub", accepting leaf connections (hack/compose/nats/hub.conf).
	// The hub advertises the proxy as its leafnode URL: otherwise the leaf learns the hub's
	// real address from its INFO and reconnects directly, bypassing the link (in compose
	// that address sits on the cut network, so the issue does not show there).
	leafPort := freePort(t)
	link := newLinkProxy(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(leafPort)))
	hub := runServer(t, &server.Options{
		JetStream:       true,
		JetStreamDomain: "hub",
		StoreDir:        t.TempDir(),
		LeafNode:        server.LeafNodeOpts{Host: "127.0.0.1", Port: leafPort, Advertise: link.addr()},
	})

	// Edge leaf node: no JetStream, bridges to the hub through the link.
	remote, err := url.Parse("nats-leaf://" + link.addr())
	if err != nil {
		t.Fatal(err)
	}
	leaf := runServer(t, &server.Options{
		LeafNode: server.LeafNodeOpts{Remotes: []*server.RemoteLeafOpts{{URLs: []*url.URL{remote}}}},
	})
	if !eventually(t, 10*time.Second, func() bool { return hub.NumLeafNodes() == 1 }) {
		t.Fatal("leaf node never connected to the hub")
	}

	kv, statusStream := hubSetup(t, hub.ClientURL())
	hc, err := nats.Connect(hub.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	js, err := jetstream.New(hc)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Agent: talks only to its local leaf, reaches the hub's JetStream through the domain.
	nc, err := Connect(leaf.ClientURL(), edgeNode, "", "hub", log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)

	store, err := state.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Load("1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	sim := payload.Sim{}
	// As in cmd/orbit-agent: statuses go through the persisted outbox (ADR-0015).
	statuses, err := outbox.Open(t.TempDir(), nc, log)
	if err != nil {
		t.Fatal(err)
	}
	rec := reconcile.New(reconcile.Config{NodeID: edgeNode, VerifyTimeout: 5 * time.Second, VerifyInterval: 50 * time.Millisecond},
		st, store, sim, sim, statuses, log)

	ctx, cancel := context.WithCancel(context.Background())
	outboxDone := make(chan struct{})
	go func() { defer close(outboxDone); statuses.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-outboxDone })
	desired, err := nc.WatchDesired(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	e := &edge{t: t, ctx: ctx, link: link, hub: hub, kv: kv, status: statusStream, js: js, nc: nc, rec: rec}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for d := range desired {
			_ = rec.Reconcile(ctx, d)
		}
		e.watchClosed.Store(true)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return e
}

// put publishes a desired version for the node on the hub, and returns its stream sequence.
func (e *edge) put(v string) uint64 {
	e.t.Helper()
	rev, err := e.kv.Put(e.ctx, edgeNode, []byte(`{"version":"`+v+`","rolloutId":"r-test"}`))
	if err != nil {
		e.t.Fatal(err)
	}
	return rev
}

// runs reports whether the agent runs v, healthy.
func (e *edge) runs(v string) func() bool {
	return func() bool {
		s := e.rec.State()
		return s.Phase == state.PhaseIdle && s.Current == v
	}
}

// converges fails the test unless the agent runs v within bound, and returns how long it took.
func (e *edge) converges(v string, bound time.Duration, what string) time.Duration {
	e.t.Helper()
	from := time.Now()
	if !eventually(e.t, bound, e.runs(v)) {
		e.t.Fatalf("agent did not converge on %s within %s of %s (state=%+v, watch closed=%v, leaf connected=%v)",
			v, bound, what, e.rec.State(), e.watchClosed.Load(), e.hub.NumLeafNodes() == 1)
	}
	return time.Since(from)
}

// TestConvergenceAfterLeafLinkCut bounds the time the agent needs to converge after the
// leaf↔hub link comes back from a clean cut (connections closed), while the agent's own
// connection to its leaf stays open the whole time.
func TestConvergenceAfterLeafLinkCut(t *testing.T) {
	const cutTime = 12 * time.Second // longer than the ordered consumer's 2×5 s activity check
	e := newEdge(t)

	e.put("1.1.0")
	e.converges("1.1.0", 10*time.Second, "the put, link up")

	// Cut the link and publish a new version on the hub while the node is out of range.
	cutAt := time.Now()
	e.link.cut()
	if !eventually(t, 5*time.Second, func() bool { return e.hub.NumLeafNodes() == 0 }) {
		t.Fatal("hub still sees the leaf after the link cut")
	}
	e.put("1.2.0")
	time.Sleep(time.Until(cutAt.Add(cutTime)))
	if s := e.rec.State(); s.Current != "1.1.0" {
		t.Fatalf("agent changed version while the link was cut: state=%+v", s)
	}

	e.link.restore()
	took := e.converges("1.2.0", convergenceBound, "the link restore")
	t.Logf("converged %s after the link restore (cut lasted %s)", took.Round(100*time.Millisecond), cutTime)

	// The agent ↔ leaf connection must not have been affected by the leaf ↔ hub cut.
	if !e.nc.nc.IsConnected() || e.nc.nc.Stats().Reconnects != 0 {
		t.Fatalf("agent connection to its leaf was disturbed: connected=%v reconnects=%d",
			e.nc.nc.IsConnected(), e.nc.nc.Stats().Reconnects)
	}
}

// TestConvergenceAfterShortSilentLoss: the link goes silent (nothing closed) and comes back
// before either side declares the connection stale. The bytes held during the loss arrive
// late, as TCP retransmits them, and the agent converges on what was published meanwhile.
func TestConvergenceAfterShortSilentLoss(t *testing.T) {
	e := newEdge(t)
	e.put("1.1.0")
	e.converges("1.1.0", 10*time.Second, "the put, link up")

	e.link.silence()
	e.put("1.2.0")
	time.Sleep(3 * time.Second)
	if s := e.rec.State(); s.Current != "1.1.0" {
		t.Fatalf("agent changed version while the link was silent: state=%+v", s)
	}
	e.link.resume(toHub)
	e.link.resume(toLeaf)
	took := e.converges("1.2.0", convergenceBound, "the link's return")
	t.Logf("converged %s after the link's return", took.Round(100*time.Millisecond))
}

// TestConvergenceWhenFirstMessageAfterResetIsLost replays #35 step by step. During a
// silent loss, the agent's ordered consumer misses its heartbeats and resets: its request
// for a new consumer reaches the hub, which creates it and delivers the pending version
// into the dying connection; that connection is then declared stale and closed, and the
// version is lost in flight. nats.go before v1.55 could not see that gap: the heartbeats
// of the new consumer were compared with the last message received, and there was none
// since the reset. The watch then stalled until the next put on the key.
func TestConvergenceWhenFirstMessageAfterResetIsLost(t *testing.T) {
	e := newEdge(t)
	e.put("1.1.0")
	e.converges("1.1.0", 10*time.Second, "the put, link up")

	e.link.silence()
	seq := e.put("1.2.0")

	// The reset: after 2 missed heartbeats (5 s each), the agent asks the hub, through its
	// leaf, for a new consumer. The request is held by the silent link. Matching the
	// JetStream API subject in the raw bytes is protocol-specific: if NATS renames it, this
	// fails here, it never passes by accident.
	const create = "$JS.hub.API.CONSUMER.CREATE"
	if !eventually(t, 30*time.Second, func() bool { return e.link.heldContains(toHub, create) }) {
		t.Fatalf("the agent never asked for a new consumer during the silent loss (no %q held)", create)
	}

	// Only the leaf → hub direction comes back: the hub creates the consumer, which delivers
	// 1.2.0 towards the leaf, into the still silent direction.
	e.link.resume(toHub)
	stream, err := e.js.Stream(e.ctx, "KV_"+DesiredBucket)
	if err != nil {
		t.Fatal(err)
	}
	delivered := func() bool {
		for c := range stream.ListConsumers(e.ctx).Info() {
			if c.Config.OptStartSeq == seq && c.Delivered.Stream >= seq {
				return true
			}
		}
		return false
	}
	if !eventually(t, 10*time.Second, delivered) {
		t.Fatalf("the hub never created the new consumer from sequence %d, or it never delivered", seq)
	}

	// The connection is declared stale: 1.2.0 is lost in flight; the leaf reconnects.
	e.link.drop()
	if s := e.rec.State(); s.Current != "1.1.0" {
		t.Fatalf("agent received 1.2.0 although it was dropped: state=%+v", s)
	}
	took := e.converges("1.2.0", convergenceBound, "the stale connection's close")
	t.Logf("converged %s after the stale connection's close, with no new put", took.Round(100*time.Millisecond))
}

// statuses returns the status events the hub stored for version v, in stream order.
func (e *edge) statuses(v string) []reconcile.Status {
	e.t.Helper()
	cons, err := e.status.OrderedConsumer(e.ctx, jetstream.OrderedConsumerConfig{})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []reconcile.Status
	for {
		msg, err := cons.Next(jetstream.FetchMaxWait(500 * time.Millisecond))
		if err != nil {
			return out // no more messages
		}
		var st reconcile.Status
		if err := json.Unmarshal(msg.Data(), &st); err != nil {
			e.t.Fatal(err)
		}
		if st.Target == v || st.Current == v {
			out = append(out, st)
		}
	}
}

func phasesOf(sts []reconcile.Status) []state.Phase {
	out := make([]state.Phase, len(sts))
	for i, st := range sts {
		out[i] = st.Phase
	}
	return out
}

// TestStatusesSurviveASilentLinkDeclaredStale (#159, #161, ADR-0015): the desired state
// reaches the agent, then the link to the hub goes silent while the agent applies and
// verifies it. Its transitions must not wait for the hub's acknowledgements (#159), and
// once that silent connection is declared stale and dropped, the statuses must still
// reach the hub, in order, without a new transition (#161).
func TestStatusesSurviveASilentLinkDeclaredStale(t *testing.T) {
	e := newEdge(t)
	e.put("1.1.0")
	e.converges("1.1.0", 10*time.Second, "the put, link up")

	e.link.silence()
	e.put("1.2.0")
	e.link.resume(toLeaf) // the desired state gets through; the agent's statuses do not
	took := e.converges("1.2.0", convergenceBound, "the desired state's arrival")
	if took > 3*time.Second {
		t.Errorf("the agent took %s to apply and verify with the hub's acknowledgements missing: its transitions waited for them (#159)", took.Round(100*time.Millisecond))
	}

	e.link.drop() // declared stale: what the link held is lost, the leaf reconnects
	want := []state.Phase{state.PhaseApplying, state.PhaseVerifying, state.PhaseIdle}
	var got []reconcile.Status
	if !eventually(t, 30*time.Second, func() bool {
		got = e.statuses("1.2.0")
		return slices.Equal(phasesOf(got), want)
	}) {
		t.Fatalf("statuses stored for 1.2.0 = %v, want %v (#161)", phasesOf(got), want)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Epoch != got[0].Epoch || got[i].Seq != got[i-1].Seq+1 {
			t.Errorf("statuses not numbered in order: %+v", got)
		}
	}
}
