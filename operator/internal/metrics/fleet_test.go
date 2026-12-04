package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	fleetv1alpha1 "github.com/NilsRuiz/orbit/operator/api/v1alpha1"
)

func TestFleetCollectorExposesNodesAndRollouts(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := fleetv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	seen := metav1.NewTime(time.Unix(1764590000, 0))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&fleetv1alpha1.EdgeNode{
			ObjectMeta: metav1.ObjectMeta{Name: "sat-1", Labels: map[string]string{
				"orbit.io/provider": "scaleway", "orbit.io/constellation": "gamma", "orbit.io/plane": "1"}},
			Spec: fleetv1alpha1.EdgeNodeSpec{ContactInterval: metav1.Duration{Duration: 5 * time.Minute}},
			Status: fleetv1alpha1.EdgeNodeStatus{Reachability: fleetv1alpha1.Reachable, CurrentVersion: "1.1.0",
				Phase: "idle", LastSeen: &seen},
		},
		// Out of range: a value, not a missing series. No labels: empty provider and constellation.
		&fleetv1alpha1.EdgeNode{
			ObjectMeta: metav1.ObjectMeta{Name: "sat-2"},
			Spec:       fleetv1alpha1.EdgeNodeSpec{ContactInterval: metav1.Duration{Duration: 5 * time.Minute}},
			Status: fleetv1alpha1.EdgeNodeStatus{Reachability: fleetv1alpha1.Unreachable, CurrentVersion: "1.0.0",
				Phase: "idle", LastSeen: &seen},
		},
		&fleetv1alpha1.Rollout{
			ObjectMeta: metav1.ObjectMeta{Name: "payload"},
			Status: fleetv1alpha1.RolloutStatus{TargetVersion: "1.1.0", Phase: fleetv1alpha1.RolloutProgressing,
				Updated: 1, Pending: 1},
		},
	).WithStatusSubresource(&fleetv1alpha1.EdgeNode{}, &fleetv1alpha1.Rollout{}).Build()

	want := `
# HELP orbit_edgenode_contact_interval_seconds How often the node is expected in range (spec.contactInterval).
# TYPE orbit_edgenode_contact_interval_seconds gauge
orbit_edgenode_contact_interval_seconds{node="sat-1"} 300
orbit_edgenode_contact_interval_seconds{node="sat-2"} 300
# HELP orbit_edgenode_info Always 1: the node's version, agent phase, provider and constellation as labels.
# TYPE orbit_edgenode_info gauge
orbit_edgenode_info{constellation="gamma",node="sat-1",phase="idle",provider="scaleway",version="1.1.0"} 1
orbit_edgenode_info{constellation="",node="sat-2",phase="idle",provider="",version="1.0.0"} 1
# HELP orbit_edgenode_last_seen_timestamp_seconds Last contact with the node, hub clock (written at most once a minute).
# TYPE orbit_edgenode_last_seen_timestamp_seconds gauge
orbit_edgenode_last_seen_timestamp_seconds{node="sat-1"} 1.76459e+09
orbit_edgenode_last_seen_timestamp_seconds{node="sat-2"} 1.76459e+09
# HELP orbit_edgenode_reachable 1 if the hub heard from the node within 2 × contactInterval, else 0.
# TYPE orbit_edgenode_reachable gauge
orbit_edgenode_reachable{node="sat-1"} 1
orbit_edgenode_reachable{node="sat-2"} 0
# HELP orbit_rollout_info Always 1: the rollout's target version and phase as labels.
# TYPE orbit_rollout_info gauge
orbit_rollout_info{phase="Progressing",rollout="payload",target="1.1.0"} 1
# HELP orbit_rollout_nodes Nodes of the rollout's started waves, by state (updated, failed, pending).
# TYPE orbit_rollout_nodes gauge
orbit_rollout_nodes{rollout="payload",state="failed"} 0
orbit_rollout_nodes{rollout="payload",state="pending"} 1
orbit_rollout_nodes{rollout="payload",state="updated"} 1
`
	if err := testutil.CollectAndCompare(&FleetCollector{Reader: c}, strings.NewReader(want)); err != nil {
		t.Error(err)
	}
}
