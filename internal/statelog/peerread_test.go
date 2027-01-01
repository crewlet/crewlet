package statelog_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// storedLog is a log by when each record was stored.
type storedLog map[uint64]time.Time

func (l storedLog) At(_ context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	at, held := l[seq]
	return "", nil, at, held, nil
}

// A PEER'S LOST READING IS ASKED ABOUT only where neither its rows nor the log nor these rows hold it, and no reanchor
// decided about it: a node that just started, or reads on from a snapshot, stops nobody. Of one that can't say where its rows are, what a
// trim took is asked about too, since its rows may be all that holds it.
//
// Mutations: leave out each condition of [statelog.PeerReadBefore] in turn; take rows stored later for ones that hold it;
// leave out a damaged node, or what a trim took of its.
func TestAPeersLostReadingIsAskedAboutWhereNothingHoldsIt(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	own := h.runner.Committed().Generation
	live := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	gone, hour := live.Add(-time.Hour), func(n int) time.Time { return live.Add(time.Duration(n) * time.Hour) }
	log := storedLog{3: hour(3), 4: hour(4), 5: hour(5), 6: hour(6)} // begins at 3
	spec := specOf(probeDomain{})
	stood := func(created time.Time, gen uint32, seq uint64, stored time.Time) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: created, Generation: gen, Seq: seq, StoredAt: stored}
	}
	at := func(gen uint32, seq uint64, stored int) coord.StoodIn { return stood(live, own+gen, seq, hour(stored)) }
	row := func(rows, was coord.StoodIn) coord.DomainPosition {
		return coord.DomainPosition{StreamCreatedAt: rows.StreamCreatedAt, Generation: rows.Generation, Seq: rows.Seq,
			CheckpointStoredAt: rows.StoredAt, Stood: was, SnapshotGeneration: own, SnapshotSeq: 8}
	}
	on := func(gen uint32) statelog.ReanchorInputs {
		return statelog.ReanchorInputs{Node: "node-a", Stream: spec.Name, ClaimsIdentity: true, StreamCreatedAt: live,
			KeyedTo: live, FirstSeq: 3, LastSeq: 6, Generation: own + gen, Position: 7}
	}
	damaged := func(was coord.StoodIn) coord.DomainPosition {
		return coord.DomainPosition{Unplaced: true, Stood: was, SnapshotGeneration: own, SnapshotSeq: 8}
	}
	usage, over, unplaced := on(0), on(0), on(0)
	usage.ClaimsIdentity = false
	unplaced.Generation = 0
	over.Followed = &statelog.Followed{Generation: own + 1}
	for name, c := range map[string]struct {
		in   statelog.ReanchorInputs
		at   coord.DomainPosition
		asks bool
	}{
		"a build that doesn't say":             {on(0), row(at(0, 4, 4), coord.StoodIn{}), false},
		"such a build, before any reanchor":    {unplaced, row(stood(live, 0, 4, hour(4)), coord.StoodIn{}), false},
		"its rows hold it":                     {on(0), row(at(0, 12, 12), at(0, 12, 12)), false},
		"they do, and a barrier past it":       {on(0), row(at(0, 14, 14), at(0, 12, 12)), false},
		"it reads on, and the log holds it":    {on(0), row(at(0, 4, 4), at(0, 6, 6)), false},
		"a trim took it":                       {on(0), row(at(0, 1, 1), at(0, 2, 2)), false},
		"it's damaged, and had read past it":   {on(0), damaged(at(0, 12, 12)), true},
		"it is, and a trim took it":            {on(0), damaged(at(0, 2, 2)), true},
		"it is, and the log holds it":          {on(0), damaged(at(0, 6, 6)), false},
		"it is, and these rows hold it":        {on(0), damaged(stood(live, own, 2, probeStoredAt(2))), false},
		"these rows went through it":           {on(0), row(stood(live, own, 1, probeStoredAt(1)), stood(live, own, 3, probeStoredAt(3))), false},
		"past the log's end":                   {on(0), row(at(0, 4, 4), at(0, 12, 12)), true},
		"it read on past that by the log":      {on(0), row(at(0, 6, 6), at(0, 5, 4)), true},
		"another record is there":              {on(0), row(at(0, 6, 6), at(0, 5, 9)), true},
		"its rows are empty":                   {on(0), row(coord.StoodIn{}, at(0, 12, 12)), true},
		"its own reanchor went past it":        {on(0), row(at(1, 4, 4), at(0, 12, 12)), false},
		"these rows' reanchor did":             {on(1), row(at(0, 4, 4), at(0, 12, 12)), false},
		"the one that these rows go on in did": {over, row(at(0, 4, 4), at(0, 12, 12)), false},
		"of a log each node keeps for itself":  {usage, row(at(0, 4, 4), at(0, 12, 12)), false},
		"of a log that a reanchor followed":    {on(1), row(at(0, 4, 4), stood(gone, own, 12, hour(12))), false},
		"such a one, over rows of the old log": {on(1), row(stood(gone, own, 4, hour(4)), stood(gone, own, 12, hour(12))), false},
	} {
		lost, err := statelog.PeerReadBefore(t.Context(), probeDomain{}, spec, h.estate, log, c.in, "node-b", c.at)
		if err != nil || (lost != nil) != c.asks {
			t.Errorf("%s: it says %+v (%v), want a question: %v", name, lost, err, c.asks)
			continue
		}
		if c.asks && (lost.Node != "node-b" || lost.Read.Seq != c.at.Stood.Seq || lost.Snapshot != 8) {
			t.Errorf("%s: it says %+v, want node-b's own reading and its snapshot's", name, lost)
		}
	}

	// ONE OF A LOG THAT WAS DELETED, by rows of the one built since that no reanchor placed.
	peer := row(stood(live, 0, 4, hour(4)), stood(gone, 0, 12, hour(12)))
	if lost, err := statelog.PeerReadBefore(t.Context(), probeDomain{}, spec, h.estate, log, unplaced, "node-b", peer); err != nil || lost == nil {
		t.Errorf("of a log that was deleted, before any reanchor: %+v (%v), want a question", lost, err)
	}
}
