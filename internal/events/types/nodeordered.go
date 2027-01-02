package types

import (
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/words"
)

func init() { events.Register[NodeOrdered]() }

// What a person has the fleet do with a node, beside what the node is told to do itself.
const (
	NodeRemove  = "remove"
	NodeReadmit = "readmit"
	// NodeGrow has the company's data kept on two more nodes beside the one that is named, and NodeStaysAlone calls that off.
	NodeGrow       = "grow"
	NodeStaysAlone = "stay_alone"
)

// NodeOrdered is one node told to restart, to drain, to stop or to start by a person, or to
// change its settings file and restart with that, or one that a person removed or had back,
// through whichever node took the request, refused ones included.
//
// ITS OWN EVENT, as a backup's is ([BackupRequested]): a REST verb, whose only other
// record says who is away now and is gone once the node is back.
type NodeOrdered struct {
	// ActorName, ActorKind and OperatorID are who asked, in the three halves of
	// [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	// Ordered is the node that was told, and the envelope's `node` the one that took
	// the request.
	Ordered string `json:"ordered_node"`
	// Action is what it was told: `restart`, `drain`, `stop`, `start`, `change`, or to `keep` the change that it tries;
	// or what became of it: [NodeRemove], [NodeReadmit], [NodeGrow] or [NodeStaysAlone].
	Action string `json:"action"`
	// With are the nodes that a `grow` names.
	With []string `json:"with,omitempty"`
	// Settings is the path of each setting that a `change` names, or that one which is kept moved, and never a value.
	Settings []string `json:"settings,omitempty"`
	// Now is a node told not to wait for the work it ran, and Force one sent although
	// another was away or the fleet's broker needed it.
	Now   bool `json:"now"`
	Force bool `json:"force"`
	// WithoutRoles and WithoutCopies are what whoever had it removed gave up for that, if only it had any.
	WithoutRoles  bool `json:"without_roles"`
	WithoutCopies bool `json:"without_copies"`

	// Remote is the client address the order came from.
	Remote string `json:"remote,omitempty"`
	// Outcome is `applied` where the node does it, `refused` where it was turned down
	// for a stated reason (its code in Refusal), `unknown` where the node gave no
	// answer, and `failed` where it broke without a reason.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed"`
}

// settingsSaid is how many of the settings a summary names, which is a line of a list.
const settingsSaid = 3

// EventType is the "node_ordered" wire type.
func (NodeOrdered) EventType() string { return "node_ordered" }

// Actor is who told it.
func (e NodeOrdered) Actor() string { return e.ActorName }

// SummaryFor says what the node was told, and what became of it where it does not do it.
func (e NodeOrdered) SummaryFor(actor string) string {
	said := "told " + e.Ordered + " to " + e.Action
	switch e.Action {
	case NodeRemove:
		said = "had " + e.Ordered + " removed from the fleet"
	case NodeReadmit:
		said = "had " + e.Ordered + " back in the fleet"
	case NodeGrow:
		with := make([]words.Said, len(e.With))
		for i, node := range e.With {
			with[i] = words.Said(node)
		}
		said = "had " + words.And(with) + " keep the company's data beside " + e.Ordered
	case NodeStaysAlone:
		said = "had " + e.Ordered + " go on keeping the company's data alone"
	}
	if len(e.Settings) > 0 {
		paths := make([]words.Said, len(e.Settings))
		for i, path := range e.Settings {
			paths[i] = words.Said(path)
		}
		said += " " + words.AndMore(paths, settingsSaid)
	}
	if e.Now {
		said += " without waiting for its work"
	}
	if e.Force {
		said += ", forced"
	}
	var without []words.Said
	if e.WithoutRoles {
		without = append(without, "any role")
	}
	if e.WithoutCopies {
		without = append(without, "any data")
	}
	if len(without) > 0 {
		said += ", giving up " + words.And(without) + " that only it had"
	}
	if e.Outcome != AuditApplied {
		said += ": " + outcomeWords(e.Outcome, e.Refusal)
	}
	return lead(actor, said)
}

// NewNodeOrdered builds the audit record of one order, with [Failed] derived from the
// outcome.
func NewNodeOrdered(e NodeOrdered) NodeOrdered {
	e.Failed = e.Outcome.failed()
	return e
}
