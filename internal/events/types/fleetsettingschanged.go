package types

import (
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/words"
)

func init() { events.Register[FleetSettingsChanged]() }

// FleetSettingsChanged is a change of what the whole fleet has one value of: a person's, through whichever node took the
// request, refused ones included, or Crewlet's own, which sets it to the copies that the streams had before they go on
// with fewer.
//
// ITS OWN EVENT, as an order to a node is ([NodeOrdered]): the fleet's record says who changed it last, and no more. How
// far the streams have come to it isn't here either: GET /fleet/settings says that.
type FleetSettingsChanged struct {
	// ActorName, ActorKind and OperatorID are whose change it is, in the three halves of
	// [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	// Settings is each setting that the change moved, or of one that wasn't made each that it names.
	Settings []FleetSettingMove `json:"settings"`

	// Remote is the client address the change came from, "" for Crewlet's own.
	Remote string `json:"remote,omitempty"`
	// Outcome is `applied` where the fleet has it from then on, `refused` where it was turned down for a stated reason
	// (its code in Refusal), `unknown` where the store gave no answer to the write, and `failed` where it broke without a
	// reason.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed"`
}

// FleetSettingMove is one of the settings, by its path. NEVER THE VALUE THAT A REFUSED CHANGE ASKED FOR, which may be
// anything that somebody pasted.
type FleetSettingMove struct {
	Name string `json:"name"`
	// Before and After are what the fleet was to have and is to have, "" where nobody has it set.
	Before string `json:"before"`
	After  string `json:"after"`
}

// EventType is the "fleet_settings_changed" wire type.
func (FleetSettingsChanged) EventType() string { return "fleet_settings_changed" }

// Actor is whose change it is.
func (e FleetSettingsChanged) Actor() string { return e.ActorName }

// SummaryFor says what moved, and what became of the change where the fleet doesn't have it.
func (e FleetSettingsChanged) SummaryFor(actor string) string {
	moved := make([]words.Said, len(e.Settings))
	for i, s := range e.Settings {
		said := s.Name
		switch {
		case s.Before == "" && s.After == "":
		case s.After == "":
			said += " (was " + s.Before + ", now left as it is on each stream)"
		case s.Before == "":
			said += " to " + s.After
		default:
			said += " from " + s.Before + " to " + s.After
		}
		moved[i] = words.Said(said)
	}
	out := "changed for the whole fleet: " + words.AndMore(moved, settingsSaid)
	if len(moved) == 0 {
		out = "changed the whole fleet's settings"
	}
	if e.Outcome != AuditApplied {
		out += ": " + outcomeWords(e.Outcome, e.Refusal)
	}
	return lead(actor, out)
}

// NewFleetSettingsChanged builds the audit record of one change, with [Failed] derived from the outcome.
func NewFleetSettingsChanged(e FleetSettingsChanged) FleetSettingsChanged {
	e.Failed = e.Outcome.failed()
	return e
}
