package sandbox

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A GAP THE RUN'S OWN END MAKES IS EXPECTED, AND NO OTHER: on the record of a
// launch a person stopped, in its first request or after an answer, one its own
// cap's enforcer stopped, past its cap too, one a message reached as the model
// answered, and one its harness's memory pass spent uncounted (ADR-0211). A lost
// request is not, nor is an unread usage total, nor the same
// cut made by the kernel's kill or a crash, even where the stop came after, nor
// any gap of a job killed with its script, whose finished requests may be unread:
// that reads as the kill.
//
// Mutation: expect every interruption, every gap of a stopped run or a killed
// script's, or no memory gap; name a kill as its runner does; judge a cap's stop
// by the verdict on the count; or leave the verdict off the record: a row is red.
func TestAGapItsRunsOwnEndMakesIsExpected(t *testing.T) {
	t.Parallel()
	cut := func(why types.SpendGapWhy) Result {
		return Result{InputTokens: 5001, OutputTokens: 100, SpendGap: types.SpendCut, SpendGapWhy: why, ScriptFinished: true}
	}
	with := func(r Result, set func(*Result)) Result { set(&r); return r }
	unread := func(why types.SpendGapWhy) Result { return Result{SpendGap: types.SpendUnknown, SpendGapWhy: why} }
	asked := func(r *Result) { r.JobEnd, r.HarnessCutOff = JobEndAsked, true }
	died := func(r *Result) { r.HarnessCutOff = true }
	noScript := func(r *Result) { r.ScriptFinished = false }
	noMemory := func(r *Result) { r.HarnessCutOff, r.OutOfMemory = true, true }
	for name, c := range map[string]struct {
		stopped  bool
		result   Result
		why      types.SpendGapWhy
		expected bool
	}{
		"stopped in its first request":  {true, with(unread(types.SpendWhyInterrupted), func(r *Result) { r.ScriptFinished = true; asked(r) }), "", true},
		"stopped after an answer":       {true, with(cut(types.SpendWhyInterrupted), asked), "", true},
		"stopped as a sub-agent asked":  {true, with(cut(types.SpendWhySubagentCut), asked), "", true},
		"killed as it was stopped":      {true, with(unread(types.SpendWhyNoResult), func(r *Result) { r.Turns = 3 }), types.SpendWhyJobKilled, false},
		"killed, its first part read":   {true, with(cut(types.SpendWhyRecordUnreached), noScript), types.SpendWhyJobKilled, false},
		"killed, its stream read":       {true, with(cut(types.SpendWhyInterrupted), noScript), "", false},
		"killed, a reply dropped":       {true, with(cut(types.SpendWhyReplyDropped), noScript), "", false},
		"stopped, a request lost":       {true, with(cut(types.SpendWhyRequestLost), asked), "", false},
		"stopped, its figure missing":   {true, with(unread(types.SpendWhyUsageLineMissing), func(r *Result) { r.ScriptFinished = true; asked(r) }), "", false},
		"out of memory, then stopped":   {true, with(cut(types.SpendWhyInterrupted), func(r *Result) { asked(r); noMemory(r) }), "", false},
		"out of memory, script and all": {true, with(unread(types.SpendWhyRecordUnreached), noMemory), "", false},
		"ended on its round cap":        {false, with(cut(types.SpendWhyInterrupted), func(r *Result) { r.RoundCapped, r.StoppedAtCap, r.HarnessCutOff = true, true, true }), "", true},
		"stopped by its driver, past":   {false, with(cut(types.SpendWhySubagentCut), func(r *Result) { r.TurnCapExceeded, r.StoppedAtCap = true, true }), "", true},
		"finished, a sub-agent asking":  {false, cut(types.SpendWhyInterrupted), "", true},
		"finished, a side request out":  {false, cut(types.SpendWhySideUnanswered), "", true},
		"stopped, a side request out":   {true, with(cut(types.SpendWhySideUnanswered), asked), "", true},
		"no memory, a side request out": {false, with(cut(types.SpendWhySideUnanswered), noMemory), "", false},
		"finished, a recall's log gone": {false, cut(types.SpendWhyRecallLogMissing), "", false},
		"killed, a side request out":    {true, with(cut(types.SpendWhySideUnanswered), noScript), "", false},
		"a message mid-reply":           {false, cut(types.SpendWhyReplyDropped), "", true},
		"memory uncounted":              {false, cut(types.SpendWhyMemoryUncounted), "", true},
		"stopped, memory uncounted":     {true, with(cut(types.SpendWhyMemoryUncounted), asked), "", true},
		"killed, memory uncounted":      {true, with(cut(types.SpendWhyMemoryUncounted), noScript), "", false},
		"a web search uncounted":        {false, cut(types.SpendWhySearchUncounted), "", true},
		"killed, a search uncounted":    {true, with(cut(types.SpendWhySearchUncounted), noScript), "", false},
		"a usage total unread":          {false, cut(types.SpendWhyUsageTotalUnread), "", false},
		"a request lost":                {false, cut(types.SpendWhyRequestLost), "", false},
		"a release not read":            {false, cut(types.SpendWhyLostUnread), "", false},
		"finished, a sub-agent cut":     {false, cut(types.SpendWhySubagentCut), "", false},
		"crashed in a request":          {false, with(cut(types.SpendWhyInterrupted), died), "", false},
		"killed for memory":             {false, with(cut(types.SpendWhyInterrupted), noMemory), "", false},
		"crashed past its turn cap":     {false, with(cut(types.SpendWhyInterrupted), func(r *Result) { died(r); r.TurnCapExceeded = true }), "", false},
		"its script killed too":         {false, unread(types.SpendWhyRecordUnreached), "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			if c.stopped {
				rig.runner.EndsAs(c.result)
				rig.stop(t)
				rig.fireRetries()
			} else {
				rig.runner.Finish(c.result)
				payload, ev := rig.completion("t1")
				if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
					t.Fatalf("OnCompleted: %v", err)
				}
			}
			want := c.why
			if want == "" {
				want = c.result.SpendGapWhy
			}
			recs := rig.collected()
			if len(recs) != 1 {
				t.Fatalf("published %d launch records, want 1", len(recs))
			}
			if rec := recs[0]; rec.SpendGap != c.result.SpendGap || rec.SpendGapWhy != want || rec.SpendGapExpected != c.expected {
				t.Errorf("the record says %q (%q), expected %v; want %q (%q), %v", rec.SpendGap, rec.SpendGapWhy,
					rec.SpendGapExpected, c.result.SpendGap, want, c.expected)
			}
		})
	}
}

// AN EXPECTED GAP IS NO WARNING: a launch that states no spend is logged at
// warning where `spend_unread` names it, and at info where its run's own stop
// made the gap.
//
// Mutation: warn of every unknown gap, or of none, and it goes red.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
func TestAnExpectedGapIsNoWarning(t *testing.T) {
	for _, c := range []struct {
		jobEnd JobEnd
		level  string
	}{{JobEndAsked, "INFO"}, {"", "WARN"}} {
		logs := captureLogs(t)
		rig := newCoordRig(t)
		rig.launch("t1")
		rig.coordinator.countRun("swe", StatusRunning)
		rig.runner.Finish(Result{SpendGap: types.SpendUnknown, SpendGapWhy: types.SpendWhyInterrupted,
			ScriptFinished: true, HarnessCutOff: true, JobEnd: c.jobEnd})
		payload, ev := rig.completion("t1")
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
		var said []string
		for line := range strings.Lines(logs.String()) {
			if strings.Contains(line, "sandbox_spend_gap") {
				said = append(said, line)
			}
		}
		if len(said) != 1 || !strings.Contains(said[0], c.level) {
			t.Errorf("a gap of a job ended %q is logged %q; want once, at %s", c.jobEnd, said, c.level)
		}
	}
}
