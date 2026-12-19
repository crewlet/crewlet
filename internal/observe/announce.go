package observe

import (
	"context"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/store"
)

// AnnouncePublisher is what an [Announcer] publishes through: the node's queue.
type AnnouncePublisher interface {
	Publish(ctx context.Context, topic string, ev *events.Event) error
}

// Announcer tells the fleet, as event_recorded, each row of an announced type
// (events.Announced) this data node's event log wrote, once the row can be
// read: the package doc's "A record is announced once it can be read".
type Announcer struct{ pub AnnouncePublisher }

// NewAnnouncer builds an announcer publishing through pub, or nil for none.
func NewAnnouncer(pub AnnouncePublisher) *Announcer {
	if pub == nil {
		return nil
	}
	return &Announcer{pub: pub}
}

// Recorded returns what the event log is to tell of each write it commits
// ([store.DB.SetEventsRecorded]), or nil.
func (a *Announcer) Recorded() store.RecordedFunc {
	if a == nil {
		return nil
	}
	return a.announce
}

// announce publishes event_recorded for each row of recs of an announced type,
// on the writer's goroutine, the rows being written already. One that cannot
// be published is logged: a screen reading its row shows it at the next read
// it makes anyway.
func (a *Announcer) announce(ctx context.Context, recs []store.EventRecord) {
	for _, rec := range recs {
		if !events.Announced(rec.Type) {
			continue
		}
		ev := events.New(types.EventRecorded{RecordID: rec.ID, RecordType: rec.Type,
			TurnID: rec.Tags["turn_id"]}, events.TraceContext{})
		if err := a.pub.Publish(ctx, topics.Event(ev.Type), ev); err != nil {
			log.WarnContext(ctx, "event_record_unannounced", "record_id", rec.ID, "record_type", rec.Type,
				"error", err.Error(), "detail", "an open screen reading this record shows it at its next read")
		}
	}
}
