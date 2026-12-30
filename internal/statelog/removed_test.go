package statelog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// ROWS A RESTORED LOG WAS WRITTEN AND TRIMMED PAST ARE ANOTHER HISTORY'S, though the log
// holds nothing of it at their checkpoint any more: the trim removed a record they never
// consumed, below where they stand. Rows it removed only consumed records of are on their
// own log, and rows short of what it removed are behind.
//
// Mutations: ask nothing of the trim, and the rows go on without what is gone, as does a
// copy adopted beside them; ask it of rows that are behind too, and a node away for a week
// waits for an operator; compare past the microsecond a checkpoint keeps, and every node
// stops on its own history.
func TestRowsAreHeldToTheNewestRecordTheTrimRemoved(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }
	unread := errors.New("the row could not be read")
	from := func(first uint64) *timedLog {
		return &timedLog{first: first, last: 14, stored: map[uint64]time.Time{first: at(30), 14: at(40)}}
	}
	for name, c := range map[string]struct {
		log     *timedLog
		gone    statelog.Removed
		err     error
		another bool
		asked   int
	}{
		"it removed a record they never saw": {log: from(10), gone: statelog.Removed{Below: 10, NewestAt: at(25)}, another: true, asked: 1},
		"the log starts further on":          {log: from(12), gone: statelog.Removed{Below: 10, NewestAt: at(25)}, another: true, asked: 1},
		"it removed what they consumed":      {log: from(10), gone: statelog.Removed{Below: 10, NewestAt: at(9).Add(700)}, asked: 1},
		"they are behind what it removed":    {log: from(12), gone: statelog.Removed{Below: 12, NewestAt: at(25)}, asked: 1},
		"it removed nothing":                 {log: from(10), asked: 1},
		"its row could not be read":          {log: from(10), err: unread, asked: 1},
		"their record was replaced": {
			log:  &timedLog{first: 7, last: 14, stored: map[uint64]time.Time{7: at(7), 14: at(40)}},
			gone: statelog.Removed{Below: 7, NewestAt: at(6)}, asked: 1},
		"the log holds their record": {
			log:  &timedLog{first: 9, last: 14, stored: map[uint64]time.Time{9: at(9), 14: at(40)}},
			gone: statelog.Removed{Below: 9, NewestAt: at(25)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			removed := func(_ context.Context, created time.Time, last uint64) (statelog.Removed, error) {
				if asked++; !created.Equal(base) || last != 14 {
					t.Errorf("asked of the stream created at %s that ends at %d, want %s and 14", created, last, base)
				}
				return c.gone, c.err
			}
			cp := statelog.Checkpoint{At: statelog.Position{Stream: "S", Seq: 9}, KeyedTo: base, StoredAt: at(8), NewestAt: at(9)}
			if _, held := c.log.stored[9]; held {
				cp.StoredAt = at(9)
			}
			held, another, err := statelog.CheckpointDiverged(t.Context(), c.log, cp, statelog.TrimWord{Of: removed})
			if another != c.another || !errors.Is(err, c.err) || another && !held.Equal(c.gone.NewestAt) {
				t.Errorf("the rows are another history's: %v by a record of %s (%v), want %v by one of %s",
					another, held, err, c.another, c.gone.NewestAt)
			}
			if asked != c.asked {
				t.Errorf("what the trim removed was read %d times, want %d", asked, c.asked)
			}
			place, err := statelog.PlaceCopy(t.Context(), c.log, statelog.DomainPosition{Stream: "S", Seq: 9,
				StreamCreatedAt: base, CheckpointStoredAt: cp.StoredAt, NewestStoredAt: at(9)}, removed)
			if refused := errors.Is(err, statelog.ErrCopyUnusable); place != nil || refused != c.another && c.asked > 0 ||
				c.err != nil && !errors.Is(err, c.err) {
				t.Errorf("a copy of these rows is placed at %+v (%v), want it refused: %v", place, err, c.another)
			}
		})
	}
	if _, another, err := statelog.CheckpointDiverged(t.Context(), from(10), statelog.Checkpoint{
		At: statelog.Position{Stream: "S", Seq: 9}, StoredAt: at(9), NewestAt: at(9)}, statelog.TrimWord{}); err != nil || another {
		t.Errorf("with nobody to ask, the rows are another history's: %v (%v)", another, err)
	}
}

// purgedMidRead is a log a tick purges once its ends were read.
type purgedMidRead struct {
	*timedLog
	purge func()
}

func (l *purgedMidRead) Bounds(ctx context.Context) (uint64, uint64, error) {
	first, last, err := l.timedLog.Bounds(ctx)
	l.purge()
	return first, last, err
}

// A PURGE BETWEEN TWO READS HIDES NO RESTORE. The ends still show the log reaching down to
// the rows, and their record is then not found, like one that was replaced: only what the
// trim says it removed tells the two apart. Taken for settled, the node applies the next
// record, and nothing finds it afterwards.
//
// Mutation: ask the trim only where the ends already show the gap.
func TestAPurgeBetweenTwoReadsHidesNoRestore(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }
	log := &purgedMidRead{timedLog: &timedLog{first: 7, last: 14, stored: map[uint64]time.Time{
		7: at(20), 8: at(22), 9: at(25), 10: at(30), 14: at(40)}}}
	var gone statelog.Removed
	log.purge = func() {
		gone = statelog.Removed{Below: 10, NewestAt: at(25)}
		log.first = 10
		for seq := range uint64(10) {
			delete(log.stored, seq)
		}
	}
	held, another, err := statelog.CheckpointDiverged(t.Context(), log, statelog.Checkpoint{
		At: statelog.Position{Stream: "S", Seq: 9}, KeyedTo: base, StoredAt: at(9), NewestAt: at(9)},
		statelog.TrimWord{Of: func(context.Context, time.Time, uint64) (statelog.Removed, error) { return gone, nil }})
	if err != nil || !another || !held.Equal(at(25)) {
		t.Errorf("the rows are another history's: %v by a record of %s (%v), want true by the one of %s", another, held, err, at(25))
	}
}

// ROWS THAT END RIGHT BELOW WHERE A TRIM LEFT THE LOG are held to the one record it removed
// there, for equality: another history's stops them, and their own never does, however the
// broker's clock went between the two. A LOG THAT BEGINS WITH ANOTHER RECORD than that trim
// left was restored since, and the row says nothing of it. Rows that end anywhere else ask
// nobody, so a store that is down keeps none of them from starting.
//
// Mutations: compare by the newest instant; take a silent row, or one about another sequence,
// for another record; go by a row that names another first record; ask where the log holds the
// record, or begins further on.
func TestRowsRightBelowTheTrimAreHeldToTheRecordItRemoved(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }
	unread := errors.New("the store could not be reached")
	from := func(first uint64) *timedLog {
		return &timedLog{first: first, last: 14, stored: map[uint64]time.Time{first: at(30), 14: at(40)}}
	}
	for name, c := range map[string]struct {
		log     *timedLog
		gone    statelog.Removed
		err     error
		another bool
		asked   int
	}{
		"another record stood there":           {log: from(10), gone: statelog.Removed{Below: 10, LastAt: at(25), LeftAt: at(30)}, another: true, asked: 1},
		"another, by a clock that went back":   {log: from(10), gone: statelog.Removed{Below: 10, LastAt: at(5), LeftAt: at(30)}, another: true, asked: 1},
		"their own did, to the microsecond":    {log: from(10), gone: statelog.Removed{Below: 10, LastAt: at(8).Add(700), LeftAt: at(30)}, asked: 1},
		"the row says nothing of it":           {log: from(10), gone: statelog.Removed{Below: 10}, asked: 1},
		"the row is about another sequence":    {log: from(10), gone: statelog.Removed{Below: 12, LastAt: at(25), LeftAt: at(30)}, asked: 1},
		"the log begins with another record":   {log: from(10), gone: statelog.Removed{Below: 10, LastAt: at(25), LeftAt: at(29)}, asked: 1},
		"nobody says which it began with":      {log: from(10), gone: statelog.Removed{Below: 10, LastAt: at(25)}, asked: 1},
		"the store could not be reached":       {log: from(10), err: unread, asked: 1},
		"the log begins further on, unreached": {log: from(12), err: unread},
		"the log holds their record, unreached": {
			log: &timedLog{first: 9, last: 14, stored: map[uint64]time.Time{9: at(8), 14: at(40)}}, err: unread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			removed := func(_ context.Context, created time.Time, last uint64) (statelog.Removed, error) {
				if asked++; !created.Equal(base) || last != 14 {
					t.Errorf("asked of the stream created at %s that ends at %d, want %s and 14", created, last, base)
				}
				return c.gone, c.err
			}
			wants := c.err
			if c.asked == 0 {
				wants = nil
			}
			// THE NEWEST THEY CONSUMED IS NOT THE LAST: a leader's clock had been ahead.
			cp := statelog.Checkpoint{At: statelog.Position{Stream: "S", Seq: 9}, KeyedTo: base, StoredAt: at(8), NewestAt: at(28)}
			held, another, err := statelog.CheckpointDiverged(t.Context(), c.log, cp, statelog.TrimWord{Of: removed, Exact: true})
			if another != c.another || !errors.Is(err, wants) || another && !held.Equal(c.gone.LastAt) {
				t.Errorf("the rows are another history's: %v by a record of %s (%v), want %v by one of %s (%v)",
					another, held, err, c.another, c.gone.LastAt, wants)
			}
			if asked != c.asked {
				t.Errorf("what the trim removed was read %d times, want %d", asked, c.asked)
			}
			copied, err := statelog.StandingOfCopy(t.Context(), c.log, statelog.DomainPosition{Stream: "S", Seq: 9,
				StreamCreatedAt: base, CheckpointStoredAt: at(8), NewestStoredAt: at(28)},
				statelog.LogEnds{First: c.log.first, Last: 14}, removed)
			if (copied == statelog.CopyDiverged) != c.another || !errors.Is(err, wants) || err == nil && !copied.Valid() {
				t.Errorf("a copy of these rows stands %q (%v), want another history's: %v (%v)", copied, err, c.another, wants)
			}
		})
	}
}

// A PURGE BETWEEN THE TWO READS hides none there either: the ends still reach down to the
// rows, and their record is then gone.
//
// Mutation: hold them to the first record as it was read before.
func TestAPurgeBetweenTwoReadsHidesNoOtherRecord(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Minute) }
	log := &purgedMidRead{timedLog: &timedLog{first: 1, last: 14, stored: map[uint64]time.Time{
		9: at(5), 10: at(6), 14: at(8)}}}
	var gone statelog.Removed
	log.purge = func() {
		gone, log.first = statelog.Removed{Below: 10, LastAt: at(5), LeftAt: at(6)}, 10
		delete(log.stored, 9)
	}
	held, another, err := statelog.CheckpointDiverged(t.Context(), log, statelog.Checkpoint{
		At: statelog.Position{Stream: "S", Seq: 9}, KeyedTo: base, StoredAt: at(9), NewestAt: at(9)},
		statelog.TrimWord{Exact: true, Of: func(context.Context, time.Time, uint64) (statelog.Removed, error) { return gone, nil }})
	if err != nil || !another || !held.Equal(at(5)) {
		t.Errorf("the rows are another history's: %v by a record of %s (%v), want true by the one of %s", another, held, err, at(5))
	}
}
