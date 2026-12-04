#!/usr/bin/env bash
# Copies each Scaleway edge node's NATS credentials (ADR-0010) over SSH (ADR-0016): the
# value never enters the Terraform state nor the instance's user data. Each node's
# startup script waits for the file, puts it in the nats-leaf-creds Secret and removes it,
# then joins the hub. Run by the administrator after `apply` and bootstrap-hub.sh;
# idempotent: a node that already joined (no file waiting, its Secret made) is skipped.
#
#   hack/scaleway/upload-node-creds.sh
#
# SSH reaches the nodes as root, from master_authorized_cidrs, with a key registered in
# the Scaleway project (envs/dev scaleway_ssh_public_key_file).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
tf=(terraform -chdir="$root/infra/terraform/envs/dev")
log() { echo "==> $*"; }

for tool in terraform ssh scp jq go; do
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

# New instances: accept their host key once, then pin it (accept-new). No password prompt.
ssh_opts=(-o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=10)
dest=/etc/orbit/nats-creds # the edge-node-scaleway module's creds_file
# remote <ip> <command>: -n, or ssh reads the loop's input and the next nodes are skipped.
# The command is expanded here, on purpose ($dest).
remote() { ssh -n "${ssh_opts[@]}" "root@$1" "$2"; }

# wait_ssh <node> <ip>: until SSH answers. A changed host key is not transient: say so and
# stop (a recreated node that got an address used before). Other errors are shown as they
# come (the instance booting, SSH not up yet).
wait_ssh() {
  local node=$1 ip=$2 err
  until err=$(remote "$ip" true 2>&1); do
    if grep -q "REMOTE HOST IDENTIFICATION HAS CHANGED" <<<"$err"; then
      echo "$node: the host key of $ip changed. If $node was recreated (an apply after a" >&2
      echo "  destroy), forget the old key and run this script again: ssh-keygen -R $ip" >&2
      exit 1
    fi
    log "$node ($ip): SSH not ready: $(tail -n 1 <<<"$err")"
    sleep 10
  done
}

nodes=$("${tf[@]}" output -json scaleway_edge_nodes | jq -r 'to_entries[] | "\(.key) \(.value.public_ip)"')
if [ -z "$nodes" ]; then
  log "no Scaleway edge node (envs/dev scaleway_nodes is empty): nothing to do"
  exit 0
fi

while read -r node ip; do
  log "$node ($ip): waiting for SSH"
  wait_ssh "$node" "$ip"
  # Joined already: the startup script removed the file once the Secret was made.
  if remote "$ip" "k3s kubectl -n nats get secret nats-leaf-creds" >/dev/null 2>&1; then
    log "$node: already has its credentials, kept"
    continue
  fi
  "$creds_bin" node -node "$node" -out "$tmp/creds"
  # The startup script creates the directory (root only); the file lands with mode 0600.
  until remote "$ip" "test -d ${dest%/*}" 2>/dev/null; do
    log "$node: waiting for its startup script (k3s)"
    sleep 15
  done
  scp -q "${ssh_opts[@]}" "$tmp/creds" "root@$ip:$dest.tmp" </dev/null
  remote "$ip" "chmod 600 $dest.tmp && mv $dest.tmp $dest"
  rm -f "$tmp/creds"
  log "$node: credentials copied; it joins the hub on its own"
done <<<"$nodes"
