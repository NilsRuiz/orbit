# Chaos experiments: rollouts on bad links (Phase 5)

- **Issue**: #153. **Tooling**: `hack/k3d/fleet.sh` link commands ([ADR-0013](../adr/0013-link-chaos-with-tc-and-iptables.md)),
  `hack/chaos/timeline.sh`.
- **Rule**: each hypothesis is written and committed **before** its experiment runs; results
  are added afterwards, never the other way round. A confirmed hypothesis is a result too.
  Every result that contradicts a hypothesis gets an issue.

## Setup

The k3d fleet (`make fleet-up`): a hub cluster (NATS, the operator, Prometheus,
Alertmanager, Grafana) and three k3s satellites. The demo Fleet and Rollout
(`make fleet-demo-apply`, `hack/demo/`):

| Setting | Value | Where |
|---|---|---|
| Fleet `constellation-alpha` | sat-1, sat-2 (sat-3 is in beta, never touched) | `hack/demo/fleet.yaml` |
| Waves | 50 % (one canary), soak 20 s, then 100 % | `hack/demo/rollout.yaml` |
| Health gate | `maxFailurePercent: 0`, `timeout: 2m` | same |
| Agent verify window (dead man's switch) | 90 s | `gitops/apps/agent/deployment.yaml` |
| Agent heartbeat | every 10 s | agent default |
| `contactInterval` | 5 min: `Unreachable` after 10 min of silence | EdgeNode default |
| Leaf pings | every 10 s, stale after 3 missed | ADR-0006 |
| SLOs | updates-never-brick 99.9 %, desired-delivery 99 % within 30 s, status-ingestion 99.9 % | ADR-0012 |

What the operator does with a node during a wave (`operator/internal/rollout`):

- **Pending**: not reachable, or past the gate timeout without having acknowledged the run
  (it never received the version). Never counts as a failure.
- **Stuck**: past the gate timeout (2 min from the latest of the wave start, its return in
  range, its acknowledgement) **after acknowledging the run**. Counts as failed: the
  rollout halts and reverts the wave.
- The delivery SLO measures, for a node that is `Reachable` when its desired state is
  written, the time until the agent acknowledges it.

What is measured, for each experiment:

- a timeline sampled every 5 s (`hack/chaos/timeline.sh`): the Rollout's phase, wave and
  counts, each EdgeNode's version, phase and reachability, the alerts in Alertmanager;
- the operator's metrics in Prometheus: delivery latency, status messages, node updates;
- the leaf's RTT and connection events, and the agent's transitions.

## E1, orbits

**Setup.** sat-1 and sat-2 orbit: `link-flap UP=4m DOWN=6m`, started 5 min apart. A
release (1.0.0 → 1.1.0) starts while the canary is out of range. A 10 min cycle stays
under 2 × `contactInterval`: the nodes stay `Reachable` the whole time.

**Hypothesis.**

1. The desired state waits on the hub; the canary does not receive it during its gap. At
   the gate timeout it has not acknowledged the run: `Pending`, the rollout waits, nothing
   fails.
2. Back in range, the canary applies and verifies within its 4 min window, the gate
   promotes, and the second node does the same at its next window. The rollout ends
   `Succeeded`, with no `Failed` or `Stuck` node and no `RolloutHalted`.
3. **The delivery SLO counts these late deliveries as bad**: the nodes are `Reachable`
   when the desired state is written, and acknowledge it minutes later (> 30 s). Whether
   the SLO should count a node out of range is a question this experiment raises.
4. No `EdgeNodeSilent`: a 6 min gap is under 3 × `contactInterval`.

## E2, degraded link

**Setup.** `link-degrade DELAY=800ms JITTER=200ms LOSS=20%` on sat-1 and sat-2 (each
direction: ~1.6 s RTT, ~36 % of round trips lose a packet). A release once the link has
been degraded for 5 min.

**Hypothesis.**

1. The leaf reconnects now and then: three missed pings in a row are not rare at this
   loss rate. Each reconnection costs a few seconds.
2. No `Reachable`/`Unreachable` flapping: that takes 10 min of silence.
3. The release succeeds. Deliveries take a few seconds, mostly under 30 s: the delivery
   SLO stays within its objective.
4. No status message is rejected (`invalid`); some may be lost while the leaf reconnects
   (statuses are not buffered, agent README known gaps), recovered by the heartbeats.

## E3, low bandwidth

**Setup.** `link-throttle RATE=8kbit` (~1 kB/s) on sat-1 and sat-2, then a release.

**Hypothesis.**

1. The messages are small (a desired state, a heartbeat or a status: well under 1 kB):
   they pass, a little later.
2. The leaf stays connected; if it has to reconnect, its handshake (INFO, subscriptions)
   takes seconds, not minutes.
3. The release succeeds, deliveries under 30 s.

## E4, a cut while verifying

**Setup.** A release; as soon as the canary is `verifying`, its link is cut for 4 min
(longer than the 2 min gate timeout, shorter than the 10 min before `Unreachable`), then
restored.

**Hypothesis.** A good release is halted, and a healthy node is rolled back:

1. The agent finishes its verification alone, healthy, and is idle on the new version.
2. Its `healthy` status is published while the link is down, and lost (not buffered). The
   hub still sees the node as acknowledged and in progress, and `Reachable`.
3. 2 min after the acknowledgement, the node is `Stuck`: counted as failed, the rollout is
   `Halted`, the canary's desired state is reverted to the previous version.
   `RolloutHalted` fires, and the updates-never-brick SLO counts a bad update.
4. Back in range, the agent receives the reverted desired state and goes back to the old
   version, although the new one was healthy.

## E5, hub failures mid-rollout

**Setup.** During a rollout's soak between the two waves: (a) the hub's NATS pod is
deleted; (b) in a second run, the operator's pod is deleted.

**Hypothesis.**

1. (a) The leaves and the operator reconnect when NATS is back; the KV and the status
   stream survive on their volume; the rollout goes on and succeeds. `HubNatsJetStreamDegraded`
   does not fire (the outage is shorter than its 5 min `for`). Some statuses published
   during the outage may be lost, recovered by the heartbeats.
2. (b) The new operator resumes the rollout from its status and finishes it. Its counters
   restart from zero; results already reached are not counted twice (ADR-0011).

## Results

Filled in after each experiment.
