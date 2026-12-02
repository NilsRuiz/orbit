#!/usr/bin/env bash
# Shape one TCP link of a container, in both directions, with tc (ADR-0013). Sourced by
# fleet.sh and test-linkchaos.sh; the link is <ip>:<port> as seen from the container.
#
#   linkchaos_shape <container> <ip> <port> <netem args...>   e.g. delay 800ms 200ms loss 20%
#   linkchaos_clear <container> <ip>                          remove all shaping
#   linkchaos_show  <container>                               the container's qdiscs
#
# Container → ip:port: a prio qdisc sends the matching packets to its 4th band, which
# carries netem; the three default bands keep every other flow as it was. ip:port →
# container: ingress packets from ip:port are redirected to an ifb device carrying the same
# netem. A delay therefore applies in each direction. The k3s image has no tc: everything
# runs from a netshoot container sharing the target's network namespace.

# shellcheck disable=SC2034 # used by the scripts that source this file
LINKCHAOS_IMAGE=nicolaka/netshoot:v0.17@sha256:7c6d613e96cbd29bc74f2d1d35035eeb2ec5e7b1cfbbc3277bd697bc3db7b40a
LINKCHAOS_IFB=ifb-orbit

# linkchaos_netns <container> <script> [VAR=value...]: runs a shell script in the
# container's network namespace, with NET_ADMIN. The variables are passed in the
# environment, never interpolated into the script.
linkchaos_netns() {
  local target=$1 script=$2 env=() kv
  shift 2
  for kv in "$@"; do env+=(-e "$kv"); done
  docker run --rm --net "container:$target" --cap-add NET_ADMIN "${env[@]}" \
    "$LINKCHAOS_IMAGE" sh -euc "$script"
}

# The device routing to $IP, and the removal of everything linkchaos_shape sets. Removing
# the root qdisc restores the device's default one. Errors are ignored: a part may be absent.
# shellcheck disable=SC2016 # expanded in the netshoot container
_LINKCHAOS_CLEAR='
dev=$(ip route get "$IP" | sed -n "s/.* dev \([^ ]*\).*/\1/p" | head -n1)
[ -n "$dev" ] || { echo "linkchaos: no route to $IP" >&2; exit 1; }
tc qdisc del dev "$dev" root 2>/dev/null || true
tc qdisc del dev "$dev" ingress 2>/dev/null || true
ip link del "$IFB" 2>/dev/null || true
'

linkchaos_shape() {
  local target=$1 ip=$2 port=$3
  shift 3
  [ $# -gt 0 ] || { echo "linkchaos_shape: missing netem arguments" >&2; return 2; }
  # shellcheck disable=SC2016 # expanded in the netshoot container
  linkchaos_netns "$target" "$_LINKCHAOS_CLEAR"'
ip link add "$IFB" type ifb 2>/dev/null || {
  echo "linkchaos: cannot create an ifb device: load the module on the Docker host (sudo modprobe ifb)" >&2
  exit 1
}
ip link set "$IFB" up
# 4 bands; the default priomap only uses bands 1-3, so band 4 holds the link alone.
tc qdisc add dev "$dev" root handle 1: prio bands 4 priomap 1 2 2 2 1 2 0 0 1 1 1 1 1 1 1 1
tc qdisc add dev "$dev" parent 1:4 handle 40: netem $NETEM
tc filter add dev "$dev" parent 1: protocol ip prio 1 u32 \
  match ip dst "$IP"/32 match ip dport "$PORT" 0xffff flowid 1:4
tc qdisc add dev "$dev" handle ffff: ingress
tc filter add dev "$dev" parent ffff: protocol ip prio 1 u32 \
  match ip src "$IP"/32 match ip sport "$PORT" 0xffff \
  action mirred egress redirect dev "$IFB"
tc qdisc add dev "$IFB" root netem $NETEM
' IP="$ip" PORT="$port" IFB="$LINKCHAOS_IFB" NETEM="$*"
}

linkchaos_clear() { # linkchaos_clear <container> <ip>: <ip> picks the device
  linkchaos_netns "$1" "$_LINKCHAOS_CLEAR" IP="$2" IFB="$LINKCHAOS_IFB"
}

linkchaos_show() {
  # shellcheck disable=SC2016 # expanded in the netshoot container
  linkchaos_netns "$1" 'tc qdisc show | grep -v "noqueue"; ip -br link show type ifb' || true
}
