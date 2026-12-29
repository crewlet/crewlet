package shortcopy

import (
	"maps"
	"slices"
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

// readers is who reads each stream by a member's own word, and when it gave that.
type readers struct {
	at time.Time
	of map[string]string
}

// readersIn is the consumers of each stream that info names, with what each one reads, as one word a stream: two members
// that list the same ones give the same.
func readersIn(info *server.JSInfo) map[string]string {
	out := map[string]string{}
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			names := []string{}
			for _, c := range s.Consumer {
				if c == nil || c.Config == nil {
					continue
				}
				reads := append(slices.Clone(c.Config.FilterSubjects), c.Config.FilterSubject)
				slices.Sort(reads)
				names = append(names, c.Name+strings.Join(reads, " "))
			}
			slices.Sort(names)
			out[s.Name] = "read by " + strings.Join(names, "\n") // Never empty, which is a stream nobody told of.
		}
	}
	return out
}

// meets is whether c and other hold the same letters: both were counted behind the same entry of the same log, and are
// alike. WRITES AND DROPS ARE BOTH ENTRIES OF THAT LOG, so by then the two were told the same, and a letter that one of
// them lacks shows, wherever it was (the package doc). When each was counted doesn't matter.
//
// UNDER THE SAME READERS: what a removed one leaves behind each member drops by itself, not by the log.
func (c streamCopy) meets(other streamCopy) bool {
	return c.group == other.group && c.place != place{} && c.place == other.place && c.readers != "" && c.readers == other.readers &&
		c.msgs == other.msgs && c.first == other.first && c.last == other.last
}

// doubt is how little member's copy of stream may be trusted to be whole: not at all where it was found short, and less
// than any other where it came back from a crash and wasn't proven whole beside another one yet.
type doubt int

const (
	doubtNone doubt = iota
	doubtCrashed
	doubtShort
)

// doubtOf is the doubt about member's copy of stream.
func (r *record) doubtOf(stream string, member peerID) doubt {
	switch {
	case r.lacks(stream, member):
		return doubtShort
	case r.runs[member].crashed && !slices.ContainsFunc(slices.Collect(maps.Keys(r.proofs)), func(of versus) bool {
		return of.pair == pair{stream, member} && of.against != member && r.proofs[of].stands()
	}):
		return doubtCrashed
	}
	return doubtNone
}

// there is whether member's copy of stream can be looked at now.
func (r *record) there(stream string, member peerID, now time.Time) bool {
	if member == r.self {
		return r.own[stream].writes != writingStopped
	}
	said := r.said[member]
	return now.Sub(said.at) <= 2*lookEvery && !said.off && said.copies[stream].writes != writingStopped
}

// vouches is whether another copy may be called whole for being like of.against's. NEVER ITS OWN, AND NEVER ONE THAT WAS
// FOUND SHORT: two that lost as many letters are alike, whichever those were. So after a crash of some members one that
// didn't crash has to vouch. AFTER A POWER CUT there is none, and those that crashed may. BUT ONLY WHERE EVERY COPY OF THE
// GROUP IS THERE: one that is away isn't known to be in any doubt, and may be the only one that holds what two others lost.
func (r *record) vouches(of versus, now time.Time) bool {
	switch r.doubtOf(of.stream, of.against) {
	case doubtNone:
		return of.member != of.against
	case doubtCrashed:
		return of.member != of.against && !slices.ContainsFunc(r.groups[of.stream], func(m peerID) bool {
			return !r.there(of.stream, m, now) || r.doubtOf(of.stream, m) == doubtNone
		})
	}
	return false
}

// outlived ends what was found of a mailbox's copies once nothing of it is left: every copy of the group is there and begins
// past the last letter that there was at the last look that found one short, so none of that time is held anywhere. NOTHING
// ELSE ENDS IT WHERE EACH COPY SEEMED SHORT BESIDE ANOTHER, for then none may vouch, however alike they are. What a crash
// leaves open stays that ([record.doubtOf]), and a copy being filled is that one's to end.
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

// witness is whose copy of stream member's is held against: the fullest there is, but where member's is a mailbox's in
// doubt, another one that may vouch for it, if there is any.
func (r *record) witness(stream string, member peerID, now time.Time) peerID {
	fullest, _ := r.fullest(stream)
	if !r.mailbox(pair{stream, member}) || r.doubtOf(stream, member) == doubtNone {
		return fullest
	}
	for _, m := range append([]peerID{fullest}, slices.Sorted(slices.Values(r.groups[stream]))...) {
		if r.there(stream, m, now) && r.vouches(versus{pair{stream, member}, m}, now) {
			return m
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

// asksPlaces is the raft groups of the mailboxes for which member's answer is one of the two that a closer look now
// compares.
func (r *record) asksPlaces(member peerID, now time.Time) (groups []string) {
	for stream, members := range r.groups {
		if mine := r.own[stream]; !slices.Contains(members, member) || !mine.dropsOnAcks || mine.group == "" {
			continue
		} else if theirs, own := r.open(stream, member, now); theirs || own || r.lookedAgainst(stream, member) {
			groups = append(groups, mine.group)
		}
	}
	slices.Sort(groups)
	return groups
}

// lookedAgainst is whether a look goes on at a copy of stream that is held against member's.
func (r *record) lookedAgainst(stream string, member peerID) bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(r.closer)), func(of versus) bool { return of.stream == stream && of.against == member })
}

// reads fills in who reads each of member's copies, by its last word on that.
func (r *record) reads(member peerID, copies map[string]streamCopy) {
	for stream, c := range copies {
		c.readers = r.readers[member].of[stream]
		copies[stream] = c
	}
}

// ownLogs is what this member's server says of each of groups.
func (w *Watch) ownLogs(groups []string) map[string]raftLog {
	out := map[string]raftLog{}
	for _, group := range groups {
		said := w.ns.Raftz(&server.RaftzOptions{AccountFilter: server.DEFAULT_GLOBAL_ACCOUNT, GroupFilter: group})
		if said == nil {
			continue
		}
		if g, runs := (*said)[server.DEFAULT_GLOBAL_ACCOUNT][group]; runs {
			out[group] = raftLog{State: g.State, PTerm: g.PTerm, PIndex: g.PIndex, Committed: g.Committed, Applied: g.Applied}
		}
	}
	return out
}

// ownPlaced is [Watch.ownCopies] with the place of those in groups, and with who reads them, asked anew where anew says so.
func (w *Watch) ownPlaced(groups []string, anew bool) (map[string]streamCopy, error) {
	from := w.ownLogs(groups)
	own, err := w.ownCopiesBy(anew)
	if err != nil {
		return nil, err
	}
	places(own, from, w.ownLogs(groups))
	w.mu.Lock()
	defer w.mu.Unlock()
	w.record.reads(w.record.self, own)
	return own, nil
}

// places notes where each of copies stood, which were counted after their logs said from and before they said to.
func places(copies map[string]streamCopy, from, to map[string]raftLog) {
	for stream, c := range copies {
		c.place = between(from[c.group], to[c.group])
		copies[stream] = c
	}
}

// placed takes a member's word on where one of its logs stands, which it was asked for before its counts and after them.
// The last one makes the answer whole.
func (w *Watch) placed(m *nats.Msg) {
	from, group, log, ok := logIn(m, placeSaid)
	if !ok {
		return
	}
	member := idOf(from.Name)
	w.mu.Lock()
	q, asked := w.record.closerAsked[member]
	if !asked || w.record.said[member].server != from.ID {
		w.mu.Unlock()
		return
	}
	if q.theirs == nil {
		q.from[group] = log
	} else {
		q.to[group] = log
	}
	w.mu.Unlock()
	w.judgesCloser(member)
}
