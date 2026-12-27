package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A SNAPSHOT IS ADOPTED ONLY WHERE IT HOLDS THIS NODE'S NEWEST RECORD. The donor's answer
// spares a transfer and is not believed alone: its rows can be newer than its artefact, and
// the file decides before anything is installed. No answer is a no, and an artefact older
// than the rows is one to wait for.
//
// Mutations: weigh no offer by its answer; read a missing answer as a yes; install without
// asking the file.
func TestASnapshotIsAdoptedOnlyWhereItHoldsThisNodesNewestRecord(t *testing.T) {
	t.Parallel()
	asked := statelog.AskedRecord{ConsumedRecord: statelog.ConsumedRecord{Generation: 1, Seq: 4_100,
		StoredAt: time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)}, Through: 2}
	says := func(held bool) func(context.Context, map[string]statelog.AskedRecord) (map[string]bool, error) {
		return func(_ context.Context, records map[string]statelog.AskedRecord) (map[string]bool, error) {
			if records["probe"] != asked {
				return nil, fmt.Errorf("asked about %+v, want %+v", records, asked)
			}
			return map[string]bool{"probe": held}, nil
		}
	}
	for name, tc := range map[string]struct {
		inFile  bool
		holds   func(context.Context, map[string]statelog.AskedRecord) (map[string]bool, error)
		adopts  bool
		fetched bool
		notHeld []string
		unready []string
	}{
		"its rows and its artefact hold it": {inFile: true, holds: says(true), adopts: true, fetched: true},
		"its rows don't":                    {holds: says(false), notHeld: []string{"probe"}},
		"it doesn't say":                    {inFile: true, notHeld: []string{"probe"}},
		"it couldn't read its rows": {inFile: true, holds: func(context.Context, map[string]statelog.AskedRecord) (map[string]bool, error) {
			return nil, errors.New("the estate is closed")
		}, notHeld: []string{"probe"}},
		"its artefact is older than its rows": {holds: says(true), fetched: true, unready: []string{"donor"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newJoinHarnessFrom(t, joinDonor{seed: func(t *testing.T, estate store.ReplicatedHandle) {
				t.Helper()
				if !tc.inFile {
					return
				}
				if err := estate.Tx(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.ExecContext(t.Context(), `
						INSERT INTO statelog_consumed (stream, position, stored_at) VALUES (?, ?, ?)`, probeStream,
						statelog.Position{Stream: probeStream, Generation: asked.Generation, Seq: asked.Seq}.Packed(),
						store.EncodeTime(asked.StoredAt))
					return err
				}); err != nil {
					t.Fatalf("name the donor's record: %v", err)
				}
			}})
			h.holding, h.holds = map[string]statelog.AskedRecord{"probe": asked}, tc.holds

			_, err := h.adopter(t).Join(t.Context())
			if tc.adopts {
				if err != nil {
					t.Fatalf("Join: %v", err)
				}
				return
			}
			var none *statelog.NoOffer
			if !errors.As(err, &none) {
				t.Fatalf("Join = %v, want no offer", err)
			}
			if !slices.Equal(none.NotHeld, tc.notHeld) || !slices.Equal(none.Unready, tc.unready) || none.Unfit || none.Busy {
				t.Errorf("no offer: %+v, want not held %v, unready %v", none, tc.notHeld, tc.unready)
			}
			if fetched := h.holdAsks.Load() > 0; fetched != tc.fetched {
				t.Errorf("a transfer began: %v, want %v", fetched, tc.fetched)
			}
			if h.closes.Load() != 0 {
				t.Error("the live database was closed for a snapshot that isn't adopted")
			}
		})
	}
}

// NOR ONE THAT STOPS BEFORE A RECORD THE LOG LOST SINCE THESE ROWS APPLIED IT: they may be
// its last copy. The join says which log, and which donor's artefact stopped short, whose
// next may not.
//
// Mutations: refuse nothing for it; or refuse it as below a floor.
func TestAJoinerTakesNoCopyThatStopsBeforeARecordTheLogLost(t *testing.T) {
	t.Parallel()
	h := newJoinHarness(t)
	h.lost = map[string]uint64{"probe": 1 << 40}
	_, err := h.adopter(t).Join(t.Context())
	var none *statelog.NoOffer
	if !errors.As(err, &none) {
		t.Fatalf("Join = %v, want no offer", err)
	}
	if !slices.Equal(none.NotHeld, []string{"probe"}) || !slices.Equal(none.Short, []string{"donor"}) ||
		len(none.Unready) != 0 || none.Unfit {
		t.Errorf("no offer: %+v, want the probe's record not held and the donor short", none)
	}
	if h.holdAsks.Load() != 0 || h.closes.Load() != 0 {
		t.Error("a transfer began for a snapshot that would lose a record")
	}

	covered := newJoinHarness(t)
	covered.lost = map[string]uint64{"probe": 4_000}
	if _, err := covered.adopter(t).Join(t.Context()); err != nil {
		t.Errorf("Join = %v, want a copy past the lost record adopted", err)
	}
}

// EVERY RECORD CONSUMED IS NAMED, WHATEVER IT DID, in the transaction that consumed it:
// one a gate dropped or this build can't read is still one a peer may lack. A read barrier
// writes nothing and is none, or a quiet log's tail would keep a node waiting for good.
//
// Mutations: name only what was applied; name the barriers.
func TestEveryRecordConsumedIsNamed(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "1", "op-1", nil))
	h.fetch.offer(2, env(2, "edit", "2", "op-2", needsLater))
	h.fetch.offer(3, barrierEnv())
	if err := h.run(3); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.retainedCount(); got != 1 {
		t.Fatalf("%d records retained, want the newer build's: the premise fails", got)
	}
	newest, found, err := statelog.NewestConsumed(t.Context(), h.estate, probeDomain{})
	if err != nil || !found || newest.Generation != 1 || newest.Seq != 2 || newest.StoredAt.IsZero() {
		t.Fatalf("the newest record named is %+v (%v, %v), want the one retained at 2 and not the barrier at 3",
			newest, found, err)
	}
	// THE LEDGER FORGETS AN OPERATION, a sign-in after an hour, and the name stays.
	if _, err := h.runner.PurgeOps(t.Context(), time.Now().AddDate(100, 0, 0)); err != nil {
		t.Fatalf("empty the ledger: %v", err)
	}
	if kept, err := h.ledgerHolds("op-1"); err != nil || kept {
		t.Fatalf("the ledger still holds op-1 (%v, %v): the premise fails", kept, err)
	}
	held, err := statelog.HoldsConsumed(t.Context(), h.estate,
		map[string]statelog.Registered{"probe": {Domain: probeDomain{}, Spec: specOf(probeDomain{})}},
		map[string]statelog.AskedRecord{"probe": {ConsumedRecord: newest}, "nobody": {ConsumedRecord: newest}})
	if err != nil || len(held) != 1 || !held["probe"] {
		t.Errorf("HoldsConsumed = %v, %v, want the probe's alone", held, err)
	}
}

// WHOSE ROWS A REANCHOR GIVES UP is what its operator accepted losing: over -force every
// peer the refusal names, not only the furthest. Accepting nothing gives nobody up, and nor
// does discarding records, which are on the log for each node to see for itself.
//
// Mutations: name the furthest alone; name a peer no further on than this node.
func TestAReanchorGivesUpTheRowsItsOperatorAccepted(t *testing.T) {
	t.Parallel()
	peer := func(node string, seq uint64) statelog.GivenUp {
		return statelog.GivenUp{Node: node, Generation: 1, Seq: seq, StoredAt: reanchorCreated}
	}
	in := reanchorInputs()
	in.KeyedTo, in.FirstSeq, in.LastSeq, in.Position = in.StreamCreatedAt, 1, 90, 100
	in.Highest = 130
	in.Ahead = []statelog.AheadPeer{{GivenUp: peer("node-b", 110)}, {GivenUp: peer("node-c", 130)},
		{GivenUp: peer("node-d", 95), Held: statelog.HeldThere}}
	wants := []statelog.GivenUp{peer("node-b", 110), peer("node-c", 130)}

	_, err := statelog.PermitReanchor(in, confirmed())
	if want := "node-b reached 110 and node-c reached 130"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal is %v, want both nodes ahead named: %q", err, want)
	}
	forced := confirmed()
	forced.Force = true
	for name, tc := range map[string]struct {
		discards bool
		guard    statelog.ReanchorGuard
		wants    []statelog.GivenUp
	}{
		"forced":               {guard: forced, wants: wants},
		"forced and discarded": {discards: true, guard: forced, wants: wants},
	} {
		facts, guard := in, tc.guard
		if tc.discards {
			facts.Unheld, guard.Discard = &statelog.TailRecord{Seq: 90}, true
		}
		plan, err := statelog.PermitReanchor(facts, guard)
		if err != nil || !slices.Equal(plan.GivenUp, tc.wants) {
			t.Errorf("%s: gives up %+v (%v), want %+v", name, plan.GivenUp, err, tc.wants)
		}
	}
	in.Ahead, in.Highest = nil, 0
	if plan, err := statelog.PermitReanchor(in, confirmed()); err != nil || len(plan.GivenUp) != 0 {
		t.Errorf("a reanchor nobody had to accept anything for gives up %+v (%v)", plan.GivenUp, err)
	}
}
