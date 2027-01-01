package chatlet_test

import (
	"database/sql"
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
	apartEvicts = regexp.MustCompile("evict \"(\\w+)\" on (this node|\"\\w+\" itself) \\(`crewlet retention evict \\w+ -confirm \\w+ -force`\\) and re-run here\\. .* Then readmit")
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
	var back []func() error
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
				if err := then(); err != nil {
					return err
				}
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
			if w.hasty && asked.up() {
				for _, then := range back {
					if err := then(); err != nil {
						return err
					}
				}
				back = nil
			}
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
			back = append(back, func() error {
				if w.hasty {
					if _, err := w.readmitsAtOnce(on, gone, false); err != nil {
						return err
					}
					w.tooEarly++
					on.sync()
					return nil
				}
				gone.beat(true, w.runs)
				if _, err := on.gates(gone.id, true, w.op()); err != nil {
					return fmt.Errorf("%s is told to readmit %s once it took the snapshot, which is refused: %w", on.id, gone.id, err)
				}
				on.sync()
				return nil
			})
		} else if named := apartRuns.FindStringSubmatch(text); named != nil && !sent[text] {
			asked, force, discard = by(named[1]), false, false
		} else if named := apartStops.FindStringSubmatch(text); named != nil && !sent[text] {
			w.runs[named[1]], force = false, true
			back = append(back, func() error { w.runs[named[1]] = true; return nil })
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
	landed  map[string]fleetSpot // every room's record, also one that nobody was told is applied, by its generation
	fresh   map[string]bool      // by node, whether its database began empty
	without map[string]bool      // of the voided, those that rows went on without as they followed another generation
	given   map[string]bool
	voided  map[string]fleetSpot // by which generation record an operator gave up what the log holds
	openers []fleetOpenedOver
	copies  []*fleetNode
	filled  []bool
	taken   []fleetKept // by copy
	from    *fleetKept  // the copy these rows were put back from, until they go on
	aside   *fleetNode
	begins  map[int]uint64
	gave    map[fleetSpot]map[string]bool // what was given up while the log ended there
	open    map[string]bool               // given up, and undecided on the log that is back until somebody acts on that
	passed  map[string]map[string]bool    // by node, what a trim passed that the log had lost, while its rows held it and weren't the log's
	untold  map[string]bool               // by node, whether nothing shows it that the log is another ([fleetCopies.cantTell])
	past    []fleetLogCopy                // the log before each restore
	twice   bool                          // a restore can bring one of those back
	whole   bool                          // and mostly all of it
	skews   bool                          // leaders' clocks differ
	read    map[string]map[string]bool    // by node, what a database it had once held
	stood   map[string][]fleetOpenedOver  // by node, the generations a database it had stood in
	before  map[string]*fleetBefore       // by node, what it had read by the row that outlives its database
	unread  bool                          // the register often can't be read
	blind   bool                          // and couldn't at the last verb
	found   []string

	// apart is whether the rows that a verb is asked over went through a generation record that a restore
	// took, or stand on another record that the log lost ([fleetCopies.passedLost], [fleetCopies.stoodElsewhere]).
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

type fleetOpenedOver struct {
	fleetSpot
	rooms map[string]bool
}

// fleetKept is what was given up as a copy was taken, and how many generation records there were. ROWS AND LOG PUT BACK
// TO ONE EARLIER POINT ARE AT THAT POINT AGAIN, so what was given up by then still is, with nobody asked anew. That holds
// only where the log now ends before every record that was opened since over rows which had the room back.
type fleetKept struct {
	given   map[string]bool
	openers int
}

// goneThen is whether the copy these rows were put back from says that name was given up already.
func (p *fleetCopies) goneThen(name string) bool {
	if p.from == nil || !p.from.given[name] {
		return false
	}
	back := false
	for _, o := range p.openers[p.from.openers:] {
		if o.rooms[name] {
			if back = true; p.on(o.fleetSpot) {
				return false
			}
		}
	}
	return back
}

func (p *fleetCopies) finds(format string, args ...any) {
	p.found = append(p.found, fmt.Sprintf(format, args...))
	p.w.say("    !! "+format, args...)
}

func (p *fleetCopies) on(s fleetSpot) bool {
	l := p.w.log
	return statelog.SameRecord(s.created, l.created) && uint64(len(l.recs)) >= s.seq && statelog.SameRecord(l.recs[s.seq-1].at, s.at)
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

func (p *fleetCopies) writes(n *fleetNode) { p.writesBy(n, n.opensRoom) }

func (p *fleetCopies) writesBy(n *fleetNode, opens func(int) string) {
	log := p.w.log
	p.begins[len(log.recs)] = log.first
	p.gives()
	p.next++
	name, before := "room-"+strconv.Itoa(p.next), len(log.recs)
	if op := opens(p.next); op == "" || len(log.recs) != before+1 {
		return
	}
	clear(p.open)
	body, err := statelog.OpenRecord(p.w.verifier, log.recs[before].frame)
	p.w.must(err)
	env, err := chatlet.Domain{}.Envelope(body)
	p.w.must(err)
	p.landed[name] = fleetSpot{log.created, log.recs[before].at, uint64(before + 1), n.id, env.Gen}
	if n.sync(); p.holds(n)[name] {
		p.told[name] = fleetSpot{log.created, log.recs[before].at, uint64(before + 1), n.id, n.stands().gen}
	}
}

// stands keeps in which generations of the log n stood.
func (p *fleetCopies) stands(n *fleetNode) {
	if at := n.stands(); at.live {
		for _, o := range p.openers {
			if o.gen == at.gen && at.seq >= o.seq && p.on(o.fleetSpot) {
				p.stood[n.id] = append(p.stood[n.id], o)
			}
		}
	}
}

// part is whether n stood in a generation from gen on that the log still shows, and can know that it did.
func (p *fleetCopies) part(n *fleetNode, gen uint32) bool {
	return slices.ContainsFunc(p.stood[n.id], func(o fleetOpenedOver) bool {
		return o.gen == gen && p.on(o.fleetSpot) && (!p.w.older || o.by == n.id)
	})
}

func (p *fleetCopies) up(id string) bool {
	return slices.ContainsFunc(p.w.nodes, func(m *fleetNode) bool { return m.id == id })
}

// missing is what n has to hold and doesn't: what is on the log, and what the rows held that a generation
// record was opened over, on the log or gone from it by a trim. NOT what a peer that is gone went on with in a
// generation n never stood in: evicting it gave that up. NOT a tail a restore took after everybody who held it
// was gone, which nothing shows any more.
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
			}
			continue
		}
		for _, o := range p.openers {
			if !o.rooms[name] || !p.on(o.fleetSpot) || o.by != n.id && !p.up(o.by) && !p.part(n, o.gen) {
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
)

// forNothing is whether n, whose rows held had before it went on, gave up the room at spot though the log
// could have given it back: n wrote in that generation itself, so it stood there, and had held nothing that
// the log doesn't, no generation that a restore took either: nobody can tell what else such rows have. NOR WHERE THE
// RECORD THAT OPENED IT is gone by a restore: n wrote it onto the restored log before it looked at that again. FLAGS
// DON'T EXCUSE THAT: they accept a loss, and here is none to accept. A record that an
// operator gave up before is void for as long as the generation record that says so stands, so the log gives
// it back to nobody.
func (p *fleetCopies) forNothing(n *fleetNode, had map[string]bool, name string) bool {
	spot := p.told[name]
	if by, void := p.voided[name]; p.apart || void && p.on(by) {
		return false
	}
	if spot.gen > 0 && !slices.ContainsFunc(p.openers, func(o fleetOpenedOver) bool { return o.gen == spot.gen && p.on(o.fleetSpot) }) {
		return false
	}
	for _, later := range p.landed {
		if later.gen > spot.gen && p.shows(later) && !slices.ContainsFunc(p.openers, func(o fleetOpenedOver) bool {
			return o.gen == later.gen && p.on(o.fleetSpot)
		}) {
			return false // written onto the restored log in a generation it shows no record of, which can have left this out
		}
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

// judges holds n to the rules once it goes on, from rows that held had. asked is whether its operator gave
// a flag, and named whether the answer says that something of this kind is given up.
func (p *fleetCopies) judges(n *fleetNode, had map[string]bool, asked bool, named map[string]bool) {
	defer p.voids(n, asked)
	if !n.up() {
		return
	}
	p.returned(n)
	back := n.onLog()
	for name := range p.holds(n) {
		delete(p.given, name) // back in these rows: losing it again is a loss of its own
		delete(p.open, name)
		if back {
			delete(p.passed[n.id], name)
		}
	}
	missing := p.missing(n)
	for name, why := range missing {
		p.given[name] = true
		if !asked && (p.goneThen(name) || p.untold[n.id]) {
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
	p.from = nil
	p.sameNumber(n)
}

// knows is the sequence at which each generation was opened that n's rows stand after.
func (p *fleetCopies) knows(n *fleetNode) map[uint32]uint64 {
	out := map[uint32]uint64{}
	p.w.must(n.estate.Read(p.t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(p.t.Context(), `SELECT generation, opener_seq FROM statelog_reanchored WHERE stream = ?`,
			chatlet.Domain{}.Stream().Name)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var gen, seq int64
			if err := rows.Scan(&gen, &seq); err != nil {
				return err
			}
			out[uint32(gen)] = uint64(seq)
		}
		return rows.Err()
	}))
	return out
}

// refusedBy is whether the record at spot was refused behind the one that o is, of a node that counts: it's of a lower
// generation and lies past it on one log.
func (p *fleetCopies) refusedBy(spot fleetSpot, o fleetOpenedOver) bool {
	return p.on(o.fleetSpot) && p.up(o.by) && o.gen > spot.gen && o.seq < spot.seq
}

// returned holds n to what was refused or given up on this log, of which n knows by the record that did it: rows never
// hold a write that was refused, and rows that began empty none that was given up. NOT WHAT REPLACED ROWS WENT ON WITHOUT:
// no record is void by that, and the next generation, opened from what a trimmed log holds, has it again. NOR WHAT A LATER
// GENERATION ON THE LOG WAS OPENED OVER: a database put back held it, and whoever begins empty takes it from there.
func (p *fleetCopies) returned(n *fleetNode) {
	knew := p.knows(n)
	for name := range p.holds(n) {
		spot, landed := p.landed[name]
		if !landed || !p.on(spot) {
			continue
		}
		for _, o := range p.openers {
			if knew[o.gen] == o.seq && p.refusedBy(spot, o) {
				p.finds("BACK: %s holds %s, which was refused behind the record at %d", n.id, name, o.seq)
				break
			}
		}
		if by, void := p.voided[name]; void && !p.without[name] && p.fresh[n.id] && p.on(by) && by.seq > spot.seq && knew[by.gen] == by.seq &&
			!slices.ContainsFunc(p.openers, func(o fleetOpenedOver) bool { return p.on(o.fleetSpot) && o.seq > by.seq && o.rooms[name] }) {
			p.finds("BACK: %s began empty and holds %s, which was given up at %d", n.id, name, by.seq)
		}
	}
}

// refusals holds n's re-anchor, from rows that stood after what knew says, to the writes it leaves out behind a record that
// a trim took: its answer names them or asked about them, unless the log still shows a newer one that those rows stood after.
func (p *fleetCopies) refusals(n *fleetNode, knew map[uint32]uint64, plan statelog.ReanchorPlan) {
	if plan.Refused != nil || plan.Discarded != nil || p.w.facts.Followed != nil ||
		plan.Case != statelog.ReanchorPassed && plan.Case != statelog.ReanchorRestored && plan.Case != statelog.ReanchorRepeated {
		return
	}
	first, shown := p.w.log.first, uint32(0)
	for _, o := range p.openers {
		if p.on(o.fleetSpot) && knew[o.gen] == o.seq && o.seq >= first {
			shown = max(shown, o.gen)
		}
	}
	has := p.holds(n)
	for name, spot := range p.landed {
		if has[name] || !p.on(spot) || spot.seq < first {
			continue
		}
		for _, o := range p.openers {
			if o.gen > shown && o.seq < first && knew[o.gen] == o.seq && p.refusedBy(spot, o) {
				p.finds("NOT SAID: %s leaves out %s, behind the record at %d that a trim took, and nothing names it", n.id, name, o.seq)
				break
			}
		}
	}
}

// counted holds the numbers in what n's operator was asked to the rooms that the log holds and n goes on without from now
// on. NOT WHERE ONLY THE NEWEST IS NAMED, with everything before it.
func (p *fleetCopies) counted(n *fleetNode) {
	in := p.w.facts
	said := in.Skipped.Evicted
	if !n.up() || in.Unheld != nil || in.Followed != nil || in.Skipped.Newest != nil {
		return
	}
	for _, of := range []statelog.SkippedRecords{in.BroughtBack(), in.Behind.Before, in.Behind.Since, in.Behind.Refused,
		in.Behind.GivenUp, in.Behind.Evicted, in.Behind.Lacked} {
		if said += of.Records; of.AtLeast {
			return
		}
	}
	var lost []string
	for name, why := range p.missing(n) {
		if _, void := p.voided[name]; why == onTheLog && !void {
			lost = append(lost, name)
		}
	}
	if len(lost) > said {
		slices.Sort(lost)
		p.finds("UNCOUNTED: %s goes on without %v, and was asked about %d", n.id, lost, said)
	}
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
	for name, spot := range p.landed {
		if was, void := p.voided[name]; !has[name] && p.on(spot) && (!void || !p.on(was)) {
			p.voided[name], p.without[name] = by, p.w.facts.Followed != nil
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
	w.unread = p.unread && p.r.Intn(4) == 0
	p.blind = w.unread
	defer func() { w.unread = false }()
	p.begins[landed] = w.log.first
	p.gives()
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
	if err == nil {
		p.from = nil // by a verb, which asks
		clear(p.open)
	}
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
				env.Writer, uint32(gen)}, held[env.Writer]})
		}
	}
}

// goesOn is n's operator, who asks without a flag and then may give them.
func (p *fleetCopies) goesOn(n *fleetNode) {
	if n.up() {
		return
	}
	defer p.byTheQuestion(n)()
	had, beside, own, knew := p.holds(n), p.running(n), p.owes(n), p.knows(n)
	p.apart = p.passedLost(n) || p.stoodElsewhere(n)
	if plan, err := p.verb(n, false, false); err == nil {
		p.refusals(n, knew, plan)
		p.passes(n, had, beside, 0)
		p.settles(n, own, false, nil)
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
			p.refusals(n, knew, plan)
			p.counted(n)
			p.passes(n, had, beside, ends)
			trimmed := plan.Gone != nil || len(plan.Lost) > 0 || plan.OpenerGone > 0
			p.settles(n, own, true, func(name string) bool { return trimmed || p.saysRead(plan.ReadBefore, name) })
			p.judges(n, had, true, map[string]bool{onTheLog: plan.Discarded != nil || plan.VoidOfEvicted > 0,
				trimmedOff: trimmed, overTrimmed: trimmed})
			p.repeats(n)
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

// stoodElsewhere is whether n's rows, which are of this log, stand on a record that it doesn't hold, an eviction for one.
func (p *fleetCopies) stoodElsewhere(n *fleetNode) bool {
	cp, found := n.checkpoint(p.w.t.Context())
	if !found || cp.At.Seq == 0 || cp.StoredAt.IsZero() || !n.keyed(p.w.log.created) {
		return false
	}
	recs := p.w.log.recs
	return cp.At.Seq > uint64(len(recs)) || !statelog.SameRecord(recs[cp.At.Seq-1].at, cp.StoredAt)
}

// passedLost is whether n's rows, which are of this log, went through a generation record that it lost: the
// newest of their generation that was there as the record they stand on landed.
func (p *fleetCopies) passedLost(n *fleetNode) bool {
	cp, found := n.checkpoint(p.w.t.Context())
	if !found || !n.keyed(p.w.log.created) {
		return false
	}
	for _, o := range slices.Backward(p.openers) {
		if o.gen == cp.At.Generation && statelog.SameRecord(o.created, p.w.log.created) &&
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
		p.unasked(m)
		delete(p.before, m.id)
		p.fresh[m.id] = false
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

// leaves is one node gone for good and evicted by the other, which gives up what only that one had: NOT
// what this node had read, and lost with a database, where the log holds it and its row says it stood there.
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
		p.given[name] = p.given[name] || !has[name] && (w.older || !p.read[n.id][name] || !p.on(p.told[name]))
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

func (p *fleetCopies) replaces(n *fleetNode) { p.replacesWith(n, p.r.Intn(len(p.copies)+1)) }

// replacesWith puts copy i back, or an empty database where there is none.
func (p *fleetCopies) replacesWith(n *fleetNode, i int) {
	if p.read[n.id] == nil {
		p.read[n.id] = map[string]bool{}
	}
	maps.Copy(p.read[n.id], p.holds(n))
	p.stands(n)
	p.reads(n)
	p.fresh[n.id] = i >= len(p.copies) || !p.filled[i]
	if !p.fresh[n.id] {
		p.w.say("  copy %d is put back", i)
		n.replaced(p.copies[i])
		p.from = &p.taken[i]
	} else {
		n.replaced(nil)
		p.from = nil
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
		p.fresh[n.id] = kept == nil
		if p.from = nil; kept != nil {
			p.from = &p.taken[i]
		}
		p.judges(n, nil, false, nil)
		p.goesOn(n)
	}
}

// fleetBefore is the furthest that a database of a node had read before it was replaced, and what it held then.
type fleetBefore struct {
	cp    statelog.Checkpoint
	rooms map[string]bool
}

// reads keeps what n's database holds as it is replaced, unless one before it had read further.
func (p *fleetCopies) reads(n *fleetNode) {
	cp, found := n.checkpoint(p.t.Context())
	if was := p.before[n.id]; found && cp.At.Seq > 0 && (was == nil || !p.asFar(was.cp, cp)) {
		p.before[n.id] = &fleetBefore{cp, p.holds(n)}
	}
}

// asFar is whether rows at a had read no less than rows at b. An earlier log's give way only to a generation of
// a later one.
func (p *fleetCopies) asFar(a, b statelog.Checkpoint) bool {
	switch {
	case !sameLog(a.KeyedTo, b.KeyedTo) && a.KeyedTo.After(b.KeyedTo): //fixedwait:stated instants of the model's clock
		return a.At.Generation > 0
	case !sameLog(a.KeyedTo, b.KeyedTo):
		return b.At.Generation == 0
	case a.At.Generation != b.At.Generation:
		return a.At.Generation > b.At.Generation
	}
	return !b.StoredAt.After(a.StoredAt) //fixedwait:stated instants of the model's clock
}

// owes is what n had read with a database replaced since that neither its rows nor the log hold now. BY THE ROOMS THEY HOLD
// in one generation of one log, not by when their last record was stored: others write on past a place that a restore took.
//
// NOT WHAT A TRIM PASSED WHILE n WAS AWAY ([fleetCopies.trimsTo]), of which docs/guides/retention.md says that nobody is asked.
func (p *fleetCopies) owes(n *fleetNode) (rooms []string) {
	was := p.before[n.id]
	if was == nil || p.w.older {
		return nil
	}
	if cp, found := n.checkpoint(p.t.Context()); found && p.asFar(cp, was.cp) &&
		(!sameLog(cp.KeyedTo, was.cp.KeyedTo) || cp.At.Generation != was.cp.At.Generation) {
		return nil
	}
	has := p.holds(n)
	for name := range was.rooms {
		if spot, told := p.told[name]; told && !has[name] && !p.given[name] && !p.on(spot) && !p.passed[n.id][name] {
			rooms = append(rooms, name)
		}
	}
	return rooms
}

// saysRead is whether an answer that names read says that n had read name's record: it is that very one, or one after it.
func (p *fleetCopies) saysRead(read *statelog.HeldRecord, name string) bool {
	switch spot := p.told[name]; {
	case read == nil:
		return false
	case !sameLog(read.StreamCreatedAt, spot.created):
		return read.StreamCreatedAt.After(spot.created) //fixedwait:stated instants of the model's clock
	case read.Generation != spot.gen:
		return read.Generation > spot.gen
	default:
		return read.Seq > spot.seq || read.Seq == spot.seq && statelog.SameRecord(read.StoredAt, spot.at)
	}
}

// settles is n gone on without rooms, which its own replaced database had read. named is whether the answer says so of one,
// nil where nobody was asked.
func (p *fleetCopies) settles(n *fleetNode, rooms []string, asked bool, named func(name string) bool) {
	delete(p.before, n.id)
	has := p.holds(n)
	for _, name := range rooms {
		switch p.given[name] = !has[name]; {
		case has[name]:
		case !asked:
			p.finds("LOST: %s goes on without %s, which its replaced database had read, with nobody asked", n.id, name)
		case !named(name) && !p.blind:
			p.finds("UNNAMED: %s goes on without %s, which its replaced database had read, and its answer doesn't say so", n.id, name)
		}
	}
}

func (p *fleetCopies) keeps(n *fleetNode) { p.keepsAs(n, p.r.Intn(len(p.copies))) }

func (p *fleetCopies) keepsAs(n *fleetNode, i int) {
	p.copies[i].adopts(n)
	delete(p.w.register, p.copies[i].id)
	p.filled[i], p.taken[i] = true, fleetKept{maps.Clone(p.given), len(p.openers)}
	p.w.say("  copy %d is taken of %s, at %+v", i, n.id, n.stands())
}

func (p *fleetCopies) restores() {
	if !p.twice || p.r.Intn(2) > 0 || !p.restoresLonger() {
		p.restoresShorter()
	}
}

func (p *fleetCopies) restoresShorter() {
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
	p.keepsLog()
	w.log.first = first // [fleetWorld.restored] keeps where the log begins
	w.restored(seq)
	p.goneAgain()
	p.readOn()
}

func (p *fleetCopies) keepsLog() {
	c := p.w.logCopy()
	c.begins = maps.Clone(p.begins)
	p.past = append(p.past, c)
	p.gives()
}

func (p *fleetCopies) gives() { p.gave[p.end()] = maps.Clone(p.given) }

// end is where the log ends.
func (p *fleetCopies) end() (at fleetSpot) {
	l := p.w.log
	if at = (fleetSpot{created: l.created, seq: uint64(len(l.recs))}); at.seq > 0 {
		at.at = l.recs[at.seq-1].at
	}
	return at
}

// restoresLonger brings back a log from before an earlier restore, whole or cut where it went another way than the
// one there is, false where none did.
func (p *fleetCopies) restoresLonger() bool {
	w := p.w
	fits := slices.DeleteFunc(slices.Clone(p.past), func(c fleetLogCopy) bool {
		return !statelog.SameRecord(c.created, w.log.created) || alikeUpTo(c.recs, w.log.recs) == len(c.recs)
	})
	if len(fits) == 0 {
		return false
	}
	c := fits[p.r.Intn(len(fits))]
	same := alikeUpTo(c.recs, w.log.recs)
	seq := same + 1 + p.r.Intn(len(c.recs)-same)
	if p.whole && p.r.Intn(3) > 0 {
		seq = len(c.recs)
	}
	first, known := c.begins[seq]
	if !known {
		first = c.first
	}
	if first > uint64(seq) {
		return false
	}
	p.keepsLog()
	p.begins = maps.Clone(c.begins)
	for _, m := range w.nodes {
		p.untold[m.id] = p.cantTell(m, c.recs, first)
	}
	w.comesBack(c, seq, first)
	p.undecided()
	p.readOn()
	clear(p.untold)
	return true
}

// cantTell is whether m's rows end right below first, where a log of recs begins that had another record there. NOT JUDGED
// (issue 3918): that record is gone, and where no row of a trim's says which it was, m goes on as if it were its own.
func (p *fleetCopies) cantTell(m *fleetNode, recs []fleetRecord, first uint64) bool {
	at, now := m.stands(), p.w.log.recs
	return at.live && at.seq > 0 && at.seq+1 == first && at.seq <= uint64(len(now)) &&
		!statelog.SameRecord(recs[at.seq-1].at, now[at.seq-1].at)
}

// undecided has given up what was, the last time the log ended where it does again: what lies on the one that is back
// counts or is asked about, whatever was said of it on another. Not what it shows no more of than that a trim took it.
func (p *fleetCopies) undecided() {
	p.goneAgain()
	was := p.gave[p.end()]
	for name, spot := range p.told {
		switch {
		case was[name]:
			p.given[name] = true
		case p.given[name] && p.shows(spot):
			delete(p.given, name)
			p.open[name] = true
		}
	}
}

// goneAgain has given up again what a longer log had made undecided, where the next restore took it before anybody acted.
func (p *fleetCopies) goneAgain() {
	for name := range p.open {
		if !p.shows(p.told[name]) {
			p.given[name] = true
			delete(p.open, name)
		}
	}
}

// shows is whether the log holds the record at s, which no trim took.
func (p *fleetCopies) shows(s fleetSpot) bool { return p.on(s) && s.seq >= p.w.log.first }

// readOn is every node reading the log that a restore left.
func (p *fleetCopies) readOn() {
	for _, m := range p.w.nodes {
		m.build()
		m.sync()
		p.judges(m, nil, false, nil)
	}
}

// trimsTo is the trim, up to first. A NODE WHOSE ROWS AREN'T THE LIVE LOG'S and still hold what that lost there was away
// meanwhile, and isn't asked about it later: THE LIMIT that docs/guides/retention.md states. By its rows alone, never by
// whether it asks, which is the engine's word. One that is up has the log's rows, so what it loses after the trim, by a
// snapshot or a database put back, is asked about all the same.
//
// The engine's trim waits for every node that has a row in the register, so the one away stands for one that joined after
// the backup that was put back.
func (p *fleetCopies) trimsTo(first uint64) {
	for _, n := range p.w.nodes {
		if n.onLog() {
			continue
		}
		for name := range p.holds(n) {
			if spot, told := p.told[name]; told && statelog.SameRecord(spot.created, p.w.log.created) && spot.seq < first && !p.on(spot) {
				if p.passed[n.id] == nil {
					p.passed[n.id] = map[string]bool{}
				}
				p.passed[n.id][name] = true
			}
		}
	}
	p.w.trimmedTo(first)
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
	p.trimsTo(first)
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
			p.trimsTo(last + 1 + uint64(r.Intn(int(at-last))))
		}
	}
	leave()
	if r.Intn(4) == 0 {
		p.restores()
	}
	p.replaces(n)
}

// leads is another leader of the broker, in the histories that have some, whose clock can be hours off.
func (p *fleetCopies) leads() {
	if p.skews && p.r.Intn(2) == 0 {
		p.w.log.skew = time.Duration(p.r.Intn(7)-3)*time.Hour + time.Nanosecond
		p.w.say("  another leader, its clock %v off", p.w.log.skew)
	}
}

// writesSome is from least up to below least and most rooms, by whoever, and everybody reads them.
func (p *fleetCopies) writesSome(least, most int) {
	for range least + p.r.Intn(most) {
		p.writes(p.w.nodes[p.r.Intn(len(p.w.nodes))])
	}
	for _, m := range p.w.nodes {
		m.sync()
	}
}

// allGoOn is every node that a restore stopped going on, each by its peer's rows or its operator.
func (p *fleetCopies) allGoOn() {
	for range 4 {
		for _, m := range slices.Clone(p.w.nodes) {
			if len(p.w.nodes) > 1 {
				p.takes(m)
			}
			if !m.up() {
				p.goesOn(m)
			}
		}
	}
}

// cutOff is a log restored from a copy that is too old twice, the second time below the reanchor over the first, whose
// record is cut off with that. The other node may write behind the first one, which it hasn't read. Mostly a trim takes
// the second one's, and rows from in between may be put back. Then a longer copy is back, the first one's or that from
// before both, and in half of them a database began empty between the first two.
func (p *fleetCopies) cutOff() {
	w, r := p.w, p.r
	p.writesSome(5, 4)
	if r.Intn(3) == 0 {
		p.trims()
	}
	p.restoresShorter()
	if len(w.nodes) > 1 {
		p.goesOn(w.nodes[0])
		for range r.Intn(3) {
			p.writesBy(w.nodes[1], w.nodes[1].writesUnread)
		}
	}
	p.allGoOn()
	p.writesSome(0, 3)
	if r.Intn(2) == 0 && len(w.nodes) > 1 {
		p.leavesAt(1)
	}
	n := w.nodes[0]
	if r.Intn(2) == 0 {
		p.replacesWith(n, len(p.copies))
		p.allGoOn()
	}
	p.keepsAs(n, 0)
	p.restoresShorter()
	p.allGoOn()
	p.writesSome(2, 3)
	if r.Intn(3) > 0 {
		p.trims()
	}
	if r.Intn(3) > 0 {
		p.replacesWith(n, 0)
		p.allGoOn()
	}
	p.writesSome(0, 2)
	p.restoresLonger()
	p.allGoOn()
	p.writesSome(0, 2)
	if r.Intn(2) == 0 {
		p.replacesWith(n, len(p.copies))
		p.allGoOn()
	}
}

// toAndFro is two logs of one stream that take turns, the longer one and the one that a went on with alone. On the longer one
// b, which never read of that, writes on, and a, which then gives that up, loses its database before the other is back. Or a
// trim takes the beginning of both, and with it the record of a's reanchor, whose rows from right after it are put back.
func (p *fleetCopies) toAndFro() {
	w, r := p.w, p.r
	a, b := w.nodes[0], w.nodes[len(w.nodes)-1]
	on := func() {
		for range 4 {
			p.goesOn(a)
		}
	}
	some := func(least, most int, by *fleetNode) {
		for range least + r.Intn(most) {
			p.writes(by)
		}
		by.sync()
	}
	p.writesSome(6, 4)
	p.whole = true
	trimmed := r.Intn(2) == 0
	if trimmed {
		p.trims()
		p.writesSome(1, 3)
	}
	p.restoresShorter()
	on()
	p.keepsAs(a, 0)
	some(2, 7, a)
	if trimmed {
		if len(w.nodes) > 1 {
			p.leavesAt(1)
		}
		p.trims()
		p.replacesWith(a, 0)
		p.allGoOn()
		some(0, 2, a)
	}
	p.restoresLonger()
	if len(w.nodes) > 1 {
		some(0, 3, b)
		p.leavesAt(1)
	}
	p.allGoOn()
	for range 1 + r.Intn(2) {
		if some(0, 2, a); r.Intn(4) > 0 {
			p.replacesWith(a, len(p.copies))
			p.allGoOn()
		}
		if p.restoresLonger(); r.Intn(4) == 0 {
			p.replacesWith(a, len(p.copies))
		}
		p.allGoOn()
	}
}

// twiceOver is a log restored from a copy that is too old, gone on with there, and then restored from a longer one: over
// rows that hold all of it, or that a trim had left without its beginning. Now and then a node writes on the older copy
// before it looks at that, or behind a peer's reanchor that it hasn't read. Then one goes on again, now and then with a
// database put back, and in some either log is brought back once more.
func (p *fleetCopies) twiceOver() {
	w, r := p.w, p.r
	some, on := p.writesSome, p.allGoOn
	w.floorStays = r.Intn(4) == 0
	some(3, 5)
	n := w.nodes[r.Intn(len(w.nodes))]
	p.keeps(n)
	if r.Intn(2) == 0 {
		some(0, 3)
		p.trims()
		p.replaces(n)
		p.leads()
		on()
		p.leads()
	}
	some(0, 3)
	p.restoresShorter()
	p.leads()
	for range r.Intn(3) {
		p.writesBy(n, n.writesUnread)
	}
	if m := w.nodes[r.Intn(len(w.nodes))]; m != n && r.Intn(2) == 0 {
		p.goesOn(n)
		for range r.Intn(3) {
			p.writesBy(m, m.writesUnread)
		}
	}
	on()
	p.leads()
	some(0, 3)
	if r.Intn(3) == 0 { // a trim between the two, and rows from before it
		if r.Intn(2) == 0 {
			p.keeps(n)
		}
		some(1, 3)
		p.trims()
		p.replaces(n)
		on()
		some(0, 2)
	}
	if r.Intn(4) == 0 {
		p.replaces(n)
		on()
	}
	p.restoresLonger()
	on()
	some(0, 2)
	if r.Intn(2) == 0 {
		p.replaces(n)
		on()
	}
	// THE OTHER LOG AGAIN, the older one with its own reanchor among them, once or twice.
	for range r.Intn(3) {
		p.leads()
		p.restoresLonger()
		on()
		some(0, 2)
		if r.Intn(2) == 0 {
			p.replaces(n)
			on()
		}
	}
}

// behind is a node's rows right after its reanchor of a restored log, put back once a trim took the record of that: a
// peer wrote on that hadn't read of it, or a longer copy was restored in between, or both. The peer is gone then, or not.
func (p *fleetCopies) behind() {
	w, r := p.w, p.r
	a, b := w.nodes[0], w.nodes[1]
	some := func(most int, by ...*fleetNode) {
		for range r.Intn(most + 1) {
			p.writes(by[r.Intn(len(by))])
		}
	}
	w.floorSilent = r.Intn(4) == 0
	some(3, a, b)
	p.writes(a)
	p.writes(a)
	a.sync()
	b.sync()
	p.restoresShorter()
	for range 4 {
		p.goesOn(a)
	}
	p.keepsAs(a, 0)
	for range r.Intn(3) {
		p.writesBy(b, b.writesUnread)
	}
	some(3, a)
	if r.Intn(2) == 0 {
		p.restoresLonger()
		some(2, a, b)
	}
	for range 3 {
		for _, m := range w.nodes {
			p.takes(m)
			p.goesOn(m)
		}
	}
	some(2, a, b)
	p.trims()
	if r.Intn(4) > 0 {
		p.leavesAt(1)
	}
	p.stands(a)
	p.reads(a)
	w.say("  copy 0 is put back")
	a.replaced(p.copies[0])
	p.from, p.fresh[a.id] = &p.taken[0], false
	p.judges(a, nil, false, nil)
	for range 3 {
		if p.goesOn(a); len(w.nodes) > 1 {
			p.takes(a)
		}
	}
}

// parts is a generation one node opens and both stand in, or one only passes by, and then that node gone for
// good, before or after the other's database is replaced.
func (p *fleetCopies) parts() {
	w, r := p.w, p.r
	some := func(most int) {
		for range r.Intn(most) {
			p.writes(w.nodes[r.Intn(len(w.nodes))])
		}
		for _, m := range w.nodes {
			m.sync()
		}
	}
	some(4)
	p.keeps(w.nodes[1])
	some(4)
	if r.Intn(2) == 0 {
		p.restores()
	} else {
		w.deleted()
		clear(p.begins)
	}
	w.nodes[0].sync()
	p.goesOn(w.nodes[0])
	some(4)
	if r.Intn(4) > 0 {
		p.takes(w.nodes[1])
	}
	some(4)
	if r.Intn(2) == 0 {
		p.trims()
	}
	b := w.nodes[1]
	if r.Intn(4) > 0 {
		p.replaces(b)
	}
	p.leavesAt(0)
	if r.Intn(4) == 0 {
		p.replaces(b)
	}
}

func newFleetCopies(t *testing.T, seed int64, names ...string) *fleetCopies {
	p := &fleetCopies{t: t, w: newFleetWorld(t, names...), r: rand.New(rand.NewSource(seed)), next: 100, twice: seed >= 11_000_000,
		skews: seed >= 11_000_000 && seed%4 == 2,
		told:  map[string]fleetSpot{}, landed: map[string]fleetSpot{}, fresh: map[string]bool{}, without: map[string]bool{},
		given: map[string]bool{}, voided: map[string]fleetSpot{}, begins: map[int]uint64{}, gave: map[fleetSpot]map[string]bool{}, open: map[string]bool{},
		untold: map[string]bool{},
		read:   map[string]map[string]bool{}, stood: map[string][]fleetOpenedOver{}, before: map[string]*fleetBefore{},
		passed: map[string]map[string]bool{}}
	for range 3 {
		p.copies = append(p.copies, p.side())
	}
	p.aside, p.filled, p.taken = p.side(), make([]bool, len(p.copies)), make([]fleetKept, len(p.copies))
	p.w.runs = map[string]bool{}
	for _, n := range p.w.nodes {
		p.w.runs[n.id] = true
	}
	return p
}

// fleetCopiesLive is one such history, of two nodes from pair on. In one that is alone, one of them soon loses
// its database once a trim took the record that opened its generation. In one that parts, one of the two soon
// leaves the other with a database put back, on a register that a verb may fail to read or an older build wrote. From
// eleven million up the log is restored more often, and as often as not from a copy longer than the one before; from
// twelve million up every one starts with what lies behind a trimmed reanchor, from thirteen million up with one that a
// second restore cut off, and from fourteen million up with two logs that take turns.
func fleetCopiesLive(t *testing.T, seed int64, pair, alone, parts, asks bool) *fleetWorld {
	names := []string{"a"}
	if pair {
		names = append(names, "b")
	}
	p := newFleetCopies(t, seed, names...)
	w, r := p.w, p.r
	if asks {
		w.asksAs(seed)
	}
	deletes := r.Intn(2) == 0
	if alone {
		p.alone()
	}
	if p.twice && !alone && !parts {
		switch {
		case seed >= 14_000_000:
			p.toAndFro()
		case seed >= 13_000_000:
			p.cutOff()
		case seed >= 12_000_000:
			p.behind()
		default:
			p.twiceOver()
		}
	}
	if parts {
		w.older, p.unread = r.Intn(4) == 0, r.Intn(2) == 0
		p.parts()
	}
	if asks && w.asks.rare.Intn(2) == 0 {
		p.firstRecord()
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
		case k < 80 || p.twice && k >= 95:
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
		p.silent()
		if asks && len(w.nodes) > 1 {
			switch w.asks.r.Intn(12) {
			case 0, 1:
				p.movesAside()
			case 2:
				p.readsAlone()
			}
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
	return w
}

// THE THREE RULES OVER COPIES OF THE DATABASE PUT BACK AT WILL: nothing is lost that nobody was asked
// about, no two databases under one number hold other rows, and the last node is always told a way on.
//
// Mutations: compare a generation's number with a deleted log's; take rows for the log's own once a
// trim left nothing to compare; drop what nobody accepted.
func TestCopiesPutBackKeepTheRules(t *testing.T) {
	t.Parallel()
	for name, seed := range map[string]int64{
		"an empty database on a trimmed log":               7000014,
		"an older copy below a trimmed log":                7000128,
		"the same after another restore":                   7000410,
		"one node, a deletion":                             7000001,
		"two nodes, one leaves":                            8000001,
		"two nodes, the broker stops answering meanwhile":  8000003,
		"a flag for what the log could have given back":    7000116,
		"the same beside another node":                     8000020,
		"the peer whose generation it stood in is gone":    9000001,
		"rows and log back to before a room came back":     10070175,
		"a second trim took again what a restore gave":     10070067,
		"the same after a deletion":                        10090111,
		"a generation's number was given out twice":        10090179,
		"a room only an old copy holds, trimmed since":     10090106,
		"a trim took the record of a generation gone past": 10150304,
		"a trim took what the first reanchor went without": 11000273,
		"rows hold an eviction the log lost":               11000056,
		"a trim's list on a log written anew":              12000276,
		"a reanchor that is over stays over":               13000092,
		"given up on one log, open on the other":           13000131,
		"the same, and taken again":                        14000355,
		"written onto a log that shows no opener":          14000323,
		"a generation gone past is back":                   14000134,
		"what an evicted node wrote counts as asked about": 11700007,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleetLives(t, seed)
		})
	}
}

// ROWS AND LOG PUT BACK TO ONE EARLIER POINT LOSE NOTHING NEW: what b's operator had given up as the copy was taken is
// given up there. While the log still holds the generation in which the room was back, the same copy is asked about, and
// a copy from before anything was given up excuses nothing at all.
//
// Mutations: excuse whichever copy is put back; excuse it on a log that goes on past the record, or where no record
// brought the room back.
func TestTheJudgeGoesBackWithTheRowsAndTheLog(t *testing.T) {
	t.Parallel()
	p := newFleetCopies(t, 1, "b")
	w, b, forced := p.w, p.w.nodes[0], func() {
		t.Helper()
		_, err := p.verb(p.w.nodes[0], true, false)
		if p.judges(p.w.nodes[0], nil, true, map[string]bool{trimmedOff: true, overTrimmed: true}); err != nil {
			p.w.fails("b with the force flag stays out: %v", err)
		}
	}
	p.writes(b)
	p.writes(b)
	const whole, without = 1, 0
	p.keepsAs(b, whole)
	w.trimmedTo(2)
	b.replaced(nil)
	forced() // without the first room
	p.keepsAs(b, without)
	if p.from = &p.taken[without]; p.goneThen("room-101") {
		w.fails("the copy excuses a room that nothing has brought back since")
	}
	p.from = nil
	before := len(w.log.recs)
	b.replaced(p.copies[whole])
	forced() // with it again
	b.replaced(p.copies[without])
	p.from = &p.taken[without]
	if p.judges(b, nil, false, nil); p.goneThen("room-101") || b.up() {
		w.fails("b goes on with nobody asked, though the log holds the generation where the room was back")
	}
	if _, err := p.verb(b, false, false); err == nil {
		w.fails("b goes on without the room and no flag")
	}
	w.restored(before)
	b.build()
	b.sync()
	if p.from = &p.taken[whole]; p.goneThen("room-101") {
		w.fails("a copy from before the loss excuses it")
	}
	p.from = &p.taken[without]
	if p.judges(b, nil, false, nil); len(p.found) > 0 || !b.up() {
		w.fails("the judge finds %q with b up %v, want nothing", p.found, b.up())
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
