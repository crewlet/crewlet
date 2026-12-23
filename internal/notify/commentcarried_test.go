package notify_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
)

// A PARSER'S DECLARATION OF A COMMENT REACHES THE SEAT'S INBOX WHOLE: the engine joins
// to a run what the event says is a comment, so one lost between them joins
// nothing and nothing else reports it.
//
// Mutation: leave the declaration off the event the service publishes, and this
// goes red.
func TestAParsersDeclarationOfACommentReachesTheInbox(t *testing.T) {
	h := newService(t, nil)
	said := to(notify.Recipient{Handle: "engineering-lead"}, "this can be nil")
	want := types.NotificationComment{On: "main.go:7", Unplaced: true}
	said.Inbound.Comment = &want
	h.parser.out = []notify.Routed{said}
	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomeAck {
		t.Fatalf("Handle = %+v, want an ack", got)
	}
	woken := h.inbox(t, "engineering-lead")
	if len(woken) != 1 {
		t.Fatalf("the seat was woken %d times, want once", len(woken))
	}
	if n, ok := events.DataAs[*types.ExternalNotification](woken[0]); !ok || n.Comment == nil || *n.Comment != want {
		t.Errorf("the inbox holds the comment declared as %+v, want %+v", n.Comment, want)
	}
}
