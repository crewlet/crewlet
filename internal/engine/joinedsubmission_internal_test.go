package engine

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/slack"
)

// servesWaiting has a hook of run-1's job take the items waiting on its record, and
// answers the take: served, and read by nothing yet.
func (r *routerRig) servesWaiting(t *testing.T, items int) string {
	t.Helper()
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, items)
	return takeOf(t, box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall()))
}

// A RUN AT WORK IS HELD TO EVERY MESSAGE IT WAS HANDED ([runSteers.joinedTo]): one its
// session shows read, and one served whose read it has not shown yet, for its model may
// be answering it. Never one that still waits, which a turn of its own answers if the run
// ends first, nor one the run handed back. So whatever its turn owes for them once it has
// ended ([runSteers.turnReply]), the run was held to while it could answer.
//
// Mutations: leave out a message served and not shown read; count one that waits; keep
// one handed back; or read the record once and not at each submission.
func TestARunIsHeldToEveryMessageItWasHanded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	joined := r.runs.joinedTo("run-1")
	held := func(when string, want ...string) {
		t.Helper()
		wakes, err := joined(ctx)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		var got []string
		for _, w := range wakes {
			got = append(got, w.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s, the run is held to %v, want %v", when, got, want)
		}
	}
	files := func(seat, surface string, seq uint64) string {
		t.Helper()
		ev := r.publish(t, seat, "chat:C1", "and this too, please", seq, true)
		r.fileWakeAs(t, ev, seat, steer.RelationColleague, turn.ToolReply(surface))
		return ev.ID.String()
	}
	shownRead := func(take string) {
		t.Helper()
		if _, err := r.store.SettleHook(ctx, "run-1",
			sandbox.HookSettle{Launch: r.job, Held: []string{take}}); err != nil {
			t.Fatal(err)
		}
	}
	owes := func() turn.Reply { return parkedReply(t, r.runs, mustRow(t, r.store, "run-1")) }

	held("with nothing filed")
	first := files("lead", "chatlet", 7)
	held("while a message waits")
	take := r.servesWaiting(t, 1)
	held("served one its session has not shown", first)
	shownRead(take)
	held("having read it", first)
	if got := owes(); !got.Equal(turn.ToolReply("chatlet")) {
		t.Errorf("a turn whose run read it owes %v, want its answer", got)
	}

	second := files("ceo", "slack", 8)
	held("while another waits", first)
	take = r.servesWaiting(t, 1)
	held("served both", first, second)
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{first}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	held("having handed one back", second)
	shownRead(take)
	if got := owes(); !got.Equal(turn.ToolReply("slack")) {
		t.Errorf("a turn whose run handed one of two back owes %v, want the other's answer alone", got)
	}

	if wakes, err := r.runs.joinedTo("no-such-run")(ctx); err != nil || len(wakes) != 0 {
		t.Errorf("a run with no record is held to %v (%v), want nothing", wakes, err)
	}
	unread, _ := steersOver(t, steerRing, failingStore{PendingStore: r.store, reads: true})
	if wakes, err := unread.joinedTo("run-1")(ctx); err == nil {
		t.Errorf("a record that could not be read is answered %v, want the failure", wakes)
	}
}

// joinedRun is a turn nobody waits on (run-1), parked on its executor's run, which a case
// plays over the run's own bridge: every call and every submission is the case's.
type joinedRun struct {
	e     *Engine
	rig   *runRig
	model *reviewWatch

	// dial is the address the run dials once its node restarted under it, "" for
	// the one it was launched with.
	dial string
}

// played is what a case's run does over its bridge: a tool's call, and the hook after a
// batch of its calls, which hands it what waits.
type played struct {
	call func(tool, args string) (string, bool)
	hook func() string
}

func parkJoinedRun(t *testing.T, play func(run played)) *joinedRun {
	t.Helper()
	j := &joinedRun{model: &reviewWatch{}}
	j.e, _ = indicatingWith(t, notify.StatusAlways, j.model)
	steerable(t, j.e)
	j.e.runSteers.claimingIn(ledgerstore.NewMemoryCompletions())
	company := j.e.Company()
	company.HandBackTool = builtin.NewHandBack(runHandBacks{engine: j.e})
	company.Config.TurnEngine.MaxIterations = 2
	client := httpxtest.Pool(t)
	j.rig = rigRuns(t, j.e, func(ctx context.Context, req sandbox.RunRequest) sandbox.Result {
		endpoint := cmp.Or(j.dial, req.MCPServers[config.ToolServerName].URL)
		session, err := mcp.NewClient(&mcp.Implementation{Name: "claude-code", Version: "1"}, nil).
			Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client}, nil)
		if err != nil {
			return sandbox.Result{Error: "connecting to the bridge: " + err.Error()}
		}
		defer func() { _ = session.Close() }()
		play(played{
			call: func(tool, args string) (string, bool) {
				return callBridged(ctx, session, llmtest.Call{Name: tool, Args: args})
			},
			hook: func() string {
				got, err := batchTake(ctx, session)
				if err != nil {
					return "the hook failed: " + err.Error()
				}
				return got
			},
		})
		return sandbox.Result{Success: true, Text: "that is all"}
	})
	return j
}

// joins files on run-1's job a message about its work whose writer waits for an answer on
// chat, as the router files one.
func (j *joinedRun) joins(t *testing.T, id string) {
	t.Helper()
	w := wakeAbout(id, "use staging, not production")
	w.Owes = turn.ToolReply(slack.Backend).String()
	if err := j.e.runSteers.fileWake(t.Context(), "run-1", j.rig.row(t, "run-1").LaunchID, w); err != nil {
		t.Fatalf("filing the message: %v", err)
	}
}

// executed is the record of each round of run-1's executor, in order.
func (j *joinedRun) executed() []types.AgentPhaseCompleted {
	var out []types.AgentPhaseCompleted
	for _, ev := range j.e.backends.Queue.(*memory.Queue).History() {
		if done, ok := events.DataAs[*types.AgentPhaseCompleted](ev); ok && done.Phase == types.PhaseExecute {
			out = append(out, *done)
		}
	}
	return out
}

const (
	declines = `{"outcome":"no_action","summary":"nothing here is this seat's to do"}`
	handsW1  = `{"messages":["w-1"]}`
)

// A MESSAGE THAT JOINED A RUN IS ANSWERED BEFORE ITS SUBMISSION IS TAKEN, through the
// whole turn: a no_action, which the turn itself may end with, is refused naming the
// message somebody waits on, and stands once the run has handed that message back, the
// turn ending as it said. The same after the run's node restarted and serves it again,
// for a message it read before that.
//
// Mutations: open the run's tool with no read of what joined it, at its launch or as its
// node serves it again; or hold a run served again to what it had read by then, and the
// hand-back frees it of nothing.
func TestAMessageThatJoinedARunIsAnsweredBeforeItsSubmissionIsTaken(t *testing.T) {
	t.Parallel()
	for name, restarted := range map[string]bool{"as launched": false, "served again after a restart": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var handed, refused, back, taken string
			var wasRefused, backFailed, takenFailed bool
			var j *joinedRun
			j = parkJoinedRun(t, func(run played) {
				if !restarted {
					j.joins(t, "w-1")
					handed = run.hook()
				}
				refused, wasRefused = run.call(runner.SubmitWorkTool, declines)
				back, backFailed = run.call(builtin.HandBackTool, handsW1)
				taken, takenFailed = run.call(runner.SubmitWorkTool, declines)
			})
			endpoint := parkOnARun(t, j.e, j.rig, "run-1")
			if restarted {
				j.joins(t, "w-1")
				row := j.rig.row(t, "run-1")
				before := j.e.runSteers.inbox(identityOfRun(row), 1, row.Harness)
				before.Bind(t.Context(), row.LaunchID, provenance.NewBoundary())
				viewHolds(t, before, 1)
				handed = before.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall())
				before.Close()
				if _, err := j.e.sandbox.Load().pending.SettleHook(t.Context(), "run-1",
					sandbox.HookSettle{Launch: row.LaunchID, Held: []string{takeOf(t, handed)}}); err != nil {
					t.Fatal(err)
				}
				j.dial = restartBridge(t, j.e, endpoint)
				j.e.reopenAgentRun(t.Context(), j.rig.row(t, "run-1"))
			}
			if err := j.rig.collect(t, "run-1"); err != nil {
				t.Fatalf("collect: %v", err)
			}
			eventually(t, "the run's record to go with its turn", func() bool {
				_, found, err := j.e.sandbox.Load().pending.Get(t.Context(), "run-1")
				return err == nil && !found
			})

			if !strings.Contains(handed, "use staging, not production") {
				t.Fatalf("the run was handed %q, want the message, or this asserts nothing", handed)
			}
			if !wasRefused || !strings.Contains(refused, "w-1") || !strings.Contains(refused, "bob") {
				t.Errorf("a no_action over an unanswered message was answered %q (failed: %v), want it refused "+
					"naming the message and who wrote it", refused, wasRefused)
			}
			if backFailed || takenFailed {
				t.Errorf("the message was handed back with %q, and the submission after it answered %q, "+
					"want both taken", back, taken)
			}
			if got := j.executed(); len(got) != 1 || got[0].Decision != string(turn.OutcomeNoAction) || got[0].RescueFired {
				t.Errorf("the turn's rounds are recorded %+v, want one, ended by its no_action", got)
			}
		})
	}
}

// A SUBMISSION MADE BEFORE A MESSAGE JOINED IS COLLECTED AS IT WAS TAKEN: the message the
// run read after it is owed by the turn, which goes another round for it, and the round
// that ended is recorded with the outcome and the words the run submitted, never as one
// that said nothing.
//
// Mutation: hold the collected submission to what the turn owes by then, and the round
// is recorded incomplete with its report lost.
func TestASubmissionMadeBeforeAMessageJoinedIsCollected(t *testing.T) {
	t.Parallel()
	var taken, handed string
	var takenFailed bool
	var j *joinedRun
	j = parkJoinedRun(t, func(run played) {
		taken, takenFailed = run.call(runner.SubmitWorkTool, declines)
		j.joins(t, "w-1")
		handed = run.hook()
	})
	parkOnARun(t, j.e, j.rig, "run-1")
	j.rig.runners[j.rig.row(t, "run-1").Harness].MainThread = showsEveryTake
	if err := j.rig.collect(t, "run-1"); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if takenFailed || !strings.Contains(handed, "use staging, not production") {
		t.Fatalf("the run's submission was answered %q and it was handed %q after, want the submission taken "+
			"and then the message, or this asserts nothing", taken, handed)
	}
	if got := j.executed(); len(got) != 1 || got[0].Decision != string(turn.OutcomeNoAction) || got[0].RescueFired {
		t.Fatalf("the round is recorded %+v, want it ended by the no_action its run submitted", got)
	}
	started := j.rig.started()
	if len(started) != 2 {
		t.Fatalf("%d runs were started, want another for the message the first left unanswered", len(started))
	}
	owed := turn.Check(turn.Work{Outcome: turn.OutcomeNoAction}, nil, turn.ToolReply(slack.Backend), turn.Surface{})
	for _, want := range []string{owed.Correction, "nothing here is this seat's to do"} {
		if want == "" || !strings.Contains(started[1].Brief, want) {
			t.Errorf("the next run's brief lacks %q:\n%s", want, started[1].Brief)
		}
	}
}
