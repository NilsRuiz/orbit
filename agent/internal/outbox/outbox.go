// Package outbox keeps the agent's status events until the hub has acknowledged them
// (ADR-0015). A transition queues its status and returns at once; Run publishes the queue
// in order, retrying with backoff while the link is down or slow. The queue is persisted:
// a restart, or a reboot out of range, loses nothing.
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/NilsRuiz/orbit/agent/internal/reconcile"
)

// Defaults of Outbox's tunables.
const (
	DefaultMax        = 64
	DefaultMinBackoff = time.Second
	DefaultMaxBackoff = 30 * time.Second
	DefaultWarnAfter  = time.Minute
)

// Outbox is a reconcile.Reporter that queues statuses and delivers them through next.
type Outbox struct {
	// Max is the queue's bound: beyond it the oldest status is dropped, never the latest.
	Max int
	// MinBackoff and MaxBackoff bound the wait between two failed attempts (doubling).
	MinBackoff, MaxBackoff time.Duration
	// WarnAfter is how long a status may wait before the agent warns, once.
	WarnAfter time.Duration

	path string
	next reconcile.Reporter
	log  *slog.Logger
	wake chan struct{}

	mu sync.Mutex
	q  []reconcile.Status
}

// Open loads the queue persisted in dir (empty on first use). next sends one status to the
// hub and returns once it is acknowledged, or with an error.
func Open(dir string, next reconcile.Reporter, log *slog.Logger) (*Outbox, error) {
	o := &Outbox{
		Max: DefaultMax, MinBackoff: DefaultMinBackoff, MaxBackoff: DefaultMaxBackoff, WarnAfter: DefaultWarnAfter,
		path: filepath.Join(dir, "outbox.json"), next: next, log: log, wake: make(chan struct{}, 1),
	}
	b, err := os.ReadFile(o.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read outbox: %w", err)
	default:
		if err := json.Unmarshal(b, &o.q); err != nil {
			return nil, fmt.Errorf("decode outbox: %w", err)
		}
	}
	if len(o.q) > 0 {
		o.log.Info("statuses waiting for the hub", "count", len(o.q), "from_seq", o.q[0].Seq)
		o.signal()
	}
	return o, nil
}

// Report queues s and returns at once. An error means s could not be persisted.
func (o *Outbox) Report(_ context.Context, s reconcile.Status) error {
	o.mu.Lock()
	o.q = append(o.q, s)
	if over := len(o.q) - o.Max; over > 0 {
		o.log.Warn("status outbox full, dropping the oldest", "dropped", over, "max", o.Max, "oldest_seq", o.q[0].Seq)
		o.q = append([]reconcile.Status(nil), o.q[over:]...)
	}
	err := o.saveLocked()
	o.mu.Unlock()
	o.signal()
	return err
}

// Len is the number of statuses not yet acknowledged by the hub.
func (o *Outbox) Len() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.q)
}

// Run delivers the queue in order until ctx is done.
func (o *Outbox) Run(ctx context.Context) {
	backoff := o.MinBackoff
	var failingSince time.Time // first failed attempt for the head, zero if none
	warned := false
	for {
		s, ok := o.head()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-o.wake:
				continue
			}
		}
		err := o.next.Report(ctx, s)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			if !failingSince.IsZero() {
				o.log.Info("status delivered late", "seq", s.Seq, "phase", s.Phase, "waited", time.Since(failingSince).Round(time.Second))
			}
			o.done(s)
			backoff, failingSince, warned = o.MinBackoff, time.Time{}, false
			continue
		}
		if failingSince.IsZero() {
			failingSince = time.Now()
		}
		if !warned && time.Since(failingSince) >= o.WarnAfter {
			// Once per stuck head: out of range this is expected, and says so.
			o.log.Warn("statuses waiting for the hub, still retrying", "count", o.Len(), "seq", s.Seq, "phase", s.Phase, "err", err)
			warned = true
		} else {
			o.log.Debug("status not delivered, retrying", "seq", s.Seq, "err", err, "retry", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, o.MaxBackoff)
	}
}

func (o *Outbox) head() (reconcile.Status, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.q) == 0 {
		return reconcile.Status{}, false
	}
	return o.q[0], true
}

// done removes s once delivered. It may already be gone: dropped by an overflow while it
// was being sent.
func (o *Outbox) done(s reconcile.Status) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, q := range o.q {
		if q.Epoch == s.Epoch && q.Seq == s.Seq {
			o.q = append(o.q[:i:i], o.q[i+1:]...)
			break
		}
	}
	if err := o.saveLocked(); err != nil {
		// Delivered but still on disk: sent again after a restart, the hub dedupes it.
		o.log.Warn("persist status outbox", "err", err)
	}
}

func (o *Outbox) signal() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// saveLocked writes the queue via a temp file + rename, as the A/B state.
func (o *Outbox) saveLocked() error {
	b, err := json.Marshal(o.q)
	if err != nil {
		return err
	}
	tmp := o.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("write outbox: %w", err)
	}
	if err := os.Rename(tmp, o.path); err != nil {
		return fmt.Errorf("write outbox: %w", err)
	}
	return nil
}
