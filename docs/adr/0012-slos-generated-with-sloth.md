# ADR-0012: SLOs and burn-rate alerts generated with the Sloth CLI

- **Status**: Accepted
- **Date**: 2026-12-02

## Context

Phase 4 defines Orbit's SLOs (#129) on the fleet's metrics, which the operator exports
(ADR-0011): updates never brick a node, desired-state delivery, status ingestion. An SLO
needs, per objective, error ratios over many windows (5 min to 30 days), the error budget,
and multi-window multi-burn-rate alerts (Google's *SRE Workbook*): a page when the budget
would last about two days, a ticket when about ten. That is a dozen recording rules and
two alerts per SLO, easy to get subtly wrong by hand.

Constraints: one small hub node (ADR-0005), already holding ~1.1 GB of monitoring; rules
reviewed in pull requests like the rest of the cluster state (ADR-0003); the hub lives for
a session, so whatever runs on it starts from nothing each time.

## Decision

SLOs are written as Sloth specs (`PrometheusServiceLevel`) in `gitops/platform/slos/`, and
the Sloth CLI, pinned (v0.16.0), generates the `PrometheusRule` files committed next to
them. CI regenerates them and fails on any difference; Flux applies the generated rules.

## Alternatives considered

- **Sloth's Kubernetes controller**, generating rules in the cluster from the specs: one
  more pod on a full hub, and the rules that actually run are not in Git nor reviewed.
- **Pyrra**, an SLO controller with a web UI: same cost on the hub, plus a UI the Grafana
  dashboards (#130) already cover.
- **Hand-written rules**: no tool, but many PromQL expressions per SLO to keep consistent;
  a mistake in one window silently breaks an alert.

## Consequences

- ➕ Nothing more runs on the hub: the output is plain `PrometheusRule`, loaded by the
  Prometheus Operator already there.
- ➕ The rules that page are in Git and reviewed; the CI check makes the spec the single
  source.
- ➕ Standard, well-known alert design (burn rates over paired long and short windows).
- ➖ A generation step to remember. Mitigated by a `make` target and the CI check, which
  names the command to run.
- ➖ A dependency (Sloth CLI) in CI and for contributors. Mitigated: pinned, checksum
  verified, run from its container image as well; the generated rules do not depend on it
  at run time, so dropping Sloth later keeps them working.
- ➖ Low traffic: the demo fleet produces few events, so error ratios are noisy and a
  single stuck node burns a 99.9 % budget at once. Accepted and documented with the SLOs:
  it is the honest reading of a small fleet, not a reason to loosen the objectives.
