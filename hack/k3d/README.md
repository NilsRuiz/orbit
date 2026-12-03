# Local Kubernetes with k3d

Two local setups. Both pin k3s to `v1.37.2-k3s1`, the Kubernetes minor envtest uses.

## The Kubernetes fleet (phase 3): `make fleet-up`

`fleet.sh up` brings up the whole fleet **from GitOps**, like the cloud:

- `orbit-fleet-hub` runs `gitops/clusters/hub`: NATS, then the operator;
- `orbit-fleet-sat-1..3` run `gitops/clusters/edge`: leaf NATS, the payload, the agent.

They share the Docker network `orbit-fleet`. NATS is authenticated as in the cloud
(ADR-0010).

- **Keys**: on its first run, `up` creates **throwaway** keys for the local fleet, in
  `~/.cache/orbit/fleet-nats` (`FLEET_NATS_KEYS`). They are kept apart from the real ones
  (`~/.config/orbit/nats`): the local fleet never issues with those.
- **Secrets**: `up` creates the hub's auth config, the operator's credentials and each
  satellite's credentials as Secrets, unless they already exist.

Each cluster gets the single bootstrap apply of its `flux-system` (gitops/README.md), plus
its per-cluster ConfigMap:

- `orbit-node` on each satellite: `NODE_ID`, `NODE_LABELS` (same constellations as docker
  compose), and `HUB_LEAF_URL`;
- `orbit-hub` on the hub: `LEAF_SOURCE_RANGE`, the Docker network.

The command is idempotent.

**Requirements**:

- About 5 GB of RAM: stop the docker compose fleet first (`make dev-down`).
- **On Linux, `fs.inotify.max_user_instances` of at least 512.** The default is 128, and
  four k3s clusters share it. When it runs out, a cluster's containerd never starts its
  CRI service ("failed to create fsnotify watcher: too many open files"), and that cluster
  waits forever with no node. `fleet.sh up` refuses to start below 512 and prints the
  `sysctl` to run.

```bash
make fleet-up                     # from GitHub main
SOURCE=local make fleet-up        # from this working tree (local OCI registry)
make fleet-demo-apply             # demo Fleet + Rollout on the hub
make fleet-release VERSION=1.2.0
make fleet-watch                  # second terminal
make fleet-link-cut NODE=sat-1    # silent radio loss; fleet-link-restore NODE=sat-1
make fleet-down
```

**Bad links** (ADR-0013). Each one acts on the satellite's link to the hub's leaf port only,
in each direction; `make fleet-link-restore NODE=sat-1` undoes all of them.

```bash
make fleet-link-degrade NODE=sat-1                  # 800ms ± 200ms, 20% loss, each direction
make fleet-link-degrade NODE=sat-1 DELAY=200ms JITTER=50ms LOSS=5%
make fleet-link-throttle NODE=sat-1 RATE=32kbit     # bandwidth, each direction
make fleet-link-flap NODE=sat-1 UP=4m DOWN=6m       # orbits until Ctrl-C (back in range)
make test-linkchaos                                 # checks the shaping, no fleet needed
```

Measured on the k3d fleet (the leaf's own RTT to the hub, from its `/leafz`, pings every
10 s):

| Link | sat-1 leaf RTT | What the fleet does |
|---|---|---|
| clean | ~0.5 ms | — |
| `DELAY=200ms JITTER=50ms LOSS=5%` | ~410 ms | stays `Reachable`, no reconnection in 90 s |
| `RATE=32kbit` | ~46 ms | stays `Reachable`, no reconnection in 60 s |
| `UP=40s DOWN=60s` | — | each cut detected ~30 s in (`Stale Connection`), reconnected 2–4 s after the link returns |

- **`SOURCE=local`**: the working tree, as the clusters fetch it, is pushed to a local
  registry, and the `flux-system` source points at it instead of GitHub. This lets you try
  a GitOps change before merging it. Re-run `up` to publish new changes; Flux polls every
  minute.
- **Link cut**: `iptables DROP` in the satellite's node container, on traffic to and from
  the hub's leaf port.
  - Packets vanish, established connections included, as in a radio loss. The leaf's pings
    detect it (ADR-0006).
  - The agent keeps its local leaf, and `kubectl` still reaches the satellite.
- **Degrade and throttle**: `tc netem` on the same traffic, from a pinned `netshoot`
  container in the satellite node's network namespace (the k3s image has no `tc`).
  - Satellite → hub: a `prio` qdisc filters the hub's leaf IP and port into a `netem`
    band; every other flow keeps the default bands. Hub → satellite: that traffic is
    redirected on ingress to an `ifb` device carrying the same `netem`. A delay therefore
    adds 2 × `DELAY` to the round trip.
  - Each call replaces the previous shaping. A cut is independent of it: `fleet-link-flap`
    over a degraded link combines both.
  - Needs the `ifb` module on the Docker host; the script says so when it is missing.
  - A restart of a satellite's node container drops its shaping: run the command again.
- **Flap**: cuts and restores the link in a loop, printing each transition with its UTC
  time. Ctrl-C leaves the satellite in range, its shaping untouched.
- **After a Docker restart**, run `make fleet-up` again. Containers may get new IPs, and it
  refreshes the hub's leaf address on the satellites. Pods do not resolve Docker container
  names, so the address is an IP.
- **Leaf TLS** ([ADR-0016](../../docs/adr/0016-edge-nodes-on-a-second-provider.md)): the
  fleet's own leaf CA is kept with its NATS keys (`$FLEET_NATS_KEYS`). `up` issues the
  hub's certificate for its node's address on the Docker network (the `nats-leaf-tls`
  Secret, annotated with that address), again when the address changed, restarting the
  hub's NATS; each satellite gets the CA's certificate (`nats-leaf-ca` ConfigMap).

## The hub for the docker compose fleet (phase 2): `make hub-up`

`hub.sh up` creates the `orbit-hub` cluster:

- it builds the operator image, imports it, and deploys the [`operator/`](operator/)
  overlay;
- the operator reaches the docker compose fleet's hub NATS through
  `host.k3d.internal:4222`.

Re-run it after changing the operator; `make hub-down` deletes the cluster. The demo is in
the root README.
