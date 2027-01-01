package shortcopy

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
)

// led is the newest lead of a mailbox's log that this member knows of. A SHORT LEADER MAKES THE OTHERS SHORT: as it hands mail out,
// it steps over what its copy lacks, and the others drop that, with no start and no silence. And a member that starts while it leads,
// or comes back after it was cut off, takes its copy over. Each can happen within one lead, however brief. So a leader that doesn't
// count as whole ends what was met before it, and what was called whole for that.
type led struct {
	term   uint64
	leader peerID
	// open is whether nobody knows yet if a leader since the last one judged was whole: until its answer is there NOTHING IS
	// CALLED WHOLE. since is when that began, and any that one led, or may have, whom nobody can name, so every member may be it.
	open, any bool
	since     time.Time
	// before is who led since then and gave way to another one while that wasn't known: each is judged beside leader, for it may
	// have cut down what the next one didn't.
	before []peerID
	// met is whether this member's own copy had met every other one when that began.
	met bool
	// but is the one leader in doubt since then, where there is one alone. What this copy may have lost to it, it lacks itself:
	// SO IT NEEDN'T BE MET AGAIN, and all the others do. Else a member that crashes, leads for a moment and never comes back could
	// not be removed, for nobody would call a copy whole without it. That ends once its copy may have been filled again
	// ([record.filledSince]), for then it may hold what the others lost to it.
	but peerID
	// from is when another member was last heard before but led, and then how each other one's copy stood before this lead.
	from time.Time
	then map[peerID]stood
	// silent is who is in doubt since then for nothing but their silence, and undo what that ended ([record.heardLate]).
	silent []peerID
	undo   *undone
	// late is whether that lasts for so long that the copies meet again meanwhile ([record.awaitsWord]).
	late bool
	// short is whether this member's own copy was before this lead, and lacks that a count behind one entry showed it to.
	short, lacks bool
	// heard is when another member than but was last heard, and silence the longest that nobody was since open began.
	heard   time.Time
	silence time.Duration
}

// undone is what a lead ended of a stream, noted as it did: how the others' copies stood, which of them were in no doubt, the one leader
// in doubt before it, and whether this member's own copy had met them all. at is when that lead was first seen.
type undone struct {
	at    time.Time
	then  map[peerID]stood
	clear []peerID
	but   peerID
	met   bool
	// mustMeet is whether they had to meet before it already.
	mustMeet bool
}

// stood is how another member's copy stood when it was last heard before a lead. BY THAT IT IS JUDGED ONCE THE LEAD CHANGES, as the new
// leader and as one that may have been cut down since, and only what happened since makes that worse: its member crashed or started in
// doubt, a leader in doubt came, it held fewer at looks a minute apart or behind the same entry as this member's ([record.lacksLevel]),
// stopped being written or was made anew, or this member's own was found short, which it was held against. ONE LOOK DOESN'T, for under
// mail a whole copy shows a few letters less now and then. What nobody knows is in doubt.
type stood struct {
	// held is what it showed.
	held streamCopy
	// whole is whether it counted as whole ([record.countsWhole]), and seems whether by one look at least ([record.seemsWhole]). whole
	// outlasts the ONE leader in doubt ([led.but]): in doubt by that alone, a copy cuts nobody down any further.
	whole, seems bool
}

// stands notes how the copies of stream's other members stand now, for the next lead. A member's word counts from the next reading of
// the own log on that still shows the same lead: until then it may have come from after a new one.
func (r *record) stands(stream string, l *led, mine streamCopy, now time.Time) {
	maps.DeleteFunc(l.then, func(m peerID, is stood) bool {
		return !slices.Contains(mine.members, m) || is.held.group != mine.group // A new group has other copies.
	})
	_, short := r.fullest(stream)
	if short = short || l.lacks; short || !l.open {
		l.short = short
	}
	for _, m := range mine.members {
		if m == r.self {
			continue
		}
		p, is, said := pair{stream, m}, l.then[m], r.said[m]
		if told := r.told(p); short || told == copyLacking || told == copyStopped || r.shorter[p].stands() {
			is.whole, is.seems = false, false
		} else if !l.open && said.at.Before(now) {
			is.held, is.whole, is.seems = said.copies[stream], is.whole || r.clear(p), is.seems || r.seemsWhole(p) || r.clear(p)
		}
		l.then[m] = is
	}
}

// startsInDoubt notes that member's copy may have been cut down as its server started, or before that by a crash. seems is whether
// each that may have cut it down was found whole at one look at least.
func (l *led) startsInDoubt(member peerID, crashed, seems bool) {
	is := l.then[member]
	is.whole = is.whole && !crashed && l.but != ""
	is.seems = is.seems && seems
	l.then[member] = is
	if !seems {
		l.silent, l.undo = nil, nil
	}
}

// sparesNone ends that one leader alone is in doubt, and with it that a copy it may have cut down is any better for that.
func (l *led) sparesNone() {
	l.but = ""
	for m, is := range l.then {
		is.whole = false
		l.then[m] = is
	}
}

// newLeads takes what own, this member's copies as they were just read, tell of who leads each mailbox's log.
//
// ITS OWN LOG'S TERM TELLS THAT, for a new leader's first entry moves it before it cuts anything. A name alone doesn't: a log
// that catches up takes the new term on and still names the leader before. So where the name stays, any member may have led.
// Where two copies count one while the other is refilled, it begins anew: no server leads before it has caught up.
func (r *record) newLeads(own map[string]streamCopy, now time.Time) {
	maps.DeleteFunc(r.led, func(stream string, _ *led) bool {
		mine := own[stream]
		return !mine.dropsOnAcks || len(mine.members) < 2 && !mine.unnamed()
	})
	for stream, mine := range own {
		if mine.alone() {
			r.sole[stream] = mine.created
		}
		if !mine.dropsOnAcks || len(mine.members) < 2 {
			continue
		}
		l := r.led[stream]
		if l == nil {
			l = &led{term: mine.term, leader: mine.ledBy, open: mine.term > 0 && mine.ledBy == "", since: now, heard: now, then: map[peerID]stood{}}
			r.led[stream] = l
			r.stands(stream, l, mine, now)
			continue
		}
		before := l.heard
		r.filledSince(stream, l, mine, now)
		l.late = l.undo != nil && now.Sub(l.undo.at) > 2*lookEvery
		untold := mine.term == 0 && l.term != 0 // The log doesn't run, and whoever leads now can't be told.
		if untold || mine.term != l.term || mine.ledBy != "" && l.leader != "" && mine.ledBy != l.leader {
			if !l.open {
				l.met = r.met[stream]
				if l.but == "" {
					l.from = before
				}
			}
			if !untold {
				l.any = l.any || mine.term != l.term && (mine.term != l.term+1 || l.leader == "" || mine.ledBy == l.leader)
				if l.open && l.leader != "" {
					l.before = append(l.before, l.leader)
				}
				l.term, l.leader = mine.term, mine.ledBy
			}
			l.open, l.since = true, now
		}
		if l.leader == "" {
			l.leader = mine.ledBy
		}
		r.stands(stream, l, mine, now)
		if l.open && l.leader != "" && !untold {
			r.judgesLead(stream, l, mine.members, now)
		}
	}
}

// judgesLead ends what was found of stream's copies where one of its members that may have led since l began to be open didn't
// count as whole before that, or came to be in doubt since ([stood]). One that nobody hears any more is such a one, for nobody can
// tell what it held. THIS MEMBER ITSELF IS ONE WHERE ITS COPY WAS SHORT: the others have what it holds then, so its stop goes on by one
// look, but all of them may lack the same. Not before it leads: until then a full copy has to vouch for it, or its alarm never ends while a
// third member is away.
func (r *record) judgesLead(stream string, l *led, members []peerID, now time.Time) {
	may := members
	if !l.any {
		may = slices.Compact(slices.Sorted(slices.Values(append([]peerID{l.leader}, l.before...))))
	}
	told, bad, seem, silent, was := true, []peerID(nil), true, true, maps.Clone(l.then)
	for _, m := range may {
		p := pair{stream, m}
		switch answered := !r.said[m].at.Before(l.since); {
		case m == r.self && l.short:
			bad, silent = append(bad, m), false
		case m == r.self:
		case !answered && now.Sub(l.since) <= freshFor:
			told = false
		case answered && (l.then[m].whole || r.clear(p)):
		default:
			bad = append(bad, m)
			is := l.then[m]
			_, heard := r.said[m] // One never heard yet is judged by its first answer ([record.heardLate]).
			silent = silent && (!answered && (is.whole || !heard) || slices.Contains(l.silent, m))
			seem = seem && answered && (is.seems || r.seemsWhole(p))
			is.whole = false
			l.then[m] = is
		}
	}
	if len(bad) > 0 {
		r.keepsUndone(stream, l, was, bad, silent)
		r.endsMet(stream, l, members, seem)
	}
	if !told {
		return
	}
	switch {
	case len(bad) == 0, len(bad) == 1 && bad[0] == l.but:
	case len(bad) == 1 && bad[0] != r.self && l.met && l.silence <= 2*lookEvery:
		l.but = bad[0]
	default:
		l.sparesNone()
	}
	l.open, l.any, l.before, l.silence = false, false, nil, 0
}

// keepsUndone keeps what bad, the leaders in doubt, are about to end of what the others' copies stood like, was. silent is that nothing
// but their silence speaks against them.
func (r *record) keepsUndone(stream string, l *led, was map[peerID]stood, bad []peerID, silent bool) {
	if !silent {
		l.silent, l.undo = nil, nil
		return
	}
	if l.undo == nil {
		l.undo = &undone{at: l.since, then: was, but: l.but, met: l.met, mustMeet: r.mustMeet[stream]}
		for m := range was {
			if _, cut := r.cut[pair{stream, m}]; !cut {
				l.undo.clear = append(l.undo.clear, m)
			}
		}
	}
	for _, m := range bad {
		if !slices.Contains(l.silent, m) {
			l.silent = append(l.silent, m)
		}
	}
}

// heardLate judges member anew, whose answer server gave, where a lead of its own was in doubt for its silence alone. IT WAS WHOLE BEFORE
// THAT, AND A SERVER THAT RUNS ON OR STOPPED CLEANLY LOSES NOTHING, so it had nobody drop anything: all is as if it had answered in time.
// Else an ordinary restart that takes longer would have every copy meet the others again, and one that stands still meets none.
//
// ONE THAT THIS MEMBER NEVER HEARD BEFORE says so itself: how its last run ended, and whether its copy had met the others.
//
// NOT ONE THAT HELD FEWER AT TWO LOOKS IN A ROW BEFORE ITS SILENCE, nor one filled again since, for that was short. And nothing comes back
// where something else spoke against a copy meanwhile: a crash, a loss, another leader, one copy fewer for a refill.
func (r *record) heardLate(member peerID, server string) {
	was, heard := r.said[member]
	for stream, l := range r.led {
		if !slices.Contains(l.silent, member) {
			continue
		}
		s := r.shorter[pair{stream, member}]
		if (!heard || was.server != server) && r.runs[member].unproven(stream) || s.last.After(s.since) || !r.runs[member].refilledAt(stream).Before(l.undo.at) {
			l.silent, l.undo = nil, nil
			continue
		}
		if l.silent = slices.DeleteFunc(l.silent, func(m peerID) bool { return m == member }); len(l.silent) > 0 {
			continue
		}
		l.then, l.but = l.undo.then, l.undo.but
		for _, m := range l.undo.clear {
			delete(r.cut, pair{stream, m})
		}
		if l.undo.met {
			r.met[stream], l.met = true, true
		}
		if r.mustMeet[stream] = l.undo.mustMeet; !l.undo.mustMeet {
			delete(r.mustMeet, stream)
		}
		l.silent, l.undo = nil, nil
	}
}

// unmeets has this member's own copy of stream meet every other one anew.
func (r *record) unmeets(stream string) {
	delete(r.met, stream)
	r.mustMeet[stream] = true
	r.disproves(pair{stream, r.self})
	if l := r.led[stream]; l != nil {
		l.met = false
		if l.undo != nil {
			l.undo.met, l.undo.mustMeet = false, true
		}
	}
}

// lacksLevel notes that member's copy of the stream p names, the other's or this member's own, holds fewer than the one beside it behind
// the same entry, by more than was just read: SOMETHING IS GONE FROM IT, before looks a minute apart say so. Once it leads, the others
// drop that too, and no look tells it any more.
func (r *record) lacksLevel(p pair, member peerID) {
	l := r.led[p.stream]
	if l == nil {
		return
	}
	if l.silent, l.undo = nil, nil; member == r.self {
		l.lacks = true
	} else {
		l.then[member] = stood{held: l.then[member].held}
	}
}

// endsMet has every copy of stream meet the others anew, since any of them may have been cut down. seem is whether each leader in
// doubt was heard since and had been found whole at one look at least, which one back from a crash isn't ([record.proves]). THEN THE
// OTHERS KEEP THEIR OWN ONE LOOK, by which a stop goes ([cut.once]), and lose only what they met: else each member that just started
// would have to stay up while mail comes.
func (r *record) endsMet(stream string, l *led, members []peerID, seem bool) {
	delete(r.met, stream)
	r.mustMeet[stream] = true
	r.disproves(pair{stream, r.self})
	for _, m := range members {
		if m == r.self {
			continue
		}
		p, is := pair{stream, m}, l.then[m]
		if is.seems || r.seemsWhole(p) {
			r.cut[p] = cut{held: is.held, once: seem}
		}
		is.seems = is.seems && seem
		l.then[m] = is
		r.disproves(p)
	}
}

// filledSince ends that l's leader in doubt needn't be met once its copy of stream may have been filled again. ITS SERVER SAYS SO
// at each start, with the time ([Begun]), and while it runs the group has one copy fewer meanwhile. That shows for longer than two
// looks are apart, so only a member that heard nobody for as long can have missed it. A FALSE ONE COSTS A WAIT: that server is
// running then, and can be met.
func (r *record) filledSince(stream string, l *led, mine streamCopy, now time.Time) {
	last := l.heard
	for m, said := range r.said {
		if m != l.but && said.at.After(last) {
			last = said.at
		}
	}
	gap := now.Sub(l.heard)
	if last.After(l.heard) {
		gap = last.Sub(l.heard)
	}
	if l.open {
		gap = max(gap, l.silence)
	}
	l.silence = gap
	l.heard = last
	if mine.lowered || mine.moving {
		l.silent, l.undo = nil, nil
	}
	if l.but == "" {
		return
	}
	_, holdsMore := r.differs[pair{stream, l.but}].told()
	if holdsMore || mine.lowered || mine.moving || !slices.Contains(mine.members, l.but) || l.silence > raiseAfter ||
		!r.runs[l.but].refilledAt(stream).Before(l.from) {
		l.sparesNone()
	}
}

// mayBeCut is whether the copy p names is a mailbox's that may have been cut down, by its member's start or by a new leader, or was
// found whole at one look alone, and hasn't met one twice since. ONE LOOK THAT FINDS THE TWO ALIKE DOESN'T END THAT: while a mailbox
// is read, a short copy holds as many as a whole one now and then. Beside one that stands still none is met, and [record.remains]
// judges it.
func (r *record) mayBeCut(p pair) bool {
	_, cut := r.cut[p]
	_, alone := r.still[p.stream]
	return cut && !alone && r.mailbox(p)
}

// leadOpen is whether it isn't known yet that who leads stream's log now holds all.
func (r *record) leadOpen(stream string) bool {
	l := r.led[stream]
	return l != nil && l.open
}

// awaitsWord is whether the copies of stream have to meet for a leader's silence alone, and its answer may still end that. A SERVER UNDER LOAD
// IS SILENT FOR LONGER THAN TEN SECONDS NOW AND THEN, and closer looks at all it led would be more load. One that stays away is waited for
// no longer than a cut-off lasts: else nobody could call a copy whole without it.
func (r *record) awaitsWord(stream string) bool {
	l := r.led[stream]
	return l != nil && l.undo != nil && !l.late
}

// needsNot is whether member's copy of stream needn't meet m's again: this member's own, beside [led.but]'s.
func (r *record) needsNot(stream string, member, m peerID) bool {
	l := r.led[stream]
	return member == r.self && l != nil && l.but != "" && l.but == m
}

// leadsPend is whether the next look can't wait for lookEvery for what a leader may have cut.
func (r *record) leadsPend() bool {
	for _, l := range r.led {
		if l.open || l.but != "" {
			return true
		}
	}
	return false
}

// ownTerms notes in own, this member's copies as they were just counted, the term of each mailbox's log and who leads it. AFTER THE
// COUNTS: a leader that came in between is told of then, and one that comes later cuts nothing that was counted.
func (w *Watch) ownTerms(own map[string]streamCopy) {
	groups := []string{}
	for _, c := range own {
		if c.dropsOnAcks {
			groups = append(groups, c.group)
		}
	}
	logs := w.ownLogs(groups)
	for stream, c := range own {
		if log, runs := logs[c.group]; runs && c.dropsOnAcks {
			c.term, c.ledBy = log.Term, peerID(log.Leader)
			own[stream] = c
		}
	}
}

// refillsTold is how many streams a member names at its start among those whose copies it had made anew ([Begun]): each of its
// answers carries them, and each takes some sixty bytes.
const refillsTold = 100

// refillsIn is when each copy in storeDir was last made anew, as far as its old blocks are kept, as a word for the other members.
// Past refillsTold the oldest are left out, and the empty name stands for them all, with the newest time among those. Where that
// can't be read, any may have been until now.
func refillsIn(storeDir string, now time.Time) string {
	at := map[string]time.Time{}
	kept, err := setAsideIn(storeDir, nil, func(string) bool { return true }, now)
	if err != nil {
		logging.Get("shortcopy").Warn("short_copies_unread", "error", err,
			"detail", "which copies this member had refilled can't be read, so the others take any of them for one until they have compared it")
		at[""] = now.UTC()
	}
	for _, a := range kept {
		if !a.used && a.Outcome != outcomeUntold && a.At.After(at[a.Stream]) {
			at[a.Stream] = a.At.UTC()
		}
	}
	if len(at) == 0 {
		return ""
	}
	newest := slices.SortedFunc(maps.Keys(at), func(a, b string) int { return at[b].Compare(at[a]) })
	for _, stream := range newest[min(len(newest), refillsTold):] {
		if at[stream].After(at[""]) {
			at[""] = at[stream]
		}
		delete(at, stream)
	}
	body, err := json.Marshal(at)
	if err != nil {
		return ""
	}
	return string(body)
}

// refilledAt is when r's member last had its copy of stream made anew, by this member's clock, zero where it told of none.
func (r run) refilledAt(stream string) time.Time {
	at, rest := r.refilled[stream], r.refilled[""]
	if rest.After(at) {
		return rest
	}
	return at
}
