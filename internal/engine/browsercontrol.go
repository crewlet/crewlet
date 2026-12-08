package engine

import (
	"context"
	"fmt"
	"strconv"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// browserHeldNamespace derives a traced hold's event id from its turn, launch
// and epoch, one tenure of one job's browser, so a trace published again, by
// this node or the next to hold the seat, is one row.
var browserHeldNamespace = uuid.MustParse("5b8e1c3a-9d2f-5e4b-8a7c-6d1e2f3a4b5c")

// browserHolds is this node's book of the holds of its seats' browsers
// (control.HoldBook): each hold that ended is published as its turn's
// agent_turn_browser_held, under the run's identity its record holds; a run
// whose record is gone is named by the turn and seat its job was opened for.
type browserHolds struct {
	records sandbox.PendingReader
	pub     queue.Publisher
}

func (b browserHolds) Published(ctx context.Context, h control.Held) error {
	run, found := sandbox.PendingRun{}, false
	if b.records != nil {
		var err error
		if run, found, err = b.records.Get(ctx, h.Turn); err != nil {
			return fmt.Errorf("engine: reading run %s's record to trace a hold of its browser: %w", h.Turn, err)
		}
	}
	ident := identityOfRun(run)
	if !found {
		ident.turn.TurnID, ident.turn.AgentHandle = h.Turn, h.Seat
	}
	t := h.Tenure
	held := types.AgentTurnBrowserHeld{Agent: ident.turn.Agent, AgentHandle: ident.turn.AgentHandle,
		RoleName: ident.turn.Role, TurnID: ident.turn.TurnID, WorkKey: ident.turn.WorkKey,
		LaunchID: h.Launch.String(), Epoch: t.Epoch, Person: t.Holder.Seat, From: t.TakenAt.UTC(),
		To: t.EndedAt.UTC(), EndedBy: t.EndedBy, ArmedAt: h.ArmedAt, AgentHeldOff: h.HeldOff,
		Origins: []string{}, TabsOpened: []browser.ReportedTab{}, TabsClosed: []browser.ReportedTab{}}
	if r := h.Report; r != nil {
		held.BoxReport, held.ModelRefused, held.Cut, held.TabsMore, held.Hubs = true, r.ModelRefused, r.Cut, r.More,
			r.Hubs
		held.Origins = append(held.Origins, r.Origins...)
		held.TabsOpened = append(held.TabsOpened, r.TabsOpened...)
		held.TabsClosed = append(held.TabsClosed, r.TabsClosed...)
	}
	ev := events.New(held, ident.trace)
	ev.ID = uuid.NewSHA1(browserHeldNamespace, []byte(h.Turn+"/"+h.Launch.String()+"/"+strconv.FormatInt(t.Epoch, 10)))
	ev.Timestamp = held.To
	ev.Source = held.RoleName
	return b.pub.Publish(ctx, topics.Event(ev.Type), ev)
}
