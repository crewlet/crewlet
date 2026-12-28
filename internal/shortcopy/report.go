package shortcopy

import (
	"cmp"
	"slices"
	"time"
)

// unclearFor is how long a copy goes without a comparison that tells before that is said ([Watch.Uncompared]). FIVE TIMES as long as a
// member that just crashed is waited for (settledFor): two looks and their rests take under two minutes, and what
// can't be told after ten seldom passes by itself.
const unclearFor = 5 * settledFor

// SetAside is the old blocks of a copy that this member took anew.
type SetAside struct {
	Stream, Dir string
	// Goes is the earliest they are removed ([keepFor]).
	Goes time.Time
}

// Uncompared is a copy that nobody could tell of for [unclearFor] whether it is whole: this member's own since a crash or since it
// seemed short, or another one that its refill waits for.
type Uncompared struct {
	Stream string
	// Member is whose copy it is, and Beside whose it was to be held against.
	Member, Beside string
	Since          time.Time
	// Why is what kept them from it.
	Why string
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

// uncomparedSince is what [Watch.Uncompared] says at now. ONE KNOWN TO BE SHORT IS NONE OF THEM: the alarm says that.
func (r *record) uncomparedSince(now time.Time) (out []Uncompared) {
	add := func(of versus, since time.Time) {
		if !since.IsZero() && now.Sub(since) >= unclearFor {
			out = append(out, Uncompared{Stream: of.stream, Member: r.names.of(of.member), Beside: r.names.of(of.against), Since: since, Why: r.whyUnclear(of, now)})
		}
	}
	for stream, members := range r.groups {
		if r.own[stream].writes == writingStopped {
			continue // Which stream_writes_stopped says.
		}
		for _, member := range members {
			own := versus{pair{stream, r.self}, member}
			if member == r.self {
				continue
			}
			if !r.shortHere(stream) {
				add(own, r.unclearSince(own))
			}
			for _, other := range members {
				if of := (versus{pair{stream, member}, other}); r.proofFor(of) && !r.rows[of].stands() {
					add(of, r.unclearSince(of))
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Uncompared) int {
		return cmp.Or(cmp.Compare(a.Stream, b.Stream), cmp.Compare(a.Member, b.Member), cmp.Compare(a.Beside, b.Beside))
	})
	return out
}

// unclearSince is since when nobody can tell of the copy of names, and zero where somebody can. For another's that is since this
// member's own was first found short: until then nobody asked.
func (r *record) unclearSince(of versus) time.Time {
	if of.member != r.self {
		for _, leader := range []peerID{of.against, of.member} {
			if l := r.rows[versus{pair{of.stream, r.self}, leader}]; l.times > 0 {
				return l.since
			}
		}
		return time.Time{}
	}
	p := pair{of.stream, of.against}
	d := r.differs[p]
	since, short := d.told()
	switch mailbox := r.mailbox(of.pair); {
	case r.surely(p) || short && !mailbox:
		return time.Time{}
	case r.runs[r.self].crashed && !r.proofs[of].stands():
		return r.runs[r.self].began
	case short && mailbox:
		return since
	}
	return time.Time{}
}

// whyUnclear is what keeps of from being told.
func (r *record) whyUnclear(of versus, now time.Time) string {
	for _, member := range []peerID{of.against, of.member} {
		if member == r.self {
			continue
		}
		switch said := r.said[member]; {
		case r.away(member, now) && now.Sub(said.at) > 2*lookEvery:
			return r.names.member(member) + " is stopped or can't be reached"
		case said.off:
			return r.names.member(member) + "'s broker switched its streams off"
		case said.copies[of.stream].writes == writingStopped:
			return r.names.member(member) + "'s broker no longer writes its copy"
		}
	}
	if r.mailbox(of.pair) {
		return "mail is read there too fast for the looks to tell, or a disk or the network between the nodes is slow"
	}
	return "no look could tell yet"
}

// unclear goes on after what a refill waits for with why no look could tell, once that has taken so long.
func (r *record) unclear(of versus, now time.Time) string {
	if since := r.unclearSince(of); since.IsZero() || now.Sub(since) < unclearFor {
		return ""
	}
	return ", which no look could tell since " + r.unclearSince(of).UTC().Format(time.RFC3339) + ": " + r.whyUnclear(of, now)
}
