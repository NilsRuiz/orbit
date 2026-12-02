# Runbooks

One file per alert, named after the alert. Each runbook answers:

1. **What does this alert mean?** (user/fleet impact)
2. **How do I confirm it?** (queries, commands)
3. **How do I mitigate it?** (step by step, safest first)
4. **How do I escalate?**

| Alert | Severity | Runbook |
|---|---|---|
| SLO burn rates (`Orbit*BudgetBurn`) | page / ticket | [ErrorBudgetBurnFast](ErrorBudgetBurnFast.md) |
| `OrbitFleetMetricsMissing` | page | [OrbitFleetMetricsMissing](OrbitFleetMetricsMissing.md) |
| `HubNatsJetStreamDegraded` | page | [HubNatsJetStreamDegraded](HubNatsJetStreamDegraded.md) |
| `EdgeNodeSilent` | ticket | [EdgeNodeSilent](EdgeNodeSilent.md) |
| `RolloutHalted` | ticket | [RolloutHalted](RolloutHalted.md) |

The rules: `gitops/platform/slos` (gitops/README.md, "SLOs"). Each alert carries its
runbook's link (`runbook_url`).

## Procedures

Step-by-step operations, not tied to an alert:

- [`cloud-demo.md`](cloud-demo.md): bring up the GCP fleet, release through pull
  requests, a bad version and a satellite out of range, then tear it all down.
