package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet/readaudit"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// unmeasuredInstants is how many event instants rec counted minted unmeasured.
func unmeasuredInstants(rec *metrics.Recorder) uint64 {
	for _, s := range rec.Read() {
		if s.Name == metrics.EventInstantsUnmeasured {
			return s.Total
		}
	}
	return 0
}

// mintedNear reports whether at is the wall clock between before and after
// less ahead, the fleet clock's offset, plus within, its error: Started's
// latest edge of a measured reading.
func mintedNear(at, before, after time.Time, ahead, within time.Duration) bool {
	return !at.Before(before.Add(-ahead+within)) && !at.After(after.Add(-ahead+within))
}

// THE MINT STAMPS THE FLEET'S LATEST EDGE AND COUNTS EXACTLY WHAT IT STAMPED
// ON THIS NODE'S OWN CLOCK: before the first measure, and past the 10 s cap
// every window ADR-0203 lists is held to, an instant is the wall clock and
// counted; on a measure within it, the corrected latest edge and not counted.
//
// Mutation: report every instant measured, or never count, and the counter
// misses the unmeasured ones; mint on the wall clock, and the measured stamp
// is an hour out.
func TestTheEventMintCountsTheInstantsItStampsOnItsOwnClock(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatalf("metrics.New: %v", err)
	}
	c := newFleetClock()
	mint := newEventMint(c, rec)

	before := time.Now().UTC()
	first, second := mint(), mint()
	after := time.Now().UTC()
	if got := unmeasuredInstants(rec); got != 2 {
		t.Errorf("two instants minted before any measure counted %d, want 2", got)
	}
	for _, at := range []time.Time{first.Shown(), second.Shown()} {
		if !mintedNear(at, before, after, 0, 0) {
			t.Errorf("an unmeasured instant is %v, want the wall clock in [%v, %v]", at, before, after)
		}
	}

	const ahead, within = time.Hour, time.Second
	c.reading.Store(&clockReading{fleet: &fleetMeasure{offset: ahead, within: within}})
	before = time.Now().UTC()
	measured := mint().Shown()
	after = time.Now().UTC()
	if got := unmeasuredInstants(rec); got != 2 {
		t.Errorf("an instant minted on a measure counted as unmeasured: %d, want 2", got)
	}
	if !mintedNear(measured, before, after, ahead, within) {
		t.Errorf("a measured instant is %v, want the wall clock less %v plus %v, in [%v, %v]",
			measured, ahead, within, before, after)
	}

	c.reading.Store(&clockReading{fleet: &fleetMeasure{offset: ahead, within: 11 * time.Second}})
	before = time.Now().UTC()
	past := mint().Shown()
	after = time.Now().UTC()
	if got := unmeasuredInstants(rec); got != 3 {
		t.Errorf("an instant minted on a measure past the cap counted %d, want 3", got)
	}
	if !mintedNear(past, before, after, 0, 0) {
		t.Errorf("an instant past the cap is %v, want the wall clock in [%v, %v]", past, before, after)
	}
}

// EVERY EVENT INSTANT A NODE MAKES COMES FROM ITS ONE MINT: the queue New
// opens stamps a publish that names no instant from it, a held park notice
// seals on it, and so does a coalesced record whose calls or reads name none.
// An hour's measured offset tells the mint's instant from the wall clock's.
//
// Mutation: open the backends without the mint, or build the park notices or
// either ledger without it, and that instant is the wall clock's.
func TestEveryEventInstantANodeMakesComesFromItsMint(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	e, err := New(t.Context(), Options{Bootstrap: &b})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	const ahead, within = time.Hour, time.Second
	e.fleetTime.reading.Store(&clockReading{fleet: &fleetMeasure{offset: ahead, within: within}})

	// Only the case's own kinds, so a publish of the node's never fills the
	// channel and holds its listener.
	watched := map[string]bool{types.SeatProviderReleased{}.EventType(): true,
		types.CodeFetched{}.EventType(): true, types.AuxiliarySpend{}.EventType(): true}
	stamped := make(chan *events.Event, 8)
	e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		if ev != nil && watched[ev.Type] {
			select {
			case stamped <- ev:
			default:
			}
		}
	})
	instantOf := func(kind string) time.Time {
		t.Helper()
		for {
			select {
			case ev := <-stamped:
				if ev.Type == kind {
					return ev.Timestamp
				}
			case <-t.Context().Done():
				t.Fatalf("no %s was published", kind)
			}
		}
	}

	before := time.Now().UTC()
	ev := events.New(types.SeatProviderReleased{AgentHandle: "pm", Reason: "its models answered"},
		events.TraceContext{})
	if err := e.backends.Queue.Publish(t.Context(), "crewlet.events."+ev.Type, ev); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	queued := instantOf(ev.Type)
	held := e.parkNotices.seal(releasedNotice("pm", "its models answered")).Timestamp
	e.codeReads.Add(readaudit.Read{Fetched: types.CodeFetched{RepoID: "r-1", RepoName: "nimbus",
		PrincipalKind: types.CodeReaderAgent, Principal: "pm", Kind: "clone"}, Day: "2026-12-13"})
	e.codeReads.Flush(t.Context())
	read := instantOf(types.CodeFetched{}.EventType())
	e.auxSpend.Add(auxspend.Call{Seat: auxspend.Seat{Role: "pm"}, Day: "2026-12-13", Model: "m",
		Spent: auxspend.Spent{Calls: 1, Input: 1}})
	e.auxSpend.Flush(t.Context())
	spent := instantOf(types.AuxiliarySpend{}.EventType())
	after := time.Now().UTC()

	for name, at := range map[string]time.Time{
		"a publish naming no instant": queued, "a held park notice": held,
		"a code read naming none": read, "an auxiliary call naming no end": spent,
	} {
		if !mintedNear(at, before, after, ahead, within) {
			t.Errorf("%s was stamped %v, want the mint's: the wall clock less %v plus %v, in [%v, %v]",
				name, at, ahead, within, before, after)
		}
	}
}
