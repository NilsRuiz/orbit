# ADR-0011: Fleet telemetry derived on the hub by the operator

- **Status**: Proposed
- **Date**: 2026-12-01

## Context

Phase 4 adds SLOs, alerts and dashboards (#127). Prometheus pulls metrics; the constraints
of the fleet work against pulling them from the satellites:

- **Satellites are often out of range** (ADR-0002). A scrape that fails is
  indistinguishable from a satellite that is down, and an orbit's gap leaves holes in every
  series.
- **No inbound path to a satellite.** Each edge cluster opens one outbound leaf connection
  to the hub, authenticated per node (ADR-0010). Exposing a metrics port to the hub would
  add an inbound path, a firewall rule and a credential per node.
- **The hub already knows the fleet's state.** Agents send heartbeats and status events
  (`ORBIT_STATUS`, durable on JetStream); the operator ingests them into EdgeNodes and
  Rollouts (ADR-0007, ADR-0008). Updates' outcomes, versions, reachability and delivery
  times are all visible there.
- **Small edge nodes** (`e2-small`, ~2 GB): a Prometheus per satellite would cost memory
  the payload needs.

## Decision

The operator exports the fleet's metrics, computed from the heartbeats and status events
it ingests, and the hub's Prometheus scrapes the operator alone. Agents expose `/metrics`
and `/healthz` on their own node, for their probes and local debugging (#101), not for
the hub.

## Alternatives considered

- **Hub Prometheus scrapes each agent**, through the leaf link or a per-node endpoint:
  lost because satellites out of range turn into scrape failures and gaps, and it needs an
  inbound path and credential per node.
- **Prometheus agent on each satellite with `remote_write` to the hub**, buffering while
  out of range: the right shape for raw edge metrics, but it costs memory on small nodes,
  a write endpoint on the hub, and a credential per node, for data the hub mostly already
  has. Kept as the way to bring edge-only metrics (payload availability) later.
- **Metrics over NATS**, agents publishing samples on JetStream for a hub-side exporter: no
  new path, but a custom metrics pipeline to build and maintain, duplicating what status
  events already carry.

## Consequences

- ➕ One scrape target, always reachable: a satellite out of range is a known state in a
  gauge, not a failed scrape.
- ➕ No new path, port or credential to the satellites.
- ➕ The SLIs (updates ending healthy, desired-state delivery, status ingestion) are
  measured where the decisions are made.
- ➖ The hub sees what agents report, not the satellite itself: CPU, memory or the
  payload's own health on a node are not on the hub. Mitigated by the status events'
  content (phase, reason) and the local `/metrics`; a payload availability SLO waits for
  edge metrics to travel to the hub (`remote_write` above).
- ➖ Metrics lag the satellite by the link: an event reported after a gap is counted when
  it arrives. Counters stay correct (status events are durable and ordered per node); the
  SLO windows (hours to 30 days) are much longer than an orbit's gap.
- ➖ The operator gains a responsibility. Mitigated by keeping the metrics a side effect of
  ingestion (no extra NATS reads) with low-cardinality labels.
