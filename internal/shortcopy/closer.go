package shortcopy

import (
	"context"
	"maps"
	"slices"
	"time"
)

const (
	// closeFor is how long a look at a mailbox's copy in doubt goes on ([record.inDoubt]), closeEvery how often it
	// asks meanwhile, and wholeIn how many askings that could tell there may be to each that showed the copy whole.
	//
	// ONE ASKING TELLS NOTHING WHERE MAIL IS READ ALL THE TIME: one member drops a letter before the other does, or
	// after. Measured with three members, by looks of ten seconds: at copies that lacked 4 letters, with answers that came at
	// once, 1 of 421 showed them whole at 27 % of the askings that could tell, and no other at more than 23 %. At whole copies
	// 2 of 292 were below a quarter, one at 17 % and one at none of the two that could tell. ONE IN FOUR LIES BETWEEN THEM,
	// AND BOTH MISTAKES STAY POSSIBLE: so a short copy goes by two in a row, and a whole one is looked at again. A second is
	// too short: at 474 letters whole ones showed none for up to 3.
	closeFor   = 10 * time.Second
	closeEvery = 250 * time.Millisecond
	wholeIn    = 4

	// wholeStill is how many askings more that showed it short such a look has to bear and still find the copy whole, or it
	// can't tell. SLOW ANSWERS ARE FEW, for one question at a time is on its way: of some 14 in ten seconds, each 0.9 s late,
	// four or five can tell, and where 1 of 4 showed it whole twice a short copy was let go (measured). By the answers that
	// were recorded then, 244 looks that overlap call no short copy whole with six more, and 37 of 40 a whole one. TO WAIT
	// FOR THIRTY ANSWERS INSTEAD let 6 of 42 looks call a short one whole, and with the six it only has whole copies wait
	// longer. Where answers come at once 4 of 175 looks can't tell for the six, and another one follows.
	wholeStill = 6

	// closeGap is after how long without an answer such a look is given up, and the question put again: twelve times
	// what a member waits between two of them, and thirty times the longest round trip measured with, 100 ms.
	closeGap = 3 * time.Second

	// tellsRow is how many askings that could tell a look needs to count towards a [row], half of those it has where each
	// answer comes at once, and rowWholeIn how many of them there may be to each that showed the copy whole. MORE THAN MAKES
	// ONE COUNT AS LACKING, for two such looks empty this member's copy, or have a person restart another. Measured with three members, one killed
	// 48 times: 0 of 378 looks at whole copies said short by this, and 14 by the others' line, each by 15 askings or fewer.
	// Of a copy 70 letters short 31 of 33 looks said so, and 24 of 34 on a slowed disk.
	tellsRow   = int(closeFor/closeEvery) / 2
	rowWholeIn = 6
)

// closeLook is such a look: how many askings showed the copy whole, and how many short.
type closeLook struct {
	began, latest time.Time
	whole, short  int
	missing       uint64
}

// lacks is whether l says surely enough that the copy is short to count towards a row ([tellsRow]).
func (l closeLook) lacks() bool {
	told := l.whole + l.short
	return told >= tellsRow && l.whole*rowWholeIn <= told
}

// ended is a look that is over: when it began, and what it said.
type ended struct {
	began time.Time
	says  verdict
}

// row is the looks in a row that found a copy short: since when, how many, and what the last of them missed. ONE THAT CAN'T
// TELL NEITHER COUNTS NOR ENDS IT, and one that finds the copy whole does.
type row struct {
	since   time.Time
	times   int
	missing uint64
}

// stands is whether they are enough to act on. ONE LOOK CAN BE WRONG, and none of 186 pairs was in the measurement
// that [tellsRow] names.
func (l row) stands() bool { return l.times >= 2 }

// holdsAll is whether c, read after earlier, holds everything that one did, which only a copy does that dropped
// nothing since. BY FEWER THAN THAT ONE CAN'T TELL whether what is gone was acknowledged or lost.
func (c streamCopy) holdsAll(earlier streamCopy) bool {
	return c.last >= earlier.last && c.msgs >= earlier.msgs+c.last-earlier.last
}

// inDoubt is whether c, the copy of names, is judged by such looks alone: a mailbox's that is [record.doubted].
func (r *record) inDoubt(of versus, c streamCopy) bool {
	return c.dropsOnAcks && c.writes != writingStopped && r.doubted(of)
}

// looksCloser takes v, what one asking said of a copy beside another, and answers what they all say once that has
// gone on for long enough. While it [record.rests] none begins.
func (r *record) looksCloser(of versus, v verdict, now time.Time) (all verdict, over bool) {
	l, goesOn := r.closer[of]
	if !goesOn || now.Sub(l.latest) > closeGap {
		if r.rests(of, now) {
			return verdict{}, false
		}
		l = closeLook{began: now}
	}
	l.latest = now
	switch {
	case v.sure():
		l.whole++
	case v.missing > 0:
		l.short, l.missing = l.short+1, max(l.missing, v.missing)
	}
	if now.Sub(l.began) < closeFor {
		r.closer[of] = l
		return verdict{}, false
	}
	delete(r.closer, of)
	all.compared = true
	switch told := l.whole + l.short; {
	case l.whole*wholeIn < told:
		all.missing, all.settles = l.missing, true
	case l.whole*wholeIn < told+wholeStill:
		all.open = true
	}
	r.looked[of] = ended{l.began, all}
	found := r.counts(of, l, all, now)
	r.rest[of] = now.Add(r.restsFor(of, all, found, now))
	return all, true
}

// counts takes l, a look at of that is over at now and says all, into the row of those that found that copy short, and answers
// whether it is one of them. ONE THAT IS SHORT BY FEWER ASKINGS ends a proof and so holds a refill up, but names nobody. Of the
// others' beside this member's nobody asks for a row.
func (r *record) counts(of versus, l closeLook, all verdict, now time.Time) (found bool) {
	switch {
	case of.against == r.self:
	case all.whole():
		delete(r.rows, of)
	case l.lacks():
		is := r.rows[of]
		if is.times == 0 {
			is.since = l.began
		}
		is.times, is.missing = is.times+1, l.missing
		if r.rows[of] = is; of.member == r.self && is.stands() {
			r.finds(of, is, now)
		}
		return true
	}
	return false
}

// finds has the alarm stand for this member's copy of a mailbox, which the looks of l found short beside another's. NO
// MINUTE OF SINGLE LOOKS IS WAITED FOR: on a mailbox in use one of them finds a short copy whole now and then, and begins it anew.
func (r *record) finds(of versus, l row, now time.Time) {
	p := pair{of.stream, of.against}
	d, found := r.differs[p]
	_, told := d.told()
	if !found {
		d = difference{since: l.since, last: now, unsure: r.said[p.member].copies[p.stream].writes != writingOn}
	}
	if d.known.IsZero() {
		d.known = l.since
	}
	d.missing = max(l.missing, 1)
	r.differs[p] = d
	if !told {
		r.weighAnew(p.stream)
	}
}

// surely is whether the closer looks found this member's copy of p's stream short beside that of p's member.
func (r *record) surely(p pair) bool {
	return r.rows[versus{pair{p.stream, r.self}, p.member}].stands()
}

// seemsShort is whether of, this member's own copy of a mailbox beside another's, is looked at more closely though no crash
// asks for it: it is known to be short, or two single looks in a row found that.
func (r *record) seemsShort(of versus) bool {
	d, found := r.differs[pair{of.stream, of.against}]
	_, known := r.known[of.stream]
	return r.mailbox(of.pair) && (r.rows[of].times > 0 || known || found && (d.lasts() || !d.known.IsZero()))
}

// restsFor is how long after a look that said v, over at now, the next one at the same copy begins. found is whether it is one
// of a row that found it short. After one that
// found it whole that is so late that the two prove it ([staysFor]).
//
// RIGHT AFTER THE FIRST THAT FOUND IT SHORT as long as a look: two that far apart were measured ([row.stands]).
//
// ELSE A MINUTE, for a copy may stay short for days, and each look costs what forty regular ones do. BUT NONE WHILE
// EITHER MEMBER HAS JUST COME BACK FROM A CRASH: a whole copy may seem short for the first seconds, until the letters
// that nobody waits for are dropped there too, and the rest would double how long the others wait for it.
func (r *record) restsFor(of versus, v verdict, found bool, now time.Time) time.Duration {
	switch {
	case v.whole():
		return staysFor - closeFor
	case found && r.rows[of].times == 1:
		return closeFor
	case of.member == r.self && r.rows[of].stands():
	case r.settling(of.member, now) || r.settling(of.against, now):
		return 0
	}
	return lookEvery
}

// rests is whether the next look at that copy is still to wait. None does that a refill waits for ([record.asksLast]).
func (r *record) rests(of versus, now time.Time) bool {
	return now.Before(r.rest[of]) && !r.asksLast(of)
}

// looking is whether such a look goes on at now.
func (r *record) looking(now time.Time) bool {
	maps.DeleteFunc(r.closer, func(_ versus, l closeLook) bool { return now.Sub(l.latest) > closeGap })
	return len(r.closer) > 0
}

// looksAt is whether a look goes on at now that member's answers alone are for: at its copy beside this member's, or at this
// member's beside that. Two others are asked one after the other ([record.nextPair]).
func (r *record) looksAt(member peerID, now time.Time) bool {
	return r.looking(now) && slices.ContainsFunc(slices.Collect(maps.Keys(r.closer)), func(of versus) bool {
		return of.member == member && (of.against == r.self || of.against == member) || of.member == r.self && of.against == member
	})
}

// open is what a look now may tell of stream by member's answer alone: whether its copy stays whole (theirs), and whether
// this member's does (mine).
func (r *record) open(stream string, member peerID, now time.Time) (theirs, mine bool) {
	fullest, _ := r.fullest(stream)
	return (fullest == r.self || fullest == member) && r.due(versus{pair{stream, member}, fullest}, now),
		r.due(versus{pair{stream, r.self}, member}, now)
}

// due is whether a look at of goes on at now, or is to begin.
func (r *record) due(of versus, now time.Time) bool {
	_, goesOn := r.closer[of]
	return goesOn || r.inQuestion(of, now) && !r.rests(of, now)
}

// inQuestion is whether looks at of are asked for: for a refill, or since one of the two members came back from a crash, or the copy
// was found short.
func (r *record) inQuestion(of versus, now time.Time) bool {
	if r.proofFor(of) || r.asksLast(of) {
		return true
	}
	if of.member == r.self {
		return r.settling(r.self, now) && !r.proofs[of].stands() || r.mailbox(of.pair) && r.doubted(of)
	}
	fullest, _ := r.fullest(of.stream)
	return of.against == fullest && (r.settling(of.member, now) && r.told(of.pair) != copyWhole || r.mailbox(of.pair) && r.told(of.pair) == copyLacking)
}

// proofFor is whether of has yet to be proven whole before this member's own copy of a mailbox, found short beside the
// leader's, may go: every other copy beside the leader's, and the leader's beside every other. FROM THE FIRST LOOK ON THAT FOUND
// IT SHORT, so that both take no longer than one.
func (r *record) proofFor(of versus) bool {
	if of.member == r.self || of.against == r.self || of.member == of.against || r.proofs[of].stands() {
		return false
	}
	return slices.ContainsFunc([]peerID{of.member, of.against}, func(leader peerID) bool {
		return r.said[leader].copies[of.stream].leads && r.rows[versus{pair{of.stream, r.self}, leader}].times > 0
	})
}

// lastLook is what a refill of a mailbox's copy waits for, once its blocks are set aside: looks begun after at, beside leader's.
type lastLook struct {
	at     time.Time
	leader peerID
}

// asksLast is whether a refill waits for a look at of that isn't over. One that can't tell of another's copy is followed by the next.
func (r *record) asksLast(of versus) bool {
	last, waits := r.lasts[of.stream]
	if !waits || of.against == r.self || of.member != last.leader && of.against != last.leader || of.member == of.against {
		return false
	}
	is := r.looked[of]
	return is.began.Before(last.at) || of.member != r.self && is.says.open
}

// proving is whether member is there to be asked now for such a look, and none goes on that asks it.
func (r *record) proving(member peerID, now time.Time) bool {
	if now.Sub(r.said[member].at) > 2*lookEvery || r.looksAt(member, now) {
		return false
	}
	for stream, members := range r.groups {
		if theirs, mine := r.open(stream, member, now); slices.Contains(members, member) && (theirs || mine) {
			return true
		}
	}
	return false
}

// itself takes a look at this member's own copy of stream, mine, beside another member's, where its server
// started after a crash: what a clean stop leaves goes by those ([record.proven]). And of a mailbox's that seems short, where
// they decide on a refill ([record.counts]), and two that find it whole end its alarm.
func (r *record) itself(stream string, mine, before, other streamCopy, now time.Time) {
	of, v := versus{pair{stream, r.self}, other.member}, compare(mine, before, other)
	_, goesOn := r.closer[of]
	closer := r.inDoubt(of, mine) || goesOn || r.asksLast(of)
	if !r.runs[r.self].crashed && !closer {
		return
	}
	if v.compared && closer {
		var over bool
		if v, over = r.looksCloser(of, v, now); !over {
			return
		}
	}
	if whole := r.proves(of.pair, of.against, v, now); whole && closer && mine.dropsOnAcks && r.rows[of].times == 0 {
		delete(r.differs, pair{stream, other.member})
		delete(r.mending, pair{stream, other.member})
		r.compared(stream, other.member, mine.members)
	}
}

// between takes a look at c, the copy that of names, beside other, the one it is held against, which was read just before c's
// member was asked ([question.beside]). THE LAST REGULAR ANSWER WON'T DO FOR THAT: it is seconds old, and any letter dropped since
// leaves open whether c lacks one ([streamCopy.holdsAll]).
//
// A COPY THAT IS IN NO DOUBT KEEPS ITS NAME meanwhile: what is said of it goes by single looks, as before, and only the proof is new.
func (r *record) between(of versus, c, other streamCopy, now time.Time) {
	if fullest, _ := r.fullest(of.stream); of.against == fullest && r.inDoubt(of, c) {
		r.weighs(of.pair, c, other, other, now)
		return
	}
	v := beside(c, other, other)
	if _, goesOn := r.closer[of]; !v.compared || !goesOn && !r.proofFor(of) && !r.asksLast(of) {
		return
	}
	if all, over := r.looksCloser(of, v, now); over {
		if all.missing > 0 {
			delete(r.proofs, of)
		}
		r.shows(of, all, now)
	}
}

// proven is whether the looks of this run proved this member's copy of stream whole beside that of each other
// of members ([record.proves]). ONE THAT ISN'T THERE LEAVES IT OPEN, for its copy may be the only one that
// shows what this one lacks. How long this server has run tells nothing: once it has played its log it cuts no
// copy any more, and what it cut by then is gone.
func (r *record) proven(stream string, members []peerID) bool {
	if _, short := r.fullest(stream); short {
		return false
	}
	return !slices.ContainsFunc(members, func(m peerID) bool {
		return m != r.self && !r.proofs[versus{pair{stream, r.self}, m}].stands()
	})
}

// closely has [Watch.keepsLooking] go on where a look isn't over, or one at two others' copies is to begin, which no regular
// answer does. w.mu is held.
func (w *Watch) closely(now time.Time) {
	if _, is := w.record.nextPair(now); is || w.record.looking(now) {
		select {
		case w.closer <- struct{}{}:
		default:
		}
	}
}

// keepsLooking asks for counts every closeEvery while a look goes on.
func (w *Watch) keepsLooking(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.closer:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(closeEvery):
		}
		w.asksCloser((*record).looksAt)
		w.mu.Lock()
		w.closely(time.Now()) // One whose answers get lost is asked for again.
		w.mu.Unlock()
	}
}

// question is one that a member hasn't answered yet: when it was asked, and this member's copies just before. then is who is asked
// next, once it is answered, and beside what the one before it answered, whom that was in each of the copies.
type question struct {
	at     time.Time
	own    map[string]streamCopy
	then   []peerID
	beside map[string]streamCopy
}

// isAsked is whether member is asked something now that it may still answer, or is one of two that are asked in turn.
func (r *record) isAsked(member peerID, now time.Time) bool {
	q, asked := r.closerAsked[member]
	return asked && now.Sub(q.at) <= closeGap || now.Sub(r.inTurn[member]) <= closeGap
}

// nextPair is two others whose copies are to be held against each other at now, the two that waited the longest where there are more.
// FIRST ONE IS ASKED, THEN THE OTHER, THEN THE FIRST AGAIN, each once the one before has answered: so each copy is held against one
// read just before it, as this member's own is, and three answers tell of both.
func (r *record) nextPair(now time.Time) (two [2]peerID, is bool) {
	there := func(m peerID) bool {
		said := r.said[m]
		return m != r.self && !said.off && now.Sub(said.at) <= 2*lookEvery
	}
	for stream, members := range r.groups {
		for _, member := range members {
			for _, against := range members {
				if member == against || !there(member) || !there(against) || !r.due(versus{pair{stream, member}, against}, now) ||
					!judge(r.said[member].copies[stream], r.said[against].copies[stream]).compared {
					continue
				}
				next := [2]peerID{min(member, against), max(member, against)}
				if sooner := r.paired[next].Compare(r.paired[two]); !is || sooner < 0 || sooner == 0 && slices.Compare(next[:], two[:]) < 0 {
					two, is = next, true
				}
			}
		}
	}
	return two, is
}

// asksCloser asks each member of which wants says so for its counts, to tell whether a copy is whole. ONE AT A TIME:
// what comes back is held against this member's copies as they were before it was asked, however slow the way is.
//
// THE ANSWERS COUNT FOR THAT ALONE. A lead, a reader and a refill go by the regular looks: each look finds some whole
// copies of a mailbox in use short, and gives the leads of its consumers away, so more of them would do that more often.
func (w *Watch) asksCloser(wants func(r *record, member peerID, now time.Time) bool) {
	w.mu.Lock()
	asks := w.record.nextAsked(wants, time.Now())
	w.mu.Unlock()
	w.puts(asks)
}

// nextAsked is who is asked what at now, by wants of each member and by the looks at two others' copies, and notes that they are.
func (r *record) nextAsked(wants func(r *record, member peerID, now time.Time) bool, now time.Time) map[peerID]question {
	asks := map[peerID]question{}
	two, is := r.nextPair(now)
	for member, said := range r.said {
		// The two wait for an answer on its way, or whoever is asked for itself would always be busy.
		if !(is && slices.Contains(two[:], member)) && !r.isAsked(member, now) && !said.off && wants(r, member, now) {
			asks[member] = question{at: now}
		}
	}
	if is && !r.isAsked(two[0], now) && !r.isAsked(two[1], now) {
		asks[two[0]] = question{at: now, then: []peerID{two[1], two[0]}}
		r.paired[two], r.inTurn[two[0]], r.inTurn[two[1]] = now, now, now
	}
	maps.Copy(r.closerAsked, asks)
	return asks
}

// puts puts the questions of asks, which are noted already, once this member's own copies were read.
func (w *Watch) puts(asks map[peerID]question) {
	if len(asks) == 0 {
		return
	}
	own, err := w.ownCopies()
	servers := map[peerID]string{}
	w.mu.Lock()
	for member, q := range asks {
		q.own = own
		servers[member], w.record.closerAsked[member] = w.record.said[member].server, q
	}
	w.mu.Unlock()
	if err != nil {
		return // It is asked again as after an answer that got lost.
	}
	for _, id := range servers {
		w.unasked(askServer(w.system, countsAsked, id, w.answers+closerSaid, askedCloser))
	}
}

// answeredCloser takes member's answer to that, of the streams whose copies there or here are in question. THE REST IS
// WHAT IT SAID AT THE LAST REGULAR LOOK: a stream's settings, which it wasn't asked for, and whether it still writes its
// copy, for its word on that is good for one answer. A copy that stopped since gets nothing new, which no look takes
// for whole. It answers who is to be asked next ([Watch.puts]).
func (w *Watch) answeredCloser(member peerID, own, theirs map[string]streamCopy, now time.Time) (next map[peerID]question) {
	r, looked := w.record, map[string]streamCopy{}
	q := r.closerAsked[member]
	before := q.own
	delete(r.closerAsked, member)
	regular := r.own
	r.own = own
	for stream, c := range theirs {
		was := r.said[member].copies[stream]
		if c.group == "" || c.group != was.group {
			delete(theirs, stream) // Or it would go along to whom is asked next without its word on whether it is still written.
			continue
		}
		c.writes, c.keepsFor, c.dropsOnAcks, c.copies, c.lowered = was.writes, was.keepsFor, was.dropsOnAcks, was.copies, was.lowered
		theirs[stream] = c
		if other, held := q.beside[stream]; held {
			r.between(versus{pair{stream, member}, other.member}, c, other, now)
		}
		if other, mine := r.open(stream, member, now); other {
			looked[stream] = c
		} else if mine {
			r.itself(stream, own[stream], before[stream], c, now)
		}
	}
	r.weigh(looked, before, now)
	r.own = regular
	if len(q.then) > 0 {
		next = map[peerID]question{q.then[0]: {at: now, then: q.then[1:], beside: theirs}}
		maps.Copy(r.closerAsked, next)
	} else {
		delete(r.inTurn, member)
		for _, other := range q.beside {
			delete(r.inTurn, other.member)
		}
	}
	w.closely(now)
	return next
}
