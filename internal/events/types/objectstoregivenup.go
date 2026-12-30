package types

import "github.com/crewlet/crewlet/internal/events"

func init() { events.Register[ObjectStoreGivenUp]() }

// ObjectStoreGivenUp is somebody saying that an object store which the company's files are on their way out of is gone for
// good, so that they go on without what it doesn't give back: through whichever node took the request, refused ones
// included.
//
// ITS OWN EVENT, as a change of the fleet's settings is ([FleetSettingsChanged]): the fleet's record of where the files are
// has it only until they have left the store, and never who said it.
type ObjectStoreGivenUp struct {
	// ActorName, ActorKind and OperatorID are who said it, in the three halves of [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	// Store is which one, as the fleet's record has it, "" for one that it doesn't name, which may be anything that somebody
	// pasted.
	Store string `json:"store,omitempty"`

	// Remote is the client address that it came from.
	Remote string `json:"remote,omitempty"`
	// Outcome is `applied` where the files go on without it, `refused` where that was turned down for a stated reason (its
	// code in Refusal), `unknown` where the store that keeps the record gave no answer to the write, and `failed` where it
	// broke without a reason.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed"`
}

// EventType is the "object_store_given_up" wire type.
func (ObjectStoreGivenUp) EventType() string { return "object_store_given_up" }

// Actor is who said it.
func (e ObjectStoreGivenUp) Actor() string { return e.ActorName }

// SummaryFor says which one it was, and what became of that where the files don't go on without it.
func (e ObjectStoreGivenUp) SummaryFor(actor string) string {
	said := "gave up the object store " + e.Store
	if e.Store == "" {
		said = "gave up an object store that the company's files were never in"
	}
	if e.Outcome != AuditApplied {
		said += ": " + outcomeWords(e.Outcome, e.Refusal)
	}
	return lead(actor, said)
}

// NewObjectStoreGivenUp builds the audit record of one, with [Failed] derived from the outcome.
func NewObjectStoreGivenUp(e ObjectStoreGivenUp) ObjectStoreGivenUp {
	e.Failed = e.Outcome.failed()
	return e
}
