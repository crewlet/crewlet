package shortcopy

import (
	"cmp"
	"maps"
	"path/filepath"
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
	// Goes is the earliest they are removed ([keepFor]). Zero where nobody does but a person ([OldBlocks]).
	Goes time.Time
}

// OldBlocks is [Watch.SetAside] of a node that runs alone, by its files: all that is set aside but what whole copies held.
//
// WITHOUT A DATE. No look there finds a stream's copies whole, and where the fleet was lost during a refill the new copy holds less
// than the old blocks do. So they stay, one that was never finished or can't be read too, until a person removes them.
func OldBlocks(storeDir string) []SetAside {
	dirs, _ := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*"))
	untold, _ := untoldIn(storeDir)
	var out []SetAside
	for _, dir := range dirs {
		if !slices.ContainsFunc(untold, func(a *aside) bool { return a.dir == dir }) {
			out = append(out, SetAside{Stream: filepath.Base(filepath.Dir(dir)), Dir: dir})
		}
	}
	return out
}

// Uncompared is this member's own copy of a stream where nobody could tell for [unclearFor] whether it is whole.
type Uncompared struct {
	Stream string
	// Beside is whose copy it was to be held against, and Why what kept them from it.
	Beside, Why string
	// Since is the first look that couldn't tell, since when none could.
	Since time.Time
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

// untolds notes at a look of which of this member's copies nobody can tell, and keeps since when. WHERE ITS SERVER CRASHED a
// copy is held against each other one until it is proven ([record.doubts]).
//
// EACH COUNTS FROM ITS OWN FIRST LOOK, never from the crash: long after that, a stream just made, a copy just refilled and one beside a
// new member have no proof either, for about a minute, and nothing is wrong with them. IT STARTS OVER ONLY for a proof, another member, a
// stream made anew or gone ([record.forget]) and a copy the alarm calls short, whose end is another copy or a whole one. Not for a passing
// difference, another leader or a new name of the group, nor where the server names itself alone, its raft node not started yet.
//
// SO IS A COPY THAT THIS MEMBER HAS NO NOTE OF ([record.startsMet]), until each other one was held against it: nobody else knows that it is
// new here.
func (r *record) untolds(now time.Time) {
	reported := r.lacking()
	tells := func(of versus, mine streamCopy) bool {
		fresh := !r.runs[r.self].crashed && !r.wasWhole(of.stream, mine)
		switch {
		case r.proofs[of.pair][of.against].stands():
			return true
		case mine.dropsOnAcks:
			return r.doubtOf(of.stream, r.self) == doubtNone && (!fresh || r.met[of.stream]) // Another one vouched for it.
		}
		return fresh && r.judged[pair{of.stream, of.against}]
	}
	maps.DeleteFunc(r.untold, func(of versus, _ time.Time) bool {
		_, short := reported[of.stream]
		mine := r.own[of.stream]
		return short || !mine.unnamed() && !slices.Contains(mine.members, of.against) || tells(of, mine)
	})
	for stream, mine := range r.own {
		if _, short := reported[stream]; short || !r.runs[r.self].crashed && r.wasWhole(stream, mine) {
			continue
		}
		for _, member := range mine.members {
			of := versus{pair{stream, r.self}, member}
			if _, seen := r.untold[of]; !seen && member != r.self && !tells(of, mine) {
				r.untold[of] = now
			}
		}
	}
}

// uncomparedSince is what [Watch.Uncompared] says at now, but of no copy that a closer look has proven whole since the last look, and of
// none that is no longer written, which stream_writes_stopped tells of.
func (r *record) uncomparedSince(now time.Time) (out []Uncompared) {
	for of, since := range r.untold {
		if now.Sub(since) >= unclearFor && !r.proofs[of.pair][of.against].stands() && r.own[of.stream].writes != writingStopped {
			out = append(out, Uncompared{Stream: of.stream, Beside: r.names.of(of.against), Since: since, Why: r.whyUnclear(of.stream, of.against, now)})
		}
	}
	slices.SortFunc(out, func(a, b Uncompared) int {
		return cmp.Or(cmp.Compare(a.Stream, b.Stream), cmp.Compare(a.Beside, b.Beside))
	})
	return out
}

// whyUnclear is what keeps this member's copy of stream from being held against member's, or from being proven by it.
func (r *record) whyUnclear(stream string, member peerID, now time.Time) string {
	why := r.whyGone(stream, member, now)
	switch {
	case why != "":
		return why
	case !r.own[stream].dropsOnAcks:
		return "no look could tell yet"
	case r.doubtOf(stream, member) == doubtShort:
		return r.names.member(member) + "'s copy was found short itself"
	case r.doubtOf(stream, member) == doubtCrashed:
		for _, m := range slices.Sorted(slices.Values(r.groups[stream])) {
			if why = r.whyGone(stream, m, now); why != "" && m != r.self {
				return why + ", and may hold what the copies that are there have lost"
			}
		}
		for _, m := range slices.Sorted(slices.Values(r.groups[stream])) {
			if m != r.self && r.lacks(stream, m) {
				return r.names.member(m) + "'s copy was found short, and none is proven before that one is refilled"
			}
		}
	}
	return "it is not proven whole yet, which clears by itself once the mail lets up, or a disk or the network between the nodes is slow"
}

// whyGone is why member's copy of stream can't be looked at ([record.there]), or nothing where it can.
func (r *record) whyGone(stream string, member peerID, now time.Time) string {
	switch said := r.said[member]; {
	case r.away(member, now) && now.Sub(said.at) > 2*lookEvery:
		return r.names.member(member) + " is stopped or can't be reached"
	case said.off:
		return r.names.member(member) + "'s broker switched its streams off"
	case said.copies[stream].writes == writingStopped:
		return r.names.member(member) + "'s broker no longer writes its copy"
	}
	return ""
}
