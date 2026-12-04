# Cloud demo: a fleet rollout on GCP

A **procedure**, not an alert runbook: run a GKE hub and three edge VMs, release through
pull requests, show a bad version stopped at the canary and a satellite out of range, then
tear everything down. First run: 2026-12-01 (#91); the timings below are from it. The
[Monitoring](#monitoring) timings are from the second run, 2026-12-02 (#131).

**Cost**: about $0.09/h billed, ~$0.19/h before credits (what the budget alert counts).
A full session takes about 3 hours. **Always end with [Teardown](#teardown).**

## Prerequisites (once)

| What | Why |
|---|---|
| `terraform`, `kubectl`, `go`, `jq`, `gh` | the scripts below |
| `gcloud`, **in a path without accents or spaces** (e.g. `~/google-cloud-sdk`) | `gcloud compute ssh --tunnel-through-iap` fails on a path such as `~/Téléchargements/…` ("Special character couldn't be escaped for ProxyCommand") |
| `gcloud components install gke-gcloud-auth-plugin` | `kubectl` authenticates to GKE through it |
| `kustomize`, `kubeconform` | without them `make verify-gitops` skips its checks (CI still runs them) |
| A GCP project linked to a billing account ([infra/terraform/README.md](../../infra/terraform/README.md), step 0), `gcloud auth login`, `gcloud auth application-default login`, `gcloud auth application-default set-quota-project <PROJECT_ID>` | Terraform uses the application default credentials; the Budgets API needs a quota project |
| The bootstrap applied, `envs/dev/terraform.tfvars` filled ([infra/terraform/README.md](../../infra/terraform/README.md), steps 1 and 2) | state bucket, APIs, budget, CI identity |
| NATS keys: `(cd agent && go run ./cmd/orbit-creds init)`, backed up | they sign every credential of the fleet ([ADR-0010](../adr/0010-nats-per-node-credentials.md)) |
| Leaf CA: `(cd agent && go run ./cmd/orbit-creds tls-ca)`, backed up with the NATS keys; `leaf_ca_cert_file` in `terraform.tfvars` | the hub's leaf port is TLS: `bootstrap-hub.sh` issues the hub's certificate from it, the edge VMs trust its certificate ([ADR-0016](../adr/0016-edge-nodes-on-a-second-provider.md)) |

`master_authorized_cidrs` takes your **IPv4** (`curl -4 https://ifconfig.me`): the GKE
API endpoint is IPv4 only, an IPv6 address would lock you out. It may change with a
dynamic IP: update `terraform.tfvars` and apply (in place, about a minute).

## Bring the fleet up (about 15 min)

**First check that your IPv4 has not changed** since the last session: with a dynamic IP,
it is the usual cause of a `kubectl` that times out.

```bash
curl -4 https://ifconfig.me         # must match master_authorized_cidrs in terraform.tfvars
cd infra/terraform/envs/dev
terraform plan -out=dev.tfplan      # review: 23 to add
terraform apply dev.tfplan          # ~10 min, mostly the GKE control plane
cd ../../../..
hack/gcp/bootstrap-hub.sh           # kubeconfig, orbit-hub ConfigMap, NATS Secrets, Flux
PROJECT_ID=<PROJECT_ID> hack/gcp/upload-node-creds.sh
```

The edge VMs start during the apply, install k3s, then wait for their credentials
(`waiting for NATS credentials` every 30 s). Follow one:

```bash
gcloud compute instances get-serial-port-output orbit-dev-sat-1 --zone europe-west1-b | grep orbit-edge
# or live:
gcloud compute ssh orbit-dev-sat-1 --zone europe-west1-b --tunnel-through-iap
sudo journalctl -u google-startup-scripts -f
```

Measured: the hub is ready (Flux, NATS, operator) **~2 min** after `bootstrap-hub.sh`;
from the credentials upload to three `Reachable` EdgeNodes, **~3 min** with no action on
the VMs (secret read ~30 s, Flux installed ~15 s later, leaf connected ~1 min later).

Watch the fleet in a second terminal for the rest of the demo:

```bash
make demo-watch HUB_CONTEXT=gke_<PROJECT_ID>_europe-west1-b_orbit-hub-dev
```

## Scenario 1: a release is a pull request

The hub syncs `gitops/clusters/hub-dev`, which applies
[`gitops/fleets/dev`](../../gitops/fleets/dev): Fleet `constellation-alpha` (sat-1,
sat-2) and Rollout `payload`. Releasing is a PR changing `targetVersion`, with the scope
`gitops` (the PR title check rejects others):

```bash
git switch -c release/payload-1.1.0
sed -i 's/targetVersion: "1.0.0"/targetVersion: "1.1.0"/' gitops/fleets/dev/rollout.yaml
git commit -am "feat(gitops): release payload 1.1.0 to constellation alpha"
git push -u origin HEAD && gh pr create --fill     # merge once green
```

Expected, and measured: Flux applies it **< 1 min** after the merge; the canary verifies
in **~11 s**; the 1 min pause; the second node in ~11 s; `Succeeded` **~1 min 20 s** after
Flux applied it. sat-3 (constellation beta) never changes.

## Scenario 2: a bad version stops at the canary

Release `6.6.6` the same way (it never becomes healthy, `payload/versions.tsv`).

Expected, and measured: the canary goes `verifying`, then **rolls back by itself** after
**~86 s** (its verify window, 90 s), without waiting for the hub; the gate fails, the
Rollout is `Halted` (`HealthGateFailed: … 1 failed … 1 nodes reverted`); the other node
never receives 6.6.6.

**Recover with a PR to a good version** (`1.2.0`): a new run starts from the first wave.
Never `kubectl edit` the Rollout: Flux puts Git's version back.

Why the node rolled back: `kubectl describe edgenode sat-1` (Event `RolledBack`, with the
agent's reason), or the operator's log line `edge node rolled back`. Events expire after
an hour.

## Scenario 3: a satellite out of range

Cut sat-1's link silently, as a radio loss would (dropped packets, no error):

```bash
gcloud compute ssh orbit-dev-sat-1 --zone europe-west1-b --tunnel-through-iap -- \
  'sudo iptables -t raw -I PREROUTING -d <hub_leaf_ip> -j DROP; sudo iptables -t raw -I OUTPUT -d <hub_leaf_ip> -j DROP'
```

`PREROUTING` catches the leaf pod's traffic, `OUTPUT` the VM's own; SSH comes through IAP
and is not affected. `<hub_leaf_ip>` is the `hub_leaf_ip` Terraform output.

**Wait until sat-1 is `Unreachable` before releasing**: that takes 2 × its
`contactInterval` (5 min), **~10 min** of silence. Released earlier, a silent canary would
count as stuck past the gate timeout and halt a good release.

Then release `1.3.0`. What happens depends on the wave sat-1 is in (a stable draw per
rollout):

- **sat-1 is the canary** (the first run): the rollout **waits** (`wave 0: … 1 pending`).
  Promoting would deploy to the fleet with no evidence, failing would treat being out of
  range as being broken (`EvaluateGate`). Nothing else moves. Preferring canaries in
  range: #121.
- **sat-1 is in a later wave**: the canary updates, sat-1 is pending, the gate does not
  fail on it.

Restore the link (`-D` instead of `-I`). Measured: the leaf reconnects in **≤ 30 s**,
sat-1 is `Reachable` 1 s later and applies the version that waited for it in **~11 s**;
the rollout then goes on (`Succeeded` ~1 min 20 s after the restore).

In the hub's NATS logs, the dead leaf connection closes as `Stale Connection` only **~8 min**
after the cut: the hub keeps NATS's default ping interval (2 min); the 10 s pings of
[ADR-0006](../adr/0006-leaf-node-ping-tuning.md) are on the satellite's side. Reachability comes
from heartbeats, so the rollout does not depend on it.

## Multi-cloud: satellites on Scaleway

Optional ([ADR-0016](../adr/0016-edge-nodes-on-a-second-provider.md)): without
`scaleway_nodes`, the fleet stays on GCP and nothing below is needed, not even a Scaleway
account. Run end to end on 2026-12-04 (#177); the timings below are from it. A first
attempt that day, on `DEV1-S` instances, failed: they rebooted every few minutes and
processes crashed (#191); `PLAY2-NANO`, the module's default since, ran without a reboot.

**Once**:

- A Scaleway account with a payment method (a card or a SEPA mandate: Scaleway creates
  nothing without one), and a project for Orbit only.
- An IAM application, e.g. `orbit-terraform`, with a policy scoped to that project only
  (in the console: IAM & API keys, Policies; the scope must be the project, or the
  project-scoped sets are not offered): `InstancesFullAccess` (instances, their IPs and
  security group), `BlockStorageFullAccess` (their root volume: without it the apply fails
  with `insufficient permissions: write volume`) and `SSHKeysFullAccess`.
- An API key for that application (shown once: keep the secret key in a password manager).
- Your SSH public key, and a consumption alert in the console (Billing), as the GCP budget.

In the shell that runs Terraform (never in a file):

```bash
export SCW_ACCESS_KEY=… SCW_SECRET_KEY=… SCW_DEFAULT_PROJECT_ID=…
```

In `terraform.tfvars`:

```hcl
scaleway_nodes = {
  sat-4 = { labels = { "orbit.io/constellation" = "gamma" } }
  sat-5 = { labels = { "orbit.io/constellation" = "gamma" } }
}
scaleway_ssh_public_key_file = "~/.ssh/id_ed25519.pub"
```

**What changes**: Terraform reserves a public address for the hub's leaf port, allowed to
the Scaleway satellites' addresses only (its TLS certificate covers it);
`bootstrap-hub.sh` then syncs `gitops/clusters/hub-dev-multicloud`, whose fleets are
`gitops/fleets/dev-multicloud`. SSH to the Scaleway satellites is allowed from
`master_authorized_cidrs` only.

**Bring up**: as above (`plan`, `apply`, `bootstrap-hub.sh`, GCP credentials), then:

```bash
hack/scaleway/upload-node-creds.sh   # over SSH, once each instance runs its startup script
kubectl --context $C get edgenodes   # sat-4, sat-5 Reachable, beside sat-1..3
```

Follow a Scaleway node: `ssh root@<public_ip> tail -f /var/log/cloud-init-output.log`
(the `scaleway_edge_nodes` Terraform output gives the addresses). Its startup script runs
from cloud-init's `scripts/per-boot`: at every boot, as on GCP.

Measured: the Scaleway nodes finish their startup script about 12 min after `apply`
(k3s, then waiting for the credentials), and join the hub through its public leaf port
**within seconds of the hub's NATS being up**; their leaves measure a **~5.7 ms** round
trip to the hub (GCP satellites: ~0.7 ms).

**Apply a release once the Scaleway nodes are Reachable.** A Rollout that runs while its
Fleet is still empty succeeds with 0 nodes and does not run again when they join (#193):
on the hub's first sync, the Scaleway nodes register a minute or two after the Rollout
ran. The first release pull request after that updates them.

**Releases**: one Rollout, `payload`, on `constellation-gamma` (sat-4, sat-5) at first. A
release to both providers is a pull request changing its `fleetRef` to `cross-cloud`
(sat-1, sat-2, sat-4, sat-5) with the new `targetVersion`. Never add a second Rollout:
two Rollouts on one node overwrite its desired state in turn (#184).

Measured (2026-12-04, from Flux applying the pull request):

| Release | Waves | Result |
|---|---|---|
| `constellation-gamma` 1.3.0 (#194) | canary sat-5, then sat-4: Scaleway only | `Succeeded` 2/2 in **1 min 16 s**, as on GCP |
| `cross-cloud` 1.4.0 (#195) | canary sat-5 (Scaleway), then sat-1, sat-2 (GCP) and sat-4 (Scaleway) together | `Succeeded` 4/4 in **1 min 21 s**; sat-3 (beta) untouched |
| `cross-cloud` 6.6.6 (#196) | canary sat-5 (Scaleway) | rolled back by itself after 87 s, `Halted` at wave 0, the three others never received it; `RolloutHalted` 106 s after the halt; the `RolledBack` Event carries the agent's reason |

**Teardown**: as below (the public leaf Service included); `terraform destroy` also deletes
the Scaleway instances, their IPs and security group. Then check the Scaleway console
(Instances, Flexible IPs, Block Storage) is empty.

**Cost**: two `PLAY2-NANO` instances with their IPv4, about €0.064/h on Scaleway (list
prices, 2026-12; a rise is announced for 2027-01-01), plus about $0.025/h on GCP for the
public leaf address.

## Monitoring

The hub runs Prometheus, Alertmanager and Grafana (`gitops/README.md`, "Monitoring"),
applied first by Flux. Open Grafana's *Orbit* folder (Fleet, Rollouts, SLOs dashboards):

```bash
C=gke_<PROJECT_ID>_europe-west1-b_orbit-hub-dev
kubectl --context $C -n monitoring get secret kube-prometheus-stack-grafana \
  -o jsonpath='{.data.admin-password}' | base64 -d; echo      # user admin; new each session
kubectl --context $C -n monitoring port-forward svc/kube-prometheus-stack-grafana 3000:80
```

The alerts Alertmanager holds, without a port-forward:

```bash
kubectl --context $C get --raw \
  /api/v1/namespaces/monitoring/services/kube-prometheus-stack-alertmanager:9093/proxy/api/v2/alerts \
  | jq -r '.[] | "\(.labels.alertname) \(.labels.node // "") \(.status.state)"'
```

**Sizing, measured**: the hub stays on **one** `e2-standard-2` node, the autoscaler adds
none, so the cost above holds. With the fleet, the operator and the monitoring stack: 3.3
GB used of 6.2 GB allocatable (55 %), 0.3 CPU of 1.93; requests 44 % of memory, 61 % of
CPU. The monitoring stack is ~770 MB of it (Grafana ~400 MB, Prometheus ~300 MB, the rest
under 25 MB each). GKE also runs its own Managed Prometheus collector (`gmp-system`,
~115 MB), unused by Orbit.

The scenarios above fire the symptom alerts; each alert's runbook leads to the cause
([index](README.md)):

| Alert | Fired by | Measured |
|---|---|---|
| `RolloutHalted` | scenario 2 (`6.6.6`) | firing **~80 s** after the rollout is `Halted`; resolved **~20 s** after a good release starts a new run |
| `EdgeNodeSilent` | scenario 3, a cut **longer than 15 min** | `Unreachable` at 10 min of silence (no alert: an orbit's gap), pending at ~15.5 min, firing at **20 min 24 s** (3 × `contactInterval`, then `for: 5m`); resolved **~20 s** after the link is restored |

`RolloutHalted`'s delay is its 1 min `for` plus the scrape and evaluation intervals.

## Teardown

Kubernetes created two things Terraform does not know (three with satellites outside GCP):
the leaf port's internal load balancer, which holds the reserved IP (`destroy` cannot
release it), and with satellites outside GCP its public one, and the JetStream
disk (left behind when the whole cluster goes). Remove them first, with Flux paused so
that it does not recreate them. NATS must stop before its PVC goes: Kubernetes keeps a
PVC that a pod still mounts (finalizer `kubernetes.io/pvc-protection`), and `delete pvc`
would wait forever.

```bash
C=gke_<PROJECT_ID>_europe-west1-b_orbit-hub-dev
kubectl --context $C -n flux-system patch kustomization flux-system --type merge -p '{"spec":{"suspend":true}}'
kubectl --context $C -n flux-system patch kustomization nats-hub --type merge -p '{"spec":{"suspend":true}}'
kubectl --context $C -n nats patch helmrelease nats --type merge -p '{"spec":{"suspend":true}}'
kubectl --context $C -n nats delete service nats-leafnodes
# Satellites outside GCP only (hub-dev-multicloud): the public leaf port too.
kubectl --context $C -n flux-system patch kustomization nats-hub-public --type merge -p '{"spec":{"suspend":true}}' 2>/dev/null
kubectl --context $C -n nats delete service nats-leafnodes-public --ignore-not-found
kubectl --context $C -n nats delete statefulset nats           # stops nats-0, frees its PVC
kubectl --context $C -n nats delete pvc --all                  # its PV and GCE disk go with it
gcloud compute forwarding-rules list --project <PROJECT_ID>   # empty after ~1 min
gcloud compute disks list --project <PROJECT_ID>              # only the nodes' boot disks
cd infra/terraform/envs/dev && terraform destroy               # 23 destroyed
```

Then check that nothing billable is left (everything empty):

```bash
for r in instances disks addresses forwarding-rules; do
  gcloud compute $r list --project <PROJECT_ID> --format='value(name)'
done
gcloud container clusters list --project <PROJECT_ID> --format='value(name)'
```

Left on purpose: the bootstrap (state bucket, budget, APIs, CI identity), and the project's `default`
network created by Google (free).

## Known issues

| Symptom | Cause | Fix |
|---|---|---|
| `apply` after a `destroy`: `Error 409 … WorkloadIdentityPool … already exists` | a deleted pool stays reserved 30 days; the CI identity was in `envs/dev` | fixed by #122: it is in `bootstrap` now, never torn down |
| An edge VM's startup script stops on `Download failed` | a download at boot failed, before #114 | fixed: downloads are retried every 15 s (not yet seen failing on a real run: on 2026-12-02 every download succeeded first time) |
| `kubectl delete pvc` never returns, the PVC stays `Terminating` | `nats-0` still mounts it (`kubernetes.io/pvc-protection`) | Ctrl-C (the deletion stays recorded), suspend the `nats` HelmRelease, delete the StatefulSet: the PVC goes once the pod has |
| `kubectl`: `gke-gcloud-auth-plugin not found` | plugin missing, or `gcloud`'s directory not on `PATH` | install it; check `command -v gcloud` |
| `kubectl` times out | your IP changed | update `master_authorized_cidrs`, `terraform apply` |
| `upload-node-creds.sh` (Scaleway): `the host key of <ip> changed` | Scaleway gave a recreated node an address used before; `known_hosts` has the old node's key | `ssh-keygen -R <ip>` (the node was recreated: expected), then run the script again |
| Scaleway apply: `insufficient permissions: write volume` | the IAM application's policy lacks `BlockStorageFullAccess` (the instances' root volume) | add it to the project-scoped rule, `plan` and `apply` again |
| Scaleway nodes reboot every few minutes, `helm` segfaults, Flux crash-loops (SIGBUS) | seen on `DEV1-S` (#191), cause unknown | use `PLAY2-NANO` (the default) |
