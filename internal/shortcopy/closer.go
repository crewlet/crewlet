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
	// after. Measured with three members at 87 to 474 letters a second, by spans of ten seconds that overlap: of
	// 1,520 over whole copies 1 fell below a tenth, and of 591 over copies that lacked 3, 6 or 16 letters 588 did.
	// SO BOTH MISTAKES STAY POSSIBLE. A second is too short: at 474 a second whole copies showed none for up to 3.
	closeFor   = 10 * time.Second
	closeEvery = 250 * time.Millisecond
	wholeIn    = 10

	// closeGap is after how long without an answer such a look is given up.
	closeGap = 4 * closeEvery
)

// closeLook is a look that goes on for closeFor: how many askings showed the copy whole, and how many short.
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
// gone on for long enough.
func (r *record) looksCloser(of versus, v verdict, now time.Time) (all verdict, over bool) {
	l, goesOn := r.closer[of]
	if !goesOn || now.Sub(l.latest) > closeGap {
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
	switch {
	case l.whole+l.short == 0:
		all.open = true
	case l.whole*wholeIn < l.whole+l.short:
		all.missing, all.settles = l.missing, true
	}
	return all, true
}

// looking is whether such a look goes on at now.
func (r *record) looking(now time.Time) bool {
	maps.DeleteFunc(r.closer, func(_ versus, l closeLook) bool { return now.Sub(l.latest) > closeGap })
	return len(r.closer) > 0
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

// keepsLooking asks every member for its counts every closeEvery while a look goes on. THEY COUNT FOR THAT ALONE:
// a lead, a reader and a refill go by the regular looks, whose measures were taken with one in five seconds.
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
		own, err := w.ownCopies()
		if err != nil {
			continue
		}
		w.mu.Lock()
		goesOn := w.record.looking(time.Now())
		w.record.asCloser = own
		w.mu.Unlock()
		if goesOn {
			w.unasked(askCounts(w.system, everyServer, w.answers+closerSaid))
			w.mu.Lock()
			w.closely(time.Now()) // One whose answers get lost is asked for again.
			w.mu.Unlock()
		}
	}
}

// answeredCloser takes one other member's answer to that, of the streams whose copies here or there are looked at.
// WHETHER THAT MEMBER STILL WRITES ITS COPY is what it said at the last regular look: its word is asked for there,
// and is good for one answer. A copy that stopped since gets nothing new, and no look takes that for whole.
func (w *Watch) answeredCloser(member peerID, own, theirs map[string]streamCopy, now time.Time) {
	r, looked := w.record, map[string]streamCopy{}
	for of := range r.closer {
		c, was := theirs[of.stream], r.said[member].copies[of.stream]
		if c.group != "" && c.group == was.group && (of.member == member || of.against == member) {
			c.writes = was.writes
			looked[of.stream] = c
		}
	}
	regular := r.own
	r.own = own
	r.weigh(looked, r.asCloser, now)
	r.own = regular
	w.closely(now)
}
