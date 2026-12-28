package chatlet_test

import (
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fleetAsks is a fleet whose nodes ask what they had read ([statelog.JudgeRead]), as internal/engine has them on each
// beat. WHAT IS NEW IS DRAWN FROM A SOURCE OF ITS OWN, so a seed lives the history it has without the question until a
// node first asks.
type fleetAsks struct {
	r     *rand.Rand
	known map[string]statelog.KnownRead // by node, what its own database says it read
	put   int                           // how often a node began to ask
	given map[statelog.ReanchorCase]int // and how often each answer ended the question
}

// asksItself is that the seed's nodes ask.
func (w *fleetWorld) asksItself(seed int64) {
	w.asks = &fleetAsks{r: rand.New(rand.NewSource(^seed)), known: map[string]statelog.KnownRead{},
		given: map[statelog.ReanchorCase]int{}}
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
	if os.Getenv("CREWLET_FLEET_MUTE") != "" {
		return // TEMPORARY, the control: the same histories, and nobody asks
	}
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
	if began, _ := n.runner.ObserveRead(n.runner.Stance(), lost); began {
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
	at, err := standings.EvictedAt(ctx, n.id)
	w.must(err)
	rows, err := chatlet.Domain{}.Evictions(ctx, n.estate.Reader())
	w.must(err)
	for _, row := range rows {
		if row.NodeID == n.id && row.At.After(at) {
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
	n.runner.ObserveRead(n.runner.Stance(), nil)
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

// answered is n's question decided by a reanchor that landed the log's records from landed on. SERVED OPENS NOTHING, and
// whoever served the log goes on serving it.
func (n *fleetNode) answered(plan statelog.ReanchorPlan, landed int) {
	w := n.w
	if w.asks == nil {
		return
	}
	own := w.asks.known[n.id]
	if own.Asked {
		w.asks.given[plan.Case]++
	}
	if plan.Case != statelog.ReanchorServed {
		own.Asked = false
		w.asks.known[n.id] = own
		return
	}
	for _, rec := range w.log.recs[min(landed, len(w.log.recs)):] {
		if strings.HasPrefix(rec.subject, openerSubject) {
			w.fails("%s went on where %v serve the log, and opened a generation", n.id, plan.ServedBy)
		}
	}
	n.goesOnWithout(plan.ReadBefore)
	for _, m := range w.nodes {
		if slices.Contains(plan.ServedBy, m.id) {
			if m.sync(); !m.up() {
				w.fails("%s served the log and is stopped by %s's answer", m.id, n.id)
			}
		}
	}
}

// movesAside is one node of two that run, whose operator moves its rows aside, and now and then its own database with
// them, so that its row in the register alone says what it had read.
func (p *fleetCopies) movesAside() {
	w := p.w
	n := w.nodes[w.asks.r.Intn(len(w.nodes))]
	w.say("  %s's rows are moved aside", n.id)
	if w.asks.r.Intn(3) == 0 {
		delete(w.asks.known, n.id)
	}
	p.replacesWith(n, len(p.copies))
}

// readsAlone is one node that reads on by itself, the log restored to where the other one stands, and that node's rows moved
// aside: ALL THAT IT HAD READ ALONE IS LOST, and the other serves the log without having missed any of it.
func (p *fleetCopies) readsAlone() {
	w := p.w
	n, other := w.nodes[0], w.nodes[1]
	if w.asks.r.Intn(2) == 0 {
		n, other = other, n
	}
	if n.sync(); !n.up() {
		return
	}
	if other.sync(); !other.up() || other.stands() != n.stands() {
		return
	}
	was := p.r
	p.r = w.asks.r
	defer func() { p.r = was }()
	ends := len(w.log.recs)
	w.say("  %s reads on alone", n.id)
	for range 1 + p.r.Intn(3) {
		p.writes(n)
	}
	p.keepsLog()
	w.restored(ends)
	p.goneAgain()
	p.readOn()
	p.replacesWith(n, len(p.copies))
}

// byTheQuestion has p draw what n's operator does from the question's own source while n asks.
func (p *fleetCopies) byTheQuestion(n *fleetNode) func() {
	was := p.r
	if n.asking() {
		p.r = p.w.asks.r
	}
	return func() { p.r = was }
}

// NOBODY GOES ON UNASKED WITHOUT WHAT IT HAD READ: a node that serves the log holds what its replaced database had read, or
// the log does, or somebody gave it up.
func (p *fleetCopies) silent() {
	for _, n := range p.w.nodes {
		if rooms := p.owes(n); n.up() && len(rooms) > 0 && p.w.asks != nil {
			p.finds("SILENT: %s serves the log without %q, which its replaced database had read", n.id, rooms)
			p.settles(n, rooms, true, true)
		}
	}
}

// EVERY NODE ASKS WHAT IT HAD READ over the same histories of copies put back, two nodes at a time: nobody serves the log
// without what a database of it had read, an answer where another node serves the log opens no generation and stops nobody,
// and the last node is told a way on.
//
// Mutations: count a node that asks itself; count one of another generation; let the question go as the rows grow.
func TestAFleetAsksWhatItHadRead(t *testing.T) {
	t.Parallel()
	seeds := []int{7000014, 7000410, 8000001, 8000003, 8000020, 9000001, 10070175, 10090111, 11000273, 12000276, 13000092, 14000134}
	if os.Getenv("CREWLET_FLEET_SEEDS") != "" {
		seeds = fleetSeeds(t)
	}
	var mu sync.Mutex
	asked, given := 0, map[statelog.ReanchorCase]int{}
	t.Run("seeds", func(t *testing.T) {
		for _, seed := range seeds {
			t.Run(strconv.Itoa(seed), func(t *testing.T) {
				t.Parallel()
				if w := fleetLivesAs(t, int64(seed), true); w.asks != nil {
					mu.Lock()
					defer mu.Unlock()
					asked += w.asks.put
					for which, n := range w.asks.given {
						given[which] += n
					}
				}
			})
		}
	})
	t.Logf("%d seeds: nodes asked %d times, and were answered: %v", len(seeds), asked, given)
	if asked == 0 || given[statelog.ReanchorServed] == 0 {
		t.Errorf("no node asked, or nobody served the log for one that did, so these seeds hold nothing")
	}
}
