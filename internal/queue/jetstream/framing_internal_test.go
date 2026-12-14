package jetstream

import (
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
)

// AN EVENT'S FRAMING IS EXACTLY THE HEADER IT TRAVELS IN, and a mailbox's
// publish carries none.
//
// queue.EventFraming is what the twin and Publish hold an event's encoding
// short of the transport's ceiling by; the broker counts the header block
// against that ceiling. Larger, an event the broker would take is refused;
// smaller, the broker refuses an event the twin takes.
//
// Mutation: add a header to an event's message, or rename the message id's,
// and what the message carries beside its encoding is not the framing.
func TestAnEventsFramingIsExactlyTheHeaderItTravelsIn(t *testing.T) {
	t.Parallel()
	data := []byte(`{"type":"framed"}`)
	ev := eventOfType("framed")
	if got := carried(publishMsg("crewlet.events.framed", "crewlet.events.framed", ev, data)) - len(data); got != queue.EventFraming {
		t.Errorf("an event's message carries %d bytes beside its encoding, want queue.EventFraming's %d",
			got, queue.EventFraming)
	}
	if got := carried(publishMsg("crewlet.notifications.inbound", "crewlet.notifications.inbound", ev, data)) - len(data); got != 0 {
		t.Errorf("a mailbox's message carries %d bytes beside its encoding, want none", got)
	}
}
