package engine

import (
	"context"
	"encoding/json"
	"testing"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	seatpkg "github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// leavingCompany is two seats on the engine's own chat.
const leavingCompany = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
chat:
  chatlet:
    typing_status: always
roles:
  - {name: SWE, handle: swe, llm: zulu}
  - {name: QA, handle: qa, llm: zulu}
`

// A MESSAGE BEHIND A LEAVING SEAT'S TURN IS SHOWN AS QUEUED. A seat this node is giving
// up starts no turn here, and it is still this node that runs it: the message waits for
// the turn at work, so its writer is told so. A seat another node runs is that node's to
// speak for.
//
// Mutations: ask whether a turn may start in place of whether this node runs the seat,
// and swe's writer is shown nothing; ask neither, and this node speaks for qa.
func TestAMessageBehindALeavingSeatsTurnShowsAsQueued(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	company, err := NewCompany(parseCompany(t, leavingCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	e := &Engine{dispatch: &Dispatcher{}}
	e.epoch.current.Store(company)
	e.SetChatLive(ctx, newRecordingHub())
	t.Cleanup(func() { e.stopNotifications(context.Background()) })
	swe, qa := placedSeat(t, e, "swe"), placedSeat(t, e, "qa")

	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatalf("start the queue: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	e.node, err = node.New(node.Config{
		Queue: q, Coord: coordmemory.New(), NodeID: "node-a", Owner: "node-a:1",
		Seats: func() []placement.Seat { return []placement.Seat{swe} },
		Turn:  func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() },
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	if err := e.node.Start(ctx); err != nil {
		t.Fatalf("start the node: %v", err)
	}
	t.Cleanup(func() { e.node.Stop(context.WithoutCancel(ctx)) })
	waitHeld(t, e, "swe")

	_, release, err := e.node.AdmitTurn(ctx, "swe", "")
	if err != nil {
		t.Fatalf("AdmitTurn: %v", err)
	}
	defer release()
	e.dispatch.enter("swe")
	e.dispatch.enter("qa")
	if e.node.Host().Release(ctx, "swe", seatpkg.ReasonUnprepared) {
		t.Fatal("the premise: a seat with a turn at work is kept until the turn is over")
	}
	if _, may := e.node.Host().MayStart("swe"); may {
		t.Fatal("the premise: a seat this node is giving up starts no turn")
	}

	message, ok := events.DataAs[*types.ExternalNotification](chatletTrigger(true))
	if !ok {
		t.Fatal("the premise: the trigger is a chat message")
	}
	heard := func(seat placement.Seat) int {
		notice, err := json.Marshal(notify.WaitingNotice{Wake: "wake-" + seat.Handle, Metadata: message.Metadata})
		if err != nil {
			t.Fatal(err)
		}
		e.heardWaiting(ctx, topics.SeatWaiting(seat.ID), notice)
		return len(e.notify.chatletStatus.Live())
	}
	if shown := heard(qa); shown != 0 {
		t.Errorf("a seat this node does not run shows %d queued lines here", shown)
	}
	if shown := heard(swe); shown != 1 {
		t.Errorf("a message waiting for a leaving seat's turn shows %d queued lines, want one", shown)
	}
}

// placedSeat is handle's seat in the company e runs, as its node places it.
func placedSeat(t *testing.T, e *Engine, handle string) placement.Seat {
	t.Helper()
	id, err := e.seatID(handle)
	if err != nil {
		t.Fatal(err)
	}
	return placement.Seat{ID: id, Handle: handle}
}
