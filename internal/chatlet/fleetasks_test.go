package chatlet_test

import (
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fleetAsks is a fleet whose nodes ask what they had read ([statelog.JudgeRead]), as internal/engine has them on each
// beat, and whose rows in the register say whether they do.
type fleetAsks struct {
	known map[string]statelog.KnownRead // by node, what its own database says it read
	put   int                           // how often a node began to ask
	given map[statelog.ReanchorCase]int // and how often each answer ended the question

	// r is what is new in the histories a seed plays ([fleetCopies]), and rare what few of them have.
	r, rare *rand.Rand
}

// asksItself is that the nodes ask.
func (w *fleetWorld) asksItself() {
	w.asks = &fleetAsks{known: map[string]statelog.KnownRead{}, given: map[statelog.ReanchorCase]int{}}
}

// judgeRead is [internal/engine.stateLog.judgeRead] on n's beat: it compares what n had read with its rows and the log.
func (n *fleetNode) judgeRead() {
	w := n.w
	if w.asks == nil {
		return
	}
	ctx, spec := w.t.Context(), chatlet.Domain{}.Stream()
	created, first, last, err := w.log.Span(ctx)
	w.must(err)
	now, err := statelog.StoodIn(ctx, n.estate, chatlet.Domain{})
	w.must(err)
	own := w.asks.known[n.id]
	own.By = statelog.WitnessNode
	lost, err := statelog.JudgeRead(ctx, n.estate.Reader(), w.log, spec.Name, created, first, last, own,
		statelog.KnownRead{By: statelog.WitnessRegister, Stood: w.register[n.id].stood})
	w.must(err)
	if lost != nil && lost.GivenUpBy(n.evictedAt()) {
		w.say("  %s was evicted after it had read %s and asks nothing", n.id, lost.Read)
		n.goesOnWithout(&lost.Read)
		return
	}
	if lost == nil {
		own.Asked, own.Stood = false, statelog.StoodSince(own.Stood, now, created)
	} else {
		own.Asked, own.Stood = true, stoodAtRecord(lost.Read)
	}
	w.asks.known[n.id] = own
	began, _, err := n.runner.ObserveRead(n.runner.Stance(), lost)
	if w.must(err); began {
		w.asks.put++
		w.say("  %s ASKS about %s, which it had read by its %s", n.id, lost.Read, lost.By)
	}
}

func stoodAtRecord(at statelog.HeldRecord) coord.StoodIn {
	return coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq, StoredAt: at.StoredAt}
}

// evictedAt is the newest eviction of n that the log or its rows hold, as [internal/engine.stateLog.gaveUpByEviction] has it.
func (n *fleetNode) evictedAt() time.Time {
	w, ctx := n.w, n.w.t.Context()
	standings, err := statelog.NewStandings(ctx, chatlet.Domain{}, chatlet.Domain{}.Stream(), w.standing(), n.estate.Reader())
	w.must(err)
	at, err := standings.LastEvictedAt(ctx, n.id)
	w.must(err)
	rows, err := chatlet.Domain{}.Evictions(ctx, n.estate.Reader())
	w.must(err)
	for _, row := range rows {
		if row.NodeID == n.id && row.At.After(at) { //fixedwait:stated instants of the model's clock
			at = row.At
		}
	}
	return at
}

// goesOnWithout ends n's question in the generation that is open: what it had read is given up, and its word is its rows'.
func (n *fleetNode) goesOnWithout(gone *statelog.HeldRecord) {
	w := n.w
	now, err := statelog.StoodIn(w.t.Context(), n.estate, chatlet.Domain{})
	w.must(err)
	own := statelog.KnownRead{By: statelog.WitnessNode, Stood: now, GivenUp: w.asks.known[n.id].GivenUp}
	if gone != nil {
		own.GivenUp = stoodAtRecord(*gone)
	}
	w.asks.known[n.id] = own
	at := w.register[n.id]
	at.stood, at.silent = now, true // [internal/engine] writes its row at once
	w.register[n.id] = at
	n.runner.GivesUpRead()
}

// hadRead is how far n had read by its row in the register and, where the nodes ask, by its own database too.
func (n *fleetNode) hadRead() coord.StoodIn {
	w := n.w
	row := w.register[n.id].stood
	if w.asks == nil {
		return row
	}
	own := w.asks.known[n.id]
	own.By = statelog.WitnessNode
	read, _ := statelog.Furthest(w.log.created, own, statelog.KnownRead{By: statelog.WitnessRegister, Stood: row})
	return read.Stood
}

// asking is whether n's question is open.
func (n *fleetNode) asking() bool { return n.w.asks != nil && n.w.asks.known[n.id].Asked }

// answered is n's question decided by a reanchor that landed the log's records from landed on. NOBODY WHO SERVES THE LOG IS
// STOPPED BY THE ANSWER: beside by, which [fleetNode.sparedBy] named before it, no generation is opened for what only n had
// read.
func (n *fleetNode) answered(plan statelog.ReanchorPlan, by string, landed int) {
	w := n.w
	if w.asks == nil {
		return
	}
	if w.asks.known[n.id].Asked {
		w.asks.given[plan.Case]++
	}
	opens := slices.ContainsFunc(w.log.recs[min(landed, len(w.log.recs)):], func(rec fleetRecord) bool {
		return strings.HasPrefix(rec.subject, openerSubject)
	})
	if opens && by != "" {
		w.fails("OPENED: %s serves the log, and %s's answer (%s) opened a generation of it", by, n.id, plan.Case)
	}
	if plan.Case == statelog.ReanchorServed {
		n.goesOnWithout(plan.ReadBefore)
		return
	}
	own := w.asks.known[n.id]
	own.Asked = false
	w.asks.known[n.id] = own
}

// sparedBy is a node beside which n's answer opens nothing, "" for none. ASKED BEFORE THE ANSWER, AND OF NOTHING THAT IT
// WEIGHS, so that an answer which weighs it wrongly can't excuse itself: n asks and has no rows, or the log's own; the other
// one runs, wasn't evicted by what was answered, serves the log, and its row says so. An earlier reanchor of n's own is
// finished first, and the force flag goes past a node that stands in a later generation than n.
func (n *fleetNode) sparedBy(force bool) (by string) {
	w := n.w
	if !n.asking() || w.unread || !n.onLog() || n.openedPast(n.stands().gen) {
		return ""
	}
	gen, first := n.stands().gen, max(w.log.first, 1)
	for _, m := range w.nodes {
		at, row := m.stands(), w.register[m.id]
		if m == n || !w.runs[m.id] || w.evictedBefore(m, w.log.created, uint64(len(w.log.recs))+1) {
			continue
		}
		if at.gen > gen && force {
			return ""
		}
		starts := at.seq == 0 && at.gen == 0 && first == 1 && len(w.log.recs) > 0
		if m.up() && m.onLog() && (starts || at.seq >= first && at.gen >= gen) && row.silent && row.seq == at.seq && row.gen == at.gen {
			by = m.id
		}
	}
	return by
}

// onLog is whether n has no rows, or ones of the live log that end at a record it holds, or before its first one.
func (n *fleetNode) onLog() bool {
	log := n.w.log
	cp, found := n.checkpoint(n.w.t.Context())
	if !found || cp.KeyedTo.IsZero() {
		return true
	}
	if !sameLog(cp.KeyedTo, log.created) || cp.At.Seq > uint64(len(log.recs)) || cp.At.Seq > 0 && cp.At.Seq < log.first {
		return false
	}
	return cp.At.Seq == 0 && log.first <= 1 || cp.At.Seq > 0 && statelog.SameRecord(log.recs[cp.At.Seq-1].at, cp.StoredAt)
}

// openedPast is whether a record that n wrote opened a generation past gen on the log.
func (n *fleetNode) openedPast(gen uint32) bool {
	w := n.w
	for _, rec := range w.log.recs[max(w.log.first, 1)-1:] {
		number, opens := strings.CutPrefix(rec.subject, openerSubject)
		if opened, _ := strconv.ParseUint(number, 10, 32); !opens || uint32(opened) <= gen {
			continue
		}
		body, err := statelog.OpenRecord(w.verifier, rec.frame)
		w.must(err)
		env, err := chatlet.Domain{}.Envelope(body)
		w.must(err)
		if env.Writer == n.id {
			return true
		}
	}
	return false
}

// WHERE ONE NODE SERVES THE LOG, EACH OF THE OTHERS ANSWERS FOR ITSELF: two lost their databases with records that the log
// lost too, and the third had read none of those. Nothing is opened, so it serves on, and nobody's answer is another's.
// Nor where a trim took the log's beginning, and the two have no rows until a snapshot is on offer.
//
// Mutations: find nobody that serves the log; take the case of a node without rows for that of a log built anew.
func TestBesideANodeThatServesEachAnswersForItself(t *testing.T) {
	t.Parallel()
	for name, trimmed := range map[string]bool{"over an older copy": false, "without rows on a trimmed log": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAnswersForItself(t, trimmed)
		})
	}
}

func eachAnswersForItself(t *testing.T, trimmed bool) {
	t.Helper()
	w := newFleetWorld(t, "a", "b", "c")
	w.asksItself()
	a, b, c, up := w.nodes[0], w.nodes[1], w.nodes[2], map[string]bool{"a": true, "b": true, "c": true}
	w.runs = up
	beats := func(adopt bool) {
		for range 2 {
			for _, m := range w.nodes {
				m.beat(adopt, up)
			}
		}
	}
	a.opensRoom(1)
	kept := a.copied()
	a.opensRoom(2)
	beats(true)
	a.opensRoom(3)
	for _, m := range []*fleetNode{a, b} {
		m.sync()
		m.beat(true, up)
	}
	w.restored(2)
	if trimmed {
		kept = nil
		w.trimmedTo(2)
	}
	for _, m := range w.nodes {
		if m.build(); m != c {
			m.replaced(kept)
		}
		m.sync()
	}
	beats(!trimmed) // until a snapshot of c's is on offer, the two have no rows
	if !a.asking() || !b.asking() || c.asking() || !c.up() {
		w.fails("a, b and c ask: %v, %v and %v, want the two that had read record 3", a.asking(), b.asking(), c.asking())
	}
	for _, m := range []*fleetNode{a, b} {
		by := []string{"c"}
		if m == b && !trimmed {
			by = []string{"a", "c"} // a was answered, and has rows to serve by
		}
		m.staysOutUnasked("up to record 3 of generation 0", "discard flag")
		if _, rows := m.checkpoint(t.Context()); rows == trimmed {
			w.fails("%s has rows as it answers: %v", m.id, rows)
		}
		landed := len(w.log.recs)
		plan, err := m.reanchorsAs(false, false, true)
		if err != nil || plan.Case != statelog.ReanchorServed || !slices.Equal(plan.ServedBy, by) || len(w.log.recs) != landed {
			w.fails("%s goes on with %+v (%v), want %v to serve the log and nothing opened", m.id, plan, err, by)
		}
		if m == a && !b.asking() {
			w.fails("a's answer ended b's question")
		}
		beats(!trimmed)
	}
	beats(true)
	for _, m := range w.nodes {
		if m.sync(); !m.up() || m.stands().gen != 0 || m.asking() {
			w.fails("%s is up %v at %+v, want it to serve the log where it was", m.id, m.up(), m.stands())
		}
		m.hasRooms("room-1", "room-2")
	}
}
