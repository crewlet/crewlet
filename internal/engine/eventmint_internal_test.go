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
	wall := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	mint := newEventMint(c, rec, func() time.Time { return wall })

	first, second := mint(), mint()
	if got := unmeasuredInstants(rec); got != 2 {
		t.Errorf("two instants minted before any measure counted %d, want 2", got)
	}
	for _, at := range []time.Time{first.Shown(), second.Shown()} {
		if !at.Equal(wall) {
			t.Errorf("an unmeasured instant is %v, want the wall clock's %v", at, wall)
		}
	}

	const ahead, within = time.Hour, time.Second
	c.reading.Store(&clockReading{fleet: &fleetMeasure{offset: ahead, within: within}})
	measured := mint().Shown()
	if got := unmeasuredInstants(rec); got != 2 {
		t.Errorf("an instant minted on a measure counted as unmeasured: %d, want 2", got)
	}
	if want := wall.Add(-ahead + within); !measured.Equal(want) {
		t.Errorf("a measured instant is %v, want the wall clock less %v plus %v, %v",
			measured, ahead, within, want)
	}

	c.reading.Store(&clockReading{fleet: &fleetMeasure{offset: ahead, within: 11 * time.Second}})
	past := mint().Shown()
	if got := unmeasuredInstants(rec); got != 3 {
		t.Errorf("an instant minted on a measure past the cap counted %d, want 3", got)
	}
	if !past.Equal(wall) {
		t.Errorf("an instant past the cap is %v, want the wall clock's %v", past, wall)
	}
}

// EVERY EVENT INSTANT A NODE MAKES COMES FROM ITS ONE MINT: the queue New
// opens stamps a publish that names no instant from it, a held park notice
// seals on it, and so does a coalesced record whose calls or reads name none.
// With no measure yet, each such instant is one the mint counts, which an
// instant off the wall clock is not.
//
// Mutation: open the backends without the mint, or build the park notices or
// either ledger without it, and that instant goes uncounted.
func TestEveryEventInstantANodeMakesComesFromItsMint(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	rec, err := metrics.New()
	if err != nil {
		t.Fatalf("metrics.New: %v", err)
	}
	e, err := New(t.Context(), Options{Bootstrap: &b, Metrics: rec})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })

	// Each step stamps one instant naming none; anything else the node mints
	// meanwhile only adds, so a step's own count is at least one.
	steps := []struct {
		name string
		run  func()
	}{
		{"a publish naming no instant", func() {
			ev := events.New(types.SeatProviderReleased{AgentHandle: "pm", Reason: "its models answered"},
				events.TraceContext{})
			if err := e.backends.Queue.Publish(t.Context(), "crewlet.events."+ev.Type, ev); err != nil {
				t.Fatalf("Publish: %v", err)
			}
		}},
		{"a held park notice", func() { e.parkNotices.seal(releasedNotice("pm", "its models answered")) }},
		{"a code read naming none", func() {
			e.codeReads.Add(readaudit.Read{Fetched: types.CodeFetched{RepoID: "r-1", RepoName: "nimbus",
				PrincipalKind: types.CodeReaderAgent, Principal: "pm", Kind: "clone"}, Day: "2026-12-13"})
			e.codeReads.Flush(t.Context())
		}},
		{"an auxiliary call naming no end", func() {
			e.auxSpend.Add(auxspend.Call{Seat: auxspend.Seat{Role: "pm"}, Day: "2026-12-13", Model: "m",
				Spent: auxspend.Spent{Calls: 1, Input: 1}})
			e.auxSpend.Flush(t.Context())
		}},
	}
	for _, step := range steps {
		was := unmeasuredInstants(rec)
		step.run()
		if got := unmeasuredInstants(rec); got == was {
			t.Errorf("%s was stamped off another clock than the node's mint: it counted nothing", step.name)
		}
	}
}
