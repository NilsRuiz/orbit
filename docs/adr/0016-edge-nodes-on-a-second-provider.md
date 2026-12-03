# ADR-0016: Edge nodes on a second provider: a public TLS leaf port, credentials over SSH

- **Status**: Accepted
- **Date**: 2026-12-03

## Context

Phase 6 runs two edge nodes on Scaleway (sat-4, sat-5) beside the three on GCP, behind the
same module interface (#173). A GCP edge VM joins the fleet in three steps:

1. it reaches the hub's leaf port on an **internal** load balancer IP of the GCP VPC;
2. it reads its NATS credentials from **GCP Secret Manager**, with its own service account
   (ADR-0010);
3. it installs k3s and bootstraps Flux from GitHub.

A Scaleway VM can do the third only. Constraints:

- **No secret in Git, in the Terraform state or in instance metadata** (CLAUDE.md,
  ADR-0010).
- **NATS serves one leaf port per server**: TLS on it applies to every leaf connection, from
  any provider, and from the local k3d fleet.
- **Cost** (ADR-0005): no external load balancer so far; sessions are short and torn down.
- Scaleway offers no OIDC federation for GitHub Actions: CI cannot plan without a stored key.

## Decision

1. **Network: a public leaf endpoint, TLS, allowlisted.** The GCP hub gets a second leaf
   Service, external, on an address Terraform reserves, its source ranges limited to the
   satellites outside GCP (a Terraform variable, passed through the `orbit-hub` ConfigMap
   as `LEAF_SOURCE_RANGE` is today). It lives in the GCP hub's overlay
   (`gitops/clusters/hub-dev`), not in the shared platform: k3d does not get it. The GCP
   satellites keep the internal endpoint.
2. **TLS on the leaf port, on every hub.** Leaf connections are encrypted and the hub
   authenticated, whatever the path. Certificates come from an **offline CA**, as the NATS
   operator keys do (ADR-0010): `orbit-creds` creates the CA and the hub's certificate (its
   internal and public addresses as SANs, one year). The hub's key is a Kubernetes Secret
   created at bootstrap (`bootstrap-hub.sh`, `fleet.sh`), never in Git; the CA certificate
   is public and travels with each satellite's credentials.
3. **Credentials: over SSH for the satellites outside GCP.** A script copies each Scaleway
   satellite's credentials and the CA certificate into `/etc/orbit` over SSH, as
   `upload-node-creds.sh` writes them to Secret Manager for GCP; the startup script waits
   for them. GCP satellites keep Secret Manager, the CA certificate added to their secret.
4. **One module interface.** `modules/edge-node-scaleway` takes the same common variables as
   `modules/edge-node` (`name_prefix`, `nodes`, `hub_leaf_url`, `gitops_repo`, `gitops_ref`,
   `k3s_version`) and returns the same `nodes` output; provider details (instance type,
   zone, image) are its own. The startup script is shared; only its credentials step differs.
5. **CI validates the Scaleway module, it does not plan it.** `terraform validate` and
   tflint run on every module; `plan` for the Scaleway resources stays local, with the
   user's API key in their environment.

## Alternatives considered

- **Site-to-site VPN between GCP and Scaleway**: the hub stays private, but Scaleway has no
  managed VPN gateway: a WireGuard VM to run, patch and pay for, for two satellites.
- **An overlay network (Tailscale, Netbird)**: easy, but a third-party account and agent on
  every node and on the hub, for what TLS and a firewall already give.
- **Scaleway Secret Manager** for the credentials: symmetrical with GCP, but each node
  needs an API key to read it, itself a secret to deliver, which Terraform would store.
- **TLS on the public endpoint only**: impossible with one leaf port per NATS server.
- **cert-manager** for the hub certificate (#139): automatic renewal, but the satellites
  still need the CA certificate from outside the cluster, and a session's hub is
  recreated each time; an offline CA, as for the NATS keys, is one tool and one secret.

## Consequences

- ➕ Satellites on any provider join the same fleet, encrypted, through the same rollouts.
- ➕ Leaf traffic is encrypted everywhere, the local fleet included.
- ➖ **A public port on the hub** (amends ADR-0005's "no external load balancer"). Mitigated:
  only while satellites outside GCP exist, TLS, per-node credentials, source ranges limited
  to their addresses; about $0.025/h while the hub runs; deleted in the teardown.
- ➖ **A CA to keep and certificates to renew** (one year). Mitigated: `orbit-creds` creates
  and renews them; backed up with the NATS keys; the runbook says when.
- ➖ **A manual step** for the satellites outside GCP (the SSH copy). Mitigated: one script,
  run once per session, after `apply`, as for GCP.
- ➖ No CI plan for Scaleway: a provider change is only planned locally.

## Implementation notes

- 2026-12-03 (#174): the CA's certificate is public, so it reaches the edge VMs through
  Terraform (`leaf_ca_cert`, rendered into the startup script) rather than with their
  credentials; on every edge cluster it is the `nats-leaf-ca` ConfigMap. The credentials
  themselves travel as decided (Secret Manager on GCP, SSH outside GCP).
