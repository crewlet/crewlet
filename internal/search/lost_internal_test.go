package search

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHICH RECORD THE LOG HOLDS OF A ROW'S SUBJECT DECIDES WHETHER IT LOST THE ROW'S. The
// node applied the log to 60; the copy brought back ends at 40; the fleet has written on
// from 41 since, so the node follows it from there and its rows of 41 to 60 are lost
// although the log holds records at those sequences.
func TestARowIsLostWhereTheLogHoldsNoRecordOfIt(t *testing.T) {
	t.Parallel()
	subject := Subject{Source: SourcePage, ID: "p"}
	for name, tc := range map[string]struct {
		generation    uint32
		seq, followed uint64
		newest        uint64
		want          standing
	}{
		"the log holds its record":                          {seq: 30, followed: 41, newest: 30, want: rowKept},
		"its record is in the lost tail":                    {seq: 50, followed: 41, want: rowLost},
		"the lost tail, over an older record of it":         {seq: 50, followed: 41, newest: 20, want: rowLost},
		"it was written again since, below its sequence":    {seq: 50, followed: 41, newest: 45, want: rowKept},
		"nothing of it is left below where the log goes on": {seq: 30, followed: 41, want: rowGone},
		"an older record of it, a restore before the last":  {seq: 30, followed: 41, newest: 20, want: rowLost},
		"where the log goes on is not known":                {seq: 50, want: rowGone},
		"not known, over an older record":                   {seq: 50, newest: 20, want: rowLost},
		"the log's own generation wrote it":                 {generation: 1, seq: 50, followed: 41, want: rowKept},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := comparison{at: 1, followed: tc.followed, newest: map[string]uint64{}}
			if tc.newest > 0 {
				c.newest[logSubject(subject)] = tc.newest
			}
			at := statelog.Position{Generation: tc.generation, Seq: tc.seq}
			if got := c.of(subject, at.Packed()); got != tc.want {
				t.Errorf("a row of %s stands at %d, want %d", at, got, tc.want)
			}
		})
	}
}

// A RECORD RETENTION REMOVED IS NOT LOST: it is in a snapshot, or older than the log
// keeps anything.
func TestARowRetentionRemovedIsNotLost(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	c := comparison{at: 1, now: now}
	row := statelog.Position{Seq: 30}.Packed()
	for name, tc := range map[string]struct {
		written time.Time
		removed uint64
		want    bool
	}{
		"below what the trim removed": {now, 31, true},
		"the first the trim left":     {now, 30, false},
		"no trim removed any":         {now, 0, false},
		"as old as the log keeps":     {now.Add(-VectorLogMaxAge), 0, true},
		"a second younger":            {now.Add(time.Second - VectorLogMaxAge), 0, false},
	} {
		if got := c.trimmed(row, tc.written, tc.removed); got != tc.want {
			t.Errorf("%s: trimmed %v, want %v", name, got, tc.want)
		}
	}
}
