package reconcile

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NilsRuiz/orbit/agent/internal/state"
)

type fakeApplier struct {
	applied []string
	failOn  string
}

func (f *fakeApplier) Apply(_ context.Context, v string) error {
	f.applied = append(f.applied, v)
	if v == f.failOn {
		return errors.New("boom")
	}
	return nil
}

type fakeHealth struct {
	unhealthy string
	reason    string // why unhealthy is not healthy; empty: no reason given
}

func (f fakeHealth) Healthy(_ context.Context, v string) (bool, error) {
	if v == f.unhealthy && f.reason != "" {
		return false, errors.New(f.reason)
	}
	return v != f.unhealthy, nil
}

type memStore struct{ saved []state.State }

func (m *memStore) Save(s state.State) error { m.saved = append(m.saved, s); return nil }

type memReporter struct{ statuses []Status }

func (m *memReporter) Report(_ context.Context, s Status) error {
	m.statuses = append(m.statuses, s)
	return nil
}

func newTest(initial state.State, a *fakeApplier, h fakeHealth) (*Reconciler, *memReporter) {
	rep := &memReporter{}
	cfg := Config{NodeID: "sat-test", VerifyTimeout: 50 * time.Millisecond, VerifyInterval: 5 * time.Millisecond}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(cfg, initial, &memStore{}, a, h, rep, log), rep
}

func phases(rep *memReporter) []state.Phase {
	var out []state.Phase
	for _, s := range rep.statuses {
		out = append(out, s.Phase)
	}
	return out
}

func TestReconcile_HealthyUpgrade(t *testing.T) {
	a := &fakeApplier{}
	r, rep := newTest(state.State{Current: "1.0.0", Phase: state.PhaseIdle}, a, fakeHealth{})

	if err := r.Reconcile(context.Background(), Desired{Version: "1.1.0"}); err != nil {
		t.Fatal(err)
	}
	st := r.State()
	if st.Current != "1.1.0" || st.Previous != "1.0.0" || st.Phase != state.PhaseIdle {
		t.Fatalf("unexpected state: %+v", st)
	}
	want := []state.Phase{state.PhaseApplying, state.PhaseVerifying, state.PhaseIdle}
	if got := phases(rep); !equal(got, want) {
		t.Fatalf("phases = %v, want %v", got, want)
	}
}

func TestReconcile_UnhealthyRollsBack(t *testing.T) {
	a := &fakeApplier{}
	r, rep := newTest(state.State{Current: "1.0.0", Phase: state.PhaseIdle}, a, fakeHealth{unhealthy: "6.6.6"})

	if err := r.Reconcile(context.Background(), Desired{Version: "6.6.6"}); err != nil {
		t.Fatal(err)
	}
	st := r.State()
	if st.Current != "1.0.0" || st.Phase != state.PhaseRolledBack || st.LastFailed != "6.6.6" {
		t.Fatalf("unexpected state: %+v", st)
	}
	if last := a.applied[len(a.applied)-1]; last != "1.0.0" {
		t.Fatalf("last applied = %s, want rollback to 1.0.0", last)
	}
	if got := phases(rep); got[len(got)-1] != state.PhaseRolledBack {
		t.Fatalf("phases = %v", got)
	}

	// Same bad desired state again must not loop.
	n := len(a.applied)
	if err := r.Reconcile(context.Background(), Desired{Version: "6.6.6"}); err != nil {
		t.Fatal(err)
	}
	if len(a.applied) != n {
		t.Fatalf("agent retried a version that already failed")
	}
}

func TestReconcile_RollbackReportsWhyUnhealthy(t *testing.T) {
	h := fakeHealth{unhealthy: "6.6.6", reason: "deployment: 1 old replicas pending termination"}
	r, rep := newTest(state.State{Current: "1.0.0", Phase: state.PhaseIdle}, &fakeApplier{}, h)

	if err := r.Reconcile(context.Background(), Desired{Version: "6.6.6"}); err != nil {
		t.Fatal(err)
	}
	last := rep.statuses[len(rep.statuses)-1]
	want := "not healthy within 50ms: deployment: 1 old replicas pending termination"
	if last.Phase != state.PhaseRolledBack || last.Message != want {
		t.Fatalf("last status = %s %q, want rolled-back %q", last.Phase, last.Message, want)
	}
}

// flakyHealth says why the payload is not healthy, then fails like an API call near the
// deadline (seen on k3d: client-go's rate limiter refuses to wait past it).
type flakyHealth struct{ calls atomic.Int32 }

func (f *flakyHealth) Healthy(_ context.Context, _ string) (bool, error) {
	if f.calls.Add(1) <= 3 {
		return false, NotReady("deployment: 1 old replicas pending termination")
	}
	return false, errors.New("get ocirepositories payload/payload: client rate limiter Wait returned an error: rate: Wait(n=1) would exceed context deadline")
}

func TestReconcile_RollbackKeepsWhyNotReadyOverLaterErrors(t *testing.T) {
	rep := &memReporter{}
	cfg := Config{NodeID: "sat-test", VerifyTimeout: 100 * time.Millisecond, VerifyInterval: 5 * time.Millisecond}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &flakyHealth{}
	r := New(cfg, state.State{Current: "1.0.0", Phase: state.PhaseIdle}, &memStore{}, &fakeApplier{}, h, rep, log)

	if err := r.Reconcile(context.Background(), Desired{Version: "6.6.6"}); err != nil {
		t.Fatal(err)
	}
	if h.calls.Load() <= 3 {
		t.Fatalf("health checked %d times: the test needs errors after the not-ready reasons", h.calls.Load())
	}
	last := rep.statuses[len(rep.statuses)-1]
	want := "not healthy within 100ms: deployment: 1 old replicas pending termination"
	if last.Message != want {
		t.Fatalf("rollback message = %q, want %q", last.Message, want)
	}
}

func TestReconcile_RollbackReportsAnErrorWhenNoReason(t *testing.T) {
	h := fakeHealth{unhealthy: "6.6.6", reason: "list deployments: connection refused"} // a plain error
	r, rep := newTest(state.State{Current: "1.0.0", Phase: state.PhaseIdle}, &fakeApplier{}, h)
	if err := r.Reconcile(context.Background(), Desired{Version: "6.6.6"}); err != nil {
		t.Fatal(err)
	}
	if last := rep.statuses[len(rep.statuses)-1]; last.Message != "not healthy within 50ms: list deployments: connection refused" {
		t.Fatalf("rollback message = %q", last.Message)
	}
}

func TestReconcile_ApplyErrorRollsBack(t *testing.T) {
	a := &fakeApplier{failOn: "2.0.0"}
	r, _ := newTest(state.State{Current: "1.0.0", Phase: state.PhaseIdle}, a, fakeHealth{})

	if err := r.Reconcile(context.Background(), Desired{Version: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	if st := r.State(); st.Current != "1.0.0" || st.Phase != state.PhaseRolledBack {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestResume_InterruptedTransitionRollsBack(t *testing.T) {
	a := &fakeApplier{}
	r, _ := newTest(state.State{Current: "1.0.0", Pending: "1.1.0", Phase: state.PhaseVerifying}, a, fakeHealth{})

	if err := r.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := r.State(); st.Current != "1.0.0" || st.Phase != state.PhaseRolledBack || st.Pending != "" {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestReconcile_NoopWhenAlreadyCurrent(t *testing.T) {
	a := &fakeApplier{}
	r, rep := newTest(state.State{Current: "1.0.0", Phase: state.PhaseIdle}, a, fakeHealth{})

	if err := r.Reconcile(context.Background(), Desired{Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if len(a.applied) != 0 || len(rep.statuses) != 0 {
		t.Fatal("expected no-op")
	}
}

func equal(a, b []state.Phase) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestReconcile_CountsRollbacks(t *testing.T) {
	a := &fakeApplier{}
	r, _ := newTest(state.State{Current: "1.0.0", Phase: state.PhaseIdle}, a, fakeHealth{unhealthy: "6.6.6"})

	if err := r.Reconcile(context.Background(), Desired{Version: "6.6.6"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Reconcile(context.Background(), Desired{Version: "1.1.0"}); err != nil {
		t.Fatal(err)
	}
	if got := r.Rollbacks(); got != 1 {
		t.Fatalf("Rollbacks() = %d, want 1 (a healthy update is not one)", got)
	}

	// A transition interrupted by a reboot is rolled back at boot: counted too.
	r2, _ := newTest(state.State{Current: "1.0.0", Pending: "1.1.0", Phase: state.PhaseVerifying}, &fakeApplier{}, fakeHealth{})
	if err := r2.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r2.Rollbacks(); got != 1 {
		t.Fatalf("Rollbacks() after Resume = %d, want 1", got)
	}
}

// probeHealth reports healthy, recording what InFlightSince said during the check.
type probeHealth struct {
	r    *Reconciler
	seen *time.Time
}

func (p probeHealth) Healthy(context.Context, string) (bool, error) {
	*p.seen = p.r.InFlightSince()
	return true, nil
}

func TestReconcile_InFlightSinceCoversTheCallOnly(t *testing.T) {
	var seen time.Time
	h := probeHealth{seen: &seen}
	rep := &memReporter{}
	cfg := Config{NodeID: "sat-test", VerifyTimeout: time.Second, VerifyInterval: 5 * time.Millisecond}
	r := New(cfg, state.State{Current: "1.0.0", Phase: state.PhaseIdle}, &memStore{}, &fakeApplier{}, h, rep,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.r = r
	r.health = h

	if !r.InFlightSince().IsZero() {
		t.Fatal("InFlightSince() is set before any call")
	}
	before := time.Now()
	if err := r.Reconcile(context.Background(), Desired{Version: "1.1.0"}); err != nil {
		t.Fatal(err)
	}
	if seen.Before(before) || seen.After(time.Now()) {
		t.Fatalf("InFlightSince() during the call = %v, want the call's start (after %v)", seen, before)
	}
	if !r.InFlightSince().IsZero() {
		t.Fatalf("InFlightSince() = %v after the call, want zero", r.InFlightSince())
	}
}

// Each transition takes the next sequence of the state's epoch, persisted with the state,
// and its status carries both: the hub orders the agent's messages by them (ADR-0015).
func TestReconcile_StatusesAreNumbered(t *testing.T) {
	a := &fakeApplier{}
	store := &memStore{}
	rep := &memReporter{}
	cfg := Config{NodeID: "sat-test", VerifyTimeout: 50 * time.Millisecond, VerifyInterval: 5 * time.Millisecond}
	r := New(cfg, state.State{Current: "1.0.0", Phase: state.PhaseIdle, Epoch: "e1", Seq: 4}, store, a, fakeHealth{}, rep,
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	if err := r.Reconcile(context.Background(), Desired{Version: "1.1.0"}); err != nil {
		t.Fatal(err)
	}
	for i, s := range rep.statuses {
		if s.Epoch != "e1" || s.Seq != int64(5+i) {
			t.Errorf("status %d (%s): epoch %q seq %d, want e1 and %d", i, s.Phase, s.Epoch, s.Seq, 5+i)
		}
	}
	if st := r.State(); st.Seq != 7 || st.Epoch != "e1" {
		t.Errorf("state = %+v, want seq 7 in epoch e1", st)
	}
	if last := store.saved[len(store.saved)-1]; last.Seq != 7 {
		t.Errorf("last saved state = %+v, want seq 7 persisted", last)
	}
}
