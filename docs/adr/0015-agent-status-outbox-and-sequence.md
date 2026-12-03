# ADR-0015: The agent keeps its statuses in an outbox; the hub orders them by agent sequence

- **Status**: Proposed
- **Date**: 2026-12-03

## Context

The agent publishes a status event at each transition (`applying`, `verifying`, `idle`,
`rolled-back`) to the hub's `ORBIT_STATUS` stream, and waits 5 s for the acknowledgement.
On failure it logs a warning and drops the status; heartbeats (every 10 s, core NATS,
fire-and-forget) carry its version and phase, not its reasons.

The Phase 5 chaos experiments (`docs/chaos/2026-12-link-chaos.md`) and postmortem showed
the cost:

- **A result reached during a cut is lost** (E4, #161): the agent's `healthy` or
  `rolled-back`, and the reason that goes with a rollback, never reach the hub.
- **On a slow link, the agent reports failures that did not happen and waits for them**
  (E2, #159): 4 of 6 acknowledgements arrived after 5 s, the hub stored all 6, and each
  transition was held 5 s.

Keeping statuses and sending them late raises an ordering problem. The operator judges a
message's freshness by the hub's clock (reception time): a `verifying` replayed after a
cut would arrive after a heartbeat already saying `idle`, and overwrite it. Since
ADR-0014, it would even count as "heard from after the deadline" while still verifying,
which makes a node `Stuck`.

## Decision

1. **The agent numbers its states.** Each transition increments a sequence `seq`,
   persisted with the A/B state, under an `epoch`: a random identifier created with the
   state file. Statuses and heartbeats carry both.
2. **The agent keeps its statuses in an outbox until the hub acknowledges them.** A
   transition appends its status to a persisted outbox and returns at once; a sender
   publishes the outbox in order, retrying with backoff (1 s to 30 s), with a JetStream
   `Nats-Msg-Id` of `<node>-<epoch>-<seq>` so a retried publish is stored once. The
   outbox is bounded (64): on overflow the oldest status is dropped, never the latest.
3. **The hub orders an agent's messages by its sequence, not by reception time.** A
   status or heartbeat whose `seq` is lower than the last one applied, in the same epoch,
   only counts as contact. A new epoch (a reinstalled node, its state file gone) starts
   over. Messages without a sequence (agents before this change) keep the reception-time
   rule, so the operator can be upgraded before the agents.

## Alternatives considered

- **JetStream on the leaf node, a local stream sourced into the hub's** (the agent README's
  first idea): store-and-forward by NATS itself, but JetStream on every satellite (memory,
  a domain per leaf, more to operate) for a few messages an hour; and it does not solve
  the ordering against heartbeats either.
- **Order by the agent's clock** (`time` in each message): edge clocks drift and jump
  (no NTP while out of range); a sequence cannot go backwards.
- **Only make the publish asynchronous** (fixes #159 alone): still loses the results of
  #161.

## Consequences

- ➕ A result reached out of range reaches the hub when the node is back, with its reason;
  a transition never waits for the network.
- ➕ A late message can no longer move a node's state backwards on the hub.
- ➖ A persisted outbox to maintain: written at each transition (a few an hour), read at
  start. Mitigation: same atomic write as the A/B state; bounded size.
- ➖ After a cut longer than JetStream's duplicate window (2 min), a publish whose
  acknowledgement was lost may be stored twice: the copy carries the same sequence, so
  applying it again changes nothing; only the status-messages counter sees it twice.
- ➖ The `EdgeNode` status gains two fields (`agentEpoch`, `observedAgentSeq`): a CRD
  change, additive.
