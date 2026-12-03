// Package rollout holds the rollout rules as pure functions (ADR-0004): which nodes go in
// which wave, what a node's state means for a rollout, and whether a wave's health gate
// lets the rollout promote. No Kubernetes client, no NATS, no clock: the Rollout
// controller feeds them.
package rollout

import (
	"cmp"
	"hash/fnv"
	"maps"
	"slices"
	"time"

	fleetv1alpha1 "github.com/NilsRuiz/orbit/operator/api/v1alpha1"
)

// PlanWaves splits nodes into waves. percents are cumulative (spec.waves, last == 100):
// wave i ends with ceil(percents[i] × len(nodes) / 100) nodes updated, so a small first
// wave still reaches one node. Waves may be empty; the result has one entry per percent.
//
// Nodes are ordered by an FNV-1a hash of salt + "/" + name, ties broken by name. The plan
// does not depend on the input order, is not alphabetical, and a node joining the fleet
// leaves the relative order of the others unchanged. The Rollout controller uses the
// rollout name as salt, so every release of a Rollout starts with the same canaries.
func PlanWaves(nodes []string, percents []int32, salt string) [][]string {
	type ranked struct {
		name string
		hash uint64
	}
	order := make([]ranked, len(nodes))
	for i, n := range nodes {
		order[i] = ranked{n, rank(salt, n)}
	}
	slices.SortFunc(order, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.hash, b.hash), cmp.Compare(a.name, b.name))
	})

	waves := make([][]string, len(percents))
	start := 0
	for i, p := range percents {
		end := min(ceilPercent(len(nodes), p), len(nodes))
		end = max(end, start) // percents never decrease (CRD validation); stay safe anyway
		waves[i] = make([]string, 0, end-start)
		for _, r := range order[start:end] {
			waves[i] = append(waves[i], r.name)
		}
		start = end
	}
	return waves
}

func rank(salt, name string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(salt + "/" + name)) // hash.Hash.Write never fails
	return h.Sum64()
}

// ceilPercent is ceil(n × p / 100) in integers.
func ceilPercent(n int, p int32) int {
	return (n*int(p) + 99) / 100
}

// Result is what a node's state means for one rollout.
type Result string

// Result values.
const (
	// Succeeded: idle on the target version.
	Succeeded Result = "Succeeded"
	// Failed: the agent rolled back from this rollout's version.
	Failed Result = "Failed"
	// InProgress: reachable, not on the target yet.
	InProgress Result = "InProgress"
	// Pending: unreachable (out of range) and not known to have succeeded or failed.
	// Not a failure.
	Pending Result = "Pending"
	// Stuck: InProgress past its Deadline, though it acknowledged this run and was heard
	// from since the deadline (AtDeadline). Counts as failed. The controller assigns it;
	// Classify does not know the time.
	Stuck Result = "Stuck"
)

// Deadline is when an InProgress node becomes Stuck: the gate timeout counted from the
// latest of starts — the wave start, the node's return in range (EdgeNode
// status.reachableSince), the moment it acknowledged the run (status.rolloutIdSince).
// A node that only starts applying late, after hours out of range or a short link cut,
// gets the full timeout from then.
func Deadline(timeout time.Duration, starts ...time.Time) time.Time {
	var latest time.Time
	for _, t := range starts {
		if t.After(latest) {
			latest = t
		}
	}
	return latest.Add(timeout)
}

// AtDeadline tells what an InProgress node past its deadline is (ADR-0014). Stuck only if
// it acknowledged this run (the agent adopts the rolloutId as soon as it starts applying)
// and the hub heard from it at or after the deadline: it runs, and does not converge.
// Otherwise it is Pending, its outcome unknown:
//   - it never acknowledged: it left range before receiving the desired state;
//   - it acknowledged, then went silent: it left range while applying or verifying (or
//     died). Its next heartbeat decides; until then, being out of range is not failing.
//
// Being out of range is only known after 2 × contactInterval, far longer than the gate
// timeout: silence is the only signal in between. lastSeen is written at most a minute
// late (edgenode.ShouldWriteLastSeen), so a node that hangs while it keeps sending
// heartbeats is Stuck up to a minute after its deadline.
func AtDeadline(s fleetv1alpha1.EdgeNodeStatus, rolloutID string, deadline time.Time) Result {
	if s.RolloutID == rolloutID && s.LastSeen != nil && !s.LastSeen.Time.Before(deadline) {
		return Stuck
	}
	return Pending
}

// Classify tells where a node stands in the rollout rolloutID to version target. A known
// outcome (success or failure) stands even when the node is out of range now.
func Classify(s fleetv1alpha1.EdgeNodeStatus, target, rolloutID string) Result {
	switch {
	case s.Phase == "rolled-back" && s.RolloutID == rolloutID:
		return Failed
	case s.CurrentVersion == target && (s.Phase == "idle" || s.Phase == "rolled-back"):
		// rolled-back: the node failed an earlier run and went back to this run's
		// target. The agent ignores a desired state equal to its current version, so it
		// stays rolled-back while running the target.
		return Succeeded
	case s.Reachability != fleetv1alpha1.Reachable:
		return Pending
	default:
		return InProgress
	}
}

// Decision is the health gate's verdict for the wave in progress.
type Decision string

// Decision values.
const (
	// Wait: not enough results yet.
	Wait Decision = "Wait"
	// Promote: the gate passes; the next wave may start (after its pause).
	Promote Decision = "Promote"
	// Halt: too many failures; the rollout stops and reverts the wave.
	Halt Decision = "Halt"
)

// Gate is the verdict and the counts it was based on.
type Gate struct {
	Decision                                      Decision
	Succeeded, Failed, InProgress, Pending, Stuck int32
	// TimedOut: some nodes were Stuck, and counted as failed.
	TimedOut bool
}

// EvaluateGate applies the health gate to the results of every node of the waves started
// so far.
//
//   - Pending (unreachable) nodes never count: out of range is not a failure.
//   - Stuck nodes (past their Deadline) count as failed.
//   - Halt as soon as failed / (succeeded + failed + inProgress) > maxFailurePercent: the
//     gate cannot pass even if every node in progress succeeds.
//   - Promote once no reachable node is in progress, if failed / (succeeded + failed) <=
//     maxFailurePercent.
//   - With no result at all but pending nodes, wait: promoting would be blind, halting
//     would treat being out of range as failing.
func EvaluateGate(results []Result, maxFailurePercent int32) Gate {
	var g Gate
	for _, r := range results {
		switch r {
		case Succeeded:
			g.Succeeded++
		case Failed:
			g.Failed++
		case InProgress:
			g.InProgress++
		case Pending:
			g.Pending++
		case Stuck:
			g.Stuck++
		}
	}
	g.TimedOut = g.Stuck > 0
	tooMany := func(failed, total int32) bool {
		return int64(failed)*100 > int64(maxFailurePercent)*int64(total)
	}

	failed := g.Failed + g.Stuck
	switch {
	case tooMany(failed, g.Succeeded+failed+g.InProgress):
		g.Decision = Halt
	case g.InProgress > 0:
		g.Decision = Wait
	case g.Succeeded+failed == 0 && g.Pending > 0:
		g.Decision = Wait
	case tooMany(failed, g.Succeeded+failed):
		g.Decision = Halt
	default:
		g.Decision = Promote
	}
	return g
}

// RelevantNodeChange reports whether an EdgeNode update can move a rollout: membership
// (labels) or anything Classify reads. lastSeen and sequence writes are ignored.
func RelevantNodeChange(old, updated *fleetv1alpha1.EdgeNode) bool {
	o, u := old.Status, updated.Status
	return !maps.Equal(old.Labels, updated.Labels) ||
		o.Reachability != u.Reachability || o.Phase != u.Phase ||
		o.CurrentVersion != u.CurrentVersion || o.RolloutID != u.RolloutID
}
