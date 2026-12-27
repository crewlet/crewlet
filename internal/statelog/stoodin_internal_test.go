package statelog

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

func atHour(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }

// WHERE A NODE STOOD MOVES ONLY FORWARD on one stream, and gives way to a generation of a new one, never to a
// new one that the node only reads.
func TestWhereANodeStoodMovesOnlyForward(t *testing.T) {
	t.Parallel()
	live, gone := atHour(1), atHour(2)
	at := func(gen uint32, opened int) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: live, Generation: gen, Seq: 3, StoredAt: atHour(opened)}
	}
	read := func(seq uint64) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: live, Seq: seq, StoredAt: atHour(int(seq))}
	}
	other := at(9, 9)
	other.StreamCreatedAt = gone
	for name, tc := range map[string]struct{ was, now, want coord.StoodIn }{
		"none yet":                       {},
		"its first":                      {now: at(1, 5), want: at(1, 5)},
		"the next":                       {was: at(1, 5), now: at(2, 6), want: at(2, 6)},
		"an older copy":                  {was: at(2, 6), now: at(1, 5), want: at(2, 6)},
		"an empty database":              {was: at(2, 6), want: at(2, 6)},
		"the same number, opened later":  {was: at(2, 6), now: at(2, 8), want: at(2, 8)},
		"the same number, opened before": {was: at(2, 8), now: at(2, 6), want: at(2, 8)},
		"a new log":                      {was: other, want: other},
		"a new log, no generation open":  {was: other, now: read(7), want: other},
		"a new log's first":              {was: other, now: at(1, 5), want: at(1, 5)},
		"rows still of the deleted log":  {was: at(1, 5), now: other, want: at(1, 5)},
		"its first record":               {now: read(1), want: read(1)},
		"further in generation 0":        {was: read(1), now: read(7), want: read(7)},
		"behind in generation 0":         {was: read(7), now: read(1), want: read(7)},
		"the first after generation 0":   {was: read(7), now: at(1, 5), want: at(1, 5)},
	} {
		if got := StoodSince(tc.was, tc.now, live); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// stoodLog is a log by when each record was stored.
type stoodLog map[uint64]time.Time

func (l stoodLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	at, held := l[seq]
	return "", nil, at, held, nil
}

// A NODE STOOD IN A GENERATION BY A RECORD OF IT THAT THE LOG HOLDS, at the one that opened it or past it, whatever
// the clock of the broker that stored it said. A restore gives its number out again, and a log built again starts
// at the first: only where a restore took that record does its instant say which of two it was.
//
// Mutations: go by the number alone; leave out which log it was; go by the instant alone; by the record alone.
func TestANodeStoodOnlyInTheGenerationThatThisRecordOpened(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return live.Add(time.Duration(h) * time.Hour) }
	rec := openedGeneration{gen: 2, seq: 5, stored: at(5)}
	log := stoodLog{4: at(4), 5: at(5), 6: at(3), 7: at(7)}
	for name, tc := range map[string]struct {
		stood coord.StoodIn
		want  bool
	}{
		"nowhere":                       {},
		"at its record":                 {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 5, StoredAt: at(5)}, true},
		"past it":                       {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 7, StoredAt: at(7)}, true},
		"past it, by a clock behind":    {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 6, StoredAt: at(3)}, true},
		"past it, taken by a restore":   {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 8, StoredAt: at(8)}, true},
		"in another generation":         {coord.StoodIn{StreamCreatedAt: live, Generation: 1, Seq: 8, StoredAt: at(8)}, false},
		"below it, of one a trim ended": {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 4, StoredAt: at(8)}, false},
		"in one a restore took":         {coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 8, StoredAt: at(4)}, false},
		"on the log that was deleted":   {coord.StoodIn{StreamCreatedAt: at(-9), Generation: 2, Seq: 8, StoredAt: at(8)}, false},
	} {
		if got, err := stoodAt(t.Context(), log, tc.stood, rec, live); err != nil || got != tc.want {
			t.Errorf("%s: stood there %v (%v), want %v", name, got, err, tc.want)
		}
	}
}

// WHAT THE REGISTER READS BACK NAMES THE SAME LOG AND THE SAME RECORD, though the broker's instants have nanoseconds and
// the row keeps microseconds. Taken for another log's, the node's number would be given out again, and what it had read
// be asked about though the log holds it.
//
// Mutations: store either instant to the millisecond; compare the log's as it is.
func TestAStoredPlaceNamesTheBrokersOwnInstants(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 1, 1, 0, 0, 0, 123_456_789, time.UTC)
	opened, read := live.Add(time.Hour+111), live.Add(2*time.Hour+222)
	raw, err := json.Marshal(coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 7, StoredAt: read})
	if err != nil {
		t.Fatal(err)
	}
	var stood coord.StoodIn
	if err := json.Unmarshal(raw, &stood); err != nil || stood.StreamCreatedAt.Equal(live) || stood.StoredAt.Equal(read) {
		t.Fatalf("the premise: read back it is %+v (%v), want its instants cut", stood, err)
	}
	if used := NumberUsed(time.Time{}, 0, stood, live); used != 2 {
		t.Errorf("the highest number used is %d, want the 2 it stood in", used)
	}
	// By the record it names, on the log as it is; the one that opened the generation is said to be later, so the clock
	// answers no.
	there, err := stoodAt(t.Context(), stoodLog{5: opened, 7: read}, stood, openedGeneration{gen: 2, seq: 5, stored: read.Add(time.Hour)}, live)
	if err != nil || !there {
		t.Errorf("stood there %v (%v), want it known by its very record", there, err)
	}
	next := coord.StoodIn{StreamCreatedAt: live, Generation: 2, Seq: 8, StoredAt: read.Add(time.Second)}
	if got := StoodSince(stood, next, live); got != next {
		t.Errorf("a record later it is at %+v, want %+v", got, next)
	}
}
