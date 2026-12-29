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
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// browserHeldNamespace derives a traced hold's event id from its turn, launch
// and epoch, one tenure of one job's browser, so a trace published again, by
// this node or the next to hold the seat, is one row.
var browserHeldNamespace = uuid.MustParse("5b8e1c3a-9d2f-5e4b-8a7c-6d1e2f3a4b5c")

// browserHolds is this node's book of the holds of its seats' browsers
// (control.HoldBook): each hold is kept on its run's record, open from its
// take and completed at its end, a hand-back's with the person's result, and
// each that ended is published as its turn's agent_turn_browser_held, with
// their result and note, under the run's identity its record holds; a run
// whose record is gone is named by the turn and seat its job was opened for.
// A node with no fleet record keeps no hold on any.
type browserHolds struct {
	records holdRecords
	pub     queue.Publisher
}

// holdRecords is the run records a node's book reads a hold's run from and
// keeps its holds on: the fleet's (sandbox.CoordStore).
type holdRecords interface {
	Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error)
	RecordBrowserHold(ctx context.Context, turnID string, hold sandbox.BrowserHold) (bool, error)
}

// Opened puts h's tenure, live, on its run's record.
func (b browserHolds) Opened(ctx context.Context, h control.Held) error { return b.record(ctx, h) }

// Ended completes h's tenure on its run's record as it ended.
func (b browserHolds) Ended(ctx context.Context, h control.Held) error { return b.record(ctx, h) }

// record writes h on its run's record as its tenure stands: a record that is
// gone, ending, or whose round left h's job behind takes none, which is no
// failure.
func (b browserHolds) record(ctx context.Context, h control.Held) error {
	if b.records == nil {
		return nil
	}
	t := h.Tenure
	hold := sandbox.BrowserHold{Launch: h.Launch.String(), Epoch: t.Epoch, Seat: t.Holder.Seat, From: t.TakenAt}
	if t.Ended() {
		hold.To, hold.EndedBy, hold.Result = t.EndedAt, t.EndedBy, h.Result
	}
	if _, err := b.records.RecordBrowserHold(ctx, h.Turn, hold); err != nil {
		return fmt.Errorf("engine: keeping a hold of run %s's browser on its record: %w", h.Turn, err)
	}
	return nil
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
	if !found { // so nobody can tell what its turn held, and the note and the tabs' titles go as if it held some
		ident.turn.TurnID, ident.turn.AgentHandle, ident.emails = h.Turn, h.Seat, executorkeep.EmailOfMany
	}
	t := h.Tenure
	held := types.AgentTurnBrowserHeld{Agent: ident.turn.Agent, AgentHandle: ident.turn.AgentHandle,
		RoleName: ident.turn.Role, TurnID: ident.turn.TurnID, WorkKey: ident.turn.WorkKey,
		LaunchID: h.Launch.String(), Epoch: t.Epoch, Person: t.Holder.Seat, From: t.TakenAt.UTC(),
		To: t.EndedAt.UTC(), EndedBy: t.EndedBy, Result: h.Result, Note: h.Note, ArmedAt: h.ArmedAt,
		AgentHeldOff: h.HeldOff, Origins: []string{}, TabsOpened: []browser.ReportedTab{},
		TabsClosed: []browser.ReportedTab{}, Latency: h.Latency}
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
	ev.Source, ev.Emails = held.RoleName, ident.emails
	return b.pub.Publish(ctx, topics.Event(ev.Type), ev)
}
