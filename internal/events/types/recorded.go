package types

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/events"
)

func init() {
	events.Register[EventRecorded]()
}

// EventRecorded is a data node's word that its event log wrote the row of an
// announced type (events.Announced), published once the row can be read: by
// the node whose own event it was, or by the custody keeper that wrote a node
// without `data`'s (internal/observe's package doc). Live-only: the row it
// names is the record.
type EventRecorded struct {
	// RecordID and RecordType are the row's: its event's id and type.
	RecordID   string `json:"record_id"`
	RecordType string `json:"record_type"`
	// TurnID is the turn the row is part of, "" for none: what an open trace
	// asks for again.
	TurnID string `json:"turn_id"`
}

// EventType is the "event_recorded" wire type.
func (EventRecorded) EventType() string { return "event_recorded" }

// Summary names the row written.
func (e EventRecorded) Summary() string {
	return fmt.Sprintf("Recorded %s %s", e.RecordType, e.RecordID)
}
