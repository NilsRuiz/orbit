package fleet

import (
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	fleetv1alpha1 "github.com/NilsRuiz/orbit/operator/api/v1alpha1"
)

// The satellites of the dev environment (infra/terraform/envs/dev): sat-1..3 on GCP,
// sat-4 and sat-5 on Scaleway (ADR-0016), with the constellation labels Terraform gives
// their agents.
var devSatellites = map[string]map[string]string{
	"sat-1": {"orbit.io/constellation": "alpha"},
	"sat-2": {"orbit.io/constellation": "alpha"},
	"sat-3": {"orbit.io/constellation": "beta"},
	"sat-4": {"orbit.io/constellation": "gamma"},
	"sat-5": {"orbit.io/constellation": "gamma"},
}

// TestMultiCloudDevFleets reads the committed Fleets of the multi-cloud dev hub
// (gitops/fleets/dev-multicloud) and checks, with the operator's own selection, which
// satellites each one selects: a typo in a selector would silently roll out elsewhere.
func TestMultiCloudDevFleets(t *testing.T) {
	f, err := os.Open("../../../gitops/fleets/dev-multicloud/fleets.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
	got := map[string][]string{}
	for {
		var fl fleetv1alpha1.Fleet
		if err := dec.Decode(&fl); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		for name, labels := range devSatellites {
			if Selects(&fl, labels) {
				got[fl.Name] = append(got[fl.Name], name)
			}
		}
		slices.Sort(got[fl.Name])
	}
	want := map[string][]string{
		"constellation-alpha": {"sat-1", "sat-2"},
		"constellation-gamma": {"sat-4", "sat-5"},
		"cross-cloud":         {"sat-1", "sat-2", "sat-4", "sat-5"},
	}
	for fleet, w := range want {
		if !slices.Equal(got[fleet], w) {
			t.Errorf("Fleet %s selects %v, want %v", fleet, got[fleet], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("Fleets found: %v, want exactly %v", got, want)
	}
}
