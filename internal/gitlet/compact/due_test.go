package compact_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/compact"
)

// dueAt is the instant every Due case is judged at, on the node's clock and the
// code log's alike unless a case sets them apart.
var dueAt = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

// due is compact.Due judged at dueAt on both clocks.
func due(c gitlet.PublicationCandidate, tailSince time.Time) bool {
	return compact.Due(c, tailSince, dueAt, coord.LogAt(dueAt))
}

// candidate is a repository of live packs and objects whose last publication,
// at publishedAt and taking took, covered publishedPacks packs and
// publishedObjects objects, and that was last pushed to at pushedAt.
func candidate(live, publishedPacks, liveObjects, publishedObjects int64, pushedAt, publishedAt time.Time,
	took time.Duration) gitlet.PublicationCandidate {

	return gitlet.PublicationCandidate{ID: "r", Name: "acme", LivePacks: live, PublishedPacks: publishedPacks,
		LiveObjects: liveObjects, PublishedObjects: publishedObjects, LastPushAt: pushedAt,
		PublishedAt: publishedAt, PublishTook: took}
}

// A PUBLICATION IS DUE BY ITS ROW: each row turns one clause of compact.Due's
// rule (the tail holds a pack, is worth a layer, has settled, and the duty
// cycle allows it) against a candidate due by every other.
//
// Mutations: drop the duty cycle's build term, and the long-build row is due;
// read the tail's packs alone, and the share row is not due; count the
// ceiling from the last publication alone, and a burst into a repository idle
// since then is due at its first pack; drop the ceiling, and the repository
// pushed to without a pause is never due; hold a repository never published
// to the worth rule, and its first layer waits for PublishPacks packs.
func TestAPublicationIsDueByItsRow(t *testing.T) {
	t.Parallel()
	settled := dueAt.Add(-time.Hour)
	long := dueAt.Add(-24 * time.Hour)
	never := time.Time{}
	// A million objects in 100 packs: the share (15 625) is under
	// compact.PublishTailObjects, so it is the objects' bound here.
	const live, objects = int64(100), int64(1_000_000)
	share := objects / compact.PublishShare
	for _, c := range []struct {
		name      string
		cand      gitlet.PublicationCandidate
		tailSince time.Time
		due       bool
	}{
		{"every clause holds", candidate(live, live-compact.PublishPacks, objects, objects-1, settled, long, 0),
			settled, true},
		{"no tail: the live packs are the published ones",
			candidate(live, live, objects, objects, settled, long, 0), settled, false},
		{"a tail of packs past the published ones, of no objects, still holds a pack",
			candidate(live, live-compact.PublishPacks, objects, objects, settled, long, 0), settled, true},
		{"a tail short of every bound is not worth a layer",
			candidate(live, live-compact.PublishPacks+1, objects, objects-share+1, settled, long, 0), settled,
			false},
		{"a tail at PublishPacks packs is worth one",
			candidate(live, live-compact.PublishPacks, objects, objects-1, settled, long, 0), settled, true},
		{"a tail at a PublishShare-th of the objects is worth one",
			candidate(live, live-1, objects, objects-share, settled, long, 0), settled, true},
		{"a repository never published is worth its first layer, however small",
			candidate(1, 0, 10, 0, settled, never, 0), settled, true},
		{"a repository never published with no pack has no tail",
			candidate(0, 0, 0, 0, never, never, 0), never, false},
		{"a repository never published, pushed to a moment ago, waits for its burst to settle",
			candidate(3, 0, 30, 0, dueAt.Add(-time.Second), never, 0), dueAt, false},
		{"a repository never published, stood still just PublishDebounce, has not settled",
			candidate(3, 0, 30, 0, dueAt.Add(-compact.PublishDebounce), never, 0), dueAt, false},
		{"a repository never published, stood still a microsecond past PublishDebounce, has settled",
			candidate(3, 0, 30, 0, dueAt.Add(-compact.PublishDebounce-time.Microsecond), never, 0), dueAt, true},
		{"a burst into a repository idle since its last publication is not settled at its first pack",
			candidate(live, live-compact.PublishPacks, objects, objects-1, dueAt.Add(-time.Second), long, 0),
			dueAt.Add(-time.Minute), false},
		{"a burst that stood still past PublishDebounce has settled",
			candidate(live, live-compact.PublishPacks, objects, objects-1,
				dueAt.Add(-compact.PublishDebounce-time.Microsecond), long, 0), dueAt.Add(-time.Minute), true},
		{"a tail pushed to without a pause is due once it has waited PublishMaxWait",
			candidate(live, live-compact.PublishPacks, objects, objects-1, dueAt, long, 0),
			dueAt.Add(-compact.PublishMaxWait), true},
		{"a tail pushed to without a pause, short of PublishMaxWait, is not",
			candidate(live, live-compact.PublishPacks, objects, objects-1, dueAt, long, 0),
			dueAt.Add(-compact.PublishMaxWait + time.Second), false},
		{"within PublishMinInterval of the last publication is not due",
			candidate(live, live-compact.PublishPacks, objects, objects-1, settled,
				dueAt.Add(-compact.PublishMinInterval+time.Second), 0), settled, false},
		{"at just PublishMinInterval of the last publication is not yet due",
			candidate(live, live-compact.PublishPacks, objects, objects-1, settled,
				dueAt.Add(-compact.PublishMinInterval), 0), settled, false},
		{"a microsecond past PublishMinInterval of the last publication is due",
			candidate(live, live-compact.PublishPacks, objects, objects-1, settled,
				dueAt.Add(-compact.PublishMinInterval-time.Microsecond), 0), settled, true},
		{"a long build holds the next to PublishDutyCycle times it",
			candidate(live, live-compact.PublishPacks, objects, objects-1, settled, dueAt.Add(-time.Hour),
				10*time.Minute), settled, false},
		{"once PublishDutyCycle times the last build has passed it is due",
			candidate(live, live-compact.PublishPacks, objects, objects-1, settled,
				dueAt.Add(-compact.PublishDutyCycle*10*time.Minute-time.Microsecond), 10*time.Minute), long, true},
	} {
		if got := due(c.cand, c.tailSince); got != c.due {
			t.Errorf("%s: Due(%+v, tail since %s) = %v, want %v", c.name, c.cand, c.tailSince, got, c.due)
		}
	}
}

// A LARGE REPOSITORY'S TAIL IS BOUNDED IN OBJECTS, never by its share alone
// (compact.PublishTailObjects has why): the largest repository the defaults
// admit, some 60 million objects, is due at PublishTailObjects tail objects in
// a few packs, not at its share's 937 500; a small one, whose share is fewer,
// is due at that share first.
//
// Mutation: hold the tail's objects to the share alone, and the 60 million
// arm is not due.
func TestALargeRepositorysTailIsBoundedInObjects(t *testing.T) {
	t.Parallel()
	long := dueAt.Add(-24 * time.Hour)
	const largest = int64(60_000_000)
	if largest/compact.PublishShare <= compact.PublishTailObjects {
		t.Fatalf("the case needs a repository whose share passes the bound: %d objects' share is %d, the bound %d",
			largest, largest/compact.PublishShare, compact.PublishTailObjects)
	}
	if !due(candidate(1_020, 1_000, largest, largest-compact.PublishTailObjects, long, long, 0), long) {
		t.Errorf("a tail of %d objects in 20 packs of a %d-object repository is not due: its share alone would "+
			"wait for %d", compact.PublishTailObjects, largest, largest/compact.PublishShare)
	}
	if due(candidate(1_020, 1_000, largest, largest-compact.PublishTailObjects+1, long, long, 0), long) {
		t.Errorf("a tail one object short of %d, in 20 packs, of a %d-object repository is due",
			compact.PublishTailObjects, largest)
	}
	const small = int64(200_000)
	share := small / compact.PublishShare
	if share >= compact.PublishTailObjects {
		t.Fatalf("the case needs a repository whose share is under the bound: %d objects' share is %d",
			small, share)
	}
	if !due(candidate(30, 10, small, small-share, long, long, 0), long) {
		t.Errorf("a tail of its share, %d objects, of a %d-object repository is not due", share, small)
	}
	if due(candidate(30, 10, small, small-share+1, long, long, 0), long) {
		t.Errorf("a tail one object short of its share of a %d-object repository is due", small)
	}
}

// A PUBLICATION IS JUDGED ON THE CODE LOG'S CLOCK WHATEVER THE NODE READS: the
// row's last push and last publication are the log's broker instants, so a
// maintainer an hour ahead neither takes a burst a few seconds old as settled
// nor a publication five minutes old as past its interval; its own tail mark
// is aged on its own clock (ADR-0210). Control: the same candidates once the
// log's clock has passed each window.
//
// Mutations: age the last push or the last publication on the node's clock,
// and the node an hour ahead publishes; drop the tail's own wait, and a tail
// never published waits on a clock it does not have.
func TestAPublicationIsJudgedOnTheCodeLogsClockWhateverTheNodeReads(t *testing.T) {
	t.Parallel()
	logNow := dueAt
	node := logNow.Add(time.Hour)
	const live, objects = int64(100), int64(1_000_000)
	long := logNow.Add(-24 * time.Hour)
	burst := candidate(live, live-compact.PublishPacks, objects, objects-1, logNow.Add(-5*time.Second), long, 0)
	recent := candidate(live, live-compact.PublishPacks, objects, objects-1, long, logNow.Add(-5*time.Minute), 0)
	onLog := coord.LogAt(logNow)
	for name, cand := range map[string]gitlet.PublicationCandidate{"a burst 5s old": burst,
		"a tail published 5m ago": recent} {
		if compact.Due(cand, node, node, onLog) {
			t.Errorf("%s on the log is due on a node an hour ahead", name)
		}
	}
	if !compact.Due(burst, node, node, coord.LogAt(logNow.Add(compact.PublishDebounce))) {
		t.Errorf("the burst is not due once the log's clock is past its debounce")
	}
	if !compact.Due(recent, node, node, coord.LogAt(logNow.Add(compact.PublishMinInterval))) {
		t.Errorf("the tail is not due once the log's clock is past its interval")
	}
	if compact.RepairDue(recent, onLog) {
		t.Errorf("a repair 5m after the last publication on the log is due on a node an hour ahead")
	}
	if !compact.RepairDue(recent, coord.LogAt(logNow.Add(compact.PublishMinInterval))) {
		t.Errorf("a repair is not due once the log's clock is past the interval")
	}
}

// AN UNREAD CODE LOG CLOCK AGES NO ROW: no push has settled and no
// publication is past its interval, so a tail published before waits for a
// clock that reads; a tail never published is still published by its own wait
// on the node's clock, and a repository never published is repaired, neither
// resting on a row instant.
//
// Mutation: read an unread clock as the node's, and the published tail is due.
func TestAnUnreadCodeLogClockAgesNoRow(t *testing.T) {
	t.Parallel()
	const live, objects = int64(100), int64(1_000_000)
	long := dueAt.Add(-24 * time.Hour)
	published := candidate(live, live-compact.PublishPacks, objects, objects-1, long, long, 0)
	if compact.Due(published, long, dueAt, coord.LogReading{}) {
		t.Errorf("a tail published a day ago is due on an unread log clock")
	}
	if compact.RepairDue(published, coord.LogReading{}) {
		t.Errorf("a repair of a repository published a day ago is due on an unread log clock")
	}
	first := candidate(3, 0, 30, 0, long, time.Time{}, 0)
	if compact.Due(first, dueAt.Add(-compact.PublishMaxWait+time.Second), dueAt, coord.LogReading{}) {
		t.Errorf("a tail never published is due on an unread log clock before its own wait")
	}
	if !compact.Due(first, dueAt.Add(-compact.PublishMaxWait), dueAt, coord.LogReading{}) {
		t.Errorf("a tail never published, past its own wait, is not due on an unread log clock")
	}
	if !compact.RepairDue(first, coord.LogReading{}) {
		t.Errorf("a repository never published is not repaired on an unread log clock")
	}
}

// A ROW'S INSTANT IS AGED IN THE LOG'S MICROSECONDS: the row keeps the
// broker's instant floored, so a log clock inside the edge's own microsecond
// may still be short of it, and the window passes on the next one.
//
// Mutation: compare in nanoseconds, and the publication is due inside the
// edge's microsecond.
func TestAPublicationsIntervalIsNeverEarlyOnTheBrokersNanoseconds(t *testing.T) {
	t.Parallel()
	const live, objects = int64(100), int64(1_000_000)
	long := dueAt.Add(-24 * time.Hour)
	published := dueAt.Add(-compact.PublishMinInterval)
	cand := candidate(live, live-compact.PublishPacks, objects, objects-1, long, published, 0)
	inside := coord.LogAt(dueAt.Add(999 * time.Nanosecond))
	if compact.Due(cand, long, dueAt, inside) || compact.RepairDue(cand, inside) {
		t.Errorf("a publication is due inside its interval's last microsecond on the log")
	}
	next := coord.LogAt(dueAt.Add(time.Microsecond))
	if !compact.Due(cand, long, dueAt, next) || !compact.RepairDue(cand, next) {
		t.Errorf("a publication is not due at the microsecond past its interval on the log")
	}
}
