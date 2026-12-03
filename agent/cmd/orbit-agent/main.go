// orbit-agent runs on every edge node. It watches the node's desired state, converges the
// payload to it, and rolls back locally if the new version is not healthy in time.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NilsRuiz/orbit/agent/internal/config"
	"github.com/NilsRuiz/orbit/agent/internal/obs"
	"github.com/NilsRuiz/orbit/agent/internal/outbox"
	"github.com/NilsRuiz/orbit/agent/internal/payload"
	"github.com/NilsRuiz/orbit/agent/internal/reconcile"
	"github.com/NilsRuiz/orbit/agent/internal/state"
	"github.com/NilsRuiz/orbit/agent/internal/transport"
)

func main() {
	if err := run(); err != nil {
		slog.Error("agent stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	log := newLogger(cfg.LogLevel).With("node", cfg.NodeID)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := state.NewStore(cfg.StateDir)
	if err != nil {
		return err
	}
	st, err := store.Load(cfg.InitialVersion)
	if err != nil {
		return err
	}
	log.Info("starting", "current", st.Current, "phase", st.Phase)

	nc, err := transport.Connect(cfg.NATSURL, cfg.NodeID, cfg.NATSCredsFile, cfg.JetStreamDomain, log)
	if err != nil {
		return err
	}
	defer nc.Close()

	drv, err := newDriver(cfg, log)
	if err != nil {
		return err
	}
	// Statuses wait in a persisted outbox until the hub acknowledges them (ADR-0015): a
	// transition never waits for the link, and a result reached out of range is not lost.
	statuses, err := outbox.Open(cfg.StateDir, nc, log)
	if err != nil {
		return err
	}
	go statuses.Run(ctx)
	rec := reconcile.New(reconcile.Config{
		NodeID:         cfg.NodeID,
		VerifyTimeout:  cfg.VerifyTimeout,
		VerifyInterval: time.Second,
	}, st, store, drv, drv, statuses, log)

	// Probes answer from here on; NATS connects in the background (RetryOnFailedConnect).
	srv := &obs.Server{Source: rec, Outbox: statuses, HeartbeatEvery: cfg.HeartbeatInterval, VerifyTimeout: cfg.VerifyTimeout}
	errc := make(chan error, 1)
	go func() {
		err := srv.Run(ctx, cfg.HTTPAddr, log)
		if err != nil {
			log.Error("health and metrics endpoints stopped", "err", err)
		}
		errc <- err
	}()

	// Finish any transition interrupted by a crash/reboot before accepting new work.
	if err := rec.Resume(ctx); err != nil {
		return err
	}
	// Re-assert the known-good version: the payload source may have been recreated from Git
	// with its initial tag (ssa: IfNotPresent, ADR-0009) while the agent was down.
	if cfg.Payload == config.PayloadK3s {
		if err := drv.Apply(ctx, rec.State().Current); err != nil {
			return fmt.Errorf("re-assert payload %s: %w", rec.State().Current, err)
		}
	}

	go heartbeat(ctx, nc, rec, srv, cfg.NodeLabels, cfg.HeartbeatInterval, log)
	// Ready once local start-up is done. Watching the desired state waits for the hub's
	// bucket, so for the link: a satellite out of range is not unready.
	srv.SetReady()

	desired, err := nc.WatchDesired(ctx)
	if err != nil {
		return err
	}
	for d := range desired {
		if err := rec.Reconcile(ctx, d); err != nil && ctx.Err() == nil {
			log.Error("reconcile failed", "err", err)
		}
	}
	log.Info("shutting down")
	stop()
	return <-errc
}

// driver applies payload versions and checks their health.
type driver interface {
	reconcile.Applier
	reconcile.HealthChecker
}

func newDriver(cfg config.Config, log *slog.Logger) (driver, error) {
	if cfg.Payload == config.PayloadK3s {
		k, err := payload.NewK3s(cfg.PayloadNamespace, cfg.PayloadName)
		if err != nil {
			return nil, fmt.Errorf("k3s payload driver: %w", err)
		}
		log.Info("payload driver", "driver", cfg.Payload, "namespace", cfg.PayloadNamespace, "name", cfg.PayloadName)
		return k, nil
	}
	log.Info("payload driver", "driver", cfg.Payload, "badVersions", cfg.SimBadVersions)
	return payload.Sim{ApplyDelay: 2 * time.Second, BadVersions: cfg.SimBadVersions}, nil
}

// heartbeat sends the node's state every interval. Each tick is a liveness beat, sent or
// not: out of range, the loop is still alive.
func heartbeat(ctx context.Context, nc *transport.NATS, rec *reconcile.Reconciler, srv *obs.Server, labels map[string]string, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			srv.Beat()
			st := rec.State()
			hb := transport.Heartbeat{Current: st.Current, Phase: string(st.Phase), RolloutID: st.RolloutID, Labels: labels,
				Epoch: st.Epoch, Seq: st.Seq}
			if err := nc.Heartbeat(hb); err != nil {
				log.Debug("heartbeat not sent", "err", err)
			}
		}
	}
}

func newLogger(level string) *slog.Logger {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		l = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l}))
}
