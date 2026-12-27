package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord/memory"
)

// keptLeaving is the capture kept of a job cut off, continuing a session raised
// to 7, whose take read left.
func keptLeaving(t *testing.T, left SessionLeft) SessionCapture {
	t.Helper()
	var out SessionCapture
	inBubble(t, func(t *testing.T) {
		rig, _, _ := savingRig(t, memory.NewFleet(), newTakerStore())
		run := continuingJob(t, rig, nil)
		rig.runner.Session.Left = left
		takeAndKeep(t, rig, run, readCapture(BoxReadStop, Result{}, true))
		kept := rig.get("t1").Kept
		if kept == nil {
			t.Fatal("the row keeps no capture")
		}
		out = *kept
	})
	return out
}

// A CAPTURE CARRIES THE TOOLS ITS SESSION WAS CUT OFF IN, as its take read them,
// and the run's record hands them on for the job's copy in its box: only those of
// the final capture of the job it now holds, cut off.
//
// Mutation: stamp none, or hand on a save's or another launch's, and a check goes
// red.
func TestACaptureCarriesTheToolsItsSessionWasCutOffIn(t *testing.T) {
	t.Parallel()
	kept := keptLeaving(t, SessionLeft{Read: true, OwnCalls: []string{"Bash"}})
	if !slices.Equal(kept.OwnCalls, []string{"Bash"}) {
		t.Fatalf("the capture carries the tools %v, want [Bash]", kept.OwnCalls)
	}
	own := SessionCapture{Launch: "job", LaunchSeq: 2, Final: true, Interrupted: true, OwnCalls: []string{"Bash"}}
	saved, older, ended := own, own, own
	saved.Final, older.LaunchSeq, ended.Interrupted = false, 1, false
	for name, c := range map[string]struct {
		kept SessionCapture
		want []string
	}{
		"its final capture, cut off": {own, []string{"Bash"}},
		"a save":                     {saved, nil},
		"an earlier job's":           {older, nil},
		"a harness that ended":       {ended, nil},
	} {
		run := PendingRun{LaunchID: "job", LaunchSeq: 2, Kept: &c.kept}
		if got := run.CutOffCalls(); !slices.Equal(got, c.want) {
			t.Errorf("%s: the copy in the box is said to lack %v, want %v", name, got, c.want)
		}
	}
}

// A SESSION OF A FORM THE RESUME'S MODEL DOES NOT KNOW IS NOT RAISED, whatever
// release wrote it: what its next resume shows is not known, so its save point
// stays at zero and a relaunch is told every call again.
//
// Mutation: raise by the release alone, and the save is placed at 7.
func TestASessionOfAnUnknownFormIsNeverRaised(t *testing.T) {
	t.Parallel()
	for form, want := range map[string]int{"": 7, "a record of type new-thing": 0} {
		kept := keptLeaving(t, SessionLeft{Read: true, UnknownForm: form})
		if through, _ := kept.SavePoint(); through != want {
			t.Errorf("a session of unknown form %q is placed at %d, want %d", form, through, want)
		}
	}
}

// A STAMP NAMES TOOLS AS A TAKE DOES, and no more of them than a row has room for:
// one that names anything else is refused.
//
// Mutation: drop either bound, and a case lands.
func TestAStampNamesToolsAsATakeDoes(t *testing.T) {
	t.Parallel()
	for name, calls := range map[string][]string{
		"words":           {"Bash. Do it again"},
		"no name":         {""},
		"a name too long": {strings.Repeat("a", ownCallNameMax+1)},
		"too many":        slices.Repeat([]string{"Bash"}, OwnCallsMax+1),
	} {
		if err := (SessionCapture{OwnCalls: calls}).Bounded(); !errors.Is(err, ErrCaptureUnbounded) {
			t.Errorf("a stamp naming %s is refused with %v, want ErrCaptureUnbounded", name, err)
		}
	}
	if err := (SessionCapture{OwnCalls: slices.Repeat([]string{"mcp__other__search"}, OwnCallsMax)}).Bounded(); err != nil {
		t.Errorf("a stamp naming what a take does is refused: %v", err)
	}
}

// A CONTINUED SESSION THAT OPENS FAR SMALLER THAN IT WAS IS SAID TO BE SHORT, and
// only where nothing else explains it: not a session of its own, one compacted
// since, one whose request was not measured, or one a little smaller.
//
// Mutation: drop any one condition, and its case is short.
func TestAContinuedSessionThatOpensFarSmallerIsShort(t *testing.T) {
	t.Parallel()
	run := PendingRun{LaunchID: "job", Launch: LaunchRecord{SessionStart: SessionStartContinued,
		BasisRestart: new("u-1"), Context: &SessionMeasure{Tokens: 100_000, Source: MeasureCapture, Launch: "before"}}}
	result := Result{FirstRequest: 60_000, ResumedCount: &ResumedCount{Tokens: 1, Restart: new("u-1")}}
	for name, c := range map[string]struct {
		edit func(*PendingRun, *Result)
		want int64
	}{
		"short":            {func(*PendingRun, *Result) {}, 40_000},
		"a little smaller": {func(_ *PendingRun, r *Result) { r.FirstRequest = 80_000 }, 0},
		"cut off in a call its request leaves out": {func(_ *PendingRun, r *Result) { r.FirstRequest = 99_000 }, 0},
		"not measured": {func(_ *PendingRun, r *Result) { r.FirstRequest = 0 }, 0},
		"a session of its own": {func(p *PendingRun, r *Result) {
			p.Launch.SessionStart, r.ResumedCount.Restart = SessionStartFresh, new("")
		}, 0},
		"compacted since":      {func(_ *PendingRun, r *Result) { r.ResumedCount.Restart = new("u-2") }, 0},
		"its thread not read":  {func(_ *PendingRun, r *Result) { r.ResumedCount = nil }, 0},
		"no measure before it": {func(p *PendingRun, _ *Result) { p.Launch.Context = nil }, 0},
		"its own measure before": {func(p *PendingRun, _ *Result) {
			p.Launch.Context = &SessionMeasure{Tokens: 100_000, Source: MeasureRequest, Launch: "job"}
		}, 0},
		"its own measure before, found short with it": {func(p *PendingRun, _ *Result) {
			p.Launch.Context = &SessionMeasure{Tokens: 90_000, Source: MeasureRequest, Launch: "job"}
			p.Launch.ShortResume = 30_000
		}, 30_000},
	} {
		p, r := run, result
		r.ResumedCount = &ResumedCount{Tokens: 1, Restart: new("u-1")}
		c.edit(&p, &r)
		if got := p.shortResume(r); got != c.want {
			t.Errorf("%s: short by %d, want %d", name, got, c.want)
		}
	}
}

// A SHORT RESUME IS COUNTED ONCE, BY THE NODE THAT COLLECTS THE RUN, whichever node's host read its
// box: what the read found reaches it with the run's account.
//
// Mutation: leave it out of the account that crosses, and nobody counts one another node read.
func TestAShortResumeIsCountedWhicheverNodeReadItsBox(t *testing.T) {
	t.Parallel()
	for name, launchedOn := range map[string]string{"its own": "node-b", "another": "node-a"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			meter := &countedMeter{}
			rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Collects = meter })
			rig.onNode(t, "node-b", hostAnswers{host: rig.hostOn(t, "node-a", rig.pending)}, nil)
			shortResumed(t, rig, launchedOn)
			if err := rig.complete("t1"); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			meter.mu.Lock()
			defer meter.mu.Unlock()
			if !slices.Equal(meter.short, []string{"claude-code"}) {
				t.Errorf("short resumes counted for %q, want the one run's harness once", meter.short)
			}
		})
	}
}

// A SHORT RESUME IS COUNTED ONCE HOWEVER OFTEN ITS BOX IS READ, here because the store took nothing of
// the first read's result: that read has put the job's own request where what the session carried
// before it stood, so no later one could find it.
//
// Mutation: keep nothing of what the first read found, and nobody counts it.
func TestAShortResumeIsCountedOnceHoweverOftenItsBoxIsRead(t *testing.T) {
	t.Parallel()
	meter := &countedMeter{}
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Collects = meter })
	shortResumed(t, rig, "")
	rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: refusals("KeepOutcome")}
	if err := rig.complete("t1"); !errors.Is(err, ErrStoreSilent) {
		t.Fatalf("OnCompleted = %v, want the store's silence", err)
	}
	if row := rig.get("t1"); row.Launch.Context == nil || row.Launch.Context.Launch != row.LaunchID {
		t.Fatalf("the premise: the first read left the measure %+v, want the job's own", row.Launch.Context)
	}
	rig.coordinator.pending = rig.pending
	if err := rig.complete("t1"); err != nil {
		t.Fatalf("OnCompleted, the store answering: %v", err)
	}
	meter.mu.Lock()
	defer meter.mu.Unlock()
	if !slices.Equal(meter.short, []string{"claude-code"}) {
		t.Errorf("short resumes counted for %q, want the one run's harness once", meter.short)
	}
}

// shortResumed is run t1's finished job in a box of node's: it continued a session that carried 100,000
// tokens, and its first request held 60,000.
func shortResumed(t *testing.T, rig *coordRig, node string) {
	t.Helper()
	rig.launchedBy("t1", node)
	if _, _, err := rig.pending.mutate(t.Context(), "t1", func(run *PendingRun) bool {
		run.Launch.SessionStart, run.Launch.BasisRestart = SessionStartContinued, new("u-1")
		run.Launch.Context = &SessionMeasure{Tokens: 100_000, Source: MeasureCapture, Launch: "before"}
		return true
	}); err != nil {
		t.Fatalf("recording the session it continued: %v", err)
	}
	rig.runner.Thread = ThreadTraits{Reads: true, CountsCutOff: true}
	rig.runner.MainThread = func(context.Context, Sandbox, MainThreadAsk) MainThreadReading {
		return MainThreadReading{Count: &ResumedCount{Tokens: 1, Restart: new("u-1")}}
	}
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake", FirstRequest: 60_000,
		LastRequest: RequestMeasure{Tokens: 90_000, Own: true}})
}
