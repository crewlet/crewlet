package shortcopy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

const (
	// lacksFor is how long another member's copy is found to hold fewer messages, look
	// after look, before that counts. Five times as long as two whole copies ever
	// differed in a row (relookEvery): a moment's difference would refuse a stop for nothing.
	lacksFor = time.Second

	// lacksEvery is the time between two looks at the others.
	lacksEvery = 50 * time.Millisecond

	// lacksWithin ends the looks at a copy that is found short, then neither short nor
	// whole, as where messages are written and dropped at once: none begins after it.
	lacksWithin = 3 * lacksFor
)

// Others is what whoever wants to stop this member has to know of the other members' copies
// of the streams it writes, each member by its name, or by its peer id where nobody knows that.
type Others struct {
	// Lacking is the members whose copies hold fewer messages than this one's, by stream,
	// and Stopped those that no longer write theirs: only their servers' start ends that. ONE FOUND LACKING
	// STAYS THAT until it was filled or proven whole ([record.proves]), however long that takes.
	Lacking, Stopped map[string][]string
	// Likely is the streams of Lacking that drop what is acknowledged. Two whole copies of one differ now and
	// then, so what is said of it is likely, and never sure ([closeFor]).
	Likely []string
	// Elsewhere is the streams of Lacking that yet another member writes and holds as whole as this
	// one does, by what it answered just now: what the lacking copies lack doesn't go with this member. A mailbox's
	// has to be proven ([record.countsWhole]).
	Elsewhere []string
	// Unproven is the members, by stream of Lacking, whose copies would be that but were found alike at one look alone, where
	// Elsewhere doesn't have the stream: they are once they were found so again, half a minute later.
	Unproven map[string][]string
	// Uncompared is the members, by stream, that hold a copy of one this one writes and of which it
	// couldn't be told whether that lacks messages: they gave no answer, or none that decides it, or none within ten minutes of asking
	// that still holds.
	Uncompared map[string][]string
	// Unshown is the members, by stream, whose copies of a mailbox haven't shown within the last minute that they lack nothing of this
	// member's, by the stream's log: NOBODY KNOWS YET, and it isn't to stop before they do ([record.shows]). Once
	// they were asked for ten minutes they are in Uncompared instead.
	Unshown map[string][]string
	// Filling is the members, by stream, whose copies came into its group and weren't found whole since: they are being filled, or may
	// be, for ten minutes of asking after that ([record.arrives]). Who gave no answer, and one that is in Lacking, aren't.
	Filling map[string][]string
	// Settling is those of Uncompared whose servers started a moment ago after a stop that wasn't clean,
	// so that nobody can tell yet whether their copies stay whole ([record.proves]). It passes with the proof,
	// or within [settledFor] of the start.
	Settling []Settling
	// CopyFirst is those in Stopped that may be the only ones to hold a stream whole, so their
	// stores are to be copied before they start.
	CopyFirst []string
	// Last is this member's own copies that it no longer writes and that may be the last whole ones.
	Last []Last
	// Unlisted is the members that no longer write their list of streams, whatever streams
	// they hold.
	Unlisted []string
	// Fuller is the members whose copies hold messages that this one's lack, while a list of
	// streams that stopped keeps this one's from being refilled ([record.spare]). NONE OF THEM CAN
	// BE SPARED BEFORE THIS ONE STARTS AGAIN, which alone fills its copies then.
	Fuller []string
	// Heard is the process that runs each member that answered, by its peer id ([RunBy]), and
	// Untold those of them that didn't say whether they still write a copy. Who isn't heard in
	// time has said nothing.
	Heard  map[string]string
	Untold []string
	// Aside is those of Heard, by peer id, whose servers have switched their streams off, until
	// they are started again. They show no copy, and refuse nobody's requests any more.
	Aside []string
}

// Settling is a member in [Others.Settling]. Up is how long its server has been up, and zero where that
// is longer than settledFor, or the member doesn't say. Until is when it is one no more at the latest, by this
// member's clock. Starts is how many such starts this member has seen in a row ([inARow]).
type Settling struct {
	Member string
	Up     time.Duration
	Until  time.Time
	Starts int
}

// SettlesWithin is how long a member stays in [Others.Settling] at most after its start.
func SettlesWithin() time.Duration { return settledFor }

// OthersLack is what the other members' copies lack of this one's, for whoever wants to stop
// it (package doc). It asks now and knows within four seconds. A nil watch has no others to
// compare with, and one whose own server has switched its streams off no copies: it tells only who
// answered, who stepped aside, who no longer writes the list, and [Others.Last] of all it held.
func (w *Watch) OthersLack(ctx context.Context) (Others, error) {
	if w == nil {
		return Others{}, nil
	}
	var own map[string]streamCopy
	var asked time.Time
	var waits, over []pair
	w.mu.Lock()
	w.record.forgetsGlimpsed(time.Now())
	c := comparison{found: map[pair]difference{}, seen: w.record.seenLacking(), whole: map[pair]bool{}}
	w.mu.Unlock()
	for began := time.Now(); ; {
		voters := w.voters()
		asked = w.hear(ctx, voters...)
		var unread error
		own, unread = w.ownCopies()
		if ctx.Err() != nil {
			return Others{}, fmt.Errorf("shortcopy: compare the other members' copies with this one's: %w", ctx.Err())
		}
		switch {
		case errors.Is(unread, errSwitchedOff):
			w.mu.Lock()
			defer w.mu.Unlock()
			out := w.record.answered(asked)
			out.Last = w.record.lastOnes(w.record.own, true, time.Now())
			return out, nil
		case unread != nil:
			return Others{}, unread
		}
		now := time.Now()
		w.mu.Lock()
		w.record.lookAtOthers(&c, own, asked, now)
		waits, over = w.record.unshown(own, w.record.up(voters, asked), now)
		w.closely(now)
		w.mu.Unlock()
		undecided := slices.ContainsFunc(slices.Collect(maps.Values(c.found)), func(d difference) bool { return !d.lasts() })
		next := lacksEvery
		if !undecided {
			next = closeEvery
		}
		if !undecided && len(waits) == 0 || now.Add(next).Sub(began) > lacksWithin {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(next):
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	r, now := w.record, time.Now()
	lacks := slices.Clone(c.lacking)
	for p, d := range c.found {
		if !d.lasts() && !c.seen[p] || r.pastDoubt(p, now) {
			continue
		}
		if lacks = append(lacks, p); r.mailbox(p) && r.told(p) != copyLacking {
			r.glimpses(p, lack{Missing: d.missing, Messages: own[p.stream].msgs, Last: own[p.stream].last, Beside: r.self}, now)
		}
	}
	out := r.answered(asked)
	out.Lacking, out.Stopped = r.names.byStream(lacks), r.names.byStream(c.still)
	uncompared := r.uncompared(c, lacks, own, asked)
	coming, late := r.comingIn(c, lacks, own, asked, now)
	for _, p := range append(over, late...) {
		if !slices.Contains(uncompared, p) && !slices.Contains(lacks, p) {
			uncompared = append(uncompared, p)
		}
	}
	out.Unshown = r.names.byStream(slices.DeleteFunc(waits, func(p pair) bool { return slices.Contains(lacks, p) }))
	out.Uncompared, out.Untold = r.names.byStream(uncompared), r.names.list(membersOf(c.unsure))
	out.Filling = r.names.byStream(coming)
	for _, member := range membersOf(uncompared) {
		said := r.said[member]
		proven := !slices.ContainsFunc(uncompared, func(p pair) bool { return p.member == member && r.doubted(versus{p, r.self}) })
		if said.at.Before(asked) || said.off || proven || !r.settling(member, now) {
			continue
		}
		is := Settling{Member: cmp.Or(r.names[member], string(member)), Until: said.came.Add(settledFor), Starts: said.starts}
		if up := now.Sub(r.runs[member].began); up < settledFor {
			is.Up = up
		}
		out.Settling = append(out.Settling, is)
	}
	slices.SortFunc(out.Settling, func(a, b Settling) int { return strings.Compare(a.Member, b.Member) })
	for _, p := range lacks {
		if !slices.Contains(out.Elsewhere, p.stream) && slices.ContainsFunc(own[p.stream].members, func(m peerID) bool { return r.hasIt(c, pair{p.stream, m}) }) {
			out.Elsewhere = append(out.Elsewhere, p.stream)
		}
	}
	slices.Sort(out.Elsewhere)
	var unproven []pair
	for p, whole := range c.whole {
		if whole && len(out.Lacking[p.stream]) > 0 && !slices.Contains(out.Elsewhere, p.stream) {
			unproven = append(unproven, p)
		}
	}
	out.Unproven = r.names.byStream(unproven)
	for stream := range out.Lacking {
		if own[stream].dropsOnAcks {
			out.Likely = append(out.Likely, stream)
		}
	}
	slices.Sort(out.Likely)
	if len(r.refusing(now)) > 0 {
		out.Fuller = r.names.list(r.fuller())
	}
	out.CopyFirst = r.names.list(membersOf(slices.DeleteFunc(slices.Clone(c.still), func(p pair) bool { return !r.alone(p.stream, p.member, now) })))
	out.Last = r.lastOnes(own, false, now)
	return out, nil
}

// answered is who gave an answer since asked, and what those said of themselves.
func (r *record) answered(asked time.Time) Others {
	out := Others{Unlisted: r.names.list(r.unlisted()), Heard: map[string]string{}}
	for member, said := range r.said {
		if !said.at.Before(asked) {
			out.Heard[string(member)] = r.runs[member].process
			if said.off {
				out.Aside = append(out.Aside, string(member))
			}
		}
	}
	slices.Sort(out.Aside)
	return out
}

// up is voters and whoever else answered since asked.
func (r *record) up(voters []peerID, asked time.Time) []peerID {
	up := slices.Clone(voters)
	for member, said := range r.said {
		if !said.at.Before(asked) && !slices.Contains(up, member) {
			up = append(up, member)
		}
	}
	return up
}

// voters is the members the cluster's metadata group counts and has lately heard from. One
// may hold no copy of any stream held here, and has its process to say all the same.
func (w *Watch) voters() []peerID {
	info, err := w.ns.Jsz(&server.JSzOptions{})
	if err != nil || info.Meta == nil {
		return nil
	}
	var out []peerID
	for _, p := range info.Meta.Replicas {
		if p != nil && !p.Offline {
			out = append(out, peerID(p.Peer))
		}
	}
	return out
}

// byStream is the members of pairs, by stream.
func (n names) byStream(pairs []pair) map[string][]string {
	members := map[string][]peerID{}
	for _, p := range pairs {
		members[p.stream] = append(members[p.stream], p.member)
	}
	out := map[string][]string{}
	for stream, of := range members {
		out[stream] = n.list(of)
	}
	return out
}

// lasts is whether looks lacksFor apart found it, which is enough to wait for a copy. To
// report one takes longer ([difference.stands]).
func (d difference) lasts() bool { return d.stands() || d.last.Sub(d.since) >= lacksFor }

// fuller is the members whose copy of any stream was found to hold messages that this one's lacks,
// for as long as a member that wants to stop looks for that ([difference.lasts]), and is written.
func (r *record) fuller() (members []peerID) {
	for p, d := range r.differs {
		if (d.lasts() || !d.known.IsZero()) && r.said[p.member].copies[p.stream].writes != writingStopped && !slices.Contains(members, p.member) {
			members = append(members, p.member)
		}
	}
	return members
}

// seenLacking is the copies that lacked messages of this member's at the last look that could
// tell ([fullness]). Not where this one is short itself: they were held against a fuller one.
func (r *record) seenLacking() map[pair]bool {
	out := map[pair]bool{}
	for stream, copies := range r.full {
		if _, short := r.fullest(stream); short {
			continue
		}
		for member := range copies {
			if p := (pair{stream, member}); r.told(p) == copyLacking {
				out[p] = true
			}
		}
	}
	return out
}

// comparison is what one asking of [Watch.OthersLack] finds, look after look.
type comparison struct {
	// found is what the others' copies lack of this member's, seen the ones that were seen lacking
	// before ([record.seenLacking]) and don't show that they made up for it, and whole the ones that
	// lacked nothing at the last look here that could tell, and count as whole by it ([record.proves]).
	found       map[pair]difference
	seen, whole map[pair]bool
	// unsure and still are the last look's copies of which nobody told whether they are written, and
	// those that stand still, and lacking the ones in doubt that the closer looks found short ([record.inDoubt]).
	unsure, still, lacking []pair
}

// hasIt is whether the copy p names holds what another lacks, by c. A MAILBOX'S THAT WAS FOUND ALIKE AT ONE LOOK MAY BE AS SHORT, for
// the short one may have made it or cut it down, and while mail comes two that differ look alike now and then. This member's
// copy would be cut down to them once it is back. And none is known to while nobody knows yet whether who leads now is whole.
func (r *record) hasIt(c comparison, p pair) bool {
	return c.whole[p] && (!r.mailbox(p) || r.countsWhole(p) && !r.leadOpen(p.stream))
}

// membersOf is whose copies pairs are, each once.
func membersOf(pairs []pair) (members []peerID) {
	for _, p := range pairs {
		if !slices.Contains(members, p.member) {
			members = append(members, p.member)
		}
	}
	return members
}

// uncompared is [Others.Uncompared] of c, by what was said since asked. A copy of a stream that is
// always written may be told at no look: then the last one of the regular looks that could stands.
func (r *record) uncompared(c comparison, lacks []pair, own map[string]streamCopy, asked time.Time) (of []pair) {
	for stream, mine := range own {
		if mine.writes == writingStopped {
			continue // What it holds more, the others may have dropped.
		}
		for _, member := range mine.members {
			said, p := r.said[member], pair{stream, member}
			told := c.whole[p] || slices.Contains(lacks, p) || slices.Contains(c.still, p) || r.told(p) == copyWhole
			if member != r.self && (said.at.Before(asked) || said.off || slices.Contains(c.unsure, p) || !told) {
				of = append(of, p)
			}
		}
	}
	return of
}

// comingIn is [Others.Filling] of c, and over those that count as not compared instead ([record.fills]): of a mailbox
// [record.unshown] says so. Not of a stream whose copy here is short or no longer written: what fills that one is its own stop.
func (r *record) comingIn(c comparison, lacks []pair, own map[string]streamCopy, asked, now time.Time) (of, over []pair) {
	for stream, mine := range own {
		if _, short := r.fullest(stream); short || mine.writes == writingStopped {
			continue
		}
		for _, member := range r.arriving(stream, mine.members) {
			said, p := r.said[member], pair{stream, member}
			if said.at.Before(asked) || said.off || slices.Contains(lacks, p) || slices.Contains(c.still, p) {
				continue
			}
			switch _, late := r.fills(p, now); {
			case !late:
				of = append(of, p)
			case !mine.dropsOnAcks:
				over = append(over, p)
			}
		}
	}
	return of, over
}

// glimpse is when somebody's asking found a copy short, whether that was given up undecided, and whether it was the log that showed it.
type glimpse struct {
	at           time.Time
	over, logged bool
}

// glimpses notes that somebody's asking at now found the copy p names to lack what lacks says: two answers a second apart, by their counts, or a
// single one by the log while a stop waits ([record.shows]). THAT RAISES A DOUBT, AND THE LOG DECIDES IT. It refuses a stop at once, and holds until
// a closer look could tell ([record.looksCloser]): a loss by the log makes a find of it, and one asking by which nothing is missing ends it. Under
// sixty letters a second one count in five is fewer at a whole copy, so a find made of them alone refused stops for minutes. ONE ASKING IS ENOUGH
// only for a copy in no other doubt, and what that one met stays: after a start, a refill or beside a new leader the two meetings are due as ever
// ([record.onlyGlimpsed]).
//
// THE LIMIT THAT STAYS: a copy that lost a letter without a start, and holds another that no other copy does, has as
// many as it should. One with a different first letter is told from that ([streamCopy.lacks]).
func (r *record) glimpses(p pair, lacks lack, now time.Time) {
	if r.mayBeCut(p) || r.arrived[p] || r.runs[p.member].unproven(p.stream) {
		r.disproves(p)
	}
	r.weighed(p, copyLacking, lacks)
	r.glimpsed[p] = glimpse{at: now}
	of := versus{p, r.self}
	if is := r.shown[of]; now.Sub(is.wanted) < asksWithin && now.Sub(is.asked) >= hurriesFor && !is.doubted.After(is.asked) {
		is.doubted = now
		r.shown[of] = is
	}
}

// onlyGlimpsed is whether nothing but somebody's asking speaks against the copy p names.
func (r *record) onlyGlimpsed(p pair) bool {
	is, glimpsed := r.glimpsed[p]
	return glimpsed && !is.over && !r.mayBeCut(p) && !r.arrived[p] && !r.runs[p.member].unproven(p.stream)
}

// forgetsGlimpsed gives up what an asking found longer than hurriesFor before now and no look could decide since. THE COPY COUNTS AS NOT
// COMPARED THEN, and holds up no stop: nobody may wait without an end for a server that doesn't say where its log stands. That it was
// given up is kept for as long again, or the next asking would begin anew. AN ASKING THAT SAW NOTHING MISSING IN BETWEEN DOES THAT, so what
// counts as well is how long the stop has asked for that copy ([record.outwaited]).
func (r *record) forgetsGlimpsed(now time.Time) {
	for p, is := range r.glimpsed {
		switch {
		case now.Sub(is.at) >= 2*hurriesFor:
			delete(r.glimpsed, p)
		case !is.over && (now.Sub(is.at) >= hurriesFor || r.outwaited(p, is, now)):
			r.weighed(p, copyUnseen, lack{})
			r.glimpsed[p] = glimpse{at: is.at, over: true, logged: is.logged}
		}
	}
}

// lookAtOthers compares what the others said since asked with this member's copies, read after that, for
// c. One that said nothing changes nothing. Of a stream that this member no longer writes it finds only
// who else doesn't: what its own copy holds more, the others may have dropped, and only a stop mends it.
//
// A COPY HERE THAT DOESN'T GO AS FAR AS THEIRS PROVES NOTHING: what it holds more can be
// what the stream has dropped since. Nor does a member that shows no copy of the stream, or
// has its streams off. Then WHAT WAS SEEN BEFORE STANDS, until a look finds the copy whole or
// it has made up for what it lacked ([record.madeUp]), as it does for the alarm: of a stream
// that is always written no look may be able to tell. OF A MAILBOX'S COPY IN DOUBT ONLY THE CLOSER LOOKS DO
// ([record.inDoubt]), and one here that finds it short for as long as it takes holds this member for the moment.
func (r *record) lookAtOthers(c *comparison, own map[string]streamCopy, asked, now time.Time) {
	c.unsure, c.still, c.lacking = nil, nil, nil
	r.stopWaits(now)
	for stream, mine := range own {
		r.comes(stream, mine) // One may have come since the last look.
		if mine.writes == writingStopped {
			maps.DeleteFunc(c.found, func(p pair, _ difference) bool { return p.stream == stream })
			for _, member := range mine.members {
				if said := r.said[member]; member != r.self && !said.at.Before(asked) && said.copies[stream].writes == writingStopped {
					c.still = append(c.still, pair{stream, member})
				}
			}
			continue
		}
		_, short := r.fullest(stream)
		for _, member := range mine.members {
			said, p := r.said[member], pair{stream, member}
			d, doubt := c.found[p], r.inDoubt(versus{p, r.self}, said.copies[stream])
			v := beside(said.copies[stream], mine, said.asked[stream])
			if member != r.self && !said.at.Before(asked) {
				r.hasCome(p, said.copies[stream], said.asked[stream], v)
			}
			switch {
			case member == r.self:
			case said.at.Before(asked):
				delete(c.whole, p)
			case said.copies[stream].writes == writingStopped:
				c.still = append(c.still, p)
				delete(c.found, p)
				delete(c.whole, p)
			case v.unsure && v.missing == 0:
				c.unsure = append(c.unsure, p)
				delete(c.whole, p)
				c.found[p] = d // Not decided yet, so it is asked again.
			case doubt && r.told(p) != copyUnseen:
				delete(c.found, p)
				if c.whole[p] = r.told(p) == copyWhole; !c.whole[p] && !short {
					c.lacking = append(c.lacking, p)
				}
			case !v.compared || v.open || mine.last < said.copies[stream].last:
				if !v.compared {
					delete(c.whole, p)
				}
				if v.missing > 0 && !doubt {
					r.proves(p, r.self, v, now)
				}
				if c.seen[p] && r.full[stream][member] != copyLacking {
					delete(c.seen, p) // The very answer that decides nothing here showed that it has them now.
				}
				switch {
				case c.seen[p]:
					c.found[p] = d
				case d.since.IsZero():
					delete(c.found, p)
				}
			case doubt && v.missing == 0:
				delete(c.found, p)
			case v.missing == 0:
				delete(c.found, p)
				if c.whole[p] = r.proves(p, r.self, v, now); !c.whole[p] {
					continue // What was seen before stands here too.
				}
				if c.seen[p] {
					r.weighed(p, copyWhole, lack{})
				}
				delete(c.seen, p)
			default:
				if !doubt {
					r.proves(p, r.self, v, now)
				}
				if c.seen[p] {
					r.weighed(p, fullnessOf(v, copyLacking), lackOf(v, said.copies[stream], mine))
				}
				if d.since.IsZero() {
					d.since = now
				}
				delete(c.whole, p)
				d.last, d.missing = now, v.missing
				c.found[p] = d
			}
		}
	}
}
