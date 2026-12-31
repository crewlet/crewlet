package statelog

import "testing"

// WHAT A GENERATION SKIPPED STAYS TRUE ONCE THE LOG LOST ITS RECORD, for whoever opened the next one over it. Whether this log's
// generation of that number is the same nobody can say then, nor anything by one that nothing here was opened over.
//
// Mutations: leave out a reanchor whose record the log lost; take one that nothing was opened over for this history's; take the
// number of a lost one for this log's.
func TestALostGenerationStillTellsWhatItSkipped(t *testing.T) {
	t.Parallel()
	const lost = 9 // where such a row ends
	for name, tc := range map[string]struct {
		rows       reanchorRows
		gen, stood uint32
		left       bool
		known      bool
	}{
		"its record is there":                 {rows: reanchorRows{{opened: 5, from: 4}, {opened: 4, from: 2}}, gen: 5, stood: 3, left: true, known: true},
		"the log lost it":                     {rows: reanchorRows{{opened: 5, from: 4}, {opened: 4, from: 2, end: lost}}, gen: 5, stood: 3, left: true, known: true},
		"and the one before it":               {rows: reanchorRows{{opened: 5, from: 4}, {opened: 4, from: 3, end: lost}, {opened: 3, from: 1, end: lost}}, gen: 5, stood: 2, left: true, known: true},
		"it's asked about the lost one's own": {rows: reanchorRows{{opened: 5, from: 4}, {opened: 4, from: 2, end: lost}}, gen: 5, stood: 2},
		"nothing was opened over it":          {rows: reanchorRows{{opened: 4, from: 2, end: lost}, {opened: 2, from: 1}}, gen: 5, stood: 3},
		"the rows come in any order":          {rows: reanchorRows{{opened: 4, from: 2, end: lost}, {opened: 5, from: 4}}, gen: 5, stood: 3, left: true, known: true},
		"it was opened over that one":         {rows: reanchorRows{{opened: 5, from: 4}, {opened: 4, from: 2, end: lost}}, gen: 5, stood: 4, known: true},
	} {
		if left, known := (ReadmissionBound{Openings: tc.rows.openings(tc.gen)}).stoodAt(tc.stood); left != tc.left || known != tc.known {
			t.Errorf("where %s: generation %d was left %v, known %v, want %v, %v", name, tc.stood, left, known, tc.left, tc.known)
		}
	}
}
