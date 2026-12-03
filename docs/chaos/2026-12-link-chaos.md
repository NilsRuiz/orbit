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

### Baseline, clean link (2026-12-03 09:30 UTC)

The demo rollout 1.0.0 → 1.1.0: the canary verifies in ~10 s, the soak, the second node;
`Succeeded` ~40 s after the release. Deliveries: 1 under 1 s, 1 under 5 s.

### E1, orbits (09:33–09:49 UTC)

sat-1 orbiting from 09:33:44, sat-2 from 09:38:53 (4 min in range, 6 min out). Release
1.2.0 at 09:43:07, both out of range.

| Time (UTC) | Event |
|---|---|
| 09:43:07 | release 1.2.0; sat-1 out of range until 09:43:45, sat-2 since 09:42:53 |
| 09:43:45 | sat-1 back in range |
| 09:43:58 | sat-1 (the canary) `verifying`, 13 s after its return |
| 09:44:08 | sat-1 idle on 1.2.0: wave 0 `Succeeded` |
| 09:44:21 | **`OrbitDesiredDeliveryBudgetBurn` fires, `page` and `ticket`** |
| 09:44:28 | wave 1 starts (after the 20 s soak): desired state written for sat-2, out of range |
| 09:46:27 | gate timeout for sat-2: `Pending` (it never acknowledged), the rollout waits |
| 09:48:54 | sat-2 back in range |
| 09:48:59 | sat-2 `verifying`, 5 s after its return |
| 09:49:09 | rollout `Succeeded`, 6 min after the release |

Deliveries (`orbit_desired_delivery_seconds`): sat-1 in the 30–60 s bucket (~50 s: 38 s
waiting for its window), sat-2 in the 120–300 s bucket (~4 min 31 s).

| # | Hypothesis | Result |
|---|---|---|
| 1 | Out of range at the gate timeout: `Pending`, the rollout waits | ✅ sat-2 `Pending` at 09:46:27, no failure |
| 2 | `Succeeded`, no `Failed`/`Stuck`, no `RolloutHalted` | ✅ |
| 3 | The delivery SLO counts the late deliveries as bad | ✅, and **worse than expected**: 2 bad deliveries out of 4 in the last hour (50 %) **paged**. The burn-rate alert fired at both severities 13 s after the first late delivery. |
| 4 | No `EdgeNodeSilent` | ✅ |

**Finding E1-a: an orbit pages the on-call.** Two causes add up:

- **The SLI cannot tell "out of range" from "slow".** The delivery SLO is meant to count
  from a node's return in range (its spec says so), but the operator only knows a node
  left range after 2 × `contactInterval` (10 min). A shorter gap, the normal case of an
  orbit, counts from the wave start: a node out of range for 6 min is a 6 min delivery.
- **The burn-rate alerts assume traffic.** With a handful of deliveries an hour, one bad
  delivery is a 25–50 % error ratio, far above the page threshold (14.4 × 1 %). Sloth's
  multi-window alerts are designed for steady traffic; a small fleet releasing a few
  times a day needs a minimum event count, or longer windows.

The rollout itself behaved as designed; the monitoring did not: the page was false.
The page fired for **34 min** (09:44:30–10:18:30), the ticket for more than an hour
(still firing at 10:39).

### E2, degraded link (10:31–10:38 UTC)

`link-degrade 800ms 200ms 20%` on sat-1 and sat-2 at 10:31:48; release 1.3.0 at 10:36:58.
The leaves' RTT, as they measure it: 1.4–7.6 s (0.4–0.7 ms before).

| Time (UTC) | Event |
|---|---|
| 10:36:58 | release 1.3.0 |
| 10:37:04 | sat-1 `applying`: its status report **times out** (`context deadline exceeded`) |
| 10:37:09 | sat-1 `verifying`: its status report times out |
| 10:37:16 | sat-1 idle on 1.3.0, wave 0 `Succeeded` |
| 10:37:36 | wave 1 |
| 10:37:44–49 | sat-2 `applying`, `verifying`: both status reports time out |
| 10:37:52 | rollout `Succeeded`, 54 s after the release (40 s on a clean link) |

Counters over the release, read **2 min later** (a first reading 3 s after the end, before
Prometheus's next scrape, showed half of them: lesson kept for the next experiments): 2
deliveries, both under 15 s; 2 updates `succeeded`; **6 status messages ingested (`ok`) for
6 published**; 0 `invalid`.

| # | Hypothesis | Result |
|---|---|---|
| 1 | The leaf reconnects now and then | ❌ **better than expected**: no reconnection in 6 min; the pings tolerate 20 % loss |
| 2 | No `Reachable`/`Unreachable` flapping | ✅ |
| 3 | The release succeeds, deliveries under 30 s | ✅ succeeded in 54 s, both deliveries under 15 s |
| 4 | No status `invalid`; some lost while the leaf reconnects | ✅ 0 invalid, and **none lost**: no reconnection, and the late ones arrived |

**Finding E2-a: on a slow link, the agent reports failures that did not happen, and waits
for them.** The agent publishes each status to JetStream and waits **5 s** for the hub's
acknowledgement (`agent/internal/transport/nats.go`, `Report`). With a 1.4–7.6 s round
trip and retransmissions, 4 of 6 acknowledgements came too late: the agent logged `status
report failed`, yet the hub stored all 6. Two consequences:

- **false warnings**: on a slow link, the agent's log says statuses are lost when they are
  not, which misleads whoever reads it during an incident;
- **a slower update**: the report is part of each transition, before the agent acts
  (`agent/internal/reconcile/reconcile.go`), so each late acknowledgement held the update
  for 5 s.

The rollout was not affected. Had the link been cut instead of slow, the same timeout
would lose the status for real: the "status store-and-forward" gap of the agent README.

### E3, low bandwidth (10:39–10:43 UTC)

`link-throttle 8kbit` on sat-1 and sat-2 at 10:39:47; release 1.4.0 at 10:41:47. The
leaves' RTT: ~246 ms (0.3–0.6 ms before), the time to send their ping at 1 kB/s.

| Time (UTC) | Event |
|---|---|
| 10:41:47 | release 1.4.0 |
| 10:41:48–58 | sat-1 `applying`, `verifying`, healthy |
| 10:42:19 | wave 1; sat-2 `verifying` |
| 10:42:29 | rollout `Succeeded`, 42 s after the release |

Counters (read 30 s after the end): 2 deliveries, both under 1 s; 2 updates `succeeded`;
6 status messages `ok`; no leaf reconnection; no status report warning.

| # | Hypothesis | Result |
|---|---|---|
| 1 | Small messages pass, a little later | ✅ deliveries under 1 s |
| 2 | The leaf stays connected | ✅ no reconnection |
| 3 | The release succeeds, deliveries under 30 s | ✅ in 42 s, as on a clean link |

At 8 kbit/s Orbit's own traffic does not notice the limit: latency (E2), not bandwidth, is
what hurts it. The payload's image is pulled by the satellite from its registry, not
through this link; on a real satellite it would be, and it would dominate.

### E4, a cut while verifying (11:03–11:12 UTC)

Release 1.1.0 (a good version) at 11:03:37.1; the canary, sat-1, was `verifying` 0.2 s
later and its link was cut at 11:03:37.9, for 4 min.

| Time (UTC) | Where | Event |
|---|---|---|
| 11:03:37.3 | sat-1 | `applying`, then `verifying` 1.1.0: both statuses reach the hub |
| 11:03:37.9 | link | **cut** |
| 11:03:46.3 | sat-1 | **healthy on 1.1.0**; its status report times out (link cut) |
| 11:03:46–11:07:39 | hub | sat-1 shown `verifying`, `Reachable`, for 4 min |
| 11:05:38 | hub | 2 min after the acknowledgement: sat-1 `Stuck`; rollout **`Halted`** (`1 stuck past the timeout … 1 nodes reverted`): sat-1's desired state back to 1.4.0 |
| 11:06:02 | alerts | `RolloutHalted` pending, firing at 11:07:03 |
| 11:06:44 | alerts | **`OrbitUpdatesBrickBudgetBurn`, `page` and `ticket`**: updates-never-brick counts a bad update |
| 11:07:39 | link | restored |
| 11:07:47 | sat-1 | receives the reverted desired state: `applying` 1.4.0 |
| 11:07:52 | sat-1 | healthy on **1.4.0**: the healthy 1.1.0 is gone |

Counters: `orbit_node_updates_total{result="stuck"}` +1, 1 delivery (under 1 s). sat-1 has
no `RolledBack` Event: from the agent's side nothing failed. The rollout stays `Halted`
until a new release.

| # | Hypothesis | Result |
|---|---|---|
| 1 | The agent finishes its verification alone, healthy | ✅ healthy on 1.1.0 9 s after the cut |
| 2 | Its `healthy` status is lost; the hub sees it in progress and `Reachable` | ✅ shown `verifying` for 4 min |
| 3 | `Stuck` at 2 min, `Halted`, wave reverted; `RolloutHalted` and a bad update in updates-never-brick | ✅ all of it, and the SLO's burn-rate alert **paged** |
| 4 | Back in range, the node goes back to the old version | ✅ 1.4.0, 13 s after the restore |

**Finding E4-a: a link cut while a node verifies turns a good release into a halted one,
undoes a healthy update, and pages "updates brick nodes".** Three behaviours combine:

- **The node's result is lost**: the agent publishes its `healthy` status once, during the
  cut, and does not keep it (no store-and-forward).
- **The hub reads silence as "stuck"**: after acknowledging the run, a node that says
  nothing for 2 min is `Stuck`, counted as failed, whether it is broken or out of range.
  Out of range is only known after 10 min (2 × `contactInterval`), longer than the gate
  timeout (2 min).
- **The halt reverts the wave**: the node, healthy on the new version, is sent back to the
  old one when it returns.

Nothing was bricked, and the fleet ended on a known good version, but a good release was
lost, a satellite was updated twice for nothing, and the on-call was paged for a failure
that did not happen. On a real constellation, a contact window ending during a canary's
verification is ordinary.

### E5, hub failures mid-rollout (11:12–11:16 UTC)

**(a) The hub's NATS pod deleted** during the soak, right after wave 0 of release 1.2.0.

| Time (UTC) | Event |
|---|---|
| 11:12:37 | wave 0 done (sat-1 on 1.2.0); `nats-0` deleted |
| 11:12:48–49 | the old pod closes the leaf connections (graceful stop, 11 s) |
| 11:12:49–11:13:02 | each leaf redials every ~1.5 s (9 attempts) |
| 11:13:01 | the new `nats-0` ready, same volume |
| 11:13:02–04 | the three leaves reconnected: **~15 s without a hub** |
| 11:13:02 | wave 1 (the soak, due at 11:12:57, ended 5 s late) |
| 11:13:12 | rollout `Succeeded` |

Counters over the release: 2 deliveries, 2 updates `succeeded`, 6 status messages `ok`.

**(b) The operator's pod deleted** during the soak of release 1.3.0.

| Time (UTC) | Event |
|---|---|
| 11:14:31 | wave 0 done (sat-1 on 1.3.0); the operator's pod deleted |
| 11:14:32 | the new operator connected to NATS, controllers started |
| 11:14:53 | wave 1 |
| 11:14:57 | rollout `Succeeded` |

The new operator's counters start from zero: 1 delivery, 1 update `succeeded` (sat-2),
3 status messages. sat-1's update, reached before the restart, is not counted again.

| # | Hypothesis | Result |
|---|---|---|
| 1 | (a) reconnections, KV and stream survive, the rollout succeeds, no `HubNatsJetStreamDegraded`, statuses possibly lost | ✅, and **no status lost**: 6 of 6 |
| 2 | (b) the rollout resumes from its status; counters restart, nothing counted twice | ✅ resumed in under 1 s; sat-1 not counted twice, but **not counted at all**: the new process missed it |

(b) is the operator's documented trade-off: undercount, never count twice. The hypothesis
cites ADR-0011 for it; it is written in `operator/README.md` (Metrics). A restart during a
rollout drops the results already reached from the SLOs: harmless at this scale, worth
knowing when reading a budget.

## Findings

| Id | Finding | Impact | Issue |
|---|---|---|---|
| **E4-a** | A link cut while the canary verifies: its result is lost, the hub counts it `Stuck` after 2 min, halts a good release and reverts the healthy node | a good release lost, a node updated twice for nothing, a **false page** (updates-never-brick) | #157 |
| **E1-a** | An orbit gap (< 10 min) counts as a slow delivery, and the burn-rate alerts fire on a handful of events | a **false page** for 34 min, a ticket for over an hour | #158 |
| **E2-a** | On a slow link, the agent's 5 s status acknowledgement timeout logs failures that did not happen, and holds each transition 5 s | misleading logs; slower updates | #159 |

What held: rollouts wait for nodes out of range instead of failing them (E1), succeed on
a link with 1.4–7.6 s of RTT and 20 % loss without a single reconnection (E2) or at
8 kbit/s (E3), and survive a hub NATS or operator restart mid-rollout (E5). No experiment
bricked a node or left the fleet on an unknown version.

E4-a and E1-a share a root: **the hub cannot tell "out of range" from "slow" or "stuck"**
before 2 × `contactInterval`, while the gate timeout (2 min) and the delivery SLO's 30 s are
much shorter. E4-a is the subject of the Phase 5 postmortem:
[2026-12-03-cut-while-verifying](../postmortems/2026-12-03-cut-while-verifying.md) (#154).
