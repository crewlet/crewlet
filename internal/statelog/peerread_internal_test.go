package statelog

import (
	"errors"
	"strings"
	"testing"
)

// ONE ANSWER GIVES UP WHAT BOTH LOST: where this node asks about the same record itself, the discard flag that
// answers names the peer too, and no force flag is asked for. A peer that had read further is asked about apart.
//
// Mutations: ask for the force flag there too; leave the peer out of that question.
func TestAFleetThatLostTheSameRecordIsAskedOnce(t *testing.T) {
	t.Parallel()
	read := func(seq uint64) HeldRecord {
		return HeldRecord{StreamCreatedAt: atHour(0), Seq: seq, StoredAt: atHour(int(seq))}
	}
	own := read(12)
	for name, c := range map[string]struct {
		peer   uint64
		asWell bool
	}{"as far": {12, true}, "less far": {9, true}, "further": {13, false}} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 4, Position: 4, RegisterReadable: true, ReadBefore: &own,
			PeersRead: []PeerRead{{Node: "node-b", Read: read(c.peer), Snapshot: 8}}}
		elsewhere := in.ReadElsewhere()
		said, _ := Tell(in.losing(nil))
		if (elsewhere == nil) != c.asWell || strings.Contains(said, "node-b had read") != c.asWell {
			t.Errorf("%s: asked apart: %v, and beside this node's own: %s", name, elsewhere, said)
		}
		if !c.asWell && len(in.givenUp()) != 1 {
			t.Errorf("%s: forced it gives up %+v, want what node-b had read", name, in.givenUp())
		}
	}
}

// A NODE THAT ASKS TAKES THE ROWS OF ONE THAT STANDS FURTHER, and no flag opens a generation past it: not from rows below
// a trim's floor either, from which the force flag takes a node past peers that it can't evict.
//
// Mutation: let a lost reading open a generation beside a peer that already did.
func TestNoFlagTakesANodeThatAsksPastAPeer(t *testing.T) {
	t.Parallel()
	own := HeldRecord{StreamCreatedAt: atHour(0), Seq: 12, StoredAt: atHour(12)}
	for name, floor := range map[string]uint64{"rows on the log": 0, "rows below a trim's floor": 9} {
		in := ReanchorInputs{Node: "node-a", Stream: "PROBE", ClaimsIdentity: true, StreamCreatedAt: atHour(0),
			KeyedTo: atHour(0), FirstSeq: 1, LastSeq: 10, Position: 4, RegisterReadable: true, ReadBefore: &own,
			Trim: TrimmedAt{Known: floor > 0, Floor: floor}}
		all := ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt), Discard: true, Force: true}
		if plan, err := in.permit(all); err != nil || plan.Case != ReanchorLost {
			t.Errorf("%s, alone: %+v (%v), want case %s, or this holds nothing", name, plan, err, ReanchorLost)
		}
		in.ReanchoredPeers = []string{"node-b"}
		plan, err := in.permit(all)
		if said, _ := Tell(err); !errors.Is(err, ErrReanchorRefused) || !strings.Contains(said, "node-b") {
			t.Errorf("%s: it opens a generation past node-b: %+v (%v)", name, plan, err)
		}
	}
}
