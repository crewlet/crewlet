package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// EVICTING A PEER THAT RE-ANCHORED AND VANISHED RELEASES THE FLEET IT STRANDED.
//
// With the peer's row naming its new generation (an eviction keeps the row),
// this node waits for a donor nobody can be and its reanchor refuses even
// forced; with no row, it stops on the peer's record and finds nothing to
// re-anchor, the log holding all its rows lack. Evicting the peer here lands
// though the node refuses other writes and uncounts the peer, and the ABANDONED
// reanchor (past the peer's generation, from this node's checkpoint) voids the
// peer's records but keeps a live peer's record in this node's generation and
// the eviction. The refusal names adoption and eviction before, reanchor after.
func TestEvictingAPeerThatReanchoredAndVanishedReleasesTheFleet(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// published is whether the peer's position row names its generation.
		published bool
		// stranded is what a reanchor says before the eviction.
		stranded string
	}{
		{"its row names the generation it opened", true, `"node-x" has re-anchored it past this node`},
		{"it died before its row said so", false, "nothing to re-anchor"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			strandedByAVanishedPeer(t, c.published, c.stranded)
		})
	}
}

// A VERDICT WHOSE ONE ROW IS GONE GOES WITH IT, on a running node. Nothing on the log
// opened the generation and no row stands at it, so the node takes its rows up again and
// writes: called evicted, the verdict would ask for a reanchor that finds nothing to do.
//
// Mutations: keep the verdict as an evicted node's; lift it and leave the applier stopped.
func TestAVerdictNoRowStatesAnyMoreGoesWithoutARestart(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	stands := func(gen uint32) {
		t.Helper()
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{running.domain.Name(): {Generation: gen, Seq: stats.LastSeq,
				AppliedThrough: stats.LastSeq, StreamCreatedAt: stats.CreatedAt}}}); err != nil {
			t.Fatalf("publish the peer's row: %v", err)
		}
	}
	own := running.runner.Committed().Generation
	stands(own + 1)
	waitUntil(t, 60*time.Second, "the node to stop over the peer's row and find no donor", func() bool {
		s.publishPositions(t.Context())
		halt, stopped := running.runner.Halted(time.Now())
		return stopped && halt.Cause == statelog.StopNoDonor
	})
	stands(own)
	waitUntil(t, 60*time.Second, "the node to take its rows up again", func() bool {
		s.publishPositions(t.Context())
		return running.runner.StreamIdentity() == nil && running.runner.Stopped() == nil
	})
	mustApply(t, e, "a write once the row is gone", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), "op-after", "node-after")
	})
}

func strandedByAVanishedPeer(t *testing.T, published bool, stranded string) {
	t.Helper()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	spec := running.spec
	mustApply(t, e, "a write before the peer's move", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), "op-before", "node-before")
	})
	own := running.runner.Committed()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	live := stats.CreatedAt

	// THE PEER'S MOVE: its generation record, a record it wrote in that
	// generation, and — when it lived long enough — its row.
	rec, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: own.Generation + 1, Case: statelog.ReanchorRestored,
		Inputs: statelog.ReanchorInputs{Stream: spec.Name, StreamCreatedAt: live},
		By:     "ops-x", Writer: "node-x", At: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("encode the peer's generation record: %v", err)
	}
	zero := uint64(0)
	if _, _, err := running.log.Append(t.Context(), spec.SubjectPrefix+"."+rec.Subject.String(),
		rec.OpID, &zero, running.signer.Seal(rec.Payload)); err != nil {
		t.Fatalf("land the peer's generation record: %v", err)
	}
	appendEvictionAs(t, running, "op-x-abandoned", "node-voided", own.Generation+1, "node-x")
	// A LIVE PEER'S RECORD in this node's generation, written before that
	// peer learned of the move — the history these rows continue.
	appendEvictionAs(t, running, "op-live", "node-kept", own.Generation, "node-live")
	if published {
		end, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatalf("read the tracker's log: %v", err)
		}
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: "node-x", At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: {
				Generation: own.Generation + 1, Seq: end.LastSeq,
				AppliedThrough: end.LastSeq, StreamCreatedAt: live,
			}},
		}); err != nil {
			t.Fatalf("publish the peer's row: %v", err)
		}
	}

	// STRANDED: stopped on the peer's generation, and refused a reanchor.
	s.publishPositions(t.Context())
	waitUntil(t, 10*time.Second, "the tracker to stop on the peer's generation", func() bool {
		return errors.Is(running.runner.Stopped(), statelog.ErrGenerationPassed)
	})
	refusal := running.runner.StreamIdentity()
	for _, says := range []string{"adopts a snapshot", "If none comes, ask `crewlet retention reanchor -stream " + spec.Name + "` here"} {
		if refusal == nil || !strings.Contains(refusal.Error(), says) {
			t.Fatalf("before the eviction the refusal is %v, want it to say %q", refusal, says)
		}
	}
	// AND SOMEBODY IS TOLD: with a row this node asks by it, and without one
	// nothing else would, since no beat asks for a rejoin.
	waitUntil(t, 60*time.Second, "log_stopped to say no node donates", func() bool {
		s.publishPositions(t.Context())
		halt, stands := running.runner.Halted(time.Now())
		return stands && halt.Cause == statelog.StopNoDonor
	})
	confirm := statelog.ConfirmationOf(live)
	if _, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: spec.Name, Confirm: confirm, By: reanchorOperator, Force: true,
	}); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(toldOrError(err), stranded) {
		t.Fatalf("a forced reanchor while node-x counts = %v, want a refusal saying %q",
			err, stranded)
	}

	// THE OPERATOR EVICTS THE PEER, from the node it stranded.
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{
		Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict-x"), By: gateOperator,
	})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction of node-x from the node it stranded = %+v, %v — "+
			"every log must hold it, and a node the fleet re-anchored past refused "+
			"it as it refuses every other write", res, err)
	}
	rows, _, err := s.fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	fleet := s.fleetGenerations(t.Context(), registerRows{read: rows}, s.readFloors(t.Context()),
		s.openLogs(), s.statsNow(), map[string]uint32{name: own.Generation})[name]
	if fleet.err != nil {
		t.Fatalf("fleetGenerations: %v", fleet.err)
	}
	if fleet.newest != own.Generation {
		t.Fatalf("the fleet is on generation %d of the tracker after node-x's eviction, "+
			"want this node's %d — an evicted peer's generation is not the fleet's",
			fleet.newest, own.Generation)
	}
	if held := fleet.given > own.Generation; held != published {
		t.Fatalf("its row is told apart as an evicted node's at %d, want that: %v", fleet.given, published)
	}
	// AND THE REFUSAL NO LONGER SENDS THIS NODE TO WAIT FOR A DONOR.
	s.publishPositions(t.Context())
	refusal = running.runner.StreamIdentity()
	if !errors.Is(refusal, statelog.ErrGenerationPassed) ||
		strings.Contains(refusal.Error(), "adopts a snapshot") ||
		!strings.Contains(refusal.Error(), "only nodes the fleet has evicted") ||
		!strings.Contains(refusal.Error(), "re-anchors this stream") {
		t.Fatalf("after node-x's eviction the refusal is %v, want it to name the "+
			"reanchor as the one remedy — no live node holds that generation", refusal)
	}

	// NOR CAN A NEW NODE TAKE THESE ROWS until then: this one gives no snapshot of them, evicted or not.
	var skipped *statelog.ErrSkipped
	if _, err = donatesTo(t, s, t.TempDir()).Take(t.Context()); !errors.As(err, &skipped) || skipped.Reason != statelog.SkipGenerationPassed {
		t.Fatalf("beside the abandoned generation a snapshot of these rows answers %v, want it skipped as %s", err, statelog.SkipGenerationPassed)
	}

	// THE REANCHOR: the abandoned case, into the generation after the peer's,
	// from this node's own checkpoint — and with no force.
	view, err := e.ReanchorStatus(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	if view.Case != statelog.ReanchorAbandoned || view.Cursor != own.Seq {
		t.Fatalf("ReanchorStatus names %q at %d (%s), want the abandoned case at "+
			"this node's checkpoint, %d", view.Case, view.Cursor, view.Refusal, own.Seq)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{
		Stream: spec.Name, Confirm: confirm, By: reanchorOperator,
	})
	if err != nil {
		t.Fatalf("Reanchor once node-x was evicted: %v", err)
	}
	if plan.Case != statelog.ReanchorAbandoned || plan.Generation != own.Generation+2 ||
		plan.Cursor != own.Seq {
		t.Fatalf("reanchored as %+v, want the abandoned case into generation %d at %d",
			plan, own.Generation+2, own.Seq)
	}
	waitUntil(t, 10*time.Second, "the reanchor's own record to apply", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM tracker_log_generations
			WHERE generation = ? AND reason NOT LIKE '%gave up%'`, plan.Generation) == 1
	})
	for _, c := range []struct {
		node string
		want int
		why  string
	}{
		{"node-voided", 0, "node-x wrote it in the generation it abandoned"},
		{"node-kept", 1, "a live peer wrote it in this node's own generation"},
		{"node-x", 1, "it is the eviction that released this node"},
	} {
		if got := countRows(t, e, `SELECT COUNT(*) FROM tracker_evictions
			WHERE node_id = ? AND readmitted_position IS NULL`, c.node); got != c.want {
			t.Errorf("%d eviction row(s) of %s, want %d: %s", got, c.node, c.want, c.why)
		}
	}
	if got := countRows(t, e, `SELECT COUNT(*) FROM tracker_log_generations
		WHERE generation = ?`, own.Generation+1); got != 0 {
		t.Errorf("node-x's generation record applied into this node's rows (%d row)", got)
	}
	after := mustApply(t, e, "a write after the reanchor", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), "op-after", "node-after")
	})
	if after.Position.Generation != plan.Generation {
		t.Fatalf("the write landed at %s, want generation %d", after.Position, plan.Generation)
	}
}
