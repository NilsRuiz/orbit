#!/usr/bin/env bash
# Read-only views of the multi-cloud fleet, for the README's demo GIFs (docs/demo/*.tape)
# and for anyone watching a cloud session. Nothing here changes the cluster.
#
#   hack/demo/show.sh fleet            the satellites: provider, constellation, version
#   hack/demo/show.sh links            each satellite's leaf link to the hub: round trip
#   hack/demo/show.sh watch <version>  waits for Flux to start the Rollout to <version>,
#                                      then shows it live until Succeeded or Halted
#
# HUB_CONTEXT: the hub's kubectl context (default: the current one).
set -euo pipefail

ctx=${HUB_CONTEXT:-$(kubectl config current-context)}
k() { kubectl --context "$ctx" "$@"; }

fleet() {
  k get edgenodes -o custom-columns='SATELLITE:.metadata.name,PROVIDER:.metadata.labels.orbit\.io/provider,CONSTELLATION:.metadata.labels.orbit\.io/constellation,VERSION:.status.currentVersion,PHASE:.status.phase,LINK:.status.reachability'
}

# The leaves' round trips, as the hub's NATS measures them, with each node's provider.
links() {
  local providers
  providers=$(k get edgenodes -o json | jq -c '[.items[] | {key: .metadata.name, value: (.metadata.labels["orbit.io/provider"] // "?")}] | from_entries')
  k get --raw "/api/v1/namespaces/nats/pods/nats-0:8222/proxy/leafz" |
    jq -r --argjson p "$providers" '
      ["SATELLITE", "PROVIDER", "LEAF LINK", "ROUND TRIP"],
      (.leafs | sort_by(.name)[] | (.name | sub("-nats-leaf-0$"; "")) as $n
        | [$n, ($p[$n] // "?"), "TLS", .rtt])
      | @tsv' | column -t -s $'\t'
}

rollout_line() {
  k get rollout payload -o jsonpath='{.spec.fleetRef} → {.spec.targetVersion}: {.status.phase}, wave {.status.currentWave}, updated {.status.updated}, failed {.status.failed}, pending {.status.pending}'
}

watch_rollout() {
  local version=${1:?usage: show.sh watch <version>} phase
  echo "waiting for Flux to apply the release of $version…"
  until [ "$(k get rollout payload -o jsonpath='{.spec.targetVersion}')" = "$version" ]; do sleep 2; done
  while :; do
    phase=$(k get rollout payload -o jsonpath='{.status.phase}')
    clear
    echo "Rollout $(rollout_line)"
    echo
    fleet
    case "$phase" in Succeeded | Halted) break ;; esac
    sleep 2
  done
}

case ${1:-} in
  fleet) fleet ;;
  links) links ;;
  watch) watch_rollout "${2:-}" ;;
  *) echo "usage: $0 fleet | links | watch <version>" >&2; exit 2 ;;
esac
