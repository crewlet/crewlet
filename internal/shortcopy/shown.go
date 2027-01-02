package shortcopy

import (
	"maps"
	"slices"
	"time"
)

// shownFor is for how long an asking by which a copy lacks nothing counts. A stop asks every three to seven seconds
// ([asksWithin]), and under sixty letters a second one asking in sixteen could tell in one run of three servers, and one in a hundred in
// another: a minute is mostly enough to have all the others' at once, and where it isn't the ten minutes end it ([record.wantsShown]). A
// copy that loses letters without a start, a new leader or a refill is found by the looks that come once a minute.
const shownFor = lookEvery

// shown is when an asking by the log showed that one copy of a mailbox lacks nothing that another holds, which process ran its
// member then, and who led the mailbox in which term. wanted is when somebody last asked for that, missed whether it didn't hold then, and asked
// since when somebody has asked without a break, whether or not it showed meanwhile. doubted is when the first doubt came after ten minutes of that.
type shown struct {
	at, wanted, asked, doubted time.Time
	missed                     bool
	server                     string
	term                       uint64
	leader                     peerID
}

// shows takes c, the copy of names, as it was counted between before and after, which are of the one it is held against, and mine, this member's
// own as of now.
//
// A MEMBER STOPS ONLY ONCE EVERY OTHER COPY HAS SHOWN BY THE LOG THAT IT LACKS NOTHING OF ITS OWN, AND NOT JUST ONE. Whoever is short may lead
// next, and then the others drop what it steps over, the whole one too: so a letter that only this copy and one more held was gone from all but
// this one minutes later. Nor do the counts say it, which hide a loss behind a letter that the others don't hold, and show one where there is none.
// A SHORT COPY IS MADE ANEW only once the two that stay have shown it beside each other ([record.spare]).
//
// What may take letters from c ends it: its server's start, another leader or term, and a loss that was found. A refill does only where
// a look sees the member out of the group: the counts of whoever asks see that the new copy doesn't go as far yet.
// One asking by which c lacks some of this member's is a doubt, as one by the counts is ([record.glimpses]), while a stop asks, HOWEVER LONG IT
// HAS. Else nobody has to know before the next look finds it.
func (r *record) shows(of versus, c, before, after, mine streamCopy, now time.Time) {
	by := c.lacks(before, after)
	_, short := r.fullest(of.stream)
	switch same, told := c.sameBytes(before, after); {
	case !by.tells:
	case by.most == 0 && told && same:
		is := r.shown[of]
		r.shown[of] = shown{at: now, missed: is.missed, wanted: is.wanted, asked: is.asked, doubted: is.doubted, server: r.said[of.member].server, term: mine.term, leader: mine.ledBy}
		if of.against == r.self && !before.unfilled { // It goes as far, or nothing would tell.
			r.hasArrived(of.pair)
		}
	case by.least > 0:
		r.unshows(of.pair)
		is, glimpsed := r.glimpsed[of.pair]
		news := !glimpsed && !r.doubted(of) || glimpsed && !is.logged // Also of one in doubt by the counts, whose minute may be over in a second.
		if of.against == r.self && news && !short && (r.hurries(now) || now.Sub(r.shown[of].wanted) < asksWithin) {
			r.glimpses(of.pair, lack{Missing: by.least, Messages: before.msgs, Last: before.last, Beside: r.self}, now)
			r.glimpsed[of.pair] = glimpse{at: now, logged: true}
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

// unshows ends what an asking showed of the copy p names. Whoever waits for it goes on waiting, and no longer for a doubt ([record.unshown]).
func (r *record) unshows(p pair) {
	for of, is := range r.shown {
		if of.pair == p {
			r.shown[of] = shown{missed: is.missed, wanted: is.wanted, asked: is.asked, doubted: is.doubted}
		}
	}
}

// wantsShown is whether what an asking showed of the copy of names holds at now beside mine, this member's own, and over whether it doesn't and
// somebody has asked for it for hurriesFor. It is ASKED FOR WITHOUT A REST while it doesn't, for as long as somebody wants it ([record.waitsFor]).
//
// WHAT IT SHOWED GETS OLD, AND THE TEN MINUTES GO ON. Counted from there, a stop that needs several copies waited far longer: while few askings
// can tell, one of them ran out as another showed it, and none was ever asked for in vain for as long. They begin anew where what it showed ended
// for a reason, its server's start or another leader or term, ONCE EACH TIME, and where the copy was short or came new ([record.unshown]). And
// for a refill where it shows it, which waits for that however long it takes, and is to be asked for without a rest then.
func (r *record) wantsShown(of versus, mine streamCopy, now time.Time) (holds, over bool) {
	is := r.shown[of]
	gap := now.Sub(is.wanted) >= asksWithin
	same := is.server == r.said[of.member].server && is.term == mine.term && is.leader == mine.ledBy
	if !same {
		if !is.at.IsZero() {
			is.asked = now
		}
		is.at = time.Time{}
	}
	if is.asked.IsZero() || gap {
		is.asked = now
	}
	is.wanted = now
	holds = !is.at.IsZero() && now.Sub(is.at) < shownFor
	if is.missed = !holds; holds && of.against != r.self {
		is.asked = now // A refill, which nothing lets go without it.
	}
	r.shown[of] = is
	return holds, !holds && is.late(now)
}

// late is whether it was asked for hurriesFor by now. NOT WHERE WHAT IT SHOWED GOT OLD JUST NOW, for the length of a look: in quiet mail one more asking
// finds what the copy lost since, and the stop would go without it.
func (is shown) late(now time.Time) bool {
	return now.Sub(is.asked) >= hurriesFor && now.Sub(is.at) >= shownFor+closeFor
}

// asksAnew has the ten minutes of whoever asks for what of shows begin with the next asking.
func (r *record) asksAnew(of versus) {
	if is, noted := r.shown[of]; noted {
		is.asked = time.Time{}
		r.shown[of] = is
	}
}

// unshown is the copies of own's mailboxes that a stop asking now has to wait for, since nothing shows that they lack nothing, and over those
// that it has asked for hurriesFor: THEY COUNT AS NOT COMPARED THEN, which is the limit that stays, or one server that doesn't say where
// its log stands would hold a stop up without an end. there is who is up. ONE OF THEM THAT GIVES NO ANSWER IS WAITED FOR TOO, and one that is
// gone isn't, for which there is the majority.
//
// NOT ONE BESIDE WHICH THIS MEMBER'S OWN COPY WAS FOUND SHORT: it holds more than this one, and the advice may be to restart this member. Nor one
// that is refused for what it is already: found short, or no longer written. But one that an asking alone found short goes on being waited for
// beside that ([record.glimpses]), or ten more minutes would follow those after which that is given up.
//
// ONE THAT WAS FOUND SHORT, or is still being filled, gets ten minutes of its own after that: a stop that waited for it may have asked all along.
func (r *record) unshown(own map[string]streamCopy, there []peerID, now time.Time) (waits, over []pair) {
	for stream, mine := range own {
		if !mine.dropsOnAcks || mine.writes == writingStopped {
			continue
		}
		for _, member := range mine.members {
			p, said := pair{stream, member}, r.said[member]
			_, glimpsed := r.glimpsed[p]
			if member == r.self || !slices.Contains(there, member) || said.off || said.copies[stream].writes == writingStopped {
				continue
			}
			of, short := versus{p, r.self}, r.told(p) == copyLacking && !glimpsed || r.differs[p].stands()
			if fills, _ := r.fills(p, now); short || fills {
				r.asksAnew(of)
			}
			if short {
				continue
			}
			switch holds, late := r.wantsShown(of, mine, now); {
			case late:
				over = append(over, p)
			case !holds:
				waits = append(waits, p)
			}
		}
	}
	return waits, over
}

// outwaited is whether whoever stops has asked for hurriesFor by now what the copy p names lacks, which is in the doubt is. NOT WITHIN THE FIRST
// MINUTE OF THAT: a stop may have waited as long for something else, and a true doubt would end as it came. The looks decide most by then.
// BUT ONCE FOR EACH COPY, as long as the stop goes on asking: the counts of a whole one are fewer now and then, and an asking that saw nothing
// missing in between had the minute begin again and again. What the log showed has its own always.
func (r *record) outwaited(p pair, is glimpse, now time.Time) bool {
	of := versus{p, r.self}
	return r.waitsFor(of, now) && now.Sub(r.shown[of].asked) >= hurriesFor && (now.Sub(is.at) >= shownFor || !is.logged && r.pastDoubt(p, now))
}

// pastDoubt is whether the counts raise no more doubt about the copy p names at now: one was given up, or has had its minute after the ten of whoever
// asks. A loss that the log shows still counts.
func (r *record) pastDoubt(p pair, now time.Time) bool {
	is := r.shown[versus{p, r.self}]
	return r.glimpsed[p].over || is.doubted.After(is.asked) && now.Sub(is.doubted) >= shownFor
}

// waitsFor is whether somebody waits at now for what of shows.
func (r *record) waitsFor(of versus, now time.Time) bool {
	is := r.shown[of]
	return is.missed && now.Sub(is.wanted) < asksWithin
}

// hurriesAbout is whether it is asked for without a rest then: FOR AS LONG AS THE TEN MINUTES OF THAT COPY RUN ([record.wantsShown]), however long the
// stop has waited for something else, or one that took longer to be filled would be asked about once a minute in its own. Not while it is
// filled, which shows nothing, but for the first ten minutes of a stop. AND WHILE IT IS IN DOUBT BY THE LOG, also after them: the next asking that can
// tell makes a find of that, or ends it, and the doubt has a minute.
func (r *record) hurriesAbout(of versus, now time.Time) bool {
	doubt := r.glimpsed[of.pair]
	return r.waitsFor(of, now) && (!r.shown[of].late(now) || doubt.logged && !doubt.over) && (of.against != r.self || !r.arrivals[of.pair].filling || r.hurries(now))
}

// keepsFromRefill is whether this member's own copy is short, and isn't made anew until the one that of names has shown that it lacks nothing of the
// other's. SO IT IS IN DOUBT, and the closer looks find it short where it is: two that are have to be told apart.
func (r *record) keepsFromRefill(of versus) bool {
	if of.against == r.self || !r.shown[of].missed {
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

// hurriesTo is the members that are asked without a rest at now, since somebody waits for what their copies show. ONE THAT WAS ASKED FOR
// FOR TEN MINUTES is asked with the regular looks from then on ([record.proving]), for as long as somebody wants it.
func (r *record) hurriesTo(now time.Time) (members []peerID) {
	for of := range maps.Keys(r.shown) {
		if r.hurriesAbout(of, now) {
			members = append(members, of.member, of.against)
		}
	}
	return members
}
