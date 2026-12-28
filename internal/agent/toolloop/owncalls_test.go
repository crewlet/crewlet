package toolloop_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// The calls a harness makes to its OWN tools, where its record shows what they
// were answered ([llm.ServeOptions.RecordsAnswers]).

// aBuild is a command that the harness runs itself, which failed and said more than
// is kept of it.
func aBuild() llmtest.Call {
	return llmtest.Call{ID: "b", Name: "Bash", Args: `{"command":"make"}`, Native: true,
		Answer: &llm.CallAnswer{Text: "make: *** [all] Error 2 …", Bytes: 90_000, Failed: true}}
}

// executionOf is the record's call of id, and whether there is one.
func executionOf(res *toolloop.Result, id string) (toolloop.Execution, bool) {
	i := slices.IndexFunc(res.Executions, func(e toolloop.Execution) bool { return e.CallID == id })
	if i < 0 {
		return toolloop.Execution{}, false
	}
	return res.Executions[i], true
}

// A CALL THE HARNESS RAN ITSELF IS KEPT AS A CALL TO THE PHASE'S TOOLS IS: on the
// record with its own span, which is no part of the model's, and answered in the
// conversation, so whoever goes on with it knows what was done. A record that
// shows no answers cannot say how one ended, and neither holds it.
//
// Mutation: leave it out, keep one that no record answers, or time the model with it.
func TestACallTheHarnessRanItselfIsKept(t *testing.T) {
	t.Parallel()
	const delay, took = 15 * time.Millisecond, 30 * time.Millisecond
	for name, answers := range map[string]bool{"answers": true, "no answers": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := &clock{at: time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)}
			began := clk.now()
			writing := func() { clk.advance(delay) }
			prov := script(runOf(
				llmtest.Response{Text: "building", Writing: writing, Calls: []llmtest.Call{{ID: "r", Name: "read"}, aBuild()}},
				llmtest.Response{Text: "done", Writing: writing},
			))
			prov.RecordsAnswers = answers
			prov.Before = func(name string) {
				if name == "Bash" {
					clk.advance(took)
				}
			}
			res, err := run(t, toolloop.Config{Provider: prov, Surface: newSurface("read"), Now: clk.now})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if inv := res.Invocations; len(inv) != 1 || inv[0].Calls != 1 {
				t.Errorf("the run is counted as %+v, want one call to the phase's tools", inv)
			}
			got, kept := executionOf(res, "b")
			answer, answered := toolResults(res.Messages)["b"]
			if !answers {
				if kept || answered || len(dangling(res.Messages)) != 0 || res.Rounds[0].ToolCalls != 1 {
					t.Errorf("a call nobody can say the end of is on the record: %+v, %+v, round %+v", got, answer, res.Rounds[0])
				}
				return
			}
			if got.Round != 1 || got.Name != "Bash" || got.Args["command"] != "make" || !got.Failed ||
				got.Output != "make: *** [all] Error 2 …" || got.OutputBytes != 90_000 ||
				got.Origin != toolloop.OriginHarness || got.Source != toolloop.OriginHarness {
				t.Errorf("it is on the record as %+v", got)
			}
			if !got.StartedAt.Equal(began.Add(delay)) || got.Duration != took {
				t.Errorf("it ran from %v for %v, want from %v for %v", got.StartedAt, got.Duration, began.Add(delay), took)
			}
			if !answer.Failed || answer.Name != "Bash" || answer.Content != got.Output || len(dangling(res.Messages)) != 0 {
				t.Errorf("the conversation answers it %+v", answer)
			}
			if len(res.Rounds) != 2 || res.Rounds[0].ToolCalls != 2 || res.Rounds[1].Duration != delay {
				t.Errorf("rounds %+v, want the first with both its calls and the second only its model's %v", res.Rounds, delay)
			}
		})
	}
}

// A RUN ENDED FOR WHAT THE NEXT ONE READS LETS THE HARNESS'S OWN COMMAND FINISH, as it
// does a call to the phase's tools: killed half way, the command's work would be lost
// and its answer with it. It ends as that answer is shown, since the harness has the
// answer itself and goes on at once.
//
// Mutation: end the run while the command runs, or not until the harness goes on.
func TestARunsEndWaitsForTheHarnesssOwnCommand(t *testing.T) {
	t.Parallel()
	box := &stepBox{log: &stepLog{}}
	prov := hosted{Script: script(
		runOf(
			llmtest.Response{Writing: func() { box.offer("n-1", "the note") }, Calls: []llmtest.Call{{Name: "post"}, aBuild()}},
			llmtest.Response{Text: "asked again"},
		),
		runOf(says("done")),
	), host: make(chan llm.ToolHost, 1)}
	prov.RecordsAnswers = true
	var h llm.ToolHost
	prov.Before = func(name string) {
		if name != "Bash" {
			return
		}
		// Once post has been answered.
		h = <-prov.host
		select {
		case <-h.Done():
			t.Error("the run was ended while the harness's own command ran")
		default:
		}
	}
	prov.Runs[0].Responses[1].Writing = func() {
		select {
		case <-h.Done():
		case <-time.After(10 * time.Second): //fixedwait:liveness
			t.Error("the run went on past the answer it waited for")
		}
	}
	res, err := run(t, toolloop.Config{Provider: prov, Surface: newSurface("post"), Steer: box})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	seen := prov.Seen()
	if len(seen) != 2 || indexOf(seen[1].Messages, "the note") < 0 {
		t.Fatalf("%d runs, want the one the note ended and the one that read it", len(seen))
	}
	if answer := toolResults(seen[1].Messages)["b"]; answer.Content != aBuild().Answer.Text {
		t.Errorf("the next run was handed %+v for the command's answer", answer)
	}
	if got, ok := executionOf(res, "b"); !ok || got.Output != aBuild().Answer.Text {
		t.Errorf("the command is on the record as %+v", got)
	}
}

// A COMMAND THAT ITS RUN'S END CUT OFF IS SAID TO BE UNFINISHED, neither left out nor
// taken to have worked, nor to have failed by itself where the harness, told to go, ends it
// and records that: whoever goes on with the phase must look what it left. A parked phase
// leaves one call unanswered, and it is not this one.
//
// Mutations: leave a call without an answer out of the record, or unanswered; take what the
// harness records of its end, parked or stopped, for the command's; drop an answer that
// still came.
func TestACommandItsRunsEndCutOffIsUnfinished(t *testing.T) {
	t.Parallel()
	killed := &llm.CallAnswer{Text: "Exit code 143", Failed: true}
	for name, tc := range map[string]struct {
		answer  *llm.CallAnswer
		stopped bool
	}{
		"parked":                   {},
		"parked, its end told":     {answer: killed},
		"stopped, its end told":    {answer: killed, stopped: true},
		"parked, answered by then": {answer: &llm.CallAnswer{Text: "built"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			surf, fr := newSurface("propose_change"), &frames{}
			surf.detached["propose_change"] = true
			surf.results["propose_change"] = toolloop.ToolResult{Output: "proposed", Suspend: true}
			calls := []llmtest.Call{{ID: "b", Name: "Bash", Native: true, Answer: tc.answer}, {ID: "p", Name: "propose_change"}}
			if tc.stopped {
				calls = calls[:1]
			}
			prov := hosted{Script: script(runOf(llmtest.Response{Parallel: true, Calls: calls})), host: make(chan llm.ToolHost, 1)}
			prov.RecordsAnswers = true
			prov.Before = func(name string) {
				switch {
				case name != "Bash":
				case tc.stopped:
					stop()
				default:
					<-(<-prov.host).Done()
				}
			}
			res, err := toolloop.Run(ctx, toolloop.Config{Provider: prov, Surface: surf, Host: host(t), Messages: opening(),
				MaxRounds: 8, AllowSuspend: true, OnProgress: fr.on})
			if (err != nil) != tc.stopped {
				t.Fatalf("Run: %v", err)
			}
			last := fr.last()
			got, ok := executionOf(&last, "b")
			if tc.answer != nil && !tc.answer.Failed {
				if got.Output != tc.answer.Text || got.Failed || got.Origin != toolloop.OriginHarness {
					t.Errorf("the command that was answered is on the record as %+v", got)
				}
				return
			}
			if !ok || !got.Failed || !strings.Contains(got.Output, "Bash did not finish") || got.Source != toolloop.OriginHarness ||
				got.Origin != "" || !got.StartedAt.IsZero() || got.Duration != 0 {
				t.Errorf("the command is on the record as %+v, want one nobody answered and nothing timed", got)
			}
			if tc.stopped {
				return
			}
			if d := dangling(res.Messages); !res.Suspended || !slices.Equal(d, []string{"p"}) {
				t.Errorf("suspended %v with %v unanswered, want the proposal alone", res.Suspended, d)
			}
			if answer := toolResults(res.Messages)["b"]; !answer.Failed || answer.Content != got.Output {
				t.Errorf("the command is answered %+v", answer)
			}
		})
	}
}

// A COMMAND WHOSE HARNESS IS GONE RUNS NO MORE: the end that waited for it is taken, and
// the next run is told that it did not finish and is not seen to run it.
//
// Mutation: look for what runs among the calls of an earlier run too.
func TestACommandWhoseHarnessIsGoneRunsNoMore(t *testing.T) {
	t.Parallel()
	box, fr := &stepBox{log: &stepLog{}}, &frames{}
	command := aBuild()
	command.Answer = nil
	var next toolloop.Result
	prov := script(
		runOf(llmtest.Response{Writing: func() { box.offer("n-1", "the note") }, Calls: []llmtest.Call{command}}),
		runOf(llmtest.Response{Text: "done", Writing: func() { next = fr.last() }}),
	)
	prov.RecordsAnswers = true
	if _, err := run(t, toolloop.Config{Provider: prov, Surface: newSurface("read"), Steer: box, OnProgress: fr.on}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	seen := prov.Seen()
	if len(seen) != 2 || !strings.Contains(toolResults(seen[1].Messages)["b"].Content, "Bash did not finish") {
		t.Fatalf("%d runs, want a second one that is told the command did not finish", len(seen))
	}
	if len(next.Running) != 0 || len(next.Executions) != 1 {
		t.Errorf("in the next run a reader sees %+v run and %+v done", next.Running, next.Executions)
	}
}

// A HARNESS'S OWN COMMAND IS SEEN WHILE IT RUNS, as a call to the phase's tools is, and
// answered from then on: nothing else tells a turn that waits for one from a turn
// that hangs.
//
// Mutation: leave it out of what runs, or among it once it is answered.
func TestAHarnesssOwnCommandIsSeenWhileItRuns(t *testing.T) {
	t.Parallel()
	fr := &frames{}
	var during toolloop.Result
	prov := script(runOf(llmtest.Response{Text: "building", Calls: []llmtest.Call{aBuild()}}, says("done")))
	prov.RecordsAnswers = true
	prov.Before = func(string) { during = fr.last() }
	res, err := run(t, toolloop.Config{Provider: prov, Surface: newSurface("read"), OnProgress: fr.on})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(during.Running) != 1 || len(during.Executions) != 0 || during.RoundsUsed != 1 {
		t.Fatalf("while it ran a reader saw %+v run and %+v done in round %d, want it to run in round 1",
			during.Running, during.Executions, during.RoundsUsed)
	}
	if r := during.Running[0]; r.ID != "b" || r.Name != "Bash" || r.Round != 1 || r.Args["command"] != "make" ||
		r.StartedAt.IsZero() || r.StartedAt.Location() != time.UTC {
		t.Errorf("it was seen as %+v", r)
	}
	i := slices.IndexFunc(fr.list(), func(f toolloop.Result) bool { return len(f.Executions) == 1 })
	if i < 0 || len(fr.list()[i].Running) != 0 {
		t.Errorf("no frame showed it answered and no longer running")
	}
	if res.Running != nil {
		t.Errorf("a finished phase says that %+v runs", res.Running)
	}
}
