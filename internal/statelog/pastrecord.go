package statelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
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

// Hides is why nobody can tell from a log where a node stands: the gates nobody here can read, and whether those hide EVERY node, as one
// that opens a generation does, or one that somebody opened who may be evicted himself ([foldedGates.hidden]).
type Hides struct {
	By        UnreadGates
	Everybody bool
}

// Said is h in a few words: what can't be read, without why, which the alarm about the record has.
func (h Hides) Said() string {
	gates := make([]words.Said, len(h.By))
	for i, g := range h.By {
		what := "opens a generation"
		if g.Node != "" {
			what = fmt.Sprintf("about %q", g.Node)
		}
		gates[i] = words.Said(fmt.Sprintf("%s (%s)", g.At, what))
	}
	return words.AndMore(gates, 3) + " can't be read here"
}

// Ends is what does away with h. NO LATER GATE ENDS WHAT HIDES EVERYBODY, and a re-anchor is refused there, having to know who is evicted.
func (h Hides) Ends() string {
	key := ""
	if slices.ContainsFunc(h.By, func(g UnreadGate) bool { return errors.Is(g.Err, ErrRecordUnverified) }) {
		key = "Put the key that is missing back into this node's `secrets.keys` and restart it. Otherwise "
	}
	ends := "nothing ends that, no eviction and no re-anchor"
	if !h.Everybody {
		ends = "it ends with a new eviction or readmission, under a fresh operation id, by a data node that no such record is about"
	}
	if key == "" {
		return strings.ToUpper(ends[:1]) + ends[1:]
	}
	return key + ends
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

// hidden is the unread gates that keep f from saying where a node stands, by node. ONE IS OVER ONCE A LATER GATE SAYS WHERE ITS NODE
// STANDS, whoever wrote it, since each says the whole of it: whoever went past it by name has then done so for everybody. Not a gate whose
// own writer an unread one may have evicted: that may apply nowhere, so its node is as unknown as the writer. ONE THAT OPENS A GENERATION
// can say where everybody stands, and so does one by such a writer: then nobody is known, which no gate ends.
func (f foldedGates) hidden() (map[string]UnreadGates, error) {
	unread, hides := f.unread.InOrder(), map[string]UnreadGates{}
	if slices.ContainsFunc(unread, func(g UnreadGate) bool { return g.Node == "" }) {
		return nil, unread
	}
	hide := func(upTo uint64) {
		for len(unread) > 0 && unread[0].At.Seq < upTo {
			hides[unread[0].Node] = append(hides[unread[0].Node], unread[0])
			unread = unread[1:]
		}
	}
	for _, e := range f.events {
		hide(e.seq)
		switch by := hides[e.writer]; {
		case len(by) > 0 && e.opens:
			return nil, f.unread.InOrder()
		case len(by) > 0:
			hides[e.node] = append(hides[e.node], by...).InOrder()
		case !e.opens && f.places(e):
			delete(hides, e.node)
		}
	}
	hide(math.MaxUint64)
	return hides, nil
}

// InOrder is u in the log's order, each once.
func (u UnreadGates) InOrder() UnreadGates {
	u = slices.SortedFunc(slices.Values(u), func(a, b UnreadGate) int { return cmp.Compare(a.At.Seq, b.At.Seq) })
	return slices.CompactFunc(u, func(a, b UnreadGate) bool { return a.At.Seq == b.At.Seq })
}

// places is whether f takes gate e for what it says of its node: it applied, or the log lost what says so and no eviction from
// before it is taken instead.
func (f foldedGates) places(e gateEvent) bool {
	if f.void[e.gen] || f.ignored[e.seq] {
		return false
	}
	return f.applied[e.seq] || f.unplaced[e.node].seq == e.seq && !f.standing[f.reader.subject(e.node)].evicts
}

// unreadShown is how many unread gates a refusal names. ONE NAMED BY HAND EACH, so a log with more isn't gone past by this:
// the next answer names the rest.
const unreadShown = 20

// gatesFor is the log's gates as req goes by them: without those it names, and refused while others are unread ([Publisher.namesUnread]).
//
// A NODE THAT AN UNREAD ONE HIDES ITSELF WRITES NO GATE, whatever is named: a name doesn't say whether what it writes counts, and where that
// doesn't it hides its target too and uses the operation up ([foldedGates.hidden]). itself is that refusal where the log holds req's record
// from before, which then answers req: this node counted as it wrote that, so only another record is refused.
func (p *Publisher) gatesFor(ctx context.Context, req Request, mayHold string) (gates foldedGates, itself *Unavailable, err error) {
	gates, err = p.gateReader().foldRead(ctx, nil)
	uncounted := err == nil && gates.landed(req.OpID) > 0 && len(gates.hides[p.gateReader().nodeOf(p.subjectOf(req.Subject))]) > 0
	if err == nil && len(gates.hides[p.nodeID]) > 0 {
		itself = p.hiddenItself(req, gates, mayHold, uncounted)
		if uncounted || gates.landed(req.OpID) == 0 {
			return foldedGates{}, nil, itself
		}
		return gates, itself, nil
	}
	if err != nil || len(gates.unread) > 0 {
		gates, err = p.gateReader().without(req.Past).fold(ctx)
	}
	if unread := (UnreadGates)(nil); errors.As(err, &unread) {
		return foldedGates{}, nil, p.namesUnread(req, unread, mayHold, uncounted)
	}
	if err == nil {
		err = p.asksFirst(req, gates, mayHold)
	}
	return gates, nil, err
}

// hiddenItself refuses req because a record nobody here can read hides this node. ANOTHER MAY READ IT, and count what this one writes: that
// one can write the same itself. WHERE TO GO COMES FIRST: what shows this may cut it. Its names are every record that the gesture has to
// name there: the one this node stands at too, where the node to evict may be what gets the log past it, since that one may stand there as well.
func (p *Publisher) hiddenItself(req Request, gates foldedGates, mayHold string, uncounted bool) *Unavailable {
	by := gates.hides[p.nodeID][0]
	about := p.nodeID + ", this node itself"
	if by.Node != p.nodeID {
		about = by.Node + ", which evicted this node or took it back"
	}
	under := ""
	if uncounted {
		under = ", under a fresh operation id, since the log holds this one's record already"
	}
	unread := gates.hiding()
	name := make([]Position, len(unread), len(unread)+1)
	for i := range unread {
		unread[i].At.Generation = p.generation()
		name[i] = unread[i].At
	}
	by.At.Generation = p.generation()
	said := fmt.Sprintf("An unread record on %s is about %s, so nobody can tell from here whether what this node writes counts. Do the same "+
		"on another data node%s. Where there is none, put the missing key back, or start another data node first", p.stream, about, under)
	if mayHold != "" {
		bad, _ := p.identity.StandsAt()
		name, said = append(name, bad.At), said+". This"+p.standsSaid(req, bad, mayHold)
	}
	said += fmt.Sprintf(". The unread record is %s", by)
	return &Unavailable{Reason: ReasonEvictionUnknown, Detail: said, Position: by.At, Name: p.named(req, name...), MayHold: mayHold != "",
		Uncounted: uncounted, OpID: req.OpID, Cause: unread}
}

// namesUnread refuses req over gate records nobody here can read, until somebody names them. mayHold is what [Publisher.mayHold]
// says of the record this node stands at: NAMING ONE ANSWERS BOTH, so where that is a gate itself both are said.
func (p *Publisher) namesUnread(req Request, unread UnreadGates, mayHold string, uncounted bool) error {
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
	also := ""
	if uncounted {
		also = " The log holds this operation's record already, which doesn't settle it, so name them under a fresh operation id."
	}
	if mayHold != "" {
		bad, _ := p.identity.StandsAt()
		name, also = append(name, bad.At), also+" This"+p.standsSaid(req, bad, mayHold)+"."
	}
	return &Unavailable{
		Reason: ReasonNameRecord,
		Detail: fmt.Sprintf("this node can't read %s%s. Each can have evicted its node or taken it back, so without it nobody can "+
			"say who is evicted from %s. Where a key is missing in this node's `secrets.keys`, put that back instead.%s Nothing was "+
			"written: name each to decide by the ones below it", words.And(said), more, p.stream, also),
		Position: name[0], Name: p.named(req, name...), MayHold: mayHold != "", Uncounted: uncounted, OpID: req.OpID, Cause: unread,
	}
}

// named is every record that req has to name: those it does, and more. ALL OF THEM, since whoever sends just what the last
// answer lists would be asked for the ones before it again.
func (p *Publisher) named(req Request, more ...Position) []Position {
	out := slices.Clone(more)
	for _, at := range req.Past {
		if at.Stream == p.stream {
			out = append(out, at)
		}
	}
	slices.SortStableFunc(out, func(a, b Position) int { return cmp.Compare(a.Seq, b.Seq) })
	return slices.CompactFunc(out, func(a, b Position) bool { return a.Seq == b.Seq })
}

// asksFirst refuses an eviction whose node may hold what gets this log past the record this node stands at ([Publisher.mayHold]),
// until somebody names that record. One that is on the log already is not asked about again.
func (p *Publisher) asksFirst(req Request, gates foldedGates, mayHold string) error {
	if mayHold == "" || gates.landed(req.OpID) > 0 {
		return nil
	}
	bad, _ := p.identity.StandsAt()
	return &Unavailable{
		Reason: ReasonNameRecord,
		Detail: fmt.Sprintf("this%s. Nothing was written: name that record to evict %s all the same, and keep its database",
			p.standsSaid(req, bad, mayHold), p.gateReader().nodeOf(p.subjectOf(req.Subject))),
		Position: bad.At, Name: p.named(req, bad.At), MayHold: true, OpID: req.OpID,
	}
}

// standsSaid is a sentence that begins with "this".
func (p *Publisher) standsSaid(req Request, bad BadRecord, mayHold string) string {
	return fmt.Sprintf(" node stands on %s: %s. %s. Once %s is evicted, no node takes its copy any more", p.stream, bad.said(), mayHold,
		p.gateReader().nodeOf(p.subjectOf(req.Subject)))
}

// standsAt is the record this node stands at, without the peers that the log has evicted in what gets it past that one: a beat
// named them, and of two that are evicted before the next one the second would pass for one that isn't the last.
func (p *Publisher) standsAt(ctx context.Context) (BadRecord, error) {
	bad, _ := p.identity.StandsAt()
	if len(bad.By) == 0 {
		return bad, nil
	}
	gates := p.gateReader()
	log, err := gates.foldRead(ctx, nil)
	if err != nil {
		return BadRecord{}, err
	}
	bad.By = slices.DeleteFunc(slices.Clone(bad.By), func(peer string) bool {
		return log.leftWord(p.generation(), gates.subject(peer)).evicts
	})
	return bad, nil
}

// mayHold is why the node req evicts may be the one that gets this log past the record this node stands at, "" where it can't be or
// req names that record. ONCE EVICTED, NO NODE TAKES ITS COPY. Of a record THE LOG LOST it is never "", however far the node's row says
// it had read: the register is beats behind, and what was lost is nowhere else.
func (p *Publisher) mayHold(ctx context.Context, req Request, snap Snap) (string, error) {
	bad, err := p.standsAt(ctx)
	if err != nil {
		return "", err
	}
	node := p.gateReader().nodeOf(p.subjectOf(req.Subject))
	if !bad.without(node) || slices.ContainsFunc(req.Past, func(at Position) bool {
		return at.Stream == p.stream && at.Seq == bad.At.Seq
	}) {
		return "", nil
	}
	gate, err := p.gateReader().probe.Evicts(snap.Decision.Payload)
	if err != nil {
		return "", fmt.Errorf("statelog: decode the gate on %s before it is written: %w", req.Subject, err)
	}
	if !gate.Evicts {
		return "", nil
	}
	created, _, _, err := p.standings.Span(ctx)
	if err != nil {
		return "", fmt.Errorf("statelog: read which stream %s is: %w", p.stream, err)
	}
	switch at := snap.stands; {
	case node == p.nodeID:
		return fmt.Sprintf("%s is this node itself, and nothing it writes counts once it is evicted, so nobody can take that back "+
			"from here", node), nil
	case at == nil || at.LastRead || !at.SaidAt.IsZero() || at.Same(PeerStands{}): // no row is no word of it: a register restored from a copy has none of a node it held
		return fmt.Sprintf("How far %s had read can't be told now. Where it was past that record, its database may be the only one that "+
			"gets this log past it", node), nil
	case at.Generation == p.generation() && SameRecord(at.StreamCreatedAt, created) && at.Seq >= bad.At.Seq:
		return fmt.Sprintf("%s had read up to %d, past that record, so its database may be the only one that gets this log past it. "+
			"Have it run again if you can", node, at.Seq), nil
	case bad.Kind == BadMissing:
		return fmt.Sprintf("%s said last that it had read up to %d, and may have read further since. Where it had, its database is the "+
			"only one that holds what the log lost. Have it run again if you can", node, at.Seq), nil
	case bad.Kind == BadRowMissing:
		return fmt.Sprintf("Nothing here tells whether nobody ever had that row or this node's own database lost it. If it did, "+
			"%s's database may be the last that holds it. Where another data node is past that record, run this there instead", node), nil
	}
	return "", nil
}

// pastOf is what a gate of req is decided without, for its record.
func (p *Publisher) pastOf(req Request) *GatePast {
	if !req.NodeGate || !p.leftBehind(req) {
		return nil
	}
	var out GatePast
	if bad, _ := p.identity.StandsAt(); bad.Kind != "" {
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

// waitsAtRecord is res with the record this node stands at, where that keeps it from ever applying the gate res is about, and with what
// still hides the gate's node once it is on the log. A LOG THAT CAN'T BE READ NOW adds nothing: the gate is on it, and asked again this
// says it.
func (p *Publisher) waitsAtRecord(ctx context.Context, req Request, res Result) Result {
	if !req.NodeGate || res.Outcome != OutcomePending || res.AfterReanchor {
		return res
	}
	bad, err := p.standsAt(ctx)
	if err == nil && bad.without(p.gateReader().nodeOf(p.subjectOf(req.Subject))) && res.Position.Seq > bad.At.Seq {
		res.StandsAt = &bad
	}
	if p.leftBehind(req) {
		res.Hidden = p.hides(ctx, p.gateReader().nodeOf(p.subjectOf(req.Subject)))
	}
	return res
}

// hides is why nobody can tell where node stands on the log as it is now, WHATEVER SOMEBODY NAMED: going past a gate by name writes the
// next one, and only what that says ends the one before it ([foldedGates.hidden]). Nil where it can be told.
func (p *Publisher) hides(ctx context.Context, node string) *Hides {
	gates, err := p.gateReader().foldRead(ctx, nil)
	if all := (UnreadGates)(nil); errors.As(err, &all) {
		return &Hides{By: all, Everybody: true}
	}
	if by := gates.hides[node]; len(by) > 0 {
		return &Hides{By: by}
	}
	return nil
}

// CountsOn is what a gate comes to that is on the log beside h.
func (h Hides) CountsOn() string {
	return fmt.Sprintf("Nobody can tell from it whether the node is evicted all the same, so it goes on counting the node: %s. %s", h.Said(), h.Ends())
}

// PendingAt says what a gate at at waits for on a node that stands at b, and what ends that.
func (b BadRecord) PendingAt(at Position) string {
	return fmt.Sprintf("the record is on the log at %d, and a node that reads that far applies it. This node doesn't get there: "+
		"%s. It decided by the log's own records of who is evicted, not by its rows, which end before that record. %s",
		at.Seq, b.said(), b.remedy())
}
