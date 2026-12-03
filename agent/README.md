# orbit-agent

Runs on every edge node. Watches the node's key in the `orbit-desired` JetStream KV bucket,
converges the payload to that version, verifies it, and **rolls back locally** if the new
version is not healthy before the dead man's switch fires (ADR-0004).

```
cmd/orbit-agent/      entrypoint, wiring, heartbeat loop
internal/config/      env-based configuration
internal/state/       A/B state persisted atomically on disk (survives reboots/preemption)
internal/reconcile/   state machine: idle → applying → verifying → idle | rolled-back
internal/transport/   NATS: KV watch, status to JetStream, heartbeats
internal/payload/     payload drivers: Sim (docker compose), K3s (Flux OCIRepository tag)
internal/natsauth/    per-node NATS credentials and permissions (ADR-0010)
cmd/orbit-creds/      issues them
```

## Development

Module path: `github.com/NilsRuiz/orbit/agent`.

```bash
make test            # go vet + go test -race: unit tests, in-process NATS servers, envtest
go mod tidy          # after changing dependencies; commit go.mod and go.sum
```

`make test` downloads envtest (a real kube-apiserver and etcd) into `bin/` for the k3s
driver tests. They run against the Flux CRDs of the pinned Flux release
(`internal/payload/testdata/crds`, refresh them when bumping Flux); a plain `go test`
without `KUBEBUILDER_ASSETS` fails on purpose.

`TestConvergenceAfterLeafLinkCut` reproduces the edge topology (agent → leaf → hub) with an
in-process TCP proxy as the "space link". It bounds convergence to 20 s after a 12 s
leaf↔hub cut, while the agent's own connection to its leaf stays open (#16). It takes
about 20 s.

## Configuration

| Variable | Default | Description |
|---|---|---|
| `ORBIT_NODE_ID` | — (required) | Node identity, e.g. `sat-1`. Must be a DNS-1123 label: it names the `EdgeNode` and is a NATS subject token |
| `ORBIT_NATS_URL` | `nats://127.0.0.1:4222` | Local leaf node |
| `ORBIT_NATS_CREDS` | — | NATS credentials file, when connecting straight to an authenticated server. On an edge cluster the node's credentials are on its leaf connection instead (see below) |
| `ORBIT_JS_DOMAIN` | `hub` | Hub JetStream domain, reached through the leaf node |
| `ORBIT_STATE_DIR` | `/var/lib/orbit` | Where `state.json` lives |
| `ORBIT_INITIAL_VERSION` | `1.0.0` | Version assumed on first boot |
| `ORBIT_HEARTBEAT_INTERVAL` | `10s` | |
| `ORBIT_VERIFY_TIMEOUT` | `30s` | Dead man's switch deadline. With `k3s`, it includes Flux fetching the artifact and pulling the image: raise it (minutes) |
| `ORBIT_PAYLOAD` | `sim` | Payload driver: `sim` (simulator) or `k3s` (see below) |
| `ORBIT_PAYLOAD_NAMESPACE` | `payload` | `k3s`: namespace of the payload objects |
| `ORBIT_PAYLOAD_NAME` | `payload` | `k3s`: name shared by the `OCIRepository`, the `Kustomization` and the Deployment |
| `ORBIT_SIM_BAD_VERSIONS` | — | `sim`: comma-separated versions the simulator reports unhealthy |
| `ORBIT_NODE_LABELS` | — | `orbit.io/<name>=<value>` pairs, comma-separated (e.g. `orbit.io/constellation=alpha`). Sent in heartbeats; the operator mirrors them on the `EdgeNode` and `Fleet`s select on them (ADR-0007). Other prefixes are refused at start-up |
| `ORBIT_HTTP_ADDR` | `:8080` | Health and metrics endpoints (below) |

## Health and metrics

Served on `ORBIT_HTTP_ADDR` (`internal/obs`), for the node itself: the hub does not scrape
them, the fleet's metrics come from the operator
([ADR-0011](../docs/adr/0011-fleet-telemetry-from-the-hub.md)).

| Endpoint | 200 when | 503 when |
|---|---|---|
| `/healthz` (liveness) | the agent's loops are alive | a `Reconcile` (or the boot's `Resume`) has run longer than `ORBIT_VERIFY_TIMEOUT` + 2 min, or the heartbeat loop missed 3 intervals |
| `/readyz` (readiness) | local start-up is done: state loaded, interrupted transition resumed, running version re-asserted | still starting |

**A link outage to the hub is never unhealthy nor unready.** The heartbeat loop ticks
whether or not the heartbeat is sent, and nothing that waits for the hub (the desired
state's bucket) is part of start-up: a satellite out of range is normal (ADR-0002), and
restarting the agent would not bring the link back.

| Metric | Labels | Meaning |
|---|---|---|
| `orbit_agent_phase` | `phase` | 1 for the current phase (`idle`, `applying`, `verifying`, `rolled-back`), 0 for the others |
| `orbit_agent_rollbacks_total` | — | Rollbacks by this process: dead man's switch, failed apply, interrupted transition at boot |
| `orbit_agent_version_info` | `current`, `target` | Always 1: the running version, and the one being applied (empty when idle) |
| `orbit_agent_status_outbox` | | Status events waiting for the hub's acknowledgement: above 0 while the link is down or slow |

Plus the Go runtime's and the process's metrics (`go_*`, `process_*`).

## Payload drivers

**`k3s`** deploys versions on the node's cluster through Flux
([ADR-0009](../docs/adr/0009-payload-driver-flux-oci.md)). Each version is a signed OCI
artifact built from [`payload/`](../payload/).

- **Apply** sets the tag of the payload `OCIRepository` (`gitops/apps/payload`), and Flux
  fetches and applies the artifact. A rollback is the same call with the previous version.
- **Healthy** requires three things:
  1. the source fetched the version;
  2. the `Kustomization` applied that exact revision and is `Ready`;
  3. the Deployment finished rolling out: no old replica left, every replica updated and
     available.

  Otherwise the agent says why, and a rollback reports it, e.g. `not healthy within 2m:
  deployment: 1 old replicas pending termination`.
- **At start-up** the agent sets the tag to its known-good version again. Flux recreates the
  `OCIRepository` with its initial tag if it was deleted.
- **Cluster access**: the in-cluster service account, or `KUBECONFIG` outside the cluster.
  Its RBAC is the `orbit-agent` Role in `gitops/apps/payload`.

**`sim`** pretends: applying takes 2 s, and versions in `ORBIT_SIM_BAD_VERSIONS` are
unhealthy.

## NATS credentials

The hub authenticates each node with its own NATS user
([ADR-0010](../docs/adr/0010-nats-per-node-credentials.md)). The node's credentials are on
its **leaf connection**: the agent talks to its local leaf without credentials, and the
leaf's user limits what the node can do on the hub.

| A node may | Subjects |
|---|---|
| send its heartbeats and status events | `orbit.edge.<node>.>` |
| watch its own desired state, in domain `hub` | `$JS.hub.API.STREAM.INFO.KV_orbit-desired`, `$JS.hub.API.CONSUMER.CREATE.KV_orbit-desired.*.$KV.orbit-desired.<node>` |
| receive its own replies | `_INBOX_<node>.>`: the agent's inbox prefix (`transport.InboxPrefix`) |

Everything else is denied. That includes:

- another node's subjects, inbox and desired state;
- every key at once (`*`, `>`);
- direct KV reads, which the agent does not need: it only watches.

`internal/natsauth/natsauth_integration_test.go` runs the agent's real transport through an
authenticated leaf node, and proves each denial next to a control that works. Change
`natsauth.NodePermissions` only with a test.

`orbit-creds` issues them:

```bash
go run ./cmd/orbit-creds init                               # operator + account keys, once
go run ./cmd/orbit-creds hub-config > auth.conf             # public JWTs, for the hub
go run ./cmd/orbit-creds node -node sat-1 -out sat-1.creds  # secret, mode 0600
go run ./cmd/orbit-creds operator -out operator.creds
```

The keys go in `$ORBIT_NATS_KEYS`, by default `~/.config/orbit/nats`, readable by their
owner only. Keep them offline and backed up: losing them means re-issuing every
credential. `init` never replaces existing keys.

The hub's leaf port is TLS ([ADR-0016](../docs/adr/0016-edge-nodes-on-a-second-provider.md)),
with certificates from an offline CA kept in the same directory (`internal/leaftls`):

```bash
go run ./cmd/orbit-creds tls-ca                     # the leaf CA, once (5 years)
go run ./cmd/orbit-creds tls-ca-cert > leaf-ca.pem  # public: every satellite trusts it
go run ./cmd/orbit-creds tls-hub -san 10.10.0.2,orbit-hub -out-cert hub-cert -out-key hub-private
```

`tls-hub` issues the hub's server certificate (one year) for the addresses the satellites
dial it at: an IP or a DNS name each, checked by the satellites. Its key is written with
mode 0600, never printed. `tls-ca` never replaces an existing CA: every satellite trusts it.

## Messages

The agent publishes on the hub through its leaf node (ADR-0002). These payloads are a
contract with the operator, which decodes them in another module; tests pin the field
names (`internal/transport/heartbeat_integration_test.go`).

**Desired state** (read by the agent): key `<node>` in the `orbit-desired` KV bucket,
written by the operator's Rollout controller (or `make desired` locally).

```json
{"version": "1.2.0", "rolloutId": "payload-g3", "previousVersion": "1.1.0"}
```

- The agent uses `version` and `rolloutId`, and ignores other fields. `previousVersion`
  is the operator's revert trail: what the node goes back to if the rollout halts.
- `rolloutId` is `<rollout>-g<generation>`. A value restored by a revert has
  `<rollout>-g<generation>-revert`.
- A deleted key is ignored: the node stays on its current version.

**Heartbeat**: `orbit.edge.<node>.heartbeat`, core NATS, every `ORBIT_HEARTBEAT_INTERVAL`.

```json
{
  "nodeId": "sat-1",
  "current": "1.2.0",
  "phase": "idle",
  "rolloutId": "r-42",
  "labels": {"orbit.io/constellation": "alpha"},
  "time": "2026-11-25T10:00:00Z",
  "epoch": "9f2c41d07ab3e815",
  "seq": 12
}
```

- `phase`: `idle`, `applying`, `verifying` or `rolled-back`.
- `rolloutId`: omitted when empty.
- `labels`: always an object, `{}` when none are configured.
- `time`: agent clock, informative only. The operator uses its own reception time for
  `lastSeen`, because a node's clock may drift.
- `epoch`, `seq` ([ADR-0015](../docs/adr/0015-agent-status-outbox-and-sequence.md)): the
  transition the reported state comes from. `seq` grows by one at each transition and is
  persisted with the A/B state; `epoch` is random, created with the state file (a
  reinstalled node gets a new one). The operator applies a message only if it is not
  older than the last one applied: a status sent late cannot move a node back.

**Status**: `orbit.edge.<node>.status`, stream `ORBIT_STATUS`, one event per state
transition (`reconcile.Status`): `nodeId`, `phase`, `current`, `target`, `rolloutId`,
`message` (the reason, e.g. why a version was rolled back), `time`, `epoch`, `seq`.

- **Outbox** (`internal/outbox`, ADR-0015): a transition queues its status in
  `<ORBIT_STATE_DIR>/outbox.json` and goes on; a sender publishes the queue in order,
  each attempt waiting 5 s for the hub's acknowledgement, retrying with backoff (1 s to
  30 s). A result reached out of range reaches the hub once back in range; a slow link
  never holds a transition. Bounded to 64: the oldest are dropped first.
- **Deduplication**: the JetStream message ID is `<node>-<epoch>-<seq>`; a retry of a
  publish whose acknowledgement was lost is stored once (within JetStream's 2 min
  duplicate window; after it, the operator's order check makes a copy harmless).

## Logs

JSON on stdout (`log/slog`). NATS connection events worth alerting on:

| `msg` | Level | Meaning |
|---|---|---|
| `nats disconnected` / `nats reconnected` | warn / info | Agent ↔ local leaf connection (not the space link) |
| `nats async error` | warn | Error reported asynchronously by nats.go, with `err`, plus `subject` and `dropped` when it concerns a subscription: slow consumer, permission violation, inactive JetStream consumer |
| `statuses waiting for the hub, still retrying` | warn | A status has waited a minute for the hub, once per stuck status: expected out of range, with `count`, `seq`, `phase`, `err` |
| `status delivered late` | info | That status reached the hub, after `waited` |
| `status outbox full, dropping the oldest` | warn | More than 64 statuses waiting: the oldest are lost (the heartbeats still carry the current state) |

## Known gaps (good next tasks)

- [x] **Status store-and-forward** (#161, #159): the status outbox
      ([ADR-0015](../docs/adr/0015-agent-status-outbox-and-sequence.md)), rather than
      JetStream on the leaf node. Covered by `TestStatusesSurviveASilentLinkDeclaredStale`.
- [x] **K3s payload driver** (#86): set the local Flux `OCIRepository` tag, check that the
      revision is applied and the Deployment rolled out
      ([ADR-0009](../docs/adr/0009-payload-driver-flux-oci.md)).
- [x] **Metrics and health** (#101): `/metrics`, `/healthz`, `/readyz` (above).
- [ ] Verify KV watch recovery after long link cuts (chaos test, phase 5). Covered by
      integration tests (`internal/transport/leaf_integration_test.go`): a clean cut
      (`TestConvergenceAfterLeafLinkCut`), a short silent loss
      (`TestConvergenceAfterShortSilentLoss`) and #35's race (below). Still open: a
      degraded link, measured on the k3d fleet (#153).
- [x] **Silent mode for the test's `linkProxy`** (#152): `silence()` holds the bytes of
      both directions and closes nothing, `resume(dir)` forwards them late, `drop()`
      discards them with the connections (a side declaring the connection stale).
      `TestConvergenceWhenFirstMessageAfterResetIsLost` replays #35 step by step: a KV
      watch stuck when the first message after a consumer reset is lost. It fails with
      nats.go up to v1.53.1 and passes from v1.54.0 (bisected with the same server).
- [ ] **Faster convergence after a clean cut** (#16): 4.7–14.7 s measured, target ≤ 3 s.
