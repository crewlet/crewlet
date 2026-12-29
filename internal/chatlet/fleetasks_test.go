package chatlet_test

import (
	"slices"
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
}

// asksItself is that the nodes ask.
func (w *fleetWorld) asksItself() { w.asks = &fleetAsks{known: map[string]statelog.KnownRead{}} }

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
	at, err := standings.EvictedAt(ctx, n.id)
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
	at.stood = now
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
// STOPPED BY THE ANSWER: beside one that does, no generation is opened for what only n had read.
func (n *fleetNode) answered(plan statelog.ReanchorPlan, landed int) {
	w := n.w
	if w.asks == nil {
		return
	}
	opens := slices.ContainsFunc(w.log.recs[min(landed, len(w.log.recs)):], func(rec fleetRecord) bool {
		return strings.HasPrefix(rec.subject, openerSubject)
	})
	if m := n.sparedBy(plan, landed); opens && m != "" {
		w.fails("OPENED: %s serves the log, and %s's answer (%s) opened a generation of it", m, n.id, plan.Case)
	}
	if plan.Case == statelog.ReanchorServed {
		n.goesOnWithout(plan.ReadBefore)
		return
	}
	own := w.asks.known[n.id]
	own.Asked = false
	w.asks.known[n.id] = own
}

// sparedBy is a node beside which n's answer opens nothing, by where that node stands and not by what n weighed: it serves
// the log to the generation n is in, has said that and where it stands since, and nobody finishes an earlier reanchor.
func (n *fleetNode) sparedBy(plan statelog.ReanchorPlan, landed int) string {
	w := n.w
	if plan.Case != statelog.ReanchorServed && plan.Case != statelog.ReanchorLost || w.facts.OwnOpened > w.facts.Generation {
		return ""
	}
	for _, m := range w.nodes {
		at, row, end := m.stands(), w.register[m.id], uint64(landed)
		counts := slices.ContainsFunc(w.facts.Peers, func(p statelog.PeerStanding) bool { return p.Node == m.id && p.Runs })
		if m == n || !counts || !m.up() || at.gen != w.facts.Generation || at.seq > end || !row.silent || row.seq != at.seq || row.gen != at.gen {
			continue
		}
		cp, _ := m.checkpoint(w.t.Context())
		if at.seq > 0 && at.seq >= w.log.first && w.log.recs[at.seq-1].at.Equal(cp.StoredAt) {
			return m.id
		}
	}
	return ""
}

// WHERE ONE NODE SERVES THE LOG, EACH OF THE OTHERS ANSWERS FOR ITSELF: two lost their databases with records that the log
// lost too, and the third had read none of those. Nothing is opened, so it serves on, and nobody's answer is another's.
//
// Mutation: find nobody that serves the log.
func TestBesideANodeThatServesEachAnswersForItself(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	w.asksItself()
	a, b, c, up := w.nodes[0], w.nodes[1], w.nodes[2], map[string]bool{"a": true, "b": true, "c": true}
	w.runs = up
	beats := func() {
		for range 2 {
			for _, m := range w.nodes {
				m.beat(true, up)
			}
		}
	}
	a.opensRoom(1)
	kept := a.copied()
	a.opensRoom(2)
	beats()
	a.opensRoom(3)
	for _, m := range []*fleetNode{a, b} {
		m.sync()
		m.beat(true, up)
	}
	w.restored(2)
	for _, m := range w.nodes {
		if m.build(); m != c {
			m.replaced(kept)
		}
		m.sync()
	}
	beats()
	if !a.asking() || !b.asking() || c.asking() || !c.up() {
		w.fails("a, b and c ask: %v, %v and %v, want the two that had read record 3", a.asking(), b.asking(), c.asking())
	}
	for _, m := range []*fleetNode{a, b} {
		by := []string{"c"}
		if m == b {
			by = []string{"a", "c"} // a was answered
		}
		m.staysOutUnasked("up to record 3 of generation 0", "discard flag")
		landed := len(w.log.recs)
		plan, err := m.reanchorsAs(false, false, true)
		if err != nil || plan.Case != statelog.ReanchorServed || !slices.Equal(plan.ServedBy, by) || len(w.log.recs) != landed {
			w.fails("%s goes on with %+v (%v), want %v to serve the log and nothing opened", m.id, plan, err, by)
		}
		if m == a && !b.asking() {
			w.fails("a's answer ended b's question")
		}
		beats()
	}
	for _, m := range w.nodes {
		if m.sync(); !m.up() || m.stands().gen != 0 || m.asking() {
			w.fails("%s is up %v at %+v, want it to serve the log where it was", m.id, m.up(), m.stands())
		}
		m.hasRooms("room-1", "room-2")
	}
}
