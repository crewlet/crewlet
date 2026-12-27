package advisor

import (
	"fmt"
	"slices"
	"time"
)

// ClassRemovalUnfinished is the owner's: a server that is gone was evicted from every log of
// the company's, and the message broker still counts its vote.
const ClassRemovalUnfinished Class = "fleet.removal_unfinished"

// goneSpan is how long nothing has come from a node before it is called gone: as long as the
// alarm about it waits ([AlarmNodeGone], internal/statelog's NodeGoneGrace, held to it by a
// test), so that nothing here calls gone what the alarm doesn't.
const goneSpan = 10 * time.Minute

// GoneNode is a data node that is not there, and what counts it still: nothing, once it was
// removed. The engine tells which are (engine.GoneNodes).
type GoneNode struct {
	Node string
	// Silent is how long nothing has come from it.
	Silent time.Duration
	// Logs is how many of the company's logs still keep what it has not applied, zero for
	// a node evicted from every one, which nothing more comes from under its name.
	Logs int
	// Member reports that the message broker still counts its vote.
	Member bool
}

// evicted reports whether every log of the company's has let go of the server s names.
func (ev Evidence) evicted(s Subject) bool {
	return s.Kind == SubjectNode && slices.ContainsFunc(ev.Gone, func(n GoneNode) bool {
		return n.Node == s.Name && n.Logs == 0
	})
}

// removalUnfinished is one finding per node of ev gone for [goneSpan] that every log has let go
// of and the broker counts still: the half of a removal somebody has begun. One that a log
// counts has its alarm, and that alarm's finding ([engineAlarm]).
func removalUnfinished(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, n := range ev.Gone {
		if n.Silent < goneSpan || n.Logs > 0 || !n.Member {
			continue
		}
		out = append(out, stallFinding(ClassRemovalUnfinished, AreaDurability, Subject{Kind: SubjectNode, Name: n.Node},
			"still a member of the message broker", []Fact{}, nil, Fix{Kind: FixAskCrewlet, Options: []Option{},
				Sentence:  "Let Ask Crewlet finish its removal: the message broker still counts it.",
				Unchanged: "Nothing is removed until you approve it.",
				Prompt: fmt.Sprintf("The server %s is gone. It was evicted from the company's logs, and the message "+
					"broker still counts it as a member. Finish its removal: take it out of the broker's members. "+
					"Show me the step before making it.", n.Node)}))
	}
	return out
}

// bringBack is the fix of node's alarm that it is gone ([AlarmNodeGone]), and what the company
// still keeps for it, as far as gone says. REMOVING IT IS THE OWNER'S WORD ALONE, since
// nothing the engine sees tells a server that is off from one that is lost: so the fix is a
// question that ends in steps to approve.
func bringBack(node string, gone []GoneNode) (Fix, []Fact) {
	facts, kept, removal := []Fact{}, "", ""
	if i := slices.IndexFunc(gone, func(n GoneNode) bool { return n.Node == node }); i >= 0 && gone[i].Logs > 0 {
		n := gone[i]
		facts = append(facts, Fact{Key: "waiting_logs", Value: int64(n.Logs)})
		kept = " " + countSaid(n.Logs, "of the company's logs keeps", "of the company's logs keep") + " every change for it"
		removal = ": evict it from the logs"
		if n.Member {
			kept += ", and the message broker still counts it as a member"
			removal = ": take it out of the broker's members first, then evict it from the logs"
		}
		kept += "."
	}
	return Fix{Kind: FixAskCrewlet, Options: []Option{},
		Sentence:  "Start it again. If it isn't coming back, let Ask Crewlet prepare its removal.",
		Unchanged: "Nothing is removed until you approve it.",
		Prompt: fmt.Sprintf("The server %s is gone: it should run, and nothing comes from it any more.%s Read what the "+
			"other servers last knew of it, and tell me what to check to start it again. If it isn't coming back, "+
			"prepare its removal%s. Show me each step before making it.", node, kept, removal)}, facts
}
