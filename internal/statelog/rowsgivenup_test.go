package statelog_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// evictionsProbe is the probe domain over rows that hold these evictions.
type evictionsProbe struct {
	evictingProbe
	rows []statelog.EvictionRow
}

func (p evictionsProbe) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return p.rows, nil
}

// OF ROWS THAT CAN'T SAY HOW FAR THEY GO, AN EVICTION GIVES UP WHAT IT CAME WELL AFTER: every name of theirs may be too low. One that is
// the last they name came after all, as does one that is still to come, and where nothing names a record there's nothing to ask about.
//
// Mutations: take one right after the last name for one after all; go by the place it names; ask over an eviction still to come, or where
// the last name is the eviction itself; take that for the last where something names a later record; give up what nobody evicted.
func TestAnEvictionOfRowsOfNoKnownPlaceHasToComeWellAfter(t *testing.T) {
	t.Parallel()
	at := reanchorCreated.Add(2 * time.Second) // of the log's second record
	before := func(by time.Duration) time.Time { return at.Add(-by) }
	plain := gateLine{writer: "node-a", gen: 3, plain: true}
	evicted := gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true,
		stands: &statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 3, Seq: 9, StoredAt: reanchorCreated.Add(9 * time.Second)}}
	late := []statelog.EvictionRow{{NodeID: "node-b", By: "ops", At: at.Add(time.Hour)}}
	for name, tc := range map[string]struct {
		gate          gateLine
		rows          []statelog.EvictionRow
		named, latest time.Time
		asked         bool // about an eviction that is still to come
		bare          bool // there are no rows to ask
		gave, stands  bool
	}{
		"well after the last name":                 {gate: evicted, latest: before(statelog.UnplacedRoom + time.Nanosecond), gave: true, stands: true},
		"within the room":                          {gate: evicted, latest: before(statelog.UnplacedRoom), stands: true},
		"before the last name":                     {gate: evicted, latest: at.Add(time.Second), stands: true},
		"before the last name, which the rows say": {gate: evicted, named: at.Add(time.Second), latest: at.Add(time.Second), stands: true},
		"it is the last that the rows name":        {gate: evicted, named: at, latest: at, gave: true, stands: true},
		"it is, and something names a later one":   {gate: evicted, named: at, latest: at.Add(time.Second), stands: true},
		"nothing names a record":                   {gate: evicted, gave: true, stands: true},
		"the rows read a later one well after":     {gate: evicted, rows: late, latest: at.Add(time.Minute), gave: true, stands: true},
		"before the last name, and one is to come": {gate: evicted, latest: at.Add(time.Second), asked: true, gave: true, stands: true},
		"well after it, by the log alone":          {gate: evicted, latest: before(time.Hour), bare: true, gave: true, stands: true},
		"nobody evicted it":                        {gate: plain, latest: before(time.Hour)},
		"the rows alone say so":                    {gate: plain, rows: late, latest: before(time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			estate, d := rowsAt(t, 9, reanchorCreated, 9), evictionsProbe{rows: tc.rows}
			placeCursor(t, estate, `UPDATE statelog_cursor SET generation = 'g' WHERE stream = ?`, probeStream)
			var on statelog.StandingLog = gateLog(plain, tc.gate)
			if tc.asked {
				on = statelog.Evicting(on, []string{"node-b"})
			}
			rows := estate.Reader()
			if tc.bare {
				rows = store.ReplicatedReader{}
			}
			s := statelog.StandingsByLog(d, specOf(d), on, rows)
			gave, stands, err := s.EvictedPast(t.Context(), "node-b", tc.named, tc.latest)
			if err != nil || gave != tc.gave || stands != tc.stands {
				t.Errorf("the eviction gave the rows up: %v, and is in force: %v (%v), want %v and %v", gave, stands, err, tc.gave, tc.stands)
			}
		})
	}
}

// AN EVICTION GIVES UP WHAT THE NODE HELD BY THEN AND NOTHING THAT IT READ SINCE: by the order in which its rows read the two, or, of
// one that they never read, by the place where it says that the node stood. One that names an earlier place may have known no more, as
// where the register came back with a restored broker: it's later all the same once [statelog.UnplacedRoom] has passed since the newest
// record, and asks before. One that names no place goes by the broker's instants alone, and one brought along by neither.
//
// Mutations: take one for a word on all that the node holds; go by the log's last word where the rows read an earlier one; go by the
// instants alone; take an earlier place for a sign that the node read on; leave out the room, or ask for it of one that names no place;
// give it to what was brought along; take a place in another log, or another record's, for one past these rows; take a last word for a
// place; drop what the rows say where the log says nothing any more, or names an earlier one; go by the instant of one that a reanchor
// brought along.
func TestAnEvictionGivesUpWhatWasHeldByThen(t *testing.T) {
	t.Parallel()
	stored := func(seq uint64) time.Time { return reanchorCreated.Add(time.Duration(seq) * time.Second) }
	held := func(seq uint64) statelog.ConsumedRecord {
		return statelog.ConsumedRecord{Generation: 3, Seq: seq, StoredAt: stored(seq)}
	}
	read := func(seq uint64) []statelog.EvictionRow {
		return []statelog.EvictionRow{{NodeID: "node-b", By: "ops", At: stored(seq),
			From: uint64(statelog.Position{Stream: probeStream, Generation: 3, Seq: seq}.Packed())}}
	}
	readBack := func(seq uint64) []statelog.EvictionRow {
		rows := read(seq - 1)
		rows[0].Back, rows[0].Readmitted = true, rows[0].From+1
		return rows
	}
	evicted := gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true}
	back := gateLine{writer: "node-a", gen: 3, node: "node-b"}
	plain := gateLine{writer: "node-a", gen: 3, plain: true}
	// names is the eviction that says where the node stood, in its log and at that record.
	names := func(at statelog.PeerStands) gateLine {
		return gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true, stands: &at}
	}
	stood := func(gen uint32, seq uint64) statelog.PeerStands {
		return statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: gen, Seq: seq, StoredAt: stored(seq)}
	}
	thousandth, another := stood(3, 1000), stood(3, 9)
	thousandth.StreamCreatedAt, another.StoredAt = reanchorCreated.Add(-time.Hour), stored(4)
	wordOnly := stood(3, 12)
	wordOnly.SaidAt = stored(1)
	// inNext is an eviction that rows read in the next generation at 31, a number which the log had given out before a restore.
	inNext := []statelog.EvictionRow{{NodeID: "node-b", By: "ops", At: stored(121),
		From: uint64(statelog.Position{Stream: probeStream, Generation: 4, Seq: 31}.Packed())}}
	next := statelog.ConsumedRecord{Generation: 4, Seq: 33, StoredAt: stored(123)}
	nextGate := statelog.ConsumedRecord{Generation: 4, Seq: 31, StoredAt: stored(121)}
	elsewhere, other, lastWord := stood(3, 9), stood(3, 5), stood(3, 1)
	elsewhere.StreamCreatedAt, other.StoredAt, lastWord.SaidAt = reanchorCreated.Add(-time.Hour), stored(4), stored(1)
	// brought is a reanchor's record of an eviction at 9, by whose instant that came after all that the rows below hold but the last.
	brought := gateLine{writer: "node-c", gen: 4, opens: true, from: []uint32{3}, through: []uint32{3}, carries: "node-b", carried: stored(9)}
	// An eviction that a reanchor brought along, and its row in a log that keeps milliseconds.
	fine := stored(9).Add(500 * time.Microsecond)
	broughtFine, broughtLate, coarse, coarseBack := brought, brought, read(9), readBack(9)
	broughtLate.carried = stored(9).Add(time.Hour)
	broughtFine.carried, coarse[0].At, coarseBack[0].At = fine, fine.Truncate(time.Millisecond), fine.Truncate(time.Millisecond)
	lostOnLog := brought
	lostOnLog.since, lostOnLog.lost = 2, true
	// The eviction stands at 2 and the newest record of most rows at 5, so until inRoom that may have been read since.
	const inRoom, after = statelog.UnplacedRoom + 3*time.Second, statelog.UnplacedRoom + 3*time.Second + time.Microsecond
	older := held(9)
	older.Generation = 2
	for name, tc := range map[string]struct {
		lines        []gateLine
		late         time.Duration // how much later the broker stored them
		lost         []uint64
		to           int // the rows read the log up to there
		rows         []statelog.EvictionRow
		held         statelog.ConsumedRecord
		asked        bool // about an eviction that is still to come
		gave, stands bool
	}{
		"nothing read since":                                           {lines: []gateLine{evicted}, to: 1, rows: read(1), held: held(1), gave: true, stands: true},
		"a record read since":                                          {lines: []gateLine{evicted, plain}, to: 2, rows: read(1), held: held(2), stands: true},
		"one read since that the log lost":                             {lines: []gateLine{evicted}, to: 5, rows: read(1), held: held(5), stands: true},
		"evicted again, which the rows read":                           {lines: []gateLine{evicted, plain, evicted}, to: 3, rows: read(3), held: held(3), gave: true, stands: true},
		"evicted again, which they didn't":                             {lines: []gateLine{evicted, plain, evicted}, to: 2, rows: read(1), held: held(2), gave: true, stands: true},
		"evicted on the log alone":                                     {lines: []gateLine{plain, evicted}, to: 1, held: held(1), gave: true, stands: true},
		"there, on a broker from before the record":                    {lines: []gateLine{plain, evicted}, to: 1, held: held(9), stands: true},
		"the log lost the eviction":                                    {lines: []gateLine{evicted, plain}, lost: []uint64{1}, to: 2, rows: read(1), held: held(2), stands: true},
		"the log lost it, and nothing was read since":                  {lines: []gateLine{evicted, plain}, lost: []uint64{1}, to: 2, rows: read(1), held: held(1), gave: true, stands: true},
		"the log came back from before the second one":                 {lines: []gateLine{evicted, plain}, to: 5, rows: read(5), held: held(5), gave: true, stands: true},
		"it came back with an earlier one that they never read":        {lines: []gateLine{evicted, plain}, late: time.Second, to: 5, rows: read(5), held: held(5), gave: true, stands: true},
		"unread, and brought along by a reanchor":                      {lines: []gateLine{plain, brought}, to: 1, held: held(5), stands: true},
		"unread, and brought along to a restored log that lost it":     {lines: []gateLine{plain, lostOnLog}, to: 1, held: held(5), stands: true},
		"brought along, and the rows read it last":                     {lines: []gateLine{plain, brought}, to: 9, rows: read(9), held: held(9), gave: true, stands: true},
		"brought along unread, and the rows read it last":              {lines: []gateLine{plain, brought}, to: 1, rows: read(9), held: held(9), gave: true, stands: true},
		"brought along unread, and the rows read on since":             {lines: []gateLine{plain, brought}, to: 1, rows: read(9), held: held(12), stands: true},
		"brought along unread, and the rows read its readmission":      {lines: []gateLine{plain, brought}, to: 1, rows: readBack(10), held: held(12)},
		"the same, read last, and its row keeps milliseconds":          {lines: []gateLine{plain, broughtFine}, to: 1, rows: coarse, held: held(9), gave: true, stands: true},
		"the same, readmitted, and its row keeps milliseconds":         {lines: []gateLine{plain, broughtFine}, to: 1, rows: coarseBack, held: held(12)},
		"brought along, and the rows read on since":                    {lines: []gateLine{plain, brought}, to: 12, rows: read(9), held: held(12), stands: true},
		"unread, and names an earlier place, soon":                     {lines: []gateLine{plain, names(stood(3, 1))}, late: inRoom, to: 1, held: held(5), stands: true},
		"unread, and names an earlier place, later":                    {lines: []gateLine{plain, names(stood(3, 1))}, late: after, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names this very place, on a clock that is behind": {lines: []gateLine{plain, names(stood(3, 5))}, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names one past it, a read's":                      {lines: []gateLine{plain, names(stood(3, 6))}, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names another record there, soon":                 {lines: []gateLine{plain, names(other)}, late: inRoom, to: 1, held: held(5), stands: true},
		"unread, and names another record there, later":                {lines: []gateLine{plain, names(other)}, late: after, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names a place in another log, soon":               {lines: []gateLine{plain, names(elsewhere)}, late: inRoom, to: 1, held: held(5), stands: true},
		"unread, and names a place in another log, later":              {lines: []gateLine{plain, names(elsewhere)}, late: after, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names an earlier generation, soon":                {lines: []gateLine{plain, names(stood(2, 9))}, late: inRoom, to: 1, held: held(5), stands: true},
		"unread, and names an earlier generation, later":               {lines: []gateLine{plain, names(stood(2, 9))}, late: after, to: 1, held: held(5), gave: true, stands: true},
		"unread, and the node re-anchored what it held":                {lines: []gateLine{plain, names(stood(3, 1))}, to: 1, held: older, gave: true, stands: true},
		"unread, and names a generation these rows aren't in, soon":    {lines: []gateLine{plain, names(stood(4, 9))}, late: inRoom, to: 1, held: held(5), stands: true},
		"unread, and names a generation these rows aren't in, later":   {lines: []gateLine{plain, names(stood(4, 9))}, late: after, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names its last word, stored later":                {lines: []gateLine{plain, names(lastWord)}, late: time.Hour, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names its last word, stored later, soon":          {lines: []gateLine{plain, names(lastWord)}, late: 7 * time.Second, to: 1, held: held(5), gave: true, stands: true},
		"unread, and names its last word, stored before":               {lines: []gateLine{plain, names(lastWord)}, to: 1, held: held(5), stands: true},
		"unread, and the node had no row":                              {lines: []gateLine{plain, names(statelog.PeerStands{})}, late: time.Hour, to: 1, held: held(5), gave: true, stands: true},
		"unread, and the node had no row, soon":                        {lines: []gateLine{plain, names(statelog.PeerStands{})}, late: 7 * time.Second, to: 1, held: held(5), gave: true, stands: true},
		"evicted again where it stands, on a clock that is behind":     {lines: []gateLine{plain, names(stood(3, 12))}, to: 1, rows: read(9), held: held(12), gave: true, stands: true},
		"evicted again on such a clock, and it read on since":          {lines: []gateLine{plain, names(stood(3, 11))}, to: 1, rows: read(9), held: held(12), stands: true},
		"evicted before the one they read, which names less":           {lines: []gateLine{plain, names(stood(3, 8))}, to: 1, rows: read(9), held: held(12), stands: true},
		"readmitted, and evicted where it stands on such a clock":      {lines: []gateLine{plain, names(stood(3, 12))}, to: 1, rows: readBack(9), held: held(12), gave: true, stands: true},
		"readmitted, and the log lost that and not the eviction":       {lines: []gateLine{plain, names(stood(3, 8))}, to: 1, rows: readBack(9), held: held(12)},
		"readmitted, and it read nothing between the two":              {lines: []gateLine{plain, names(stood(3, 8))}, to: 1, rows: readBack(9), held: held(8)},
		"from a log deleted since, where it stood far further":         {lines: []gateLine{plain, names(thousandth)}, to: 1, rows: read(5), held: held(12), stands: true},
		"from before a restore, at a number given out again":           {lines: []gateLine{plain, names(stood(3, 50))}, to: 1, rows: inNext, held: next, stands: true},
		"from a log deleted since, and the rows end at a later one":    {lines: []gateLine{plain, names(thousandth)}, to: 1, rows: read(5), held: held(5), gave: true, stands: true},
		"its last word alone names a later place":                      {lines: []gateLine{plain, names(wordOnly)}, to: 1, rows: read(9), held: held(9), gave: true, stands: true},
		"from before a restore, and the rows end at a later one":       {lines: []gateLine{plain, names(stood(3, 50))}, to: 1, rows: inNext, held: nextGate, gave: true, stands: true},
		"brought along from before a restore":                          {lines: []gateLine{plain, brought}, to: 1, rows: inNext, held: next, stands: true},
		"at the number of its readmission, another record":             {lines: []gateLine{plain, names(another)}, to: 1, rows: readBack(9), held: held(9), stands: true},
		"at its readmission, on a clock that is behind":                {lines: []gateLine{plain, names(stood(3, 9))}, to: 1, rows: readBack(9), held: held(9), gave: true, stands: true},
		"unread, and brought along long after":                         {lines: []gateLine{plain, broughtLate}, late: time.Hour, to: 1, held: held(5), stands: true},
		"evicted again where it last said, soon":                       {lines: []gateLine{plain, names(stood(3, 9))}, late: inRoom + 7*time.Second, to: 1, rows: read(9), held: held(12), stands: true},
		"evicted again where it last said, later":                      {lines: []gateLine{plain, names(stood(3, 9))}, late: after + 7*time.Second, to: 1, rows: read(9), held: held(12), gave: true, stands: true},
		"readmitted":        {lines: []gateLine{evicted, back}, to: 1, rows: read(1), held: held(1)},
		"nobody evicted it": {lines: []gateLine{plain}, to: 1, held: held(1)},
		"a record read since, and an eviction asked for": {lines: []gateLine{evicted, plain}, to: 2, rows: read(1), held: held(2), asked: true, gave: true, stands: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := gateLogLate(tc.late, tc.lines...)
			log.forget(tc.lost...)
			var on statelog.StandingLog = log
			if tc.asked {
				on = statelog.Evicting(log, []string{"node-b"})
			}
			s := standingsOn(t, evictionsProbe{rows: tc.rows}, on, rowsAt(t, uint64(tc.to), reanchorCreated, tc.to).Reader())
			gave, stands, err := s.EvictedForGood(t.Context(), "node-b",
				statelog.Position{Stream: probeStream, Generation: tc.held.Generation, Seq: tc.held.Seq}, tc.held)
			if err != nil || gave != tc.gave || stands != tc.stands {
				t.Errorf("the eviction gave the rows up: %v, and is in force: %v (%v), want %v and %v", gave, stands, err, tc.gave, tc.stands)
			}
		})
	}
}
