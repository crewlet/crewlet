package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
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

// A MEASURED INSTANT NEVER STEPS BACK: a later measure that puts the fleet's
// latest edge earlier, by a shrunk within or a larger offset, mints the
// instant already minted, and the mint follows its edge again once the clock
// passes it, since the queue orders a seat's events by these instants. An
// unmeasured instant, a clock up to an hour fast, neither raises nor reads the
// floor: it carries no fleet order (ADR-0203).
//
// Mutation: return the edge unheld, and each case mints an earlier instant;
// hold every instant at the first, and the clock passing it is not followed;
// let an unmeasured instant raise the floor, and the next measured one is
// pinned an hour ahead of the fleet.
func TestTheEventMintNeverStepsBackAcrossMeasures(t *testing.T) {
	t.Parallel()
	const ahead = time.Hour
	for _, tc := range []struct {
		name  string
		later fleetMeasure
	}{
		{"a shrinking within", fleetMeasure{offset: ahead, within: time.Second}},
		{"a stepped-back offset", fleetMeasure{offset: ahead + 3*time.Second, within: 5 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newFleetClock()
			wall := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
			mint := newEventMint(c, nil, func() time.Time { return wall })
			c.reading.Store(&clockReading{fleet: &fleetMeasure{offset: ahead, within: 5 * time.Second}})
			first := mint().Shown()

			later := tc.later
			c.reading.Store(&clockReading{fleet: &later})
			edge := wall.Add(-later.offset + later.within)
			if !edge.Before(first) { //fixedwait:stated instants the case's fixed wall clock set
				t.Fatalf("the later measure's edge %v is not before the first instant %v: "+
					"the case stages no step back", edge, first)
			}
			if held := mint().Shown(); !held.Equal(first) {
				t.Errorf("a later measure minted %v, before the instant already minted, %v", held, first)
			}

			wall = wall.Add(10 * time.Second)
			want := wall.Add(-later.offset + later.within)
			if !want.After(first) { //fixedwait:stated instants the case's fixed wall clock set
				t.Fatalf("the advanced edge %v does not pass %v: the case stages no catch-up", want, first)
			}
			if got := mint().Shown(); !got.Equal(want) {
				t.Errorf("once the clock passed the held instant the mint stamped %v, want its edge %v",
					got, want)
			}
		})
	}

	t.Run("a high unmeasured instant does not raise the floor", func(t *testing.T) {
		t.Parallel()
		const within = time.Second
		c := newFleetClock()
		wall := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
		mint := newEventMint(c, nil, func() time.Time { return wall })
		if at := mint().Shown(); !at.Equal(wall) {
			t.Fatalf("before any measure the mint stamped %v, want the node's own clock %v", at, wall)
		}
		measure := &clockReading{fleet: &fleetMeasure{offset: ahead, within: within}}
		c.reading.Store(measure)
		if got, want := mint().Shown(), wall.Add(-ahead+within); !got.Equal(want) {
			t.Errorf("the first measured instant after the boot is %v, want the fleet's edge %v", got, want)
		}

		wall = wall.Add(time.Second)
		c.reading.Store(&clockReading{fleet: &fleetMeasure{offset: ahead, within: 11 * time.Second}})
		if at := mint().Shown(); !at.Equal(wall) {
			t.Fatalf("past the cap the mint stamped %v, want the node's own clock %v", at, wall)
		}
		c.reading.Store(measure)
		if got, want := mint().Shown(), wall.Add(-ahead+within); !got.Equal(want) {
			t.Errorf("the measured instant after a lapse past the cap is %v, want the fleet's edge %v",
				got, want)
		}
	})
}

// EVERY EVENT INSTANT A NODE MAKES COMES FROM ITS ONE MINT: the queue New
// opens stamps a publish that names no instant from it, a held park notice
// seals on it, and so does a coalesced record whose calls or reads name none.
// A measured offset of a century tells the mint's instant from the wall
// clock's by its year alone, with no reading of the machine's clock to
// compare it to.
//
// Mutation: open the backends without the mint, or build the park notices or
// either ledger without it, and that instant is this century's.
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
	const century, minted = 100 * 365 * 24 * time.Hour, 1950
	e.fleetTime.reading.Store(&clockReading{fleet: &fleetMeasure{offset: century, within: time.Second}})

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
	spend := auxspend.Spent{Calls: 1, Input: 1}
	e.auxSpend.Add(auxspend.Call{Seat: auxspend.Seat{Role: "pm"}, Model: "m", Spent: spend,
		Days: []auxspend.DaySpent{{Day: "2026-12-13", Spent: spend}}})
	e.auxSpend.Flush(t.Context())
	spent := instantOf(types.AuxiliarySpend{}.EventType())

	for name, at := range map[string]time.Time{
		"a publish naming no instant": queued, "a held park notice": held,
		"a code read naming none": read, "an auxiliary call naming no end": spent,
	} {
		if at.Year() >= minted {
			t.Errorf("%s was stamped %v, want the mint's, a century behind the wall clock (before %d)",
				name, at, minted)
		}
	}
}

// A LEASE'S NUMBER IS THE FLEET'S TIME as this node's heartbeat measured it, on a clock that is off too: in the store,
// and for the leases a single node keeps in its process. The fleet is a century ahead here, which tells its instant from
// this node's and from the broker's.
//
// Mutation: leave the leases' clock unmeasured, in New or in one of the two.
func TestALeasesNumberIsTheFleetsTimeOnceItIsMeasured(t *testing.T) {
	t.Parallel()
	for _, kind := range []config.CoordinationType{config.CoordinationLocal, config.CoordinationEmbeddedKV} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
			b.Coordination.Type = kind
			e, err := New(t.Context(), Options{Bootstrap: &b})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			t.Cleanup(func() { e.Stop(context.Background()) })
			yearOf := func(owner string) int {
				t.Helper()
				lease, refused, err := e.backends.Coord.TryAcquire(t.Context(), coord.WorkerResource("counted"),
					coord.AcquireOptions{Owner: owner, TTL: time.Minute})
				if err != nil || lease == nil {
					t.Fatalf("TryAcquire = %v, %q, %v", lease, refused, err)
				}
				if ok, err := e.backends.Coord.Release(t.Context(), coord.WorkerResource("counted"), owner, lease.Epoch); err != nil || !ok {
					t.Fatalf("Release = %v, %v", ok, err)
				}
				return time.UnixMilli(lease.Epoch).UTC().Year()
			}
			if year := yearOf("one"); year >= 2100 || year < 2026 {
				t.Errorf("before anything was measured the number is of %d, want the broker's own year", year)
			}
			e.fleetTime.reading.Store(&clockReading{fleet: &fleetMeasure{offset: -100 * 365 * 24 * time.Hour, within: time.Second}})
			if year := yearOf("two"); year < 2100 {
				t.Errorf("once the fleet's time was measured the number is of %d, want the fleet's century", year)
			}
		})
	}
}
