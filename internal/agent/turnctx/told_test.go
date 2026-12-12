package turnctx_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
)

var landedAt = types.ToldPosition{Stream: "access", Packed: 7, KeyedTo: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}

// A told record that did not land settles nothing: the note that saw the
// failure is unordered, the next asker writes again, and once one lands no
// later asker writes.
func TestOnlyALandedToldRecordSettlesTheTurn(t *testing.T) {
	var writes int
	told := turnctx.NewTold(func(context.Context) (types.ToldPosition, bool) {
		writes++
		return landedAt, writes > 1
	})
	ctx := context.Background()
	if got := told.Through(ctx); got != (types.ToldPosition{}) {
		t.Fatalf("a failed write answered %+v; want the zero position, which orders nothing", got)
	}
	if got := told.Settled(); got != (types.ToldPosition{}) {
		t.Fatalf("Settled after a failed write = %+v; want zero", got)
	}
	if got := told.Through(ctx); got != landedAt {
		t.Fatalf("the second asker got %+v; want the record it wrote, %+v", got, landedAt)
	}
	if got := told.Through(ctx); got != landedAt || writes != 2 {
		t.Fatalf("after the record landed: %+v and %d writes; want %+v and 2", got, writes, landedAt)
	}
	if got := told.Settled(); got != landedAt {
		t.Fatalf("Settled = %+v; want %+v", got, landedAt)
	}
}

// Two first notes of one turn write one told record: the second waits for the
// first's write and takes its position.
func TestTwoFirstNotesWriteOneToldRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var writes atomic.Int32
		release := make(chan struct{})
		told := turnctx.NewTold(func(context.Context) (types.ToldPosition, bool) {
			writes.Add(1)
			<-release
			return landedAt, true
		})
		var wg sync.WaitGroup
		got := make([]types.ToldPosition, 2)
		for i := range got {
			wg.Go(func() { got[i] = told.Through(context.Background()) })
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if n := writes.Load(); n != 1 {
			t.Fatalf("two first notes wrote %d told records; want 1", n)
		}
		for i, at := range got {
			if at != landedAt {
				t.Fatalf("note %d got %+v; want %+v", i, at, landedAt)
			}
		}
	})
}

// A note waiting on another's write gives up with its own context, unordered,
// rather than holding its tool call past its deadline.
func TestANoteWaitingOnTheToldWriteLeavesWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		told := turnctx.NewTold(func(context.Context) (types.ToldPosition, bool) {
			<-release
			return landedAt, true
		})
		go told.Through(context.Background())
		synctest.Wait()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := told.Through(ctx); got != (types.ToldPosition{}) {
			t.Fatalf("a cancelled waiter got %+v; want zero", got)
		}
		close(release)
	})
}

// A turn with nothing to write was told through what its dispatch read, and
// a nil handle through nothing known.
func TestASettledToldWritesNothing(t *testing.T) {
	if got := turnctx.SettledTold(landedAt).Through(context.Background()); got != landedAt {
		t.Fatalf("Through = %+v; want %+v", got, landedAt)
	}
	var none *turnctx.Told
	if got := none.Through(context.Background()); got != (types.ToldPosition{}) {
		t.Fatalf("a nil handle answered %+v", got)
	}
}
