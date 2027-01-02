package statelog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// A NODE GATE AT A BAD RECORD GOES BY THE LOG. The rows never come to what stands above the record ([Runner.StandsAt]), so
// waiting for them refuses the eviction for good, while a reanchor or an adoption may wait for just that eviction. The gate
// changes no rows before its turn: every node that reads the log applies it where it stands.
//
// WHAT CAN'T BE READ IS NAMED BY A PERSON ([Request.Past]), never stepped over in silence: a gate record nobody can read may
// be the one that took the node back, and a node that is past the bad record may hold the only rows that say what was in it.

// GatePast is what a node gate was decided without: INFORMATION for whoever reads the record, which no applier goes by.
type GatePast struct {
	// At and Kind are the record its writer stood at ([BadRecord]), zero for a writer that stood at none.
	At   uint64  `json:"at,omitempty"`
	Kind BadKind `json:"kind,omitempty"`

	// Named is the records somebody named to go past.
	Named []uint64 `json:"named,omitempty"`
}

// Past is what the gate this stamp is for was decided without, nil for nothing.
func (s Stamp) Past() *GatePast { return s.past }

// UnreadGate is a record that says who is evicted, or opens a generation, and that this node can't read.
type UnreadGate struct {
	At Position

	// Node is whom it is about, "" for one that opens a generation.
	Node string

	StoredAt time.Time
	Err      error
}

func (g UnreadGate) String() string {
	what := "one that opens a generation"
	if g.Node != "" {
		what = fmt.Sprintf("one about %q", g.Node)
	}
	return fmt.Sprintf("%s, %s, stored at %s (%v)", g.At, what, g.StoredAt.UTC().Format(time.RFC3339), g.Err)
}

// UnreadGates is why nobody can say from a log who is evicted there: each record that says so and can't be read.
type UnreadGates []UnreadGate

func (u UnreadGates) Error() string {
	return fmt.Sprintf("statelog: %d of the records that say who is evicted can't be read, the first at %s: %v", len(u), u[0].At, u[0].Err)
}

func (u UnreadGates) Unwrap() []error {
	out := make([]error, len(u))
	for i, g := range u {
		out[i] = g.Err
	}
	return out
}

// unreadGate is a gate record the log holds and this node can't read, as [gateReader.at] and [gateReader.event] say it.
type unreadGate struct {
	seq     uint64
	subject string
	stored  time.Time
	err     error
}

func (u *unreadGate) Error() string { return u.err.Error() }
func (u *unreadGate) Unwrap() error { return u.err }

// without is g stepping over the records at past.
func (g gateReader) without(past []Position) gateReader {
	g.past = map[uint64]bool{}
	for _, at := range past {
		if at.Stream == g.stream {
			g.past[at.Seq] = true
		}
	}
	return g
}

// stepsOver is whether err is a record g can't read and [gateReader.fold] goes on past: one somebody named, or one it
// collects to say them all at once.
func (f *foldedGates) stepsOver(err error, opens bool) bool {
	var bad *unreadGate
	if !errors.As(err, &bad) {
		return false
	}
	if !opens {
		f.last[bad.subject] = bad.seq // it is the newest on its subject all the same, which a write is conditional on
	}
	if f.reader.past[bad.seq] {
		return true
	}
	gate := UnreadGate{At: Position{Stream: f.reader.stream, Seq: bad.seq}, StoredAt: bad.stored, Err: bad.err}
	if !opens {
		gate.Node = f.reader.nodeOf(bad.subject)
	}
	f.unread = append(f.unread, gate)
	return true
}

// unreadShown is how many unread gates a refusal names. ONE NAMED BY HAND EACH, so a log with more isn't gone past by this:
// the next answer names the rest.
const unreadShown = 20

// namesUnread refuses req over gate records nobody here can read, until somebody names them.
func (p *Publisher) namesUnread(req Request, unread UnreadGates) error {
	shown := unread[:min(len(unread), unreadShown)]
	said, name := make([]words.Said, len(shown)), make([]Position, len(shown))
	for i, g := range shown {
		g.At.Generation = p.generation() // what it was written in can't be read either, and a name goes by the sequence
		said[i], name[i] = words.Said(g.String()), g.At
	}
	more := ""
	if rest := len(unread) - len(shown); rest > 0 {
		more = fmt.Sprintf(", and %d more", rest)
	}
	return &Unavailable{
		Reason: ReasonNameRecord,
		Detail: fmt.Sprintf("this node can't read %s%s. Each can have evicted its node or taken it back, so without it nobody can "+
			"say who is evicted from %s. Where a key is missing in this node's `secrets.keys`, put that back instead. Nothing was "+
			"written: name each to decide by the ones below it", words.And(said), more, p.stream),
		Position: name[0], Name: name, OpID: req.OpID, Cause: unread,
	}
}

// asksFirst refuses an eviction whose node may hold what gets this log past the record this node stands at, until somebody
// names that record. ONCE EVICTED, NO NODE TAKES ITS COPY. One that is on the log already is not asked about again.
func (p *Publisher) asksFirst(ctx context.Context, req Request, snap Snap, gates foldedGates) error {
	bad, stands := p.identity.StandsAt()
	if !stands || gates.landed(req.OpID) > 0 || slices.ContainsFunc(req.Past, func(at Position) bool {
		return at.Stream == p.stream && at.Seq == bad.At.Seq
	}) {
		return nil
	}
	gate, err := p.gateReader().probe.Evicts(snap.Decision.Payload)
	if err != nil {
		return fmt.Errorf("statelog: decode the gate on %s before it is written: %w", req.Subject, err)
	}
	if !gate.Evicts {
		return nil
	}
	node := p.gateReader().nodeOf(p.subjectOf(req.Subject))
	created, _, _, err := p.standings.Span(ctx)
	if err != nil {
		return fmt.Errorf("statelog: read which stream %s is: %w", p.stream, err)
	}
	var why string
	switch at := gate.Stands; {
	case at == nil || at.Same(PeerStands{}): // no row is no word of it: a register restored from a copy has none of a node it held
		why = fmt.Sprintf("How far %s had read can't be told now. Where it was past that record, its database may be the only one that "+
			"gets this log past it", node)
	case at.Generation == p.generation() && SameRecord(at.StreamCreatedAt, created) && at.Seq >= bad.At.Seq:
		why = fmt.Sprintf("%s had read up to %d, past that record, so its database may be the only one that gets this log past it. "+
			"Start it again if you can", node, at.Seq)
	case bad.Kind == BadRowMissing:
		why = fmt.Sprintf("Nothing here tells whether nobody ever had that row or this node's own database lost it. If it did, "+
			"%s's database may be the last that holds it", node)
	default:
		return nil
	}
	return &Unavailable{
		Reason: ReasonNameRecord,
		Detail: fmt.Sprintf("this node stands on %s: %s. %s. Once %s is evicted, no node takes its copy any more. Nothing was written: "+
			"name that record to evict %s all the same, and keep its database", p.stream, bad.said(), why, node, node),
		Position: bad.At, Name: []Position{bad.At}, OpID: req.OpID,
	}
}

// pastOf is what a gate of req is decided without, for its record.
func (p *Publisher) pastOf(req Request) *GatePast {
	if !req.NodeGate || !p.leftBehind(req) {
		return nil
	}
	var out GatePast
	if bad, stands := p.identity.StandsAt(); stands {
		out.At, out.Kind = bad.At.Seq, bad.Kind
	}
	for _, at := range req.Past {
		if at.Stream == p.stream {
			out.Named = append(out.Named, at.Seq)
		}
	}
	slices.Sort(out.Named)
	if out.Named = slices.Compact(out.Named); out.At == 0 && len(out.Named) == 0 {
		return nil
	}
	return &out
}

// waitsAtRecord is res with the record this node stands at, where that keeps it from ever applying the gate res is about.
func (p *Publisher) waitsAtRecord(req Request, res Result) Result {
	if !req.NodeGate || res.Outcome != OutcomePending || res.AfterReanchor {
		return res
	}
	if bad, stands := p.identity.StandsAt(); stands && res.Position.Seq > bad.At.Seq {
		res.StandsAt = &bad
	}
	return res
}

// PendingAt says what a gate at at waits for on a node that stands at b, and what ends that.
func (b BadRecord) PendingAt(at Position) string {
	return fmt.Sprintf("the record is on the log at %d, and a node that reads that far applies it. This node doesn't get there: "+
		"%s. It decided by the log's own records of who is evicted, without the %d it hasn't applied from there on. %s",
		at.Seq, b.said(), at.Seq-b.At.Seq, b.remedy())
}
