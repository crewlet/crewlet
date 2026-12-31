package queuetest

import (
	"encoding/json"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// RequireCarried fails t where ev, a record at its worst, is larger than what a
// node without `data` hands a data node to keep: a custody batch of its own, whose
// envelope the event leaves room for. One past that is refused, so it is in no
// event log.
func RequireCarried(t testing.TB, what string, ev *events.Event) {
	t.Helper()
	wire, err := json.Marshal(events.New(types.CustodyBatch{Events: []*events.Event{ev}}, events.TraceContext{}))
	if err != nil {
		t.Fatalf("%s does not encode: %v", what, err)
	}
	if err := queue.EventFits(topics.CustodyRecords, wire); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	t.Logf("%s takes %d bytes of the %d a custody batch has", what, len(wire), queue.LargestEvent(topics.CustodyRecords))
}
