package shortcopy

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

const (
	// closeFor is how long a look at a mailbox's copy in doubt goes on ([record.inDoubt]), closeEvery how often it
	// asks meanwhile, and levelIn how many askings that could tell there may be to each that showed nothing missing, or
	// the copy is short.
	//
	// ONE ASKING SHOWS NO LOSS WHERE MAIL IS READ ALL THE TIME: one member drops a letter before the other does, or
	// after. Measured with three members, by looks of ten seconds: 2 of 292 at whole copies were below a quarter, and 1 of
	// 421 at copies that lacked 4 letters above it. A second is too short: at 474 letters whole ones showed none for up to 3.
	// SO THE SHARE ONLY EVER CALLS A COPY SHORT, and this member's own. Whole it is by one asking, where the two copies met ([streamCopy.meets]).
	closeFor   = 10 * time.Second
	closeEvery = 250 * time.Millisecond
	levelIn    = 4

	// closeGap is after how long without an answer such a look is given up, and the question put again: twelve times
	// what a member waits between two of them, and thirty times the longest round trip measured with, 100 ms.
	closeGap = 3 * time.Second

	// dropsWithin is how far apart two askings behind one entry of the log have to show a loss for it to be one ([record.loses]), since a
	// member may be at the next drop meanwhile. Half a look, so that one is enough where no mail comes, and more than the longest synced
	// write seen on a machine with thirty times as much to do as it has cores, 3.4 s.
	dropsWithin = closeFor / 2
)

// closeLook is such a look: how many askings there were, and showed nothing missing, the copy short, and it with more.
type closeLook struct {
	began, latest time.Time
	asked, level  int
	short, more   int
	missing       uint64
}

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
func (c streamCopy) lacks(before, after streamCopy) span {
	held := before.msgs + c.last - before.last
	if c.group != before.group || before.most == 0 || c.least < before.most || c.last < before.last ||
		c.readers == "" || c.readers != before.readers || c.ends == 0 || c.ends != before.ends || c.msgs == held && c.first != before.first {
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

// trails is how much c, this member's own copy, lacks of what other held just after, and after is c counted again after that. What other
// holds beyond all that c had and all that was written since is lacking here, AT LEAST, and with all that c dropped until after, AT MOST.
// Where other and after stood behind one entry, whatever after has fewer is. LACKING IS LOST, BUT FOR LETTERS READ LONG AGO that other
// may still hold: a member that came back from a crash drops them some seconds later. What c's age limit may have taken doesn't count.
func (c streamCopy) trails(other, after streamCopy) span {
	if c.group != other.group || c.most == 0 || other.least < c.most || other.last < c.last ||
		c.readers == "" || c.readers != other.readers || c.ends == 0 || c.ends != other.ends {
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

// fewer is a loss that an asking showed of a copy, when that one was first seen, and whether it showed again.
type fewer struct {
	span
	since time.Time
	again bool
}

// loses takes what an asking said of a copy of a mailbox. ONE DECIDES NOTHING: a loss is one that the next asking that
// can tell shows too, behind another entry of the log, or behind the same one dropsWithin later. IT MAY HAVE SHRUNK, by one letter for
// each entry between the two at most: what is lost here is read and dropped at the others. It is kept from look to look, since few can
// tell while mail comes, until the log ends in another term or the copy is seen to hold as many as the other did, or more. THAT DOESN'T
// PROVE IT WHOLE, since letters read long ago may stand in for lost ones. But those only get fewer, so where one asking showed a loss
// they hide it later only once it has shrunk to as many, and then none shows it until they are fewer than that, and two do after that.
func (r *record) loses(of versus, by span, now time.Time) {
	was, seen := r.fewer[of]
	switch {
	case by.more, by.tells && by.most == 0:
		delete(r.fewer, of)
	case !by.tells || by.least == 0:
	case !seen || by.ends != was.ends || by.least > was.most || was.least > by.most+by.at-min(by.at, was.at):
		r.fewer[of] = fewer{span: by, since: now}
	case by.at != was.at || now.Sub(was.since) >= dropsWithin:
		r.fewer[of] = fewer{span: by, since: was.since, again: true}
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
// [record.rests] none begins. ANOTHER MEMBER'S IS CALLED SHORT BY THE LOG ALONE ([streamCopy.lacks]), which never tells that one is
// whole: it may hold as many as it should by letters read long ago, in place of those it lost.
func (r *record) looksCloser(of versus, v verdict, now time.Time) (all verdict, over bool) {
	l, goesOn := r.closer[of]
	if !goesOn || now.Sub(l.latest) > closeGap {
		if r.rests(of, now) {
			return verdict{}, false
		}
		l = closeLook{began: now}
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
		return verdict{compared: true, readers: v.readers}, true
	case v.level:
		l.level++
	case v.missing > 0:
		l.short, l.missing = l.short+1, max(l.missing, v.missing)
	}
	r.loses(of, v.by, now)
	if now.Sub(l.began) < closeFor {
		r.closer[of] = l
		return verdict{}, false
	}
	delete(r.closer, of)
	r.rest[of] = now.Add(r.restsFor(of, now))
	if was := r.fewer[of]; was.again && of.member != r.self {
		return verdict{compared: true, missing: was.least, settles: true}, true
	}
	if of.member == r.self && l.level*levelIn < l.level+l.short {
		return verdict{compared: true, missing: l.missing, settles: true}, true
	}
	return verdict{compared: true, open: true, more: 2*l.more > l.asked}, true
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
		return of.member == member || of.against == member
	})
}

// open is what a look now may tell of stream beside member, which holds a copy too: whether that one stays whole
// (theirs), and whether this member's does (mine).
func (r *record) open(stream string, member peerID, now time.Time) (theirs, mine bool) {
	looks := func(of versus, unproven bool) bool {
		_, goesOn := r.closer[of]
		return goesOn || unproven && !r.rests(of, now)
	}
	p, own := pair{stream, member}, versus{pair{stream, r.self}, member}
	theirs = looks(versus{p, r.witness(stream, member, now)}, r.settling(member, now) && r.told(p) != copyWhole || r.mailbox(p) && r.told(p) == copyLacking)
	return theirs, looks(own, (r.settling(r.self, now) || r.mendsBeside(own)) && !r.proofs[own.pair][own.against].stands())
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
// started after a crash: what a clean stop leaves goes by those ([record.proven]). And of a mailbox where it was short, and
// may not be any more. ELSE IT ONLY GOES ON UNTIL THE TWO ARE LEVEL, where a look found them to differ ([record.parts]). That is so after
// a crash too, of a mailbox once it is proven whole and of any other stream at once: such looks tell nothing of those.
func (r *record) itself(stream string, mine, before, other streamCopy, now time.Time) {
	of := versus{pair{stream, r.self}, other.member}
	if r.runs[r.self].crashed || r.mendsBeside(of) {
		v, doubt := compare(mine, before, other), r.inDoubt(of, mine)
		if v.compared && doubt {
			var over bool
			if v, over = r.looksCloser(of, v, now); !over {
				return
			}
		}
		if r.proves(of.pair, of.against, v, now); doubt {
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
	// groups is the raft groups whose logs it was asked about before its counts and once more after them, and readers
	// whether it was asked who reads its streams.
	groups  []string
	readers bool
	// from, theirs and to are what it said so far, in this order: a server answers as it was asked.
	from, to map[string]raftLog
	theirs   map[string]streamCopy
}

// asksCloser asks each member of which wants says so for its counts, to tell whether a copy is whole. ONE AT A TIME:
// what comes back is held against this member's copies as they were before it was asked, however slow the way is. WHO READS
// A STREAM is asked once a look, for a server lists every consumer it has.
//
// THE ANSWERS COUNT FOR THAT, and where one shows that this member's own copy lacks messages its consumers go, and the
// stream's lead unless it is a mailbox ([record.lacksCloser]). A refill goes by the regular looks.
func (w *Watch) asksCloser(wants func(r *record, member peerID, now time.Time) bool) {
	now, servers, questions, groups, anew := time.Now(), map[peerID]string{}, map[peerID]question{}, []string{}, false
	w.mu.Lock()
	r := w.record
	for member, said := range r.said {
		if q, asked := r.closerAsked[member]; (!asked || now.Sub(q.at) > closeGap) && !said.off && wants(r, member, now) {
			is := question{at: now, groups: r.asksPlaces(member, now), from: map[string]raftLog{}, to: map[string]raftLog{}}
			is.readers = len(is.groups) > 0 && r.asksReaders(member, now)
			servers[member], questions[member], r.closerAsked[member] = said.server, is, is
			groups, anew = append(groups, is.groups...), anew || is.readers
		}
	}
	w.mu.Unlock()
	if len(servers) == 0 {
		return
	}
	slices.Sort(groups)
	own, err := w.ownPlaced(slices.Compact(groups), anew)
	w.mu.Lock()
	for member, is := range questions {
		is.own = own
		r.closerAsked[member] = is
	}
	w.mu.Unlock()
	if err != nil {
		return // It is asked again as after an answer that got lost.
	}
	for member, id := range servers {
		w.unasked(askPlaced(w.system, id, w.answers, questions[member]))
	}
}

// asksReaders is whether it is time to ask again who reads the streams, here and at member: once a look.
func (r *record) asksReaders(member peerID, now time.Time) bool {
	return now.Sub(r.readers[member].at) >= closeFor || now.Sub(r.readers[r.self].at) >= closeFor
}

// said is whether the answer is all there: the counts, and where each log stood after them.
func (q question) said() bool { return q.theirs != nil && len(q.to) == len(q.groups) }

// askPlaced asks whom for its counts, and before and after them where the logs of q's groups stand. IN THIS ORDER, as
// [askWrites] and [askCounts] are.
func askPlaced(system *nats.Conn, whom, inbox string, q question) error {
	places := func() error {
		for _, group := range q.groups {
			if err := askLog(system, whom, inbox, placeSaid, group); err != nil {
				return err
			}
		}
		return nil
	}
	if err := places(); err != nil {
		return err
	}
	counts := askedCloser
	counts.Consumer, counts.Config = q.readers, q.readers
	if err := askServer(system, countsAsked, whom, inbox+closerSaid, counts); err != nil {
		return err
	}
	return places()
}

// counted takes the counts among a member's answers.
func (w *Watch) counted(resp server.ServerAPIJszResponse) {
	member := idOf(resp.Server.Name)
	theirs, told := copiesIn(resp.Data, resp.Server.Name)
	w.mu.Lock()
	r := w.record
	maps.Copy(r.names, told)
	r.stores[member] = storeOf(resp.Data)
	q, asked := r.closerAsked[member]
	if !asked || resp.Data.Disabled || r.said[member].server != resp.Server.ID {
		w.mu.Unlock()
		return
	}
	if q.readers {
		r.readers[member] = readers{time.Now(), readersIn(resp.Data)}
	}
	q.theirs = theirs
	r.closerAsked[member] = q
	w.mu.Unlock()
	w.judgesCloser(member)
}

// judgesCloser has [Watch.answeredCloser] judge what member said, once that is all there.
func (w *Watch) judgesCloser(member peerID) {
	w.mu.Lock()
	q, asked := w.record.closerAsked[member]
	complete := asked && q.said()
	w.mu.Unlock()
	if !complete {
		return
	}
	own, err := w.ownPlaced(q.groups, false)
	if err != nil {
		return
	}
	w.mu.Lock()
	now, short, hand, name := time.Now(), []string{}, []handOver{}, w.record.names.of(member)
	if is, still := w.record.closerAsked[member]; still && is.at.Equal(q.at) {
		places(q.theirs, q.from, q.to)
		w.record.reads(member, q.theirs)
		short, hand = w.answeredCloser(member, own, q.theirs, now)
	}
	w.mu.Unlock()
	w.remember()
	if len(short) > 0 {
		stops, _ := w.stopped()
		_, unlisted := stoppedOf(stops)
		for _, h := range hand {
			w.handOver(h, unlisted)
		}
		w.handOverConsumers(short, nil, name, unlisted, now)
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
				r.counted[member] = map[string]streamCopy{}
			}
			r.counted[member][stream] = c
		}
		if was, is := before[stream], own[stream]; was.level(c) || is.level(c) {
			r.levels(pair{stream, member}, was.alike(c) || is.alike(c), c.place, now)
		}
		if is, held := own[stream]; held {
			if leads, lacks := r.lacksCloser(pair{stream, member}, is, before[stream], c, now); lacks {
				short, hand = append(short, stream), append(hand, leads...)
			}
		}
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
	return short, hand
}
