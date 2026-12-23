package statelog

import (
	"context"
	"fmt"
	"time"
)

// Standings reads nodes' standing on one log beside this node's own rows of it, for one
// question: the rows are read once, when it is made.
//
// THE ROWS ANSWER FOR A GATE THEY SETTLED: the last one on a node's subject can apply
// nowhere, so where they read past it, or a reanchor of theirs voids it, found is false. One
// they have not read is taken as it is, whatever its writer's standing: a node a peer
// re-anchored past evicts that peer, whose last act may have been to evict it.
//
// ON A LOG BUILT AGAIN the rows know nothing: their positions, and what their reanchors void,
// are the deleted stream's. The gates are read in the log's order there, and each that a node
// evicted at it wrote is dropped, as every node on that log drops it ([gateReader.fold]).
type Standings struct {
	gates gateReader
	gated bool

	// cp and reanchors are the rows' own, on the stream the log is now where rebuilt is
	// false; held is false where there are none.
	cp        Checkpoint
	reanchors reanchorRows
	held      bool
	rebuilt   bool

	// fold is every node's standing by eviction subject, nil until a log built again is
	// read, and whole whether that log still begins at its beginning.
	fold  map[string]standingRecord
	whole bool
}

// NewStandings reads what db's rows know of domain d's log, the one spec names and log
// reads. db is nil for a reader with no rows of it, which takes the log's word.
func NewStandings(ctx context.Context, d Domain, spec StreamSpec, log StandingLog, db ReadEstate) (*Standings, error) {
	s := &Standings{}
	if s.gates, s.gated = gateReaderOf(d, spec, log); !s.gated || db == nil {
		return s, nil
	}
	var err error
	if s.cp, s.reanchors, s.held, err = reanchoredCheckpoint(ctx, db, spec.Name); err != nil || !s.held {
		return s, err
	}
	created, _, _, err := log.Span(ctx)
	if err != nil {
		return nil, fmt.Errorf("statelog: read which stream %s is: %w", spec.Name, err)
	}
	s.rebuilt = IdentityOf(s.cp.KeyedTo, created, true) == StreamRecreated
	return s, nil
}

// Evicted is node's standing on the log: true for an eviction and false for a readmission,
// and found false where the rows answer instead: the log holds no word of node, or one the
// rows settled, or the domain keeps no eviction gate.
func (s *Standings) Evicted(ctx context.Context, node string) (evicted, found bool, err error) {
	word, found, err := s.word(ctx, node)
	return word.evicts, found, err
}

// EvictedAt is the broker's instant of the eviction of node that is the log's last word on
// it, and zero where that is none or a readmission.
func (s *Standings) EvictedAt(ctx context.Context, node string) (time.Time, error) {
	word, found, err := s.word(ctx, node)
	if err != nil || !found || !word.evicts {
		return time.Time{}, err
	}
	return word.at, nil
}

// word is the gate record that says where node stands.
//
// A LOG BUILT AGAIN AND TRIMMED SINCE is no longer read in order: a gate it lost may have
// evicted the writer of one it holds. Its last record on node's subject answers there.
func (s *Standings) word(ctx context.Context, node string) (standingRecord, bool, error) {
	if !s.gated {
		return standingRecord{}, false, nil
	}
	if s.rebuilt {
		if s.fold == nil {
			var err error
			if s.fold, s.whole, err = s.gates.fold(ctx); err != nil {
				return standingRecord{}, false, err
			}
		}
		if s.whole {
			word, found := s.fold[s.gates.subject(node)]
			return word, found, nil
		}
	}
	last, found, err := s.gates.last(ctx, node)
	if err != nil || !found || s.settled(last) {
		return standingRecord{}, false, err
	}
	return last, true, nil
}

// settled is whether the rows know what became of gate: they read past it, or a reanchor of
// theirs makes it void whenever they do.
//
// READ PAST IT BY ITS INSTANT TOO: a log restored from an older copy gives the positions
// these rows consumed to other records, and those are newer than any the rows read.
func (s *Standings) settled(gate standingRecord) bool {
	if !s.held || s.rebuilt {
		return false
	}
	if _, void := s.reanchors.voids(gate.gen, gate.seq, true); void {
		return true
	}
	return gate.seq <= s.cp.At.Seq && !s.cp.NewestAt.IsZero() &&
		!gate.at.Truncate(identityResolution).After(s.cp.NewestAt)
}

// fold is every node's standing by its eviction subject, the log's gates applied in order as
// a node that followed it from its beginning applied them: one whose writer stood evicted at
// it is dropped, so its writer's standing THERE counts and not its last. whole is false
// where the log no longer holds its beginning.
//
// A generation a reanchor on that log abandoned is not known here, since the rows say so and
// the log does not. Its gates count.
func (g gateReader) fold(ctx context.Context) (standings map[string]standingRecord, whole bool, err error) {
	before, _, _, err := g.log.Span(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("statelog: read which stream %s is: %w", g.stream, err)
	}
	every := wireSubject(g.prefix, Subject{Kind: g.probe.EvictionSubject("").Kind, ID: ">"})
	standings, whole = map[string]standingRecord{}, true
	for from := uint64(1); ; {
		seq, found, err := g.log.Next(ctx, every, from)
		if err != nil {
			return nil, false, fmt.Errorf("statelog: read %s's next gate record from %d: %w", g.stream, from, err)
		}
		if !found {
			break
		}
		from = seq + 1
		gate, subject, held, err := g.at(ctx, seq)
		switch {
		case err != nil:
			return nil, false, err
		case !held:
			whole = false
		case !standings[g.subject(gate.writer)].evicts:
			standings[subject] = gate
		}
	}
	// THE BEGINNING IS ASKED ABOUT LAST, so a trim meanwhile is seen.
	created, first, _, err := g.log.Span(ctx)
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("statelog: read where %s begins: %w", g.stream, err)
	case !created.Equal(before):
		return nil, false, fmt.Errorf("statelog: %s was built again while its gate records were read", g.stream)
	}
	return standings, whole && first <= 1, nil
}
