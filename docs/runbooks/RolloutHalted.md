# RolloutHalted

**Severity**: ticket. **Rule**: `gitops/platform/slos/alerts/orbit.yaml`.

## What does this alert mean?

A Rollout failed its health gate and stopped (`phase: Halted`). **Nothing is broken**: the
nodes of the failed wave rolled back by themselves (dead man's switch, ADR-0004), the
operator reverted that wave's desired state, and later waves never received the version.
The fleet runs the previous version and waits for a release that fixes it.

## How do I confirm it?

```bash
kubectl get rollout <rollout> -o wide
kubectl get rollout <rollout> -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
# wave 1 failed the health gate: 1 failed, 0 stuck past the timeout, ...
kubectl get edgenodes                               # the failed nodes: rolled-back
kubectl describe edgenode <node>                    # Event RolledBack, with the agent's reason
```

Messages and Events count waves from 1; the `Wave` column (`status.currentWave`) is the
wave's index, from 0: `Wave 0` is the message's "wave 1", the canary.

- **`failed`**: the node rolled back: the version is unhealthy (the Event says why, e.g.
  the Deployment never became ready).
- **`stuck past the timeout`**: the node acknowledged the version but neither converged nor
  rolled back in time. That one also burns the `updates-never-brick` SLO: look at the node
  (`EdgeNodeSilent` runbook, agent logs).
  - **A silent node is not stuck** (ADR-0014, since #157): a node that left range while
    it applied or verified is `Pending`, and the rollout waits for its next heartbeat. A
    stuck node was heard from after its timeout: its agent runs and does not converge.
    Before #157 a node out of range was counted stuck and its healthy update reverted
    (postmortem `docs/postmortems/2026-12-03-cut-while-verifying.md`).

## How do I mitigate it?

**Release a good version, through a pull request** on `gitops/fleets/dev/rollout.yaml`
(`gitops/README.md`, "Releasing on the cloud fleet"): a new run starts from the first wave.

- Never `kubectl edit` the Rollout: Flux puts Git's version back.
- Re-releasing the same bad version does nothing: the agents remember it failed.

## How do I escalate?

If good versions also halt, the gate may be wrong rather than the version: compare the
agents' verify window (`ORBIT_VERIFY_TIMEOUT`, 90 s on edge clusters) with the Rollout's
`healthGate.timeout` (3 min), and the payload's health on a node.
