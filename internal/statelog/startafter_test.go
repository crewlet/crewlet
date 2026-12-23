package statelog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// timedLog is a log of records by sequence and the instant each was stored. searched,
// where set, is the shorter log a leader the cluster has just replaced searches.
type timedLog struct {
	first, last uint64
	stored      map[uint64]time.Time
	searched    map[uint64]time.Time
	asked       int

	// answer, when set, is the sequence every search answers with.
	answer uint64
}

func (l *timedLog) Bounds(context.Context) (uint64, uint64, error) { return l.first, l.last, nil }

func (l *timedLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	at, ok := l.stored[seq]
	return "", nil, at, ok, nil
}

func (l *timedLog) Since(_ context.Context, at time.Time) (uint64, time.Time, bool, error) {
	l.asked++
	if l.answer > 0 {
		return l.answer, l.stored[l.answer], true, nil
	}
	in := l.stored
	if l.searched != nil {
		in = l.searched
	}
	var oldest uint64
	for seq, stored := range in {
		if !stored.Before(at) && (oldest == 0 || seq < oldest) { //fixedwait:stated the instants the test stored its records at
			oldest = seq
		}
	}
	return oldest, in[oldest], oldest > 0, nil
}

// ROWS FOLLOW A LOG FROM THE FIRST RECORD NEWER THAN THEIR OWN, never further than
// their checkpoint's next: today's position on a log nobody restored, and the first
// record written after the restore on one that was, whatever sequence it took.
//
// Mutation: answer checkpoint+1 throughout, and a restored log's records below the
// checkpoint are skipped; or the search's answer alone, and a compacted log's next
// record moves a copy past where it stands today.
func TestRowsFollowALogFromTheFirstRecordNewerThanTheirs(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }
	for name, c := range map[string]struct {
		log        *timedLog
		checkpoint uint64
		newest     time.Time
		want       uint64
	}{
		"never restored, more to read": {
			&timedLog{first: 1, last: 4, stored: map[uint64]time.Time{1: at(1), 2: at(2), 3: at(3), 4: at(4)}},
			2, at(2), 3},
		"never restored, at its end": {
			&timedLog{first: 1, last: 2, stored: map[uint64]time.Time{1: at(1), 2: at(2)}}, 2, at(2), 3},
		"never restored, the next record compacted away": {
			&timedLog{first: 1, last: 6, stored: map[uint64]time.Time{1: at(1), 6: at(6)}}, 3, at(3), 4},
		"restored, written since": {
			&timedLog{first: 1, last: 4, stored: map[uint64]time.Time{1: at(1), 2: at(2), 3: at(20), 4: at(21)}},
			9, at(9), 3},
		"restored, written past the checkpoint": {
			&timedLog{first: 1, last: 9, stored: map[uint64]time.Time{1: at(1), 5: at(20), 9: at(21)}},
			7, at(7), 5},
		"restored, nothing written since": {
			&timedLog{first: 1, last: 2, stored: map[uint64]time.Time{1: at(1), 2: at(2)}}, 9, at(9), 3},
		"restored empty": {&timedLog{}, 9, at(9), 1},
		"trimmed to its end": {
			&timedLog{first: 6, last: 5}, 9, at(9), 6},
		"the checkpoint's own record, stored past its microsecond": {
			&timedLog{first: 1, last: 2, stored: map[uint64]time.Time{1: at(1), 2: at(2).Add(700)}}, 2, at(2), 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := statelog.StartAfter(t.Context(), c.log, c.checkpoint, c.newest)
			if err != nil || got != c.want {
				t.Errorf("rows at %d follow the log from %d, %v, want %d", c.checkpoint, got, err, c.want)
			}
		})
	}
}

// A CHECKPOINT NO RECORD NAMES IS FOLLOWED AS IT IS, and the log is not asked.
func TestACheckpointNoRecordNamesIsFollowedAsItIs(t *testing.T) {
	t.Parallel()
	log := &timedLog{first: 1, last: 2, stored: map[uint64]time.Time{1: time.Unix(1, 0), 2: time.Unix(2, 0)}}
	for _, checkpoint := range []uint64{0, 7} {
		if got, err := statelog.StartAfter(t.Context(), log, checkpoint, time.Time{}); err != nil || got != checkpoint+1 {
			t.Errorf("rows at %d that name no record follow from %d, %v, want %d", checkpoint, got, err, checkpoint+1)
		}
	}
	if log.asked != 0 {
		t.Errorf("the log was searched %d times, want none", log.asked)
	}
}

// "NOTHING NEWER" FROM A LEADER THAT WAS JUST REPLACED IS NO ANSWER: it lacks records
// the log's end names, and rows placed at that end would never read them.
//
// Mutation: take "none" as it comes, and the start is one past the end.
func TestNothingNewerFromAReplacedLeaderPlacesNoCheckpoint(t *testing.T) {
	t.Parallel()
	old := map[uint64]time.Time{1: time.Unix(1, 0), 2: time.Unix(2, 0)}
	for name, stored := range map[string]map[uint64]time.Time{
		"the end's record is newer":       {1: time.Unix(1, 0), 2: time.Unix(2, 0), 3: time.Unix(90, 0), 4: time.Unix(91, 0)},
		"the end's record is not held":    old,
		"the end's record is as new as T": {1: time.Unix(1, 0), 2: time.Unix(2, 0), 4: time.Unix(50, 1000)},
	} {
		log := &timedLog{first: 1, last: 4, stored: stored, searched: old}
		if got, err := statelog.StartAfter(t.Context(), log, 9, time.Unix(50, 0)); !errors.Is(err, statelog.ErrStartUnproven) {
			t.Errorf("%s: rows follow the log from %d, %v, want ErrStartUnproven", name, got, err)
		}
	}
}

// AN ANSWER OLDER THAN ASKED FOR IS NONE: the broker's search takes its stamps to rise,
// and a record these rows consumed says nothing of a restore.
//
// Mutation: take the sequence it answers, and rows on a log nobody restored start again
// from inside what they hold, in a generation of their own.
func TestAnAnswerOlderThanAskedForPlacesNoCheckpoint(t *testing.T) {
	t.Parallel()
	log := &timedLog{first: 1, last: 4, answer: 2, stored: map[uint64]time.Time{
		1: time.Unix(1, 0), 2: time.Unix(2, 0), 3: time.Unix(3, 0), 4: time.Unix(4, 0)}}
	if got, err := statelog.StartAfter(t.Context(), log, 4, time.Unix(4, 0)); err != nil || got != 5 {
		t.Errorf("rows at 4 follow the log from %d, %v, want 5", got, err)
	}
}

// A COPY IS PLACED ONLY ON A LOG THAT WENT BACK, one below the first record written
// since, in the next generation, naming the log's record there. A log that starts at
// that record may have lost newer ones to the trim, so the copy is refused.
//
// Mutation: no look at the log's start, and a node adopts a copy that lacks what the
// trim removed, with nothing to say so.
func TestACopyIsPlacedWhereItsLogWentOn(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }
	for name, c := range map[string]struct {
		log    *timedLog
		copied statelog.DomainPosition
		want   *statelog.Placement
		refuse bool
	}{
		"a log that never went back": {
			log:    &timedLog{first: 1, last: 3, stored: map[uint64]time.Time{1: at(1), 2: at(2), 3: at(3)}},
			copied: statelog.DomainPosition{Seq: 2, NewestStoredAt: at(2)},
		},
		"a copy that names no record": {
			log:    &timedLog{first: 1, last: 3, stored: map[uint64]time.Time{3: at(20)}},
			copied: statelog.DomainPosition{Seq: 9},
		},
		"a restored log": {
			log: &timedLog{first: 1, last: 4, stored: map[uint64]time.Time{1: at(1), 2: at(2), 3: at(20), 4: at(21)}},
			copied: statelog.DomainPosition{Stream: "S", Generation: 3, Seq: 9, StreamCreatedAt: base,
				NewestStoredAt: at(9)},
			want: &statelog.Placement{At: statelog.Position{Stream: "S", Generation: 4, Seq: 2}, KeyedTo: base,
				Names: at(2), From: 3},
		},
		"one written since from its first record": {
			log:    &timedLog{first: 1, last: 1, stored: map[uint64]time.Time{1: at(20)}},
			copied: statelog.DomainPosition{Seq: 9, NewestStoredAt: at(9)},
			want:   &statelog.Placement{At: statelog.Position{Generation: 1}},
		},
		"one trimmed to a record written since": {
			log:    &timedLog{first: 5, last: 6, stored: map[uint64]time.Time{5: at(20), 6: at(21)}},
			copied: statelog.DomainPosition{Seq: 9, NewestStoredAt: at(9)},
			refuse: true,
		},
		"the last generation there is": {
			log: &timedLog{first: 1, last: 1, stored: map[uint64]time.Time{1: at(20)}},
			copied: statelog.DomainPosition{Seq: 9, NewestStoredAt: at(9),
				Generation: statelog.MaxGeneration},
			refuse: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := statelog.PlaceCopy(t.Context(), c.log, c.copied, nil)
			if errors.Is(err, statelog.ErrCopyUnusable) != c.refuse || err != nil && !c.refuse {
				t.Fatalf("PlaceCopy = %+v, %v, want refused: %v", got, err, c.refuse)
			}
			if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
				t.Errorf("PlaceCopy = %+v, want %+v", got, c.want)
			}
		})
	}
}
