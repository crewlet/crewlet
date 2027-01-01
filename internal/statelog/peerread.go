package statelog

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// PeerRead is how far a peer that counts had read the log, where its own rows don't hold that any more, the log doesn't,
// and these rows aren't shown to. ITS SNAPSHOT MAY, or the database it lost: a reanchor elsewhere ends that peer's own
// question ([LostRead]) unanswered, and it then replaces that snapshot by one of the rows it takes.
type PeerRead struct {
	Node string
	Read HeldRecord

	// Held is whether this node's rows went through that very record ([RowsHold]), and never [HeldThere].
	Held Held

	// Snapshot is the sequence that the peer's newest snapshot reads up to by the register, in Read's generation, 0
	// where it names none.
	Snapshot uint64
}

// DecidedRead is whether an earlier reanchor decided about what a node had read, which stood names, so that nobody is asked
// or told of it again. generation is the one that rows keyed to keyed go on in, on the log created at live: WHOEVER OPENED
// IT ASKED WHAT EACH OTHER NODE HAD READ BEFORE IT, on this log or on one that it replaced.
func DecidedRead(stood coord.StoodIn, keyed time.Time, generation uint32, live time.Time) bool {
	if SameRecord(stood.StreamCreatedAt, keyed) {
		return stood.Generation < generation
	}
	return generation > 0 && SameRecord(keyed, live)
}

// PeerReadBefore is what node, whose row in the register says at, had read and may hold a snapshot of, where neither
// the log nor db's rows are shown to hold it: nil for nothing. in is what the reanchor of db's rows is decided from.
func PeerReadBefore(ctx context.Context, d Domain, spec StreamSpec, db ReadEstate, log LogReader, in ReanchorInputs,
	node string, at coord.DomainPosition) (*PeerRead, error) {

	stood, live := at.Stood, in.StreamCreatedAt
	if !in.ClaimsIdentity {
		return nil, nil
	}
	// AS THAT PEER JUDGES IT OF ITSELF ([JudgeRead]), by its row: it reads on while it asks, so its rows can stand later.
	rows := Checkpoint{At: Position{Stream: spec.Name, Generation: at.Generation, Seq: at.Seq}, KeyedTo: at.StreamCreatedAt,
		StoredAt: at.CheckpointStoredAt}
	if reads, err := readAlready(ctx, log, rows, true, stood, live, in.FirstSeq, false); err != nil || reads {
		return nil, err
	}
	if DecidedRead(stood, in.KeyedTo, in.Generation, live) {
		return nil, nil
	}
	if SameRecord(stood.StreamCreatedAt, live) {
		// OR A TRIM TOOK IT, which is a snapshot's to bring back ([JudgeRead]). Not of a node that can't say where its rows are: what they
		// hold counts where they read ([ReanchorInputs.Ahead]), and by this alone where they don't.
		if stood.Generation < in.over() || stood.Seq < in.FirstSeq && !at.Unplaced {
			return nil, nil
		}
		if held, err := HoldsRecord(ctx, log, stood.Seq, stood.StoredAt); err != nil || held {
			return nil, err
		}
	}
	// A ROW THAT SAYS NOTHING of what its node had read, an older build's, counts as held there.
	held, err := RowsHold(ctx, d, spec, db, GivenUp{Node: node, Generation: stood.Generation, Seq: stood.Seq, StoredAt: stood.StoredAt})
	if err != nil || held == HeldThere {
		return nil, err
	}
	out := &PeerRead{Node: node, Read: heldRecord(stood), Held: held}
	if at.SnapshotGeneration == stood.Generation {
		out.Snapshot = at.SnapshotSeq
	}
	return out, nil
}

// asWell is whether this node lost p's record too, by what it had read itself ([ReanchorInputs.ReadBefore]): the
// discard flag that answers for its own then answers for p's, and says so.
func (in ReanchorInputs) asWell(p PeerRead) bool {
	own := in.ReadBefore
	return own != nil && SameRecord(own.StreamCreatedAt, p.Read.StreamCreatedAt) && own.Generation == p.Read.Generation &&
		own.Seq >= p.Read.Seq && !p.Read.StoredAt.After(own.StoredAt)
}

// readFurther is the peers whose word of what they had read a reanchor from these facts ends, and which lost what this
// node didn't, or as well as it. NONE WHERE IT OPENS NOTHING: whoever opened that generation went past them.
func (in ReanchorInputs) readFurther(asWell bool) []PeerRead {
	if in.Followed != nil && !in.opensOver() {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(in.PeersRead), func(p PeerRead) bool { return in.asWell(p) != asWell })
}

// saidOfPeers is what is known of each of peers.
func saidOfPeers(stream string, peers []PeerRead) string {
	said := make([]string, len(peers))
	for i, p := range peers {
		snapshot := "The register names no snapshot of it"
		if p.Snapshot > 0 {
			snapshot = fmt.Sprintf("By the register its newest snapshot reads up to %d", p.Snapshot)
		}
		said[i] = fmt.Sprintf("%s had read %s up to %s, and its rows don't hold that any more. %s", p.Node, stream, p.Read, snapshot)
	}
	return strings.Join(said, ". ")
}

// ReadElsewhere is the refusal of going on past what a peer had read and may still hold a snapshot of, which the force
// flag accepts; nil where there is none.
func (in ReanchorInputs) ReadElsewhere() error { return in.withReadElsewhere(nil) }

// withReadElsewhere is refusal, which may be nil and which the force flag accepts, and [ReanchorInputs.ReadElsewhere]:
// ONE FLAG ACCEPTS BOTH, so one refusal says both.
//
// AND WHO MAY SERVE THE LOG ([ReanchorInputs.mayServeFirst]), whom it accepts going past as well.
func (in ReanchorInputs) withReadElsewhere(refusal error) error {
	if first := in.mayServeFirst(); first != "" {
		refusal = joined(refusal, first)
	}
	peers := in.readFurther(false)
	if len(peers) == 0 {
		return refusal
	}
	nodes := make([]string, len(peers))
	parted := false
	for i, p := range peers {
		nodes[i], parted = p.Node, parted || p.Held == HeldAnother
	}
	lacks := "The log doesn't hold that, and this node's rows aren't shown to"
	if parted {
		lacks = "The log doesn't hold that, and this node's rows went through another record there"
	}
	ends := fmt.Sprintf(" A reanchor here ends the asking on %s unanswered, and the snapshot there is then replaced by one "+
		"of this node's rows.", words.And(nodes))
	instead := " If that reaches further than this node's rows, put it back, keep the present one, and re-anchor there instead."
	if in.goingPast().served() {
		ends, instead = "", "" // it opens nothing, so each goes on asking for itself, and a reanchor there stops who serves
	}
	return joined(refusal, fmt.Sprintf("%s. %s: they reach %d in generation %d.%s So look there FIRST: "+
		"`crewlet retention reanchor -stream %s` on %s says what can be put back.%s To give up what only %s had read, evict it on a node this log takes "+
		"an eviction from (`crewlet retention evict <node> -confirm <node>`) and re-run. If no such node is left, re-run "+
		"with the force flag", saidOfPeers(in.Stream, peers), lacks, in.reach(), in.Generation, ends, in.Stream,
		words.And(nodes), instead, words.And(nodes)))
}

// lostAsWell says which peers lost what this node had read too, "" for none: ANY OF THEM may have the snapshot that
// reaches furthest, and the reanchor of one replaces the others'.
func (in ReanchorInputs) lostAsWell() string {
	peers := in.readFurther(true)
	if len(peers) == 0 {
		return ""
	}
	nodes := make([]string, len(peers))
	for i, p := range peers {
		nodes[i] = p.Node
	}
	if in.served() {
		return fmt.Sprintf(" %s. So look on %s FIRST (`crewlet retention reanchor -stream %s`), which can put back more.",
			saidOfPeers(in.Stream, peers), words.And(nodes), in.Stream)
	}
	return fmt.Sprintf(" %s. That is given up here too, and a reanchor here replaces the snapshot there. So look on %s "+
		"FIRST (`crewlet retention reanchor -stream %s`), and re-anchor on the node that can put back the most.",
		saidOfPeers(in.Stream, peers), words.And(nodes), in.Stream)
}

// readGivenUp is what the peers of [ReanchorInputs.ReadElsewhere] had read, as a forced reanchor gives it up.
func (in ReanchorInputs) readGivenUp() []GivenUp {
	var out []GivenUp
	for _, p := range in.readFurther(false) {
		out = append(out, GivenUp{Node: p.Node, Generation: p.Read.Generation, Seq: p.Read.Seq, StoredAt: p.Read.StoredAt})
	}
	return out
}
