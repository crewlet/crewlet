package engine

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// countedFloors is a coordination store that counts the reads of one log's trim row.
type countedFloors struct {
	wrappedFleet
	of    string
	reads atomic.Int64
}

func (f *countedFloors) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if domain == f.of {
		f.reads.Add(1)
	}
	return f.wrappedFleet.Floor(ctx, domain)
}

// usageFleet is two nodes on one broker, no retention loop running.
type usageFleet struct {
	a, b     *Engine
	onA, onB *runningLog
	floors   *countedFloors // B's
	turns    int
}

func bootUsageFleet(t *testing.T) *usageFleet {
	t.Helper()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	days := usage.Domain{}.Name()
	f := &usageFleet{floors: &countedFloors{of: days}}
	keys := testBootstrap(t).Secrets // One fleet's, or neither reads the other's records.
	boot := func(id string) (*Engine, *runningLog) {
		b := testBootstrap(t)
		b.Node.ID, b.Secrets = id, keys
		b.Store.Path = filepath.Join(t.TempDir(), id, "crewlet.db")
		b.Stream.Type, b.Stream.URL, b.Stream.Token = config.StreamNATS, srv.URL(), externaltest.Token
		b.Coordination.Type = config.CoordinationEmbeddedKV
		SeedStore(t, &b)
		e, _ := bootNodeWith(t, &b, cfg, func(back *Backends) {
			if id == "node-b" {
				f.floors.wrappedFleet, back.Fleet = back.Fleet, f.floors
			}
		})
		waitUntil(t, 60*time.Second, id+" to admit seats", hydrated(t, e))
		quietRetention(t, e)
		return e, e.core.Load().log.Domain(days)
	}
	f.a, f.onA = boot("node-a")
	f.b, f.onB = boot("node-b")
	return f
}

// publish puts A's days so many days back on the log, each replacing the one before it.
func (f *usageFleet) publish(t *testing.T, back ...int) {
	t.Helper()
	for _, i := range back {
		f.turns++
		publishTurns(t, f.onA, "node-a", time.Now().UTC().AddDate(0, 0, -i).Format(time.DateOnly), f.turns)
	}
	waitApplied(t, f.onA)
}

// trimSays has domain's trim row say that every record below removed went from the log
// created at created.
func trimSays(t *testing.T, fleet coord.Fleet, domain string, created time.Time, removed uint64) {
	t.Helper()
	was, _, err := fleet.Floor(t.Context(), domain)
	if err != nil {
		t.Fatalf("read the %s floor: %v", domain, err)
	}
	was.Domain, was.Generation = domain, max(was.Generation, 1)
	was.Removed, was.RemovedFrom, was.At = removed, created.UTC(), time.Now().UTC()
	if err := coordtest.SetFloor(t.Context(), fleet, was); err != nil {
		t.Fatalf("publish the %s floor: %v", domain, err)
	}
}

// stagesShort has B apply A's first days and stop applying, its heartbeat finding nothing,
// while meanwhile leaves the log starting past B's next record. It answers what B's
// heartbeat asks a snapshot with.
func (f *usageFleet) stagesShort(t *testing.T, meanwhile func()) func(context.Context) error {
	t.Helper()
	rejoin := f.staysBehind(t, meanwhile)
	stands := f.onB.runner.Committed().Seq
	first, _, err := f.onA.log.Bounds(t.Context())
	if err != nil || statelog.Replayable(stands, first) {
		t.Fatalf("the premise: the log starts at %d (%v), want it past B's next record after %d", first, err, stands)
	}
	return rejoin
}

// staysBehind is [usageFleet.stagesShort] wherever meanwhile leaves the log.
func (f *usageFleet) staysBehind(t *testing.T, meanwhile func()) func(context.Context) error {
	t.Helper()
	f.publish(t, 9, 8, 7)
	waitApplied(t, f.onB)
	s := f.b.core.Load().log
	s.rejoinMu.Lock()
	rejoin := s.rejoin
	s.rejoin = nil
	s.rejoinMu.Unlock()
	s.haltApplier(f.onB.domain.Name())
	meanwhile()
	return rejoin
}

// A NODE BACK AFTER ITS EVICTION HOLDS EVERY USAGE DAY, ITS LOOP LOOKING FIRST.
//
// The usage log's loop meets the gap a trim left before any heartbeat does. Reading on,
// it moved the checkpoint past the days between, and no heartbeat, join or other log
// found that again. So the loop is let look first here, and only then the heartbeat.
//
// Mutation: apply past the gap ([statelog.Runner] holds no run).
func TestANodeBackAfterItsEvictionHoldsEveryUsageDay(t *testing.T) {
	t.Parallel()
	f := bootUsageFleet(t)
	a, b, onA, onB, days := f.a, f.b, f.onA, f.onB, f.onB.domain.Name()
	sb := b.core.Load().log
	rejoin := f.stagesShort(t, func() {
		f.publish(t, 6, 5, 4, 3)
		trimWithout(t, a, onA, "node-b")
		f.publish(t, 1, 0)
	})
	stands := onB.runner.Committed().Seq

	// THE LOOP LOOKS, twice: a heartbeat reads the row too, but not without end.
	before := f.floors.reads.Load()
	sb.resumeApplier(t.Context(), days)
	waitUntil(t, 30*time.Second, "B's loop to meet the gap", func() bool {
		return f.floors.reads.Load() > before+3 || onB.runner.Committed().Seq != stands
	})
	if at := onB.runner.Committed().Seq; at != stands {
		t.Fatalf("B's rows went from %d to %d, past the days the trim removed, and hold %d of 9", stands, at, usageDays(t, b, "node-a"))
	}

	// THE HEARTBEAT FINDS THE SAME, and a peer's snapshot brings them.
	sb.rejoinMu.Lock()
	sb.rejoin = rejoin
	sb.rejoinMu.Unlock()
	waitUntil(t, 90*time.Second, "B to adopt a snapshot and follow the log", func() bool {
		sb.publishPositions(t.Context())
		_, last, err := onB.log.Bounds(t.Context())
		return err == nil && sb.estateOpen() && onB.runner.Committed().Seq >= last && joinIsOver(sb)
	})
	if got := usageDays(t, b, "node-a"); got != 9 {
		t.Errorf("B holds %d of A's 9 days", got)
	}
}

// A NODE MOMENTS BEHIND ASKS FOR NO SNAPSHOT WHERE NOTHING WAS LOST. A young company
// counts turns on one day, so every record a node has still to read may be replaced by the
// time it looks: the log starts past its next one, and holds the newer ones. It reads on.
// Once a trim does remove records there, the same node asks.
//
// THE TRIM'S ROW IS THERE, and says that none was removed. Without one the node can't tell, and
// asks ([TestANodeAloneBehindALogNoRowSpeaksForGoesOn]).
//
// Mutation: judge the usage log by where it starts, at the heartbeat, the join or a read.
func TestANodeMomentsBehindReadsPastReplacedUsage(t *testing.T) {
	t.Parallel()
	f := bootUsageFleet(t)
	s, days, back := f.b.core.Load().log, f.onB.domain.Name(), f.b.backends.Fleet
	says := func(removed uint64) { trimSays(t, back, days, f.onB.runner.StreamCreatedAt(), removed) }
	says(0) // Before the log is short, or a beat of B's own that comes in between asks, as it should.
	f.stagesShort(t, func() {
		f.publish(t, 9, 8, 7)
		f.publish(t, 9, 8, 7)
	})
	stats, err := f.onB.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the usage log: %v", err)
	}
	asked := make(chan struct{}, 8)
	s.rejoinMu.Lock()
	s.rejoinAfter = time.Time{}
	s.rejoin = func(context.Context) error { asked <- struct{}{}; return nil }
	s.rejoinMu.Unlock()
	t.Cleanup(func() { quietHeartbeat(s) })
	beat := func() bool {
		s.publishPositions(t.Context())
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return s.rejoining || len(asked) > 0
	}
	judge := func() (statelog.FloorState, joinNeed) {
		health, err := s.health(t.Context(), f.onB, s.readFloors(t.Context()))
		if err != nil {
			t.Fatalf("read B's health: %v", err)
		}
		need, err := s.replayable(t.Context(), s.openLogs())
		if err != nil {
			t.Fatalf("tell what B needs: %v", err)
		}
		return health.Floor.State, need
	}

	// A PEER'S COPY FROM B'S OWN PLACE is weighed the same.
	stance := f.onB.runner.Stance()
	copied := func() logWeighed {
		return weighOnLog(t.Context(), usage.Domain{}, f.onB.log, statelog.DomainPosition{Stream: f.onB.spec.Name,
			Generation: stance.At.Generation, Seq: stance.At.Seq, StreamCreatedAt: stats.CreatedAt,
			CheckpointStoredAt: stance.StoredAt, NewestStoredAt: stance.StoredAt},
			func() publishedFloors { return s.readFloors(t.Context()) }, s.removedOf(usage.Domain{}))
	}

	if got := copied(); got.refused != nil || got.unread != nil {
		t.Errorf("a copy from B's place is refused (%v, %v) over records only replaced", got.refused, got.unread)
	}
	floor, need := judge()
	if floor == statelog.FloorBelow || len(need.behind) != 0 || need.want.Need[f.onB.spec.Name]+need.want.Need[days] >= stats.FirstSeq-1 {
		t.Errorf("B reads as %v, behind on %v, and needs a snapshot at %v, over records only replaced", floor, need.behind, need.want.Need)
	}
	if beat() {
		t.Error("B asked for a snapshot over records only replaced")
	}

	says(stats.FirstSeq)
	if got := copied(); got.refused == nil {
		t.Errorf("a copy from B's place is taken (%v) once a trim removed the next records", got.unread)
	}
	if floor, need = judge(); floor != statelog.FloorBelow || len(need.behind) != 1 || need.behind[0] != days {
		t.Errorf("B reads as %v and is behind on %v once a trim removed them, want below the floor and %s", floor, need.behind, days)
	}
	waitUntil(t, 20*time.Second, "B to ask for a snapshot once records are gone", beat)
	quietHeartbeat(s)

	says(0)
	s.resumeApplier(t.Context(), days)
	waitApplied(t, f.onB)
	if got := usageDays(t, f.b, "node-a"); got != 3 {
		t.Errorf("B holds %d of A's 3 days", got)
	}
}
