package executor_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// heldReportBody is a report as a box posts it to the hold route.
type heldReportBody struct {
	Work    []sandbox.HeldWork `json:"work"`
	Said    int                `json:"said"`
	Tells   bool               `json:"tells"`
	Working bool               `json:"working"`
	// Untold is of the harness whose own word of an end its runner keeps back.
	Untold []string `json:"untold"`
	// StepsLeft is a capped run's at rest.
	StepsLeft *int `json:"steps_left"`
}

// holdRoute is a stand-in hold route: each report is answered with the next of
// answers, the last again once they run out, and kept on reports, which the
// case reads off got as each lands. A turn's beat (a working report) creates
// beat where set, which the stand-in's note turn awaits (record/await-beat).
type holdRoute struct {
	mu      sync.Mutex
	reports []heldReportBody
	// ages is how long ago the turn of each report's work opened, in milliseconds,
	// by the work's id.
	ages []map[string]int64
	got  chan heldReportBody
	url  string
	beat string
	// seen, where set before the run, is called with each report and its number,
	// from 1, before it is answered.
	seen func(n int, r heldReportBody)
	// judge, where set before the run, answers each report in place of answers:
	// for a case whose number of reports is not its own to fix.
	judge func(r heldReportBody) string
}

func newHoldRoute(t *testing.T, answers ...string) *holdRoute {
	t.Helper()
	h := &holdRoute{got: make(chan heldReportBody, 64)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report heldReportBody
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &report)
		ages := turnAges(body)
		h.mu.Lock()
		h.ages = append(h.ages, ages)
		h.reports = append(h.reports, report)
		var answer string
		if h.judge == nil {
			answer = answers[min(len(h.reports), len(answers))-1]
		}
		beat, n := h.beat, len(h.reports)
		h.mu.Unlock()
		if h.judge != nil {
			answer = h.judge(report)
		}
		if h.seen != nil {
			h.seen(n, report)
		}
		if report.Working && beat != "" {
			_ = os.WriteFile(beat, nil, 0o600)
		}
		_, _ = io.WriteString(w, answer)
		h.got <- report
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL + "/mcp/tok/hold"
	return h
}

// turnAges is what a posted report says of the age of its work's turns.
func turnAges(report []byte) map[string]int64 {
	var in struct {
		Work []struct {
			ID  string `json:"id"`
			Age *int64 `json:"turn_age_ms"`
		} `json:"work"`
	}
	_ = json.Unmarshal(report, &in)
	ages := map[string]int64{}
	for _, w := range in.Work {
		if w.Age != nil {
			ages[w.ID] = *w.Age
		}
	}
	return ages
}

func (h *holdRoute) all() []heldReportBody {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]heldReportBody(nil), h.reports...)
}

// A HELD CODEX RUN ASKS THE ENGINE WHAT BECOMES OF ITS WORK: its sub-agent at
// work and the command its main agent left running, Codex telling nothing of
// their ends itself; the engine's note is the next turn's brief, beaten through
// as the note not yet heard and said heard once that turn is over, and its end
// stops the run with no turn after it, the sub-agent still working cut.
//
// Mutations: report the result as Codex's own to tell; settle the sub-agents
// after the end; turn again for the result after it; beat no note turn, or
// beat it as heard.
func TestAHeldCodexRunAsksTheEngineAndEndsOnItsWord(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, codexStandInSub)
	plantFile(t, filepath.Join(record, "shells-"+codexStandInThread), "call_1 make watch\n")
	plantFile(t, filepath.Join(record, "await-beat"), "")
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1,"wait_seconds":300}`,
		`{"do":"end","why":"chosen"}`)
	route.mu.Lock()
	route.beat = filepath.Join(record, "beat")
	route.mu.Unlock()
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	got := route.all()
	want := []heldReportBody{
		{Work: []sandbox.HeldWork{{ID: codexStandInAgent, Kind: sandbox.WorkSubagent, Name: "survey"},
			{ID: "call_1", Kind: sandbox.WorkShell, Name: "make watch"}}},
		{Work: []sandbox.HeldWork{}, Working: true},
		{Work: []sandbox.HeldWork{{ID: codexStandInAgent, Kind: sandbox.WorkSubagent, Name: "survey"},
			{ID: "call_1", Kind: sandbox.WorkShell, Name: "make watch"}}, Said: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("it reported %+v, want %+v", got, want)
	}
	if note := recorded(t, record, "stdin-note"); len(note) != 1 || note[0] != "HOLDNOTE 1: what becomes of it?" {
		t.Errorf("the note turn's brief is %q", note)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 2 {
		t.Errorf("execs %q; want the run's turn and the note's", execs)
	}
	if _, err := os.Stat(filepath.Join(record, "stdin-follow")); err == nil {
		t.Error("the run turned again for its sub-agent once told to end")
	}
	if res.Text != "after-note" || subagentsLine(t, box) != subagentsWant(1, 1, 1) {
		t.Errorf("the run answers %q, counting %q; want the note turn's answer, its sub-agent cut", res.Text,
			subagentsLine(t, box))
	}
}

// WHAT FINISHED IS SAID BY THE ENGINE, AND NOTHING RUNNING IS ONLY TOLD: a held
// run whose sub-agent finishes reports that at once, the engine's note and the result
// are one message, and its end then turns no more; a run with nothing left running
// reports that once, and the engine's `finished` leaves it to end as one with no
// hold route.
//
// Mutations: wait out the interval though the work changed; leave the result out of
// the note; hand it over again in a further turn; fail the run on the engine's
// `finished`.
func TestWhatFinishedIsSaidByTheEngineAndNothingRunningAsksNothing(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, codexStandInSub)
	route := newHoldRoute(t, `{"do":"hold","wait_seconds":7200}`,
		`{"do":"say","say":"HOLDNOTE 1: survey finished","said":1,"wait_seconds":7200}`, `{"do":"end","why":"finished"}`)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-route.got
	codexSubAgentEnds(t, box, record, codexStandInSub)
	res := collected(t, runner, box, handle, "its sub-agent finished")
	// The note turn's beat is the stand-in's pace, as above.
	if got := slices.DeleteFunc(route.all(), func(r heldReportBody) bool { return r.Working }); len(got) != 3 || len(got[1].Work) != 0 || got[1].Said != 0 || got[2].Said != 1 {
		t.Errorf("it reported %+v; want the work, nothing running, then the note heard", got)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 2 || res.Text != "after-note" || !res.Success {
		t.Errorf("execs %q, answer %q (%v); want the note's turn alone after the run's", execs, res.Text, res.Success)
	}
	if note := strings.Join(recorded(t, record, "stdin-note"), "\n"); !strings.HasPrefix(note, "HOLDNOTE 1: survey finished\n\nSub-agent "+
		codexStandInAgent+" answered:\n[") || !strings.Contains(note, "]\nSUB-RESULT\n[") {
		t.Errorf("the note turn's brief is %q; want the engine's note, then its sub-agent's answer, fenced", note)
	}
	if res.SubagentGap != "" || subagentsLine(t, box) != subagentsWant(1, 0, 0) {
		t.Errorf("the run is marked %q, counting %q; want its sub-agent heard", res.SubagentGap, subagentsLine(t, box))
	}

	runner, box, _ = codexSubAgentBox(t, nil)
	quiet := newHoldRoute(t, `{"do":"end","why":"finished"}`)
	if _, res = runToEnd(t, runner, box, sandbox.RunRequest{Brief: "alone", Hold: quiet.url}); !res.Success ||
		len(quiet.all()) != 1 || len(quiet.all()[0].Work) != 0 {
		t.Errorf("with nothing running it collects %v after reporting %+v, want one report of nothing", res.Success,
			quiet.all())
	}
	if !runner.AsksHold() {
		t.Error("a Codex run is not said to ask")
	}
}

// A HELD CODEX RUN WHOSE ROLLOUT WAS NOT FOUND IS STILL GIVEN THE ENGINE'S NOTE: what
// its sub-agents answered cannot be judged without it, but what the engine says needs
// none of that.
//
// Mutation: hand codex-hold no number of lines for one not found, which its flags
// refuse, and the run ends unasked.
func TestAHeldCodexRunWhoseRolloutWasNotFoundIsStillGivenItsNote(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, codexStandInSub)
	plantFile(t, filepath.Join(record, "unfound"), "")
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1,"wait_seconds":300}`,
		`{"do":"end","why":"chosen"}`)
	runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if note := recorded(t, record, "stdin-note"); len(note) != 1 || note[0] != "HOLDNOTE 1: what becomes of it?" {
		t.Errorf("the note turn's brief is %q, want the engine's note alone", note)
	}
}

// A RUN THAT ASKED A PERSON TAKES NO FURTHER TURN: its sub-agent's result left
// undelivered would have a turn of its own, but the engine says the run ended
// for the question once it rests, so the run ends on the answer it gave, and
// with the engine's `finished` it takes that turn.
//
// Mutation: settle the run's sub-agents with nothing running, before asking.
func TestACodexRunThatAskedAPersonTakesNoFurtherTurn(t *testing.T) {
	t.Parallel()
	for why, turns := range map[string]int{"asked": 1, "finished": 2} {
		runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld})
		route := newHoldRoute(t, `{"do":"end","why":"`+why+`"}`)
		_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
		if execs := recorded(t, record, "execs"); len(execs) != turns || !res.Success {
			t.Errorf("told %s: execs %q, success %v; want %d turns", why, execs, res.Success, turns)
		}
	}
}

// A NOTE TURN THAT FAILS KEEPS THE ANSWER BEFORE IT, MARKED AS A NOTE THAT DID
// NOT REACH THE AGENT: not the sub-agents' delivery, which it was not, and no
// further turn is taken.
//
// Mutation: mark it as the delivery's failure, or read it as the run's.
func TestACodexNoteTurnThatFailsKeepsTheAnswerBeforeIt(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, codexStandInSub)
	plantFile(t, filepath.Join(record, "note-fails"), "")
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1,"wait_seconds":300}`,
		`{"do":"end","why":"chosen"}`)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if !res.Success || !strings.HasPrefix(res.Text, "done") || !strings.Contains(res.Text, "engine's note") ||
		strings.Contains(res.Text, "sub-agents' results failed") {
		t.Errorf("the run collects success %v, %q (%q); want its own answer, the note said failed", res.Success,
			res.Text, res.Error)
	}
	if res.SpendGap != types.SpendCut || res.SpendGapWhy != types.SpendWhyNoteTurnFailed {
		t.Errorf("its spend is %q (%q), want cut by the note turn", res.SpendGap, res.SpendGapWhy)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 2 {
		t.Errorf("execs %q; want the run's turn and the note's", execs)
	}
}

// A HELD CODEX RUN WHOSE SERVER DIES FAILS, SAYING ITS WORK WAS LOST: the
// app-server held the run's sub-agents and shells, so the helper's status says
// they are gone, and the run takes no turn after.
//
// Mutations: take the lost server for an end; go on to settle.
func TestAHeldCodexRunWhoseServerDiesFailsSayingItsWorkWasLost(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, codexStandInSub)
	plantFile(t, filepath.Join(record, "server-dies"), "")
	route := newHoldRoute(t, `{"do":"end","why":"chosen"}`)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if res.Success || !strings.Contains(res.Error, "app-server ended while the run held work") {
		t.Errorf("the run collects success %v, %q; want it failed, its work lost", res.Success, res.Error)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want the run's turn alone", execs)
	}
}

// A HELD CODEX RUN WHOSE SERVER DIES IN ITS NOTE TURN FAILS, SAYING ITS WORK
// WAS LOST: the turn failed because the server went, and the run's sub-agents
// and shells went with it, which is not a note that failed to reach the agent.
//
// Mutation: read every failed turn as the note's.
func TestAHeldCodexRunWhoseServerDiesInItsNoteTurnFailsSayingItsWorkWasLost(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, codexStandInSub)
	plantFile(t, filepath.Join(record, "note-server-dies"), "")
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 3: what becomes of it?","said":3,"wait_seconds":300}`,
		`{"do":"end","why":"chosen"}`)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if res.Success || !strings.Contains(res.Error, "app-server ended while the run held work") {
		t.Errorf("the run collects success %v, %q; want it failed, its work lost", res.Success, res.Error)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 2 {
		t.Errorf("execs %q; want the run's turn and the note's", execs)
	}
}

// A CODEX RUN WHOSE SERVER DIES IN ITS DELIVERY KEEPS ITS ANSWER, MARKED AS A
// DELIVERY THAT FAILED, held or not, its note helper beside it or not: a held
// run's engine said nothing ran, so that turn held no work to lose, and a
// helper that ended with its server is no helper lost, however fast the guard
// looked. The stand-in kills the server once the helper has joined the thread,
// and fails the turn once the guard has marked the helper.
//
// The guard's ask of the dead server says nothing on the job's error stream:
// its exit status is the answer.
//
// Mutations: probe the delivery's turn as a note's; mark a helper that ended
// with its server lost; let codex-alive's refusal reach the error stream.
func TestACodexRunWhoseServerDiesInItsDeliveryKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ held, helped bool }{
		"held":                {true, false},
		"held, with helper":   {true, true},
		"unheld, with helper": {false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld})
			plantFile(t, filepath.Join(record, "follow-server-dies"), "")
			req := sandbox.RunRequest{Brief: "fan out"}
			if c.held {
				req.Hold = newHoldRoute(t, `{"do":"end","why":"finished"}`).url
			}
			if c.helped {
				plantFile(t, filepath.Join(record, "await-guard"), "")
				req.Limits.MaxTurns = 5
			}
			_, res := runToEnd(t, runner, box, req)
			if !res.Success || !strings.HasPrefix(res.Text, "done") || !strings.Contains(res.Text, "sub-agents' results failed") {
				t.Errorf("the run collects success %v, %q (%q); want its answer, the delivery said failed", res.Success,
					res.Text, res.Error)
			}
			if ended := strings.Contains(res.Transcript, "app-server was gone when the guard found it"); ended != c.helped {
				t.Errorf("its record says the helper ended with its server: %v, want %v", ended, c.helped)
			}
			if said := boxFile(t, box, executor.PathsFor(box).Err()); strings.Contains(said, "codex-alive") {
				t.Errorf("the job's error stream holds codex-alive's own words:\n%s", said)
			}
			if execs := recorded(t, record, "execs"); len(execs) != 2 {
				t.Errorf("execs %q; want the run's turn and the delivery's", execs)
			}
		})
	}
}

// A HELD CODEX RUN WHOSE SERVER DIES IN A NOTE SAID OVER NO WORK KEEPS ITS
// ANSWER, MARKED AS A NOTE THAT DID NOT REACH THE AGENT: nothing ran as the
// engine said it, so the turn held no work to lose. The note is the engine's
// second, so its number is not the work it was said over.
//
// Mutations: gate the probe on the note's number; print the number, or one,
// for the work.
func TestAHeldCodexRunWhoseServerDiesInANoteOverNoWorkKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, nil)
	plantFile(t, filepath.Join(record, "note-server-dies"), "")
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 2: anything?","said":2,"wait_seconds":300}`,
		`{"do":"end","why":"finished"}`)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Hold: route.url})
	if !res.Success || !strings.HasPrefix(res.Text, "done") || !strings.Contains(res.Text, "engine's note") {
		t.Errorf("the run collects success %v, %q (%q); want its answer, the note said failed", res.Success,
			res.Text, res.Error)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 2 {
		t.Errorf("execs %q; want the run's turn and the note's", execs)
	}
}

// A CAPPED HELD CODEX RUN REPORTS WHAT ITS CAP LEAVES AT REST: the cap less the
// more of the responses its rollout states and the turns it took, each turn at
// least one request, as the script stops its turns by.
//
// Mutations: hand codex-hold no turns, no rollout or no cap.
func TestACappedHeldCodexRunReportsWhatItsCapLeaves(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		file, body string
		want       int
	}{
		"a turn that states no response": {"no-usage", "", 4},
		"a turn of three responses":      {"notify-first", codexResponded("resp_a") + codexResponded("resp_b"), 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, codexStandInSub)
			plantFile(t, filepath.Join(record, c.file), c.body)
			route := newHoldRoute(t, `{"do":"end","why":"chosen"}`)
			runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url,
				Limits: sandbox.Limits{MaxTurns: 5}})
			if got := route.all(); len(got) != 1 || got[0].StepsLeft == nil || *got[0].StepsLeft != c.want {
				t.Errorf("a cap of five reported %+v, want one report at rest with %d left", got, c.want)
			}
		})
	}
}
