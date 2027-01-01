package statelog

import (
	"cmp"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// RowsStanding is how one node's rows stand to a log that lost records.
type RowsStanding string

const (
	// RowsWithin is a log that holds what the rows were applied from.
	RowsWithin RowsStanding = "within"

	// RowsPastEnd is a log that ends below them, as after a broker restored
	// from an older copy.
	RowsPastEnd RowsStanding = "past_end"

	// RowsOtherHistory is a log that holds another record at their checkpoint.
	RowsOtherHistory RowsStanding = "other_history"

	// RowsOtherStream is a log whose stream was deleted and built again.
	RowsOtherStream RowsStanding = "other_stream"

	// RowsUnread is a node whose row in the register can't be read, so nobody can say how far its rows reach.
	RowsUnread RowsStanding = "unread"
)

// RowsStandings is every [RowsStanding] this build names.
func RowsStandings() []RowsStanding {
	return []RowsStanding{RowsWithin, RowsPastEnd, RowsOtherHistory, RowsOtherStream, RowsUnread}
}

// Valid reports whether s is one of them.
func (s RowsStanding) Valid() bool { return slices.Contains(RowsStandings(), s) }

// RowsReach is how far one node's rows reach on a log that lost records some
// node's rows hold. Furthest marks the one that reaches furthest of those that
// hold them: re-anchoring any other gives up what only it holds. Nobody is while a
// node stands [RowsUnread], since that one may reach further.
type RowsReach struct {
	NodeID   string       `json:"node_id"`
	Seq      uint64       `json:"seq"`
	Rows     RowsStanding `json:"rows"`
	Furthest bool         `json:"furthest"`

	// Read is how far the node had read where its rows end below that now, as after its database was replaced. A
	// SNAPSHOT OF ITS OWN MAY HOLD THAT, so nobody is Furthest who reaches less.
	Read uint64 `json:"read,omitempty"` //wiregate:absent-is-zero a node whose rows hold all it had read
}

// reach is one node's checkpoint, as whose rows reach furthest is decided.
type reach struct {
	node string
	seq  uint64
}

// further reports whether r's rows reach further than than's, and of two as far
// the lower id's, so every node and every surface names the same one.
func (r reach) further(than reach) bool {
	return r.seq > than.seq || r.seq == than.seq && r.node < than.node
}

// Further is whether t's peer reaches further than than's.
func (t Truncation) Further(than Truncation) bool {
	return reach{t.Peer, t.Seq}.further(reach{than.Peer, than.Seq})
}

// lostRecords is how far each node's rows reach on d's log, by node, while this
// node's own verdict is that the log lost records ([Runner.Rewound], or a halt
// over a rebuilt or a diverged one); nil otherwise.
//
// THE VERDICT DECIDES, never the register alone: a busy peer's row is read after
// the log's end and stands past it, and one that is down stands within an end the
// others' barriers carried over it. An evicted node, one at another generation and
// a log each node re-anchors for itself have no part in the choice.
func (in ReportInputs) lostRecords(d DomainInputs) []RowsReach {
	rebuilt := d.Stopped != nil && d.Stopped.Cause == StopRecreated
	diverged := d.Stopped != nil && d.Stopped.Cause == StopDiverged
	if d.Replay == ReplayCompacted || !d.StreamReadable || d.Rewound == nil && !rebuilt && !diverged {
		return nil
	}
	var own coord.DomainPosition
	for _, row := range in.Register {
		if row.NodeID == in.NodeID {
			own = row.Domains[d.Domain]
		}
	}
	var out []RowsReach
	first, read := -1, uint64(0)
	for _, row := range in.Register {
		at, runs := row.Domains[d.Domain]
		if s := at.Stood; at.Unplaced && s.Generation == d.Generation && SameRecord(s.StreamCreatedAt, own.StreamCreatedAt) {
			read = max(read, s.Seq) // its rows are nobody's choice, and a snapshot of its own may hold that much
		}
		if at = at.Judged(); at.Unplaced {
			continue
		}
		if !runs || at.Generation != d.Generation || slices.ContainsFunc(d.Tombstones,
			func(t Tombstone) bool { return t.NodeID == row.NodeID }) {
			continue
		}
		node := RowsReach{NodeID: row.NodeID, Seq: at.Seq, Rows: RowsWithin}
		switch found := d.Rewound != nil && d.Rewound.Node == row.NodeID; {
		case rebuilt:
			// A row keeps the instant to the microsecond, a running node the broker's own.
			if IdentityOf(at.StreamCreatedAt, own.StreamCreatedAt, true) == StreamSame {
				node.Rows = RowsOtherStream
			}
		case at.LogDiverged || found && d.Rewound.Diverged || diverged && row.NodeID == in.NodeID:
			node.Rows = RowsOtherHistory
		case found || pastEnd(at.Seq, d.LastSeq):
			node.Rows = RowsPastEnd
		}
		if s := at.Stood; s.Generation == at.Generation && s.Seq > at.Seq &&
			(at.Seq == 0 || SameRecord(s.StreamCreatedAt, at.StreamCreatedAt)) {
			node.Read = at.Stood.Seq
			read = max(read, node.Read)
		}
		out = append(out, node)
		if node.Rows != RowsWithin && (first < 0 ||
			reach{node.NodeID, node.Seq}.further(reach{out[first].NodeID, out[first].Seq})) {
			first = len(out) - 1
		}
	}
	unread := false
	for _, id := range in.Unread {
		if !slices.ContainsFunc(d.Tombstones, func(t Tombstone) bool { return t.NodeID == id }) {
			out, unread = append(out, RowsReach{NodeID: id, Rows: RowsUnread}), true
		}
	}
	switch {
	case unread: // It may be the one that holds what the log lost, by what its row last said even the only one.
	case first < 0:
		return nil
	default:
		out[first].Furthest = out[first].Seq >= read
	}
	slices.SortFunc(out, func(a, b RowsReach) int { return cmp.Compare(a.NodeID, b.NodeID) })
	return out
}
