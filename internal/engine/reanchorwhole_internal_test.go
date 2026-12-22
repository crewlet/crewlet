package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A LOG IS NOT RE-ANCHORED HERE WHILE A PEER RE-ANCHORED ANOTHER ONE, and the
// refusal says what to do by where that peer's rows stand on this log. The peer
// is found by its row, or by the record it left on the log before it went down;
// an evicted one counts for nothing.
func TestAReanchorIsRefusedWhileAPeerReanchoredAnotherLog(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	tracker, pages := s.Domain(worklet.Domain{}.Name()), s.Domain(doclet.Domain{}.Name())
	if _, _, err := e.native.Load().pages.EnsureContainer(t.Context(), testActivation, "ENG", "Engineering", "here"); err != nil {
		t.Fatalf("a page write: %v", err)
	}
	if res, err := e.native.Load().writer.EvictNode(t.Context(), "op-1", "node-x"); err != nil ||
		res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("a tracker write: %+v, %v", res, err)
	}
	stats, err := pages.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the pages log: %v", err)
	}
	next := tracker.runner.Committed().Generation + 1
	splitting := func(peer string, trackerGen uint32, onPages *coord.DomainPosition) string {
		t.Helper()
		if peer != "" {
			row := coord.NodePositions{NodeID: peer, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{
				tracker.domain.Name(): {Generation: trackerGen, Seq: 1, AppliedThrough: 1},
			}}
			if onPages != nil {
				row.Domains[pages.domain.Name()] = *onPages
			}
			if err := e.backends.Fleet.PutPositions(t.Context(), row); err != nil {
				t.Fatalf("publish %s's row: %v", peer, err)
			}
		}
		view, err := e.ReanchorStatus(t.Context(), pages.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus: %v", err)
		}
		return view.Splitting
	}
	at := func(seq uint64) *coord.DomainPosition {
		return &coord.DomainPosition{Seq: seq, AppliedThrough: seq, StreamCreatedAt: stats.CreatedAt}
	}
	if says := splitting("", 0, nil); says != "" {
		t.Fatalf("with no peer the status says %q", says)
	}
	if says := splitting("node-b", next-1, at(stats.LastSeq)); says != "" {
		t.Fatalf("over a peer that re-anchored nothing the status says %q", says)
	}
	const there, nothing = "Re-anchor CREWLET_PAGES_LOG on node-b too", "nothing to re-anchor there"
	diverged := at(stats.LastSeq)
	diverged.LogDiverged = true
	for name, tc := range map[string]struct {
		pages *coord.DomainPosition
		says  string
	}{
		"its rows end within this log":  {at(stats.LastSeq), nothing},
		"its rows are past its end":     {at(stats.LastSeq + 7), there},
		"its rows hold another history": {diverged, there},
		"its row says nothing of it":    {nil, there},
	} {
		says := splitting("node-b", next, tc.pages)
		if !strings.Contains(says, "node-b already re-anchored "+tracker.spec.Name) || !strings.Contains(says, tc.says) {
			t.Errorf("where %s the status says %q, want node-b, the tracker's log and %q", name, says, tc.says)
		}
	}

	// THE TRANSITION REFUSES TOO, whatever is forced: only the case comes first, so
	// the log is made to look lost.
	in, err := e.reanchorInputs(t.Context(), pages)
	if err != nil {
		t.Fatalf("reanchorInputs: %v", err)
	}
	if in.Elsewhere, err = e.reanchoredElsewhere(t.Context(), pages); err != nil || len(in.Elsewhere) != 1 {
		t.Fatalf("reanchoredElsewhere = %+v, %v, want node-b's tracker", in.Elsewhere, err)
	}
	in.Position, in.Diverged = in.LastSeq+3, true
	if _, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt),
		Force: true, Discard: true}); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(toldOrError(err), "neither can adopt from the other") {
		t.Fatalf("a forced reanchor = %v, want the split refused", err)
	}

	// EVICTED, it is nobody's donor.
	appendEviction(t, tracker, "op-evict-b", "node-b")
	if says := splitting("", 0, nil); says != "" {
		t.Errorf("over an evicted peer the status says %q", says)
	}

	// A PEER THAT WENT DOWN BEFORE ITS ROW SAID SO left its record.
	stats, err = tracker.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	record, keeps, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: next, Case: statelog.ReanchorRestored, By: "ops-1", Writer: "node-c", At: time.Now().UTC(),
		Inputs: statelog.ReanchorInputs{Stream: tracker.spec.Name, StreamCreatedAt: stats.CreatedAt, KeyedTo: stats.CreatedAt},
	})
	if err != nil || !keeps {
		t.Fatalf("encode node-c's generation record: %v", err)
	}
	if _, _, err := tracker.log.Append(t.Context(), tracker.spec.SubjectPrefix+"."+record.Subject.String(),
		record.OpID, nil, tracker.signer.Seal(record.Payload)); err != nil {
		t.Fatalf("append node-c's generation record: %v", err)
	}
	if says := splitting("", 0, nil); !strings.Contains(says, "node-c already re-anchored "+tracker.spec.Name) {
		t.Errorf("over a record no row names the status says %q, want node-c", says)
	}
}
