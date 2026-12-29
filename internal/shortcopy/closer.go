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
)

// closeLook is such a look: how many askings showed the copy whole, and how many short.
type closeLook struct {
	began, latest time.Time
	whole, short  int
	missing       uint64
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
	r.rest[of] = now.Add(r.restsFor(of, all, now))
	return all, true
}

// restsFor is how long after a look that said v, over at now, the next one at the same copy begins. After one that
// found it whole that is so late that the two prove it ([staysFor]).
//
// ELSE A MINUTE, for a copy may stay short for days, and each look costs what forty regular ones do. BUT NONE WHILE
// EITHER MEMBER HAS JUST COME BACK FROM A CRASH: a whole copy may seem short for the first seconds, until the letters
// that nobody waits for are dropped there too, and the rest would double how long the others wait for it.
func (r *record) restsFor(of versus, v verdict, now time.Time) time.Duration {
	switch {
	case v.whole():
		return staysFor - closeFor
	case r.settling(of.member, now) || r.settling(of.against, now):
		return 0
	}
	return lookEvery
}

// rests is whether the next look at that copy is still to wait.
func (r *record) rests(of versus, now time.Time) bool { return now.Before(r.rest[of]) }

// looking is whether such a look goes on at now.
func (r *record) looking(now time.Time) bool {
	maps.DeleteFunc(r.closer, func(_ versus, l closeLook) bool { return now.Sub(l.latest) > closeGap })
	return len(r.closer) > 0
}

// looksAt is whether a look goes on at now that member's answers are for.
func (r *record) looksAt(member peerID, now time.Time) bool {
	return r.looking(now) && slices.ContainsFunc(slices.Collect(maps.Keys(r.closer)), func(of versus) bool {
		return of.member == member || of.member == r.self && of.against == member
	})
}

// open is what a look now may tell of stream beside member, which holds a copy too: whether that one stays whole
// (theirs), and whether this member's does (mine).
func (r *record) open(stream string, member peerID, now time.Time) (theirs, mine bool) {
	fullest, _ := r.fullest(stream)
	looks := func(of versus, unproven bool) bool {
		_, goesOn := r.closer[of]
		return goesOn || unproven && !r.rests(of, now)
	}
	p, own := pair{stream, member}, versus{pair{stream, r.self}, member}
	theirs = looks(versus{p, fullest}, r.settling(member, now) && r.told(p) != copyWhole || r.mailbox(p) && r.told(p) == copyLacking)
	return theirs, looks(own, r.settling(r.self, now) && !r.proofs[own].stands())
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
// started after a crash: what a clean stop leaves goes by those ([record.proven]).
func (r *record) itself(stream string, mine, before, other streamCopy, now time.Time) {
	if !r.runs[r.self].crashed {
		return
	}
	of, v := versus{pair{stream, r.self}, other.member}, compare(mine, before, other)
	if v.compared && r.inDoubt(of, mine) {
		var over bool
		if v, over = r.looksCloser(of, v, now); !over {
			return
		}
	}
	r.proves(of.pair, of.against, v, now)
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

// closely has [Watch.keepsLooking] go on where a look isn't over. w.mu is held.
func (w *Watch) closely(now time.Time) {
	if w.record.looking(now) {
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

// question is one that a member hasn't answered yet: when it was asked, and this member's copies just before.
type question struct {
	at  time.Time
	own map[string]streamCopy
}

// asksCloser asks each member of which wants says so for its counts, to tell whether a copy is whole. ONE AT A TIME:
// what comes back is held against this member's copies as they were before it was asked, however slow the way is.
//
// THE ANSWERS COUNT FOR THAT ALONE. A lead, a reader and a refill go by the regular looks: each look finds some whole
// copies of a mailbox in use short, and gives the leads of its consumers away, so more of them would do that more often.
func (w *Watch) asksCloser(wants func(r *record, member peerID, now time.Time) bool) {
	now, servers := time.Now(), map[peerID]string{}
	w.mu.Lock()
	for member, said := range w.record.said {
		if q, asked := w.record.closerAsked[member]; (!asked || now.Sub(q.at) > closeGap) && !said.off && wants(w.record, member, now) {
			servers[member], w.record.closerAsked[member] = said.server, question{at: now}
		}
	}
	w.mu.Unlock()
	if len(servers) == 0 {
		return
	}
	own, err := w.ownCopies()
	w.mu.Lock()
	for member := range servers {
		w.record.closerAsked[member] = question{at: now, own: own}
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
// for whole.
func (w *Watch) answeredCloser(member peerID, own, theirs map[string]streamCopy, now time.Time) {
	r, looked := w.record, map[string]streamCopy{}
	before := r.closerAsked[member].own
	delete(r.closerAsked, member)
	for stream, c := range theirs {
		was := r.said[member].copies[stream]
		if c.group == "" || c.group != was.group {
			continue
		}
		c.writes, c.keepsFor, c.dropsOnAcks, c.replaces, c.copies, c.lowered = was.writes, was.keepsFor, was.dropsOnAcks, was.replaces, was.copies, was.lowered
		if other, mine := r.open(stream, member, now); other {
			looked[stream] = c
		} else if mine {
			r.itself(stream, own[stream], before[stream], c, now)
		}
	}
	regular := r.own
	r.own = own
	r.weigh(looked, before, now)
	r.own = regular
	w.closely(now)
}
