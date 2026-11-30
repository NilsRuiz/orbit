#!/usr/bin/env bash
# Uploads each edge node's NATS credentials (ADR-0010) to its Secret Manager secret, which
# Terraform created empty: the value never enters the Terraform state. Each VM's startup
# script waits for its secret, then joins the hub. Run by the administrator; idempotent:
# a secret that already has a version is kept (ROTATE=1 adds a new one).
#
#   PROJECT_ID=my-project hack/gcp/upload-node-creds.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
tf=(terraform -chdir="$root/infra/terraform/envs/dev")
project=${PROJECT_ID:?set PROJECT_ID to the GCP project}
log() { echo "==> $*"; }

for tool in terraform gcloud jq go; do
  command -v "$tool" >/dev/null || { echo "$tool is required" >&2; exit 1; }
done

creds_bin=$(mktemp -d)/orbit-creds
(cd "$root/agent" && go build -o "$creds_bin" ./cmd/orbit-creds)
if ! "$creds_bin" hub-config >/dev/null 2>&1; then
  echo "No NATS keys found: run bootstrap-hub.sh first (same keys)." >&2
  exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

"${tf[@]}" output -json edge_nodes | jq -r 'to_entries[] | "\(.key) \(.value.nats_creds_secret)"' |
  while read -r node secret; do
    if [ "${ROTATE:-}" != 1 ] && [ -n "$(gcloud secrets versions list "$secret" --project "$project" \
      --filter=state:enabled --limit=1 --format='value(name)')" ]; then
      log "$node: $secret has credentials, kept"
      continue
    fi
    "$creds_bin" node -node "$node" -out "$tmp/creds"
    gcloud secrets versions add "$secret" --project "$project" --data-file="$tmp/creds" >/dev/null
    rm -f "$tmp/creds"
    log "$node: credentials uploaded to $secret"
  done
