package statelog_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE CHOICE OF ONE NODE IS SHOWN WHERE THIS NODE FINDS THAT A LOG LOST RECORDS,
// and only there: the register alone shows a busy peer past an end read before its
// row, and a stopped one within an end that others' barriers carried over it.
func TestTheReportSaysHowFarEachNodeReachesOnALogThatLostRecords(t *testing.T) {
	t.Parallel()
	const last = uint64(100)
	born, before := reportAt, reportAt.Add(-1000)
	finer := reportAt.Add(-time.Hour).Truncate(time.Second).Add(123_456_789)
	rewound := func(node string, seq uint64, diverged bool) *statelog.Rewind {
		return &statelog.Rewind{Self: "node-1", Node: node, Last: last, Diverged: diverged,
			Ahead: node == "node-1", At: statelog.Position{Stream: "S", Generation: 1, Seq: seq}}
	}
	stopped := func(cause statelog.StopCause) *statelog.Halt { return &statelog.Halt{Cause: cause} }
	at := func(seq uint64) coord.DomainPosition {
		return coord.DomainPosition{Generation: 1, Seq: seq, StreamCreatedAt: born}
	}
	otherwise := func(p coord.DomainPosition, change func(*coord.DomainPosition)) coord.DomainPosition {
		change(&p)
		return p
	}
	had := func(p coord.DomainPosition, seq uint64) coord.DomainPosition {
		p.CheckpointStoredAt = reportAt.Add(time.Duration(p.Seq) * time.Second)
		p.Stood = coord.StoodIn{StreamCreatedAt: born, Generation: 1, Seq: seq, StoredAt: reportAt.Add(time.Duration(seq) * time.Second)}
		return p
	}
	for name, tc := range map[string]struct {
		inputs func(*statelog.DomainInputs)
		rows   map[string]coord.DomainPosition
		want   []string
	}{
		"no verdict, whatever the register shows": {func(*statelog.DomainInputs) {},
			map[string]coord.DomainPosition{"node-1": at(100), "node-2": at(103)}, nil},
		"this node past the end": {func(d *statelog.DomainInputs) { d.Rewound = rewound("node-1", 107, false) },
			map[string]coord.DomainPosition{"node-1": at(107), "node-2": at(104), "node-3": at(99)},
			[]string{"node-1 107 past_end furthest", "node-2 104 past_end", "node-3 99 within"}},
		"a peer whose checkpoint the end has passed": {
			func(d *statelog.DomainInputs) { d.Rewound = rewound("node-2", 98, true) },
			map[string]coord.DomainPosition{"node-1": at(100), "node-2": at(98)},
			[]string{"node-1 100 within", "node-2 98 other_history furthest"}},
		"a peer past the end when it was found, and the log has grown past it since": {
			func(d *statelog.DomainInputs) { d.Rewound = rewound("node-2", 98, false) },
			map[string]coord.DomainPosition{"node-1": at(100), "node-2": at(98)},
			[]string{"node-1 100 within", "node-2 98 past_end furthest"}},
		"two as far name the lower id": {func(d *statelog.DomainInputs) { d.Rewound = rewound("node-2", 107, false) },
			map[string]coord.DomainPosition{"node-1": at(9), "node-3": at(107), "node-2": at(107)},
			[]string{"node-1 9 within", "node-2 107 past_end furthest", "node-3 107 past_end"}},
		"this node diverged, before its row says so": {
			func(d *statelog.DomainInputs) { d.Stopped = stopped(statelog.StopDiverged) },
			map[string]coord.DomainPosition{"node-1": at(90), "node-2": at(100)},
			[]string{"node-1 90 other_history furthest", "node-2 100 within"}},
		"a log built again": {func(d *statelog.DomainInputs) { d.Stopped = stopped(statelog.StopRecreated) },
			map[string]coord.DomainPosition{
				"node-1": otherwise(at(900), func(p *coord.DomainPosition) { p.StreamCreatedAt = before }),
				"node-2": otherwise(at(950), func(p *coord.DomainPosition) { p.StreamCreatedAt = before }),
				"node-3": at(4)},
			[]string{"node-1 900 other_stream", "node-2 950 other_stream furthest", "node-3 4 within"}},
		"a log built again, one row keeping the instant to the microsecond": {
			func(d *statelog.DomainInputs) { d.Stopped = stopped(statelog.StopRecreated) },
			map[string]coord.DomainPosition{
				"node-1": otherwise(at(900), func(p *coord.DomainPosition) { p.StreamCreatedAt = finer.Truncate(time.Microsecond) }),
				"node-2": otherwise(at(950), func(p *coord.DomainPosition) { p.StreamCreatedAt = finer })},
			[]string{"node-1 900 other_stream", "node-2 950 other_stream furthest"}},
		"another stop says nothing of the log": {
			func(d *statelog.DomainInputs) { d.Stopped = stopped(statelog.StopHole) },
			map[string]coord.DomainPosition{"node-1": at(107)}, nil},
		"neither an evicted node nor one at another generation is a choice": {
			func(d *statelog.DomainInputs) {
				d.Rewound = rewound("node-1", 107, false)
				d.Tombstones = []statelog.Tombstone{{NodeID: "node-2", At: reportAt}}
			},
			map[string]coord.DomainPosition{"node-1": at(107), "node-2": at(200),
				"node-3": otherwise(at(300), func(p *coord.DomainPosition) { p.Generation = 2 })},
			[]string{"node-1 107 past_end furthest"}},
		"nobody is the furthest where a node had read further": {
			func(d *statelog.DomainInputs) { d.Rewound = rewound("node-1", 107, false) },
			map[string]coord.DomainPosition{"node-1": at(107), "node-2": had(at(99), 112)},
			[]string{"node-1 107 past_end", "node-2 99 within read 112"}},
		"nor where one that can't say how far its rows go had": {
			func(d *statelog.DomainInputs) { d.Rewound = rewound("node-1", 107, false) },
			map[string]coord.DomainPosition{"node-1": at(107), "node-2": {Unplaced: true, Stood: had(at(99), 112).Stood}},
			[]string{"node-1 107 past_end"}},
		"whose own rows are no choice": {
			func(d *statelog.DomainInputs) { d.Rewound = rewound("node-1", 107, false) },
			map[string]coord.DomainPosition{"node-1": at(107), "node-2": {Unplaced: true, Stood: had(at(99), 99).Stood}},
			[]string{"node-1 107 past_end furthest"}},
		"nor on a log that nobody re-anchored, where its 0 is a generation": {
			func(d *statelog.DomainInputs) { d.Generation, d.Rewound = 0, rewound("node-1", 107, false) },
			map[string]coord.DomainPosition{"node-1": otherwise(at(107), func(p *coord.DomainPosition) { p.Generation = 0 }),
				"node-2": {Unplaced: true, LogDiverged: true}},
			[]string{"node-1 107 past_end furthest"}},
		"one whose rows reach as far is": {func(d *statelog.DomainInputs) { d.Rewound = rewound("node-1", 107, false) },
			map[string]coord.DomainPosition{"node-1": at(107), "node-2": had(at(99), 107), "node-3": had(at(104), 104)},
			[]string{"node-1 107 past_end furthest", "node-2 99 within read 107", "node-3 104 past_end"}},
		"what a reanchor went past is no longer read": {
			func(d *statelog.DomainInputs) { d.Rewound = rewound("node-1", 107, false) },
			map[string]coord.DomainPosition{"node-1": at(107),
				"node-2": otherwise(had(at(99), 112), func(p *coord.DomainPosition) { p.Stood.Generation = 0 })},
			[]string{"node-1 107 past_end furthest", "node-2 99 within"}},
		"a log each node re-anchors for itself": {func(d *statelog.DomainInputs) {
			d.Rewound, d.Replay = rewound("node-1", 107, false), statelog.ReplayCompacted
		}, map[string]coord.DomainPosition{"node-1": at(107)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := healthyDomain("tracker", true)
			d.Generation, d.LastSeq, d.Replay = 1, last, statelog.ReplayStrict
			tc.inputs(&d)
			in := statelog.ReportInputs{NodeID: "node-1", At: reportAt, RegisterReadable: true,
				Domains: []statelog.DomainInputs{d}}
			for node, pos := range tc.rows {
				in.Register = append(in.Register, coord.NodePositions{NodeID: node, At: reportAt,
					Domains: map[string]coord.DomainPosition{"tracker": pos}})
			}
			var got []string
			for _, r := range statelog.NewReport(in).Domains[0].LostRecords {
				line := fmt.Sprintf("%s %d %s", r.NodeID, r.Seq, r.Rows)
				if r.Furthest {
					line += " furthest"
				}
				if r.Read > 0 {
					line += fmt.Sprintf(" read %d", r.Read)
				}
				got = append(got, line)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the report says %v, want %v", got, tc.want)
			}
		})
	}
}

// NOBODY IS THE FURTHEST BESIDE A NODE WHOSE ROW CAN'T BE READ, which may reach further: it is listed as that, until it is evicted.
//
// Mutations: name the furthest of the others; leave the node out, or the whole list where no other holds what was lost; list it once
// it is evicted.
func TestNobodyReachesFurthestBesideANodeWhoseRowCantBeRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		evicted []statelog.Tombstone
		alone   bool // whether the loss shows by what its row last said, and by no other
		want    []statelog.RowsReach
	}{
		"it counts": {want: []statelog.RowsReach{{NodeID: "node-1", Seq: 107, Rows: statelog.RowsPastEnd},
			{NodeID: "node-2", Rows: statelog.RowsUnread}, {NodeID: "node-3", Seq: 99, Rows: statelog.RowsWithin}}},
		"it is evicted": {evicted: []statelog.Tombstone{{NodeID: "node-2", At: reportAt}},
			want: []statelog.RowsReach{{NodeID: "node-1", Seq: 107, Rows: statelog.RowsPastEnd, Furthest: true},
				{NodeID: "node-3", Seq: 99, Rows: statelog.RowsWithin}}},
		"it alone holds what the log lost": {alone: true, want: []statelog.RowsReach{{NodeID: "node-1", Seq: 97, Rows: statelog.RowsWithin},
			{NodeID: "node-2", Rows: statelog.RowsUnread}, {NodeID: "node-3", Seq: 99, Rows: statelog.RowsWithin}}},
		"it alone did, and is evicted": {alone: true, evicted: []statelog.Tombstone{{NodeID: "node-2", At: reportAt}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := healthyDomain("tracker", true)
			d.Generation, d.LastSeq, d.Replay, d.Tombstones = 1, 100, statelog.ReplayStrict, tc.evicted
			d.Rewound = &statelog.Rewind{Self: "node-1", Node: "node-1", Last: 100, Ahead: true,
				At: statelog.Position{Stream: "S", Generation: 1, Seq: 107}}
			in := statelog.ReportInputs{NodeID: "node-1", At: reportAt, RegisterReadable: true, Unread: []string{"node-2"},
				Domains: []statelog.DomainInputs{d}}
			own := uint64(107)
			if tc.alone {
				own = 97
				in.Domains[0].Rewound = &statelog.Rewind{Self: "node-1", Node: "node-2", Last: 100,
					At: statelog.Position{Stream: "S", Generation: 1, Seq: 107}}
			}
			for node, seq := range map[string]uint64{"node-1": own, "node-3": 99} {
				in.Register = append(in.Register, coord.NodePositions{NodeID: node, At: reportAt, Domains: map[string]coord.DomainPosition{
					"tracker": {Generation: 1, Seq: seq, StreamCreatedAt: reportAt}}})
			}
			if got := statelog.NewReport(in).Domains[0].LostRecords; !slices.Equal(got, tc.want) {
				t.Errorf("the report says %+v, want %+v", got, tc.want)
			}
		})
	}
}
