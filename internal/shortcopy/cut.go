package shortcopy

import (
	"maps"
	"slices"
	"time"
)

// cut is a copy that may have been cut down since its member's server started anew ([record.doubts]), one that no look had
// judged until then among them.
type cut struct {
	// held is what it held as that member was last heard before, of no group where nobody saw that, or where it didn't count as
	// whole then: to hold as much again says nothing of that one. told is whether no wait tells more: it was looked at since, caught
	// up, and showed fewer, or never was whole to begin with.
	held streamCopy
	told bool
	// once is that it was found whole at one look alone, as any copy is first, and so was whichever may have cut it down since.
	// It vouches for none until it met one twice, for a short leader may have made it. A STOP GOES BY THE ONE LOOK
	// ([record.seemsWhole]) while no copy is known to be short. Else what is stopped may come back cut down ([record.hasIt]).
	once bool
}

// puts has the copy p names in doubt, which held as much when it was last heard before that. What it met until then is void.
func (r *record) puts(p pair, held streamCopy) {
	r.marks(p, cut{held: held})
	r.disproves(p)
}

// marks notes is of the copy p names, unless that is known to be short or a worse doubt stands. ONE THAT NO LOOK JUDGED YET IS MARKED TOO, as
// any may be under mail: else it would vouch for the short one that cut it down, being like that.
func (r *record) marks(p pair, is cut) {
	told := r.told(p)
	if was, doubt := r.cut[p]; doubt && !was.once || told == copyLacking || told == copyStopped {
		return
	}
	if told != copyWhole {
		is = cut{told: true}
	}
	if r.full[p.stream] == nil {
		r.full[p.stream] = map[peerID]fullness{}
	}
	r.cut[p] = is
}

// startedAnew forgets what was seen of member's copies before its server started, after a crash or a clean stop:
// they come back whole or short, and are looked at from the beginning.
func (r *record) startedAnew(member peerID) {
	maps.DeleteFunc(r.proofs, func(p pair, by map[peerID]proof) bool {
		passes(by, member)
		return p.member == member
	})
	delete(r.counted, member)
	delete(r.closerAsked, member) // Whoever was asked answers no more.
	maps.DeleteFunc(r.closer, func(of versus, _ closeLook) bool { return of.member == member || of.against == member })
	maps.DeleteFunc(r.rest, func(of versus, _ time.Time) bool { return of.member == member || of.against == member })
	maps.DeleteFunc(r.fewer, func(of versus, _ fewer) bool { return of.member == member || of.against == member })
	maps.DeleteFunc(r.aging, func(of versus, _ aging) bool { return of.member == member || of.against == member })
	maps.DeleteFunc(r.shorter, func(p pair, _ difference) bool { return p.member == member }) // It takes on what it missed.
	r.doubts(member, r.runs[member].unproven)
}

// doubts takes member's copies, unless they are known to be short, for ones that may have been cut down while it wasn't heard: by a crash,
// or by the leader it came back to. WHOLE IS A WORD ON ONE COPY, AND A CLEAN START CAN CUT THAT DOWN TOO: what was written without it the member
// takes on from whoever leads by then, and with that the gaps of a short leader's. So for [record.lastWhole] it counts as
// whole again by a look since. NOT WHERE EVERY OTHER COPY COUNTS AS WHOLE: then there is none to be cut down to. That they do
// is by an earlier look as well, and where one of those was wrong, so is this.
//
// It may have come back short itself. So whatever started after it was last heard may have been cut down to that.
func (r *record) doubts(member peerID, unproven func(stream string) bool) {
	said, heard := r.said[member]
	for stream, members := range r.sharedWith(member) {
		p, crashed := pair{stream, member}, unproven(stream)
		clean := heard && !crashed
		if clean && r.noneShort(stream, member, r.clear) {
			continue
		}
		seem := clean && r.noneShort(stream, member, r.seemsWhole)
		l := r.led[stream]
		if l != nil {
			l.startsInDoubt(member, crashed, seem)
		}
		if told := r.told(p); told == copyLacking || told == copyStopped || told != copyWhole && !heard {
			continue
		}
		r.marks(p, cut{held: said.copies[stream], once: seem})
		if crashed && r.told(p) == copyWhole {
			r.full[stream][member] = copyUnseen
		}
		for _, other := range members {
			if o := (pair{stream, other}); heard && !seem && other != member && r.said[other].came.After(said.at) {
				if l != nil {
					l.startsInDoubt(other, false, false)
				}
				r.puts(o, r.said[other].before[stream])
			}
		}
	}
}

// sharedWith is who has a copy of each stream that member has one of, as far as this member knows.
func (r *record) sharedWith(member peerID) map[string][]peerID {
	out := map[string][]peerID{}
	for stream, copies := range r.full {
		out[stream] = slices.Collect(maps.Keys(copies))
	}
	for stream, members := range r.groups {
		out[stream] = append(out[stream], members...)
	}
	maps.DeleteFunc(out, func(_ string, members []peerID) bool { return !slices.Contains(members, member) })
	return out
}

// countsWhole is whether the copy p names was found whole, and no start since may have cut it down.
func (r *record) countsWhole(p pair) bool {
	_, doubt := r.cut[p]
	return !doubt && r.told(p) == copyWhole
}

// seemsWhole is whether the copy p names was found whole at one look at least, and nothing since may have cut it down.
func (r *record) seemsWhole(p pair) bool {
	is, doubt := r.cut[p]
	return (!doubt || is.once) && r.told(p) == copyWhole
}

// noneShort is whether every copy of stream is whole, as that word goes, that may lead it, but's aside. This member's own can't once it
// stands still.
func (r *record) noneShort(stream string, but peerID, whole func(pair) bool) bool {
	_, short := r.fullest(stream)
	if _, stands := r.still[stream]; short && !stands {
		return false
	}
	members := slices.Concat(r.groups[stream], r.said[but].copies[stream].members)
	return len(members) > 0 && !slices.ContainsFunc(members, func(m peerID) bool {
		return m != r.self && m != but && !whole(pair{stream, m})
	})
}

// standsStill notes since when each of own is written no more, all of them where off is that the server has switched its
// streams off.
func (r *record) standsStill(own map[string]streamCopy, off bool, now time.Time) {
	maps.DeleteFunc(r.still, func(stream string, _ time.Time) bool {
		mine, held := own[stream]
		return !held || !off && mine.writes == writingOn
	})
	for stream, mine := range own {
		if _, stands := r.still[stream]; !stands && (off || mine.writes == writingStopped) {
			r.still[stream] = now
		}
	}
}

// remains looks at the copies among theirs that may have been cut down, where this member's own stands still and is compared
// with none. ONE THAT HOLDS AS MANY AS IT DID BEFORE, and all that was written since, lost nothing: no start gives back what
// a copy had dropped, so nothing makes up for a loss. One of a log or a bucket that ends where another does that is known to
// lack messages, and holds no more, lacks them too. OF ANY OTHER IT CAN'T BE TOLD, for what is gone may have been read,
// written over, or have expired.
func (r *record) remains(theirs map[string]streamCopy, now time.Time) {
	for stream, c := range theirs {
		p := pair{stream, c.member}
		is, doubt := r.cut[p]
		if _, stands := r.still[stream]; !stands || !doubt || is.once || c.writes != writingOn || !r.caughtUp(stream, c) {
			continue
		}
		v := verdict{compared: true, open: c.group != is.held.group || !c.holdsAll(is.held)}
		if r.proves(p, r.self, v, now) {
			r.weighed(p, copyWhole, lack{})
			delete(r.cut, p)
		} else if lacks, short := r.asShort(stream, c); short {
			r.weighed(p, copyLacking, lacks)
			delete(r.cut, p)
		} else {
			is.told = is.told || v.open
			r.cut[p] = is
		}
	}
}

// caughtUp is whether c goes as far as this member's own copy does, and as every other was last heard to. UNTIL THEN IT SHOWS
// WHAT ITS MEMBER HAD ON ITS DISK, and what it still takes on can cut it down.
func (r *record) caughtUp(stream string, c streamCopy) bool {
	if own := r.own[stream]; own.group != c.group || c.last < own.last {
		return false
	}
	for member, said := range r.said {
		if other := said.copies[stream]; member != c.member && other.group == c.group && c.last < other.last {
			return false
		}
	}
	return true
}

// asShort is what c lacks where it ends as another copy does that is known to lack messages, and holds no more than that.
// Each one that the other dropped since that was seen may be one it lacked ([lack.left]).
func (r *record) asShort(stream string, c streamCopy) (lack, bool) {
	for member, said := range r.said {
		other, p := said.copies[stream], pair{stream, member}
		if member == c.member || c.dropsOnAcks || other.group != c.group || other.last != c.last || c.msgs > other.msgs || r.told(p) != copyLacking {
			continue
		}
		was := r.lacked[p]
		was.Messages -= min(was.Messages, was.Missing) // What it held itself.
		if left := was.left(other); left > 0 {
			return lack{Missing: left + other.msgs - c.msgs, Messages: other.msgs + left, Last: c.last}, true
		}
	}
	return lack{}, false
}

// startTells is whether a start of the member p names, which is down, can show that its copy holds as much as this member's,
// and doesn't cut it down before that. WHAT WAS WRITTEN WITHOUT IT, IT TAKES ON from a leader that may be short. That is
// nothing where it was still heard once this copy stood still, for of the group's members then no majority is left without
// it, as in any group of three. Measured there: 0 of 40 writes were taken while it was down.
func (r *record) startTells(p pair, members int) bool {
	doubt, is := r.cut[p]
	if r.noneShort(p.stream, p.member, r.seemsWhole) {
		return is && !doubt.told || r.seemsWhole(p)
	}
	since, stands := r.still[p.stream]
	return r.seemsWhole(p) && stands && r.said[p.member].at.After(since) && 2*(members-2) <= members
}
