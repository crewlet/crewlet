package types

import "github.com/crewlet/crewlet/internal/events"

func init() { events.Register[FleetKeyActed]() }

// FleetKeyAction is what was done about the key that the whole fleet encrypts under.
type FleetKeyAction string

const (
	// FleetKeyRenew is somebody asking for another one.
	FleetKeyRenew FleetKeyAction = "renew"

	// FleetKeyUse is another one that is in use from then on. The node that brought it there says so, once.
	FleetKeyUse FleetKeyAction = "use"
)

// Valid reports whether a is one of them.
func (a FleetKeyAction) Valid() bool { return a == FleetKeyRenew || a == FleetKeyUse }

// FleetKeyActed is something done about the key that the whole fleet encrypts under: somebody asked a node for another one, refused
// ones included, or another one came into use.
//
// THAT ONE CAME INTO USE IS A RECORD OF ITS OWN, AND THE ENGINE'S: it may be long after somebody asked for it, by another node, and most
// come without anybody asking.
type FleetKeyActed struct {
	// ActorName, ActorKind and OperatorID are who did it, in the three halves of [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	Action FleetKeyAction `json:"action"`

	// KeyID is the key that came into use, or of one that somebody asked for the one that comes next where it hasn't yet. "" where the
	// outcome leaves open which that is.
	KeyID string `json:"key_id,omitempty"`

	// Remote is the client address that it was asked from.
	Remote string `json:"remote,omitempty"`

	// Outcome is `applied` where the key is in use, `pending` where it comes into use once each node has it, `refused` where the node that
	// was asked can't renew it (the code in Refusal), and `unknown` where the store that keeps the keys gave no answer.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed"`
}

// EventType is the "fleet_key_acted" wire type.
func (FleetKeyActed) EventType() string { return "fleet_key_acted" }

// Actor is who did it.
func (e FleetKeyActed) Actor() string { return e.ActorName }

// SummaryFor says which of the two it was, and what became of it where that isn't in use.
func (e FleetKeyActed) SummaryFor(actor string) string {
	said := "renewed the encryption key"
	if e.Action == FleetKeyUse {
		said = "brought another encryption key into use"
	}
	if e.Outcome != AuditApplied {
		said += ": " + outcomeWords(e.Outcome, e.Refusal)
	}
	return lead(actor, said)
}

// NewFleetKeyActed builds the audit record of one, with [Failed] derived from the outcome.
func NewFleetKeyActed(e FleetKeyActed) FleetKeyActed {
	e.Failed = e.Outcome.failed()
	return e
}
