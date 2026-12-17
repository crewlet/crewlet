package executor_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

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
// Mutations: report the result as Codex's own to tell; take the note turn's
// number before its turn is over; settle the sub-agents after the end; or turn
// again for the result after it.
func TestAHeldCodexRunAsksTheEngineAndEndsOnItsWord(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
	plantFile(t, filepath.Join(record, "shells-"+codexStandInThread), "call_1 make watch\n")
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1,"wait_seconds":300}`,
		`{"do":"end","why":"chosen"}`)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Hold: route.url})
	got := route.all()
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

// WHAT FINISHED IS SAID BY THE ENGINE, AND NOTHING RUNNING ASKS NOTHING: a held
// run whose sub-agent finishes reports that at once, the engine's note hands the
// result over, and its end then turns no more; a run with nothing left running
// asks nothing at all, as one with no hold route.
//
// Mutations: wait out the interval though the work changed; hand the result over
// again in a further turn; ask with nothing running.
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
	if got := route.all(); len(got) != 3 || len(got[1].Work) != 0 || got[1].Said != 0 || got[2].Said != 1 {
		t.Errorf("it reported %+v; want the work, nothing running, then the note heard", got)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 2 || res.Text != "after-note" || !res.Success {
		t.Errorf("execs %q, answer %q (%v); want the note's turn alone after the run's", execs, res.Text, res.Success)
	}

	runner, box, _ = codexSubAgentBox(t, nil)
	quiet := newHoldRoute(t, `{"do":"end"}`)
	if _, res = runToEnd(t, runner, box, sandbox.RunRequest{Brief: "alone", Hold: quiet.url}); !res.Success || len(quiet.all()) != 0 {
		t.Errorf("with nothing running it collects %v after %d reports", res.Success, len(quiet.all()))
	}
	if !runner.AsksHold() {
		t.Error("a Codex run is not said to ask")
	}
}
