# Infrastructure (Terraform, GCP)

```
bootstrap/        one-time, never torn down: state bucket, required APIs, budget alert,
                  CI identity (local state)
modules/
  network/        VPC, subnet with pod/service ranges, IAP SSH, optional Cloud NAT,
                  the hub leaf port's static internal IP
  gke-hub/        zonal GKE Standard cluster + spot node pool + least-privilege SA
  edge-node/      N spot VMs running k3s that join the fleet on their own: one service
                  account and one Secret Manager secret per node
                  Both edge modules label their nodes orbit.io/provider (gcp, scaleway):
                  set by the module, never by the caller, for Fleets to select on
  edge-node-scaleway/  the same nodes on Scaleway (ADR-0016): same common variables
                  (nodes, hub_leaf_url, leaf_ca_cert, k3s_version, gitops_*) and nodes
                  output; credentials copied over SSH; no data source, so with no node
                  (the default) nothing is created and no Scaleway account is needed
templates/
  edge-startup.sh.tftpl  the edge startup script, shared by both edge modules: only the
                  credentials step differs (Secret Manager, or a file copied over SSH)
  github-oidc/    Workload Identity Federation for GitHub Actions (no JSON keys)
envs/
  dev/            composition of the modules, remote state in GCS
```

## A session, from nothing to a running fleet

You run every `apply` and `destroy`; nothing applies from CI or from Claude (CLAUDE.md).
Requirements: `terraform`, `gcloud`, `kubectl`, `go`, `jq`, and the details that bit the
first run (gcloud's path, its GKE auth plugin, your IPv4): the
[cloud demo's prerequisites](../../docs/runbooks/cloud-demo.md#prerequisites-once).

**Step 0, once: a Google Cloud account, a billing account and a dedicated project.** Sign
in to the [console](https://console.cloud.google.com) with a Google account and create a
billing account (Billing; a new account starts with a free trial credit). Then give Orbit
its own project, so that a teardown can never touch anything else:

```bash
gcloud auth login
gcloud billing accounts list                       # its ID: XXXXXX-XXXXXX-XXXXXX
gcloud projects create <PROJECT_ID>                # globally unique, cannot be renamed
gcloud billing projects link <PROJECT_ID> --billing-account <BILLING_ACCOUNT_ID>
```

The bootstrap enables the APIs it needs; nothing else is clicked in the console.

```bash
gcloud auth application-default login              # the credentials Terraform uses
gcloud auth application-default set-quota-project <PROJECT_ID>   # the Budgets API needs it

# 1. Bootstrap, once per project: state bucket, APIs, budget alert, CI identity.
cd infra/terraform/bootstrap
terraform init
terraform apply -var project_id=<PROJECT_ID> -var billing_account=<BILLING_ACCOUNT_ID> \
  -var github_repository=<OWNER>/orbit

# 2. The environment: network, hub cluster, edge VMs.
cd ../envs/dev
cp terraform.tfvars.example terraform.tfvars   # edit values; your IPv4: curl -4 https://ifconfig.me
terraform init -backend-config="bucket=<PROJECT_ID>-orbit-tfstate"
terraform plan                                  # review it before applying
terraform apply

# 3. NATS keys and the leaf CA, once, kept offline and backed up (ADR-0010, ADR-0016).
#    The CA's certificate (public) is what leaf_ca_cert_file in terraform.tfvars points to.
(cd ../../../agent && go run ./cmd/orbit-creds init && go run ./cmd/orbit-creds tls-ca)

# 4. The hub: kubeconfig, orbit-hub ConfigMap, NATS Secrets, the single Flux apply.
../../../hack/gcp/bootstrap-hub.sh

# 5. The edge nodes' credentials, into their Secret Manager secrets. Each VM waits for its
#    secret, then joins the hub by itself.
PROJECT_ID=<PROJECT_ID> ../../../hack/gcp/upload-node-creds.sh

# Releases are pull requests on gitops/fleets/dev/rollout.yaml (gitops/README.md).

# 6. Always, after the session: first remove what Kubernetes created (the leaf port's load
#    balancer, the JetStream disk), then destroy. Teardown in docs/runbooks/cloud-demo.md.
terraform destroy
```

A `destroy` alone leaves a GCE disk behind (billed) and may stall on the hub's reserved IP:
follow the [teardown](../../docs/runbooks/cloud-demo.md#teardown).

- **Steps 4 and 5 can run in either order.** The VMs start as soon as step 2 finishes, then
  wait for their credentials and for the hub (`journalctl -u google-startup-scripts` on a
  VM, through IAP SSH).
- **An edge VM joins the fleet from its startup script alone**
  (`modules/edge-node/startup.sh.tftpl`), the same sequence as `make fleet-up` for k3d:
  1. k3s;
  2. its `orbit-node` ConfigMap;
  3. its NATS credentials, read from Secret Manager with **its own** service account (the
     only secret it may read);
  4. the bootstrap apply of `gitops/clusters/edge/flux-system`, fetched as an archive of
     `github_repository` at `gitops_ref`.

  Every download is retried every 15 s until it succeeds: a link down at boot delays the
  node, it does not stop it. Changing the script replaces the VMs (they keep no state).
- **Secrets and the Terraform state**: Terraform creates the secrets empty, and
  `upload-node-creds.sh` adds their values. No secret enters the Terraform state.

## Cost

An **estimate** from europe-west1 list prices, **not verified against a bill**. Check it with
the [pricing calculator](https://cloud.google.com/products/calculator) and the budget alert.

| Resource | While running |
|---|---|
| GKE zonal cluster management | covered by the free tier credit (one zonal cluster per billing account) |
| Hub node, e2-standard-2 spot | ~$0.02/h |
| 3 edge VMs, e2-small spot | ~$0.015/h |
| Internal load balancer (leaf port) | ~$0.025/h |
| External IPv4 (hub node, 3 VMs) | ~$0.02/h |
| Disks, ~95 GB pd-standard | ~$0.005/h |
| **Total** | **~$0.09/h, about $0.30 for a 3-hour session** |

**The budget alert counts the cost before credits** (free trial, GKE free tier), so it fires
on what the project uses, not only on what is billed. It reads higher than the bill: it
includes the GKE management fee (~$0.10/h) that the free tier credit covers.

Between sessions, after `terraform destroy`, only the state bucket remains: a few cents a
month. The internal static IP and Secret Manager stay within the free tier.

## CI

After step 1, set four repository variables (Settings → Secrets and variables → Actions →
Variables). CI then runs `terraform plan` on pull requests with no stored key (Workload
Identity Federation):

| Variable | Value |
|---|---|
| `GCP_WIF_PROVIDER` | output `github_wif_provider` of `bootstrap` |
| `GCP_CI_SA` | output `github_ci_service_account` of `bootstrap` |
| `GCP_STATE_BUCKET` | output `state_bucket` of `bootstrap` |
| `GCP_PROJECT_ID` | the project ID |

The CI service account can only read: the project (`roles/viewer`,
`roles/iam.securityReviewer`) and the state (`roles/storage.objectViewer`, as it plans with
`-lock=false`). CI plans, it never applies.

The CI identity is in `bootstrap`, so it outlives the sessions: in `envs/dev`, each teardown
deleted its Workload Identity pool, and GCP keeps a deleted pool's ID reserved for 30 days
(#122). On a bootstrap applied before this, run `terraform init` (new module), then apply
with `-var github_repository=…`: it adds 7 resources and changes none.

## Checks and versions

- `make verify-tf`: fmt, validate, and tflint with `.tflint.hcl`, which requires a type and a
  description on every variable.
- **`modules/edge-node/tests`**: offline `terraform test` with a mock provider. It checks one
  service account and one secret per node, the rendered startup script, and the
  node ID and label validations. Run it from the module directory:
  `terraform init -backend=false && terraform test`.
- **Provider versions** are locked in each root module's `.terraform.lock.hcl` (Linux and
  macOS, amd64 and arm64). Upgrade them with `terraform init -upgrade`, then `terraform
  providers lock` for the four platforms, in a PR.
- **The hub has no default node pool** (`initial_node_count = 0`, gke-hub), which needs GKE
  ≥ 1.36.4-gke.1469000. The `REGULAR` channel's default is newer; if a cluster creation
  fails on it, check `gcloud container get-server-config --zone <zone>`.
