package engine

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE WITHOUT ROWS THAT ASKS ABOUT A DELETED LOG IS ANSWERED BESIDE ONE THAT RUNS AND SERVES THE LIVE ONE. Its own snapshot says that it
// had read the deleted log, which makes its question one about lost reading. The answer opens no generation and goes past nobody, so there
// is nothing to refuse while the other runs.
//
// Mutations: open a generation for a node without rows beside one that serves the log; refuse whoever asks while another node runs.
func TestANodeWithoutRowsIsAnsweredAboutADeletedLogBesideOneThatServes(t *testing.T) {
	t.Parallel()
	e, _, _ := engineWithRecords(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	for i := range 8 {
		mustEvict(t, e, "a record more", fmt.Sprintf("more-%d", i), fmt.Sprintf("gone-%d", i))
	}
	waitApplied(t, running)
	quietHeartbeat(s)
	holdHeartbeat(t, s)
	s.haltAppliers()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	deleted := stats.CreatedAt.Add(-2 * time.Hour)
	setCheckpoint(t, e, running, rowsOfLog{deleted, 6}, deleted.Add(time.Hour))
	no := false
	_, _, stored, _, err := running.log.At(t.Context(), stats.LastSeq)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "other-node", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {Seq: stats.LastSeq, AppliedThrough: stats.LastSeq, StreamCreatedAt: stats.CreatedAt,
			CheckpointStoredAt: stored, Asks: &no, Stood: coord.StoodIn{StreamCreatedAt: stats.CreatedAt, Seq: stats.LastSeq, StoredAt: stored}}}}); err != nil {
		t.Fatal(err)
	}
	snapshotOfItsRows(t, s)
	setCheckpoint(t, e, running, rowsOfLog{}, time.Time{})

	lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource("other-node"), coord.AcquireOptions{Owner: "other-node:1", TTL: 30 * time.Second})
	if err != nil || lease == nil {
		t.Fatalf("its presence: %v (%v)", lease, err)
	}
	waitUntil(t, 10*time.Second, "the other node's presence", func() bool {
		live, err := s.live(t.Context())
		return err == nil && slices.ContainsFunc(live, func(p statelog.Presence) bool { return p.NodeID == "other-node" })
	})
	in, err := e.reanchorFacts(t.Context(), running, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if e.runningPast(t.Context(), &in, time.Minute); in.RunningUnread != nil {
		t.Fatal(in.RunningUnread)
	}
	plan, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(stats.CreatedAt), Discard: true, Force: true})
	if err != nil || plan.Case != statelog.ReanchorServed || plan.Generation != 0 || !slices.Equal(plan.ServedBy, []string{"other-node"}) ||
		len(plan.GivenUp)+len(plan.Unread) > 0 || plan.ReadBefore == nil || !statelog.SameRecord(plan.ReadBefore.StreamCreatedAt, deleted) {
		t.Errorf("asking about the deleted log beside one that serves this one, it is answered %+v (%v), by %+v, want case %s, which opens and gives up nothing",
			plan, err, in.ReadBefore, statelog.ReanchorServed)
	}
	if held, err := e.backends.Coord.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil || !held {
		t.Fatalf("its presence lapsed meanwhile (%v, %v)", held, err)
	}
}
