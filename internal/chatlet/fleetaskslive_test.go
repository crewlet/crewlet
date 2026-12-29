package chatlet_test

import (
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// asksAs is [fleetWorld.asksItself] in the history that seed plays. WHAT IS NEW IN IT IS DRAWN FROM SOURCES OF ITS OWN, so a
// seed lives the history it has without the question until a node first asks.
func (w *fleetWorld) asksAs(seed int64) {
	w.asksItself()
	w.asks.r, w.asks.rare = rand.New(rand.NewSource(^seed)), rand.New(rand.NewSource(^seed^1<<40))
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
	if len(w.log.recs) > 0 && w.asks.r.Intn(2) == 0 {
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
	if len(w.log.recs) == 0 {
		p.r = w.asks.rare
	}
	defer func() { p.r = was }()
	ends := len(w.log.recs)
	if uint64(ends) > w.log.first && w.asks.rare.Intn(3) == 0 {
		w.trimmedTo(uint64(ends)) // so that rows that are gone can't be read again from the log
	}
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

// firstRecord is a log that a restore left without a record, where one node had read alone, and the other, which serves it,
// writes its first one: THAT NODE'S ROW IN THE REGISTER IS FROM BEFORE IT as the first one's operator answers, and no
// generation is opened that would stop it.
func (p *fleetCopies) firstRecord() {
	w := p.w
	if len(w.log.recs) > 0 || len(w.nodes) != 2 {
		return
	}
	if p.readsAlone(); len(w.log.recs) > 0 {
		return
	}
	n, other := w.nodes[0], w.nodes[1]
	if other.asking() {
		n, other = other, n
	}
	if !n.asking() || !other.up() {
		return
	}
	row := w.register[other.id]
	w.say("  %s writes the log's first record, and its row is from before that", other.id)
	p.writes(other)
	w.register[other.id] = row
	landed := len(w.log.recs)
	p.goesOn(n)
	for _, rec := range w.log.recs[min(landed, len(w.log.recs)):] {
		if strings.HasPrefix(rec.subject, openerSubject) {
			p.finds("FOR NOBODY: %s serves the log, and %s's answer opens a generation of it", other.id, n.id)
		}
	}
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
		// Not one whose log moved past its generation: it answers nothing from its rows, and takes a snapshot.
		if rooms := p.owes(n); n.up() && n.runner.StreamIdentity() == nil && len(rooms) > 0 && p.w.asks != nil {
			p.finds("SILENT: %s serves the log without %q, which its replaced database had read", n.id, rooms)
			p.settles(n, rooms, true, true)
		}
	}
}

// EVERY NODE ASKS WHAT IT HAD READ over the same histories of copies put back, two nodes at a time: nobody serves the log
// without what a database of it had read, an answer where another node serves the log opens no generation and stops nobody,
// and the last node is told a way on.
//
// EACH SEED IS THERE FOR A RULE THAT IT BREAKS WITHOUT, all of them within a minute under the race detector. More of them
// are played by CREWLET_FLEET_SEEDS.
//
// Mutations: let no node ask, or find nobody that serves the log, or count no peer (8000003); have an answer beside a node
// that serves the log open a generation (8000008); take nobody that holds nothing of the log yet for one that serves it
// (8000010); let a node that asks evict nobody (9000015); take each opener of a generation for a node's own (13000005).
func TestAFleetAsksWhatItHadRead(t *testing.T) {
	t.Parallel()
	seeds := []int{8000003, 8000008, 8000010, 9000015, 13000005}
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
