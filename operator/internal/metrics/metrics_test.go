package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

func updates(m *Metrics, outcome string) float64 {
	return testutil.ToFloat64(m.NodeUpdates.WithLabelValues(outcome))
}

// histogram returns the delivery histogram's sample count and sum.
func histogram(t *testing.T, m *Metrics) (uint64, float64) {
	t.Helper()
	var d dto.Metric
	if err := m.DesiredDelivery.(prometheus.Metric).Write(&d); err != nil {
		t.Fatal(err)
	}
	return d.GetHistogram().GetSampleCount(), d.GetHistogram().GetSampleSum()
}

func TestNilMetricsRecordNothing(t *testing.T) {
	var m *Metrics
	m.StatusMessage(StatusOK)
	m.BeginRun("r", "r-g1", true)
	m.NodeOutcome("r", "r-g1", "sat-1", UpdateSucceeded)
	m.NodeAcknowledged("r", "r-g1", "sat-1", time.Second)
	m.EndRun("r")
	m.Forget("r")
}

func TestSeriesExistBeforeTheFirstEvent(t *testing.T) {
	m := New()
	// Rates and alerts need the series at zero, not absent.
	if n := testutil.CollectAndCount(m.StatusMessages); n != 3 {
		t.Errorf("status message series = %d, want 3", n)
	}
	if n := testutil.CollectAndCount(m.NodeUpdates); n != 3 {
		t.Errorf("node update series = %d, want 3", n)
	}
}

func TestStatusMessagesByResult(t *testing.T) {
	m := New()
	m.StatusMessage(StatusOK)
	m.StatusMessage(StatusOK)
	m.StatusMessage(StatusRetry)
	for result, want := range map[string]float64{StatusOK: 2, StatusInvalid: 0, StatusRetry: 1} {
		if got := testutil.ToFloat64(m.StatusMessages.WithLabelValues(result)); got != want {
			t.Errorf("%s = %v, want %v", result, got, want)
		}
	}
}

func TestEachNodeOutcomeCountsOncePerRun(t *testing.T) {
	m := New()
	m.BeginRun("r", "r-g1", true)
	m.NodeOutcome("r", "r-g1", "sat-1", UpdateSucceeded)
	m.NodeOutcome("r", "r-g1", "sat-2", UpdateRolledBack)
	m.EndRun("r")
	// Every reconcile re-evaluates the same nodes.
	m.BeginRun("r", "r-g1", false)
	m.NodeOutcome("r", "r-g1", "sat-1", UpdateSucceeded)
	m.NodeOutcome("r", "r-g1", "sat-2", UpdateRolledBack)
	m.EndRun("r")
	if updates(m, UpdateSucceeded) != 1 || updates(m, UpdateRolledBack) != 1 {
		t.Errorf("succeeded %v rolled_back %v, want 1 and 1", updates(m, UpdateSucceeded), updates(m, UpdateRolledBack))
	}
	// A stuck node that converges later keeps its first outcome: it broke the gate.
	m.BeginRun("r", "r-g1", false)
	m.NodeOutcome("r", "r-g1", "sat-3", UpdateStuck)
	m.NodeOutcome("r", "r-g1", "sat-3", UpdateSucceeded)
	m.EndRun("r")
	if updates(m, UpdateStuck) != 1 || updates(m, UpdateSucceeded) != 1 {
		t.Errorf("stuck %v succeeded %v, want 1 and 1", updates(m, UpdateStuck), updates(m, UpdateSucceeded))
	}
}

func TestANewRunCountsTheSameNodesAgain(t *testing.T) {
	m := New()
	m.BeginRun("r", "r-g1", true)
	m.NodeOutcome("r", "r-g1", "sat-1", UpdateRolledBack)
	m.EndRun("r")
	m.BeginRun("r", "r-g2", true)
	m.NodeOutcome("r", "r-g2", "sat-1", UpdateSucceeded)
	// A late report about the old run is ignored.
	m.NodeOutcome("r", "r-g1", "sat-2", UpdateSucceeded)
	m.EndRun("r")
	if updates(m, UpdateRolledBack) != 1 || updates(m, UpdateSucceeded) != 1 {
		t.Errorf("rolled_back %v succeeded %v, want 1 and 1", updates(m, UpdateRolledBack), updates(m, UpdateSucceeded))
	}
}

func TestARunFoundAfterARestartIsNotCountedTwice(t *testing.T) {
	m := New()
	// The operator restarts during r-g1: the outcomes already reached may have been
	// counted by the previous process.
	m.BeginRun("r", "r-g1", false)
	m.NodeOutcome("r", "r-g1", "sat-1", UpdateSucceeded)
	m.NodeAcknowledged("r", "r-g1", "sat-1", 3*time.Second)
	m.EndRun("r")
	if updates(m, UpdateSucceeded) != 0 {
		t.Errorf("succeeded = %v, want 0: reached before this process", updates(m, UpdateSucceeded))
	}
	if n, _ := histogram(t, m); n != 0 {
		t.Errorf("delivery samples = %d, want 0", n)
	}
	// What happens after the first evaluation is counted.
	m.BeginRun("r", "r-g1", false)
	m.NodeOutcome("r", "r-g1", "sat-1", UpdateSucceeded)
	m.NodeOutcome("r", "r-g1", "sat-2", UpdateSucceeded)
	m.NodeAcknowledged("r", "r-g1", "sat-2", 4*time.Second)
	m.EndRun("r")
	if updates(m, UpdateSucceeded) != 1 {
		t.Errorf("succeeded = %v, want 1 (sat-2 only)", updates(m, UpdateSucceeded))
	}
	if n, sum := histogram(t, m); n != 1 || sum != 4 {
		t.Errorf("delivery samples = %d sum %v, want 1 and 4", n, sum)
	}
}

func TestDeliveryIsObservedOnceAndNeverNegative(t *testing.T) {
	m := New()
	m.BeginRun("r", "r-g1", true)
	m.NodeAcknowledged("r", "r-g1", "sat-1", 2*time.Second)
	m.NodeAcknowledged("r", "r-g1", "sat-1", 2*time.Second)
	// Hub timestamps of different writes: an acknowledgement may look earlier.
	m.NodeAcknowledged("r", "r-g1", "sat-2", -time.Second)
	m.EndRun("r")
	if n, sum := histogram(t, m); n != 2 || sum != 2 {
		t.Errorf("delivery samples = %d sum %v, want 2 and 2", n, sum)
	}
}

func TestForgetDropsTheRun(t *testing.T) {
	m := New()
	m.BeginRun("r", "r-g1", true)
	m.EndRun("r")
	m.Forget("r")
	// Recreated with the same name and generation: a new run, counted.
	m.BeginRun("r", "r-g1", true)
	m.NodeOutcome("r", "r-g1", "sat-1", UpdateSucceeded)
	m.EndRun("r")
	if updates(m, UpdateSucceeded) != 1 {
		t.Errorf("succeeded = %v, want 1", updates(m, UpdateSucceeded))
	}
}
