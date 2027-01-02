package types

import (
	"cmp"

	"github.com/crewlet/crewlet/internal/events"
)

func init() { events.Register[NodeJoinActed]() }

// NodeJoinAction is what was done about a server that joins the fleet.
type NodeJoinAction string

const (
	// NodeJoinMake is somebody making a code for one.
	NodeJoinMake NodeJoinAction = "make"
	// NodeJoinApprove is somebody letting one in.
	NodeJoinApprove NodeJoinAction = "approve"
	// NodeJoinEnd is somebody having it over, wherever it stood.
	NodeJoinEnd NodeJoinAction = "end"
	// NodeJoinGive is one given its settings, the company's keys among them, each time that it asks for them.
	NodeJoinGive NodeJoinAction = "give"
)

// Valid reports whether a is one of them.
func (a NodeJoinAction) Valid() bool {
	return a == NodeJoinMake || a == NodeJoinApprove || a == NodeJoinEnd || a == NodeJoinGive
}

// NodeJoinActed is something done about a server that joins the fleet: what a person did, refused ones included, or its settings given to it.
//
// THE FLEET'S RECORD OF A JOIN IS GONE SOON AFTER, and what one brought is another machine that holds the company's keys. That it was given them
// is a record of its own, and the engine's: it comes for them when it does, and may come again.
type NodeJoinActed struct {
	// ActorName, ActorKind and OperatorID are who did it, in the three halves of [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	Action NodeJoinAction `json:"action"`

	// Join is the id of the code, which shows nobody the code. "" for one that wasn't made.
	Join string `json:"join,omitempty"`
	// Was is how far the join had come that somebody ended, as GET /fleet says it, "" where there was none to end.
	Was string `json:"was,omitempty"`
	// Node is the id that the server was let in under.
	Node string `json:"ordered_node,omitempty"`
	// Machine is what the server calls itself, which nobody checked.
	Machine string `json:"machine,omitempty" untrusted:"name"`

	// Remote is the client address that it was asked from: of settings, the one that they went to.
	Remote string `json:"remote,omitempty"`

	// Outcome is `applied` where it was done, `refused` where it was turned down for a stated reason (its code in Refusal), `unknown` where the
	// fleet's store gave no answer, and `failed` where it broke without a reason.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed"`
}

// EventType is the "node_join_acted" wire type.
func (NodeJoinActed) EventType() string { return "node_join_acted" }

// Actor is who did it.
func (e NodeJoinActed) Actor() string { return e.ActorName }

// SummaryFor says what was done, and what became of it where it wasn't. WITHOUT WHAT THE SERVER CALLS ITSELF, which anybody with the code may
// have chosen: a summary is read as the company's own words.
func (e NodeJoinActed) SummaryFor(actor string) string {
	var said string
	switch {
	case e.Action == NodeJoinMake:
		said = "made a code for a server to join with"
	case e.Action == NodeJoinApprove:
		said = "let a server join"
		if e.Node != "" {
			said += " as " + e.Node
		}
	case e.Action == NodeJoinGive:
		said = "gave " + cmp.Or(e.Node, "a server") + " its settings, with the company's keys"
	case e.Machine == "":
		said = "took back a code for a server to join with"
	case e.Node == "":
		said = "turned a server away that asked to join"
	case e.Was == "approved":
		said = "turned a server away that was let in as " + e.Node
	default:
		said = "gave up on " + e.Node + ", which has its settings"
	}
	if e.Outcome != AuditApplied {
		said += ": " + outcomeWords(e.Outcome, e.Refusal)
	}
	return lead(actor, said)
}

// NewNodeJoinActed builds the audit record of one, with [Failed] derived from the outcome.
func NewNodeJoinActed(e NodeJoinActed) NodeJoinActed {
	e.Failed = e.Outcome.failed()
	return e
}
