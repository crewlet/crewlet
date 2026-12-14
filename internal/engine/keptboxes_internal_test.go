package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// keptRecord is a kept box's record as a test writes it.
func keptRecord(box, turn string, at time.Time) sandbox.KeptBox {
	return sandbox.KeptBox{Box: box, Seat: "seat-1", Handle: "swe", Turn: turn, Harness: "claude-code",
		Placement: sandbox.Container, ImageID: "sha256:img", SetupKey: "key-1", Bytes: 1 << 30,
		KeptAt: at, BoxSince: coord.StoredOn[coord.InRuns](at.Add(-time.Hour)), Removed: []string{".config/tool/token"},
		RemovedMore: 2}
}

// A KEPT BOX'S RECORD OUTLIVES ITS NODE'S RESTART, whole, in the node's own
// file. Mutation: drop a column from Keep's write, and the record read back
// after the reopen differs.
func TestAKeptBoxsRecordOutlivesItsNodesRestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "node.db")
	db := storetest.OpenNode(t, path, store.Options{})
	at := time.Now().UTC().Truncate(time.Microsecond)
	want := keptRecord("box-1", "turn-1", at)
	if err := (keptBoxes{db: db}).Keep(t.Context(), want); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := store.OpenNode(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	got, err := (keptBoxes{db: reopened}).List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || !slices.Equal(got[0].Removed, want.Removed) || got[0].Box != want.Box ||
		got[0].Turn != want.Turn || got[0].SetupKey != want.SetupKey || got[0].ImageID != want.ImageID ||
		got[0].Bytes != want.Bytes || !got[0].KeptAt.Equal(want.KeptAt) || !got[0].BoxSince.Equal(want.BoxSince) ||
		got[0].RemovedMore != want.RemovedMore || got[0].Placement != want.Placement || got[0].Handle != want.Handle {
		t.Fatalf("after the restart the records are %+v, want [%+v]", got, want)
	}
}

// ONE NEXT TURN TAKES A KEPT BOX, however many race for it, and none takes it
// for a turn its record does not name, nor once its box is gone. Mutation:
// drop the empty taker from Take's condition, and every racer takes it.
func TestOneNextTurnTakesAKeptBox(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	kept := keptBoxes{db: db}
	at := time.Now().UTC()
	if err := kept.Keep(t.Context(), keptRecord("box-1", "turn-1", at)); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if took, err := kept.Take(t.Context(), "box-1", "turn-0", "next-x"); err != nil || took {
		t.Fatalf("a take for a turn the record does not name = %v, %v; want refused", took, err)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins []string
	)
	for _, by := range []string{"next-a", "next-b", "next-c", "next-d"} {
		wg.Go(func() {
			took, err := kept.Take(t.Context(), "box-1", "turn-1", by)
			if err != nil {
				t.Errorf("Take(%s): %v", by, err)
				return
			}
			if took {
				mu.Lock()
				wins = append(wins, by)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(wins) != 1 {
		t.Fatalf("takers that won = %v, want exactly one", wins)
	}
	records, err := kept.List(t.Context())
	if err != nil || len(records) != 1 || records[0].TakenBy != wins[0] {
		t.Fatalf("records = %+v, %v; want one taken by %s", records, err, wins[0])
	}

	gone := keptRecord("box-2", "turn-2", at)
	gone.Gone = executorkeep.BoxEvicted
	if err := kept.Keep(t.Context(), gone); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if took, err := kept.Take(t.Context(), "box-2", "turn-2", "next-e"); err != nil || took {
		t.Fatalf("a take of an evicted box = %v, %v; want refused", took, err)
	}
	if err := kept.Forget(t.Context(), "box-2"); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if err := kept.Forget(t.Context(), "box-2"); err != nil {
		t.Fatalf("Forget of a record already gone: %v", err)
	}
}

// boxesLeftOf answers the box a node keeps of one turn, kept, and the sealed
// box the log names of it, sealed, counting the sealed reads.
type boxesLeftOf struct {
	kept       *sandbox.KeptBox
	sealed     *executorkeep.BoxArchiveRow
	sealedErr  error
	sealedRead int
}

func (b *boxesLeftOf) KeptBoxOf(_ context.Context, turn string) (sandbox.KeptBox, bool, error) {
	if b.kept == nil || b.kept.Turn != turn {
		return sandbox.KeptBox{}, false, nil
	}
	return *b.kept, true, nil
}

func (b *boxesLeftOf) SealedBoxOf(_ context.Context, handle, turn string) (executorkeep.BoxArchiveRow, bool,
	error) {

	b.sealedRead++
	if b.sealedErr != nil || b.sealed == nil || b.sealed.Handle != handle || b.sealed.Turn != turn {
		return executorkeep.BoxArchiveRow{}, false, b.sealedErr
	}
	return *b.sealed, true, nil
}

// A NEXT TURN'S LEAD IS WRITTEN FOR THE BOX ITS LAST TURN LEFT, WHEREVER IT IS:
// kept on this node and waiting, the in-place lead and no read of the log; kept
// here but taken or gone, neither; kept nowhere here, the sealed box the log
// names for the seat's turn, read once; and a read that fails, neither, so the
// launch takes no box.
//
// Mutation: read the sealed box under another seat, beside a kept one, or keep
// it on a failed read, and this goes red.
func TestANextTurnsLeadIsWrittenForTheBoxItsLastTurnLeft(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC()
	waiting, taken := keptRecord("box-1", "turn-1", at), keptRecord("box-1", "turn-1", at)
	taken.TakenBy = "turn-0"
	sealed := &executorkeep.BoxArchiveRow{Handle: "swe", Turn: "turn-1", LeftOut: []string{"repo/.env"}}
	for name, tc := range map[string]struct {
		left        boxesLeftOf
		kept, seals bool
		reads       int
	}{
		"kept here":          {left: boxesLeftOf{kept: &waiting, sealed: sealed}, kept: true},
		"kept here, taken":   {left: boxesLeftOf{kept: &taken, sealed: sealed}},
		"sealed":             {left: boxesLeftOf{sealed: sealed}, seals: true, reads: 1},
		"kept nowhere":       {left: boxesLeftOf{}, reads: 1},
		"a read that failed": {left: boxesLeftOf{sealed: sealed, sealedErr: errors.New("no quorum")}, reads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := tc.left
			basis := runner.SessionBasis{Base: &runner.BaseBasis{Turn: "turn-1"}}
			got := keptBoxBasis(t.Context(), &left, "swe", basis)
			if (got.Base.Box != nil) != tc.kept || (got.Base.Sealed != nil) != tc.seals || left.sealedRead != tc.reads {
				t.Errorf("the basis holds a kept box %v and a sealed one %v after %d reads, want %v, %v, %d",
					got.Base.Box != nil, got.Base.Sealed != nil, left.sealedRead, tc.kept, tc.seals, tc.reads)
			}
			if basis.Base.Box != nil || basis.Base.Sealed != nil {
				t.Error("the caller's basis was written through")
			}
		})
	}
}
