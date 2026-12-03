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
# wave 0 failed the health gate: 1 failed, 0 stuck past the timeout, ...
kubectl get edgenodes                               # the failed nodes: rolled-back
kubectl describe edgenode <node>                    # Event RolledBack, with the agent's reason
```

- **`failed`**: the node rolled back: the version is unhealthy (the Event says why, e.g.
  the Deployment never became ready).
- **`stuck past the timeout`**: the node acknowledged the version but neither converged nor
  rolled back in time. That one also burns the `updates-never-brick` SLO: look at the node
  (`EdgeNodeSilent` runbook, agent logs).
  - **It may only be out of range.** A node that leaves range *after* acknowledging the
    version, while it verifies, is counted stuck after the gate timeout: the hub only
    knows it is out of range after 2 × `contactInterval`. Its EdgeNode then shows the
    phase it had when it left (`verifying`) and a `LASTSEEN` close to the
    acknowledgement, and no `RolledBack` Event. The version may well be healthy: once the
    node is back, its agent log says (`healthy on <version>`), before the revert sends it
    back to the previous version. Postmortem: `docs/postmortems/2026-12-03-cut-while-verifying.md`
    (#157 fixes the gate).

## How do I mitigate it?

**Release a good version, through a pull request** on `gitops/fleets/dev/rollout.yaml`
(`gitops/README.md`, "Releasing on the cloud fleet"): a new run starts from the first wave.

- Never `kubectl edit` the Rollout: Flux puts Git's version back.
- Re-releasing the same bad version does nothing: the agents remember it failed.

## How do I escalate?

If good versions also halt, the gate may be wrong rather than the version: compare the
agents' verify window (`ORBIT_VERIFY_TIMEOUT`, 90 s on edge clusters) with the Rollout's
`healthGate.timeout` (3 min), and the payload's health on a node.
