package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/slack"
)

// WHO ASKED FOR A TURN'S WORK, AND FOR WHAT, IS WRITTEN DOWN WHEN IT BEGINS, with what they had said
// before in the thread that woke it and what the agent had proposed there. Every later part of the
// turn goes by the same words: it is woken by its run, on whichever node, and reads neither again.
//
// Mutation: leave the thread out when the turn begins, or the words out of its park or its resume.
func TestATurnKeepsWhoAskedForItsWorkAndForWhat(t *testing.T) {
	t.Parallel()
	e := threadedEngine(t, []map[string]string{
		{"user": "U0ANA", "ts": "1.0", "text": "Order forty rungs from Tom."},
		{"user": "U0LENA", "ts": "1.03", "text": "He takes 12 EUR each."},
		{"user": "U0BOT", "ts": "1.05", "text": "I would write that we pay 12 EUR each. Shall I?"},
		{"user": "U0ANA", "ts": "1.2", "text": "Yes, send it to him."},
	})
	company := e.Company()
	company.Config.TurnEngine.DelegationDepthLimit = 3
	company.Org.Roles = append(company.Org.Roles, &org.Role{Name: "Ana", DeclaredHandle: "ana", Kind: org.KindHuman})
	company.Models = runnableOn(t, executor.ClaudeCodeName, []phase.Entry{{Key: "only", Provider: refusingProvider{}}}, company.Org.Roles[0])
	e.notify.registry = notify.NewRegistry(company.Org, nil)
	if err := e.notify.registry.Register(slack.Backend, "U0ANA", "ana"); err != nil {
		t.Fatal(err)
	}
	rig := rigRuns(t, e, nil)
	wake := events.New(types.ExternalNotification{NotificationSource: slack.Backend, SourceEventType: "message", Sender: "U0ANA", Body: "Yes, send it to him.",
		Metadata: map[string]string{notify.TransportField: slack.Backend, "channel": "C0ENG", "thread_ts": "1.0", "ts": "1.2", "channel_type": "channel"}},
		events.TraceContext{})
	wake.Source = "notify." + slack.Backend
	res, err := e.runTurn(t.Context(), Request{Handle: "swe", WorkKey: "wk-asked", WorkSince: time.Now().UTC(), RunID: "run-asked", Events: []*events.Event{wake}})
	if err != nil || !res.Suspended {
		t.Fatalf("runTurn = %+v, %v; the turn did not park, so this asserts nothing", res, err)
	}
	row := rig.row(t, "run-asked")
	state, ok, err := execstate.Decode(row.ExecuteState)
	if err != nil || !ok {
		t.Fatalf("decode the suspension: ok=%v err=%v", ok, err)
	}
	want := types.TurnAsked{Asked: types.Asked{
		Order:    "ana, one of the company's people, in chat: Order forty rungs from Tom.\n\nYes, send it to him.",
		Proposed: "I would write that we pay 12 EUR each. Shall I?"}, Others: "U0LENA: He takes 12 EUR each."}
	if state.Asked != want {
		t.Errorf("the turn parks\n%+v\nwant\n%+v", state.Asked, want)
	}
	tel, err := e.describeResume(t.Context(), company, resumeInput{Run: row, State: state,
		Turn: resumedTurn(row, company.Org.AgentSeatByHandle("swe"), company.Org, turnctx.NewHolds(row.CodeHolds))})
	if err != nil {
		t.Fatalf("describeResume: %v", err)
	}
	if got := tel.runnerTurn(company, 0, nil, "task", turn.Reply{}, nil).Context.Asked; got != want {
		t.Errorf("the turn goes on with\n%+v\nwant\n%+v", got, want)
	}
}
