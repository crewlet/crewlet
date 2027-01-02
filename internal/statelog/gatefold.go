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
)

// gateEvent is a record that decides who counts on a log: a node gate, or the one that opened
// a generation, whose evicts says nothing.
type gateEvent struct {
	standingRecord

	// opens is whether it opened generation gen, and decided what it says of that.
	opens   bool
	decided Decided
}

// foldedGates is one log's gates applied in order ([gateReader.fold]).
type foldedGates struct {
	gateView

	// events are the records it was made from, in the log's order.
	events []gateEvent

	// last is the last sequence on each eviction subject, whatever became of its record.
	last map[string]uint64

	// first is the log's first sequence, and whole whether it still held its beginning.
	first uint64
	whole bool

	// unread are the gates it can't read and nobody named ([foldedGates.stepsOver]).
	unread UnreadGates

	// hides is those of them that still keep f from saying where a node stands, by node ([foldedGates.hidden]).
	hides map[string]UnreadGates

	reader gateReader
	seeds  []standingRecord
	seeded bool
}

// seedGates is who stood evicted before the log's first sequence by a node's rows, and
// whether those read up to it.
type seedGates func(ctx context.Context, first uint64) (evicted []standingRecord, reads bool, err error)

// gateView is who counts after a run of a log's gate records.
type gateView struct {
	// standing is the gate that says where each node stands, by its eviction subject.
	standing map[string]standingRecord

	// void is the generations the last record that opened one leaves out.
	void map[uint32]bool

	// dropped is the generations whose record applies nowhere, each by the gate that evicted
	// its writer there.
	dropped map[uint32]standingRecord

	// opened is the last generation a record of which stands, 0 for none, and opener that
	// record.
	opened uint32
	opener standingRecord

	// ignored is the gates dropped for their writer's standing, by sequence.
	ignored map[uint64]bool

	// applied is the gates that are known to have applied, by sequence: neither dropped, nor one of whose writer the log
	// can't say where it stood.
	applied map[uint64]bool

	// unplaced is the nodes evicted on a log that lost its beginning, each by which record.
	unplaced map[string]standingRecord
}

// alone is whether the log answers for every node, with no rows asked: a generation record
// stands on it, or it lost its beginning, and one may have.
func (f foldedGates) alone() bool { return f.opened > 0 || !f.whole }

// lasts is whether gate, which stands, goes on standing over a later reanchor. One written
// in a generation goes with it where its writer, whose rows held it, is evicted since; no
// reanchor abandons 0.
func (f foldedGates) lasts(gate standingRecord) bool {
	return gate.gen == 0 || !f.standing[f.reader.subject(gate.writer)].evicts
}

// left is who counts by the gates below sequence below that a reanchor of rows at generation
// gen can't make void: every later generation's go with it. What a node left behind writes
// stands or falls by those, whatever the peer that went past it says of it since: evicting that
// peer is how it goes on, and the peer's last act may have been to evict it.
func (f foldedGates) left(gen uint32, below uint64) gateView {
	var events []gateEvent
	for _, e := range f.events {
		if e.gen <= gen && e.seq < below {
			events = append(events, e)
		}
	}
	return f.replay(events, f.seeded)
}

// keepsOut is whether node is evicted still once a reanchor of rows at generation gen made every later one void.
func (f foldedGates) keepsOut(node string, gen uint32) bool {
	return f.left(gen, math.MaxUint64).standing[f.reader.subject(node)].evicts
}

// leftWord is where the node of subject stands to one a peer re-anchored past at generation gen:
// what the log says, but for a later gate that holds whoever goes on ([foldedGates.left]) and
// that the peers alone don't apply, having evicted its writer or left its generation. So
// evicting such a peer counts though it evicted the writer first, and an eviction the peers
// know to be over does not.
func (f foldedGates) leftWord(gen uint32, subject string) standingRecord {
	word, own := f.standing[subject], f.left(gen, math.MaxUint64).standing[subject]
	if own.seq > word.seq && (f.ignored[own.seq] || f.void[own.gen]) {
		return own
	}
	return word
}

// landed is the last sequence at which the log holds operation opID's gate, applied or not,
// and 0 where it holds none.
func (f foldedGates) landed(opID string) uint64 {
	for _, e := range slices.Backward(f.events) {
		if !e.opens && e.opID == opID {
			return e.seq
		}
	}
	return 0
}

// carried is the evictions brought from the deleted log that still stand on this one, for the
// next generation record to carry: that may make void the one they came with.
func (f foldedGates) carried() []CarriedEviction {
	var out []CarriedEviction
	for _, word := range f.standing {
		if word.carried && word.evicts {
			out = append(out, CarriedEviction{Node: word.node, By: word.by, At: word.at})
		}
	}
	sortCarried(out)
	return out
}

func sortCarried(evictions []CarriedEviction) {
	slices.SortFunc(evictions, func(a, b CarriedEviction) int { return strings.Compare(a.Node, b.Node) })
}

// fold reads the log's gate and generation records in order and applies them as a node that
// followed it from its beginning did ([foldedGates.replay]), for a reader whose rows are of no
// part of the log. One it can't read fails it, unless it hides nobody any more.
func (g gateReader) fold(ctx context.Context) (foldedGates, error) {
	f, err := g.foldRead(ctx, nil)
	if err != nil {
		return foldedGates{}, err
	}
	var hide UnreadGates
	for _, gates := range f.hides {
		hide = append(hide, gates...)
	}
	if len(hide) > 0 {
		return foldedGates{}, hide.inOrder()
	}
	return f, nil
}

// foldRead is [gateReader.fold] for a question about one node: of whom the gates it can't read hide, f.hides says so. seed is
// what the reader's own rows hold of the log, nil where they are of no part of it.
func (g gateReader) foldRead(ctx context.Context, seed seedGates) (foldedGates, error) {
	f := foldedGates{last: map[string]uint64{}, whole: true, reader: g}
	before, _, _, unread := g.log.Span(ctx)
	if unread != nil {
		return foldedGates{}, fmt.Errorf("statelog: read which stream %s is: %w", g.stream, unread)
	}
	kinds := []string{g.probe.EvictionSubject("").Kind}
	if opener, keeps := g.probe.Generations().GenerationSubject(1); keeps {
		kinds = append(kinds, opener.Kind)
	}
	for i, kind := range kinds {
		err := g.each(ctx, kind, func(seq uint64) error {
			event, subject, held, err := g.event(ctx, seq, i > 0)
			switch {
			case f.stepsOver(err, i > 0):
				return nil
			case err != nil:
				return err
			case !held:
				f.whole = false
				return nil
			case !event.opens:
				f.last[subject] = seq
			}
			f.events = append(f.events, event)
			return nil
		})
		if err != nil {
			return foldedGates{}, err
		}
	}
	slices.SortFunc(f.events, func(a, b gateEvent) int { return cmp.Compare(a.seq, b.seq) })
	// THE BEGINNING IS ASKED ABOUT LAST, so a trim meanwhile is seen.
	created, first, _, err := g.log.Span(ctx)
	switch {
	case err != nil:
		return foldedGates{}, fmt.Errorf("statelog: read where %s begins: %w", g.stream, err)
	case !created.Equal(before):
		return foldedGates{}, fmt.Errorf("statelog: %s was built again while its gate records were read", g.stream)
	}
	f.first, f.whole = first, f.whole && first <= 1
	if seed != nil {
		if f.seeds, f.seeded, err = seed(ctx, first); err != nil {
			return foldedGates{}, err
		}
	}
	f.gateView = f.replay(f.events, f.seeded)
	f.hides, err = f.hidden()
	return f, err
}

// each hands take where every record of kind stands on the log, in its order.
func (g gateReader) each(ctx context.Context, kind string, take func(seq uint64) error) error {
	for from := uint64(1); ; {
		seq, found, err := g.log.Next(ctx, wireSubject(g.prefix, Subject{Kind: kind, ID: ">"}), from)
		if err != nil {
			return fmt.Errorf("statelog: read %s's next gate record from %d: %w", g.stream, from, err)
		}
		if !found {
			return nil
		}
		if err := take(seq); err != nil {
			return err
		}
		from = seq + 1
	}
}

// event is the record at seq as [gateReader.fold] takes it, false where the log no longer
// holds it.
func (g gateReader) event(ctx context.Context, seq uint64, opens bool) (gateEvent, string, bool, error) {
	if !opens {
		gate, subject, held, err := g.at(ctx, seq)
		return gateEvent{standingRecord: gate}, subject, held, err
	}
	subject, payload, stored, held, err := g.log.At(ctx, seq)
	if err != nil {
		err = fmt.Errorf("statelog: read the generation record at sequence %d of %s: %w", seq, g.stream, err)
		if errors.As(err, new(*UnopenedRecord)) {
			err = &unreadGate{seq: seq, subject: subject, stored: stored, err: err}
		}
		return gateEvent{}, "", false, err
	}
	if !held {
		return gateEvent{}, "", false, nil
	}
	env, err := g.domain.Envelope(payload)
	if err != nil {
		return gateEvent{}, "", false, &unreadGate{seq: seq, subject: subject, stored: stored,
			err: fmt.Errorf("statelog: decode the envelope of the generation record at sequence %d of %s: %w", seq, g.stream, err)}
	}
	decided, err := g.probe.Generations().GenerationDecided(payload)
	if err != nil {
		return gateEvent{}, "", false, &unreadGate{seq: seq, subject: subject, stored: stored,
			err: fmt.Errorf("statelog: decode the generation record at sequence %d of %s: %w", seq, g.stream, err)}
	}
	return gateEvent{standingRecord: standingRecord{seq: seq, at: stored, gen: env.Gen, writer: env.Writer,
		opID: env.OpID}, opens: true, decided: decided}, subject, true, nil
}

// replay is events, in order, as the nodes at the last generation they open applied them:
//
//   - A record whose writer stood evicted at it is dropped: its standing THERE counts.
//   - A generation record makes the generations void that its opener's rows didn't go through
//     ([passedBy]), from the log's beginning. One whose writer is evicted once they are void
//     does nothing.
//   - What it says of who is evicted applies there ([foldedGates.below]).
//
// A LOG THAT LOST ITS BEGINNING can't say whether an eviction's writer stood evicted at it. So
// it releases nobody (unplaced), unless rows (seeded) or a generation record say who stood
// before, nor stops its target, whose own generation record then says so ([DecidedGates.Back]).
func (f foldedGates) replay(events []gateEvent, seeded bool) gateView {
	g, placed := f.reader, f.whole || seeded
	view, void := f.newView(nil), map[uint32]bool{}
	for i, e := range events {
		switch {
		case void[e.gen]:
		case !e.opens:
			g.apply(&view, e, placed)
		default:
			passed := passedBy(e, events)
			again, stood := f.below(e, events[:i], passed, seeded)
			if e.decided.Gates.Back {
				delete(again.standing, g.subject(e.writer))
				delete(again.unplaced, e.writer)
			}
			if out := again.standing[g.subject(e.writer)]; out.evicts {
				view.dropped[e.gen] = out
				continue
			}
			for seq := range view.ignored {
				if seq < e.decided.Gates.Since {
					again.ignored[seq] = true // judged there, not read again
				}
			}
			for seq := range view.applied {
				if seq < e.decided.Gates.Since {
					again.applied[seq] = true
				}
			}
			view, void, placed = again, passed, stood
			g.apply(&view, e, placed)
		}
	}
	view.void = void
	return view
}

// below is who counts at record e, which opens a generation, once it makes void what it does,
// and whether that places every later writer. events are the ones before it.
//
// FROM WHAT IT SAYS OF THE SEQUENCE ITS OPENER'S ROWS FOLLOW THE LOG FROM, where it does
// ([DecidedGates.Since]): those rows alone know what a restored log lost. The gates between
// that sequence and the record apply over it like any other, on each node.
func (f foldedGates) below(e gateEvent, events []gateEvent, void map[uint32]bool, seeded bool) (gateView, bool) {
	since, placed := e.decided.Gates.Since, f.whole || seeded
	view := f.newView(void)
	if since > 0 {
		view, placed = f.said(e, events), f.first <= since || seeded
	}
	for _, was := range events {
		if was.seq >= since && !void[was.gen] {
			f.reader.apply(&view, was, placed)
		}
	}
	for subject, word := range view.standing {
		word.lost = false
		view.standing[subject] = word
	}
	return view, placed
}

// said is who stood evicted before the sequence e's rows follow the log from, by e: each by
// its own gate where the log holds that one.
func (f foldedGates) said(e gateEvent, events []gateEvent) gateView {
	view := newGateView()
	for _, c := range e.decided.Gates.Evicted {
		word := standingRecord{seq: e.seq, at: c.At, gen: e.gen, writer: e.writer, node: c.Node, by: c.By,
			evicts: true, listed: true}
		for _, was := range events {
			if was.seq < e.decided.Gates.Since && !was.opens && was.evicts && was.node == c.Node &&
				AppliedInstant(was.at).Equal(AppliedInstant(c.At)) {
				word = was.standingRecord
			}
		}
		word.lost, word.carried = c.Lost, c.Older
		view.standing[f.reader.subject(c.Node)] = word
	}
	return view
}

// readmits is whether the log itself says that node counts. On one built again that is later
// than any eviction in rows of the deleted log, whoever had yet to re-anchor.
func (f foldedGates) readmits(node string) bool {
	word, said := f.standing[f.reader.subject(node)]
	return f.whole && said && !word.evicts
}

// brought is what a generation record's writer says of an eviction of node that its rows hold
// from sequence from on: whether the log lost its record since, and whether it is of a log
// deleted before this one ([CarriedEviction]). hasRead is what those rows read: NOT WHAT THEY KNOW THE END OF
// ([Standings.settled]), since a stray gate of a void generation can stand where the lost record did.
func (f foldedGates) brought(ctx context.Context, node string, from uint64,
	hasRead func(context.Context, standingRecord) (bool, error)) (lost, older bool, err error) {

	if from < f.first {
		return false, true, nil // trimmed, so nothing says it isn't
	}
	for _, e := range f.events {
		if e.seq != from {
			continue
		}
		read, err := hasRead(ctx, e.standingRecord)
		switch {
		case err != nil:
			return false, false, err
		case !read:
		case !e.opens:
			return e.node != node, false, nil
		default:
			for _, c := range e.decided.Gates.Evicted {
				if c.Node == node {
					return false, e.decided.Gates.Since == 0 || c.Older, nil
				}
			}
		}
	}
	return true, false, nil
}

func newGateView() gateView {
	return gateView{standing: map[string]standingRecord{}, dropped: map[uint32]standingRecord{},
		unplaced: map[string]standingRecord{}, ignored: map[uint64]bool{}, applied: map[uint64]bool{}}
}

// newView is what stood before the log's first record, but for the generations void.
func (f foldedGates) newView(void map[uint32]bool) gateView {
	view := newGateView()
	for _, seed := range f.seeds {
		if !void[seed.gen] {
			view.standing[f.reader.subject(seed.node)] = seed
		}
	}
	return view
}

// passedBy is the generations of the log that opener makes void: each below its own that its
// rows didn't go through. They say which they did ([DecidedGates.Through]), since a trim or a
// restore can take the record of one off the log. Where the log holds another's under that
// number, they went through that one no more than through any other peer's. An opener that
// doesn't say makes none void.
func passedBy(opener gateEvent, events []gateEvent) map[uint32]bool {
	void := map[uint32]bool{}
	if opener.decided.From == nil {
		return void
	}
	for _, e := range events {
		if e.gen > 0 && e.gen < opener.gen && !slices.Contains(opener.decided.From, e.gen) &&
			(e.opens || !slices.Contains(opener.decided.Gates.Through, e.gen)) {
			void[e.gen] = true
		}
	}
	return void
}

// apply is one record a view's generation doesn't make void. placed is whether v says where
// every writer stood ([foldedGates.replay]).
func (g gateReader) apply(v *gateView, e gateEvent, placed bool) {
	if out := v.standing[g.subject(e.writer)]; out.evicts && !out.lost {
		if e.opens {
			v.dropped[e.gen] = out
		} else {
			v.ignored[e.seq] = true
		}
		return
	}
	if e.opens {
		v.opened, v.opener = e.gen, e.standingRecord
		for _, c := range e.decided.Gates.Evicted {
			subject := g.subject(c.Node)
			if _, said := v.standing[subject]; !said {
				v.standing[subject] = standingRecord{seq: e.seq, at: c.At, gen: e.gen, writer: e.writer,
					node: c.Node, by: c.By, evicts: true, carried: true}
			}
		}
		return
	}
	if !placed && e.evicts {
		v.unplaced[e.node] = e.standingRecord
		return
	}
	delete(v.unplaced, e.node)
	v.standing[g.subject(e.node)], v.applied[e.seq] = e.standingRecord, true
}

// saidOf is who evicted a node by word, and where, for a refusal.
func (w standingRecord) saidOf(stream string) string {
	switch {
	case w.listed:
		return fmt.Sprintf("this node was evicted from %s (%s), as %s says in the record that re-anchored it at "+
			"sequence %d", stream, w.at.UTC().Format(time.RFC3339), w.writer, w.seq)
	case !w.carried:
		return fmt.Sprintf("%s evicted this node from %s at sequence %d", w.writer, stream, w.seq)
	}
	return fmt.Sprintf("this node was evicted before %s was deleted (%s), and %s carried that onto the new one "+
		"at sequence %d", stream, w.at.UTC().Format(time.RFC3339), w.writer, w.seq)
}
