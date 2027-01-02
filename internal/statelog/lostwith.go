package statelog

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// GoesToo is a record that the log lost and that goes with the nodes evicted for a reanchor, since their rows hold it or may.
// May is why nobody can tell whether it's gone then, as it reads after "which the log lost and", "" where it is, BY THE REGISTER: a node
// without a row there can hold it all the same, and one that only ever read the log is shown by nothing else. So the sentence says it goes by that.
type GoesToo struct {
	LostRecord
	May string
}

// String names it, and who may still have it.
func (l GoesToo) String() string {
	why, which, it := l.May, ", which the log lost and ", ""
	if l.Records == 0 { // [LostRecord.String] says already that the log lost it
		which, it = ", and ", " it"
	}
	if why == "" {
		why = "by the positions register no node that stays holds"
	}
	return l.LostRecord.String() + which + why + it
}

// lostWith is what goes with the nodes evicted for a reanchor, in being the facts as they are then ([Evicting]): EACH RECORD THAT THE
// VERB THEN GOES ON WITHOUT, and that one of them holds or may hold. Nothing of one that a node that stays is shown to hold, since the
// verb sends to that node. One that such a node only may hold it asks about then, and the operator hears of it before the eviction too.
// NEVER NIL: [VoidedBy.Lost] is that where nobody read it.
func (in ReanchorInputs) lostWith(evicted []string) []GoesToo {
	if _, _, err := in.Case(); err != nil || in.served() {
		return []GoesToo{} // nothing goes void
	}
	return in.goWith(in.goneOnWithout(), evicted)
}

// GoesWith is what goes with node once it's evicted, whoever goes on then, for the answer of the eviction itself: what the log's newest
// generation was opened over and the log lost, also where this node re-anchored nothing or follows the log.
func (in ReanchorInputs) GoesWith(node string) []GoesToo {
	goes := in.goneOnWithout()
	for _, r := range in.Kept {
		if !slices.ContainsFunc(goes, func(other LostRecord) bool { return other.Held.is(r.Held) }) {
			goes = append(goes, r)
		}
	}
	return in.goWith(goes, []string{node})
}

// goneOnWithout is what the log lost and this node's rows lack, as far as the log's generations say so.
func (in ReanchorInputs) goneOnWithout() []LostRecord {
	goes := slices.Clone(in.Voids)
	if in.Followed != nil {
		goes = append(goes, in.Followed.Held...)
	}
	return goes
}

// unregistered is each node that counts or is one of evicted and that the log alone shows. NOT ONE THAT HAD NO ROW AS IT WAS EVICTED
// BEFORE, which says nothing of the others; one whose row went since counts again ([Standings.Gone]).
func (in ReanchorInputs) unregistered(evicted []string) (nodes []string) {
	for _, row := range in.Rowless {
		if !row.Evicted || slices.Contains(evicted, row.Node) {
			nodes = append(nodes, row.Node)
		}
	}
	return nodes
}

// goWith is which of goes go with evicted. FOR SURE ONLY WHERE THE REGISTER CAN BE COMPLETE: one without the row of a node that the log
// shows was restored from a copy, and nothing says what that node holds, nor whether it lacks more.
func (in ReanchorInputs) goWith(goes []LostRecord, evicted []string) []GoesToo {
	lost, unregistered := []GoesToo{}, in.unregistered(evicted)
	unknown := slices.ContainsFunc(unregistered, func(node string) bool { return slices.Contains(evicted, node) })
	for _, r := range goes {
		var theirs, stays []string
		shown, kept := false, false
		for _, h := range r.Holders {
			if slices.Contains(evicted, h.Node) {
				theirs, shown = append(theirs, h.Node), shown || h.Proven
				continue
			}
			if h.staysOut(evicted) {
				continue // its own eviction gave that up, and a reanchor can't make that void
			}
			stays, kept = append(stays, h.Node), kept || h.Proven && !h.Evicted
		}
		l := GoesToo{LostRecord: r}
		switch {
		case in.unlisted():
			l.May = "nobody can say which other node still holds"
		case kept || len(theirs) == 0 && !unknown:
			continue
		case len(stays) > 0:
			l.May = words.And(stays) + " may still hold"
		case r.Untold:
			l.May = "nobody can tell whether this node's rows hold"
		case r.Part:
			l.May = "this node's rows may have some of"
		case len(unregistered) > 0:
			l.May = fmt.Sprintf("with no row of %s in the positions register, nobody can say who still holds", words.And(unregistered))
		case !shown:
			l.May = "only " + words.And(theirs) + " may still hold"
		}
		lost = append(lost, l)
	}
	return lost
}

// ReanchorThen is what a reanchor of Stream on Asks gives up of what the log HOLDS, for which Evicts have to be evicted first. THE EVICTION
// ITSELF TAKES NONE OF THAT: every node goes on applying it until that reanchor, and another node that is asked may go on otherwise.
type ReanchorThen struct {
	Stream, Asks string
	Evicts       []string
	Void         VoidedBy
}

// String says it, as a sentence without its full stop.
func (r ReanchorThen) String() string {
	are := "is"
	if len(r.Evicts) > 1 {
		are = "are"
	}
	return fmt.Sprintf("Once %s %s evicted, a re-anchor of %s on %q gives up %s. The eviction itself gives up none of that, and another "+
		"node may say something else", words.And(r.Evicts), are, r.Stream, r.Asks, r.Void.said())
}

// ReanchorOnce is [ReanchorThen] of this node once node is evicted, nil where its reanchor doesn't wait for that, or then gives up
// nothing that the log holds. Of AfterEviction, which has to be counted before.
func (in ReanchorInputs) ReanchorOnce(node string) *ReanchorThen {
	void := in.AfterEviction
	void.Lost = nil // goes with the eviction itself
	if !slices.Contains(in.Evictees(), node) || void.none() || in.adoption() != nil {
		return nil
	}
	return &ReanchorThen{Stream: in.Stream, Asks: in.Node, Evicts: in.Evictees(), Void: void}
}

// SayGoesToo is what goes, as it reads after who or what gives it up: "gives up", "may give up", or both. "" for nothing.
func SayGoesToo(goes []GoesToo) string { return givingUp(VoidedBy{Lost: goes}.costs()) }

// costs is what goes with v, each part as it reads after "gives up" and after "may give up", "" for none of it. A SEMICOLON BETWEEN TWO LOSSES,
// since each is a clause with commas and an "and" of its own: in a list, one would read on into the next.
func (v VoidedBy) costs() (gives, may string) {
	var sure, unsure []string
	if n, _ := v.all(); n > 0 || v.Uncounted {
		sure = append(sure, v.said())
	}
	for _, l := range v.Lost {
		if l.May == "" {
			sure = append(sure, l.String())
		} else {
			unsure = append(unsure, l.String())
		}
	}
	return strings.Join(sure, "; "), strings.Join(unsure, "; ")
}

// evictionCosts is [VoidedBy.costs] of the eviction that the refusal sends to. NOT WITHOUT A WORD of what the log lost where nobody read that.
func (in ReanchorInputs) evictionCosts() (gives, may string) {
	gives, may = in.AfterEviction.costs()
	if in.AfterEviction.Uncounted && in.AfterEviction.Lost == nil {
		may = fmt.Sprintf("what the log lost and only the rows of %s hold, which couldn't be read yet", words.And(in.Evictees()))
	}
	return gives, may
}

// givingUp is what a way gives up, as it reads after who goes it: "gives up", "may give up", or both, A SENTENCE EACH, since the first
// can be a list with an "and" of its own. Never the first of what nobody can tell. "" for neither.
func givingUp(gives, may string) string {
	switch {
	case gives == "" && may == "":
		return ""
	case may == "":
		return "gives up " + gives
	case gives == "":
		return "may give up " + may
	}
	return fmt.Sprintf("gives up %s. It may also give up %s", gives, may)
}
