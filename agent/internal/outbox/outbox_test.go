package outbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/NilsRuiz/orbit/agent/internal/reconcile"
	"github.com/NilsRuiz/orbit/agent/internal/state"
)

// hub plays the next hop: it fails while down, and records what it acknowledged.
type hub struct {
	mu    sync.Mutex
	down  bool
	block chan struct{} // if set, each Report waits on it (a link that never answers)
	got   []int64
}

func (h *hub) Report(ctx context.Context, s reconcile.Status) error {
	if h.block != nil {
		select {
		case <-h.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return errors.New("link down")
	}
	h.got = append(h.got, s.Seq)
	return nil
}

func (h *hub) setDown(down bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.down = down
}

func (h *hub) acked() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.got)
}

func status(seq int64) reconcile.Status {
	return reconcile.Status{NodeID: "sat-1", Phase: state.PhaseApplying, Epoch: "e1", Seq: seq}
}

func open(t *testing.T, dir string, next reconcile.Reporter) *Outbox {
	t.Helper()
	o, err := Open(dir, next, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	o.MinBackoff, o.MaxBackoff = 10*time.Millisecond, 40*time.Millisecond
	return o
}

func run(t *testing.T, o *Outbox) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); o.Run(ctx) }()
	var once sync.Once
	stop = func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Statuses queued while the link is down are delivered in order once it is back.
func TestDeliversInOrderOnceTheLinkIsBack(t *testing.T) {
	h := &hub{down: true}
	o := open(t, t.TempDir(), h)
	run(t, o)
	for seq := int64(1); seq <= 3; seq++ {
		if err := o.Report(context.Background(), status(seq)); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(50 * time.Millisecond) // several failed attempts
	if got := h.acked(); len(got) != 0 || o.Len() != 3 {
		t.Fatalf("link down: acked %v, queued %d", got, o.Len())
	}
	h.setDown(false)
	eventually(t, "the queue delivered", func() bool { return o.Len() == 0 })
	if got := h.acked(); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Errorf("acked %v, want [1 2 3]", got)
	}
}

// Report never waits for the link (#159): a hub that never answers does not hold it.
func TestReportDoesNotWaitForTheLink(t *testing.T) {
	h := &hub{block: make(chan struct{})} // never closed: no acknowledgement ever
	o := open(t, t.TempDir(), h)
	run(t, o)
	start := time.Now()
	for seq := int64(1); seq <= 3; seq++ {
		if err := o.Report(context.Background(), status(seq)); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Errorf("3 reports took %s with a hub that never answers", took)
	}
}

// The queue survives a restart: statuses not yet acknowledged are sent by the next
// process, and nothing acknowledged is sent again.
func TestQueueSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	h := &hub{}
	o := open(t, dir, h)
	stop := run(t, o)
	if err := o.Report(context.Background(), status(1)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "seq 1 delivered", func() bool { return o.Len() == 0 })
	h.setDown(true)
	for seq := int64(2); seq <= 3; seq++ {
		if err := o.Report(context.Background(), status(seq)); err != nil {
			t.Fatal(err)
		}
	}
	stop()

	h.setDown(false)
	again := open(t, dir, h)
	if again.Len() != 2 {
		t.Fatalf("after restart: %d queued, want 2", again.Len())
	}
	run(t, again)
	eventually(t, "the rest delivered", func() bool { return again.Len() == 0 })
	if got := h.acked(); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Errorf("acked %v, want [1 2 3]", got)
	}
}

// Past its bound the queue drops its oldest statuses, never the latest result.
func TestBoundDropsTheOldest(t *testing.T) {
	h := &hub{down: true}
	o := open(t, t.TempDir(), h)
	o.Max = 3
	for seq := int64(1); seq <= 5; seq++ {
		if err := o.Report(context.Background(), status(seq)); err != nil {
			t.Fatal(err)
		}
	}
	h.setDown(false)
	run(t, o)
	eventually(t, "the queue delivered", func() bool { return o.Len() == 0 })
	if got := h.acked(); !slices.Equal(got, []int64{3, 4, 5}) {
		t.Errorf("acked %v, want [3 4 5]", got)
	}
}
