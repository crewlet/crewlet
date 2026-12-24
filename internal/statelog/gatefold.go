package statelog

import (
	"cmp"
	"context"
	"fmt"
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

	// whole is whether the log still held its beginning.
	whole bool

	reader gateReader
	seeds  []standingRecord
}

// seedGates is what stood before the log's first sequence, by rows that applied it.
type seedGates func(ctx context.Context, first uint64) ([]standingRecord, error)

// gateView is who counts after a run of a log's gate records.
type gateView struct {
	// standing is the gate that says where each node stands, by its eviction subject.
	standing map[string]standingRecord

	// dropped is the generations whose record applies nowhere, each by the gate that evicted
	// its writer there.
	dropped map[uint32]standingRecord

	// opened is the last generation a record of which stands, 0 for none, and opener that
	// record.
	opened uint32
	opener standingRecord

	// unplaced is the nodes evicted by a record stamped generation 0 on a log that lost its
	// beginning.
	unplaced map[string]bool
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
// followed it from its beginning did ([foldedGates.replay]). seed is nil for a reader whose
// rows are of no part of the log.
func (g gateReader) fold(ctx context.Context, seed seedGates) (foldedGates, error) {
	f := foldedGates{last: map[string]uint64{}, whole: true, reader: g}
	before, _, _, unread := g.log.Span(ctx)
	if unread != nil {
		return foldedGates{}, fmt.Errorf("statelog: read which stream %s is: %w", g.stream, unread)
	}
	filters := []string{wireSubject(g.prefix, Subject{Kind: g.probe.EvictionSubject("").Kind, ID: ">"})}
	if opener, keeps := g.probe.Generations().GenerationSubject(1); keeps {
		filters = append(filters, wireSubject(g.prefix, Subject{Kind: opener.Kind, ID: ">"}))
	}
	for i, filter := range filters {
		for from := uint64(1); ; {
			seq, found, err := g.log.Next(ctx, filter, from)
			if err != nil {
				return foldedGates{}, fmt.Errorf("statelog: read %s's next gate record from %d: %w", g.stream, from, err)
			}
			if !found {
				break
			}
			from = seq + 1
			event, subject, held, err := g.event(ctx, seq, i > 0)
			switch {
			case err != nil:
				return foldedGates{}, err
			case !held:
				f.whole = false
				continue
			case !event.opens:
				f.last[subject] = seq
			}
			f.events = append(f.events, event)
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
	f.whole = f.whole && first <= 1
	if seed != nil {
		if f.seeds, err = seed(ctx, first); err != nil {
			return foldedGates{}, err
		}
	}
	f.gateView = f.replay(f.events, seed != nil)
	return f, nil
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
		return gateEvent{}, "", false, fmt.Errorf("statelog: read the generation record at sequence %d of %s: %w",
			seq, g.stream, err)
	}
	if !held {
		return gateEvent{}, "", false, nil
	}
	env, err := g.domain.Envelope(payload)
	if err != nil {
		return gateEvent{}, "", false, fmt.Errorf("statelog: decode the envelope of the generation record at "+
			"sequence %d of %s: %w", seq, g.stream, err)
	}
	decided, err := g.probe.Generations().GenerationDecided(payload)
	if err != nil {
		return gateEvent{}, "", false, fmt.Errorf("statelog: decode the generation record at sequence %d of %s: %w",
			seq, g.stream, err)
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
//   - What it carries applies where nothing on this log has said otherwise.
//
// A LOG THAT LOST ITS BEGINNING can't say where the writer of an eviction stamped generation
// 0 stood: such a one releases nobody (unplaced), unless rows say who stood before (seeded).
func (f foldedGates) replay(events []gateEvent, seeded bool) gateView {
	g, placed := f.reader, f.whole || seeded
	view, void := f.newView(nil), map[uint32]bool{}
	for i, e := range events {
		switch {
		case void[e.gen]:
		case !e.opens:
			g.apply(&view, e, placed)
		default:
			passed := passedBy(e, events, f.whole)
			again := f.newView(passed)
			for _, was := range events[:i] {
				if !passed[was.gen] {
					g.apply(&again, was, placed)
				}
			}
			if out := again.standing[g.subject(e.writer)]; out.evicts {
				view.dropped[e.gen] = out
				continue
			}
			view, void = again, passed
			g.apply(&view, e, placed)
		}
	}
	return view
}

func newGateView() gateView {
	return gateView{standing: map[string]standingRecord{}, dropped: map[uint32]standingRecord{},
		unplaced: map[string]bool{}}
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

// passedBy is the generations of the log that opener makes void: those between the one its
// rows stood at and its own, as those rows do ([ReanchorPlan.From]), and any below that it
// says they didn't go through, which an earlier one of theirs made void. A log that lost its
// beginning may have lost the record of one they went through, so there it has to be on it.
// An opener that doesn't say makes none void.
func passedBy(opener gateEvent, events []gateEvent, whole bool) map[uint32]bool {
	void := map[uint32]bool{}
	if opener.decided.From == nil {
		return void
	}
	for _, e := range events {
		if e.gen == 0 || e.gen >= opener.gen || slices.Contains(opener.decided.From, e.gen) {
			continue
		}
		if e.gen > opener.decided.Gates.Above || whole || e.opens {
			void[e.gen] = true
		}
	}
	return void
}

// apply is one record a view's generation doesn't make void. placed is whether v says where
// every writer stood ([foldedGates.replay]).
func (g gateReader) apply(v *gateView, e gateEvent, placed bool) {
	if out := v.standing[g.subject(e.writer)]; out.evicts {
		if e.opens {
			v.dropped[e.gen] = out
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
	if !placed && e.evicts && e.gen == 0 {
		v.unplaced[e.node] = true
		return
	}
	delete(v.unplaced, e.node)
	v.standing[g.subject(e.node)] = e.standingRecord
}

// saidOf is who evicted a node by word, and where, for a refusal.
func (w standingRecord) saidOf(stream string) string {
	if !w.carried {
		return fmt.Sprintf("%s evicted this node from %s at sequence %d", w.writer, stream, w.seq)
	}
	return fmt.Sprintf("this node was evicted before %s was deleted (%s), and %s carried that onto the new one "+
		"at sequence %d", stream, w.at.UTC().Format(time.RFC3339), w.writer, w.seq)
}
