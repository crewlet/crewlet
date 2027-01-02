package shortcopy

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

const (
	// closeFor is how long a look at a mailbox's copy in doubt goes on ([record.inDoubt]), closeEvery how often it
	// asks meanwhile, and levelIn how many askings there may be by whose counts a copy is whole or short, to each that says whole, for
	// the two to be alike.
	//
	// THE COUNTS OF ONE ASKING SHOW NO LOSS WHERE MAIL IS READ ALL THE TIME: one member drops a letter before the other does, or
	// after. So their share only ever ends what was found of this member's own copy ([record.nears]). Short it is by the log alone, and
	// whole by one asking, where the two copies met ([streamCopy.meets]).
	closeFor   = 10 * time.Second
	closeEvery = 250 * time.Millisecond
	levelIn    = 4

	// closeGap is after how long in which nothing of an answer came its server is asked whether it is done with the question
	// ([Watch.checksLate]): twelve times what a member waits between two of them, and thirty times the longest round trip measured with,
	// 100 ms. THE QUESTION ISN'T PUT AGAIN BY THAT: a server goes on with one that was given up, so once it needs longer, each next
	// one waits behind the last, and none is ever answered in time. Seen after a crash on a busy machine.
	closeGap = 3 * time.Second

	// nearFor is for how long what one such look found waits for the next to say so too: one that can't tell may come between.
	nearFor = 3 * lookEvery

	// asksWithin is how soon a stop that waits asks again at the latest, and hurriesFor for how long looks don't rest for it. IT ASKS EVERY
	// THREE TO SEVEN SECONDS (internal/engine), and an answer takes four at most: that leaves room for a try that fails. Where one asking in
	// thirty can tell, two meetings take a minute or two without the rests, so ten are enough by far. Where one in a hundred can, they mostly are.
	asksWithin = 30 * time.Second
	hurriesFor = 10 * time.Minute

	// dropsWithin is how far apart two askings behind one entry of the log have to show a loss for it to be one ([record.loses]), since a
	// member may be at the next drop meanwhile. Half a look, so that one is enough where no mail comes, and more than the longest synced
	// write seen on a machine with thirty times as much to do as it has cores, 3.4 s.
	dropsWithin = closeFor / 2
)

// closeLook is such a look: how many askings there were, and showed nothing missing, the copy short, and it with more. One of none only
// waits for two copies to be level ([record.itself]).
type closeLook struct {
	began, latest time.Time
	asked, level  int
	short, more   int
	// early is whether it began while the next one was to rest still, because a stop waits for it ([record.hurries]).
	early bool
}

// alike is whether enough of the askings that could tell showed nothing missing.
func (l closeLook) alike() bool { return l.level*levelIn >= l.level+l.short }

// span is how many messages a copy lacks, at least and at most, of what another held ([streamCopy.lacks]), at the entry of the log
// past which nothing was in it, and ends the term of the log's last one. tells is whether anything can be said, and more whether it
// holds more than that other did instead.
type span struct {
	least, most, at, ends uint64
	tells, more           bool
}

// lacks is how much c lacks of what another member's copy held just before c was counted and just after, BY THE LOG: a drop is an
// entry of it, as a write is. All that the first count had is settled in c too, so what was written since and isn't in c was dropped
// by then or is lost. At most all of it is, and at least what is more than that other copy dropped between its two counts, which has
// c's whole log behind it at the second. TWO COUNTS ALONE SAY NEITHER: the member that is further on has dropped more.
// AS MANY IN OTHER BYTES says nothing: a letter that no other copy holds hides one that is lost ([streamCopy.meets]).
func (c streamCopy) lacks(before, after streamCopy) span {
	held := before.msgs + c.last - before.last
	same, told := c.sameBytes(before, after)
	if c.group != before.group || before.most == 0 || c.least < before.most || c.last < before.last ||
		c.ends == 0 || c.ends != before.ends || c.msgs == held && (c.first != before.first || told && !same) {
		return span{}
	}
	if c.msgs > held {
		return span{more: true, at: c.most, ends: c.ends}
	}
	out := span{most: held - c.msgs, at: c.most, ends: c.ends, tells: true}
	dropped := before.msgs + after.last - before.last - after.msgs
	switch {
	case before.least == c.most && before.last == c.last:
		out.least = out.most // The two stood behind one entry.
	case after.group == c.group && after.ends == c.ends && after.least >= c.most && after.last >= c.last && after.msgs <= before.msgs+after.last-before.last:
		out.least = out.most - min(out.most, dropped)
	}
	out.least -= min(out.least, c.agedBeside(before))
	return out
}

// sameBytes is whether c's messages take as many bytes as they should beside another copy, counted just before and just after, which
// holds as many. told is whether that can be said: one of those counts has to end at the same message and hold as many. TWO COPIES THAT TAKE
// DIFFERENT BYTES HOLD DIFFERENT LETTERS, as where one lost a letter and holds one that the other doesn't. Equal bytes prove nothing by
// themselves, for two letters may be as long.
func (c streamCopy) sameBytes(before, after streamCopy) (same, told bool) {
	for _, other := range []streamCopy{before, after} {
		if c.group == other.group && c.last == other.last && c.msgs == other.msgs {
			return c.bytes == other.bytes, true
		}
	}
	return false, false
}

// trails is how much c, this member's own copy, lacks of what other held just after, and after is c counted again after that. What other
// holds beyond all that c had and all that was written since is lacking here, AT LEAST, and with all that c dropped until after, AT MOST.
// Where other and after stood behind one entry, whatever after has fewer is. LACKING IS LOST, BUT FOR LETTERS THAT ONLY other
// holds: the copy of a member that came back may hold more than the others until it leads. What c's age limit may have taken doesn't count.
func (c streamCopy) trails(other, after streamCopy) span {
	if c.group != other.group || c.most == 0 || other.least < c.most || other.last < c.last ||
		c.ends == 0 || c.ends != other.ends {
		return span{}
	}
	held := c.msgs + other.last - c.last
	out := span{least: other.msgs - min(other.msgs, held+c.agedBeside(other)), most: other.msgs, at: other.most, ends: other.ends, tells: true}
	if wrote := c.msgs + after.last - c.last; after.group == c.group && after.ends == c.ends && after.least >= other.most && after.last >= other.last && after.msgs <= wrote {
		out.most = other.msgs + wrote - after.msgs - min(other.msgs+wrote-after.msgs, held)
		if other.least == after.most && other.last == after.last {
			out.least = out.most - min(out.most, after.agedBeside(other))
		}
	}
	return out
}

// fewer is a loss that an asking showed of a copy, when one was first seen and last, and whether it showed again.
type fewer struct {
	span
	since, last time.Time
	again       bool
}

// loses takes what an asking said of a copy of a mailbox. ONE DECIDES NOTHING: a loss is one that the next asking that
// can tell shows too, behind another entry of the log, or behind the same one dropsWithin later. IT MAY HAVE SHRUNK, by one letter for
// each entry between the two at most: what is lost here is read and dropped at the others. It is kept from look to look, since few can
// tell while mail comes, until the log ends in another term or the copy is seen to hold as many as the other did. THAT DOESN'T
// PROVE IT WHOLE, since letters that the others don't hold may stand in for lost ones. But those only get fewer, so where one asking showed a loss
// they hide it later only once it has shrunk to as many, and then none shows it until they are fewer than that, and two do after that.
// MORE THAN THE OTHER DID END NOTHING: then there are such letters, and they say nothing of the lost one.
func (r *record) loses(of versus, by span, now time.Time) {
	was, seen := r.fewer[of]
	switch {
	case by.tells && by.most == 0:
		delete(r.fewer, of)
	case !by.tells || by.least == 0:
	case !seen || by.ends != was.ends || by.least > was.most || was.least > by.most+by.at-min(by.at, was.at):
		r.fewer[of] = fewer{span: by, since: now, last: now}
	case by.at != was.at || now.Sub(was.since) >= dropsWithin:
		r.fewer[of] = fewer{span: by, since: was.since, last: now, again: true}
	}
}

// aging is the first letter that a mailbox's copy held once others older than that were gone from it, and when the other copy was counted
// that still had some, by its own server's clock: zero until one was counted after that. over is whether it was given expiryMargin to drop
// them too, and didn't, and theirs the first letter it held last, stored at theirsAt.
type aging struct {
	first, theirs      uint64
	seen, at, theirsAt time.Time
	over               bool
}

// ages is c, the copy that of names, as it is to be held against other: without its age limit where that doesn't explain any more why it
// begins later. WHAT GREW TOO OLD HERE HAS ALSO GROWN TOO OLD THERE expiryMargin later, so other has come to c's first letter by then, and
// gets the same time for the one that is the first now. Where it hasn't, what it has before that one is lost in c, UNTIL IT COMES THERE.
// How long c has begun later says nothing: while one letter after the other grows too old, a whole copy does all the time.
//
// THE LOSS THAT WAS SEEN SHRINKS MEANWHILE by what grows too old at other, and no entry of the log says so ([record.loses]). What is read
// there takes nothing off it while that first letter isn't too old: that is an entry, and a loss of few would be forgotten between two
// askings.
func (r *record) ages(of versus, c, other streamCopy) streamCopy {
	if !c.dropsOnAcks || c.keepsFor == 0 || c.group != other.group {
		return c
	}
	is, known := r.aging[of]
	old := !is.theirsAt.IsZero() && other.agedOut(is.theirsAt) // An empty copy has no first letter.
	if was, seen := r.fewer[of]; known && seen && old && other.first > is.theirs {
		if was.least <= other.first-is.theirs {
			delete(r.fewer, of)
		} else {
			was.least -= other.first - is.theirs
			r.fewer[of] = was
		}
	}
	is.theirs, is.theirsAt = other.first, other.firstAt
	switch {
	case c.first <= other.first:
		delete(r.aging, of)
		return c
	case !known || other.first >= is.first:
		is = aging{first: c.first, theirs: other.first, theirsAt: other.firstAt, seen: other.at}
	case is.at.IsZero() && other.at.After(is.seen):
		is.at = other.at
	case !is.at.IsZero() && other.at.Sub(is.at) >= expiryMargin:
		is.over = true
	}
	if r.aging[of] = is; is.over {
		c.keepsFor = 0
	}
	return c
}

// holdsAll is whether c, read after earlier, holds everything that one did, which only a copy does that dropped
// nothing since. BY FEWER THAN THAT ONE CAN'T TELL whether what is gone was acknowledged or lost.
func (c streamCopy) holdsAll(earlier streamCopy) bool {
	return c.last >= earlier.last && c.msgs >= earlier.msgs+c.last-earlier.last
}

// inDoubt is whether c, the copy of names, is judged by such looks alone: a mailbox's that is [record.doubted].
func (r *record) inDoubt(of versus, c streamCopy) bool {
	return c.dropsOnAcks && c.writes != writingStopped && r.doubted(of)
}

// looksCloser takes v, what one asking said of a copy beside another, and answers what they all say: that it is whole as
// soon as the two met, and else, once that has gone on for long enough, that it is short or can't be told. While it
// [record.rests] none begins. l is what it was over. A COPY IS CALLED SHORT BY THE LOG ALONE ([streamCopy.lacks], [streamCopy.trails]),
// which never tells that one is whole: it may hold as many as it should by letters that the others don't, in place of those it lost. By the counts
// one asking in five calls a whole copy short at sixty letters a second. ONE OF THIS LOOK'S OWN ASKINGS HAS TO SHOW IT, whatever earlier ones
// did: the copy may have been filled since.
func (r *record) looksCloser(of versus, v verdict, now time.Time) (all verdict, l closeLook, over bool) {
	l, goesOn := r.closer[of]
	if !goesOn || l.asked == 0 || r.brokeOff(of, l, now) {
		if r.rests(of, now) {
			return verdict{}, l, false
		}
		l = closeLook{began: now, early: now.Before(r.rest[of]) && !r.onlyGlimpsed(of.pair)}
	}
	l.latest = now
	l.asked++
	if v.more {
		l.more++
	}
	switch {
	case v.sure() && of.member != of.against:
		delete(r.closer, of)
		delete(r.fewer, of)
		r.rest[of] = now.Add(staysFor) // The next one is so late that the two prove it.
		return verdict{compared: true}, l, true
	case of.member != of.against && v.by.tells && v.by.most == 0 && r.onlyGlimpsed(of.pair) && r.vouches(of):
		delete(r.closer, of)
		delete(r.fewer, of)
		return verdict{compared: true}, l, true
	case v.level:
		l.level++
	case v.missing > 0:
		l.short++
	}
	if !l.early {
		r.loses(of, v.by, now)
	}
	if now.Sub(l.began) < closeFor {
		r.closer[of] = l
		return verdict{}, l, false
	}
	delete(r.closer, of)
	if l.early {
		return verdict{compared: true, open: true}, l, true
	}
	r.rest[of] = now.Add(r.restsFor(of, now))
	if was := r.fewer[of]; was.again && !was.last.Before(l.began) {
		return verdict{compared: true, missing: was.least, settles: true}, l, true
	}
	return verdict{compared: true, open: true, more: 2*l.more > l.asked}, l, true
}

// nears takes l, a closer look at mine that is over and said v: this member's own copy beside other. ONE THAT FINDS IT SHORT COUNTS,
// for under heavy mail a single asking shows nothing missing now and then, and one of those within the minute has the regular looks
// begin anew. What it found ends by one that finds the two alike, or if none says so again within [nearFor]. ONCE THAT STANDS it ends
// as any other does ([record.mends]).
func (r *record) nears(p pair, l closeLook, v verdict, mine, other streamCopy, now time.Time) {
	d, found := r.differs[p]
	_, told := d.told()
	switch {
	case v.missing > 0:
		if now.Sub(d.near.last) > nearFor {
			d.near.since = l.began
		}
		if !found {
			d.since, d.missing = now, v.missing // Past last, which the next single one goes by.
		}
		d.near.last, d.past = now, max(d.past, mine.last, other.last)
		r.foundShort(p, d, told)
	case found && !d.stands() && !d.near.last.IsZero() && (v.sure() || l.level > 0 && l.alike()):
		if d.near = (spell{}); d.since.After(d.last) {
			delete(r.differs, p)
		} else {
			r.differs[p] = d
		}
	}
}

// restsFor is how long after a look that is over at now, and didn't find the copy whole, the next one at it begins: A
// MINUTE, for a copy may stay short for days, and each look costs what forty regular ones do. BUT NONE WHILE
// EITHER MEMBER HAS JUST COME BACK FROM A CRASH: a whole copy may seem short for the first seconds, until the letters
// that nobody waits for are dropped there too, and the rest would double how long the others wait for it.
func (r *record) restsFor(of versus, now time.Time) time.Duration {
	if r.settling(of.member, now) || r.settling(of.against, now) {
		return 0
	}
	return lookEvery
}

// rests is whether the next look at that copy is still to wait: for its rest, or WHILE A STOP WAITS only until the two can prove it.
func (r *record) rests(of versus, now time.Time) bool {
	return now.Before(r.rest[of]) && (!r.hurries(now) && !r.hurriesAbout(versus{of.pair, r.self}, now) || !r.onlyGlimpsed(of.pair) && now.Sub(r.proofs[of.pair][of.against].last) < staysFor)
}

// hurries is whether this member's stop waits for what looks at the copies find, so that none rests. SUCH A LOOK ONLY PROVES A COPY WHOLE,
// or settles what one asking found of it: any other loss is found by those that come anyway. Six times as many looks would call six times
// as many whole copies short by mistake, while mail is heavy, and what is found falsely holds the stop up that the looks are for. NOT
// FOR LONGER THAN [hurriesFor], for the stop may wait for something else, for days.
func (r *record) hurries(now time.Time) bool {
	return now.Sub(r.stops.last) < asksWithin && now.Sub(r.stops.since) < hurriesFor
}

// stopWaits notes that somebody asks now whether this member may stop ([Watch.OthersLack]).
func (r *record) stopWaits(now time.Time) {
	if now.Sub(r.stops.last) >= asksWithin {
		r.stops.since = now
	}
	r.stops.last = now
}

// looking is whether such a look goes on at now.
func (r *record) looking(now time.Time) bool {
	maps.DeleteFunc(r.closer, func(of versus, l closeLook) bool { return r.brokeOff(of, l, now) })
	return len(r.closer)+len(r.hurriesTo(now)) > 0
}

// brokeOff is whether l, the look at of, got no answer for so long that it has to begin again. ONE THAT IS STILL COMING IN KEEPS IT, or
// is to be judged by what came ([Watch.done]).
func (r *record) brokeOff(of versus, l closeLook, now time.Time) bool {
	_, member := r.closerAsked[of.member]
	_, against := r.closerAsked[of.against]
	return now.Sub(l.latest) > closeGap && !member && !against
}

// looksAt is whether a look goes on at now that member's answers are for.
func (r *record) looksAt(member peerID, now time.Time) bool {
	return r.looking(now) && (slices.Contains(r.hurriesTo(now), member) || slices.ContainsFunc(slices.Collect(maps.Keys(r.closer)), func(of versus) bool {
		return of.member == member || of.against == member
	}))
}

// open is what a look now may tell of stream beside member, which holds a copy too: whether that one stays whole
// (theirs), and whether this member's does (mine).
func (r *record) open(stream string, member peerID, now time.Time) (theirs, mine bool) {
	looks := func(of versus, unproven bool) bool {
		_, goesOn := r.closer[of]
		return goesOn || unproven && !r.rests(of, now)
	}
	p, own := pair{stream, member}, versus{pair{stream, r.self}, member}
	theirs = looks(versus{p, r.witness(stream, member, now)}, r.settling(member, now) && r.told(p) != copyWhole || r.waitsFor(versus{p, r.witness(stream, member, now)}, now) || r.mailbox(p) && (r.told(p) == copyLacking || r.undecidedNew(p)) || r.mayBeCut(p) && (r.met[stream] || r.mustMeet[stream]) && !r.awaitsWord(stream) && !r.proofs[p][r.self].twice())
	return theirs, looks(own, (r.settling(r.self, now) || r.mendsBeside(own) || r.hasToMeet(stream)) && !r.proofs[own.pair][own.against].stands())
}

// seemsShort is whether of is this member's own copy of a mailbox, and two askings showed by the log that it lacks something of the other one
// ([record.loses]). THEN THE COPY IS IN DOUBT ([record.doubted]) AND LOOKED AT ([record.itself]), until a look finds it short or whole. It takes
// both: without the first no look begins, and without the second none judges it. A SERVER THAT RUNS ON LOSES LETTERS TOO, and no start has such
// a copy looked at. The regular looks go by the counts, which can hide the loss at each of them while mail comes.
//
// WHERE NO ASKING CAN TELL NOTHING FINDS IT: where more is dropped between any two counts than the copy lacks. That takes mail without a
// pause. The others' stops wait for this copy then, and say after ten minutes that it couldn't be compared ([record.unshown]).
func (r *record) seemsShort(of versus) bool {
	return of.member == r.self && of.against != r.self && r.fewer[of].again && r.mailbox(of.pair)
}

// proving is whether member is there to be asked now for such a look, and none goes on that asks it.
func (r *record) proving(member peerID, now time.Time) bool {
	if now.Sub(r.said[member].at) > 2*lookEvery || r.looksAt(member, now) {
		return false
	}
	for stream, members := range r.groups {
		if theirs, mine := r.open(stream, member, now); slices.Contains(members, member) && (theirs || mine || r.waitsOn(stream, member, now)) {
			return true
		}
	}
	return false
}

// itself takes a look at this member's own copy of stream, mine, beside another member's, where its server
// started after a crash: what a clean stop leaves goes by those ([record.proven]). And of a mailbox where it was short, and
// may not be any more. ELSE IT ONLY GOES ON UNTIL THE TWO ARE LEVEL, where a look found them to differ ([record.parts]). So it does WHERE
// THE COPY IS IN DOUBT AND NONE GOES ON FOR THAT, as while the next one rests: else that look would never be over, and what it was begun
// for stay open. While one does, its askings serve both.
func (r *record) itself(stream string, mine, before, other streamCopy, now time.Time) {
	of := versus{pair{stream, r.self}, other.member}
	if mine.level(other) && other.msgs <= mine.msgs || before.level(other) && other.msgs <= before.msgs {
		r.noMore[pair{stream, other.member}] = true
	}
	if r.runs[r.self].crashed || r.mendsBeside(of) || r.hasToMeet(stream) || r.seemsShort(of) {
		v, doubt, over := compare(mine, before, other), r.inDoubt(of, mine), true
		if v.compared && doubt {
			var l closeLook
			if v, l, over = r.looksCloser(of, v, now); over {
				r.nears(pair{stream, other.member}, l, v, mine, other, now)
			}
		}
		if over {
			// ONE LOOK THAT FINDS IT SHORT MAY BE WRONG, and takes nothing from what it met ([record.mayLack]). But it does after a crash, while
			// the log is played again.
			if !doubt || v.missing == 0 || r.runs[r.self].crashed || r.differs[pair{stream, other.member}].stands() {
				r.proves(of.pair, of.against, v, now)
			}
			r.vouched(stream)
		}
		if doubt && r.closer[of].asked > 0 {
			return
		}
	}
	if p := (pair{stream, other.member}); r.levelling(p, now) {
		r.closer[of] = closeLook{began: r.parted[p].at, latest: now}
	} else {
		delete(r.closer, of)
	}
}

// proven is whether the looks of this run proved this member's copy of stream whole beside that of each other
// of members ([record.proves]). ONE THAT ISN'T THERE LEAVES IT OPEN, for its copy may be the only one that
// shows what this one lacks. How long this server has run tells nothing: once it has played its log it cuts no
// copy any more, and what it cut by then is gone. NOR DOES ONE THAT IS SHORT PROVE A MAILBOX'S: that
// one is refilled first.
func (r *record) proven(stream string, members []peerID) bool {
	if _, short := r.fullest(stream); short {
		return false
	}
	if r.own[stream].dropsOnAcks && r.met[stream] {
		return true // Beside each that has to be met ([led.but]).
	}
	return !slices.ContainsFunc(members, func(m peerID) bool {
		return m != r.self && !r.proofs[pair{stream, r.self}][m].stands()
	})
}

// closely has [Watch.keepsLooking] go on where a look isn't over. w.mu is held.
func (w *Watch) closely(now time.Time) {
	if w.record.looking(now) {
		select {
		case w.closer <- struct{}{}:
		default:
		}
	}
}

// keepsLooking asks for counts every closeEvery while a look goes on, and at once where none did: a stop waits for that
// ([record.shows]), and where no mail comes one asking is all it takes.
func (w *Watch) keepsLooking(ctx context.Context) {
	for last := (time.Time{}); ; last = time.Now() {
		select {
		case <-ctx.Done():
			return
		case <-w.closer:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(closeEvery - time.Since(last)):
		}
		w.asksCloser((*record).looksAt)
		w.mu.Lock()
		w.closely(time.Now()) // One whose answers get lost is asked for again.
		w.mu.Unlock()
	}
}

// question is one that a member hasn't answered yet: when it was asked, and this member's copies just before.
type question struct {
	at  time.Time
	own map[string]streamCopy
	// number is what its answers come back under, so that one to a question given up counts for no later one, and heard when it was
	// sent, or something of its answer came since. None is one that isn't sent yet, while this member reads its own copies.
	number uint64
	heard  time.Time
	// checked is when its server was last asked whether it is done with it.
	checked time.Time
	// groups is the raft groups whose logs it was asked about before its counts and once more after them.
	groups []string
	// from, theirs and to are what it said so far, in this order: a server answers as it was asked.
	from, to map[string]raftLog
	theirs   map[string]streamCopy
}

// asksCloser asks each member of which wants says so for its counts, to tell whether a copy is whole. ONE AT A TIME:
// what comes back is held against this member's copies as they were before it was asked, however slow the way is.
//
// THE ANSWERS COUNT FOR THAT, and where one shows that this member's own copy lacks messages its consumers go, and the
// stream's lead unless it is a mailbox ([record.lacksCloser]). A refill goes by the regular looks.
func (w *Watch) asksCloser(wants func(r *record, member peerID, now time.Time) bool) {
	w.checksLate(time.Now())
	now, servers, questions, groups := time.Now(), map[peerID]string{}, map[peerID]question{}, []string{}
	w.mu.Lock()
	r := w.record
	for member, said := range r.said {
		if _, asked := r.closerAsked[member]; !asked && !said.off && wants(r, member, now) {
			streams := r.asksAbout(member, now)
			r.closerNumbered++
			is := question{at: now, number: r.closerNumbered, groups: r.groupsOf(streams), from: map[string]raftLog{}, to: map[string]raftLog{}}
			servers[member], questions[member], r.closerAsked[member] = said.server, is, is
			groups = append(groups, is.groups...)
		}
	}
	w.mu.Unlock()
	if len(servers) == 0 {
		return
	}
	slices.Sort(groups)
	own, err := w.ownPlaced(slices.Compact(groups))
	w.mu.Lock()
	r.putsCloser(questions, own, time.Now())
	w.mu.Unlock()
	if err != nil {
		return // It is asked again as after an answer that got lost.
	}
	for member, id := range servers {
		w.unasked(askPlaced(w.system, id, w.closerAnswers, questions[member]))
	}
}

// putsCloser notes own, this member's copies just before, for the questions that it puts to each member now.
func (r *record) putsCloser(questions map[peerID]question, own map[string]streamCopy, now time.Time) {
	r.notesUnfilled(own, now)
	for member, is := range questions {
		is.own, is.heard = own, now
		questions[member], r.closerAsked[member] = is, is
	}
}

// waits is whether nothing is to be done about q yet: something of its answer came within closeGap, or q isn't sent.
func (q question) waits(now time.Time) bool {
	return q.heard.IsZero() || now.Sub(q.heard) <= closeGap
}

// said is whether the answer is all there: the counts, and where each log stood after them.
func (q question) said() bool { return q.theirs != nil && len(q.to) == len(q.groups) }

// closerSaidTo and placeSaidTo end the subjects that a server answers question number under.
func closerSaidTo(number uint64) string { return closerSaid + strconv.FormatUint(number, 10) }

func placeSaidTo(number uint64) string { return placeSaid + strconv.FormatUint(number, 10) + "-" }

// doneSaidTo ends the subject of the answer to whether a server is done with question number.
func doneSaidTo(number uint64) string { return doneSaid + strconv.FormatUint(number, 10) }

// askPlaced asks whom for its counts, and before and after them where the logs of q's groups stand. IN THIS ORDER, as
// [askWrites] and [askCounts] are.
func askPlaced(system *nats.Conn, whom, inbox string, q question) error {
	places := func() error {
		for _, group := range q.groups {
			if err := askLog(system, whom, inbox, placeSaidTo(q.number), group); err != nil {
				return err
			}
		}
		return nil
	}
	if err := places(); err != nil {
		return err
	}
	if err := askServer(system, countsAsked, whom, inbox+closerSaidTo(q.number), askedCloser); err != nil {
		return err
	}
	return places()
}

// saidCloser takes one server's answer to a question of a closer look. APART FROM [Watch.said], where what a regular look finds is acted on
// before the next answer is taken: giving up the leads of consumers waits for other members. With 200 seats and 40 letters a second a fifth
// to a third of those answers were taken one to five seconds after they were given, and behind them these would come too late.
func (w *Watch) saidCloser(m *nats.Msg) {
	switch {
	case strings.Contains(m.Subject, placeSaid):
		w.placed(m)
		return
	case strings.Contains(m.Subject, doneSaid):
		w.done(m)
		return
	}
	var resp server.ServerAPIJszResponse
	if json.Unmarshal(m.Data, &resp) == nil && fromAnother(resp, w.ns.Name()) {
		w.counted(m.Subject, resp)
	}
}

// counted takes the counts among a member's answers.
func (w *Watch) counted(subject string, resp server.ServerAPIJszResponse) {
	member := idOf(resp.Server.Name)
	theirs, told := copiesIn(resp.Data, resp.Server.Name)
	w.mu.Lock()
	r := w.record
	maps.Copy(r.names, told)
	r.stores[member] = storeOf(resp.Data)
	q, asked := r.closerAsked[member]
	if !asked || !strings.HasSuffix(subject, closerSaidTo(q.number)) || resp.Data.Disabled || r.said[member].server != resp.Server.ID {
		w.mu.Unlock()
		return
	}
	q.theirs, q.heard = theirs, time.Now()
	r.closerAsked[member] = q
	w.mu.Unlock()
	w.judgesCloser(member, false)
}

// checksLate asks each server that nothing of an answer came from for closeGap whether it is done with the question. ONE THAT IS STILL AT IT
// ISN'T ASKED ANEW, however long it takes: it answers in the order it was asked, so what isn't there once it answers this was lost. A member
// that isn't heard at all any more is waited for no longer.
func (w *Watch) checksLate(now time.Time) {
	late := map[string]uint64{}
	w.mu.Lock()
	for member, q := range w.record.closerAsked {
		said := w.record.said[member]
		switch {
		case now.Sub(said.at) > 2*lookEvery:
			delete(w.record.closerAsked, member)
		case !q.waits(now) && now.Sub(q.checked) > closeGap:
			q.checked = now
			w.record.closerAsked[member], late[said.server] = q, q.number
		}
	}
	w.mu.Unlock()
	for id, number := range late {
		w.unasked(askDone(w.system, id, w.closerAnswers, number))
	}
}

// askDone asks whom for as little as there is, a log that nobody runs: that it answers says that it is done with question number. FOR A
// LOG, as the question did: nats-server works off a STATSZ in a row of its own, so its answer would come before what is still waited for.
func askDone(system *nats.Conn, whom, inbox string, number uint64) error {
	return askServer(system, logsAsked, whom, inbox+doneSaidTo(number), server.RaftzOptions{AccountFilter: server.DEFAULT_GLOBAL_ACCOUNT, GroupFilter: "none"})
}

// done judges a question that its server is done with by what came of the answer, and forgets it, so that the member is asked again.
// ONE MAILBOX THAT NOTHING IS SAID OF COSTS NO OTHER ITS LOOK, or none would ever be over with it.
func (w *Watch) done(m *nats.Msg) {
	from, _, _, ok := logIn(m, doneSaid)
	if !ok {
		return
	}
	member := idOf(from.Name)
	w.mu.Lock()
	q, asked := w.record.closerAsked[member]
	if asked = asked && strings.HasSuffix(m.Subject, doneSaidTo(q.number)) && w.record.said[member].server == from.ID; asked && q.theirs == nil {
		delete(w.record.closerAsked, member)
		asked = false
	}
	w.mu.Unlock()
	if asked {
		w.judgesCloser(member, true)
	}
}

// judgesCloser has [Watch.answeredCloser] judge what member said, once that is all there, or lapsed says that no more will come. THEN ONLY WHAT
// WAS AT REST: this member's copies are read so long after the counts that any other had letters read since, and would look short by them.
func (w *Watch) judgesCloser(member peerID, lapsed bool) {
	w.mu.Lock()
	q, asked := w.record.closerAsked[member]
	complete := asked && (q.said() || lapsed)
	w.mu.Unlock()
	if !complete {
		return
	}
	own, err := w.ownPlaced(q.groups)
	if err != nil {
		return
	}
	w.mu.Lock()
	now, short, hand := time.Now(), []string{}, []handOver{}
	if is, still := w.record.closerAsked[member]; still && is.number == q.number {
		places(q.theirs, q.from, q.to)
		if lapsed {
			maps.DeleteFunc(q.theirs, func(_ string, c streamCopy) bool { return c.place == place{} })
		}
		short, hand = w.answeredCloser(member, own, q.theirs, now)
	}
	for _, stream := range short {
		w.record.giving[stream] = member
	}
	w.record.yields = append(w.record.yields, hand...)
	w.mu.Unlock()
	w.remember()
	if len(short) > 0 {
		select {
		case w.found <- struct{}{}:
		default:
		}
	}
}

// givesFound gives up what this member leads of the streams that a closer look found its own copy of short. IN A ROW OF ITS OWN, for that
// waits for other members, and the answers to closer looks wait for nothing ([Watch.saidCloser]).
func (w *Watch) givesFound(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.found:
			w.gives()
		}
	}
}

// gives is one round of it: the streams' leads first, then the consumers.
func (w *Watch) gives() {
	short := map[string][]string{}
	w.mu.Lock()
	for stream, member := range w.record.giving {
		short[w.record.names.of(member)] = append(short[w.record.names.of(member)], stream)
	}
	clear(w.record.giving)
	hand := w.record.yields
	w.record.yields = nil
	w.mu.Unlock()
	stops, _ := w.stopped()
	_, unlisted := stoppedOf(stops)
	for _, h := range hand {
		w.handOver(h, unlisted)
	}
	for name, streams := range short {
		w.handOverConsumers(streams, nil, name, unlisted, time.Now())
	}
}

// answeredCloser takes member's answer to that, of the streams whose copies there or here are in question. THE REST IS
// WHAT IT SAID AT THE LAST REGULAR LOOK: a stream's settings, which it wasn't asked for, and whether it still writes its
// copy, for its word on that is good for one answer. A copy that stopped since gets nothing new, which no look takes
// for whole.
func (w *Watch) answeredCloser(member peerID, own, theirs map[string]streamCopy, now time.Time) (short []string, hand []handOver) {
	r, looked := w.record, map[string]streamCopy{}
	before := r.closerAsked[member].own
	delete(r.closerAsked, member)
	for stream, c := range theirs {
		was := r.said[member].copies[stream]
		if c.group == "" || c.group != was.group {
			continue
		}
		c.writes, c.keepsFor, c.dropsOnAcks, c.copies, c.lowered = was.writes, was.keepsFor, was.dropsOnAcks, was.copies, was.lowered
		if c.place != (place{}) {
			if r.counted[member] == nil {
				r.counted[member] = map[string]lastCount{}
			}
			r.counted[member][stream] = lastCount{c, now}
		}
		p := pair{stream, member}
		r.showsAll(p, c, before[stream], own[stream], now)
		if was, is := before[stream], own[stream]; was.level(c) || is.level(c) {
			alike := was.alike(c) || is.alike(c)
			if l := r.led[stream]; alike && l != nil {
				l.lacks = false
			}
			if r.levels(p, alike, c.place, now) && c.dropsOnAcks {
				mine := is
				if !is.level(c) {
					mine = was
				}
				if mine.msgs <= c.msgs {
					r.lacksLevel(p, r.self)
				}
				if c.msgs <= mine.msgs {
					r.lacksLevel(p, member)
				}
			}
		}
		if is, held := own[stream]; held {
			if leads, lacks := r.lacksCloser(p, is, before[stream], c, now); lacks {
				short, hand = append(short, stream), append(hand, leads...)
			}
		}
		other, mine := r.open(stream, member, now)
		if other && !r.inDoubt(versus{p, r.self}, c) && !r.keepsFromRefill(versus{p, r.witness(stream, member, now)}) && (r.mayBeCut(p) || r.arrived[p]) {
			r.meetsCloser(p, c, own[stream], before[stream], now)
			other = false
		}
		if other {
			looked[stream] = c
		} else if mine {
			r.itself(stream, own[stream], before[stream], c, now)
		}
	}
	regular := r.own
	r.own = own
	r.weigh(looked, before, now)
	for stream := range theirs {
		r.weighsAlong(stream, member, now)
	}
	r.own = regular
	w.closely(now)
	return short, hand
}

// weighsAlong holds the copies of stream that others counted just before against member's, whose answer came now, where they are judged beside
// that one ([record.witness]). THE ANSWERS TO ONE ASKING COME IN ANY ORDER, and [record.weigh] has only what member said before: under mail
// the two never stood behind one entry of the log then, so where the leader answered last no other short copy was found.
func (r *record) weighsAlong(stream string, member peerID, now time.Time) {
	c, counted := r.counted[member][stream]
	if !counted || !c.at.Equal(now) {
		return
	}
	for _, other := range r.groups[stream] {
		p := pair{stream, other}
		its, said := r.counted[other][stream]
		if other == r.self || other == member || !said || now.Sub(its.at) > closeGap || r.witness(stream, other, now) != member {
			continue
		}
		if r.inDoubt(versus{p, member}, its.streamCopy) {
			r.weighs(p, its.streamCopy, c.streamCopy, c.streamCopy, now)
		}
	}
}
