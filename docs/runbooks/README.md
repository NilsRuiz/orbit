# Runbooks

One file per alert, named after the alert. Each runbook answers:

1. **What does this alert mean?** (user/fleet impact)
2. **How do I confirm it?** (queries, commands)
3. **How do I mitigate it?** (step by step, safest first)
4. **How do I escalate?**

Planned: `EdgeNodeSilent.md`, `RolloutHalted.md`, `HubNatsJetStreamDegraded.md`,
`ErrorBudgetBurnFast.md`.

## Procedures

Step-by-step operations, not tied to an alert:

- [`cloud-demo.md`](cloud-demo.md): bring up the GCP fleet, release through pull
  requests, a bad version and a satellite out of range, then tear it all down.
