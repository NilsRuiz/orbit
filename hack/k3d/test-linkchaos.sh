#!/usr/bin/env bash
# Checks linkchaos.sh on two throwaway containers, without a fleet: a "hub" serving iperf3
# on the shaped port (7422) and on a control port (7500), and a "satellite" whose link to
# hub:7422 is shaped. Run: make test-linkchaos. Needs Docker and the ifb module.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=hack/k3d/linkchaos.sh
. "$here/linkchaos.sh"

NET=orbit-linkchaos-test
HUBC=orbit-linkchaos-hub
SATC=orbit-linkchaos-sat
PORT=7422
CONTROL=7500
fails=0

cleanup() {
  docker rm -f "$HUBC" "$SATC" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
}
trap cleanup EXIT

ok() { echo "ok   $*"; }
ko() { echo "FAIL $*"; fails=$((fails + 1)); }

# rtt_ms <port>: median of 5 TCP connect times (one SYN / SYN-ACK round trip) to the hub.
rtt_ms() {
  # shellcheck disable=SC2016 # expanded in the netshoot container
  linkchaos_netns "$SATC" '
for _ in 1 2 3 4 5; do
  curl -s -o /dev/null -m 3 -w "%{time_connect}\n" "telnet://$HUB:$P" </dev/null || true
done | sort -n | sed -n 3p | awk "{printf \"%d\", \$1 * 1000}"' HUB="$hub_ip" P="$1"
}

# kbps <port> [-R]: iperf3 throughput in kbit/s, as measured by the receiving side, over
# 5 s after a 1 s ramp-up; -R measures hub → satellite. With -R, iperf3's JSON reports
# sum_received as 0: the client's own intervals (what it received) are used instead.
kbps() {
  # shellcheck disable=SC2016 # expanded in the netshoot container
  linkchaos_netns "$SATC" '
if [ -n "$R" ]; then
  q="[.intervals[] | select(.sum.omitted | not) | .sum] | (map(.bytes) | add) * 8 / (map(.seconds) | add) / 1000 | floor"
else
  q=".end.sum_received.bits_per_second / 1000 | floor"
fi
iperf3 -J -c "$HUB" -p "$P" -t 5 -O 1 $R | jq "$q"' HUB="$hub_ip" P="$1" R="${2:-}"
}

# shaping <container>: what linkchaos_shape leaves, as one line.
shaping() { linkchaos_show "$1" | tr '\n' ' '; }

cleanup
docker network create "$NET" >/dev/null
docker run -d --name "$HUBC" --net "$NET" "$LINKCHAOS_IMAGE" \
  sh -c "iperf3 -s -p $PORT -D && iperf3 -s -p $CONTROL" >/dev/null
docker run -d --name "$SATC" --net "$NET" "$LINKCHAOS_IMAGE" sleep infinity >/dev/null
hub_ip=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$HUBC")
sleep 1

base=$(rtt_ms $PORT)
echo "baseline: rtt ${base} ms"

# 1. Delay, each direction: +2 × 200 ms on the round trip, the control port untouched.
linkchaos_shape "$SATC" "$hub_ip" $PORT delay 200ms
linkchaos_shape "$SATC" "$hub_ip" $PORT delay 200ms # idempotent: same state
shaped=$(rtt_ms $PORT)
control=$(rtt_ms $CONTROL)
if [ "$shaped" -ge 380 ] && [ "$shaped" -le 600 ]; then ok "delay 200ms: rtt ${shaped} ms (expected ~400)"; else ko "delay 200ms: rtt ${shaped} ms (expected ~400)"; fi
if [ "$control" -lt 100 ]; then ok "control port untouched: rtt ${control} ms"; else ko "control port slowed: rtt ${control} ms"; fi
n=$(shaping "$SATC" | grep -o "netem" | wc -l)
if [ "$n" -eq 2 ]; then ok "applied twice: one netem per direction"; else ko "applied twice: $n netem qdiscs (expected 2)"; fi

# 2. Rate, both directions.
linkchaos_shape "$SATC" "$hub_ip" $PORT rate 256kbit
up=$(kbps $PORT)
down=$(kbps $PORT -R)
for d in "up:$up" "down:$down"; do
  v=${d#*:}
  if [ "$v" -ge 150 ] && [ "$v" -le 320 ]; then ok "rate 256kbit, ${d%%:*}: ${v} kbit/s"; else ko "rate 256kbit, ${d%%:*}: ${v} kbit/s (expected ~256)"; fi
done
control=$(kbps $CONTROL)
if [ "$control" -gt 10000 ]; then ok "control port not throttled: ${control} kbit/s"; else ko "control port throttled: ${control} kbit/s"; fi

# 3. Clear: nothing left, back to the baseline.
linkchaos_clear "$SATC" "$hub_ip"
linkchaos_clear "$SATC" "$hub_ip" # idempotent
left=$(shaping "$SATC")
after=$(rtt_ms $PORT)
if ! echo "$left" | grep -qE "netem|prio|ingress|$LINKCHAOS_IFB"; then ok "cleared: no qdisc or ifb left"; else ko "cleared: left $left"; fi
if [ "$after" -lt 100 ]; then ok "cleared: rtt ${after} ms"; else ko "cleared: rtt ${after} ms"; fi

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed"
  exit 1
fi
echo "all checks passed"
