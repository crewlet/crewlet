package iamdomain_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// TWO NODES' POSITIONS ORDER ONLY WITHIN ONE LOG. A log made anew counts from 1
// again, so a higher number on another log proves nothing about a revocation,
// except past an operator's reanchor, whose generation makes every position
// before it stale. A copy that cannot name its log is unknown, never at zero: it
// covers nothing and nothing covers it, while a copy that has applied nothing of
// a log it can name is covered by any. Mutation: compare the positions alone and
// "another log, further on" covers.
func TestAPositionCoversAnotherOnlyOnOneLog(t *testing.T) {
	t.Parallel()
	log, remade := time.Unix(1000, 0).UTC(), time.Unix(2000, 0).UTC()
	on := func(keyedTo time.Time, generation uint32, seq uint64) iamdomain.Through {
		return iamdomain.Through{KeyedTo: keyedTo, At: statelog.Position{
			Stream: iamdomain.Domain{}.Stream().Name, Generation: generation, Seq: seq}}
	}
	for name, tc := range map[string]struct {
		rows, earlier iamdomain.Through
		want          bool
	}{
		"the same position":                       {on(log, 1, 40), on(log, 1, 40), true},
		"further on":                              {on(log, 1, 41), on(log, 1, 40), true},
		"one record short":                        {on(log, 1, 39), on(log, 1, 40), false},
		"another log, further on":                 {on(remade, 1, 900), on(log, 1, 40), false},
		"past a reanchor, on a log made anew":     {on(remade, 2, 3), on(log, 1, 40), true},
		"before the reanchor this node was past":  {on(log, 1, 900), on(remade, 2, 3), false},
		"rows that applied nothing, of one log":   {on(log, 1, 1), on(log, 1, 0), true},
		"earlier rows whose log is unknown":       {on(log, 1, 41), on(time.Time{}, 0, 0), false},
		"rows whose own log is unknown":           {on(time.Time{}, 1, 41), on(log, 1, 40), false},
		"unknown, and a later generation claimed": {on(time.Time{}, 2, 41), on(log, 1, 40), false},
	} {
		if got := tc.rows.Covers(tc.earlier); got != tc.want {
			t.Errorf("%s: covers = %v, want %v", name, got, tc.want)
		}
	}
}

// ROWS ARE BEHIND ONLY WHAT APPLYING MORE BRINGS THEM TO: further on their own
// log, or a later generation. Two logs of one generation are not ordered, so
// rows on one are never waited for, nor passed over, for the other's sake.
// Mutation: answer !Covers and "another log" and "unknown" are behind.
func TestRowsAreBehindOnlyWhatMoreOfTheirLogHolds(t *testing.T) {
	t.Parallel()
	log, remade := time.Unix(1000, 0).UTC(), time.Unix(2000, 0).UTC()
	on := func(keyedTo time.Time, generation uint32, seq uint64) iamdomain.Through {
		return iamdomain.Through{KeyedTo: keyedTo, At: statelog.Position{
			Stream: iamdomain.Domain{}.Stream().Name, Generation: generation, Seq: seq}}
	}
	for name, tc := range map[string]struct {
		rows, later iamdomain.Through
		want        bool
	}{
		"one record short":     {on(log, 1, 39), on(log, 1, 40), true},
		"the same position":    {on(log, 1, 40), on(log, 1, 40), false},
		"further on":           {on(log, 1, 41), on(log, 1, 40), false},
		"before a reanchor":    {on(log, 1, 900), on(remade, 2, 3), true},
		"past the reanchor":    {on(remade, 2, 3), on(log, 1, 900), false},
		"another log, further": {on(log, 1, 40), on(remade, 1, 900), false},
		"rows unknown":         {on(time.Time{}, 1, 39), on(log, 1, 40), false},
		"the later unknown":    {on(log, 1, 39), on(time.Time{}, 1, 40), false},
	} {
		if got := tc.rows.Behind(tc.later); got != tc.want {
			t.Errorf("%s: behind = %v, want %v", name, got, tc.want)
		}
	}
	at := on(log, 3, 40)
	if got := iamdomain.ThroughOf(iam.RowsAt{Position: uint64(at.At.Packed()), Log: log}); got != at {
		t.Errorf("a principal's rows are %+v, want %+v", got, at)
	}
	if got := iamdomain.ThroughOf(iam.RowsAt{}); got.Known() {
		t.Errorf("a principal composed from no rows names %+v", got)
	}
}

// AN ANSWER MAY STAND AFTER ANOTHER on rows that cover the other's, or on another
// log's made later in the same generation: never on one made before, nor on rows
// whose log nobody can name. Mutation: take any other log for a later one.
func TestAnAnswerSupersedesOneFromALogMadeBefore(t *testing.T) {
	t.Parallel()
	log, remade := time.Unix(1000, 0).UTC(), time.Unix(2000, 0).UTC()
	on := func(keyedTo time.Time, generation uint32, seq uint64) iamdomain.Through {
		return iamdomain.Through{KeyedTo: keyedTo, At: statelog.Position{
			Stream: iamdomain.Domain{}.Stream().Name, Generation: generation, Seq: seq}}
	}
	for name, tc := range map[string]struct {
		rows, earlier iamdomain.Through
		want          bool
	}{
		"the same position":               {on(log, 1, 40), on(log, 1, 40), true},
		"one record short":                {on(log, 1, 39), on(log, 1, 40), false},
		"a log made since":                {on(remade, 1, 3), on(log, 1, 40), true},
		"a log made before":               {on(log, 1, 900), on(remade, 1, 3), false},
		"a later generation":              {on(log, 2, 3), on(remade, 1, 40), true},
		"made since, a generation behind": {on(remade, 1, 900), on(log, 2, 3), false},
		"rows unknown":                    {on(time.Time{}, 1, 41), on(log, 1, 40), false},
		"the earlier unknown":             {on(log, 1, 41), on(time.Time{}, 1, 40), false},
	} {
		if got := tc.rows.Supersedes(tc.earlier); got != tc.want {
			t.Errorf("%s: supersedes = %v, want %v", name, got, tc.want)
		}
	}
}
