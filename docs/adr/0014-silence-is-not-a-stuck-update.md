# ADR-0014: A node silent since it acknowledged a run is pending, not stuck

- **Status**: Accepted
- **Date**: 2026-12-03

## Context

The health gate (ADR-0004, `operator/internal/rollout`) gives each node of a wave a
timeout (`healthGate.timeout`, 2–3 min). A node past it that acknowledged the run (its
agent adopted the `rolloutId`) and is not on the target is `Stuck`: counted as failed, it
halts the rollout and reverts the wave.

Chaos experiment E4 and its postmortem (`docs/postmortems/2026-12-03-cut-while-verifying.md`,
#157) showed what this does to a node that leaves range **after** acknowledging, while it
verifies: it ends healthy on its own, its result cannot reach the hub, and 2 min later the
hub declares it stuck, halts a good release, reverts the healthy node and pages.

The hub cannot tell a node out of range from a node that hangs: both are silent, and it
only knows a node is out of range after 2 × `contactInterval` (10 min by default, an orbit
on a real constellation), far longer than the gate timeout. What it can tell is whether it
**heard** from the node after the deadline: the agent sends a heartbeat every 10 s, from a
loop separate from the update, carrying its version, phase and `rolloutId`; the operator
writes the contact into `status.lastSeen`, at most a minute late.

## Decision

At its deadline, a node that acknowledged the run is **`Stuck` only if the hub heard from
it after the deadline** (`lastSeen` at or after the deadline) and it is still not on the
target: it runs, and does not converge. A node **silent** since before its deadline is
**`Pending`**: its outcome is unknown, and the gate waits for it, as for a node out of
range. When it is heard from again, its heartbeat decides: on the target, `Succeeded`;
rolled back, `Failed`; still not converged, `Stuck`.

## Alternatives considered

- **A longer gate timeout** (more than 2 × `contactInterval`): every genuinely stuck node
  would then hold a rollout for an orbit before halting it, and the timeout would have to
  follow each fleet's `contactInterval`.
- **The agent keeps its statuses until the hub acknowledges them** (#161, outbox): needed
  for the agent's reasons and events, but it does not fix the gate alone: the deadline
  still expires while the node is out of range. It also needs the hub to order replayed
  statuses by an agent sequence rather than by arrival. Left for later; this decision
  does not depend on it.
- **Never revert a node that might have succeeded**: the hub cannot know which; and the
  halt would still be wrong.

## Consequences

- ➕ A node out of range during its verification no longer halts a good release, reverts
  a healthy node or burns the updates-never-brick budget (#157).
- ➕ `Stuck` now means what the SLO says: a node that runs and does not converge.
- ➖ **A node that dies during its update** (no heartbeat at all) no longer halts the
  rollout after the gate timeout: the rollout waits for it, like any node out of range.
  Mitigation: a dead node cannot be updated further either; its silence fires
  `EdgeNodeSilent` (3 × `contactInterval` + 5 min); a version bad enough to kill its node
  shows on the other nodes of the wave, which are heard from. A node lost for good is
  deleted (`EdgeNodeSilent` runbook), and the rollout stops waiting.
- ➖ A genuinely stuck node that keeps sending heartbeats is detected up to a minute later
  than before (the `lastSeen` write budget).
- ➖ With several nodes in a wave, the gate can promote while one is silent, as it already
  does for nodes out of range: the next wave goes on the evidence of the nodes heard from.
