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
		p.trimsTo(uint64(ends)) // so that rows that are gone can't be read again from the log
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
		p.unasked(n)
	}
}

// unasked is that rule for n. One that asks isn't excused any more by a trim that passed what it had read.
func (p *fleetCopies) unasked(n *fleetNode) {
	if n.asking() {
		delete(p.passed, n.id)
	}
	// Not one whose log moved past its generation: it answers nothing from its rows, and takes a snapshot.
	if p.w.asks == nil || !n.up() || n.runner.StreamIdentity() != nil {
		return
	}
	if rooms := p.owes(n); len(rooms) > 0 {
		p.finds("SILENT: %s serves the log without %q, which its replaced database had read", n.id, rooms)
		p.settles(n, rooms, true, func(string) bool { return true })
	}
}

// ROWS THAT WENT ON PAST A LOST RECORD DON'T HOLD IT: a read record 3 alone, the log came back without it, and b wrote on
// past its place. a's own rows are gone, and it reads the log to its end. It asks, and the model misses the room as long as
// nobody is asked.
//
// ONLY WHERE A TRIM PASSED THAT PLACE WHILE a WAS AWAY IS NOBODY ASKED, as docs/guides/retention.md says. Right before it,
// a is, and once it is back it stays asked. b never had the record, so no trim excuses it. The broker's instants are finer
// than a checkpoint keeps them, and the record that a names is still the lost one.
//
// Mutations: in the engine take rows stored later for ones that hold it; in the model go by when they were stored; let it
// miss what a trim passed.
func TestRowsThatWentOnPastALostRecordDontHoldIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		first uint64 // where the log begins as a comes back
		back  bool   // whether a is back before that trim
		asks  bool
	}{
		"the log holds what was written in its place": {1, false, true},
		"a trim stands right before it":               {3, false, true},
		"a trim passed it":                            {4, false, false},
		"a trim passed it once a was back":            {4, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newFleetCopies(t, 1, "a", "b")
			p.w.asksAs(1)
			w, a, b := p.w, p.w.nodes[0], p.w.nodes[1]
			w.log.skew = time.Nanosecond
			p.writes(a)
			p.writes(a)
			b.sync()
			p.writes(a)
			lost := "room-" + strconv.Itoa(p.next)
			p.keepsLog()
			w.restored(2)
			p.goneAgain()
			b.build()
			b.sync()
			p.writes(b)
			p.writes(b)
			if tc.back {
				p.replacesWith(a, len(p.copies))
				a.sync()
			}
			if tc.first > 1 {
				p.trimsTo(tc.first)
			}
			if !tc.back {
				p.replacesWith(a, len(p.copies))
			}
			if tc.first > 1 {
				p.takes(a)
			}
			a.sync()
			p.silent()
			if a.asking() != tc.asks || a.up() == tc.asks || p.holds(a)[lost] || len(p.found) > 0 {
				w.fails("a asks %v, is up %v and holds %v, and the model finds %q; want it to ask: %v", a.asking(), a.up(),
					p.holds(a), p.found, tc.asks)
			}
			if owed := slices.Contains(p.owes(a), lost); owed != tc.asks || p.passed[b.id][lost] {
				w.fails("the model says that a misses %s: %v, want %v; and it excuses b: %v", lost, owed, tc.asks, p.passed[b.id][lost])
			}
			if asks := a.runner.LostRead(); asks != nil && !p.saysRead(&asks.Read, lost) {
				w.fails("a asks about %s, and the model says that this doesn't name %s", asks.Read, lost)
			}
		})
	}
}

// A TRIM EXCUSES NO NODE THAT IS UP: a holds a room that the log lost, in a generation it opened itself, as a trim passes
// that room's place. Then the broker comes back from an older copy, and a's database too, so a has to ask about the room.
//
// WHATEVER THE BROKER'S CLOCK COUNTS IN: a checkpoint keeps the record it stands on to a microsecond, and a is on the log all
// the same.
//
// Mutation: compare the two to the nanosecond.
func TestATrimExcusesNoNodeThatIsUp(t *testing.T) {
	t.Parallel()
	for name, skew := range map[string]time.Duration{"in milliseconds": 0, "in nanoseconds": time.Nanosecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newFleetCopies(t, 1, "a", "b")
			p.w.asksAs(1)
			w, a, b := p.w, p.w.nodes[0], p.w.nodes[1]
			w.log.skew = skew
			p.writes(a)
			p.writes(a)
			b.sync()
			p.keepsAs(b, 0)
			older := w.logCopy()
			p.writes(a)
			room := "room-" + strconv.Itoa(p.next)
			p.keepsLog()
			w.restored(2)
			p.goneAgain()
			for _, n := range w.nodes {
				n.build()
				n.sync()
			}
			if _, err := p.verb(a, false, false); err != nil {
				w.fails("a re-anchors the restored log: %v", err)
			}
			p.judges(a, nil, true, nil)
			p.takes(b)
			p.writes(b)
			if !a.up() || !p.holds(a)[room] {
				w.fails("a is up %v and holds %v, want %s in it", a.up(), p.holds(a), room)
			}
			p.trimsTo(4)
			if len(p.passed[a.id])+len(p.passed[b.id]) > 0 {
				w.fails("both are up, and the trim excuses %v", p.passed)
			}

			p.keepsLog()
			w.comesBack(older, 2, 1)
			p.undecided()
			p.replacesWith(b, 0) // b stands for one that is new, and the register came back empty
			delete(p.before, b.id)
			delete(w.asks.known, b.id)
			clear(w.register)
			b.build()
			b.sync()
			p.writes(b)
			p.writes(b)
			p.replacesWith(a, 0)
			a.sync()
			p.silent()
			if !a.asking() || !slices.Contains(p.owes(a), room) || len(p.found) > 0 {
				w.fails("a asks %v, the model says that it misses %v and finds %q; want it to ask, and %s missed", a.asking(),
					p.owes(a), p.found, room)
			}
		})
	}
}

// EVERY NODE ASKS WHAT IT HAD READ over the same histories of copies put back, two nodes at a time: nobody serves the log
// without what a database of it had read, an answer where another node serves the log opens no generation and stops nobody,
// and the last node is told a way on.
//
// EACH SEED IS THERE FOR A RULE THAT IT BREAKS WITHOUT. More of them are played by CREWLET_FLEET_SEEDS.
//
// Mutations: let no node ask, find nobody that serves the log, count no peer, or take rows that end below a record for
// ones that hold it (8000003); name another record in an answer that opens a generation (8000007); have one beside a node
// that serves the log open one (8000008); take nobody that holds nothing of the log yet for one that serves it (8000010);
// end the question as rows grow, or by a trim (8000037), or by any eviction (8000092); never ask by the register's word,
// or go on alone without the flag, or unsaid (8000095); let a node that asks evict nobody (9000015); take each opener for
// a node's own (13000005).
func TestAFleetAsksWhatItHadRead(t *testing.T) {
	t.Parallel()
	seeds := []int{8000003, 8000007, 8000008, 8000010, 8000037, 8000092, 8000095, 9000015, 13000005}
	chosen := os.Getenv("CREWLET_FLEET_SEEDS") != ""
	if chosen {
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
	if !chosen && (asked == 0 || given[statelog.ReanchorServed] == 0) {
		t.Errorf("no node asked, or nobody served the log for one that did, so these seeds hold nothing")
	}
}
