#!/usr/bin/env bash
# Bootstraps the GKE hub once infra/terraform/envs/dev is applied (infra/terraform/README.md).
# Run by the administrator: it writes to a cloud cluster, the one manual step there
# (gitops/README.md, "Bootstrap"). Idempotent.
#
#   1. kubeconfig entry for the hub (the hub_get_credentials output);
#   2. the orbit-hub ConfigMap: LEAF_LB_IP, the address Terraform reserved for the leaf port,
#      and with satellites outside GCP (ADR-0016) the public one and its allowlist;
#   3. the NATS Secrets (ADR-0010): the hub's auth config and the operator's credentials,
#      issued with orbit-creds from the keys in $ORBIT_NATS_KEYS (never printed);
#   4. the single apply of gitops/clusters/hub-dev/flux-system (GCP satellites only), or of
#      gitops/clusters/hub-dev-multicloud/flux-system (some outside GCP). Flux does the rest from Git,
#      including the fleets and rollouts of gitops/fleets/dev. Re-running it on a hub
#      bootstrapped from gitops/clusters/hub moves that hub to hub-dev.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
tf=(terraform -chdir="$root/infra/terraform/envs/dev")
log() { echo "==> $*"; }

for tool in terraform gcloud kubectl go; do
  command -v "$tool" >/dev/null || { echo "$tool is required" >&2; exit 1; }
done

creds_bin=$(mktemp -d)/orbit-creds
(cd "$root/agent" && go build -o "$creds_bin" ./cmd/orbit-creds)
if ! "$creds_bin" hub-config >/dev/null 2>&1; then
  echo "No NATS keys found. Create them once, keep them offline and backed up:" >&2
  echo "  (cd agent && go run ./cmd/orbit-creds init)" >&2
  exit 1
fi
if ! "$creds_bin" tls-ca-cert >/dev/null 2>&1; then
  echo "No leaf CA found (ADR-0016). Create it once, next to the NATS keys, and back it up:" >&2
  echo "  (cd agent && go run ./cmd/orbit-creds tls-ca)" >&2
  exit 1
fi

log "kubeconfig for the hub"
bash -c "$("${tf[@]}" output -raw hub_get_credentials)"
ctx=$(kubectl config current-context)
log "context: $ctx"
leaf_ip=$("${tf[@]}" output -raw hub_leaf_ip)
# Satellites outside GCP (envs/dev edge_external_cidrs): a public leaf address too.
public_ip=$("${tf[@]}" output -raw hub_leaf_public_ip)
entrypoint=hub-dev
sans=$leaf_ip
if [ -n "$public_ip" ]; then
  entrypoint=hub-dev-multicloud
  sans="$leaf_ip,$public_ip"
fi
log "entrypoint: gitops/clusters/$entrypoint"

ns() { kubectl create namespace "$1" --dry-run=client -o yaml | kubectl apply --server-side -f - >/dev/null; }
ns flux-system
ns nats
ns operator-system

hub_values=(--from-literal=LEAF_LB_IP="$leaf_ip")
if [ -n "$public_ip" ]; then
  hub_values+=(--from-literal=LEAF_PUBLIC_IP="$public_ip"
    --from-literal=LEAF_PUBLIC_SOURCE_RANGES="$("${tf[@]}" output -raw leaf_public_source_ranges)")
fi
kubectl -n flux-system create configmap orbit-hub "${hub_values[@]}" \
  --dry-run=client -o yaml | kubectl apply --server-side --force-conflicts -f - >/dev/null
log "orbit-hub: LEAF_LB_IP=$leaf_ip${public_ip:+, LEAF_PUBLIC_IP=$public_ip}"

# secret <namespace> <name> <key> <orbit-creds args...>: created unless it exists, from a
# private temporary directory; re-issuing would reconnect the operator for nothing.
secret() {
  local ns=$1 name=$2 key=$3 tmp
  shift 3
  if kubectl -n "$ns" get secret "$name" >/dev/null 2>&1; then
    log "$ns/$name exists, kept"
    return
  fi
  tmp=$(mktemp -d)
  if [ "$1" = hub-config ]; then
    "$creds_bin" hub-config >"$tmp/$key"
  else
    "$creds_bin" "$@" -out "$tmp/$key"
  fi
  kubectl -n "$ns" create secret generic "$name" --from-file="$key=$tmp/$key" >/dev/null
  rm -rf "$tmp"
  log "$ns/$name created"
}
secret nats nats-auth auth.conf hub-config
secret operator-system orbit-operator-nats operator.creds operator

# The hub's leaf certificate (ADR-0016), for the addresses the satellites dial: internal,
# and public with satellites outside GCP. The hub is recreated each session: issued once
# per cluster, like the other Secrets.
if kubectl -n nats get secret nats-leaf-tls >/dev/null 2>&1; then
  log "nats/nats-leaf-tls exists, kept"
else
  tmp=$(mktemp -d)
  "$creds_bin" tls-hub -san "$sans" -out-cert "$tmp/cert" -out-key "$tmp/private"
  kubectl -n nats create secret tls nats-leaf-tls --cert="$tmp/cert" --key="$tmp/private" >/dev/null
  rm -rf "$tmp"
  log "nats/nats-leaf-tls created for $sans"
fi

log "Flux: the single bootstrap apply"
# The first pass creates the Flux CRDs; the sync objects need them registered.
kubectl apply --server-side --force-conflicts -k "$root/gitops/clusters/$entrypoint/flux-system" >/dev/null 2>&1 ||
  { sleep 5; kubectl apply --server-side --force-conflicts -k "$root/gitops/clusters/$entrypoint/flux-system" >/dev/null; }

log "done. Follow it with: flux get kustomizations --watch (flux-system, nats-hub, operator, fleets)"
log "then upload the edge nodes' credentials: hack/gcp/upload-node-creds.sh"
