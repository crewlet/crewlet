package engine

import (
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// keptRecord is a kept box's record as a test writes it.
func keptRecord(box, turn string, at time.Time) sandbox.KeptBox {
	return sandbox.KeptBox{Box: box, Seat: "seat-1", Handle: "swe", Turn: turn, Harness: "claude-code",
		Placement: sandbox.Container, ImageID: "sha256:img", SetupKey: "key-1", Bytes: 1 << 30,
		KeptAt: at, BoxSince: at.Add(-time.Hour), Removed: []string{".config/tool/token"}, RemovedMore: 2}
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
