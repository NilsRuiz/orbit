# OrbitFleetMetricsMissing

**Severity**: page. **Rule**: `gitops/platform/slos/alerts/orbit.yaml`.

## What does this alert mean?

For 5 minutes, Prometheus has not scraped the operator. The fleet's metrics come from it
(ADR-0011): without them **every SLO and fleet alert is blind**, and their silence means
nothing.

Impact: if the operator itself is down, rollouts do not progress and statuses are not
ingested (JetStream keeps them; they are applied when it is back). If only the scrape
fails, the fleet works but is not observed.

## How do I confirm it?

```bash
kubectl -n operator-system get pods                 # Running, restarts?
kubectl -n operator-system logs deploy/operator-controller-manager --tail=50
kubectl -n monitoring get servicemonitor -A | grep operator
```

In Prometheus, *Status → Targets*, job `operator-controller-manager-metrics-service`: the
scrape error. `401`/`403` means Prometheus' token is not allowed: check the
`operator-metrics-reader-prometheus` ClusterRoleBinding (`gitops/platform/operator/monitor.yaml`).

## How do I mitigate it?

1. **The operator crashes**: its logs. A bad release: set the previous `newTag` in
   `gitops/platform/operator/kustomization.yaml` through a PR.
2. **The scrape is refused**: restore the ClusterRoleBinding or the ServiceMonitor from
   Git (Flux reconciles them; check the `operator` Kustomization is Ready).
3. **Prometheus is down**: `kubectl -n monitoring get pods`; then every target is missing,
   not only this one.

## How do I escalate?

While it lasts, watch the fleet by hand: `kubectl get edgenodes,rollouts -o wide`.
