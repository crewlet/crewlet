package shortcopy

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// place is where a copy stood in its stream's raft log while its messages were counted: every entry up to index was
// applied, and none after it was confirmed. Zero is a copy that was at work, or whose log nobody looked at.
//
// term is that of the log's LAST entry, which may lie behind index. It is enough: two logs whose last entries are of one
// term are the same up to the end of the shorter, and what is confirmed lies before that.
type place struct{ term, index uint64 }

// between is the place of a copy that was counted after its log said from and before it said to. AN ENTRY THAT WAITS TO BE
// CONFIRMED DOESN'T COUNT, for it has changed nothing in the copy yet, and while mail comes there nearly always is one. The
// server moves Committed before it hands an entry on, and Applied after the copy has it, so where the two are one number
// before the count and after it, nothing changed the copy in between. An entry that a member skips after an error counts as
// applied with the next one, and what the copy lacks by it shows beside another at the same place.
func between(from, to raftLog) place {
	rests := func(l raftLog) bool {
		return l.runs() && l.Committed > 0 && l.Applied == l.Committed
	}
	if !rests(from) || !rests(to) || from.Committed != to.Committed || from.PTerm != to.PTerm {
		return place{}
	}
	return place{to.PTerm, to.Committed}
}

// meets is whether c and other hold the same letters: both were counted behind the same entry of the same log, and are
// alike. WRITES AND DROPS ARE BOTH ENTRIES OF THAT LOG, so by then the two were told the same, and a letter that one of
// them lacks shows, wherever it was (the package doc). When each was counted doesn't matter, nor who reads the stream.
//
// TOLD THE SAME ISN'T DONE THE SAME: a server can come back with a copy that holds more than the others. One letter
// more beside one that is lost makes as many, and only the bytes tell them apart, unless the two are as long.
func (c streamCopy) meets(other streamCopy) bool {
	return c.level(other) && c.msgs == other.msgs && c.bytes == other.bytes && c.first == other.first && c.last == other.last
}

// level is whether both were counted behind the same entry, so that they are alike or one lacks something.
func (c streamCopy) level(other streamCopy) bool {
	return c.group == other.group && c.place != place{} && c.place == other.place
}

// alike is whether they are level and neither lacks anything. WHERE A STREAM'S MESSAGES EXPIRE each member drops them by its
// own clock, not by the log, so there two may differ by those ([judge]).
func (c streamCopy) alike(other streamCopy) bool {
	return c.meets(other) || c.level(other) && !c.dropsOnAcks && c.keepsFor > 0 && judge(c, other).whole() && judge(other, c).whole()
}

// doubt is how little member's copy of stream may be trusted to be whole: not at all where it was found short, and less
// than any other where it came back from a crash and wasn't proven whole beside another one yet.
type doubt int

const (
	doubtNone doubt = iota
	doubtCrashed
	doubtShort
)

// doubtOf is the doubt about member's copy of stream. One that came back from a crash is in none once another one vouched for
// it, or once it met every other one.
func (r *record) doubtOf(stream string, member peerID) doubt {
	switch {
	case r.lacks(stream, member):
		return doubtShort
	case r.runs[member].unproven(stream) && !r.metEnough(stream, member):
		return doubtCrashed
	}
	return doubtNone
}

// metEnough is whether member's copy of stream was proven beside another one, or met every other one.
func (r *record) metEnough(stream string, member peerID) bool {
	for against, is := range r.proofs[pair{stream, member}] {
		if against != member && is.stands() {
			return true
		}
	}
	return r.metEvery(stream, member)
}

// metEvery is whether member's copy of stream met that of every other member of the group twice, since either came back from a
// crash. NONE IS SET ASIDE. Where two lost as many letters each and a third holds them, the two are alike, and only that they
// never meet the third tells: neither that it is there does, nor that it was found short, for that can be a mistake. One that
// is short is refilled first, and met then.
//
// A SHORT ONE THAT IS MET is as full again, or this one lacks as many. So that counts only where it was the fuller of the two,
// or the short one was made anew since.
func (r *record) metEvery(stream string, member peerID) (met bool) {
	for _, m := range r.groups[stream] {
		if m == member || r.needsNot(stream, member, m) {
			continue
		}
		own, other := r.proofs[pair{stream, member}][m], r.proofs[pair{stream, m}][member]
		if !own.twice() && (!other.twice() || other.past) || r.lacks(stream, m) && !r.shortBeside(stream, m, member) && !r.metAfter(stream, member, m) {
			return false
		}
		met = true
	}
	return met
}

// shortBeside is whether member's copy of stream was found short beside other's, or is this member's own and filled since.
//
// THAT ANOTHER MEMBER'S WAS FILLED SINCE CAN'T BE TOLD where the one that filled it left before the two met. It goes on as short
// then until nobody holds a letter of that time, and so may one that has only it to meet stay in doubt: a wait, and no loss.
func (r *record) shortBeside(stream string, member, other peerID) bool {
	if member != r.self {
		return r.lacked[pair{stream, member}].Beside == other
	}
	_, filled := r.filling[stream]
	_, tell := r.differs[pair{stream, other}].told()
	return filled || tell || r.known[stream].Member == other
}

// metAfter is whether this member's copy of stream, which member has to name, met the one beside which short's was found short, and short's
// again after that: then that one holds no more than this one does, nor this one more than short's. THE OTHER WAY ROUND SAYS NOTHING: two
// that lack as much each are alike until a letter is read that only one of them lacks. TWO LOSSES OF AS MANY LETTERS PASS FOR NONE HERE, as
// for any meeting: where the third lacks one letter and both others another, all three are alike.
func (r *record) metAfter(stream string, member, short peerID) bool {
	met, third := r.proofs[pair{stream, member}], r.lacked[pair{stream, short}].Beside
	first, again := met[third], met[short]
	return member == r.self && third != r.self && slices.Contains(r.groups[stream], third) && !r.lacks(stream, third) &&
		first.twice() && !first.past && again.twice() && !again.past && again.last.After(first.since)
}

// refuted is whether the copy p names met the one beside which it was found short twice since: this member's own, where that is the same still, or
// ONE THAT THIS MEMBER'S OWN IS SHORT OF, by looks that stand. Own and that one never meet, so that one proves none by what is known here
// ([record.unmet]). A copy made anew from it went on as short until this one was made anew too, which waits while two are short: for good.
// After one loss it is this member that lost the letters, so the other two hold them. After two each may lack one, as for any meeting.
func (r *record) refuted(p pair) bool {
	beside := r.lacked[p].Beside
	is, same := r.proofs[p][beside], r.lacked[p].here
	if beside != r.self {
		same = r.differs[pair{p.stream, beside}].stands() && !r.lacks(p.stream, beside)
	}
	return same && is.twice() && !is.past
}

// mayLack is whether the latest closer look found this member's own copy of stream short, and nothing came of that yet: no second one says
// so, and none that it was wrong ([record.nears]).
func (r *record) mayLack(stream string) bool {
	for p, d := range r.differs {
		if p.stream == stream && !d.near.last.IsZero() {
			return true
		}
	}
	return false
}

// vouches is whether another copy may be called whole for being like of.against's. NEVER ITS OWN, AND NEVER ONE THAT WAS
// FOUND SHORT: two that lost as many letters are alike, whichever those were. So after a crash of some members one that
// didn't crash has to vouch. AFTER A POWER CUT there is none, and the first to vouch is one that met every other. One that is
// away was met by none, and may be the only one that holds what two others lost.
func (r *record) vouches(of versus) bool {
	return of.member != of.against && r.doubtOf(of.stream, of.against) == doubtNone && !r.unmet(of.stream, of.against) &&
		(of.against != r.self || !r.mayLack(of.stream))
}

// unmet is whether member's copy of stream may have been cut down by its last start, a clean one too, or while it was cut off
// ([record.apart]): beside a short leader a member drops what that one lacks ([record.doubts]), and the two are alike then. OF ITS
// OWN COPY A MEMBER CAN'T KNOW BETTER until nobody proves to have been in doubt ([record.startsMet]) or that met every other one, nor of
// another's while its own hasn't. From then on it saw who started beside what.
func (r *record) unmet(stream string, member peerID) bool {
	if _, cut := r.cut[pair{stream, member}]; r.met[stream] && !r.leadOpen(stream) && (member == r.self || !cut) {
		return false
	}
	return !r.metEnough(stream, member)
}

// apart has the copies of the mailboxes that this member shares with member meet anew, now that it hears that one again after it heard
// nobody, where that one is in doubt: THIS MEMBER WAS CUT OFF THEN, and may have been cut down to a short leader's copy since, without a
// start.
func (r *record) apart(member peerID) {
	for stream, mine := range r.own {
		r.unlikens(stream) // Of whatever stream, and whoever may be short: no look need have shown that yet.
		if mine.dropsOnAcks && slices.Contains(r.groups[stream], member) && r.doubtOf(stream, member) != doubtNone {
			r.unmeets(stream)
			r.disproves(pair{stream, member})
		}
	}
}

// meetsAll is whether this member's own copy of stream may still have to meet the others for that: a mailbox's, whose alikeness is all
// that vouches. The only copy there is has none to meet.
func (r *record) meetsAll(stream string) bool {
	mine := r.own[stream]
	return mine.dropsOnAcks && !r.met[stream] && !mine.alone()
}

// hasToMeet is whether it has to, and is asked about for it: a member was in doubt that it started beside, or that led since.
func (r *record) hasToMeet(stream string) bool {
	return r.mustMeet[stream] && r.meetsAll(stream) && !r.awaitsWord(stream)
}

// startsMet takes the copies of each mailbox among own for whole by one look, as any stream's are, once every member with a copy was heard
// since this one started and none is in doubt. ONLY A LEADER THAT LACKS SOMETHING CUTS ANOTHER COPY DOWN, and none does but after a crash
// or a loss that was found. So a fleet where neither was asks for no closer look, however many mailboxes it has. Where one is in doubt,
// it may have cut this copy down as its server started: then they have to meet, even once that one is proven or gone.
//
// ONE THAT LEFT THE GROUP BEFORE IT WAS HEARD may have been that leader. Who had a copy as this member stopped is in its list.
//
// A COPY THAT THIS MEMBER HAS NO NOTE OF HAS TO MEET THEM TOO, whoever is in doubt: it may have got it since, in the place of a short one,
// and who that was filled from it can't know ([record.wasWhole]). NOT ONE THAT HOLDS EVERY MESSAGE SINCE THE FIRST, as a new mailbox's do:
// it has lost none. It waits for every one of them: what ends that is that the missing one answers, or is removed.
func (r *record) startsMet(own map[string]streamCopy, now time.Time) {
	r.trustsNone()
	r.knowsWhole(own)
	for stream, mine := range own {
		if !mine.dropsOnAcks || mine.unnamed() || mine.alone() || r.met[stream] || r.mustMeet[stream] {
			continue
		}
		if r.awaited[stream] == nil {
			r.awaited[stream] = map[peerID]bool{}
			if was := r.stopped[stream]; was.Group == mine.group {
				r.mustMeet[stream] = was.Owed
				for _, m := range was.Members {
					r.awaited[stream][m] = true
				}
			}
		}
		for _, m := range mine.members {
			r.awaited[stream][m] = true
		}
		all := true
		for m := range r.awaited[stream] {
			_, heard := r.said[m]
			switch {
			case m == r.self || heard:
				r.mustMeet[stream] = r.mustMeet[stream] || r.doubtOf(stream, m) != doubtNone
			case slices.Contains(mine.members, m):
				all = false
			default:
				r.mustMeet[stream] = true
			}
		}
		if all && !r.wasWhole(stream, mine) {
			lost, told := r.mayHaveLost(stream, mine, now)
			r.mustMeet[stream], all = r.mustMeet[stream] || lost, told
		}
		if r.mustMeet[stream] || !all {
			continue
		}
		delete(r.mustMeet, stream)
		r.met[stream], r.trusted[stream] = true, true
		maps.DeleteFunc(r.cut, func(p pair, _ cut) bool { return p.stream == stream }) // They were noted for whoever wasn't heard yet.
	}
}

// knowsWhole keeps which copies of own this member knows to have been whole, those that a clean stop's list named among them, and drops
// what it knew of a copy that a leader's group no longer counts: whatever it gets of that stream later is another one.
func (r *record) knowsWhole(own map[string]streamCopy) {
	for stream, mine := range own {
		if r.met[stream] || !mine.dropsOnAcks && !mine.unnamed() && r.judgedAll(stream, mine.members) && !r.shortHere(stream) {
			r.noted[stream] = mine.group
		}
	}
	for _, said := range r.said {
		for stream, c := range said.copies {
			if _, held := own[stream]; !held && c.leads && !c.unnamed() && !slices.Contains(c.members, r.self) {
				delete(r.noted, stream)
				delete(r.sole, stream)
				delete(r.stopped, stream)
				delete(r.awaited, stream)
			}
		}
	}
}

// wasWhole is whether this member knows of mine, its copy of stream, from before: a look found it whole, it was the only one of that stream,
// or the clean stop before this run listed it. One that had to meet the others as it stopped, or lost files since, has to for that ([record.startsMet]).
func (r *record) wasWhole(stream string, mine streamCopy) bool {
	group, noted := r.noted[stream]
	was, listed := r.stopped[stream]
	made, sole := r.sole[stream]
	return noted && group == mine.group || sole && made.Equal(mine.created) || listed && was.Group == mine.group
}

// judgedAll is whether a look could tell of this member's own copy of stream beside each other one.
func (r *record) judgedAll(stream string, members []peerID) bool {
	return !slices.ContainsFunc(members, func(m peerID) bool { return m != r.self && !r.judged[pair{stream, m}] })
}

// mayHaveLost is whether mine, a copy of a mailbox that there is no note of, may lack messages: not where it holds each one since the
// first, and as far as every other member's goes. told is false until each of those says how far that is NOW: what one that has gone silent
// said last is how far it went then.
func (r *record) mayHaveLost(stream string, mine streamCopy, now time.Time) (lost, told bool) {
	lost = mine.last > 0 && (mine.first > 1 || !mine.gapless())
	for _, m := range mine.members {
		if m == r.self {
			continue
		}
		c, has := r.said[m].copies[stream]
		if !has || r.away(m, now) {
			return lost, lost
		}
		lost = lost || c.last > mine.last
	}
	return lost, true
}

// trustsNone has the copies of a mailbox meet after all that were taken for whole by one look, once any of them is found short: a loss that
// no crash told of shows after a minute at the soonest, and whoever started beside it may have been cut down to it before.
func (r *record) trustsNone() {
	for stream := range r.trusted {
		if !slices.ContainsFunc(r.groups[stream], func(m peerID) bool { return r.lacks(stream, m) || r.shorter[pair{stream, m}].stands() }) {
			continue
		}
		delete(r.trusted, stream)
		delete(r.met, stream)
		r.mustMeet[stream] = true
		for _, m := range r.groups[stream] {
			if p := (pair{stream, m}); m != r.self && r.countsWhole(p) && !r.metEnough(stream, m) {
				r.cut[p] = cut{held: r.said[m].copies[stream], once: true}
			}
		}
	}
}

// comes notes who got a copy of stream since this member last knew its group, by mine, its own copy now. WHAT WAS KNOWN OF AN EARLIER COPY OF
// THEIRS SAYS NOTHING OF THIS ONE. And it may lack something from the start where anybody was in doubt beside it, for that may be the one that
// filled it, or beside one that came so itself and hasn't met this one yet. It is noted here, for by the first look at the new copy whoever that
// was may be out of the group.
//
// ONE THAT WAS OUT AND IS BACK BETWEEN TWO LOOKS ISN'T TOLD APART, and nobody in doubt filled it. Its refill waits until the leader lacks
// nothing that another copy holds ([record.spare]). Lowering the count waits until every copy that may lead is known to be whole. A server
// that was removed comes back by a start of its own. And one that crashes meanwhile has this member look as it starts ([Watch.announced]).
func (r *record) comes(stream string, mine streamCopy) {
	was, known := r.counts[stream]
	if mine.unnamed() {
		return // Its log doesn't run, so it can't name the others, who go on as they were.
	}
	members := mine.members
	_, filling := r.filling[stream]
	r.arrives(stream, mine, was, !known && !filling && r.atStart != nil && !r.atStart[stream])
	r.counts[stream] = members
	beside := slices.ContainsFunc(slices.Concat(was, members), func(m peerID) bool {
		return r.doubtOf(stream, m) != doubtNone || r.shorter[pair{stream, m}].stands()
	}) || r.owes(stream, slices.Concat(was, members))
	for _, m := range members {
		p := pair{stream, m}
		if m == r.self {
			continue
		}
		if len(was) > 0 && !slices.Contains(was, m) {
			delete(r.full[stream], m)
			delete(r.cut, p)
			delete(r.lacked, p)
			delete(r.glimpsed, p)
			maps.DeleteFunc(r.shown, func(of versus, _ shown) bool { return of.stream == stream && (of.member == m || of.against == m) })
			maps.DeleteFunc(r.fewer, func(of versus, _ fewer) bool { return of.stream == stream && (of.member == m || of.against == m) })
			r.disproves(p)
		}
		if _, looked := r.full[stream][m]; beside && !looked {
			r.besideDoubt[p] = true
		}
	}
}

// lists notes which streams this member's server listed at the first look since it started, as long as it lists them. WITH A GROUP OR
// WITHOUT: it lists one that it holds at once, and names its group only when the cluster has assigned it, which may be looks later. By the
// group alone every copy beside it would count as new after each restart.
func (r *record) lists(streams map[string]bool) {
	if r.atStart == nil {
		r.atStart = streams
		return
	}
	maps.DeleteFunc(r.atStart, func(stream string, _ bool) bool { return !streams[stream] })
}

// arrives notes whose copies came since the last look: of mine's group, which had the members was. COMES NEW, LACKS ALL OF IT, until a look
// finds it whole ([record.hasCome]), and nobody stops beside it meanwhile: the two others confirm every write together, and the server
// calls it level while it is still empty. All of them did where this member's own copy came while it ran (isNew), and after a clean
// stop those that the list names. NOT WHERE THIS MEMBER HELD ONE BEFORE: its server listed the stream from the start on ([record.lists]), or
// it refills its own copy ([record.filling]), which the others kept theirs through. A stream of one copy that gets three was neither. IT IS KEPT APART FROM WHAT A LOOK FOUND: no copy is short for being new, which would be an alarm.
func (r *record) arrives(stream string, mine streamCopy, was []peerID, isNew bool) {
	then := r.stopped[stream]
	for _, m := range mine.members {
		listed := len(was) == 0 && then.Group == mine.group && slices.Contains(then.Arrived, m)
		if m != r.self && (isNew || listed || len(was) > 0 && !slices.Contains(was, m)) {
			p := pair{stream, m}
			r.arrived[p] = true
			delete(r.arrivals, p)
		}
	}
}

// arriving is whose copies of stream, among members, came and weren't found whole since.
func (r *record) arriving(stream string, members []peerID) (of []peerID) {
	for _, m := range members {
		if r.arrived[pair{stream, m}] {
			of = append(of, m)
		}
	}
	return of
}

// undecidedNew is whether the copy p names is new, and a regular look was there since and didn't find it whole: a silent one is asked nothing.
func (r *record) undecidedNew(p pair) bool {
	_, looked := r.full[p.stream][p.member]
	return looked && r.arrived[p]
}

// hasCome ends that the copy p names is new, once a look says by v of c, its counts, that it is filled. HELD AGAINST THIS MEMBER'S OWN, as
// it was when it asked, before: c goes as far, and lacks nothing that shows. Of a mailbox the look has to find it whole, for which it has
// closer ones; of another stream with gaps none may, while messages come. HOW MANY EACH HOLDS DOESN'T TELL: a mailbox's half filled copy
// still has letters that were read since. NOT WHERE THIS MEMBER'S WAS UNFILLED ITSELF, as where it came with c: two that are filled from
// one state are alike all along, however full this one is by now.
//
// NOR WHERE c IS IN DOUBT, which may lack letters further back that no count shows: that it met this member's own twice ends both. Only where
// that one held none when it asked can c lack nothing that a stop takes away.
func (r *record) hasCome(p pair, c, before streamCopy, v verdict) {
	if before.msgs > 0 && r.inDoubt(versus{p, r.self}, c) {
		return
	}
	filled := v.compared && !v.unsure && v.missing == 0 && (v.whole() || !r.mailbox(p))
	if filled && before.group == c.group && c.last >= before.last && !before.unfilled {
		r.hasArrived(p)
	}
}

// hasArrived ends that the copy p names is new.
func (r *record) hasArrived(p pair) {
	delete(r.arrived, p)
	delete(r.arrivals, p)
}

// arrival is a new copy beside which somebody stops: upTo is how far this member's own went when that one was first asked for, once it was
// filled itself, and filling whether the new one went less far at the last asking. asked is since when somebody has asked without a break for one
// that doesn't, and wanted when somebody last did.
type arrival struct {
	upTo          uint64
	set, filling  bool
	asked, wanted time.Time
}

// fills is whether the copy p names is new and is still being filled as somebody asks at now who wants to stop, and over whether it isn't, and
// was asked for hurriesFor since. FILLING HAS NO LIMIT: it gets on, and a big stream takes longer than ten minutes. THAT NO LOOK FINDS IT WHOLE
// AFTER THAT HAS ONE, or a stop would wait for as long as mail keeps the looks from telling: it counts as not compared then, like any other.
//
// IT IS FILLED ONCE IT GOES AS FAR AS THIS MEMBER'S OWN DID AT THE FIRST ASKING, since it gets its messages in order. Not as far as that one does by
// now: a whole copy is a few messages behind at most askings under mail, and each would begin anew. One that says nothing any more isn't filled.
func (r *record) fills(p pair, now time.Time) (filling, over bool) {
	if !r.arrived[p] {
		return false, false
	}
	is, said := r.arrivals[p], r.said[p.member]
	c, before := said.copies[p.stream], said.asked[p.stream]
	if !is.set && before.group != "" && !before.unfilled {
		is.upTo, is.set = before.last, true
	}
	is.filling = now.Sub(said.at) < asksWithin && (!is.set || c.group != before.group || c.last < is.upTo)
	if is.filling || is.asked.IsZero() || now.Sub(is.wanted) >= asksWithin {
		is.asked = now
	}
	is.wanted = now
	r.arrivals[p] = is
	return is.filling, now.Sub(is.asked) >= hurriesFor
}

// notesUnfilled notes in own, this member's copies as it puts a question, which of them go less far than another's. BY WHAT WAS TOLD UNTIL
// THEN, which is older: mail that comes meanwhile makes none unfilled. Nobody told of it who doesn't count this member in the group yet, and
// is waited for while it was heard of within [lookEvery]: A STOP CAN WAIT THAT MUCH LONGER, but not for good where one is gone. An empty copy
// waits for all.
func (r *record) notesUnfilled(own map[string]streamCopy, now time.Time) {
	for stream, mine := range own {
		mine.unfilled = slices.ContainsFunc(mine.members, func(m peerID) bool {
			said := r.said[m]
			other := said.copies[stream]
			switch {
			case m == r.self || other.writes == writingStopped:
				return false
			case other.group != mine.group, !other.unnamed() && !slices.Contains(other.members, r.self):
				return mine.last == 0 || now.Sub(said.at) < lookEvery
			}
			return other.last > mine.last
		})
		own[stream] = mine
	}
}

// owes is whether the copy of one of members has still to meet this member's, whose own may have met all that were there before: it was made
// beside one in doubt, or may have been cut down since. NOT FOR ONE THAT ONLY ONE LOOK FOUND WHOLE, as every copy is at first ([cut.once]).
func (r *record) owes(stream string, members []peerID) bool {
	return slices.ContainsFunc(members, func(m peerID) bool {
		p := pair{stream, m}
		is, doubt := r.cut[p]
		return m != r.self && (r.besideDoubt[p] || doubt && !is.once)
	})
}

// clear is whether nothing speaks against the copy p names: it counts as whole, or nobody was in doubt since this member started and it
// either wasn't looked at yet or is as good as one look says. A LOOK UNDER MAIL THAT DECIDES NOTHING, OR ONE ALONE THAT FINDS IT WHOLE, IS NO
// DOUBT: else a member that just started would have every copy meet once the lead changes, and take that for a doubt along to its next start.
func (r *record) clear(p pair) bool {
	if r.countsWhole(p) {
		return true
	}
	_, heard := r.said[p.member]
	_, looked := r.full[p.stream][p.member]
	oneLook := (!r.met[p.stream] || r.trusted[p.stream]) && (r.seemsWhole(p) || r.told(p) == copyUnseen)
	return heard && !r.mustMeet[p.stream] && r.doubtOf(p.stream, p.member) == doubtNone && (!looked || oneLook)
}

// meets notes that the copy of names, which may have been cut down ([record.mayBeCut]), was found alike beside the other one. WHAT
// THE LOOKS SAY OF IT STAYS AS IT IS, for a stop goes by that: this alone lets it vouch again.
func (r *record) meets(of versus, now time.Time) {
	r.meetsAt(of, !r.vouches(of), now)
}

// meetsCloser takes a closer look at c, the copy p names, beside mine for the same, or because it is new ([record.arrives]). Whatever else
// it shows says nothing: under mail one count beside another tells neither that c is short nor that it isn't.
func (r *record) meetsCloser(p pair, c, mine, before streamCopy, now time.Time) {
	of := versus{p, r.self}
	if v, _, over := r.looksCloser(of, beside(c, mine, before), now); over && v.sure() {
		if r.hasCome(p, c, before, v); r.mayBeCut(p) {
			r.meets(of, now)
			r.vouched(p.stream)
		}
	}
}

// vouched takes the copies of stream for whole that met one twice which is in no doubt any more. ONE THAT IS OUT OF DOUBT BY
// THIS vouches for the next.
func (r *record) vouched(stream string) {
	if r.metEvery(stream, r.self) && !r.mayLack(stream) {
		for _, m := range r.groups[stream] {
			if r.lacks(stream, m) && r.metAfter(stream, r.self, m) {
				is := r.proofs[pair{stream, r.self}][m]
				is.open = false
				r.notes(versus{pair{stream, m}, r.self}, is)
				r.weighed(pair{stream, m}, copyWhole, lack{})
			}
		}
		r.met[stream] = true
		delete(r.mustMeet, stream)
		delete(r.trusted, stream)
		if l := r.led[stream]; l != nil {
			l.but = ""
		}
	}
	for again := true; again; {
		again = false
		for _, m := range r.groups[stream] {
			for against, is := range r.proofs[pair{stream, m}] {
				of := versus{pair{stream, m}, against}
				if _, doubt := r.cut[pair{stream, against}]; !doubt && is.stands() {
					delete(r.cut, of.pair)
				}
				if !is.open || !is.twice() || !r.vouches(of) {
					continue
				}
				is.open, again = false, true
				r.notes(of, is)
				if now := r.full[stream][m]; m == r.self || now != copyUnseen && now != copyLacking {
					continue
				}
				r.weighed(of.pair, copyWhole, lack{})
				if _, doubt := r.cut[pair{stream, against}]; !doubt {
					delete(r.cut, of.pair)
				}
			}
		}
	}
}

// there is whether member's copy of stream can be looked at now.
func (r *record) there(stream string, member peerID, now time.Time) bool {
	if member == r.self {
		return r.own[stream].writes != writingStopped
	}
	said := r.said[member]
	return now.Sub(said.at) <= 2*lookEvery && !said.off && said.copies[stream].writes != writingStopped
}

// outlived ends what was found of a mailbox's copies once nothing of it is left: every copy of the group is there and begins
// past the last letter that there was at the last look that found one short, so none of that time is held anywhere. NOTHING
// ELSE ENDS IT WHERE EACH COPY SEEMED SHORT BESIDE ANOTHER, for then none may vouch, however alike they are. IT DOES END: as soon as
// the letters of that time are read, and at the latest once the stream's age limit has dropped them. What a crash leaves open
// stays that ([record.doubtOf]), and a copy being filled is that one's to end.
func (r *record) outlived(now time.Time) {
	for stream, mine := range r.own {
		begins := mine.first
		gone := func(m peerID) bool {
			c, holds := mine, true
			if m != r.self {
				c, holds = r.said[m].copies[stream]
			}
			begins = min(begins, c.first)
			return !holds || c.group != mine.group || !r.there(stream, m, now)
		}
		if _, filling := r.filling[stream]; filling || !mine.dropsOnAcks || slices.ContainsFunc(r.groups[stream], gone) {
			continue
		}
		for p, lacks := range r.lacked {
			if p.stream == stream && r.told(p) == copyLacking && max(lacks.Last, lacks.Own) < begins {
				r.weighed(p, copyUnseen, lack{})
			}
		}
		for p, d := range r.differs {
			if _, tell := d.told(); p.stream == stream && tell && d.past < begins {
				delete(r.differs, p)
				delete(r.mending, p)
			}
		}
		if k, known := r.known[stream]; known && k.Held != nil && k.Held.Last < begins {
			delete(r.known, stream)
		}
	}
}

// witness is whose copy of stream member's is held against: the fullest there is. But where member's is a mailbox's in doubt,
// another one that may vouch for it, or else one that isn't short, if there is any. ONE THAT IS SHORT, and nobody vouches for,
// is held against the one beside which it was found so, for as long as that is there: no other meeting counts ([record.metEvery]).
func (r *record) witness(stream string, member peerID, now time.Time) peerID {
	fullest, _ := r.fullest(stream)
	if !r.mailbox(pair{stream, member}) || r.doubtOf(stream, member) == doubtNone {
		return fullest
	}
	others := append([]peerID{r.lacked[pair{stream, member}].Beside, fullest}, slices.Sorted(slices.Values(r.groups[stream]))...)
	others = slices.DeleteFunc(others, func(m peerID) bool {
		return m == member || !slices.Contains(r.groups[stream], m) || !r.there(stream, m, now)
	})
	for _, may := range []func(m peerID) bool{
		func(m peerID) bool { return r.vouches(versus{pair{stream, member}, m}) },
		func(m peerID) bool { return !r.lacks(stream, m) },
	} {
		if i := slices.IndexFunc(others, may); i >= 0 {
			return others[i]
		}
	}
	return fullest
}

// lacks is whether member's copy of stream, this one's own too, was found short and not proven whole since.
func (r *record) lacks(stream string, member peerID) bool {
	if member == r.self {
		_, short := r.fullest(stream)
		return short
	}
	return r.told(pair{stream, member}) == copyLacking
}

// asksAbout is the streams for which member's answer is one of the two that a closer look now compares: the mailboxes, and what a look
// found to differ ([record.parts]).
func (r *record) asksAbout(member peerID, now time.Time) (streams []string) {
	for stream, members := range r.groups {
		mine := r.own[stream]
		if _, parted := r.parted[pair{stream, member}]; !slices.Contains(members, member) || !mine.dropsOnAcks && !parted || mine.group == "" {
			continue
		} else if theirs, own := r.open(stream, member, now); theirs || own || r.lookedAgainst(stream, member) || r.waitsOn(stream, member, now) {
			streams = append(streams, stream)
		}
	}
	return streams
}

// groupsOf is the raft groups of this member's copies of streams.
func (r *record) groupsOf(streams []string) (groups []string) {
	for _, stream := range streams {
		groups = append(groups, r.own[stream].group)
	}
	slices.Sort(groups)
	return groups
}

// lookedAgainst is whether a look goes on at a copy of stream that is held against member's.
func (r *record) lookedAgainst(stream string, member peerID) bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(r.closer)), func(of versus) bool { return of.stream == stream && of.against == member })
}

// ownLogs is what this member's server says of each of groups, read one by one: asked for all, it goes through those of the streams'
// consumers too, which took 108 ms and more where 200 mailboxes' own took 2 to 48.
func (w *Watch) ownLogs(groups []string) map[string]raftLog {
	out := map[string]raftLog{}
	for _, group := range groups {
		said := w.ns.Raftz(&server.RaftzOptions{AccountFilter: server.DEFAULT_GLOBAL_ACCOUNT, GroupFilter: group})
		if said == nil {
			continue
		}
		if g, runs := (*said)[server.DEFAULT_GLOBAL_ACCOUNT][group]; runs {
			out[group] = raftLog{State: g.State, Leader: g.Leader, Term: g.Term, PTerm: g.PTerm, PIndex: g.PIndex, Committed: g.Committed, Applied: g.Applied}
		}
	}
	return out
}

// ownPlaced is [Watch.ownCopies] with the place of those in groups.
func (w *Watch) ownPlaced(groups []string) (map[string]streamCopy, error) {
	from := w.ownLogs(groups)
	own, err := w.ownCopies()
	if err != nil {
		return nil, err
	}
	places(own, from, w.ownLogs(groups))
	return own, nil
}

// places notes where each of copies stood, which were counted after their logs said from and before they said to.
func places(copies map[string]streamCopy, from, to map[string]raftLog) {
	for stream, c := range copies {
		c.place = between(from[c.group], to[c.group])
		if from, to := from[c.group], to[c.group]; from.runs() && to.runs() {
			if c.least, c.most = from.Applied, to.Committed; from.PTerm == to.PTerm {
				c.ends = to.PTerm
			}
		}
		copies[stream] = c
	}
}

// placed takes a member's word on where one of its logs stands, which it was asked for before its counts and after them. The last one
// makes the answer whole.
func (w *Watch) placed(m *nats.Msg) {
	_, to, _ := strings.Cut(m.Subject, placeSaid)
	to, _, _ = strings.Cut(to, "-")
	from, group, log, ok := logIn(m, placeSaid+to+"-")
	if !ok {
		return
	}
	member := idOf(from.Name)
	w.mu.Lock()
	q, asked := w.record.closerAsked[member]
	if !asked || to != strconv.FormatUint(q.number, 10) || w.record.said[member].server != from.ID {
		w.mu.Unlock()
		return
	}
	q.heard = time.Now()
	w.record.closerAsked[member] = q
	if q.theirs == nil {
		q.from[group] = log
	} else {
		q.to[group] = log
	}
	w.mu.Unlock()
	w.judgesCloser(member, false)
}
