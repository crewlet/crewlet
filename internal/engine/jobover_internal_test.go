package engine

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// ONCE A JOB IS OVER ITS BOX HAS NO TOOLS, on any node, whatever becomes of its
// completion. These cases ask as a box does, over HTTP with the token its job
// was launched with.

// toolsStatus is the status a box's request for its tools at endpoint is answered with.
func toolsStatus(t *testing.T, endpoint string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatalf("a request to %s: %v", endpoint, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := httpxtest.Pool(t).Do(req)
	if err != nil {
		t.Fatalf("the box's request: %v", err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// heldResume is a gate that lets no resume start until its test opens it: it
// refuses each with refusal, or, with none, keeps it waiting for a turn slot, as
// a node at its cap does. asked has one entry for each resume it held up.
type heldResume struct {
	refusal *sandbox.Refusal
	asked   chan struct{}
	open    chan struct{}
}

func (h *heldResume) wrap(next sandbox.TurnGate) sandbox.TurnGate {
	return func(ctx context.Context, handle, conversation string, route sandbox.ResumeRoute) (
		context.Context, func(), error) {

		select {
		case <-h.open:
			return next(ctx, handle, conversation, route)
		default:
		}
		select {
		case h.asked <- struct{}{}:
		default:
		}
		if h.refusal != nil {
			return nil, nil, &sandbox.TurnRefused{Refusal: *h.refusal}
		}
		select {
		case <-h.open:
			return next(ctx, handle, conversation, route)
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

// leaseOf is the seat's lease row's run is held under.
func leaseOf(row sandbox.PendingRun) sandbox.Fence {
	return sandbox.Fence{Owner: row.Owner, Epoch: row.OwnerEpoch}
}

// A FINISHED JOB'S TOOLS CLOSE BEFORE ITS TURN MAY RESUME. Its completion can
// wait, for a turn slot on a full node or for as long as its seat may start no
// turn, and nothing of the job is left meanwhile to call a tool. The completion
// is still collected once its turn may start, with the whole of its result.
//
// Mutation: close the job's tools in the collection alone
// ([sandbox.CoordinatorOptions.Ended]), and every case answers the old token
// while the completion waits.
func TestAFinishedJobsToolsCloseBeforeItsTurnMayResume(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]*sandbox.Refusal{
		"the node has no turn slot free":     nil,
		"the seat is at its models' limit":   {Condition: waitProvider, Reason: "provider limit"},
		"the seat is paused on its failures": {Condition: waitPause, Reason: "paused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, served := spendingEngine(t)
			gate := &heldResume{refusal: refusal, asked: make(chan struct{}, 1), open: make(chan struct{})}
			e.resumeGate = gate.wrap
			rig := rigRuns(t, e, modelPlayer(t, billingRun))
			res, err := e.runTurn(t.Context(), Request{
				Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
				Events: []*events.Event{taskWake("task-9", "ENG-9")},
			})
			if err != nil || !res.Suspended {
				t.Fatalf("runTurn = %+v, %v; want the turn parked on its executor's run", res, err)
			}
			endpoint := rig.started()[0].MCPServers[config.ToolServerName].URL
			completion, ev := rig.finished(t, "run-1")
			if got := toolsStatus(t, endpoint); got == http.StatusUnauthorized {
				t.Fatalf("the control: the running job's box is answered %d, so this asserts nothing", got)
			}

			coordinator := e.sandbox.Load().coordinator
			resumed := make(chan error, 1)
			go func() { resumed <- coordinator.OnCompleted(t.Context(), completion, ev) }()
			<-gate.asked
			if got := toolsStatus(t, endpoint); got != http.StatusUnauthorized {
				t.Errorf("the finished job's box is answered %d while its completion waits, want %d",
					got, http.StatusUnauthorized)
			}

			close(gate.open)
			err = <-resumed
			if refusal != nil {
				if !errors.Is(err, sandbox.ErrResumeUnavailable) {
					t.Fatalf("the refused completion answered %v, want it handed back", err)
				}
				err = rig.collect(t, "run-1")
			}
			if err != nil {
				t.Fatalf("collecting the completion once its turn may start: %v", err)
			}
			turns, _ := served.recorded()
			spent := 0
			for _, turn := range turns {
				spent += turn.Spend.Input
			}
			if spent != 2*billedInput {
				t.Errorf("the turn charged %d input tokens, want the run's and its review's %d", spent,
					2*billedInput)
			}
		})
	}
}

// A JOB ITS RECORD SAYS IS OVER IS NOT SERVED ITS TOOLS AGAIN by the node that
// takes its run over. The run's row reads running while its turn waits to go on,
// as it does for a job at work, so the takeover asks what the row says of the
// job; and a job given up with its box out of reach, which may be at work, is
// served again though its collection failed.
//
// Mutation: drop any arm of [sandbox.PendingRun.ToolsOver], or its check from
// reopenAgentRun, and that case's box is answered again; count a failed
// collection as an arm, and the job given up is refused.
func TestAJobItsRecordSaysIsOverIsNotServedAgain(t *testing.T) {
	t.Parallel()
	claim := func(t *testing.T, pending sandbox.PendingStore, row sandbox.PendingRun) sandbox.PendingRun {
		t.Helper()
		claimed, won, err := pending.ClaimForResume(t.Context(), row.TurnID,
			sandbox.Tail{Launch: row.LaunchID, From: []string{sandbox.StatusRunning}}, leaseOf(row))
		if err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		return claimed
	}
	failed := func(seenOver bool) func(*testing.T, sandbox.PendingStore, sandbox.PendingRun) (bool, error) {
		return func(t *testing.T, pending sandbox.PendingStore, row sandbox.PendingRun) (bool, error) {
			claimed := claim(t, pending, row)
			return pending.ReleaseClaim(t.Context(), row.TurnID, sandbox.Release{Launch: row.LaunchID,
				To: claimed.ClaimedFrom, Fence: leaseOf(row), CollectFailedAt: time.Now().UTC(), SeenOver: seenOver})
		}
	}
	const givenUp = "given up unreached, its collection failed"
	for name, over := range map[string]func(*testing.T, sandbox.PendingStore, sandbox.PendingRun) (bool, error){
		givenUp:                            failed(false),
		"seen over, its collection failed": failed(true),
		"collected, its resume held for the seat's budget": func(t *testing.T, pending sandbox.PendingStore, row sandbox.PendingRun) (bool, error) {
			claimed := claim(t, pending, row)
			return pending.ReleaseClaim(t.Context(), row.TurnID, sandbox.Release{Launch: row.LaunchID,
				To: claimed.ClaimedFrom, Fence: leaseOf(row), Collected: true, CollectedAt: time.Now().UTC(),
				Hold: &sandbox.Refusal{Condition: waitBudget}})
		},
		"collected, its resume to be tried again": func(t *testing.T, pending sandbox.PendingStore, row sandbox.PendingRun) (bool, error) {
			claimed := claim(t, pending, row)
			return pending.ReleaseClaim(t.Context(), row.TurnID, sandbox.Release{Launch: row.LaunchID,
				To: claimed.ClaimedFrom, Fence: leaseOf(row), Collected: true, CollectedAt: time.Now().UTC()})
		},
		"its completion refused and owed": func(t *testing.T, pending sandbox.PendingStore, row sandbox.PendingRun) (bool, error) {
			return pending.OweRefusal(t.Context(), row.TurnID, row.LaunchID,
				sandbox.OwedRefusal{Condition: waitProvider, Since: time.Now().UTC()}, leaseOf(row))
		},
		"ended at its turn cap": func(t *testing.T, pending sandbox.PendingStore, row sandbox.PendingRun) (bool, error) {
			return pending.MarkEndedAtTurnCap(t.Context(), row.TurnID, row.LaunchID)
		},
		"its answer ready, its harness's own passes running": func(t *testing.T, pending sandbox.PendingStore, row sandbox.PendingRun) (bool, error) {
			_, marked, err := pending.MarkFinishing(t.Context(), row.TurnID, row.LaunchID,
				[]sandbox.HarnessPass{sandbox.PassMemory}, time.Hour)
			return marked, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := launchRecoverable(t)
			run.restart()
			run.e.reopenAgentRun(t.Context(), run.row(t))
			if got := toolsStatus(t, run.endpoint); got == http.StatusUnauthorized {
				t.Fatalf("the control: the box of a job at work is answered %d after the restart, so this "+
					"asserts nothing", got)
			}

			if wrote, err := over(t, run.e.sandbox.Load().pending, run.row(t)); err != nil || !wrote {
				t.Fatalf("recording the job as over: %v, %v", wrote, err)
			}
			row := run.row(t)
			if row.Status != sandbox.StatusRunning {
				t.Fatalf("the row is %s, want it running, as a job at work reads", row.Status)
			}
			run.restart()
			run.e.reopenAgentRun(t.Context(), row)

			if name == givenUp {
				if got := toolsStatus(t, run.endpoint); got == http.StatusUnauthorized {
					t.Errorf("the box of a job that may be at work is answered %d after a restart", got)
				}
				return
			}
			if got := toolsStatus(t, run.endpoint); got != http.StatusUnauthorized {
				t.Errorf("the box of a job that is over is answered %d after a restart, want %d", got,
					http.StatusUnauthorized)
			}
			if live := run.e.bridge.Live(); live != 0 {
				t.Errorf("the takeover opened %d sessions for a job that is over", live)
			}
		})
	}
}

// AN EARLIER JOB'S LATE COMPLETION LEAVES THE RUN'S NEXT JOB ITS TOOLS. A
// completion is delivered more than once, and a copy can arrive after the run was
// launched again under a token of its own: it closes the tools of the job it
// names, never those of the job working now.
//
// Mutation: close by the run ([mcpbridge.Bridge.Close]) where a completion
// arrives, and the working job's box is answered 401.
func TestALateCompletionLeavesTheNextJobItsTools(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	rig := rigRuns(t, e, modelPlayer(t, billingRun))
	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-late", RunID: "run-late", WorkSince: time.Now().UTC(),
	})
	if err != nil || !res.Suspended {
		t.Fatalf("runTurn = %+v, %v; want the turn parked on its executor's run", res, err)
	}
	// LOST WITH ITS HOST, its round is carried on in a job of its own.
	first := rig.row(t, "run-late")
	runner := rig.runners[first.Harness]
	runner.Lose(sandbox.Result{Text: "half way through the fix"})
	if marked, err := e.sandbox.Load().pending.MarkLost(t.Context(), "run-late", first.LaunchID,
		sandbox.JobLoss{Cause: sandbox.LossEngineRestarted, Node: first.LaunchNode}); err != nil || !marked {
		t.Fatalf("MarkLost = %v, %v", marked, err)
	}
	coordinator := e.sandbox.Load().coordinator
	completion, ev := completionOf(first)
	if err := coordinator.OnCompleted(t.Context(), completion, ev); err != nil {
		t.Fatalf("claiming the lost job: %v", err)
	}
	started := runner.Started()
	if len(started) != 2 {
		t.Fatalf("%d jobs were started, want the lost one and the one carrying its round on", len(started))
	}
	before := started[0].MCPServers[config.ToolServerName].URL
	now := started[1].MCPServers[config.ToolServerName].URL
	if before == now {
		t.Fatalf("the next job was handed the earlier one's endpoint %s", now)
	}

	if err := coordinator.OnCompleted(t.Context(), completion, ev); err != nil {
		t.Fatalf("the late copy of the first job's completion: %v", err)
	}
	if got := toolsStatus(t, before); got != http.StatusUnauthorized {
		t.Errorf("the lost job's box is answered %d, want %d", got, http.StatusUnauthorized)
	}
	if got := toolsStatus(t, now); got == http.StatusUnauthorized {
		t.Errorf("the working job's box is answered %d after an earlier job's completion came again", got)
	}
}
