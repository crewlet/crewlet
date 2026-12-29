package statelog

import "testing"

// ONLY A RECORD FROM BEFORE A DECIDED LOSS IS ASKED WHAT IT BUILDS ON. One written since was decided from the
// rows that went on, so a row it doesn't find is the applier's own mistake, and leaving it out would hide that.
//
// Mutations: ask about a record of the generation that was opened, too; ask after a reanchor that lost nothing;
// name the oldest reanchor.
func TestOnlyWhatWasWrittenBeforeALossIsAskedWhatItBuildsOn(t *testing.T) {
	t.Parallel()
	nothing := reanchorRow{opened: 3, from: 2, held: HeldRecord{Generation: 2}, openerSeq: 30}
	for name, tc := range map[string]struct {
		rows   reanchorRows
		gen    uint32
		opened uint32
	}{
		"no reanchor":                       {nil, 0, 0},
		"one that lost nothing":             {reanchorRows{nothing}, 2, 0},
		"a restored log had more":           {reanchorRows{{opened: 1, lacked: 8, openerSeq: 9}}, 0, 1},
		"nothing lay before its record":     {reanchorRows{{opened: 1, lacked: 9, openerSeq: 9}}, 0, 0},
		"a trim had taken some":             {reanchorRows{{opened: 1, openerSeq: 9, missed: missedRecords{{From: 2, To: 4}}}}, 0, 1},
		"rows from before the one it is of": {reanchorRows{{opened: 2, from: 1, openerSeq: 9}, {opened: 1, openerSeq: 5}}, 1, 2},
		"written once it was decided":       {reanchorRows{{opened: 1, lacked: 8, openerSeq: 9}}, 1, 0},
		"decided before the last reanchor":  {reanchorRows{nothing, {opened: 2, lacked: 8, openerSeq: 9}}, 1, 2},
		"written between the two":           {reanchorRows{nothing, {opened: 2, lacked: 8, openerSeq: 9}}, 2, 0},
	} {
		if opened, lost := tc.rows.lostTo(tc.gen); opened != tc.opened || lost != (tc.opened > 0) {
			t.Errorf("%s: a record of generation %d was lost to %d (%v), want %d", name, tc.gen, opened, lost, tc.opened)
		}
	}
}
