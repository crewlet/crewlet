package shortcopy

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/words"
)

// peerID is what a stream's group counts a member by. EVERY MEMBER IS KNOWN BY IT HERE, and by
// its name only in what a person, a log line or the server is told. A server that started while
// a member was down lists that one without its name (internal/raftpeer): held by name, it would
// pass for one the group let go, or count as two.
type peerID string

func idOf(name string) peerID { return peerID(raftpeer.IDOf(name)) }

// names is the members' names, as far as one of them or a note told.
type names map[peerID]string

// of is member's name, or what stands in a sentence for one nobody can name.
func (n names) of(member peerID) string {
	if name, known := n[member]; known {
		return name
	}
	return "one of the stream's members (only its peer id is known: " + string(member) + ")"
}

// member begins a sentence about it.
func (n names) member(id peerID) string {
	if _, known := n[id]; known {
		return "member " + n.of(id)
	}
	return n.of(id)
}

// said is member in a list of them.
func (n names) said(id peerID) words.Said {
	if name, known := n[id]; known {
		return words.Said(strconv.Quote(name))
	}
	return words.Said(n.of(id))
}

// list is members in order, each by its name, or by its peer id where nobody told one.
func (n names) list(members []peerID) []string {
	var out []string
	for _, id := range members {
		out = append(out, cmp.Or(n[id], string(id)))
	}
	slices.Sort(out)
	return out
}

// fullness is how a member's copy compared with the fullest one of its stream, at the last look
// that could tell.
type fullness string

const (
	// copyUnseen is one no look could judge: never compared, or counts that prove nothing.
	copyUnseen  fullness = ""
	copyWhole   fullness = "whole"
	copyLacking fullness = "lacking"
	// copyStopped is one that its server no longer writes: it lacks what came since, and may hold
	// what the others have lost.
	copyStopped fullness = "stopped"
)

// fullness is how full c is by v, which held it against the fullest copy there is, was being what
// the last look said.
func (c streamCopy) fullness(v verdict, was fullness) fullness {
	if c.writes == writingStopped {
		return copyStopped
	}
	return fullnessOf(v, was)
}

// fullnessOf reads the verdict on a copy that is written, held against the fullest one, was being
// what the last one said. A mailbox's loss may be an acknowledgement on its way. WHERE IT CAN'T BE
// TOLD WHETHER BOTH ARE WRITTEN, NEITHER IS SHOWN TO BE WHOLE.
func fullnessOf(v verdict, was fullness) fullness {
	switch {
	case v.missing == 0 && !v.whole():
		if was == copyStopped {
			return copyUnseen // Its server started again since.
		}
		return was
	case v.missing == 0:
		return copyWhole
	case v.settles:
		return copyUnseen
	}
	return copyLacking
}

// copyFirst is whether member's store is to be copied before it starts again: IT MAY BE THE
// ONLY ONE THAT HOLDS THE STREAM WHOLE, and can come back as short as the others. Two things
// rule that out: its copy was seen to lack messages, or another whole one covers it, holding
// all that it does. One that stopped being written may be the only one that holds what came
// before that. NOR DOES A FIND RULE IT OUT THAT MAY BE A MISTAKE, doubted: the copy held more since than the one it was
// short beside, or is the fullest there is, beside which this member's own is short.
func copyFirst(member peerID, copies map[peerID]fullness, doubted bool, covers func(other peerID) bool) bool {
	is := copies[member]
	if is == copyLacking && !doubted {
		return false
	}
	if is != copyUnseen {
		for other, c := range copies {
			if other != member && c == copyWhole && covers(other) {
				return false
			}
		}
	}
	return true
}

// roster is a stream's group as a note tells the next start of it.
type roster map[peerID]noted

type noted struct {
	// Name is empty where nobody could tell it.
	Name string   `json:"name,omitempty"`
	Copy fullness `json:"copy,omitempty"`
	// Lack is what a copy that lacks messages did lack then.
	Lack lack `json:"lack,omitzero"`
}

// lack is how many messages a copy was missing at least, when the fullest one held Messages of
// them, up to Last.
type lack struct {
	Missing  uint64 `json:"missing"`
	Messages uint64 `json:"messages"`
	Last     uint64 `json:"last"`
	// Own is the last one that the copy had itself.
	Own uint64 `json:"own,omitempty"`
	// Beside is whose copy the fullest one was.
	Beside peerID `json:"beside,omitempty"`
	// Unlikely is whether the copy held more than that one since, so that the find may be a mistake.
	Unlikely bool `json:"unlikely,omitempty"`
	// here is whether that was this member's own, and the very copy it has now.
	here bool
}

func lackOf(v verdict, c, fullest streamCopy) lack {
	return lack{Missing: v.missing, Messages: fullest.msgs, Last: fullest.last, Own: c.last, Beside: fullest.member}
}

// left is how many of them the copy is still missing at least, now that the fullest one is this,
// unless it was filled: each message that the stream dropped since may be one of them.
func (l lack) left(fullest streamCopy) uint64 {
	had, has := l.Messages+fullest.last, fullest.msgs+l.Last
	return l.Missing - min(l.Missing, had-min(had, has))
}

// again says how a member is started, and how one that runs is restarted, its store copied
// first or not. WHAT THAT ONE WRITES NO MORE STANDS STILL, so it is copied while it runs. When to force it is
// for the refusal of its restart to say, which knows whether another member is still on its first start.
func again(copied bool) (start, restart string) {
	if copied {
		return "copy its stream.store_dir, then start it",
			"copy its stream.store_dir while it runs, then, once its volume is well, restart that member with " +
				"crewlet fleet restart, which says when to force it"
	}
	return "start it", "restart that member, once its volume is well"
}
