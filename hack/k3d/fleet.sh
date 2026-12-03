#!/usr/bin/env bash
# The local fleet on k3d, everything from GitOps: a hub cluster (gitops/clusters/hub) and
# three satellites (gitops/clusters/edge) on one Docker network.
#
#   fleet.sh up                    create or update the fleet (idempotent)
#   fleet.sh down                  delete it
#   fleet.sh link-cut <node>       silently drop the node's traffic to the hub's leaf port
#   fleet.sh link-degrade <node> [delay] [jitter] [loss]
#                                  latency and loss on that link, each direction
#                                  (default 800ms 200ms 20%)
#   fleet.sh link-throttle <node> <rate>
#                                  bandwidth on that link, each direction (e.g. 32kbit)
#   fleet.sh link-flap <node> <up> <down>
#                                  orbits: in range <up>, cut <down> (e.g. 4m 6m), until Ctrl-C
#   fleet.sh link-restore <node>   undo all of them
#
# SOURCE=github (default): the clusters pull main from GitHub, as in the cloud.
# SOURCE=local: they pull this working tree, served from a local OCI registry, to try a
#   GitOps change before merging it. Re-run `up` to publish new changes (Flux polls 1m).
set -euo pipefail

K3S_IMAGE=rancher/k3s:v1.37.2-k3s1 # Kubernetes minor of envtest and the hub (hub.sh)
FLUX_CLI=ghcr.io/fluxcd/flux-cli:v2.10.1 # same Flux as gitops/flux
NET=orbit-fleet
HUB=orbit-fleet-hub
SATS=(sat-1 sat-2 sat-3)
# Same constellations as the docker compose fleet (hack/compose).
declare -A LABELS=([sat-1]=orbit.io/constellation=alpha [sat-2]=orbit.io/constellation=alpha
  [sat-3]=orbit.io/constellation=beta)
REGISTRY=orbit-fleet-registry
REGISTRY_PORT=5098
SOURCE=${SOURCE:-github}
LINK_RULE=orbit-fleet-link-cut

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=hack/k3d/linkchaos.sh
. "$root/hack/k3d/linkchaos.sh"
log() { echo "==> $*"; }
kc() { kubectl --context "k3d-$1" "${@:2}"; }

cluster_up() { # cluster_up <name>
  if k3d cluster get "$1" >/dev/null 2>&1; then
    return
  fi
  log "cluster $1"
  k3d cluster create "$1" --image "$K3S_IMAGE" --network "$NET" \
    --k3s-arg "--disable=traefik@server:*" --wait >/dev/null
}

# localize rewrites a copy of the repository for SOURCE=local: the flux-system source is
# the local registry's OCIRepository instead of GitHub. Nothing else changes.
localize() { # localize <copy root>
  python3 - "$1" "oci://$REGISTRY:5000/orbit-gitops" <<'EOF2'
import pathlib, re, sys
root, url = pathlib.Path(sys.argv[1]), sys.argv[2]
for sync in root.glob("gitops/clusters/*/flux-system/gotk-sync.yaml"):
    s = sync.read_text()
    s, n = re.subn(
        r"kind: GitRepository\n(metadata:\n  name: flux-system\n  namespace: flux-system\nspec:\n  interval: 1m\n)"
        r"  url: \S+\n  ref:\n    branch: main\n",
        lambda m: f"kind: OCIRepository\n{m.group(1)}  url: {url}\n  insecure: true\n  ref:\n    tag: local\n", s)
    if n != 1:
        sys.exit(f"{sync}: GitRepository flux-system not found")
    sync.write_text(s)
for p in (root / "gitops/clusters").rglob("*.yaml"):
    t = p.read_text()
    p.write_text(t.replace("    kind: GitRepository\n    name: flux-system", "    kind: OCIRepository\n    name: flux-system"))
EOF2
}

# copy_tree copies what the clusters fetch: gitops/, and operator/config built by the hub.
copy_tree() { # copy_tree <dest>
  mkdir -p "$1/operator"
  cp -r "$root/gitops" "$1/"
  cp -r "$root/operator/config" "$1/operator/"
  localize "$1"
}

# publish_local pushes the working tree, as the clusters fetch it, to the local registry.
publish_local() {
  if ! docker container inspect "$REGISTRY" >/dev/null 2>&1; then
    # Restarted with Docker, like the k3d clusters: they fetch their source from it.
    docker run -d --name "$REGISTRY" --restart unless-stopped --network "$NET" \
      -p "127.0.0.1:$REGISTRY_PORT:5000" registry:2 >/dev/null
  fi
  local src
  src=$(mktemp -d)
  copy_tree "$src"
  chmod -R a+rX "$src" # the flux CLI container runs as another user
  # Mounted under /tmp: flux writes its temporary archive next to the source path.
  docker run --rm --network host -v "$src:/tmp/src:ro" "$FLUX_CLI" push artifact \
    "oci://localhost:$REGISTRY_PORT/orbit-gitops:local" --path /tmp/src --source local \
    --revision "local@sha1:$(git -C "$root" rev-parse HEAD)" >/dev/null
  rm -rf "$src"
  log "working tree published to the local registry"
}

# bootstrap applies a cluster's flux-system, the single manual apply (gitops/README.md).
bootstrap() { # bootstrap <cluster> <hub|edge>
  local dir="$root/gitops/clusters/$2/flux-system" copy=""
  if [ "$SOURCE" = local ]; then
    copy=$(mktemp -d)
    copy_tree "$copy"
    dir="$copy/gitops/clusters/$2/flux-system"
  fi
  # The first pass creates the Flux CRDs; the sync objects need them registered.
  kc "$1" apply --server-side --force-conflicts -k "$dir" >/dev/null 2>&1 ||
    kc "$1" apply --server-side --force-conflicts -k "$dir" >/dev/null
  [ -z "$copy" ] || rm -rf "$copy"
}

wait_ready() { # wait_ready <cluster> <kustomization>...
  local c=$1 ks
  shift
  for ks in "$@"; do
    kc "$c" -n flux-system wait kustomization "$ks" --for=condition=Ready --timeout=10m >/dev/null ||
      { echo "kustomization $ks not ready on $c" >&2; kc "$c" -n flux-system get kustomizations >&2; exit 1; }
  done
}

configmap() { # configmap <cluster> <name> <key=value>...
  local c=$1 name=$2
  shift 2
  kc "$c" create namespace flux-system --dry-run=client -o yaml | kc "$c" apply --server-side -f - >/dev/null
  kc "$c" -n flux-system create configmap "$name" "${@/#/--from-literal=}" --dry-run=client -o yaml |
    kc "$c" apply --server-side --force-conflicts -f - >/dev/null
}

# NATS credentials (ADR-0010). The local fleet has its own throwaway keys, apart from the
# real ones (orbit-creds' default ~/.config/orbit/nats): it never issues with those.
FLEET_NATS_KEYS=${FLEET_NATS_KEYS:-${XDG_CACHE_HOME:-$HOME/.cache}/orbit/fleet-nats}
CREDS_BIN=""

orbit_creds() {
  if [ -z "$CREDS_BIN" ]; then
    CREDS_BIN=$(mktemp -d)/orbit-creds
    (cd "$root/agent" && go build -o "$CREDS_BIN" ./cmd/orbit-creds)
  fi
  "$CREDS_BIN" "$@" -keys "$FLEET_NATS_KEYS"
}

# secret_from creates Secret <name> in <namespace> from what an orbit-creds command writes,
# unless it exists: re-issuing on every `up` would reconnect every leaf. The content goes
# from a private temporary directory to the API, and is never printed.
# The leaf port is TLS (ADR-0016). The fleet's leaf CA is kept with its NATS keys.
leaf_ca() {
  if ! orbit_creds tls-ca-cert >/dev/null 2>&1; then
    orbit_creds tls-ca 2>/dev/null
    log "local fleet leaf CA created in $FLEET_NATS_KEYS"
  fi
}

# hub_node_ip is the hub node's address on the Docker network: the k3s service load
# balancer serves the leaf port there, so it is what the satellites dial.
hub_node_ip() {
  docker inspect "k3d-$HUB-server-0" -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}"
}

# hub_tls <ip>: the hub's leaf certificate for <ip>, a TLS Secret, issued again when that
# address changed (a Docker restart). Annotated with the address it was issued for.
hub_tls() {
  local ip=$1 cur tmp
  kc "$HUB" create namespace nats --dry-run=client -o yaml | kc "$HUB" apply --server-side -f - >/dev/null
  cur=$(kc "$HUB" -n nats get secret nats-leaf-tls -o jsonpath='{.metadata.annotations.orbit\.io/leaf-ip}' 2>/dev/null || true)
  [ "$cur" = "$ip" ] && return
  tmp=$(mktemp -d)
  orbit_creds tls-hub -san "$ip" -out-cert "$tmp/cert" -out-key "$tmp/private"
  kc "$HUB" -n nats create secret tls nats-leaf-tls --cert="$tmp/cert" --key="$tmp/private" \
    --dry-run=client -o yaml | kc "$HUB" apply --server-side --force-conflicts -f - >/dev/null
  kc "$HUB" -n nats annotate --overwrite secret nats-leaf-tls "orbit.io/leaf-ip=$ip" >/dev/null
  rm -rf "$tmp"
  log "hub: leaf certificate for $ip"
  # Replacing one: the running NATS must load the new certificate.
  if [ -n "$cur" ] && kc "$HUB" -n nats get statefulset nats >/dev/null 2>&1; then
    kc "$HUB" -n nats rollout restart statefulset nats >/dev/null
    log "hub: NATS restarted for its new leaf certificate"
  fi
}

# leaf_ca_configmap <cluster>: the leaf CA's certificate, public, for the satellite's leaf.
leaf_ca_configmap() {
  local c=$1 tmp
  tmp=$(mktemp -d)
  orbit_creds tls-ca-cert >"$tmp/ca.crt"
  kc "$c" create namespace nats --dry-run=client -o yaml | kc "$c" apply --server-side -f - >/dev/null
  kc "$c" -n nats create configmap nats-leaf-ca --from-file=ca.crt="$tmp/ca.crt" --dry-run=client -o yaml |
    kc "$c" apply --server-side --force-conflicts -f - >/dev/null
  rm -rf "$tmp"
}

secret_from() { # secret_from <cluster> <namespace> <name> <key> <orbit-creds args...>
  local c=$1 ns=$2 name=$3 key=$4 tmp
  shift 4
  kc "$c" create namespace "$ns" --dry-run=client -o yaml | kc "$c" apply --server-side -f - >/dev/null
  if kc "$c" -n "$ns" get secret "$name" >/dev/null 2>&1; then
    return
  fi
  tmp=$(mktemp -d)
  if [ "$1" = hub-config ]; then
    orbit_creds hub-config >"$tmp/$key"
  else
    orbit_creds "$@" -out "$tmp/$key"
  fi
  kc "$c" -n "$ns" create secret generic "$name" --from-file="$key=$tmp/$key" >/dev/null
  rm -rf "$tmp"
}

# nats_keys creates the local fleet's keys on the first `up`.
nats_keys() {
  if ! orbit_creds hub-config >/dev/null 2>&1; then
    orbit_creds init 2>/dev/null
    log "local fleet NATS keys created in $FLEET_NATS_KEYS"
  fi
}

# hub_leaf_ip is the hub leaf port's current address, for the link-cut rules.
hub_leaf_ip() {
  kc "$HUB" -n nats get service nats-leafnodes -o jsonpath='{.status.loadBalancer.ingress[0].ip}'
}

# check_inotify refuses to start with a low inotify instance limit. Every k3s cluster uses
# several, the limit is per user (root for all of them), and when it runs out a cluster's
# containerd never starts its CRI service ("failed to create fsnotify watcher: too many
# open files"): the cluster waits forever with no node.
check_inotify() {
  local want=512 have
  have=$(sysctl -n fs.inotify.max_user_instances 2>/dev/null) || return 0 # not Linux
  if [ "$have" -lt "$want" ]; then
    echo "fs.inotify.max_user_instances is $have: four k3s clusters need about $want." >&2
    echo "  sudo sysctl fs.inotify.max_user_instances=$want" >&2
    echo "  (to keep it: echo 'fs.inotify.max_user_instances=$want' | sudo tee /etc/sysctl.d/99-inotify.conf)" >&2
    exit 1
  fi
}

up() {
  check_inotify
  docker network inspect "$NET" >/dev/null 2>&1 || docker network create "$NET" >/dev/null
  if [ "$SOURCE" = local ]; then publish_local; fi

  cluster_up "$HUB"
  # Satellites reach the hub's leaf port from the Docker network, not the GCP edge subnet.
  configmap "$HUB" orbit-hub "LEAF_SOURCE_RANGE=$(docker network inspect "$NET" -f '{{(index .IPAM.Config 0).Subnet}}')"
  # Before the bootstrap: NATS and the operator need them to start.
  nats_keys
  leaf_ca
  hub_tls "$(hub_node_ip)"
  secret_from "$HUB" nats nats-auth auth.conf hub-config
  secret_from "$HUB" operator-system orbit-operator-nats operator.creds operator
  bootstrap "$HUB" hub
  log "hub: waiting for NATS and the operator"
  wait_ready "$HUB" flux-system nats-hub operator
  # The leaf port is served on the hub's node (k3s service load balancer), at its IP on the
  # Docker network: pods do not resolve container names. A Docker restart may change that
  # IP: running `up` again refreshes it on every satellite.
  local ip=""
  for _ in $(seq 60); do
    ip=$(hub_leaf_ip) && [ -n "$ip" ] && break
    sleep 2
  done
  [ -n "$ip" ] || { echo "hub leaf service has no address" >&2; exit 1; }
  if [ "$ip" != "$(hub_node_ip)" ]; then
    echo "hub leaf service at $ip, but its certificate is for the node's $(hub_node_ip)" >&2
    exit 1
  fi
  local hub_leaf="$ip:7422"
  log "hub leaf port: $hub_leaf"

  local sat
  for sat in "${SATS[@]}"; do
    cluster_up "orbit-fleet-$sat"
    configmap "orbit-fleet-$sat" orbit-node "NODE_ID=$sat" "NODE_LABELS=${LABELS[$sat]}" \
      "HUB_LEAF_URL=nats-leaf://$hub_leaf"
    secret_from "orbit-fleet-$sat" nats nats-leaf-creds node.creds node -node "$sat"
    leaf_ca_configmap "orbit-fleet-$sat"
    bootstrap "orbit-fleet-$sat" edge
    # Substitute the possibly new HUB_LEAF_URL now rather than at the next interval.
    kc "orbit-fleet-$sat" -n flux-system annotate --overwrite kustomization nats-leaf \
      "reconcile.fluxcd.io/requestedAt=$(date +%s)" >/dev/null 2>&1 || true
  done
  for sat in "${SATS[@]}"; do
    log "$sat: waiting for the leaf node, the payload and the agent"
    wait_ready "orbit-fleet-$sat" flux-system nats-leaf payload agent
  done
  # Reachable, not just registered: an EdgeNode outlives its satellite's link.
  log "waiting for the satellites to be reachable from the hub"
  for sat in "${SATS[@]}"; do
    local reach=""
    for _ in $(seq 90); do
      # Not found yet is normal: the agent registers once its pod runs (|| true under set -e).
      reach=$(kc "$HUB" get edgenode "$sat" -o jsonpath='{.status.reachability}' 2>/dev/null || true)
      [ "$reach" = Reachable ] && break
      sleep 2
    done
    [ "$reach" = Reachable ] || { echo "$sat is not reachable from the hub" >&2; exit 1; }
  done
  kc "$HUB" get edgenodes -o wide
}

down() {
  local c
  for c in "$HUB" "${SATS[@]/#/orbit-fleet-}"; do
    k3d cluster delete "$c" >/dev/null 2>&1 || true
  done
  docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  log "fleet deleted"
}

# The satellite's node container drops its traffic to and from the hub's leaf port: a
# silent radio loss, like `make link-blackhole` in docker compose. The leaf's pings detect
# it (ADR-0006); the agent keeps its local leaf, and kubectl still reaches the satellite.
sat_box() { # sat_box <node>: the satellite's node container
  [[ " ${SATS[*]} " == *" $1 "* ]] || { echo "unknown node: $1 (${SATS[*]})" >&2; exit 2; }
  echo "k3d-orbit-fleet-$1-server-0"
}

cut_rules() { # cut_rules <cut|uncut> <node>
  local box ip r
  box=$(sat_box "$2")
  ip=$(hub_leaf_ip)
  local rules=("-d $ip -p tcp --dport 7422" "-s $ip -p tcp --sport 7422")
  # raw PREROUTING, not FORWARD: kube-router (k3s network policies) periodically moves its
  # own jump back to the top of FORWARD, and its chain accepts pod traffic before a DROP
  # there. The cut then silently ended after a minute or two. raw PREROUTING is the first
  # hook, before connection tracking, and nothing in k3s manages it.
  for r in "${rules[@]}"; do
    # shellcheck disable=SC2086 # the rule is a list of iptables arguments
    while docker exec "$box" iptables -t raw -D PREROUTING $r -m comment --comment "$LINK_RULE" -j DROP 2>/dev/null; do :; done
    # Rules of an older fleet.sh, in FORWARD.
    # shellcheck disable=SC2086
    while docker exec "$box" iptables -D FORWARD $r -m comment --comment "$LINK_RULE" -j DROP 2>/dev/null; do :; done
    if [ "$1" = cut ]; then
      # shellcheck disable=SC2086
      docker exec "$box" iptables -t raw -I PREROUTING $r -m comment --comment "$LINK_RULE" -j DROP
    fi
  done
}

link() { # link <cut|restore> <node>
  local node=$2
  if [ "$1" = cut ]; then
    cut_rules cut "$node"
    log "$node: link cut (traffic to $(hub_leaf_ip):7422 silently dropped)"
  else
    local box
    box=$(sat_box "$node")
    cut_rules uncut "$node"
    linkchaos_clear "$box" "$(hub_leaf_ip)"
    log "$node: link restored (no cut, no shaping)"
  fi
}

# Latency, loss and bandwidth on the same link only, in each direction (ADR-0013): image
# pulls and Flux keep a clean network. Each call replaces the previous shaping; a cut
# (link-cut, link-flap) is independent of it and combines with it.
link_degrade() { # link_degrade <node> [delay] [jitter] [loss]
  local delay=${2:-800ms} jitter=${3:-200ms} loss=${4:-20%} box
  box=$(sat_box "$1") # an assignment, so that set -e stops on an unknown node
  linkchaos_shape "$box" "$(hub_leaf_ip)" 7422 delay "$delay" "$jitter" loss "$loss"
  log "$1: link degraded ($delay ± $jitter and $loss loss, each direction)"
}

link_throttle() { # link_throttle <node> <rate>
  local box
  box=$(sat_box "$1")
  linkchaos_shape "$box" "$(hub_leaf_ip)" 7422 rate "$2"
  log "$1: link throttled ($2, each direction)"
}

# Orbits: in range for <up>, then out of range (a silent cut) for <down>, until stopped.
# Ctrl-C leaves the node in range; shaping set before stays.
link_flap() { # link_flap <node> <up> <down>
  local node=$1 up=$2 down=$3
  sat_box "$node" >/dev/null
  trap 'cut_rules uncut "$node"; echo "$(date -u +%H:%M:%SZ) $node: in range (stopped)"; exit 0' INT TERM
  log "$node: orbiting, $up in range, $down out of range (Ctrl-C to stop)"
  while :; do
    cut_rules uncut "$node"
    echo "$(date -u +%H:%M:%SZ) $node: in range"
    sleep "$up" & wait $!
    cut_rules cut "$node"
    echo "$(date -u +%H:%M:%SZ) $node: out of range"
    sleep "$down" & wait $!
  done
}

case ${1:-} in
  up) up ;;
  down) down ;;
  link-cut) link cut "${2:?node}" ;;
  link-restore) link restore "${2:?node}" ;;
  link-degrade) link_degrade "${2:?node}" "${@:3}" ;;
  link-throttle) link_throttle "${2:?node}" "${3:?rate, e.g. 32kbit}" ;;
  link-flap) link_flap "${2:?node}" "${3:?time in range, e.g. 4m}" "${4:?time out of range, e.g. 6m}" ;;
  *) echo "usage: $0 up|down|link-cut|link-degrade|link-throttle|link-flap|link-restore <node> [args]" >&2; exit 2 ;;
esac
