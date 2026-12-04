package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	fleetv1alpha1 "github.com/NilsRuiz/orbit/operator/api/v1alpha1"
	"github.com/NilsRuiz/orbit/operator/internal/edgenode"
)

// collectTimeout bounds the cache reads of one scrape.
const collectTimeout = 5 * time.Second

// labelNode is the node's name on per-node gauges.
const labelNode = "node"

var (
	nodeReachable = prometheus.NewDesc("orbit_edgenode_reachable",
		"1 if the hub heard from the node within 2 × contactInterval, else 0.", []string{labelNode}, nil)
	// provider and constellation come from the node's orbit.io/ labels (empty when unset), so
	// dashboards can group the fleet by cloud without a join on kube-state-metrics.
	nodeInfo = prometheus.NewDesc("orbit_edgenode_info",
		"Always 1: the node's version, agent phase, provider and constellation as labels.",
		[]string{labelNode, "version", "phase", "provider", "constellation"}, nil)
	nodeLastSeen = prometheus.NewDesc("orbit_edgenode_last_seen_timestamp_seconds",
		"Last contact with the node, hub clock (written at most once a minute).", []string{labelNode}, nil)
	nodeContactInterval = prometheus.NewDesc("orbit_edgenode_contact_interval_seconds",
		"How often the node is expected in range (spec.contactInterval).", []string{labelNode}, nil)
	rolloutInfo = prometheus.NewDesc("orbit_rollout_info",
		"Always 1: the rollout's target version and phase as labels.", []string{"rollout", "target", "phase"}, nil)
	rolloutNodes = prometheus.NewDesc("orbit_rollout_nodes",
		"Nodes of the rollout's started waves, by state (updated, failed, pending).", []string{"rollout", "state"}, nil)
)

// FleetCollector exposes EdgeNodes and Rollouts as gauges, read from the cache at scrape
// time: no state is kept twice. A node out of range is a value, not a failed scrape
// (ADR-0011).
type FleetCollector struct {
	Reader client.Reader
}

// Describe sends the descriptors of every metric.
func (c *FleetCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{nodeReachable, nodeInfo, nodeLastSeen, nodeContactInterval, rolloutInfo, rolloutNodes} {
		ch <- d
	}
}

// Collect reads EdgeNodes and Rollouts. On a read error it logs and sends nothing for that
// kind: the scrape still serves the counters.
func (c *FleetCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), collectTimeout)
	defer cancel()
	log := logf.Log.WithName("metrics")

	nodes := &fleetv1alpha1.EdgeNodeList{}
	if err := c.Reader.List(ctx, nodes); err != nil {
		log.Error(err, "list edge nodes for metrics")
	} else {
		for i := range nodes.Items {
			collectNode(ch, &nodes.Items[i])
		}
	}

	rollouts := &fleetv1alpha1.RolloutList{}
	if err := c.Reader.List(ctx, rollouts); err != nil {
		log.Error(err, "list rollouts for metrics")
		return
	}
	for i := range rollouts.Items {
		ro := &rollouts.Items[i]
		ch <- prometheus.MustNewConstMetric(rolloutInfo, prometheus.GaugeValue, 1,
			ro.Name, ro.Status.TargetVersion, string(ro.Status.Phase))
		for state, n := range map[string]int32{"updated": ro.Status.Updated, "failed": ro.Status.Failed, "pending": ro.Status.Pending} {
			ch <- prometheus.MustNewConstMetric(rolloutNodes, prometheus.GaugeValue, float64(n), ro.Name, state)
		}
	}
}

func collectNode(ch chan<- prometheus.Metric, en *fleetv1alpha1.EdgeNode) {
	reachable := 0.0
	if en.Status.Reachability == fleetv1alpha1.Reachable {
		reachable = 1
	}
	ch <- prometheus.MustNewConstMetric(nodeReachable, prometheus.GaugeValue, reachable, en.Name)
	ch <- prometheus.MustNewConstMetric(nodeInfo, prometheus.GaugeValue, 1, en.Name, en.Status.CurrentVersion, en.Status.Phase,
		en.Labels[edgenode.LabelPrefix+"provider"], en.Labels[edgenode.LabelPrefix+"constellation"])
	if en.Status.LastSeen != nil {
		ch <- prometheus.MustNewConstMetric(nodeLastSeen, prometheus.GaugeValue,
			float64(en.Status.LastSeen.Unix()), en.Name)
	}
	ch <- prometheus.MustNewConstMetric(nodeContactInterval, prometheus.GaugeValue,
		en.Spec.ContactInterval.Seconds(), en.Name)
}
