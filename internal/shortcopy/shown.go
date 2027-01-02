package shortcopy

import (
	"maps"
	"slices"
	"time"
)

// shownFor is for how long an asking by which a copy lacks nothing counts. A stop asks every three to seven seconds
// ([asksWithin]), and under sixty letters a second one asking in sixteen can tell: a minute is enough to have all the others' at once, and a
// copy that loses letters without a start, a new leader or a refill is found by the looks that come once a minute.
const shownFor = lookEvery

// shown is when an asking by the log showed that one copy of a mailbox lacks nothing that another holds, which process ran its
// member then, and who led the mailbox in which term. waits is since when somebody waits for that in vain, zero where nobody does, and wanted
// when somebody last did.
type shown struct {
	at, waits, wanted time.Time
	server            string
	term              uint64
	leader            peerID
}

// shows takes c, the copy of names, as it was counted between before and after, which are of the one it is held against, and mine, this member's
// own as of now.
//
// A MEMBER STOPS ONLY ONCE EVERY OTHER COPY HAS SHOWN BY THE LOG THAT IT LACKS NOTHING OF ITS OWN, AND NOT JUST ONE. Whoever is short may lead
// next, and then the others drop what it steps over, the whole one too: so a letter that only this copy and one more held was gone from all but
// this one minutes later. Nor do the counts say it, which hide a loss behind a letter that the others don't hold, and show one where there is none.
// A SHORT COPY IS MADE ANEW only once the two that stay have shown it beside each other ([record.spare]).
//
// What may take letters from c ends it: its server's start, another leader or term, a refill and a loss that was found.
// One asking by which c lacks some of this member's is a doubt, as one by the counts is ([record.glimpses]), while a stop waits. Else nobody
// has to know before the next look finds it.
func (r *record) shows(of versus, c, before, after, mine streamCopy, now time.Time) {
	by := c.lacks(before, after)
	_, short := r.fullest(of.stream)
	switch same, told := c.sameBytes(before, after); {
	case !by.tells:
	case by.most == 0 && told && same:
		is := r.shown[of]
		r.shown[of] = shown{at: now, waits: is.waits, wanted: is.wanted, server: r.said[of.member].server, term: mine.term, leader: mine.ledBy}
	case by.least > 0:
		r.unshows(of.pair)
		if _, glimpsed := r.glimpsed[of.pair]; of.against == r.self && !glimpsed && !short && r.hurries(now) && !r.doubted(of) {
			r.glimpses(of.pair, lack{Missing: by.least, Messages: before.msgs, Last: before.last, Beside: r.self}, now)
		}
	}
}

// showsAll has c, member's answer to a closer look, show what it does beside this member's own copy, which was counted before and is mine now, and
// beside those of others that somebody waits for.
func (r *record) showsAll(p pair, c, before, mine streamCopy, now time.Time) {
	if !c.dropsOnAcks || mine.writes == writingStopped || before.term != mine.term || before.ledBy != mine.ledBy {
		return
	}
	r.shows(versus{p, r.self}, c, before, mine, mine, now)
	for of := range r.shown {
		switch p {
		case of.pair:
			if other, counted := r.counted[of.against][p.stream]; counted && of.against != r.self {
				r.shows(of, c, other.streamCopy, other.streamCopy, mine, now)
			}
		case pair{of.stream, of.against}:
			if its, counted := r.counted[of.member][p.stream]; counted && now.Sub(its.at) <= closeGap {
				r.shows(of, its.streamCopy, c, c, mine, its.at)
			}
		}
	}
}

// unshows ends what an asking showed of the copy p names. Whoever waits for it goes on waiting.
func (r *record) unshows(p pair) {
	for of, is := range r.shown {
		if of.pair == p {
			r.shown[of] = shown{waits: is.waits, wanted: is.wanted}
		}
	}
}

// wantsShown is whether what an asking showed of the copy of names holds at now beside mine, this member's own, and over whether somebody has waited
// in vain for that for hurriesFor. It is ASKED FOR WITHOUT A REST until then, for as long as somebody wants it ([record.waitsFor]).
func (r *record) wantsShown(of versus, mine streamCopy, now time.Time) (holds, over bool) {
	is := r.shown[of]
	gap := now.Sub(is.wanted) >= asksWithin
	is.wanted = now
	switch holds = !is.at.IsZero() && now.Sub(is.at) < shownFor && is.server == r.said[of.member].server && is.term == mine.term && is.leader == mine.ledBy; {
	case holds:
		is.waits = time.Time{}
	case is.waits.IsZero() || gap:
		is.waits = now
	}
	r.shown[of] = is
	return holds, !holds && now.Sub(is.waits) >= hurriesFor
}

// unshown is the copies of own's mailboxes that a stop asking now has to wait for, since nothing shows that they lack nothing, and over those
// that it waited for in vain for hurriesFor: THEY COUNT AS NOT COMPARED THEN, which is the limit that stays, or one server that doesn't say where
// its log stands would hold a stop up without an end. there is who is up. ONE OF THEM THAT GIVES NO ANSWER IS WAITED FOR TOO, and one that is
// gone isn't, for which there is the majority.
//
// NOT ONE BESIDE WHICH THIS MEMBER'S OWN COPY WAS FOUND SHORT: it holds more than this one, and the advice may be to restart this member. Nor one
// that is refused for what it is already: found short, or no longer written. But one that an asking alone found short goes on being waited for
// beside that ([record.glimpses]), or ten more minutes would follow those after which that is given up.
func (r *record) unshown(own map[string]streamCopy, there []peerID, now time.Time) (waits, over []pair) {
	for stream, mine := range own {
		if !mine.dropsOnAcks || mine.writes == writingStopped {
			continue
		}
		for _, member := range mine.members {
			p, said := pair{stream, member}, r.said[member]
			_, glimpsed := r.glimpsed[p]
			if member == r.self || !slices.Contains(there, member) || said.off || said.copies[stream].writes == writingStopped ||
				r.told(p) == copyLacking && !glimpsed || r.differs[p].stands() {
				continue
			}
			switch holds, late := r.wantsShown(versus{p, r.self}, mine, now); {
			case late:
				over = append(over, p)
			case !holds:
				waits = append(waits, p)
			}
		}
	}
	return waits, over
}

// outwaited is whether whoever stops has asked for hurriesFor by now what the copy p names lacks, and it never showed that it lacks nothing.
func (r *record) outwaited(p pair, now time.Time) bool {
	of := versus{p, r.self}
	return r.waitsFor(of, now) && now.Sub(r.shown[of].waits) >= hurriesFor
}

// waitsFor is whether somebody waits at now for what of shows.
func (r *record) waitsFor(of versus, now time.Time) bool {
	is := r.shown[of]
	return !is.waits.IsZero() && now.Sub(is.wanted) < asksWithin
}

// keepsFromRefill is whether this member's own copy is short, and isn't made anew until the one that of names has shown that it lacks nothing of the
// other's. SO IT IS IN DOUBT, and the closer looks find it short where it is: two that are have to be told apart.
func (r *record) keepsFromRefill(of versus) bool {
	if of.against == r.self || r.shown[of].waits.IsZero() {
		return false
	}
	_, short := r.fullest(of.stream)
	return short
}

// waitsOn is whether somebody waits at now for an answer of member's about its copy of stream.
func (r *record) waitsOn(stream string, member peerID, now time.Time) bool {
	for of := range r.shown {
		if of.stream == stream && (of.member == member || of.against == member) && r.waitsFor(of, now) {
			return true
		}
	}
	return false
}

// hurriesTo is the members that are asked without a rest at now, since somebody waits for what their copies show. ONE THAT SHOWED NOTHING IN
// hurriesFor is asked with the regular looks from then on ([record.proving]), for as long as somebody wants it.
func (r *record) hurriesTo(now time.Time) (members []peerID) {
	for of := range maps.Keys(r.shown) {
		if r.waitsFor(of, now) && now.Sub(r.shown[of].waits) < hurriesFor {
			members = append(members, of.member, of.against)
		}
	}
	return members
}
