# Postmortem: a link cut while the canary verified halted a good release and undid it

- **Date**: 2026-12-03
- **Duration**: 11:03:37 → 11:07:52 UTC (link cut to the canary back on a known version);
  the rollout stayed halted until the next release, at 11:12:32.
- **Severity**: SEV-3. **Provoked**: chaos experiment E4 on the local k3d fleet (#153,
  [report](../chaos/2026-12-link-chaos.md), "E4"), not a
  production incident. Its hypothesis predicted it, step by step, before it ran.
- **Status**: Final
- Blameless: this document focuses on systems and processes, not people.

## Summary

The canary of a good release lost its link 0.7 s after it started verifying the new
version. It verified alone and was healthy 9 s later, but its result never reached the
hub. Two minutes after the canary had acknowledged the release, the hub counted it as
stuck, halted the rollout and reverted the canary's desired state. When the link came
back, the healthy canary went back to the old version, and the updates-never-brick SLO
paged the on-call for a failure that did not happen.

## Impact

- **A good release lost**: 1.1.0 was halted at its first wave and had to be released again.
- **A node updated twice for nothing**: sat-1 went 1.4.0 → 1.1.0 → 1.4.0.
- **A false page**: `OrbitUpdatesBrickBudgetBurn` at page and ticket, from 11:06:44. The
  SLO it guards, *updates never brick a node*, counted one bad update: 1 of 9 in its
  window, against an objective of 99.9 %. Its 30-day error budget was exhausted by an
  update that did not fail.
- `RolloutHalted` (ticket) from 11:07:03 until the next release.
- **Not affected**: no node was bricked or left on an unknown version; sat-2 (wave 1)
  never received 1.1.0; sat-3 (another constellation) was not involved.

## Timeline (UTC)

| Time | Where | Event |
|---|---|---|
| 11:03:37.1 | Git/hub | release 1.1.0 (`make fleet-release`): wave 0, sat-1 the canary |
| 11:03:37.3 | sat-1 | `applying`, then `verifying` 1.1.0; both statuses reach the hub: the canary has **acknowledged** the run |
| 11:03:37.9 | link | sat-1's link to the hub cut (experiment) |
| 11:03:46.3 | sat-1 | **healthy on 1.1.0**. Its status report times out (`context deadline exceeded`); the agent logs a warning and moves on |
| 11:03:46 → 11:07:39 | hub | sat-1 shown `verifying`, `Reachable`: no heartbeat arrives, but going `Unreachable` takes 10 min |
| 11:05:38 | operator | 2 min after the acknowledgement, the gate timeout: sat-1 `Stuck`, counted as failed. Rollout **`Halted`**: `wave 0 failed the health gate: 0 failed, 1 stuck past the timeout … 1 nodes reverted`. sat-1's desired state back to 1.4.0 |
| 11:06:02 | Prometheus | `RolloutHalted` pending |
| 11:06:44 | Alertmanager | **`OrbitUpdatesBrickBudgetBurn` firing, page and ticket** |
| 11:07:03 | Alertmanager | `RolloutHalted` firing |
| 11:07:39 | link | restored (experiment) |
| 11:07:47.7 | sat-1 | receives the reverted desired state: `applying` 1.4.0 |
| 11:07:52.8 | sat-1 | healthy on **1.4.0**: the healthy 1.1.0 is undone |
| 11:12:32 | Git/hub | next release (1.2.0): a new run; `RolloutHalted` resolves |

## Root cause

Three behaviours, each reasonable alone, combine:

1. **The agent does not keep its result.** It publishes each status once, waits 5 s for
   the hub's acknowledgement, and drops it on failure (`agent/internal/transport/nats.go`,
   `Report`; "status store-and-forward" in the agent README's known gaps). Its heartbeats
   would carry its version and phase, but none can cross a cut link either.
2. **The hub reads silence as "stuck".** A node that acknowledged a run and is not done
   when the gate timeout (2 min) expires is `Stuck`, counted as failed
   (`operator/internal/rollout`, `AtDeadline`). The operator only knows a node is out of
   range after 2 × `contactInterval` (10 min). Between 2 and 10 min of silence, a node out
   of range is indistinguishable from a node that hangs, and is treated as one.
3. **A halt reverts the whole wave.** The operator writes the previous version back for
   every node of the failed wave, including one that, unknown to it, succeeded.

The design anticipated the opposite timing: a node that leaves range **before**
acknowledging is `Pending` at the gate timeout, never failed (`AtDeadline`). The case of a
node leaving range **after** acknowledging, during its verification, was not covered.

Why the page: the updates-never-brick SLO defines *stuck* as its bad event. A stuck node
is a node whose outcome is unknown; the SLO reads it as a node bricked.

## What went well

- **The fleet ended on a known good version**: sat-1 only ever ran versions it had
  verified healthy.
- **The blast radius held**: the halt stopped at wave 0; wave 1 never started, and sat-2
  never received 1.1.0.
- **The hypothesis, written before the experiment, predicted every step**: the behaviour
  follows from the code, and the experiment tooling (#151, `hack/chaos/timeline.sh`)
  made it visible to the second.
- The `RolloutHalted` runbook leads to the gate's message, which names the cause class
  (`1 stuck past the timeout`).

## What went wrong

- A healthy update was undone, and its release lost.
- The on-call was paged for a brick that did not happen, and the SLO budget was spent on it.
- For 4 min the hub displayed sat-1 as `verifying` and `Reachable`: a view that looked
  live and was 4 min old, with nothing to tell it apart.
- The `RolloutHalted` runbook says *stuck … look at the node*: it does not say that a
  stuck node may just be out of range, nor that its result may arrive later.

## Where we got lucky

- **The release was good.** Had it been bad, the node would have rolled back by itself,
  and the revert would have done no harm. The incident only hurts good releases.
- **The cut came after the acknowledgement.** 0.7 s earlier, the canary would have
  missed the release, been `Pending` at the gate timeout, and the rollout would have waited
  for it without failing anything.
- **The cut lasted 4 min.** Under 2 min, the result would have arrived in time; over 10
  min, the node would have become `Unreachable`, hence `Pending`. The incident lives in the
  window between the gate timeout and 2 × `contactInterval`, which on a real constellation
  (contact gaps of tens of minutes, `contactInterval` of an orbit) is wide.

## Action items

| Action | Type | Owner | Ticket |
|---|---|---|---|
| The gate does not count an acknowledged node that went silent as `Stuck` before it is heard from again or becomes `Unreachable` (needs an ADR: what the gate does with "unknown") | prevent | Orbit maintainers | #157 |
| The agent keeps its statuses until the hub acknowledges them, and reports its last result once back in range | prevent | Orbit maintainers | #161 |
| updates-never-brick counts confirmed failures, not unknown outcomes: a `Stuck` node is not a bricked one | detect | Orbit maintainers | #162 |
| The `RolloutHalted` runbook: a stuck node may be out of range; check its last contact before releasing again (done in this postmortem's PR) | mitigate | Orbit maintainers | #154 |
| The agent's 5 s status timeout logs failures that did not happen on a slow link (seen in E2, same code path) | detect | Orbit maintainers | #159 |
