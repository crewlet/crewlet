package executor

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// finishingClaude is a harness whose script says when only its own passes run:
// Claude Code's everything else, so a case judges its passes alone.
type finishingClaude struct{ ClaudeCode }

func (finishingClaude) passBound() time.Duration { return 330 * time.Second }

// finishingBox is a box a finishing harness's job started in, its wrapper alive.
func finishingBox(t *testing.T, h Harness) (*Runner, *sandbox.FakeSandbox, sandbox.RunHandle) {
	t.Helper()
	runner := New(h)
	b := sandbox.NewFakeSandbox("box-1")
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "do the work"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, nil
	}
	return runner, b, handle
}

// A JOB IS FINISHING ONLY AS ITS HARNESS SAYS IT IS: a finisher's marker this
// build reads, written before its harness is over. A marker it cannot read, or
// one a harness with no passes left in its box, leaves the job working; the
// harness's end, and the wrapper's, outrank it.
//
// Mutation: read any marker, or a non-finisher's, as FINISHING; read FINISHING
// over the harness's end; and a case goes red.
func TestAJobIsFinishingOnlyAsItsHarnessSaysItIs(t *testing.T) {
	t.Parallel()
	const marker = `{"v":1,"code":0,"passes":["memory","skill_review"],"bound_s":300}`
	for _, c := range []struct {
		name    string
		harness Harness
		marker  string
		done    string
		want    sandbox.JobState
	}{
		{name: "a finisher's marker", harness: finishingClaude{}, marker: marker, want: sandbox.JobFinishing},
		{name: "no marker", harness: finishingClaude{}, want: sandbox.JobRunning},
		{name: "a marker of another shape", harness: finishingClaude{},
			marker: `{"v":2,"code":0,"passes":["memory"],"bound_s":300}`, want: sandbox.JobRunning},
		{name: "a marker naming no status", harness: finishingClaude{},
			marker: `{"v":1,"passes":["memory"],"bound_s":300}`, want: sandbox.JobRunning},
		{name: "a harness with no passes", harness: ClaudeCode{}, marker: marker, want: sandbox.JobRunning},
		{name: "its harness over", harness: finishingClaude{}, marker: marker, done: harnessOver,
			want: sandbox.JobClosing},
		{name: "its wrapper ended", harness: finishingClaude{}, marker: marker, done: "0", want: sandbox.JobEnded},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner, b, handle := finishingBox(t, c.harness)
			p := PathsFor(b)
			if c.marker != "" {
				b.Put(p.Finishing(), c.marker+"\n")
			}
			if c.done != "" {
				b.Put(p.Done(), c.done+"\n")
			}
			if state, err := runner.Poll(t.Context(), b, handle); err != nil || state != c.want {
				t.Errorf("Poll = %v, %v; want %v", state, err, c.want)
			}
		})
	}
}

// A MARKER'S BOUND IS THE BOX'S, NEVER PAST ITS RUNNER'S: a box states less
// than the harness's own timeout, and the engine holds it to the runner's.
// Every part the marker must state is refused unstated.
//
// Mutation: take the box's bound uncapped; take a marker with no passes, too
// many, or no bound.
func TestAFinishingMarkersBoundIsTheBoxsNeverPastItsRunners(t *testing.T) {
	t.Parallel()
	const ceiling = 330 * time.Second
	for _, c := range []struct {
		name   string
		raw    string
		want   time.Duration
		refuse bool
	}{
		{name: "a bound within the runner's", raw: `{"v":1,"code":0,"passes":["memory"],"bound_s":150}`,
			want: 150 * time.Second},
		{name: "a bound past the runner's", raw: `{"v":1,"code":0,"passes":["memory"],"bound_s":3600}`,
			want: ceiling},
		{name: "no bound", raw: `{"v":1,"code":0,"passes":["memory"]}`, refuse: true},
		{name: "no passes", raw: `{"v":1,"code":0,"passes":[],"bound_s":150}`, refuse: true},
		{name: "more passes than any runner runs", raw: `{"v":1,"code":0,"passes":["memory","memory",` +
			`"memory","memory","memory","memory","memory","memory","memory"],"bound_s":150}`, refuse: true},
		{name: "no JSON", raw: `finishing`, refuse: true},
	} {
		mark, err := parseFinishingMarker([]byte(c.raw), ceiling)
		if c.refuse != (err != nil) || !c.refuse && mark.Bound != c.want {
			t.Errorf("%s: parse = %+v, %v; want bound %v, refused %v", c.name, mark, err, c.want, c.refuse)
		}
	}
}

// A BOX'S MARKERS GIVE THE ENGINE ONLY THE PASSES IT NAMES, each once: the
// agent can write both files, and the row's budget holds only named passes. A
// marker naming none is no marker; a record's unnamed pass or outcome is
// dropped.
//
// Mutation: take a marker's or a record's names as the box wrote them, or keep
// a pass twice, and it goes red.
func TestABoxsMarkersGiveOnlyThePassesTheEngineNames(t *testing.T) {
	t.Parallel()
	mark, err := parseFinishingMarker([]byte(`{"v":1,"code":0,"passes":["memory","forged","memory",`+
		`"skill_review"],"bound_s":150}`), time.Hour)
	if err != nil || !slices.Equal(mark.Passes, []sandbox.HarnessPass{sandbox.PassMemory, sandbox.PassSkillReview}) {
		t.Errorf("the marker's passes = %v, %v; want memory and skill_review, once each", mark.Passes, err)
	}
	if mark, err := parseFinishingMarker([]byte(`{"v":1,"code":0,"passes":["forged"],"bound_s":150}`),
		time.Hour); err == nil {
		t.Errorf("a marker naming no pass this build names = %+v, want refused", mark)
	}
	report, err := parsePassesEnded([]byte(`{"v":1,"passes":[{"pass":"memory","outcome":"done"},` +
		`{"pass":"forged","outcome":"done"},{"pass":"skill_review","outcome":"exploded"},` +
		`{"pass":"memory","outcome":"cut"}]}`))
	want := []sandbox.PassEnd{{Pass: sandbox.PassMemory, Outcome: sandbox.PassDone}}
	if err != nil || report == nil || !slices.Equal(report.Passes, want) {
		t.Errorf("the record's passes = %+v, %v; want memory done alone", report, err)
	}
}

// AN ANSWER COLLECTED IN FINISHING TAKES ITS STATUS FROM THE MARKER, the
// harness still running: a clean status and a report is a success, another a
// failure, and neither says the script finished or the session was cut, since
// the collection at OVER reads both. That collection reads how each pass ended.
//
// Mutation: read the wrapper's missing status in FINISHING; say the script
// finished; drop the passes' record at OVER, or fail the run on one unread.
func TestAnAnswerCollectedInFinishingTakesItsStatusFromTheMarker(t *testing.T) {
	t.Parallel()
	runner, b, _ := finishingBox(t, finishingClaude{})
	p := PathsFor(b)
	b.Put(p.Result(), `{"type":"result","result":"streamed summary","subtype":"success"}`)
	b.Put(p.Findings(), "Outcome: succeeded")
	b.Put(p.Finishing(), `{"v":1,"code":0,"passes":["memory"],"bound_s":300}`)
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{InPasses: true, Finishing: true}, queue.NewAnswerBudget(nil))
	if err != nil || !res.Success || res.ScriptFinished || res.HarnessCutOff || res.Passes != nil {
		t.Errorf("a clean status: success %v, script finished %v, cut off %v, passes %+v, %v; want success, "+
			"the script and the session the collection at OVER's", res.Success, res.ScriptFinished,
			res.HarnessCutOff, res.Passes, err)
	}
	runner, b, _ = finishingBox(t, finishingClaude{})
	p = PathsFor(b)
	b.Put(p.Finishing(), `{"v":1,"code":3,"passes":["memory"],"bound_s":300}`)
	res, err = runner.Collect(t.Context(), b, sandbox.RunHandle{InPasses: true, Finishing: true}, queue.NewAnswerBudget(nil))
	if err != nil || res.Success || !strings.Contains(res.Error, "status 3") {
		t.Errorf("a status of 3 collected success %v, saying %q, %v; want the marker's status said", res.Success,
			res.Error, err)
	}
	runner, b, _ = finishingBox(t, finishingClaude{})
	p = PathsFor(b)
	b.Put(p.Result(), `{"type":"result","result":"streamed summary","subtype":"success"}`)
	b.Put(p.Findings(), "Outcome: succeeded")
	b.Put(p.ExitCode(), "0")
	b.Put(p.PassesEnded(), `{"v":1,"passes":[{"pass":"memory","outcome":"done"},{"pass":"skill_review","outcome":"cut"}]}`)
	res, err = runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect at OVER: %v", err)
	}
	if res.Passes == nil || len(res.Passes.Passes) != 2 || res.Passes.Passes[1] != (sandbox.PassEnd{
		Pass: sandbox.PassSkillReview, Outcome: sandbox.PassCut}) {
		t.Errorf("the collection at OVER read the passes as %+v; want both passes, the review cut", res.Passes)
	}
	b.Put(p.PassesEnded(), `{"v":9}`)
	if res, err = runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil)); err != nil ||
		res.Passes == nil || len(res.Passes.Passes) != 0 || !strings.Contains(res.Passes.Unread, "passes") || !res.Success {
		t.Errorf("a record of passes of another shape read as %+v (success %v), %v; want it unread and said, "+
			"the run's success its own", res.Passes, res.Success, err)
	}
}
