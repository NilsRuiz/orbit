# GitOps (Flux)

```
flux/           Flux v2.10.1 components (generated), shared by every cluster
clusters/
  hub/          entrypoint shared by every hub (the k3d fleet uses it alone)
    flux-system/  Flux itself and what it syncs, managed by Flux
  hub-dev/      the GKE hub of infra/terraform/envs/dev: hub/, plus fleets/dev
  hub-dev-multicloud/  hub-dev, plus the leaf port on a public address for satellites
                outside GCP (ADR-0016); bootstrap-hub.sh picks it when Terraform reserved
                that address (envs/dev edge_external_cidrs)
  edge/         entrypoint shared by every edge cluster (per-node values via postBuild)
    flux-system/
platform/
  nats-hub/     NATS 2.15.3 + JetStream (domain "hub"), leaf-node port behind an internal LB
  nats-hub-public/  the leaf-node port on a public address, allowlisted (hub-dev-multicloud)
  operator/     orbit-operator (operator/config/default, released image, in-cluster NATS)
  nats-leaf/    NATS leaf node on each edge node
  monitoring/   kube-prometheus-stack on the hub: Prometheus, Alertmanager, Grafana
  slos/         Orbit's SLOs: Sloth specs (specs/) and the rules generated from them
fleets/
  dev/          what is deployed to the dev fleets: Fleet constellation-alpha, Rollout
                payload. The only directory a release changes
  dev-multicloud/  the same with satellites on Scaleway (hub-dev-multicloud, ADR-0016):
                Fleets constellation-alpha, constellation-gamma, cross-cloud, and one
                Rollout: a node must never be in two Rollouts at once
apps/
  payload/      where the payload's versions come from (OCIRepository), how they are
                applied (Kustomization), and the agent's RBAC
  agent/        orbit-agent (k3s payload driver), its state on the node's disk
```

## Bootstrap

Flux pulls this public repository **without credentials**, and manages its own installation
from `clusters/<cluster>/flux-system`. This replaces `flux bootstrap github`, which needs a
write token per cluster.

**The hub**, once the cluster exists and `get-credentials` has run: its two NATS Secrets
(see below), then one apply, the only manual one on a cloud cluster. Everything after it
comes from Git.

```bash
kubectl apply --server-side -k gitops/clusters/hub-dev/flux-system   # hack/gcp/bootstrap-hub.sh
flux get kustomizations --watch   # flux-system, then nats-hub, then operator, then fleets
```

- **Why the exception**: Flux cannot install itself from Git before it exists. This applies
  exactly the committed files, and Flux adopts them at once: later changes are PRs.
- **If the first apply fails** on `no matches for kind`, run it again. It applies the Flux
  CRDs and objects of those kinds together.
- **Upgrading Flux**: regenerate `flux/gotk-components.yaml` (command in its
  `kustomization.yaml`) in a PR.
- **Upgrading the operator**: bump `newTag` in `platform/operator` after a release.
- **The KV bucket** `orbit-desired` appears with the first `Rollout` (the operator creates
  it on first use). Until then agents wait for it; the status stream exists from the start.

**An edge cluster** needs its `orbit-node` ConfigMap and its NATS credentials Secret
first, then the same single apply.
On the edge VMs, their startup script runs both (#90). Locally, `make fleet-up` does
(hack/k3d/README.md).

```bash
kubectl create namespace flux-system
kubectl -n flux-system create configmap orbit-node --from-literal=NODE_ID=sat-1 \
  --from-literal=NODE_LABELS=orbit.io/constellation=alpha \
  --from-literal=HUB_LEAF_URL=nats-leaf://<hub leaf address>:7422
kubectl apply --server-side -k gitops/clusters/edge/flux-system
```

**Per-cluster values** are the only state not in Git, because they differ between
clusters. Flux substitutes them (`postBuild`):

| ConfigMap (`flux-system`) | Cluster | Keys |
|---|---|---|
| `orbit-node` | each edge cluster, required | `NODE_ID` (DNS-1123 label), `NODE_LABELS` (`orbit.io/*`, comma-separated), `HUB_LEAF_URL` |
| `orbit-hub` | the hub, optional | `LEAF_SOURCE_RANGE`: who may open a leaf connection, default the GCP edge subnet `10.10.0.0/20`. `LEAF_LB_IP`: the leaf port's address, reserved by Terraform (`hub_leaf_ip`) so that edge VMs know it from boot; default none (k3d). With satellites outside GCP (`hub-dev-multicloud`), required: `LEAF_PUBLIC_IP` (Terraform `hub_leaf_public_ip`) and `LEAF_PUBLIC_SOURCE_RANGES`, a YAML flow list of their CIDRs (`leaf_public_source_ranges`) |

**NATS credentials** ([ADR-0010](../docs/adr/0010-nats-per-node-credentials.md)) are
Secrets created before the bootstrap apply. They are issued with `orbit-creds`
(`agent/README.md`), whose keys stay offline. **Required**: the hub's NATS and the
operator do not start without theirs, and a leaf without its node's credentials is refused
by the hub.

| Secret | Cluster, namespace | Key | From |
|---|---|---|---|
| `nats-auth` | hub, `nats` | `auth.conf` | `orbit-creds hub-config` (public JWTs) |
| `orbit-operator-nats` | hub, `operator-system` | `operator.creds` | `orbit-creds operator -out …` |
| `nats-leaf-creds` | each edge cluster, `nats` | `node.creds` | `orbit-creds node -node <id> -out …` |
| `nats-leaf-tls` (type `kubernetes.io/tls`) | hub, `nats` | `tls.crt`, `tls.key` | `orbit-creds tls-hub -san <address the satellites dial> …` |

**Leaf TLS** ([ADR-0016](../docs/adr/0016-edge-nodes-on-a-second-provider.md)): the hub's
leaf port requires TLS; its certificate comes from the offline leaf CA (`orbit-creds
tls-ca`, kept with the NATS keys) and covers the addresses the satellites dial. Each edge
cluster verifies it against the CA's certificate, public, in a ConfigMap:

| ConfigMap | Cluster, namespace | Key | From |
|---|---|---|---|
| `nats-leaf-ca` | each edge cluster, `nats` | `ca.crt` | `orbit-creds tls-ca-cert` |

```bash
kubectl create namespace nats
kubectl -n nats create secret generic nats-leaf-creds --from-file=node.creds=sat-1.creds
```

Adding a satellite changes nothing on the hub: issue its credentials, create its Secret,
bootstrap it.

## Monitoring

The hub runs `kube-prometheus-stack` (`platform/monitoring`, chart pinned), applied first:
the other Kustomizations use its CRDs. Its Prometheus scrapes the **operator**, whose
metrics describe the fleet ([ADR-0011](../docs/adr/0011-fleet-telemetry-from-the-hub.md),
`operator/README.md`), and the hub's **NATS** (the chart's exporter, `PodMonitor`). It never
scrapes the satellites; each agent serves its own `/metrics` on its node.

```bash
# Grafana: user admin, password generated into a Secret.
kubectl -n monitoring get secret kube-prometheus-stack-grafana -o jsonpath='{.data.admin-password}' | base64 -d; echo
kubectl -n monitoring port-forward svc/kube-prometheus-stack-grafana 3000:80
# Prometheus
kubectl -n monitoring port-forward svc/kube-prometheus-stack-prometheus 9090
```

**Dashboards**, in Grafana's *Orbit* folder (`platform/monitoring/dashboards`, loaded by
its sidecar): **Fleet** (nodes in range, versions, last contact), **Rollouts** (each
rollout's nodes, update outcomes, delivery latency against the SLO's 30 s, status
ingestion), **SLOs** (objective, 30-day budget left, burn rate, firing alerts). Every
panel says what it shows. `make verify-slo` checks each panel's query with promtool.

- **Retention: 2 days, no disk.** The cloud hub lives for a session. The SLOs' 30-day
  windows need a long-lived hub: a PVC (`prometheusSpec.storageSpec`) and
  `retention: 30d`.
- **Sized from the k3d fleet**: ~1.1 GB working set in all (Prometheus ~520 Mi, Grafana
  ~320 Mi and two ~80 Mi sidecars, the rest under 40 Mi each). It fits the GKE hub's
  `e2-standard-2` node beside NATS and the operator: measured on GKE, ~770 MB, and the
  node at 55 % of its memory, with no second node (`docs/runbooks/cloud-demo.md`,
  "Monitoring").
- **Off, to save memory**: node-exporter (container metrics through the kubelet are
  enough), and the etcd, scheduler, controller-manager and kube-proxy monitors, out of
  reach on GKE and k3s.
- **Scraping the operator**: HTTPS with authentication. Prometheus presents its service
  account token, allowed by the operator's `metrics-reader` role only
  (`platform/operator/monitor.yaml`). The operator's certificate is self-signed, so the
  scrape skips its verification: encrypted and authenticated, but the server's identity
  is not checked. cert-manager would remove that (#139).

### SLOs

Three SLOs on the operator's metrics ([ADR-0012](../docs/adr/0012-slos-generated-with-sloth.md),
[`platform/slos/specs/orbit.yaml`](platform/slos/specs/orbit.yaml)):

| SLO | Bad event / all | Objective (30 days) |
|---|---|---|
| `updates-never-brick` | an update left stuck (neither converged nor rolled back) | 99.9 % |
| `desired-delivery` | a reachable node acknowledging its desired state after more than 30 s | 99 % |
| `status-ingestion` | a status message rejected or not applied on first delivery | 99.9 % |

Each has a page and a ticket burn-rate alert. The rules in `platform/slos/rules` are
generated: change the spec, run `make slo-generate`, commit both. `make verify-slo` (and
CI) regenerates them, fails on any difference, and checks them with promtool. A node out of
range is never an error. With few events, one stuck node burns a 99.9 % budget at once:
that is the honest reading of a small fleet.

Beside them, hand-written **symptom alerts** (`platform/slos/alerts`): `EdgeNodeSilent`,
`RolloutHalted`, `HubNatsJetStreamDegraded`, and `OrbitFleetMetricsMissing` (the operator
not scraped: every SLO would be blind). Their promtool unit tests are in
`platform/slos/tests`, run by `make verify-slo`. Runbooks: [docs/runbooks](../docs/runbooks/README.md).
Alertmanager has no receiver yet: alerts are seen in its UI and in Grafana.

## Releasing on the cloud fleet

**A release is a pull request** that changes `targetVersion` in
[`fleets/dev/rollout.yaml`](fleets/dev/rollout.yaml): the decision to deploy is reviewed and
recorded in Git. Once it is merged, Flux applies the Rollout (within a minute) and the
operator rolls it out wave by wave. To stop a bad release, merge a PR with a version that is
good; never `kubectl edit` the Rollout, Flux would put Git's version back.

The k3d fleet syncs `clusters/hub` alone, without `fleets/`: its demo sets its Rollout by
hand (`make fleet-demo-apply`, `make fleet-release`).

Versions of the `payload` app on edge nodes are **not** changed through Git. Each version
is a signed OCI artifact built from [`payload/`](../payload/). The operator writes the
desired version into NATS, and the agent sets the tag of the `payload` OCIRepository
(ADR-0003, ADR-0004, [ADR-0009](../docs/adr/0009-payload-driver-flux-oci.md)). Flux creates
that OCIRepository once and does not overwrite it (`ssa: IfNotPresent`): to change its
spec on a running cluster, delete it and let Flux recreate it.
