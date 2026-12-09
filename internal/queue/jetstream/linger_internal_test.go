package jetstream

import (
	"log/slog"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
)

// THE WINDOW IS THE BOUND, HOWEVER FULL THE FETCHES INSIDE IT COME BACK: a
// drain stops waiting at the first fetch that returns past its window's end,
// though every fetch brought mail, and one read of what the topic holds now
// ends it. On the drain itself, since a real broker cannot promise an arrival
// in each fetch (TestTheLingerWindowDoesNotSlideWithArrivals). Each scripted
// pull brings a message and a quarter of the window by the case's clock: the
// first, four fetches to the end and the closing read hold six.
//
// Mutation: end the window only on an empty fetch, move its end to each
// arrival, or end it on the wall clock, and the drain runs to its cap; give it
// no window, and it ends at the read after the first; drop the closing read,
// and it holds five.
func TestTheLingerWindowEndsAtItsDeadlineWhateverItsFetchesBring(t *testing.T) {
	t.Parallel()
	const (
		window = time.Minute
		// Well under spunPulls, which ends the case from inside a drain
		// that never stops asking.
		maxBatch = 16
	)
	clock := &queuetest.Clock{}
	cons := &scriptedConsumer{t: t, clock: clock, step: window / 4,
		answers: []pullAnswer{{delivered: []mail{eventMsg{}}}}}
	a := &attachment{
		q:        &Queue{cfg: Config{clock: clock}},
		cons:     cons,
		log:      slog.New(slog.DiscardHandler),
		fetching: t.Context(),
	}
	batch := a.drain(t.Context(), queue.NewBatchOptions(window.Seconds(), maxBatch))
	if len(batch) != 6 || len(cons.fetches) != 6 {
		t.Fatalf("a drain whose every pull brought a message and a quarter of its window "+
			"held %d message(s) from %d pull(s), want 6 from 6: the first, one from each "+
			"pull up to the window's end and the read that closes it (%d is the cap, which "+
			"a drain runs on to when its window slid, or when it ends the window on a clock "+
			"other than the one it was handed)", len(batch), len(cons.fetches), maxBatch)
	}
}
