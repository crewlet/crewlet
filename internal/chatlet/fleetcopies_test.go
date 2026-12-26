package chatlet_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

var evictNamed = regexp.MustCompile("`crewlet retention evict (\\S+) -confirm")

// goesByWord is n's operator once every other node is gone for good, who does only what a refusal
// itself names, each thing once until n goes on: evict a node, give a flag, start n empty. AN EVICTION THAT
// WAS REFUSED is made once more where it is named again, as is a run that left its record on the log. It answers
// what n's operator was told, and the refusal that names nothing more, nil where n goes on.
func (n *fleetNode) goesByWord(spared ...string) (told []string, last error) {
	w := n.w
	force, discard, emptied, did := false, false, false, map[string]int{}
	stops := func(text string) (stopped bool) {
		for id, runs := range w.runs {
			if runs && strings.Contains(text, id+" is running") {
				w.runs[id], stopped = false, true
			}
		}
		return stopped
	}
	for range 16 {
		w.log.forget() // each try is minutes after the one before
		if n.sync(); n.up() {
			return told, nil
		}
		landed := len(w.log.recs)
		_, err := n.reanchorsAs(force, false, discard)
		if err == nil {
			force, discard = false, false
			clear(did)
			continue
		}
		text, evicts := err.Error(), ""
		told = append(told, text)
		for _, named := range evictNamed.FindAllStringSubmatch(text, -1) {
			for _, id := range w.known() {
				if id != n.id && did[id] < 2 && !slices.Contains(spared, id) &&
					(named[1] == id || slices.Contains([]string{"<node>", "<peer>"}, named[1]) && strings.Contains(text, strconv.Quote(id))) {
					evicts = id
				}
			}
		}
		switch {
		case stops(text):
		case evicts != "":
			did[evicts]++
			if _, refused := n.gates(evicts, false, w.op()); refused == nil {
				did[evicts] = 2
			}
		case !discard && strings.Contains(text, "discard flag"):
			discard = true
		case !force && strings.Contains(text, "force flag"):
			force = true
		case force && len(w.log.recs) > landed && strings.Contains(text, "force flag"):
		case !emptied && strings.Contains(text, statelog.MoveAside):
			emptied, force, discard = true, false, false
			clear(did)
			n.startsEmpty()
		default:
			return told, err
		}
	}
	return told, fmt.Errorf("%s does as it is told and is told again", n.id)
}

var (
	apartEvicts = regexp.MustCompile("evict \"(\\w+)\" on (this node|\"\\w+\" itself) \\(`crewlet retention evict \\w+ -confirm \\w+ -force`\\), re-run here, and readmit")
	apartRuns   = regexp.MustCompile(`run the verb on "(\w+)"`)
	apartStops  = regexp.MustCompile(`so stop "(\w+)", re-run here with the force flag, and start`)
)

// goOnTogether is the operator of two nodes that both run and both stopped on the log, who asks one of them and
// then does only what the answers name, in their order. It answers what is missing for both to go on. NOBODY IS
// STOPPED but where an answer about the two says so.
func (w *fleetWorld) goOnTogether(asked *fleetNode) error {
	by := func(id string) *fleetNode {
		return w.nodes[slices.IndexFunc(w.nodes, func(m *fleetNode) bool { return m.id == id })]
	}
	var back []func()
	force, discard, sent := false, false, map[string]bool{}
	for range 24 {
		w.log.forget()
		for _, m := range w.nodes {
			if w.runs[m.id] {
				m.beat(true, w.runs)
			}
		}
		if asked.up() {
			for _, then := range back {
				then()
			}
			back, force, discard = nil, false, false
			at := slices.IndexFunc(w.nodes, func(m *fleetNode) bool { m.beat(true, w.runs); return !m.up() })
			if at < 0 {
				return nil
			}
			asked = w.nodes[at]
		}
		_, err := asked.reanchorsAs(force, false, discard)
		if err == nil {
			asked.sync()
			continue
		}
		text, on := err.Error(), asked
		if named := apartEvicts.FindStringSubmatch(text); named != nil && !sent[text] {
			gone, where := by(named[1]), on
			if named[2] != "this node" {
				where = gone
			}
			if _, refused := where.gates(gone.id, false, w.op()); refused != nil {
				return fmt.Errorf("%s is told to evict %s on %s, which refuses it: %w", on.id, gone.id, where.id, refused)
			}
			back = append(back, func() {
				_, _ = on.gates(gone.id, true, w.op())
				on.sync()
			})
		} else if named := apartRuns.FindStringSubmatch(text); named != nil && !sent[text] {
			asked, force, discard = by(named[1]), false, false
		} else if named := apartStops.FindStringSubmatch(text); named != nil && !sent[text] {
			w.runs[named[1]], force = false, true
			back = append(back, func() { w.runs[named[1]] = true })
		} else if !discard && strings.Contains(text, "discard flag") {
			discard = true
		} else if !force && strings.Contains(text, "force flag") {
			force = true
		} else {
			return err
		}
		sent[text] = true
	}
	return errors.New("they do as they are told and are told again")
}

// known is every node the operator can name.
func (w *fleetWorld) known() []string {
	ids := slices.Collect(maps.Keys(w.register))
	for _, m := range w.nodes {
		ids = append(ids, m.id)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// startsEmpty is n's database moved aside, as its operator is told to and what that costs: what the
// log no longer holds of it is given up.
func (n *fleetNode) startsEmpty() {
	w := n.w
	for _, room := range w.rooms {
		at := slices.IndexFunc(w.log.recs, func(rec fleetRecord) bool { return rec.id == room.op })
		if at < 0 || uint64(at)+1 < w.log.first {
			room.given = true
		}
	}
	n.replaced(nil)
	n.was, n.had = nil, nil
}

// fleetCopies is a history of one node or two whose operator takes copies of the database and puts
// any of them back, on a log restored, trimmed beside a copy's position, deleted and built again.
//
// JUDGED BY NAMES, apart from what [fleetWorld.judge] knows: every room somebody was told is applied,
// where it was on the log, and which generation record was opened over rows that held it.
type fleetCopies struct {
	t       *testing.T
	w       *fleetWorld
	r       *rand.Rand
	next    int
	told    map[string]fleetSpot
	given   map[string]bool
	voided  map[string]fleetSpot // by which generation record an operator gave up what the log holds
	openers []fleetOpenedOver
	copies  []*fleetNode
	filled  []bool
	aside   *fleetNode
	begins  map[int]uint64
	found   []string

	// apart is whether the rows that a verb is asked over went through a generation record that a restore
	// took ([fleetCopies.passedLost]).
	apart bool
	// back is while a copy is put back after a loss was accepted ([fleetCopies.bringsBack]).
	back bool
}

// fleetSpot is a record of the log created then, and who wrote it in which generation.
type fleetSpot struct {
	created, at time.Time
	seq         uint64
	by          string
	gen         uint32
}

// fleetOpenedOver is a generation record, the rooms of the rows it was opened over, and what had been given up as it
// was, by it or before.
type fleetOpenedOver struct {
	fleetSpot
	rooms, given map[string]bool
}

func (p *fleetCopies) finds(format string, args ...any) {
	p.found = append(p.found, fmt.Sprintf(format, args...))
	p.w.say("    !! "+format, args...)
}

func (p *fleetCopies) on(s fleetSpot) bool {
	l := p.w.log
	return s.created.Equal(l.created) && uint64(len(l.recs)) >= s.seq && l.recs[s.seq-1].at.Equal(s.at)
}

func (p *fleetCopies) holds(n *fleetNode) map[string]bool {
	out := map[string]bool{}
	for _, name := range n.rooms() {
		out[name] = true
	}
	return out
}

// side is a database beside the fleet.
func (p *fleetCopies) side() *fleetNode {
	n := p.w.join("copy-" + strconv.Itoa(len(p.copies)))
	p.w.nodes = slices.DeleteFunc(p.w.nodes, func(m *fleetNode) bool { return m == n })
	delete(p.w.register, n.id)
	return n
}

func (p *fleetCopies) writes(n *fleetNode) {
	log := p.w.log
	p.begins[len(log.recs)] = log.first
	p.next++
	name, before := "room-"+strconv.Itoa(p.next), len(log.recs)
	if op := n.opensRoom(p.next); op == "" || len(log.recs) != before+1 {
		return
	}
	if n.sync(); p.holds(n)[name] {
		p.told[name] = fleetSpot{log.created, log.recs[before].at, uint64(before + 1), n.id, n.stands().gen}
	}
}

// missing is what n has to hold and doesn't: what is on the log, and what the rows held that a generation
// record was opened over, on the log or gone from it by a trim. NOT a tail a restore took after everybody
// who held it was gone, which nothing shows any more.
func (p *fleetCopies) missing(n *fleetNode) (out map[string]string) {
	out = map[string]string{}
	has := p.holds(n)
	for name, spot := range p.told {
		if has[name] || p.given[name] {
			continue
		}
		if p.on(spot) {
			if out[name] = onTheLog; spot.seq < p.w.log.first {
				out[name] = trimmedOff
			} else if n.began.created.Equal(spot.created) && spot.seq <= n.began.seq {
				out[name] = beforeThem
			}
			continue
		}
		for _, o := range p.openers {
			if !o.rooms[name] || !p.on(o.fleetSpot) {
				continue
			}
			if o.seq < p.w.log.first {
				out[name] = overTrimmed
				continue
			}
			out[name] = fmt.Sprintf("was held as record %d opened its generation", o.seq)
			break
		}
	}
	return out
}

const (
	onTheLog    = "is on the log"
	trimmedOff  = "a trim took from it"
	overTrimmed = "was held as a record that a trim took opened its generation"
	beforeThem  = "is on the log again, before the first record these rows read"
)

// forNothing is whether n, whose rows held had before it went on, gave up the room at spot though the log
// could have given it back: n wrote in that generation itself, so it stood there, and had held nothing that
// the log doesn't, no generation that a restore took either: nobody can tell what else such rows have. FLAGS
// DON'T EXCUSE THAT: they accept a loss, and here is none to accept. A record that an
// operator gave up before is void for as long as the generation record that says so stands, so the log gives
// it back to nobody.
func (p *fleetCopies) forNothing(n *fleetNode, had map[string]bool, name string) bool {
	spot := p.told[name]
	if by, void := p.voided[name]; p.apart || void && p.on(by) {
		return false
	}
	for name := range had {
		if was, told := p.told[name]; !told || !p.on(was) {
			return false
		}
	}
	for _, own := range p.told {
		if own.by == n.id && own.gen == spot.gen && p.on(own) && own.seq >= p.w.log.first {
			return true
		}
	}
	return false
}

// goneThere is whether name had been given up in the newest generation that the log still holds. A later one whose rows
// had it back is off the log then, by a restore, and nothing on the log says that it was ever opened.
func (p *fleetCopies) goneThere(name string) bool {
	for _, o := range slices.Backward(p.openers) {
		if p.on(o.fleetSpot) {
			return o.given[name]
		}
	}
	return false
}

// judges holds n to the rules once it goes on, from rows that held had. asked is whether its operator gave
// a flag, and named whether the answer says that something of this kind is given up.
func (p *fleetCopies) judges(n *fleetNode, had map[string]bool, asked bool, named map[string]bool) {
	if !n.up() {
		return
	}
	for name := range p.holds(n) {
		delete(p.given, name) // back in these rows: losing it again is a loss of its own
	}
	missing := p.missing(n)
	for name, why := range missing {
		p.given[name] = true
		if why == beforeThem {
			// NOT ASKED ABOUT YET: rows that began past a trim say nowhere where, so once a restore brought back
			// what it had taken nobody sees that they lack it. The rest of #3505 records it, and drops
			// this. It also passes a loss that WAS asked about and that the answer doesn't name (#3606), which stays.
			continue
		}
		if !asked && p.goneThere(name) {
			// NOT ASKED ABOUT YET either. The rest of #3505 keeps how far a node read apart from its database, and
			// drops this too.
			continue
		}
		if !asked {
			p.finds("LOST: %s goes on without %s, which %s, with nobody asked", n.id, name, why)
		} else if why == onTheLog && p.forNothing(n, had, name) {
			p.finds("FOR NOTHING: %s goes on without %s, which %s, where its rows held nothing else", n.id, name, why)
		} else if said, kind := named[p.kept(name, why)]; kind && !said {
			p.finds("UNNAMED: %s goes on without %s, which %s, and its answer doesn't say so", n.id, name, why)
		}
	}
	if i := len(p.openers) - 1; i >= 0 && p.openers[i].given == nil {
		p.openers[i].given = maps.Clone(p.given)
	}
	p.voids(n, asked)
	p.sameNumber(n)
}

// kept is the kind of loss that an answer has to name the room as: why, unless the log's record of it was given
// up before. Then only rows that were put back since held it, and the answer says how far those had read.
func (p *fleetCopies) kept(name, why string) string {
	if by, void := p.voided[name]; void && why == onTheLog && p.on(by) {
		return overTrimmed
	}
	return why
}

// voids keeps by which generation record what n lacks of the log was given up, now or before: asked is as for
// [fleetCopies.judges].
func (p *fleetCopies) voids(n *fleetNode, asked bool) {
	if !asked || len(p.openers) == 0 {
		return
	}
	has, by := p.holds(n), p.openers[len(p.openers)-1].fleetSpot
	for name, spot := range p.told {
		if was, void := p.voided[name]; !has[name] && p.on(spot) && (!void || !p.on(was)) {
			p.voided[name] = by
		}
	}
}

// sameNumber puts each copy of n's generation in beside it: two databases under one number that follow
// the log to one record hold the same.
func (p *fleetCopies) sameNumber(n *fleetNode) {
	w, at := p.w, n.stands()
	if at.gen == 0 || !at.live {
		return
	}
	want := p.holds(n)
	for i, kept := range p.copies {
		cp, _ := kept.checkpoint(p.t.Context())
		if !p.filled[i] || !kept.keyed(w.log.created) || cp.At.Generation != at.gen {
			continue
		}
		p.aside.adopts(n)
		delete(w.register, p.aside.id)
		n.adopts(kept)
		n.sync()
		if now, has := n.stands(), p.holds(n); n.up() && now.gen == at.gen && now.seq == at.seq && !maps.Equal(has, want) {
			p.finds("NOT ALIKE: at %d:%d a copy of %s holds %v and its rows hold %v", at.gen, at.seq, n.id,
				slices.Sorted(maps.Keys(has)), slices.Sorted(maps.Keys(want)))
		}
		n.adopts(p.aside)
		n.sync()
	}
}

// verb is a re-anchor of n's. While it runs beside a peer, that one may write and the broker stop
// answering.
func (p *fleetCopies) verb(n *fleetNode, force, discard bool) (statelog.ReanchorPlan, error) {
	w := p.w
	w.log.forget()
	before, landed := p.holds(n), len(w.log.recs)
	p.begins[landed] = w.log.first
	if len(w.nodes) > 1 && p.r.Intn(3) == 0 {
		w.log.before = func() {
			for _, m := range w.nodes {
				if m != n {
					p.writes(m)
				}
			}
			if p.r.Intn(2) == 0 {
				w.log.after = func() { w.log.answers = 1 + p.r.Intn(4) }
			}
		}
	}
	plan, err := n.reanchorsAs(force, false, discard)
	w.log.before, w.log.after, w.log.answers = nil, nil, 0
	p.opened(landed, map[string]map[string]bool{n.id: before})
	n.sync()
	return plan, err
}

// opened keeps over which rooms each generation record after landed was opened, held by who can have opened it.
func (p *fleetCopies) opened(landed int, held map[string]map[string]bool) {
	for i, rec := range p.w.log.recs[min(landed, len(p.w.log.recs)):] {
		if strings.HasPrefix(rec.subject, openerSubject) {
			gen, err := strconv.ParseUint(strings.TrimPrefix(rec.subject, openerSubject), 10, 32)
			p.w.must(err)
			body, err := statelog.OpenRecord(p.w.verifier, rec.frame)
			p.w.must(err)
			env, err := chatlet.Domain{}.Envelope(body)
			p.w.must(err)
			p.openers = append(p.openers, fleetOpenedOver{fleetSpot{p.w.log.created, rec.at, uint64(landed + i + 1),
				env.Writer, uint32(gen)}, held[env.Writer], nil})
		}
	}
}

// goesOn is n's operator, who asks without a flag and then may give them.
func (p *fleetCopies) goesOn(n *fleetNode) {
	if n.up() {
		return
	}
	had, beside := p.holds(n), p.running(n)
	p.apart = p.passedLost(n)
	if _, err := p.verb(n, false, false); err == nil {
		p.passes(n, had, beside, 0)
		p.judges(n, had, false, nil)
		p.repeats(n)
		return
	}
	if p.r.Intn(2) == 0 {
		return
	}
	for _, flags := range [][2]bool{{true, false}, {false, true}, {true, true}} {
		ends := uint64(len(p.w.log.recs))
		plan, err := p.verb(n, flags[0], flags[1])
		if err != nil && strings.Contains(err.Error(), "is running") && p.r.Intn(3) == 0 {
			// STOPPED FIRST, as the refusal says to, and started again afterwards.
			for m := range beside {
				p.w.runs[m.id] = false
				p.w.say("  %s is stopped", m.id)
			}
			beside, ends = nil, uint64(len(p.w.log.recs))
			plan, err = p.verb(n, flags[0], flags[1])
		}
		if err == nil {
			for _, m := range p.w.nodes {
				p.w.runs[m.id] = true
			}
			if plan.Discarded == nil {
				ends = 0
			}
			p.passes(n, had, beside, ends)
			trimmed := plan.Gone != nil || len(plan.Lost) > 0 || plan.OpenerGone > 0
			p.judges(n, had, true, map[string]bool{onTheLog: plan.Discarded != nil || plan.VoidOfEvicted > 0,
				trimmedOff: trimmed, overTrimmed: trimmed})
			p.repeats(n)
			if len(had) == 0 || plan.Cursor+1 == p.w.log.first {
				n.began = fleetSpot{created: p.w.log.created, seq: plan.Cursor}
			}
			if len(had) == 0 && !p.back && p.r.Intn(2) == 0 {
				p.bringsBack(n)
			}
			return
		}
	}
	for _, m := range p.w.nodes {
		p.w.runs[m.id] = true
	}
}

// passedLost is whether n's rows, which are of this log, went through a generation record that it lost: the
// newest of their generation that was there as the record they stand on landed.
func (p *fleetCopies) passedLost(n *fleetNode) bool {
	cp, found := n.checkpoint(p.w.t.Context())
	if !found || !n.keyed(p.w.log.created) {
		return false
	}
	for _, o := range slices.Backward(p.openers) {
		if o.gen == cp.At.Generation && o.created.Equal(p.w.log.created) &&
			!statelog.AppliedInstant(o.at).After(statelog.AppliedInstant(cp.StoredAt)) { //fixedwait:stated instants of the model's clock
			return !p.on(o.fleetSpot)
		}
	}
	return false
}

// running is what the rows of each node that runs beside n hold.
func (p *fleetCopies) running(n *fleetNode) map[*fleetNode]map[string]bool {
	out := map[*fleetNode]map[string]bool{}
	for _, m := range p.w.nodes {
		if m != n && p.w.runs[m.id] {
			out[m] = p.holds(m)
		}
	}
	return out
}

// passes holds n's re-anchor, from rows that held had, to the peers that ran beside it, whose rows held what
// beside says: WHATEVER THE FLAGS, such a peer loses a row by it only where no way keeps both, since n held what
// neither that one nor the log does, and only a record that the run had named before it wrote: named is how far
// the log went as it read it, 0 where it named none.
func (p *fleetCopies) passes(n *fleetNode, had map[string]bool, beside map[*fleetNode]map[string]bool, named uint64) {
	has := p.holds(n)
	for m, held := range beside {
		both := true // whether a way keeps what both hold
		for name := range had {
			if spot, told := p.told[name]; told && !p.on(spot) && !held[name] {
				both = false
			}
		}
		for _, name := range slices.Sorted(maps.Keys(held)) {
			spot, told := p.told[name]
			if told && !has[name] && !p.given[name] && (both || !p.on(spot) || spot.seq > named) {
				p.finds("PASSED: %s re-anchored past %s, which runs and holds %s", n.id, m.id, name)
			}
		}
	}
}

// repeats is the same command once more, over the generation that n just went on in: nothing is opened.
func (p *fleetCopies) repeats(n *fleetNode) {
	if n.up() && n.opensAgain() {
		p.finds("OPENED AGAIN: %s stands in generation %d and the same command opens another", n.id, n.stands().gen)
	}
}

// takes is m's heartbeat beside its peer, whose rows it takes where that one went past it.
func (p *fleetCopies) takes(m *fleetNode) {
	if m.sync(); m.up() {
		return
	}
	for _, o := range p.w.nodes {
		if o == m || !o.up() {
			continue
		}
		had := p.holds(m)
		if m.beat(true, map[string]bool{m.id: true, o.id: true}); !m.up() {
			continue
		}
		has := p.holds(m)
		for name := range had {
			if _, told := p.told[name]; told && !has[name] && !p.given[name] {
				p.finds("LOST: %s takes %s's rows and loses %s, which nobody gave up", m.id, o.id, name)
				p.given[name] = true
			}
		}
	}
}

// together is two nodes that run and both stopped on the log: their operator is told a way on which stops
// nobody that serves, and what one of them held of what the log lost isn't given up unasked.
func (p *fleetCopies) together() {
	w := p.w
	if len(w.nodes) != 2 || w.nodes[0].up() || w.nodes[1].up() {
		return
	}
	had := []map[string]bool{p.holds(w.nodes[0]), p.holds(w.nodes[1])}
	landed := len(w.log.recs)
	w.say("  BOTH STOPPED: %+v and %+v", w.nodes[0].stands(), w.nodes[1].stands())
	if err := w.goOnTogether(w.nodes[p.next%2]); err != nil {
		p.finds("NO WAY ON IS NAMED: both nodes run and each refuses: %v", err)
	}
	for _, m := range w.nodes {
		w.runs[m.id] = true
	}
	p.opened(landed, map[string]map[string]bool{w.nodes[0].id: had[0], w.nodes[1].id: had[1]})
	has := p.holds(w.nodes[0])
	for name, spot := range p.told {
		if has[name] {
			continue
		}
		// WHAT ONE OF THEM ALONE HELD goes only where the other held what that one didn't.
		if !p.given[name] && !p.on(spot) && (had[0][name] && p.within(had[1], had[0]) || had[1][name] && p.within(had[0], had[1])) {
			p.finds("THE WRONG ONE: both go on without %s, which the one that held more had", name)
		}
		p.given[name] = true
	}
	p.voids(w.nodes[0], true)
}

// within is whether some holds no room that somebody was told of and all doesn't.
func (p *fleetCopies) within(some, all map[string]bool) bool {
	for name := range some {
		if _, told := p.told[name]; told && !all[name] {
			return false
		}
	}
	return true
}

// leaves is one node gone for good and evicted by the other, which gives up what only its rows held.
func (p *fleetCopies) leaves() { p.leavesAt(p.r.Intn(len(p.w.nodes))) }

func (p *fleetCopies) leavesAt(i int) {
	w := p.w
	gone := w.nodes[i]
	w.say("  %s IS GONE FOR GOOD", gone.id)
	w.nodes = slices.Delete(slices.Clone(w.nodes), i, i+1)
	delete(w.runs, gone.id)
	n := w.nodes[0]
	n.sync()
	_, _ = n.gates(gone.id, false, w.op())
	n.sync()
	has := p.holds(n)
	for name := range p.told {
		p.given[name] = p.given[name] || !has[name]
	}
}

// diesAt is one node gone for good before anybody evicted it: what neither the log nor another node's rows
// hold went with it.
func (p *fleetCopies) diesAt(i int) {
	w := p.w
	gone := w.nodes[i]
	w.say("  %s IS GONE FOR GOOD, and nobody evicted it", gone.id)
	w.nodes = slices.Delete(slices.Clone(w.nodes), i, i+1)
	delete(w.runs, gone.id)
	for _, n := range w.nodes {
		n.sync()
	}
	for name, spot := range p.told {
		held := p.on(spot)
		for _, n := range w.nodes {
			held = held || p.holds(n)[name]
		}
		p.given[name] = p.given[name] || !held
	}
}

func (p *fleetCopies) replaces(n *fleetNode) {
	if i := p.r.Intn(len(p.copies) + 1); i < len(p.copies) && p.filled[i] {
		p.w.say("  copy %d is put back", i)
		n.replaced(p.copies[i])
	} else {
		n.replaced(nil)
	}
	p.judges(n, nil, false, nil)
}

// bringsBack puts a copy back once n went on from nothing, which may hold what was given up, and then n's database
// is lost once more.
func (p *fleetCopies) bringsBack(n *fleetNode) {
	i := p.r.Intn(len(p.copies))
	if !p.filled[i] {
		return
	}
	p.back = true
	defer func() { p.back = false }()
	for _, kept := range []*fleetNode{p.copies[i], nil} {
		if kept != nil {
			p.w.say("  copy %d is put back after all", i)
		}
		n.replaced(kept)
		p.judges(n, nil, false, nil)
		p.goesOn(n)
	}
}

func (p *fleetCopies) keeps(n *fleetNode) {
	i := p.r.Intn(len(p.copies))
	p.copies[i].adopts(n)
	delete(p.w.register, p.copies[i].id)
	p.filled[i] = true
	p.w.say("  copy %d is taken of %s, at %+v", i, n.id, n.stands())
}

func (p *fleetCopies) restores() {
	w := p.w
	if len(w.log.recs) < 2 {
		return
	}
	seq := 1 + p.r.Intn(len(w.log.recs)-1)
	first, known := p.begins[seq]
	if !known {
		first = w.log.first
	}
	if first > uint64(seq) {
		return
	}
	w.log.first = first // [fleetWorld.restored] keeps where the log begins
	w.restored(seq)
	for _, m := range w.nodes {
		m.build()
		m.sync()
		p.judges(m, nil, false, nil)
	}
}

// trims takes what every node has read, in half the cases up to beside a copy's own position.
func (p *fleetCopies) trims() {
	w, least := p.w, uint64(1<<40)
	for _, n := range w.nodes {
		if !n.up() {
			return
		}
		least = min(least, n.stands().seq)
	}
	if least <= w.log.first {
		return
	}
	first := w.log.first + 1 + uint64(p.r.Intn(int(least-w.log.first)))
	if i := p.r.Intn(len(p.copies)); p.filled[i] && p.r.Intn(2) == 0 {
		cp, _ := p.copies[i].checkpoint(p.t.Context())
		if at := cp.At.Seq + uint64(p.r.Intn(3)); at > w.log.first && at <= least {
			first = at
		}
	}
	w.trimmedTo(first)
}

// alone is a generation that n opens or stands in and writes on in, whose record a trim takes, before or after
// its peer is gone, evicted or not, and with that eviction or without, and then n's database replaced: by an older
// copy, by an empty one or, seldom, by one of that generation. Seldom the trim leaves that record too. Now and then a restore takes that generation
// first, and in half of them the trim's floor stays as it was.
func (p *fleetCopies) alone() {
	w, r := p.w, p.r
	n := w.nodes[len(w.nodes)-1]
	w.floorStays = r.Intn(2) == 0
	leave := func() {
		for len(w.nodes) > 1 && r.Intn(4) > 0 {
			if r.Intn(3) == 0 {
				p.diesAt(0)
			} else {
				p.leavesAt(0)
			}
		}
	}
	some := func(least, most int) {
		for range least + r.Intn(most) {
			p.writes(w.nodes[r.Intn(len(w.nodes))])
		}
		for _, m := range w.nodes {
			m.sync()
		}
	}
	some(1, 3)
	p.keeps(n)
	some(1, 3)
	for range 1 + r.Intn(2) {
		if r.Intn(3) > 0 {
			p.restores()
		} else {
			w.deleted()
			clear(p.begins)
			for _, m := range w.nodes {
				m.sync()
			}
		}
		opens := w.nodes[r.Intn(len(w.nodes))]
		for range 4 {
			p.goesOn(opens)
		}
		for _, m := range w.nodes {
			p.takes(m)
		}
		some(1, 4)
	}
	if r.Intn(4) == 0 {
		p.keeps(n)
	}
	if r.Intn(2) == 0 {
		leave()
		some(1, 4)
	}
	if n.up() {
		last := uint64(0)
		for i, rec := range w.log.recs {
			if strings.HasPrefix(rec.subject, openerSubject) {
				last = uint64(i + 1)
			}
		}
		if r.Intn(4) == 0 {
			last = w.log.first // the record stays on the log, or not
		}
		if at := n.stands().seq; last > 0 && at > last && last >= w.log.first {
			w.trimmedTo(last + 1 + uint64(r.Intn(int(at-last))))
		}
	}
	leave()
	if r.Intn(4) == 0 {
		p.restores()
	}
	p.replaces(n)
}

func newFleetCopies(t *testing.T, seed int64, names ...string) *fleetCopies {
	p := &fleetCopies{t: t, w: newFleetWorld(t, names...), r: rand.New(rand.NewSource(seed)), next: 100,
		told: map[string]fleetSpot{}, given: map[string]bool{}, voided: map[string]fleetSpot{}, begins: map[int]uint64{}}
	for range 3 {
		p.copies = append(p.copies, p.side())
	}
	p.aside, p.filled = p.side(), make([]bool, len(p.copies))
	p.w.runs = map[string]bool{}
	for _, n := range p.w.nodes {
		p.w.runs[n.id] = true
	}
	return p
}

// fleetCopiesLive is one such history, of two nodes from pair on. In one that is alone, one of them soon loses
// its database once a trim took the record that opened its generation.
func fleetCopiesLive(t *testing.T, seed int64, pair, alone bool) {
	names := []string{"a"}
	if pair {
		names = append(names, "b")
	}
	p := newFleetCopies(t, seed, names...)
	w, r := p.w, p.r
	deletes := r.Intn(2) == 0
	if alone {
		p.alone()
	}
	for range 10 + r.Intn(16) {
		n := w.nodes[r.Intn(len(w.nodes))]
		switch k := r.Intn(100); {
		case k < 42:
			p.writes(n)
		case k < 56:
			p.keeps(n)
		case k < 68:
			p.replaces(n)
		case k < 80:
			p.restores()
		case k < 84 && deletes:
			w.deleted()
			clear(p.begins)
			for _, m := range w.nodes {
				m.sync()
			}
		case k < 92:
			p.trims()
		case k < 95 && len(w.nodes) > 1:
			p.leaves()
		}
		for _, m := range slices.Clone(w.nodes) {
			if len(w.nodes) > 1 {
				p.takes(m)
			}
			if !m.up() && r.Intn(10) < 7 {
				p.goesOn(m)
			}
		}
		if seed%4 == 1 || alone && seed%4 == 2 {
			p.together()
		}
	}
	for len(w.nodes) > 1 {
		p.leaves()
	}
	n := w.nodes[0]
	if _, err := n.goesByWord(); err != nil || !n.up() {
		p.finds("DEAD END: %s is alone and no answer it gets names a way on: %v", n.id, err)
	} else {
		p.sameNumber(n)
		before := len(p.told)
		if p.writes(n); len(p.told) == before {
			p.finds("DEAD END: %s is alone and its write isn't applied: it stands at %+v and holds %v", n.id, n.stands(),
				slices.Sorted(maps.Keys(p.holds(n))))
		}
	}
	if len(p.found) > 0 {
		t.Errorf("seed %d: a rule is broken\n%s", seed, strings.Join(w.said, "\n"))
	}
}

// THE THREE RULES OVER COPIES OF THE DATABASE PUT BACK AT WILL: nothing is lost that nobody was asked
// about, no two databases under one number hold other rows, and the last node is always told a way on.
//
// Mutations: compare a generation's number with a deleted log's; take rows for the log's own once a
// trim left nothing to compare; drop what nobody accepted.
func TestCopiesPutBackKeepTheRules(t *testing.T) {
	t.Parallel()
	for name, seed := range map[string]int64{
		"an empty database on a trimmed log":              7000014,
		"an older copy below a trimmed log":               7000128,
		"the same after another restore":                  7000410,
		"one node, a deletion":                            7000001,
		"two nodes, one leaves":                           8000001,
		"two nodes, the broker stops answering meanwhile": 8000003,
		"a flag for what the log could have given back":   7000116,
		"the same beside another node":                    8000020,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleetLives(t, seed)
		})
	}
}

// THE JUDGE GOES BACK WITH THE LOG only as far as that one goes. b's operator gave a room up, a copy brought it back in
// the next generation, and the database is lost again. Where the log was restored to before that generation's record,
// it holds only the one without the room. Where that record is left, the loss is a new one.
//
// Mutations: excuse what was given up before whatever the log holds; excuse what never was.
func TestTheJudgeGoesBackWithTheLog(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		restored bool
		want     int
	}{"the record is left": {false, 1}, "a restore took it": {true, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newFleetCopies(t, 1, "b")
			w, b := p.w, p.w.nodes[0]
			goes := func(force bool) {
				t.Helper()
				if _, err := p.verb(b, force, false); err != nil {
					w.fails("b can't go on: %v", err)
				}
			}
			p.writes(b)
			p.writes(b)
			w.again(1)
			goes(false) // over rows that alone hold the second room
			kept := b.copied()
			b.replaced(nil)
			goes(true) // without it
			p.judges(b, nil, true, nil)
			b.sync()
			p.writes(b) // so that it was seen there
			before := len(w.log.recs)
			b.replaced(kept)
			goes(false) // with it again
			p.judges(b, nil, false, nil)
			if tc.restored {
				w.restored(before)
			}
			b.replaced(nil)
			goes(!tc.restored)
			if p.judges(b, nil, false, nil); len(p.found) != tc.want {
				w.fails("the judge finds %q, want %d", p.found, tc.want)
			}
		})
	}
}

// THE JUDGE COUNTS A LOSS ONCE AND THE NEXT ONE AGAIN: b's operator gave a room up, a copy of the database
// brought it back, and then it went a second time, about which nobody was asked.
//
// Mutation: take what was once given up for given up for good.
func TestTheJudgeSeesTheSameRowsLostAgain(t *testing.T) {
	t.Parallel()
	p := newFleetCopies(t, 1, "b")
	w, b := p.w, p.w.nodes[0]
	p.writes(b)
	p.writes(b)
	kept := b.copied()
	w.trimmedTo(2)
	b.replaced(nil)
	b.goesOnAsTold()
	p.judges(b, nil, true, map[string]bool{trimmedOff: true})
	p.judges(b, nil, false, nil)
	b.replaced(kept)
	b.goesOnAsTold()
	p.judges(b, nil, false, nil)
	if len(p.found) > 0 {
		w.fails("the judge finds %q, want a loss that was accepted counted once", p.found)
	}
	b.replaced(nil)
	b.goesOnAsTold()
	if p.judges(b, nil, false, nil); len(p.found) != 1 {
		w.fails("the judge finds %q, want the one room lost again", p.found)
	}
}
