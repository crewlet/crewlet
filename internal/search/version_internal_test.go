package search

import (
	"slices"
	"testing"
)

// EVERY OPERATION AND EVERY SUBJECT KIND BESIDE THE BASE FORMAT HAS ITS ROW, AND
// NOTHING ELSE DOES.
//
// A record names what its table ([versionedFields]) says it needs, so a kind or
// operation with no row would need nothing: an older build would refuse it as a
// writer fault on every redelivery, where the rolling upgrade's contract is that
// it defers it. A base-format member has no row: one for an embed would hold
// every vector back from every peer a build behind. The first member a later
// build adds fails here until it has its row.
func TestEveryKindBesideTheBaseFormatHasItsRow(t *testing.T) {
	t.Parallel()
	base := struct {
		ops     []Op
		sources []Source
	}{
		ops:     []Op{OpEmbed, OpForget, OpCentroids, OpReassign, OpMeasure},
		sources: []Source{SourcePage, SourceTask, IndexSource},
	}
	rows := map[string]bool{}
	for _, field := range versionedFields {
		rows[field.Equals] = true
	}
	for _, op := range Ops {
		_, named := rows[string(op)]
		if slices.Contains(base.ops, op) == named {
			t.Errorf("operation %q: base format = %v and a row = %v — every "+
				"operation beside the base format has a row, and no base one "+
				"does", op, slices.Contains(base.ops, op), named)
		}
	}
	for _, source := range append(append([]Source{}, Sources...), IndexSource) {
		_, named := rows[string(source)]
		if slices.Contains(base.sources, source) == named {
			t.Errorf("subject kind %q: base format = %v and a row = %v",
				source, slices.Contains(base.sources, source), named)
		}
	}

	// AND A RECORD NAMES WHAT IT CARRIES: nothing of the base format, and the index's name.
	for _, tc := range []struct {
		op     Op
		source Source
		rec    VectorRecord
		want   []string
	}{
		{OpEmbed, SourcePage, VectorRecord{}, nil},
		{OpForget, SourceTask, VectorRecord{}, nil},
		{OpCentroids, IndexSource, VectorRecord{Index: &IndexRecord{}}, nil},
		{OpReassign, IndexSource, VectorRecord{Reassign: &ReassignRecord{Name: "7-ab"}}, []string{"ReassignRecord.Name"}},
		{OpMeasure, IndexSource, VectorRecord{Measure: &MeasureRecord{Name: "7-ab"}}, []string{"MeasureRecord.Name"}},
	} {
		tc.rec.RecordEnvelope = RecordEnvelope{Op: tc.op, Subject: Subject{Source: tc.source, ID: "base"}}
		body, err := tc.rec.marshal()
		if err != nil {
			t.Fatal(err)
		}
		if needs, err := versionedFields.Stamp(string(tc.op), body, nil, false); err != nil || !slices.Equal(needs, tc.want) {
			t.Errorf("a %s record on a %s needs %q (%v), want %q",
				tc.op, tc.source, needs, err, tc.want)
		}
	}
}
