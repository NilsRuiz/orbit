# HubNatsJetStreamDegraded

**Severity**: page. **Rule**: `gitops/platform/slos/alerts/orbit.yaml`.

## What does this alert mean?

For 5 minutes, the hub's NATS was not scraped (its pod or exporter down), or its JetStream
is disabled. JetStream holds the desired states (KV `orbit-desired`) and the nodes'
statuses (stream `ORBIT_STATUS`, ADR-0002).

Impact: **no release can happen** (no desired state to write or watch), and the hub stops
learning what nodes do. Nodes keep running their current version, and roll back on their
own if needed: nothing is bricked, the fleet is frozen.

## How do I confirm it?

```bash
kubectl -n nats get pods                             # nats-0: Running, 3/3?
kubectl -n nats logs nats-0 -c nats --tail=50        # JetStream errors, storage full
kubectl -n flux-system get helmrelease -n nats nats  # an upgrade failing?
kubectl -n operator-system logs deploy/operator-controller-manager --tail=50 | grep -i nats
```

In Prometheus: `up{job="nats/nats"}`, `nats_server_jetstream_disabled`.

## How do I mitigate it?

1. **The pod is not running**: its events (`kubectl -n nats describe pod nats-0`). On the
   spot node of the GKE hub, a preemption reschedules it; wait for it to come back.
2. **JetStream disabled or failing**: usually storage (the logs say so). JetStream's data
   is on the pod's volume: check its space.
3. **A bad change from Git** (`gitops/platform/nats-hub`): revert the PR; Flux applies it.

Once NATS is back, the operator and the agents reconnect on their own (they retry
forever) and the status stream's backlog is ingested.

## How do I escalate?

If JetStream's data is lost, the operator recreates the bucket and the stream it owns.
Rollouts in progress write their nodes' desired states again at their next reconcile;
nodes of finished rollouts find no desired state and keep their version (their state is
on their disk). Record it in a postmortem.
