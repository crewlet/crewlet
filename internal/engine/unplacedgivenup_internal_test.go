package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A REANCHOR GIVES UP NOTHING OF A DAMAGED PEER THAT IT WOULD ASK ABOUT HAD THE PEER'S ROW STILL READ: wherever the last record of a stopped
// peer is, and wherever these rows are, one that can't say where its rows are is named wherever a readable one is, and passed only with the
// force flag, which then says what goes. It may ask more, never less. Where these rows are on the log, only what this node had read
// itself brings a reanchor about, so that is what it asks over.
//
// WHILE THAT PEER RUNS NO FLAG GOES PAST IT, and the answer says to stop it, since a reanchor there, or its snapshot, is no way on.
//
// Mutations: say nothing of stopping it; weigh the damaged one by its zeros where peers are held against these rows; leave out those whose record the log holds.
func TestAReanchorGivesUpNoMoreOfADamagedPeer(t *testing.T) {
	t.Parallel()
	e, _, _ := engineWithRecords(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	for i := range 8 {
		if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: fmt.Sprintf("gone-%d", i), OpID: statelog.NewOpID(time.Now(), fmt.Sprintf("evict-%d", i)),
			By: gateOperator}); err != nil || !res.Complete() {
			t.Fatalf("a record more on every log: %+v, %v", res, err)
		}
	}
	waitApplied(t, running)
	quietHeartbeat(s)
	holdHeartbeat(t, s)
	s.haltAppliers()
	stats, err := running.log.Stats(t.Context())
	if err != nil || stats.FirstSeq != 1 || stats.LastSeq < 8 {
		t.Fatalf("the log is %+v (%v), want eight records from the first on", stats, err)
	}
	stored := map[uint64]time.Time{}
	for seq := uint64(1); seq <= stats.LastSeq; seq++ {
		_, _, at, held, err := running.log.At(t.Context(), seq)
		if err != nil || !held {
			t.Fatalf("record %d: %v (%v)", seq, held, err)
		}
		stored[seq] = at
	}
	if err := running.log.Purge(t.Context(), 4); err != nil {
		t.Fatal(err)
	}
	const gen = 2
	live, last, later := stats.CreatedAt, stats.LastSeq, time.Now().UTC().Add(time.Hour)
	stands := func(gen uint32, seq uint64, at time.Time) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: live, Generation: gen, Seq: seq, StoredAt: at}
	}
	peers := map[string]coord.StoodIn{
		"past the log's end":       stands(gen, last+9, later),
		"trimmed":                  stands(gen, 4, stored[4]),
		"on the log":               stands(gen, last-1, stored[last-1]),
		"another one on the log":   stands(gen, last-1, later),
		"of an earlier generation": stands(gen-1, last+9, later),
	}
	type rows struct {
		gen uint32
		seq uint64
		at  time.Time
	}
	here := map[string]rows{"on the log": {gen, last, stored[last]}, "past its end": {gen, last + 3, later}, "behind the trim": {gen, 2, stored[2]},
		"a generation back": {gen - 1, last, stored[last]}, "nowhere": {}}
	// Where the peer that reads is named, so that no cell is alike for being empty.
	named, stops := 0, 0
	for at, own := range here {
		if own.gen == 0 {
			execsOnRows(t, e.backends, `DELETE FROM statelog_cursor WHERE stream = '`+running.spec.Name+`'`)
		} else {
			execsOnRows(t, e.backends, fmt.Sprintf(`INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, stored_at, newest_stored_at, updated_at)
				VALUES ('%s', %d, %d, %d, %d, %d, 0) ON CONFLICT (stream) DO UPDATE SET generation = excluded.generation, seq = excluded.seq,
				stored_at = excluded.stored_at, newest_stored_at = excluded.newest_stored_at`, running.spec.Name, own.gen, own.seq, store.EncodeTime(live),
				store.EncodeTime(own.at), store.EncodeTime(own.at)))
		}
		for where, stood := range peers {
			passes := false
			asks := func(pos coord.DomainPosition, force bool) (statelog.ReanchorPlan, string, bool) {
				t.Helper()
				if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "other-node", At: time.Now().UTC(),
					Domains: map[string]coord.DomainPosition{running.domain.Name(): pos}}); err != nil {
					t.Fatal(err)
				}
				in, err := e.reanchorFacts(t.Context(), running, time.Now().Add(time.Minute))
				if err != nil {
					t.Fatalf("these rows %s, its record %s: %v", at, where, err)
				}
				if at == "on the log" {
					in.ReadBefore = &statelog.HeldRecord{StreamCreatedAt: live, Generation: gen, Seq: last + 20, StoredAt: later}
				}
				e.runningPast(t.Context(), &in, GateJudgeBudget)
				if in.RunningUnread != nil {
					t.Fatal(in.RunningUnread)
				}
				passes = slices.Contains(in.Passes(), "other-node")
				plan, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(live), Discard: true, Force: force})
				said, _ := statelog.Tell(err)
				return plan, said, errors.Is(err, statelog.ErrReanchorRefused)
			}
			names := func(said string) bool { return strings.Contains(said, "other-node") }
			no := false
			read := coord.DomainPosition{Generation: stood.Generation, Seq: stood.Seq, AppliedThrough: stood.Seq, StreamCreatedAt: live, CheckpointStoredAt: stood.StoredAt,
				Stood: stood, Asks: &no}
			damaged := coord.DomainPosition{Unplaced: true, Stood: stood}
			_, want, refused := asks(read, false)
			_, got, refuses := asks(damaged, false)
			asked, alike := refused && names(want), refuses && names(got)
			t.Logf("these rows %s, its record %s: named %v, damaged %v", at, where, asked, alike)
			if asked {
				named++
			}
			if refused && !refuses || asked && !alike || strings.Contains(want, "force flag") && !strings.Contains(got, "force flag") {
				t.Errorf("these rows %s, its record %s: over the damaged peer it says\n%q\nand over the readable one\n%q", at, where, got, want)
			}
			if alike && !strings.Contains(got, `the database of "other-node" can't say where its rows are`) {
				t.Errorf("these rows %s, its record %s: it says %q, and nothing of what comes first there", at, where, got)
			}
			of := func(g statelog.GivenUp) bool { return g.Node == "other-node" }
			plan, want, refused := asks(read, true)
			over, got, refuses := asks(damaged, true)
			if refused != refuses || refused && names(want) && !names(got) {
				t.Errorf("these rows %s, its record %s: forced, it's refused over the damaged peer: %v, by\n%q\nand over the readable one: %v, by\n%q", at, where,
					refuses, got, refused, want)
			}
			if !refused && slices.ContainsFunc(plan.GivenUp, of) && !slices.ContainsFunc(over.GivenUp, of) {
				t.Errorf("these rows %s, its record %s: forced it gives up %+v of the damaged peer, and %+v of the readable one", at, where, over.GivenUp, plan.GivenUp)
			}

			lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource("other-node"),
				coord.AcquireOptions{Owner: "other-node:1", TTL: seat.SeatLeaseTTL})
			if err != nil || lease == nil {
				t.Fatalf("take other-node's presence up: %v, %v", lease, err)
			}
			_, said, running := asks(damaged, true)
			if still, err := e.backends.Coord.Get(t.Context(), lease.Resource); err != nil || still == nil || still.Epoch != lease.Epoch {
				t.Errorf("these rows %s, its record %s: its presence lapsed before the answer, which so says nothing of a node that runs: %v (%v)",
					at, where, still, err)
				continue
			}
			if passes {
				stops++
				if !running || !names(said) || !strings.Contains(said, "stop it first") && !strings.Contains(said, `stop "other-node"`) {
					t.Errorf("these rows %s, its record %s: while it runs, forced, it says %q (refused: %v), want it stopped first", at, where, said, running)
				}
				if strings.Contains(said, "To go on without them instead") && strings.Count(said, `stop "other-node"`) > 1 {
					t.Errorf("these rows %s, its record %s: it says twice to stop the node: %q", at, where, said)
				}
			}
			if _, err := e.backends.Coord.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	if named < 12 || stops < 12 {
		t.Errorf("the readable peer is named in %d of %d cells, and the damaged one is gone past in %d, so the table shows little", named,
			len(peers)*len(here), stops)
	}
}
