package observe_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
)

// gapQueue is a queue whose stream subscription hands the case the Gap its
// subscriber asked for, which the twin never calls.
type gapQueue struct {
	queue.EventQueue
	mu  sync.Mutex
	gap func(context.Context)
}

func (g *gapQueue) SubscribeStream(ctx context.Context, pattern string, h queue.StreamHandler,
	opts ...queue.StreamOption) (queue.Unsubscribe, error) {
	g.mu.Lock()
	g.gap = queue.ResolveStream(opts...).Gap
	g.mu.Unlock()
	return g.EventQueue.SubscribeStream(ctx, pattern, h, opts...)
}

// A GAP IN THE LIVE FEED READS THE PROJECTION'S SEEDS AGAIN, AFTER THE
// PROJECTION FORGOT WHICH OF ITS STATE THE FEED SET.
//
// A feed that missed events the stream no longer holds left the projection
// holding what it was told and nothing of what it was not, for the life of the
// process; the stores it was seeded from hold the rest, so the boot seeds are
// read again. Read before the projection forgot, the re-seed would defer to the
// very state the gap left stale.
//
// Mutations: have the projector's Gap read nothing, and the seeds are read
// once; have it skip FeedGap, or call it after the seeds are asked for, and the
// projection is found untold.
func TestAGapInTheLiveFeedReadsTheProjectionsSeedsAgain(t *testing.T) {
	t.Parallel()
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	gq := &gapQueue{EventQueue: q}

	var reads atomic.Int64
	live := &ingester{}
	seeding := observe.NewSeeding(observe.BootSeed{
		Name: "the history", NotSeeded: "history_not_seeded", Seeded: "history_seeded",
		Attempt: func(context.Context) error {
			reads.Add(1)
			return nil
		},
	})
	// The order is judged where the gap asks for the seeds, within its own call,
	// so it rests on nothing a read hands over after it is counted.
	toldFirst := false
	p := observe.NewProjector(gq, live, func() {
		toldFirst = live.gapsTold() == 1
		seeding.Again()
	})
	if err := p.Start(t.Context()); err != nil {
		t.Fatalf("projector start: %v", err)
	}
	t.Cleanup(func() { p.Stop(context.Background()) })
	seeding.Start(t.Context())
	t.Cleanup(seeding.Stop)
	waitFor(t, "the boot's read of the seed", func() bool { return reads.Load() == 1 })

	gq.mu.Lock()
	gap := gq.gap
	gq.mu.Unlock()
	if gap == nil {
		t.Fatal("the projector's feed asked to be told of no gap")
	}
	gap(t.Context())
	waitFor(t, "the seed read again after the gap", func() bool { return reads.Load() == 2 })
	if !toldFirst {
		t.Error("the seeds were asked for again before the projection was told of the gap")
	}
}

// A SEED BEING READ WHEN THE FEED GAPS IS READ ONCE MORE AFTER IT LANDS: what it
// read may predate the gap.
//
// Mutation: have Again leave a seed still being read alone, and the read that
// began before the gap is the last.
func TestASeedBeingReadAtAGapIsReadOnceMore(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	release := make(chan struct{})
	seeding := observe.NewSeeding(observe.BootSeed{
		Name: "the history", NotSeeded: "history_not_seeded", Seeded: "history_seeded",
		Attempt: func(ctx context.Context) error {
			if reads.Add(1) == 1 {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			return nil
		},
	})
	seeding.Start(t.Context())
	t.Cleanup(seeding.Stop)
	waitFor(t, "the boot's read of the seed to begin", func() bool { return reads.Load() == 1 })
	seeding.Again()
	close(release)
	waitFor(t, "the seed read again after the read the gap found", func() bool { return reads.Load() == 2 })
}
