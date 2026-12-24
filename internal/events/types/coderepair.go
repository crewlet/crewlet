package types

import (
	"strconv"

	"github.com/crewlet/crewlet/internal/events"
)

func init() {
	events.Register[CodeRepairRequested]()
}

// CodeRepairRequested is one `POST /gitlet/repair`: every Gitlet server asked to
// repair the repository copies it knows are damaged, by a person or by the
// Advisor with nobody asked (ADR-3361), refused ones included.
//
// ITS OWN EVENT, as a backup's is ([BackupRequested]): a REST verb that leaves no
// other record. What the repairs come to is not in it: a copy they did not make
// whole stays on the alarm that led to the asking.
type CodeRepairRequested struct {
	// ActorName, ActorKind and OperatorID are who asked, in the three halves of
	// [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	// Copies is how many copies the servers that answered are repairing.
	Copies int `json:"copies,omitempty"`
	// Outcome is `applied` where a server repairs a copy, `refused` for an asking
	// turned down for a stated reason (its code in Refusal: `nothing_damaged`
	// where no server knows of a damaged copy), and `failed` for one that broke
	// without one.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed,omitempty"`
}

// EventType is the "code_repair_requested" wire type.
func (CodeRepairRequested) EventType() string { return "code_repair_requested" }

// Actor is who asked for the repair.
func (e CodeRepairRequested) Actor() string { return e.ActorName }

// SummaryFor says how many copies are being repaired, or why none is.
func (e CodeRepairRequested) SummaryFor(actor string) string {
	if e.Outcome != AuditApplied {
		return lead(actor, "asked for the damaged repository copies to be repaired: "+outcomeWords(e.Outcome, e.Refusal))
	}
	copies := " damaged repository copies"
	if e.Copies == 1 {
		copies = " damaged repository copy"
	}
	return lead(actor, "had "+strconv.Itoa(e.Copies)+copies+" repaired")
}

// NewCodeRepairRequested builds the audit record of one asking, with [Failed]
// derived from the outcome.
func NewCodeRepairRequested(e CodeRepairRequested) CodeRepairRequested {
	e.Failed = e.Outcome.failed()
	return e
}
