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
)

// heldReportBody is a report as a box posts it to the hold route.
type heldReportBody struct {
	Work    []sandbox.HeldWork `json:"work"`
	Said    int                `json:"said"`
	Tells   bool               `json:"tells"`
	Working bool               `json:"working"`
}

// holdRoute is a stand-in hold route: each report is answered with the next of
// answers, the last again once they run out, and kept on reports, which the
// case reads off got as each lands.
type holdRoute struct {
	mu      sync.Mutex
	reports []heldReportBody
	got     chan heldReportBody
	url     string
}

func newHoldRoute(t *testing.T, answers ...string) *holdRoute {
	t.Helper()
	h := &holdRoute{got: make(chan heldReportBody, 64)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report heldReportBody
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &report)
		h.mu.Lock()
		h.reports = append(h.reports, report)
		answer := answers[min(len(h.reports), len(answers))-1]
		h.mu.Unlock()
		_, _ = io.WriteString(w, answer)
		h.got <- report
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL + "/mcp/tok/hold"
	return h
}

func (h *holdRoute) all() []heldReportBody {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]heldReportBody(nil), h.reports...)
}

// A HELD CODEX RUN ASKS THE ENGINE WHAT BECOMES OF ITS WORK: its sub-agent at
// work and the command its main agent left running, Codex telling nothing of
// their ends itself; the engine's note is the next turn's brief, said heard once
// that turn is over, and its end stops the run with no turn after it, the
// sub-agent still working cut.
//
// Mutations: report the result as Codex's own to tell; settle the sub-agents
// after the end; or turn again for the result after it.
func TestAHeldCodexRunAsksTheEngineAndEndsOnItsWord(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
	plantFile(t, filepath.Join(record, "shells-"+codexStandInThread), "call_1 make watch\n")
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1,"wait_seconds":300}`,
		`{"do":"end","why":"chosen"}`)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	// The note turn's beat reports at its start, unless the turn is over first:
	// whether it does is the stand-in's pace, and the helper's suite holds it.
	got := slices.DeleteFunc(route.all(), func(r heldReportBody) bool { return r.Working })
	want := []heldReportBody{
		{Work: []sandbox.HeldWork{{ID: codexStandInSub, Kind: sandbox.WorkSubagent, Name: "task of " + codexStandInSub},
			{ID: "call_1", Kind: sandbox.WorkShell, Name: "make watch"}}},
		{Work: []sandbox.HeldWork{{ID: codexStandInSub, Kind: sandbox.WorkSubagent, Name: "task of " + codexStandInSub},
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
// run whose sub-agent finishes reports that at once, the engine's note hands the
// result over, and its end then turns no more; a run with nothing left running
// reports that once, and the engine's `finished` leaves it to end as one with no
// hold route.
//
// Mutations: wait out the interval though the work changed; hand the result over
// again in a further turn; fail the run on the engine's `finished`.
func TestWhatFinishedIsSaidByTheEngineAndNothingRunningAsksNothing(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
	plantFile(t, filepath.Join(record, "note-notifies"), codexNotification(codexStandInSub)+"\n")
	route := newHoldRoute(t, `{"do":"hold","wait_seconds":7200}`,
		`{"do":"say","say":"HOLDNOTE 1: survey finished","said":1,"wait_seconds":7200}`, `{"do":"end","why":"finished"}`)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-route.got
	if err = os.Remove(filepath.Join(record, "active-"+codexStandInSub)); err != nil {
		t.Fatal(err)
	}
	res := collected(t, runner, box, handle, "its sub-agent finished")
	// The note turn's beat is the stand-in's pace, as above.
	if got := slices.DeleteFunc(route.all(), func(r heldReportBody) bool { return r.Working }); len(got) != 3 || len(got[1].Work) != 0 || got[1].Said != 0 || got[2].Said != 1 {
		t.Errorf("it reported %+v; want the work, nothing running, then the note heard", got)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 2 || res.Text != "after-note" || !res.Success {
		t.Errorf("execs %q, answer %q (%v); want the note's turn alone after the run's", execs, res.Text, res.Success)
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

// A RUN THAT ASKED A PERSON TAKES NO FURTHER TURN: its sub-agent's result left
// undelivered would have a turn of its own, but the engine says the run ended
// for the question once it rests, so the run ends on the answer it gave, and
// with the engine's `finished` it takes that turn.
//
// Mutation: settle the run's sub-agents with nothing running, before asking.
func TestACodexRunThatAskedAPersonTakesNoFurtherTurn(t *testing.T) {
	t.Parallel()
	for why, turns := range map[string]int{"asked": 1, "finished": 2} {
		runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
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
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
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
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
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
