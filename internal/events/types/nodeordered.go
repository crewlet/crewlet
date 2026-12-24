package types

import "github.com/crewlet/crewlet/internal/events"

func init() { events.Register[NodeOrdered]() }

// NodeOrdered is one node told to restart or to drain by a person, through whichever
// node took the request, refused ones included.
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
	// Action is what it was told: `restart` or `drain`.
	Action string `json:"action"`
	// Mode is what a restart's next start runs as, empty for one that runs as its
	// command line says.
	Mode string `json:"mode,omitempty"`
	// Now is a node told not to wait for the work it ran, and Force one sent although
	// another was away or the fleet's broker needed it.
	Now   bool `json:"now"`
	Force bool `json:"force"`

	// Remote is the client address the order came from.
	Remote string `json:"remote,omitempty"`
	// Outcome is `applied` where the node does it, `refused` where it was turned down
	// for a stated reason (its code in Refusal), `unknown` where the node gave no
	// answer, and `failed` where it broke without a reason.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed"`
}

// EventType is the "node_ordered" wire type.
func (NodeOrdered) EventType() string { return "node_ordered" }

// Actor is who told it.
func (e NodeOrdered) Actor() string { return e.ActorName }

// SummaryFor says what the node was told, and what became of it where it does not do it.
func (e NodeOrdered) SummaryFor(actor string) string {
	said := "told " + e.Ordered + " to " + e.Action
	if e.Mode != "" {
		said += " in " + e.Mode + " mode"
	}
	if e.Now {
		said += " without waiting for its work"
	}
	if e.Force {
		said += ", forced"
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
