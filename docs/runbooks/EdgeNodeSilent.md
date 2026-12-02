# EdgeNodeSilent

**Severity**: ticket. **Rule**: `gitops/platform/slos/alerts/orbit.yaml`.

## What does this alert mean?

The hub has not heard from a node for more than **3 × its `contactInterval`** (15 min by
default), for 5 more minutes. Going out of range is normal: a node is `Unreachable` after
2 × `contactInterval`, an orbit's gap. Three intervals is more than a gap: the node, its
link, its leaf node or its agent may be down.

Impact: the node gets no new version, and the hub does not know what it runs. A rollout
whose wave holds it waits for it (pending is not a failure); if it is a canary, the whole
rollout waits.

## How do I confirm it?

```bash
kubectl get edgenode <node> -o wide                 # REACH, LASTSEEN
kubectl describe edgenode <node>                    # events: ContactLost
kubectl get rollouts -o wide                        # a rollout waiting on it (PENDING)
```

On the GCP fleet, look at the node itself (`docs/runbooks/cloud-demo.md`):

```bash
gcloud compute instances describe orbit-dev-<node> --zone <zone> --format='value(status)'
gcloud compute ssh orbit-dev-<node> --zone <zone> --tunnel-through-iap
sudo k3s kubectl -n nats get pods                   # the leaf node
sudo k3s kubectl -n orbit-system get pods           # the agent: restarts, Ready
sudo k3s kubectl -n orbit-system logs deploy/orbit-agent --tail=50
sudo k3s kubectl -n nats logs nats-leaf-0 -c nats --tail=20       # the leaf's link to the hub
```

A link down shows in the leaf's log as one line every few seconds:
`Error trying to connect as leafnode to remote server "<hub_leaf_ip>:7422" (attempt N):
dial tcp <hub_leaf_ip>:7422: i/o timeout`. With the VM, its leaf and its agent all
running, that is case 4 below.

## How do I mitigate it?

1. **The VM is stopped** (a spot VM preempted, `TERMINATED`): start it. Its startup script
   brings it back and the agent catches up on its own.
2. **The leaf node is down or refused**: its logs (`nats` namespace). A refused leaf is
   usually its credentials (ADR-0010): re-upload them (`hack/gcp/upload-node-creds.sh`
   with `ROTATE=1`), then on the node delete the `nats-leaf-creds` Secret (namespace
   `nats`) and reboot the VM: its startup script reads the credentials only when that
   Secret is missing.
3. **The agent restarts in a loop**: its logs, and its `/healthz` reason (liveness fails
   only when it is hung).
4. **Nothing is wrong on the node**: the link itself (firewall, hub leaf port). Check the
   hub's NATS logs for the leaf connection.

Do not delete the EdgeNode of a node expected back: it would register again at its next
heartbeat, without its history.

## How do I escalate?

Several nodes silent at once points at the hub (its NATS, the leaf port's load balancer):
see `HubNatsJetStreamDegraded`. A node lost for good: delete its EdgeNode
(`kubectl delete edgenode <node>`), so that its fleets and rollouts stop waiting for it.
Its labels cannot be changed instead: they come from its own heartbeats.
