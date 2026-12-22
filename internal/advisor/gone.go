package advisor

import (
	"fmt"
	"time"
)

// ClassNodeGone is the owner's: a server that kept the company's data is gone, and the
// fleet counts it still.
const ClassNodeGone Class = "fleet.node_gone"

// goneSpan is how long nothing has come from a node before it is called gone: an update, a
// restart and a machine's own reboot are over well inside it. The log cleanup it holds up
// raises its own alarm (trim_blocked) a week later, at the shipped min_age.
const goneSpan = time.Hour

// GoneNode is a data node that is not there and is counted still. The engine tells which
// are (engine.GoneNodes).
type GoneNode struct {
	Node string
	// Silent is how long nothing has come from it.
	Silent time.Duration
	// Logs is how many of the company's logs still keep what it has not applied, zero for
	// a node evicted from every one.
	Logs int
	// Member reports that the message broker still counts its vote.
	Member bool
}

// nodeGone is one finding per node of ev gone for [goneSpan]. Removing one is the owner's
// word alone, since nothing the engine sees tells a server that is off from one that is
// lost, so the fix is a question that ends in steps to approve. A node evicted from every
// log and still a member is a removal half made, and its fix is the other half.
func nodeGone(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, n := range ev.Gone {
		if n.Silent < goneSpan {
			continue
		}
		gone := hoursOrDays(n.Silent)
		item := "gone for " + gone
		fix := Fix{Kind: FixAskCrewlet, Options: []Option{},
			Sentence:  "Start it again. If it isn't coming back, let Ask Crewlet prepare its removal.",
			Unchanged: "Nothing is removed until you approve it."}
		if n.Logs == 0 {
			item += ", evicted from the logs"
			fix.Sentence = "Let Ask Crewlet finish its removal: the message broker still counts it."
			fix.Prompt = fmt.Sprintf("The server %s has been gone for %s. It was evicted from the company's logs, "+
				"and the message broker still counts it as a member. Finish its removal: take it out of the "+
				"broker's members. Show me the step before making it.", n.Node, gone)
		} else {
			counts, removal := "", "evict it from the logs"
			if n.Member {
				counts = ", and the message broker still counts it as a member"
				removal = "take it out of the broker's members first, then " + removal
			}
			fix.Prompt = fmt.Sprintf("The server %s has been gone for %s. %s every change for it%s. Read what the "+
				"other servers last knew of it, and tell me what to check to start it again. If it isn't coming "+
				"back, prepare its removal: %s. Show me each step before making it.", n.Node, gone,
				countSaid(n.Logs, "of the company's logs keeps", "of the company's logs keep"), counts, removal)
		}
		out = append(out, stallFinding(ClassNodeGone, AreaDurability, Subject{Kind: SubjectNode, Name: n.Node}, item,
			[]Fact{{Key: "gone_hours", Value: int64(n.Silent / time.Hour)}, {Key: "waiting_logs", Value: int64(n.Logs)}},
			nil, fix))
	}
	return out
}
