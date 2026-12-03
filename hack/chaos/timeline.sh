#!/usr/bin/env bash
# Samples the k3d fleet every few seconds, for the chaos experiments (docs/chaos/): one
# line per change of the Rollout, the EdgeNodes or the firing alerts, with its UTC time.
#
#   hack/chaos/timeline.sh [rollout] [interval]      until Ctrl-C (default: payload, 5)
#
# Columns: time | rollout target phase wave updated/failed/pending | each node
# version/phase/reachability | alerts firing in Alertmanager (but Watchdog, always on).
set -euo pipefail

rollout=${1:-payload}
every=${2:-5}
ctx=k3d-orbit-fleet-hub
am=/api/v1/namespaces/monitoring/services/kube-prometheus-stack-alertmanager:9093/proxy/api/v2/alerts

sample() {
  local r n a
  r=$(kubectl --context "$ctx" get rollout "$rollout" -o jsonpath='{.spec.targetVersion} {.status.phase} w{.status.currentWave} {.status.updated}/{.status.failed}/{.status.pending}' 2>/dev/null || echo "-")
  n=$(kubectl --context "$ctx" get edgenodes -o jsonpath='{range .items[*]}{.metadata.name}={.status.currentVersion}/{.status.phase}/{.status.reachability} {end}' 2>/dev/null || echo "-")
  a=$(kubectl --context "$ctx" get --raw "$am" 2>/dev/null |
    jq -r '[.[] | select(.status.state == "active" and .labels.alertname != "Watchdog") | .labels.alertname + (if .labels.node then "(" + .labels.node + ")" else "" end)] | unique | join(",")' 2>/dev/null || echo "?")
  echo "$r | $n| ${a:--}"
}

prev=""
while :; do
  cur=$(sample)
  if [ "$cur" != "$prev" ]; then
    echo "$(date -u +%H:%M:%SZ) | $cur"
    prev=$cur
  fi
  sleep "$every"
done
