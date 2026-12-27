package statelog

import (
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
