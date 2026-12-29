package statelog

import (
	"testing"
	"time"
)

// ONLY A RECORD FROM BEFORE A DECIDED LOSS IS ASKED WHAT IT BUILDS ON. One written since was decided from the
// rows that went on, so a row it doesn't find is the applier's own mistake, and leaving it out would hide that.
//
// Mutations: ask about a record of the generation that was opened, too; ask after a reanchor that lost nothing; go by
// the generation's number alone where the rows are of another log.
func TestOnlyWhatWasWrittenBeforeALossIsAskedWhatItBuildsOn(t *testing.T) {
	t.Parallel()
	live := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	held := func(created time.Time) reanchorRow {
		return reanchorRow{opened: 3, from: 2, held: HeldRecord{StreamCreatedAt: created, Generation: 2}, openerSeq: 30}
	}
	nothing, anew := held(live), reanchorRow{opened: 2, held: HeldRecord{StreamCreatedAt: live.Add(-time.Hour), Generation: 2}, openerSeq: 9}
	for name, tc := range map[string]struct {
		rows reanchorRows
		gen  uint32
		lost bool
	}{
		"no reanchor":                       {nil, 0, false},
		"one that lost nothing":             {reanchorRows{nothing}, 2, false},
		"a restored log had more":           {reanchorRows{{opened: 1, lacked: 8, openerSeq: 9}}, 0, true},
		"nothing lay before its record":     {reanchorRows{{opened: 1, lacked: 9, openerSeq: 9}}, 0, false},
		"a trim had taken some":             {reanchorRows{{opened: 1, openerSeq: 9, missed: missedRecords{{From: 2, To: 4}}}}, 0, true},
		"rows from before the one it is of": {reanchorRows{{opened: 2, from: 1, openerSeq: 9}, {opened: 1, openerSeq: 5}}, 1, true},
		"written once it was decided":       {reanchorRows{{opened: 1, lacked: 8, openerSeq: 9}}, 1, false},
		"decided before the last reanchor":  {reanchorRows{nothing, {opened: 2, lacked: 8, openerSeq: 9}}, 1, true},
		"rows of an earlier log":            {reanchorRows{held(live.Add(-time.Hour)), {opened: 2, openerSeq: 9}}, 1, true},
		"a log built again":                 {reanchorRows{anew}, 1, false},
		"one that lost nothing after that":  {reanchorRows{nothing, anew}, 2, false},
		"written between the two":           {reanchorRows{nothing, {opened: 2, lacked: 8, openerSeq: 9}}, 2, false},
	} {
		if lost := tc.rows.lostTo(tc.gen, live); lost != tc.lost {
			t.Errorf("%s: a record of generation %d is asked %v, want %v", name, tc.gen, lost, tc.lost)
		}
	}
}
