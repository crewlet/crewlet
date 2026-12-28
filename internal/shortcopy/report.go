package shortcopy

import (
	"cmp"
	"slices"
	"time"
)

// unclearFor is how long a copy goes without a comparison that tells before that is said ([Watch.Uncompared]). FIVE TIMES as long as a
// member that just crashed is waited for (settledFor): a mailbox read fifty times a second is told within a minute (measured with
// 20 ms between the members), and what can't be told after ten seldom passes by itself.
const unclearFor = 5 * settledFor

// SetAside is the old blocks of a copy that this member took anew.
type SetAside struct {
	Stream, Dir string
	// Goes is the earliest they are removed ([keepFor]).
	Goes time.Time
}

// Uncompared is this member's own copy of a stream where nobody could tell for [unclearFor] after a crash whether it is whole.
type Uncompared struct {
	Stream string
	// Beside is whose copy it was to be held against, and Why what kept them from it.
	Beside, Why string
	Since       time.Time
}

// SetAside is what this member keeps of its old copies, by directory. A nil watch keeps none.
func (w *Watch) SetAside() []SetAside {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.record.aside)
}

// keeps notes what is set aside, by one look at the directory: unread where it couldn't read all of it, and what was known of the
// rest stands then.
func (r *record) keeps(kept map[string][]*aside, unread bool, now time.Time) {
	var out []SetAside
	for stream, all := range kept {
		for _, a := range all {
			if !a.used {
				out = append(out, SetAside{Stream: stream, Dir: a.dir, Goes: a.goes(now)})
			}
		}
	}
	if unread {
		for _, was := range r.aside {
			if !slices.ContainsFunc(out, func(s SetAside) bool { return s.Dir == was.Dir }) {
				out = append(out, was)
			}
		}
	}
	slices.SortFunc(out, func(a, b SetAside) int { return cmp.Compare(a.Dir, b.Dir) })
	r.aside = out
}

// Uncompared is the copies that couldn't be compared for so long, by stream. A nil watch has none.
func (w *Watch) Uncompared() []Uncompared {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.record.uncomparedSince(time.Now())
}

// uncomparedSince is what [Watch.Uncompared] says at now. ONLY AFTER A CRASH is a copy held against each other one until it is proven
// ([record.doubts]). One known to be short is none of them, which the alarm says, nor one that is no longer written, which
// stream_writes_stopped does.
func (r *record) uncomparedSince(now time.Time) (out []Uncompared) {
	mine := r.runs[r.self]
	if !mine.crashed || now.Sub(mine.began) < unclearFor {
		return nil
	}
	for stream, members := range r.groups {
		if _, short := r.fullest(stream); short || r.own[stream].writes == writingStopped {
			continue
		}
		for _, member := range members {
			if member != r.self && !r.proofs[versus{pair{stream, r.self}, member}].stands() {
				out = append(out, Uncompared{Stream: stream, Beside: r.names.of(member), Since: mine.began, Why: r.whyUnclear(stream, member, now)})
			}
		}
	}
	slices.SortFunc(out, func(a, b Uncompared) int {
		return cmp.Or(cmp.Compare(a.Stream, b.Stream), cmp.Compare(a.Beside, b.Beside))
	})
	return out
}

// whyUnclear is what keeps this member's copy of stream from being held against member's.
func (r *record) whyUnclear(stream string, member peerID, now time.Time) string {
	switch said := r.said[member]; {
	case r.away(member, now) && now.Sub(said.at) > 2*lookEvery:
		return r.names.member(member) + " is stopped or can't be reached"
	case said.off:
		return r.names.member(member) + "'s broker switched its streams off"
	case said.copies[stream].writes == writingStopped:
		return r.names.member(member) + "'s broker no longer writes its copy"
	case r.own[stream].dropsOnAcks:
		return "mail is read there too fast for the looks to tell, or a disk or the network between the nodes is slow"
	}
	return "no look could tell yet"
}
