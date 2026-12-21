package observe_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// announced is what a node's queue carried of event_recorded: each word, and
// whether the row it names could be read from the log as it went.
type announced struct {
	mu       sync.Mutex
	words    []types.EventRecorded
	readable []bool
}

func (a *announced) all() ([]types.EventRecorded, []bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]types.EventRecorded(nil), a.words...), append([]bool(nil), a.readable...)
}

// announcing is a data node whose log announces through q what it writes, as
// the engine installs it, and what q carried of those words.
func announcing(t *testing.T, q *memory.Queue) (*store.DB, *announced) {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "data.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	db.SetEventsRecorded(observe.NewAnnouncer(q).Recorded())
	a := &announced{}
	q.AddPublishListener(func(ctx context.Context, _ string, ev *events.Event) {
		word, ok := events.DataAs[*types.EventRecorded](ev)
		if !ok {
			return
		}
		_, err := db.Events().ByID(ctx, word.RecordID, time.Now())
		a.mu.Lock()
		defer a.mu.Unlock()
		a.words = append(a.words, *word)
		a.readable = append(a.readable, err == nil)
	})
	return db, a
}

func startedQueue(t *testing.T) *memory.Queue {
	t.Helper()
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	return q
}

// heldRecord is the record of a person's hold of a turn's browser.
func heldRecord(turn string) *events.Event {
	return events.New(types.AgentTurnBrowserHeld{AgentHandle: "swe", TurnID: turn, Epoch: 1, Person: "jane"},
		events.TraceContext{})
}

// A HOLD'S RECORD IS ANNOUNCED ONCE ITS ROW CAN BE READ, by the data node
// whose own event it is: the feed carries the event as the stream does, before
// the publish listener writes its row, so only a word sent after the write
// tells an open trace its turn's answer has it. Another type's write is not
// announced.
//
// Mutations, each red: announce every type; announce from the publish before
// the write; name the turn by another tag; never install the announcer.
func TestADataNodeAnnouncesAHoldsRecordOnceItsRowCanBeRead(t *testing.T) {
	t.Parallel()
	q := startedQueue(t)
	db, a := announcing(t, q)
	q.AddPublishListener(observe.NewWriter(db.Events()).Listen())

	held := heldRecord("turn-7")
	for _, ev := range []*events.Event{phaseEvent("SWE"), held} {
		if err := q.Publish(t.Context(), topics.Event(ev.Type), ev); err != nil {
			t.Fatalf("publish %s: %v", ev.Type, err)
		}
	}
	words, readable := a.all()
	want := types.EventRecorded{RecordID: held.ID.String(), RecordType: "agent_turn_browser_held", TurnID: "turn-7"}
	if len(words) != 1 || words[0] != want {
		t.Fatalf("announced %+v, want the hold's record alone, %+v", words, want)
	}
	if !readable[0] {
		t.Error("the hold's record was announced before its row could be read")
	}
}

// AND BY THE CUSTODY KEEPER that writes a node without `data`'s, a second or
// more after the stream carried it: the keeper's write is the one that makes
// the row readable, and a batch it settled already, delivered again, writes
// nothing and announces nothing.
//
// Mutations, each red: announce from the keeper before its write; announce a
// settled batch's redelivery; announce no custody batch.
func TestACustodyKeeperAnnouncesTheHoldRecordsItWrites(t *testing.T) {
	t.Parallel()
	q := startedQueue(t)
	db, a := announcing(t, q)
	keeper, err := observe.NewKeeper(db.Events(), &claims{inner: coordmem.NewFleet()}, "data-a")
	if err != nil {
		t.Fatal(err)
	}
	held := heldRecord("turn-7")
	phase := phaseEvent("SWE")
	for _, ev := range []*events.Event{held, phase} {
		ev.Node, ev.Timestamp = "seats-1", time.Now().UTC()
	}
	batch := events.New(types.CustodyBatch{Events: []*events.Event{phase, held}}, events.TraceContext{})
	batch.Node = "seats-1"
	for range 2 {
		if r := keeper.Handle(t.Context(), batch); r.Outcome != queue.OutcomeAck {
			t.Fatalf("the batch was not kept: %+v", r)
		}
	}
	words, readable := a.all()
	want := types.EventRecorded{RecordID: held.ID.String(), RecordType: "agent_turn_browser_held", TurnID: "turn-7"}
	if len(words) != 1 || words[0] != want {
		t.Fatalf("announced %+v, want the hold's record once, %+v", words, want)
	}
	if !readable[0] {
		t.Error("the hold's record was announced before the keeper's row could be read")
	}
}
