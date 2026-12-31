package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A DONOR WHOSE ROWS END RIGHT BELOW A TRIM ON ANOTHER RECORD IS NOT TAKEN: the log holds nothing there any more, so
// by the log alone its snapshot fits, and this node would go on without what a restore had put in that place. Where it
// is the only one, the join ends and says why, and this node keeps its rows. One that fits is taken beside it.
//
// Mutations: weigh the artefact by the log alone; refuse one whose record is the one the trim took.
func TestADonorRightBelowATrimOnAnotherRecordIsNotTaken(t *testing.T) {
	logs := captureLogs(t)
	for name, parted := range map[string]bool{"another record": true, "the record the trim took": false} {
		t.Run(name, func(t *testing.T) {
			e, back, q := bootRejoinNode(t)
			quietRetention(t, e)
			s := e.core.Load().log
			quietHeartbeat(s)
			running, at, log, last := appendPastTheNode(t, e, q)
			_, _, took, held, err := log.At(t.Context(), last-1)
			if err != nil || !held {
				t.Fatalf("read the record the trim is to take: %v (%v)", held, err)
			}
			_, _, left, held, err := log.At(t.Context(), last)
			if err != nil || !held {
				t.Fatalf("read the record the trim is to leave: %v (%v)", held, err)
			}
			serveDonorNamed(t, "right-below", e, back, q, running, at, last-1, nil)
			if err := log.Purge(t.Context(), last); err != nil {
				t.Fatalf("purge: %v", err)
			}
			if parted {
				took = took.Add(time.Second) // what stood there once the log was restored
			}
			if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{Domain: running.domain.Name(), TrimTo: last, Floor: last,
				Removed: last, RemovedFrom: running.runner.StreamCreatedAt(), RemovedAt: took, LeftAt: left,
				At: time.Now().UTC(), By: "right-below"}); err != nil {
				t.Fatalf("publish what the trim removed: %v", err)
			}

			err = e.rejoin(s.run, s)
			if !parted {
				if err != nil {
					t.Fatalf("the donor that stands on the record the trim took is not taken: %v", err)
				}
				waitUntil(t, 20*time.Second, "the node to go on from the donor's rows", func() bool {
					return running.runner.Committed().Seq == last
				})
				return
			}
			if !errors.Is(err, errNoDonor) {
				t.Fatalf("the join over the only donor ends with %v, want %v", err, errNoDonor)
			}
			if !slices.ContainsFunc(logs.records(t), func(line map[string]any) bool {
				said, _ := line["error"].(string)
				return line["donor"] == "right-below" && strings.Contains(said, "or held one until it was trimmed")
			}) {
				t.Error("no log line says of the only donor why its rows don't fit")
			}
			if stands := trackerCheckpoint(t, e); stands.Seq != at.Seq {
				t.Fatalf("the node stands at %v after it, want its own rows at %v", stands, at)
			}
			serveDonorNamed(t, "level", e, back, q, running, at, last, nil)
			if err := e.rejoin(s.run, s); err != nil {
				t.Fatalf("with a donor that fits beside it the join ends with %v", err)
			}
			if stands := trackerCheckpoint(t, e); stands.Seq != last {
				t.Errorf("the node stands at %v, want the rows of the donor that fits, at %d", stands, last)
			}
		})
	}
}

// A NODE THAT ENDS RIGHT BELOW A TRIM ON ANOTHER RECORD STOPS THERE, IS OFFERED A REANCHOR AND ASKS FOR NO SNAPSHOT
// OVER ITS ROWS: each of the three compares them with the log by itself, and the log alone says that nothing is wrong.
// Where the trim's row doesn't say what stood there the node goes on, and says once that it couldn't tell.
//
// Mutations: leave the trim's word out of the applier, of the reanchor's facts, or of what an adoption would lose; go
// on without a word where the row says nothing, or say it on every heartbeat.
func TestANodeRightBelowATrimIsHeldToWhatItTook(t *testing.T) {
	logs := captureLogs(t)
	for name, tc := range map[string]struct{ parted, silent bool }{
		"another record": {parted: true}, "its own": {}, "a row that says nothing": {silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			parted := tc.parted
			e, back, q := bootRejoinNode(t)
			quietRetention(t, e)
			s := e.core.Load().log
			quietHeartbeat(s)
			holdHeartbeat(t, s)
			running, at, log, _ := appendPastTheNode(t, e, q)
			cp, _, err := statelog.CheckpointOf(t.Context(), s.estate().Reader(), running.spec.Name)
			if err != nil || cp.At.Seq != at.Seq || cp.StoredAt.IsZero() {
				t.Fatalf("the node's checkpoint is %+v (%v), want it to name the record at %d", cp, err, at.Seq)
			}
			took := cp.StoredAt
			if parted {
				took = took.Add(time.Second)
			}
			if tc.silent {
				took = time.Time{}
			}
			_, _, left, held, err := log.At(t.Context(), at.Seq+1)
			if err != nil || !held {
				t.Fatalf("read the record the trim is to leave: %v (%v)", held, err)
			}
			if err := log.Purge(t.Context(), at.Seq+1); err != nil {
				t.Fatalf("purge: %v", err)
			}
			if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{Domain: running.domain.Name(), TrimTo: at.Seq + 1,
				Floor: at.Seq + 1, Removed: at.Seq + 1, RemovedFrom: running.runner.StreamCreatedAt(), RemovedAt: took,
				LeftAt: left, At: time.Now().UTC(), By: "node-gone"}); err != nil {
				t.Fatalf("publish what the trim removed: %v", err)
			}

			view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil || (view.Case == statelog.ReanchorRestored) != parted {
				t.Errorf("a reanchor would be the %q case (%v), want the restored one: %v", view.Case, err, parted)
			}
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatalf("read the log: %v", err)
			}
			lost, err := s.lostRows(t.Context(), running.domain, running.log, stats, cp)
			if err != nil || (lost != nil) != parted {
				t.Errorf("an adoption would lose %+v of these rows (%v), want something: %v", lost, err, parted)
			}
			from := len(logs.records(t))
			for range 3 {
				if _, err := running.runner.VerifyCheckpoint(t.Context()); err != nil {
					t.Fatalf("verify the checkpoint: %v", err)
				}
			}
			said := 0
			for _, line := range logs.records(t)[from:] {
				if line["msg"] == "statelog_checkpoint_unverified" && line["stream"] == running.spec.Name {
					said++
					if detail, _ := line["detail"].(string); !strings.Contains(detail, "If another data node was up throughout, "+
						"take its snapshot to be sure: stop this node, "+statelog.MoveAside) {
						t.Errorf("it says %q, want what settles it", detail)
					}
				}
			}
			if want := map[bool]int{true: 1}[tc.silent]; said != want {
				t.Errorf("it says %d times that it couldn't tell, want %d", said, want)
			}
			if got := running.runner.Diverged(); got != parted {
				t.Errorf("the applier holds the log for another history: %v, want %v", got, parted)
			}
		})
	}
}
