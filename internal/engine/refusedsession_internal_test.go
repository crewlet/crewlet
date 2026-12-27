package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// endedOn is what the runner of the harness named makes of a job that continued
// session, printed stream, and exited 1.
func endedOn(ctx context.Context, t *testing.T, name, session, stream string) sandbox.Result {
	t.Helper()
	runner, output := executor.NewHermes(), executor.Hermes{}.Output
	if name == executor.AntigravityCLIName {
		runner, output = executor.NewAntigravityCLI(), executor.AntigravityCLI{}.Output
	}
	box := sandbox.NewFakeSandbox("ended")
	p := executor.PathsFor(box)
	box.Put(output(p).Stdout, stream)
	box.Put(p.ExitCode(), "1")
	box.Put(p.SessionAsked(), "asked\n")
	box.Put(p.SessionRecord(), "id "+session+"\ncontinued yes\nwhy \nrelease 1.1.1\n")
	res, err := runner.Collect(ctx, box, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return res
}

// collectedResponse is what the record of the job launched as launch holds as its answer.
func collectedResponse(t *testing.T, e *Engine, launch string) string {
	t.Helper()
	q, ok := e.backends.Queue.(*memory.Queue)
	if !ok {
		t.Fatal("the engine's queue is not the in-memory one whose history the case reads")
	}
	for _, ev := range q.History() {
		if got, ok := events.DataAs[*types.ExecutorCollected](ev); ok && got.LaunchID == launch {
			return got.Response
		}
	}
	t.Fatalf("no record of job %s's collection was published", launch)
	return ""
}

// A SESSION ITS HARNESS WILL NOT GO ON IN COSTS THE AGENT NO MORE THAN THAT
// SESSION, end to end: the turn before ended well, and this one's run is refused
// the session it continues, in the harness's own printed words. The round goes on
// at once in a fresh one where that refusal is known: one for good retires the
// session, one a person can undo sets it aside. One nobody listed does so the second
// time in a row, and the first alone fails its turn. A run not known to have sent no
// request says nothing of its session.
//
// Mutation: keep the refusal's words as the run's answer, take any run that ended on
// words for one that did not start, or retire where the refusal can be undone, and a
// row goes red.
func TestAnAgentGoesOnWhereItsHarnessRefusesTheSession(t *testing.T) {
	t.Parallel()
	recorded := func(release, name string) string {
		raw, err := os.ReadFile(filepath.Join("..", "sandbox", "executor", "testdata", "hermes", release, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const unlisted = "This session cannot be opened.\n\nDetails: another_reason"
	said, err := json.Marshal(unlisted)
	if err != nil {
		t.Fatal(err)
	}
	hermes := `{"type":"system","subtype":"init"}` + "\n" + `{"type":"result","exit_code":1,"text":` + string(said) +
		`,"error":` + string(said) + "}\n"
	antigravity := `{"event":"result","result":{"status":"ERROR","response":"","error":` + string(said) +
		`,"num_turns":0,"finished_reason":"error"}}` + "\n"
	told := map[executorkeep.Loss]string{
		executorkeep.LossResumeRefused:   "its harness could not resume that session",
		executorkeep.LossResumeUnstarted: "that session could not be opened",
	}
	const none = `{"type":"crewlet.no_request_sent"}` + "\n"
	for name, tc := range map[string]struct {
		harness, stream string
		// before is how many runs in a row could not start in the session already.
		before int
		loss   executorkeep.Loss
		asked  bool
	}{
		"Hermes, a key gone":                  {executor.HermesName, recorded("0.23.3", "stream-key-gone.jsonl") + none, 0, executorkeep.LossResumeUnstarted, false},
		"Hermes, the same on a newer release": {executor.HermesName, recorded("1.1.1", "stream-key-gone.jsonl") + none, 0, executorkeep.LossResumeUnstarted, false},
		"Hermes, refused for good":            {executor.HermesName, recorded("0.23.3", "stream-resume-refused.jsonl"), 0, executorkeep.LossResumeRefused, false},
		"Hermes, unlisted, the first":         {executor.HermesName, hermes + none, 0, "", false},
		"Hermes, unlisted, the second":        {executor.HermesName, hermes + none, 1, executorkeep.LossResumeUnstarted, false},
		"Hermes, not known unasked":           {executor.HermesName, hermes, 1, "", true},
		"Antigravity CLI, the first":          {executor.AntigravityCLIName, antigravity, 0, "", false},
		"Antigravity CLI, the second":         {executor.AntigravityCLIName, antigravity, 1, executorkeep.LossResumeUnstarted, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := spendingEngine(t)
			c := e.Company()
			seat := c.Org.Roles[0]
			seat.LLM = seat.LLM[:1]
			c.Models = runnableOn(t, tc.harness, []phase.Entry{{Key: "only", Provider: billingModel()}}, seat)
			works := modelPlayer(t, billingRun)
			const turn = "run-refused"
			var session string // the one the next job is refused, "" for a job that works
			rig := rigRuns(t, e, func(ctx context.Context, req sandbox.RunRequest) sandbox.Result {
				if session == "" {
					return works(ctx, req)
				}
				refused := session
				session = ""
				return endedOn(ctx, t, tc.harness, refused, tc.stream)
			})
			runToItsEnd(t, e, rig, Request{Handle: "swe", WorkKey: "wk-1", RunID: "run-before", WorkSince: time.Now().UTC()})

			res, err := e.runTurn(t.Context(), Request{Handle: "swe", WorkKey: "wk-1", RunID: turn, WorkSince: time.Now().UTC()})
			if err != nil || !res.Suspended {
				t.Fatalf("runTurn = %+v, %v; want the turn parked on its executor's run", res, err)
			}
			row, pending := rig.row(t, turn), e.sandbox.Load().pending
			session = row.SessionID
			if session == "" {
				t.Fatal("the row names no session its job ran in")
			}
			if tc.before > 0 {
				if err := pending.MarkUnstarted(t.Context(), turn, sandbox.UnstartedMark{Launch: "the run before",
					Unstarted: executorkeep.Unstarted{Session: session, Times: tc.before}}); err != nil {
					t.Fatalf("MarkUnstarted: %v", err)
				}
			}
			if err := rig.collect(t, turn); err != nil {
				t.Fatalf("collecting the refused run: %v", err)
			}
			if said := collectedResponse(t, e, row.LaunchID); (said != "") != tc.asked {
				t.Errorf("the refused run's record answers %q, want an answer only of a run its model was asked in", said)
			}
			started := rig.runners[tc.harness].Started()
			if tc.loss == "" {
				if len(started) != 2 {
					t.Fatalf("%d jobs were started, want the turn before's and the one that failed", len(started))
				}
				return
			}
			last := started[len(started)-1]
			if len(started) != 3 || last.Resume != "" || !strings.Contains(last.Brief, told[tc.loss]) {
				t.Fatalf("%d jobs were started, the last continuing %q on a brief that does not say %q:\n%s",
					len(started), last.Resume, told[tc.loss], last.Brief)
			}
			spent := rig.row(t, turn).SpentSessions
			if retired := len(spent) == 1 && spent[0].Session == row.SessionID && spent[0].Loss == tc.loss; retired !=
				(tc.loss == executorkeep.LossResumeRefused) {
				t.Errorf("the round goes on having retired %+v, want the session itself where its refusal is for good", spent)
			}
			if err := rig.collect(t, turn); err != nil {
				t.Fatalf("collecting the fresh run: %v", err)
			}
			if again := rig.runners[tc.harness].Started(); len(again) != 3 {
				t.Errorf("%d jobs were started, want the fresh one the last", len(again))
			}
		})
	}
}
