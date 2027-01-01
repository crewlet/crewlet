package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// rebuiltUsage is two nodes over one broker whose usage log was deleted and built
// again while B was down: B's rows hold days of the deleted one, and A re-anchored and
// wrote its own days on the new one.
type rebuiltUsage struct {
	a, b config.Bootstrap
	cfg  *config.Company

	// place is where B's rows stand on the deleted log, a number the new one has too.
	place uint64

	// offered puts A's snapshot on offer to a node that boots.
	offered func(*Backends)
}

const (
	daysOfB = 6
	daysOfA = 5
)

// rebuiltRow is which trim's row the fleet has once its usage log was built again.
type rebuiltRow string

const (
	// rowOfTheDeleted is the one a trim wrote of the log since deleted, which any fleet has whose trim ran once.
	rowOfTheDeleted rebuiltRow = "the deleted log's row"
	// rowOfTheNext is what the first tick over the new log makes of that.
	rowOfTheNext rebuiltRow = "the next tick's row"
	// noRowLeft is none. B then holds one day more, written once A had stopped for good on the deleted log.
	noRowLeft rebuiltRow = "no row"
)

// usageDays counts the days of node that e's rows hold.
func usageDays(t *testing.T, e *Engine, node string) int {
	t.Helper()
	return countRows(t, e, `SELECT COUNT(DISTINCT day) FROM usage_turns WHERE node = ?`, node)
}

// stageRebuiltUsage stages it. Where trimmed is set B is evicted on every log
// meanwhile, the trim removes A's first days, and B is readmitted; else every record
// of A's is published twice, so the log starts as far in and lacks nothing.
func stageRebuiltUsage(t *testing.T, trimmed bool, left rebuiltRow) rebuiltUsage {
	t.Helper()
	base := brokertest.TempDir(t)
	d := rebuiltUsage{a: testBootstrap(t)}
	d.a.Node.ID = "node-a"
	d.a.Store.Path = filepath.Join(base, "a", "crewlet.db")
	brokertest.StoreIn(&d.a.Stream, filepath.Join(base, "stream"))
	SeedStore(t, &d.a)
	var err error
	if d.cfg, err = config.ParseCompany([]byte(nativeCleanupCompany)); err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	days := usage.Domain{}.Name()
	dayBack := func(i int) string { return time.Now().UTC().AddDate(0, 0, -i).Format(time.DateOnly) }
	stop := func(e *Engine, back *Backends) {
		e.Stop(context.Background())
		back.Close(context.Background())
	}

	// ONE STORE FOR BOTH, copied once the node has started.
	e, back := bootNode(t, &d.a, d.cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats", hydrated(t, e))
	stop(e, back)
	d.b = d.a
	d.b.Node.ID = "node-b"
	d.b.Store.Path = filepath.Join(base, "b", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(d.b.Store.Path), os.DirFS(filepath.Dir(d.a.Store.Path))); err != nil {
		t.Fatalf("copy node A's store as node B's: %v", err)
	}

	// B WRITES ITS DAYS on the first log, and stops.
	e, back = bootNode(t, &d.b, d.cfg)
	running := e.core.Load().log.Domain(days)
	for i := range daysOfB {
		publishTurns(t, running, d.b.Node.ID, dayBack(i), 1+i)
	}
	waitApplied(t, running)
	d.place = running.runner.Committed().Seq
	e.core.Load().log.publishPositions(t.Context())
	stop(e, back)

	// THE LOG IS DELETED, and A builds it again at its next boot.
	e, back = bootNode(t, &d.a, d.cfg)
	waitApplied(t, e.core.Load().log.Domain(days))
	if left == noRowLeft {
		stop(e, back)
		e, back = bootNode(t, &d.b, d.cfg)
		running = e.core.Load().log.Domain(days)
		publishTurns(t, running, d.b.Node.ID, dayBack(daysOfB), 1+daysOfB)
		waitApplied(t, running)
		d.place = running.runner.Committed().Seq
		e.core.Load().log.publishPositions(t.Context())
	}
	quietRetention(t, e)
	if err := ticksOne(t, trimsAs(e, "node-t"), e.core.Load().log.Domain(days)); err != nil {
		t.Fatalf("the trim's tick over the log that is deleted next: %v", err)
	}
	deleted, found, err := back.Fleet.Floor(t.Context(), days)
	if err != nil || !found || deleted.Removed != 0 || deleted.RemovedFrom.IsZero() {
		t.Fatalf("the premise: the first log's row is %+v (found %v, %v), want one that names its log and no removal", deleted, found, err)
	}
	js := jetStreamOn(t, back)
	e.Stop(context.Background())
	if err := js.DeleteStream(t.Context(), running.spec.Name); err != nil {
		t.Fatalf("delete the usage log: %v", err)
	}
	back.Close(context.Background())
	e, back = bootNode(t, &d.a, d.cfg)
	quietRetention(t, e)
	s := e.core.Load().log
	quietHeartbeat(s)
	running = s.Domain(days)
	waitUntil(t, 20*time.Second, "A to find its usage log rebuilt", func() bool {
		s.publishPositions(t.Context())
		return errors.Is(running.runner.StreamIdentity(), statelog.ErrStreamRecreated)
	})
	// NOBODY IS BEHIND WHERE EVERY NODE'S LOG WAS REBUILT, or no node would be left to
	// adopt from: one re-anchors, and the log goes on from its rows.
	if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || len(need.behind) != 0 {
		t.Fatalf("A needs a snapshot of %v (%v) of a log nobody has re-anchored", need.behind, err)
	}
	if did := reanchorWhatItIsAheadOn(t, e); !slices.Equal(did, []string{days}) {
		t.Fatalf("A re-anchored %v, want its usage days alone: any other log makes B adopt", did)
	}
	for i := range daysOfA - 1 {
		publishTurns(t, running, d.a.Node.ID, dayBack(i), 11+i)
	}
	waitApplied(t, running)
	if trimmed {
		trimWithout(t, e, running, d.b.Node.ID)
	} else {
		for i := range daysOfA - 1 {
			publishTurns(t, running, d.a.Node.ID, dayBack(i), 21+i)
		}
	}
	publishTurns(t, running, d.a.Node.ID, dayBack(daysOfA-1), 31)
	waitApplied(t, running)
	switch {
	case trimmed:
	case left == rowOfTheNext:
		if err := ticksOne(t, trimsAs(e, "node-t"), running); err != nil {
			t.Fatalf("the trim's tick over the log built again: %v", err)
		}
	default:
		if err := coordtest.SetFloor(t.Context(), back.Fleet, deleted); err != nil {
			t.Fatalf("leave the deleted log's row: %v", err)
		}
	}

	stats, err := running.log.Stats(t.Context())
	if err != nil || stats.FirstSeq <= 1 || !statelog.Replayable(d.place, stats.FirstSeq) {
		t.Fatalf("the premise: the log holds %d..%d (%v), want it to start past 1 and B's old place at %d to "+
			"read as one on it", stats.FirstSeq, stats.LastSeq, err, d.place)
	}
	gone, err := s.readFloors(t.Context()).removed(days, stats.CreatedAt, stats.LastSeq)
	if err != nil || (gone.Below > 1) != trimmed || gone.NewestAt.IsZero() == trimmed {
		t.Fatalf("the trim says it removed %+v (%v), want any: %v", gone, err, trimmed)
	}
	// NOR IS THE NODE THAT RE-ANCHORED once a trim has removed records: its rows are on
	// the live log, so the fleet keeps one to adopt from.
	if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || len(need.behind) != 0 {
		t.Fatalf("A needs a snapshot of %v (%v), whose rows hold all the log was given", need.behind, err)
	}
	d.offered = snapshotOf(t, e, d.a.Node.ID)
	if left == noRowLeft {
		if held := usageDays(t, e, d.b.Node.ID); held != daysOfB {
			t.Fatalf("the premise: A's snapshot holds %d of B's days, want all %d but the last", held, daysOfB)
		}
		removesRow(t, back, days)
	}
	stop(e, back)
	return d
}

// trimWithout evicts node on every log, trims running's past the window that fences
// it, and readmits the node.
func trimWithout(t *testing.T, e *Engine, running *runningLog, node string) {
	t.Helper()
	if err := trimWithoutOver(t, e, running, node, e.backends.Fleet); err != nil {
		t.Fatalf("the trim's tick: %v", err)
	}
}

// trimWithoutOver is [trimWithout] by a trim that reads and writes fleet, and answers what its tick did.
func trimWithoutOver(t *testing.T, e *Engine, running *runningLog, node string, fleet fleetRegister) error {
	t.Helper()
	s := e.core.Load().log
	applied := func() {
		for _, l := range identityLogs(t, s) {
			waitApplied(t, l)
		}
	}
	s.publishPositions(t.Context())
	point := coord.BackupPoint{Owner: s.nodeID, At: provedAt(time.Now()), Verified: true, Streams: map[string]coord.Position{}}
	for _, l := range s.running() {
		at := l.runner.Committed()
		point.Streams[l.spec.Name] = coord.Position{Stream: l.spec.Name, Generation: at.Generation, Seq: at.Seq}
	}
	if err := e.backends.Fleet.PutBackupPoint(t.Context(), point); err != nil {
		t.Fatalf("record the backup: %v", err)
	}
	if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: node, Force: true,
		OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("evict %s: %+v, %v", node, res, err)
	}
	applied()
	past := time.Now().UTC().Add(statelog.EvictionFenceWindow + time.Hour)
	r := onDutysClock(&retention{fleet: fleet, state: s, db: e.backends.Store, nodeID: s.nodeID,
		estate: func() statelog.ReadEstate { return s.estate().Reader() },
		cfg:    config.TrackerRetention{MinAgeRaw: "1ns"}, logClocks: func(*runningLog) logClock { return logClockAt(past) }})
	shared, err := r.read(t.Context())
	if err != nil {
		t.Fatalf("read the tick's inputs: %v", err)
	}
	trimmed := trimLog(t.Context(), r, running, shared)
	if res, err := e.core.Load().gate.Readmit(t.Context(), GateRequest{Node: node,
		OpID: statelog.NewOpID(time.Now(), "readmit"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("readmit %s: %+v, %v", node, res, err)
	}
	applied()
	return trimmed
}

// A NODE BACK ON A REBUILT USAGE LOG ADOPTS WHERE RECORDS IT NEVER APPLIED ARE GONE.
//
// Its checkpoint counts on the deleted stream: read as a place on the new one, it lacked
// nothing, and its reanchor served without the days a trim had removed. Only a node
// evicted on every log and readmitted can meet that, since any other holds the trim.
//
// Mutation: the tick states no instant of what it removes, which the stage finds.
func TestANodeBackOnARebuiltUsageLogAdoptsWhatATrimRemoved(t *testing.T) {
	t.Parallel()
	d := stageRebuiltUsage(t, true, rowOfTheDeleted)
	days := usage.Domain{}.Name()

	// WITH NO DONOR it is never left waiting: it comes up on its own rows, and a
	// reanchor the operator accepts, told what these rows lack, has it serve. On a copy of the broker, which the case below needs as is.
	alone := d.b
	restoreBroker(t, d.b.Stream.StoreDir, &alone)
	alone.Store.Path = filepath.Join(filepath.Dir(filepath.Dir(d.b.Store.Path)), "alone", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(alone.Store.Path), os.DirFS(filepath.Dir(d.b.Store.Path))); err != nil {
		t.Fatalf("copy node B's store: %v", err)
	}
	fleet := &floorlessFleet{}
	e, back := bootNodeWith(t, &alone, d.cfg, func(b *Backends) { fleet.wrappedFleet = b.Fleet; b.Fleet = fleet })
	s := e.core.Load().log
	quietHeartbeat(s)
	if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || !slices.Equal(need.behind, []string{days}) {
		t.Fatalf("B needs a snapshot for %v (%v), want its usage days", need.behind, err)
	}
	// A ROW THAT CANNOT BE READ says neither that nothing was removed nor that it was.
	fleet.failing.Store(true)
	if need, err := s.replayable(t.Context(), s.openLogs()); err == nil {
		t.Fatalf("with the trim's row unread B needs a snapshot for %v, want an error", need.behind)
	}
	fleet.failing.Store(false)
	reanchorForced(t, e, s.Domain(days))
	reanchorWhatItIsAheadOn(t, e)
	need, err := s.replayable(t.Context(), s.openLogs())
	if err != nil || len(need.behind) != 0 || usageDays(t, e, d.b.Node.ID) != daysOfB {
		t.Fatalf("re-anchored, B needs a snapshot for %v (%v) and holds %d of its own %d days",
			need.behind, err, usageDays(t, e, d.b.Node.ID), daysOfB)
	}
	waitUntil(t, 20*time.Second, "B to admit seats with no donor", hydrated(t, e))
	e.Stop(context.Background())
	back.Close(context.Background())

	e, _ = adoptsAtBoot(t, &d.b, d.cfg, d.offered)
	running := e.core.Load().log.Domain(days)
	if err := running.runner.StreamIdentity(); err != nil {
		t.Fatalf("B's usage days are %v with a snapshot on offer, want them adopted", err)
	}
	if got := usageDays(t, e, d.a.Node.ID); got != daysOfA {
		t.Fatalf("B came back with %d of A's %d days", got, daysOfA)
	}
}

// A NODE BACK ON A REBUILT USAGE LOG KEEPS ITS ROWS WHERE NOTHING WAS LOST. The log
// starts past 1 because its first records were replaced, which a reanchor misses nothing
// of, and the node's own days may be nowhere else. Its heartbeat judges as its boot
// does, and asks for a snapshot once a trim has removed records.
func TestANodeBackOnARebuiltUsageLogKeepsItsRowsWhereNothingWasLost(t *testing.T) {
	t.Parallel()
	d := stageRebuiltUsage(t, false, rowOfTheDeleted)
	days := usage.Domain{}.Name()
	e, back := bootNodeWith(t, &d.b, d.cfg, d.offered)
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	running := s.Domain(days)
	if err := running.runner.StreamIdentity(); usageDays(t, e, d.b.Node.ID) != daysOfB || !errors.Is(err, statelog.ErrStreamRecreated) {
		t.Fatalf("B came back with %d of its own %d days (%v), want its rows kept and the rebuild named",
			usageDays(t, e, d.b.Node.ID), daysOfB, err)
	}

	// ITS FIRST POSITION NAMES THE DELETED LOG, also before its loop has loaded the row.
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the usage log: %v", err)
	}
	s.haltApplier(days)
	fresh, err := s.start(t.Context(), t.Context(), e.backends.Queue.(domainHost), usage.Domain{}, running.log)
	if err != nil {
		t.Fatalf("build the applier again: %v", err)
	}
	if statelog.IdentityOf(fresh.runner.KeyedTo(), stats.CreatedAt, true) != statelog.StreamRecreated {
		t.Errorf("a runner over B's rows says they are on the live log, before it read them")
	}
	fresh.consumer.Close()
	s.resumeApplier(t.Context(), days)

	asked := make(chan struct{}, 1)
	s.rejoinMu.Lock()
	s.rejoinAfter = time.Time{}
	s.rejoin = func(context.Context) error {
		select {
		case asked <- struct{}{}:
		default:
		}
		return nil
	}
	s.rejoinMu.Unlock()
	beat := func() bool {
		s.publishPositions(t.Context())
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return s.rejoining || len(asked) > 0
	}
	if beat() {
		t.Fatal("a node on a rebuilt log that lost nothing asked for a snapshot")
	}
	was, _, err := back.Fleet.Floor(t.Context(), days)
	if err != nil {
		t.Fatalf("read the usage floor: %v", err)
	}
	row := coord.TrimFloor{Domain: days, Generation: max(was.Generation, 1), TrimTo: stats.FirstSeq, Floor: max(was.Floor, stats.FirstSeq),
		Removed: stats.FirstSeq, RemovedFrom: stats.CreatedAt.Add(-time.Hour).UTC(), At: time.Now().UTC(), By: d.a.Node.ID}
	if err := coordtest.SetFloor(t.Context(), back.Fleet, row); err != nil {
		t.Fatalf("publish the deleted log's floor: %v", err)
	}
	if beat() {
		t.Fatal("what a trim removed of the deleted log counted against the live one")
	}
	// NOR DOES A REANCHOR take a trim that has not said for one that removed nothing.
	row.Removed, row.RemovedFrom = 0, time.Time{}
	if err := coordtest.SetFloor(t.Context(), back.Fleet, row); err != nil {
		t.Fatalf("publish a floor that names no stream: %v", err)
	}
	if in, err := e.reanchorInputs(t.Context(), running); err != nil || in.LacksUnread == nil || in.Lacks {
		t.Errorf("under a trim that has not said, a reanchor reads lacking %v, unread %v (%v), want unread alone",
			in.Lacks, in.LacksUnread, err)
	}
	row.Removed, row.RemovedFrom = stats.FirstSeq, stats.CreatedAt.UTC()
	if err := coordtest.SetFloor(t.Context(), back.Fleet, row); err != nil {
		t.Fatalf("publish the floor: %v", err)
	}
	// NOR A NUMBER WITHOUT AN INSTANT for what a trim removed: records that were only replaced raise that one too.
	if in, err := e.reanchorInputs(t.Context(), running); err != nil || !errors.Is(in.LacksUnread, statelog.ErrRemovedUnstated) || in.Lacks {
		t.Errorf("under a number without an instant a reanchor reads lacking %v, unread %v (%v), want that nobody can tell",
			in.Lacks, in.LacksUnread, err)
	}
	waitUntil(t, 20*time.Second, "B to ask for a snapshot once records are gone", beat)
	quietHeartbeat(s)

	// A REANCHOR SAYS WHAT IT WOULD GO ON WITHOUT, and takes the operator's word for it.
	reanchorForced(t, e, running)

	// RE-ANCHORED, it holds both nodes' days.
	reanchorWhatItIsAheadOn(t, e)
	waitApplied(t, running)
	if own, peers := usageDays(t, e, d.b.Node.ID), usageDays(t, e, d.a.Node.ID); own != daysOfB || peers != daysOfA {
		t.Fatalf("re-anchored, B holds %d of its %d days and %d of A's %d", own, daysOfB, peers, daysOfA)
	}
}

// AND A PLAIN REANCHOR ENDS IT, by the deleted log's row as by the one that the next tick makes of it: neither counts what
// the new log's first records were replaced by as removed.
//
// Mutations: take a row of another stream for one that doesn't say; have the next tick count what was replaced.
func TestANodeBackOnARebuiltUsageLogReanchorsWithoutTheFlag(t *testing.T) {
	t.Parallel()
	for _, left := range []rebuiltRow{rowOfTheDeleted, rowOfTheNext} {
		t.Run(string(left), func(t *testing.T) {
			t.Parallel()
			d := stageRebuiltUsage(t, false, left)
			days := usage.Domain{}.Name()
			e, _ := bootNodeWith(t, &d.b, d.cfg, d.offered)
			quietHeartbeat(e.core.Load().log)
			running := e.core.Load().log.Domain(days)
			if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrStreamRecreated) || adoptions(t, e.backends) != 0 {
				t.Fatalf("B came back with %v and took %d snapshot(s), want its own rows and the rebuild named", err, adoptions(t, e.backends))
			}
			if did := reanchorWhatItIsAheadOn(t, e); !slices.Equal(did, []string{days}) {
				t.Fatalf("B re-anchored %v, want its usage days", did)
			}
			waitApplied(t, running)
			if own, peers := usageDays(t, e, d.b.Node.ID), usageDays(t, e, d.a.Node.ID); own != daysOfB || peers != daysOfA {
				t.Errorf("re-anchored, B holds %d of its %d days and %d of A's %d", own, daysOfB, peers, daysOfA)
			}
		})
	}
}

// WITHOUT A ROW A NODE'S OWN SNAPSHOT IS NO HELP on a usage log that came back from an older copy: its rows would ask for a
// peer's again from there on. Where a row says that nothing was removed, it helps. And a log that was built again and lost
// nothing yet asks a reanchor for no force.
//
// Mutations: take the doubt for a read that failed; take the snapshot for a help beside it; ask for force on a log that has
// all its records.
func TestWithoutARowOnlyAWholeUsageLogIsTakenForComplete(t *testing.T) {
	t.Parallel()
	e, js := aRunningNode(t)
	quietRetention(t, e)
	s := e.core.Load().log
	quietHeartbeat(s)
	running := s.Domain(usageName)
	for turns := 1; turns <= 3; turns++ {
		putDay(t, e, "node-gone", turns)
	}
	stats, err := running.log.Stats(t.Context())
	if err != nil || stats.FirstSeq <= 1 {
		t.Fatalf("the premise: the log starts at %d (%v), want its first records replaced", stats.FirstSeq, err)
	}
	// ROWS OF BEFORE THE RESTORE: as far as the log's first record by number, and older than it by the broker's instant.
	older := statelog.DomainPosition{Stream: running.spec.Name, Generation: running.runner.Committed().Generation,
		StreamCreatedAt: stats.CreatedAt, Seq: stats.FirstSeq, NewestStoredAt: stats.CreatedAt}
	asks := func() (string, error) {
		floors, _ := s.readFloors(t.Context()).unsaid()
		return s.asksFrom(t.Context(), running, older, joinNeed{}, floors)
	}
	removesRow(t, e.backends, usageName)
	if why, err := asks(); err != nil || !strings.Contains(why, "lacks too") {
		t.Errorf("without a row the snapshot is asked past with %q (%v), want that it lacks the records too", why, err)
	}
	if err := coordtest.SetFloor(t.Context(), e.backends.Fleet, coord.TrimFloor{Domain: usageName, Floor: stats.FirstSeq,
		RemovedFrom: stats.CreatedAt.UTC(), At: time.Now().UTC(), By: "node-t"}); err != nil {
		t.Fatalf("publish a row that says nothing was removed: %v", err)
	}
	if why, err := asks(); err != nil || why != "" {
		t.Errorf("where nothing was removed the snapshot is asked past with %q (%v), want it to help", why, err)
	}

	rebuildLog(t, js, usage.Domain{}.Stream())
	waitUntil(t, 30*time.Second, "the node to find its usage log rebuilt", func() bool {
		s.publishPositions(t.Context())
		return errors.Is(running.runner.StreamIdentity(), statelog.ErrStreamRecreated)
	})
	removesRow(t, e.backends, usageName)
	if in, err := e.reanchorInputs(t.Context(), running); err != nil || in.LacksUnread != nil || in.Lacks {
		t.Errorf("of a rebuilt log that has all its records a reanchor reads lacking %v, unread %v (%v), want neither",
			in.Lacks, in.LacksUnread, err)
	}
}

// WITH NO ROW NOBODY CAN TELL, so B takes A's snapshot by itself, and loses no day of its own by that: the one that only its
// rows held is kept before the install and back on the log afterwards, where A reads it too.
//
// Mutation: no save before the install.
func TestANodeBackOnARebuiltUsageLogWithoutARowAdoptsAndKeepsItsDays(t *testing.T) {
	t.Parallel()
	d := stageRebuiltUsage(t, false, noRowLeft)
	days := usage.Domain{}.Name()
	e, back := adoptsAtBoot(t, &d.b, d.cfg, d.offered)
	waitUntil(t, 60*time.Second, "B to put its day back", func() bool {
		if p := e.core.Load().log.usagePublisher.Load(); p != nil {
			p.Nudge()
		}
		return len(owedDays(t, e.backends.Store)) == 0
	})
	running := e.core.Load().log.Domain(days)
	waitApplied(t, running)
	if err := running.runner.StreamIdentity(); err != nil {
		t.Errorf("B's usage days are %v after the adoption, want them in service", err)
	}
	if own, peers := usageDays(t, e, d.b.Node.ID), usageDays(t, e, d.a.Node.ID); own != daysOfB+1 || peers != daysOfA {
		t.Errorf("B holds %d of its %d days and %d of A's %d", own, daysOfB+1, peers, daysOfA)
	}
	e.Stop(context.Background())
	back.Close(context.Background())

	e, _ = bootNode(t, &d.a, d.cfg)
	waitApplied(t, e.core.Load().log.Domain(days))
	if held := usageDays(t, e, d.b.Node.ID); held != daysOfB+1 {
		t.Errorf("A holds %d of B's %d days, want the one that only B had, off the log", held, daysOfB+1)
	}
}

// WHICH ROWS LACK WHAT A LOG NO LONGER HOLDS, by what each kind of log can say of it.
func TestWhichRowsLackWhatALogRemoved(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	made := now.Add(-time.Hour)
	for name, tc := range map[string]struct {
		domain  statelog.Domain
		keyed   time.Time
		created time.Time
		at      uint64
		first   uint64
		removed uint64
		unsaid  bool
		want    bool
	}{
		"the live log, the next record there":    {domain: usage.Domain{}, keyed: made, created: made, at: 6, first: 7},
		"the live log, the next record replaced": {domain: usage.Domain{}, keyed: made, created: made, at: 6, first: 8, removed: 7},
		"the live log, the next record removed":  {domain: usage.Domain{}, keyed: made, created: made, at: 6, first: 9, removed: 8, want: true},
		"the live log, nobody says which":        {domain: usage.Domain{}, keyed: made, created: made, at: 6, first: 8, unsaid: true, want: true},
		"the live log, removed below it":         {domain: usage.Domain{}, keyed: made, created: made, at: 6, first: 7, removed: 7},
		"a log that claims identity":             {domain: worklet.Domain{}, keyed: made, created: made, at: 6, first: 8, want: true},
		"a rebuilt log that starts past 1":       {domain: usage.Domain{}, keyed: made.Add(-time.Hour), created: made, at: 6, first: 4},
		"a rebuilt log that starts past the old place": {domain: usage.Domain{}, keyed: made.Add(-time.Hour),
			created: made, at: 6, first: 40},
		"a rebuilt log, nobody says which": {domain: usage.Domain{}, keyed: made.Add(-time.Hour), created: made, at: 6, first: 4,
			unsaid: true, want: true},
		"a rebuilt log the trim removed from": {domain: usage.Domain{}, keyed: made.Add(-time.Hour), created: made, at: 6,
			first: 4, removed: 4, want: true},
		"a rebuilt log older than its records are kept": {domain: usage.Domain{}, keyed: made.Add(-400 * 24 * time.Hour),
			created: now.Add(-usage.History - time.Hour), at: 6, first: 4, want: true},
		"as old, with its first record": {domain: usage.Domain{}, keyed: made.Add(-400 * 24 * time.Hour),
			created: now.Add(-usage.History - time.Hour), at: 6, first: 1},
		"a rebuilt log that claims identity": {domain: worklet.Domain{}, keyed: made.Add(-time.Hour), created: made, at: 6,
			first: 4, removed: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stats := jetstream.LogStats{FirstSeq: tc.first, LastSeq: tc.first + 10, CreatedAt: tc.created}
			cp := statelog.Checkpoint{At: statelog.Position{Seq: tc.at}, KeyedTo: tc.keyed, StoredAt: now.Add(-time.Minute)}
			gone := statelog.Removed{Below: tc.removed, Unstated: tc.unsaid}
			if got := lacksRemoved(tc.domain, rowsOn(cp, stats), stats.FirstSeq, gone, now); got != tc.want {
				t.Errorf("rows at %d of a log from %d, removed below %d: lacking %v, want %v", tc.at, tc.first, tc.removed, got, tc.want)
			}
		})
	}
}

// A LOG WHOSE RECORDS AGED OUT IS JUDGED BY WHERE IT STARTS: rows at its end lack
// nothing however long nobody wrote, rows short of it lack what is gone, and the same
// rows stop asking once they hold a peer's copy. A start raised past a gap, where a
// record was replaced, changes none of the three.
//
// Mutation: ask by the age of what the rows consumed, and a quiet company's nodes take a
// snapshot at every start.
func TestALogWhoseRecordsAgedOutIsJudgedByWhereItStarts(t *testing.T) {
	t.Parallel()
	const last = 20
	domain := usage.Domain{}
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	made := now.Add(-3 * domain.Stream().MaxAge)
	if domain.ClaimsIdentity() || domain.Stream().MaxAge == 0 {
		t.Fatalf("the premise: %s is no log whose records age out for each node alone", domain.Name())
	}
	for name, tc := range map[string]struct {
		at, first uint64
		want      bool
	}{
		"quiet past the limit, at its end":          {at: last, first: last + 1},
		"quiet, one record left of the end":         {at: last, first: last},
		"behind an end whose records are all gone":  {at: 6, first: last + 1, want: true},
		"behind, the oldest left past a gap":        {at: 6, first: 11, want: true},
		"behind, its next record still there":       {at: 6, first: 7},
		"after the copy, every record gone":         {at: last, first: last + 1},
		"after a copy that ends short, past a gap":  {at: 14, first: 11},
		"after a copy that ends right at the start": {at: 10, first: 11},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stats := jetstream.LogStats{FirstSeq: tc.first, LastSeq: last, CreatedAt: made}
			// All these rows consumed is past the limit.
			cp := statelog.Checkpoint{At: statelog.Position{Seq: tc.at}, KeyedTo: made, StoredAt: made.Add(time.Hour)}
			if got := lacksRemoved(domain, rowsOn(cp, stats), stats.FirstSeq, statelog.Removed{}, now); got != tc.want {
				t.Errorf("rows at %d of a log of %d to %d: lacking %v, want %v", tc.at, tc.first, last, got, tc.want)
			}
		})
	}
}

// WHAT A TICK SAYS IT REMOVED is its own purge or an earlier one of the same stream, and
// nothing of a stream since deleted: never a rise of the first record by itself. All that
// is gone where the earlier row doesn't say or isn't there, or a node would read it as nothing. ON A LOG
// THAT CLAIMS AN IDENTITY the instant is of the record right below what it names, and unsaid
// where that is another's: a wrong one stops a healthy node.
//
// Mutations: keep the newer instant there; keep it where the log holds that sequence again, or
// where the tick purges less.
func TestATickNamesWhatWasRemovedOfItsOwnStream(t *testing.T) {
	t.Parallel()
	made := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	then, purged := made.Add(time.Hour), made.Add(2*time.Hour)
	left := func(at time.Time) time.Time { return at.Add(time.Minute) } // of the record beside each
	earlier := coord.TrimFloor{Domain: "usage", Removed: 40, RemovedFrom: made, RemovedAt: then, LeftAt: left(then),
		OpenedSeq: 7, OpenedAt: made}
	later := earlier
	later.RemovedAt = purged.Add(time.Hour)
	unsaid := coord.TrimFloor{Domain: "usage", Floor: 40}
	blocked := statelog.TrimDecision{BlockedBy: statelog.TermApplied}
	for name, tc := range map[string]struct {
		previous coord.TrimFloor
		decision statelog.TrimDecision
		ends     statelog.LogEnds
		created  time.Time
		want     uint64
		// newest is the instant on a log that claims no identity, last on every other.
		newest, last time.Time
	}{
		"it purges":                          {decision: statelog.TrimDecision{To: 30}, ends: statelog.LogEnds{First: 1, Last: 90}, created: made, want: 30, newest: purged, last: purged},
		"no row, of a log already cut":       {decision: statelog.TrimDecision{To: 30}, ends: statelog.LogEnds{First: 30, Last: 90}, created: made, want: 30},
		"no row, and it is blocked":          {decision: blocked, ends: statelog.LogEnds{First: 30, Last: 90}, created: made, want: 30},
		"no row, of a whole log":             {decision: blocked, ends: statelog.LogEnds{First: 1, Last: 90}, created: made},
		"the earlier row doesn't say":        {previous: unsaid, decision: blocked, ends: statelog.LogEnds{First: 30, Last: 90}, created: made, want: 30},
		"nor does it, of a whole log":        {previous: unsaid, decision: blocked, ends: statelog.LogEnds{First: 1, Last: 90}, created: made},
		"it is blocked after an earlier one": {previous: earlier, decision: blocked, ends: statelog.LogEnds{First: 40, Last: 90}, created: made, want: 40, newest: then, last: then},
		"it purges further":                  {previous: earlier, decision: statelog.TrimDecision{To: 60}, ends: statelog.LogEnds{First: 40, Last: 90}, created: made, want: 60, newest: purged, last: purged},
		"it purges nothing as new":           {previous: later, decision: statelog.TrimDecision{To: 60}, ends: statelog.LogEnds{First: 40, Last: 90}, created: made, want: 60, newest: later.RemovedAt, last: purged},
		"it purges less than was named":      {previous: earlier, decision: statelog.TrimDecision{To: 30}, ends: statelog.LogEnds{First: 1, Last: 90}, created: made, want: 40, newest: purged},
		"the log holds that sequence again":  {previous: earlier, decision: blocked, ends: statelog.LogEnds{First: 1, Last: 90}, created: made, want: 40, newest: then},
		"the log was rebuilt since":          {previous: earlier, decision: blocked, ends: statelog.LogEnds{First: 3, Last: 90}, created: made.Add(time.Hour)},
		"the log came back shorter":          {previous: earlier, decision: blocked, ends: statelog.LogEnds{First: 1, Last: 20}, created: made},
		"shorter, and not from its start":    {previous: earlier, decision: blocked, ends: statelog.LogEnds{First: 5, Last: 20}, created: made, want: 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for exact, want := range map[bool]time.Time{false: tc.newest, true: tc.last} {
				edge := trimEdge{removed: purged}
				if exact {
					edge.left, edge.opened = left(purged), statelog.Opener{Seq: 7, StoredAt: made}
				}
				removed, at, from := nextRemoved(tc.previous, tc.previous.Domain != "", exact, tc.decision, tc.ends, tc.created, edge)
				newest := at.removed
				if exact && !want.IsZero() && !at.left.Equal(left(want)) || exact && want.IsZero() && !at.left.IsZero() ||
					exact && (at.opened.Seq == 7) == want.IsZero() {
					t.Errorf("it names a record left at %s, opened by %+v, beside the one removed at %s", at.left, at.opened, newest)
				}
				if removed != tc.want || !newest.Equal(want) || !from.Equal(tc.created) {
					t.Errorf("where one instant is exact (%v) it names records removed below %d, by %s, of the stream created at %s, want %d and %s",
						exact, removed, newest, from, tc.want, want)
				}
			}
		})
	}
}

// A BACKUP JUDGES THE USAGE LOG AS THE NODE RESTORING IT DOES, and every other log by
// where it starts; a row about another stream than the copy's says nothing of either.
//
// NO ROW, OR A DAMAGED ONE, IS NEITHER, and no gap: nobody can tell, and the error says when that ends.
//
// Mutations: take the other stream's row for "nothing was removed"; take no row, or a damaged one, for the log's start.
func TestWhatABackupsCopyOfTheUsageLogLacks(t *testing.T) {
	t.Parallel()
	made := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	now := made.Add(48 * time.Hour)
	at := statelog.FileCursor{Position: statelog.Position{Seq: 6}, StreamCreatedAt: made, StoredAt: made.Add(time.Hour)}
	row := func(removed uint64, from time.Time) *coord.TrimFloor {
		return &coord.TrimFloor{Domain: usage.Domain{}.Name(), Removed: removed, RemovedFrom: from}
	}
	for name, tc := range map[string]struct {
		domain  statelog.Domain
		row     *coord.TrimFloor
		damaged bool
		want    uint64
		untold  bool
	}{
		"another log":             {domain: worklet.Domain{}, row: row(3, made), want: 9},
		"no row":                  {domain: usage.Domain{}, untold: true},
		"a damaged row":           {domain: usage.Domain{}, damaged: true, untold: true},
		"a row that doesn't say":  {domain: usage.Domain{}, row: row(0, time.Time{}), want: 9},
		"removed below it":        {domain: usage.Domain{}, row: row(3, made), want: 3},
		"of a stream made since":  {domain: usage.Domain{}, row: row(3, made.Add(time.Hour)), want: 9},
		"of a stream gone before": {domain: usage.Domain{}, row: row(3, made.Add(-time.Hour)), want: 9},
	} {
		var fleet coord.Fleet = coordmem.NewFleet()
		if tc.row != nil {
			if err := coordtest.SetFloor(t.Context(), fleet, *tc.row); err != nil {
				t.Fatalf("%s: publish the row: %v", name, err)
			}
		}
		if tc.damaged {
			fleet = &oneFloorUnread{fleetRegister: fleet, domain: tc.domain.Name()}
		}
		got, err := goneFromLog(t.Context(), fleet, tc.domain.Stream().Name, at, 9, 20, now)
		if tc.untold {
			if !errors.Is(err, statelog.ErrRemovedUnstated) || !strings.Contains(err.Error(), "on its next run, as its node starts and every 15 minutes") {
				t.Errorf("%s: gone below %d (%v), want that nobody can tell and when that ends", name, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: gone below %d (%v), want %d", name, got, err, tc.want)
		}
	}
}

// THAT NOBODY CAN TELL ENDS WITH THE TRIM'S NEXT RUN, and doesn't come back: the row it writes anew says "all below where the
// log starts now", and a later run keeps that number. So a backup taken after it is accepted over records that were only
// replaced since, though the log starts further on. Did the doubt move with the log's start, a small company, whose few
// subjects are written over and over, would get no backup until a trim removes something.
//
// Mutation: have each run take the number from the log's start again.
func TestABackupOverReplacedUsageIsTakenOnceTheRowIsWrittenAnew(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	e.stopUsage()
	days, at := usage.Domain{}.Name(), time.Now()
	running := s.Domain(days)
	replaces := func(from int) jetstream.LogStats {
		t.Helper()
		for i := range 3 {
			publishTurns(t, running, s.nodeID, at.UTC().AddDate(0, 0, -1).Format(time.DateOnly), from+i)
		}
		waitApplied(t, running)
		stats, err := running.log.Stats(t.Context())
		if err != nil || stats.FirstSeq != stats.LastSeq {
			t.Fatalf("the premise: the log holds %d to %d (%v), want the last record alone", stats.FirstSeq, stats.LastSeq, err)
		}
		return stats
	}
	gone := func(copied uint64, stats jetstream.LogStats) (uint64, error) {
		return goneFromLog(t.Context(), e.backends.Fleet, running.spec.Name, statelog.FileCursor{
			Position: statelog.Position{Stream: running.spec.Name, Generation: 1, Seq: copied}, StreamCreatedAt: stats.CreatedAt, StoredAt: at,
		}, stats.FirstSeq, stats.LastSeq, at)
	}

	before := replaces(1)
	damagesRow(t, e.backends, days, `{"domain":`)
	if below, err := gone(before.FirstSeq-2, before); !errors.Is(err, statelog.ErrRemovedUnstated) {
		t.Fatalf("beside the damaged row a copy behind the log's start lacks what is below %d (%v), want that nobody can tell", below, err)
	}
	r := trimsAs(e, "node-t")
	if err := ticksOne(t, r, running); err != nil {
		t.Fatalf("the trim's tick: %v", err)
	}
	// THE LATER BACKUP: its copy stands where the log ended then, and newer records replaced every one after it.
	after := replaces(4)
	if statelog.Replayable(before.LastSeq, after.FirstSeq) {
		t.Fatalf("the premise: the log starts at %d, want it past the copy at %d", after.FirstSeq, before.LastSeq)
	}
	for _, when := range []string{"after the row was written anew", "after the next tick too"} {
		if below, err := gone(before.LastSeq, after); err != nil || below != before.FirstSeq || !statelog.Replayable(before.LastSeq, below) {
			t.Errorf("%s the copy at %d lacks what is below %d (%v), want %d, where the log started then", when, before.LastSeq, below, err, before.FirstSeq)
		}
		if err := ticksOne(t, r, running); err != nil {
			t.Fatalf("the trim's next tick: %v", err)
		}
	}
}
