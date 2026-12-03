# ADR-0013: Simulate bad satellite links with tc and iptables, on the satellite's side

- **Status**: Accepted
- **Date**: 2026-12-02

## Context

Phase 5 tests Orbit on the links it is designed for. A space link is rarely just up or
down: it has latency and loss, little bandwidth, and comes and goes with each orbit. The
k3d fleet (`hack/k3d/fleet.sh`) can only cut a satellite's link, silently, with iptables
rules on the hub's leaf port (#151).

Constraints:

- **The link joins separate clusters**: each satellite is its own k3s cluster, a Docker
  container on a shared network; its leaf node dials the hub's leaf port (7422).
- **Only that link may suffer.** Image pulls, Flux's fetches and the satellite's own API
  are not the space link: slowing them too would blur every experiment.
- **Both directions**: desired state flows hub → satellite, status satellite → hub.
- **A laptop's memory**: four clusters already need about 5 GB.
- **The k3s image has no `tc`.**

## Decision

Shape the link **on the satellite's side, in both directions**, with `tc` and iptables run
from a pinned `nicolaka/netshoot` container that shares the satellite node's network
namespace:

- **Satellite → hub**: a `prio` qdisc whose filter matches the hub's leaf IP and port sends
  that traffic to `netem` (delay, jitter, loss) or `tbf` (rate).
- **Hub → satellite**: the ingress traffic from that IP and port is redirected to an `ifb`
  device, which carries the same `netem` or `tbf`.
- **Cuts** stay the existing iptables `DROP` rules in `raw PREROUTING`.

A delay applies **in each direction**: it adds 2 × delay to the round trip.

## Alternatives considered

- **Chaos Mesh or Litmus**: their network faults act between pods of one cluster; Orbit's
  link joins clusters. Their controllers and daemons would also cost memory on each of the
  four clusters.
- **Toxiproxy**: a TCP proxy. The leaf would dial the proxy instead of the hub, which
  changes the topology under test, and it delays bytes, not packets: no real loss, no TCP
  retransmissions, which are exactly what a radio link causes (ADR-0006).
- **Pumba**: `netem` on a container's whole interface, with no filter by destination:
  image pulls and Flux would suffer too.
- **Shaping hub → satellite on the hub's side**: no `ifb`, but it changes the hub, and
  targeting one satellite there means matching its address after NAT.

## Consequences

- ➕ Only the space link suffers, in both directions; the rest of the fleet behaves normally.
- ➕ Packet-level faults: TCP sees real loss and retransmits, as on a radio link.
- ➕ Nothing new runs in the clusters; one image, already used by `hack/scripts/link.sh`,
  now pinned by digest.
- ➖ Needs the `ifb` and `sch_netem` kernel modules on the Docker host. Mitigation: the
  script fails with a clear message when they are missing; a test on throwaway containers
  (`make test-linkchaos`) checks the shaping without a fleet.
- ➖ The rules live in the satellite node's container: a restart of that container drops
  them silently. Mitigation: each command clears then sets its rules, so running it again
  restores the intended state.
