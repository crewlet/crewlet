package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// boxCompanyDoc is a company whose one seat runs Claude Code in a box placed
// in runIn, with local.run_args extra; a direct box reads no image.
func boxCompanyDoc(runIn, runArgs string) string {
	local := "{}"
	if runIn == "container" {
		local = "{image: img" + runArgs + "}"
	}
	return "name: Acme\nproviders:\n  sandbox:\n" +
		"    local: " + local + "\n    default_run_in: " + runIn + "\n" +
		"  llm:\n    main:\n      model: claude-golden\n" +
		"roles:\n  - name: SWE\n    llm: [main]\n"
}

// raisedOn reports whether the node's own table raises kind on r.
func raisedOn(r statelog.Reading, kind statelog.Kind) bool {
	return slices.ContainsFunc(statelog.EvaluateLocal(r), func(a statelog.Alarm) bool { return a.Kind == kind })
}

// BOX_LINE_SHORT NAMES THE HOST HARNESS WHOSE LARGEST RESUMED SESSION THE LINE
// CANNOT HOLD, judged on the company the node runs now against the line it
// kept at its start: it names the harness, its peak, and the largest session
// the line resumes. A node whose boxes hold none of its memory (a container
// with memory of its own) never raises it, nor does one keeping no line, and
// a revision moving the heavy harness off the host clears it. Claude Code
// resumes its largest session at 2,737 MiB and a direct job's supervisor
// beside it; the line is 2 GiB.
//
// Mutations, each red: judge a bounded container's harness, judge a node
// keeping no line, read the company the node started with, or name the
// largest session past what the line holds.
func TestBoxLineShortNamesTheHostHarnessTheLineCannotResume(t *testing.T) {
	t.Parallel()
	const line = int64(2 << 30)
	claude, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
	e := &Engine{}
	e.boxMemory.Store(&boxMemory{line: line})
	read := func(doc string) statelog.Reading {
		e.epoch.current.Store(&Company{Config: parseCompany(t, doc)})
		var r statelog.Reading
		e.boxReading(time.Now(), &r)
		return r
	}
	r := read(boxCompanyDoc("direct", ""))
	if !raisedOn(r, statelog.KindBoxLineShort) || r.BoxLineHarness != executor.ClaudeCodeName ||
		r.BoxLine != line || r.BoxLineMost != claude.MostResumed() || r.BoxLineResumes != claude.LargestWithin(line) {
		t.Fatalf("a direct Claude Code box beside a 2 GiB line reads %+v, want it raised naming claude-code "+
			"at %d MiB, resuming up to %d bytes", r, claude.MostResumed()>>20, claude.LargestWithin(line))
	}
	if r := read(boxCompanyDoc("container", `, run_args: ["--memory", "4g"]`)); raisedOn(r, statelog.KindBoxLineShort) {
		t.Errorf("the revision moving the harness into containers with memory of their own still raises %+v", r)
	}
	e.boxMemory.Store(&boxMemory{})
	if r := read(boxCompanyDoc("direct", "")); raisedOn(r, statelog.KindBoxLineShort) {
		t.Errorf("a node keeping no line raises %+v", r)
	}
}

// OF SEVERAL HOST HARNESSES PAST THE LINE, THE ONE FURTHEST PAST IT IS NAMED,
// so the memory the alarm says to add resumes every one.
//
// Mutation: keep the first past the line, or the last.
func TestBoxLineShortNamesTheHarnessFurthestPastTheLine(t *testing.T) {
	t.Parallel()
	const line = int64(256 << 20)
	var want string
	var most int64
	var runs []config.HostRun
	for _, name := range []string{executor.ClaudeCodeName, executor.CodexName, executor.OpenCodeName} {
		runs = append(runs, config.HostRun{Harness: name, Cell: config.PlacementDirect})
		if p, _ := executor.ResidentPeakOn(name, sandbox.Direct); p.MostResumed() > most {
			want, most = name, p.MostResumed()
		}
	}
	for _, order := range [][]config.HostRun{runs, {runs[2], runs[1], runs[0]}} {
		var r statelog.Reading
		boxLineShort(order, line, &r)
		if r.BoxLineHarness != want || r.BoxLineMost != most {
			t.Errorf("harnesses %v past a 256 MiB line name %s at %d MiB, want %s at %d MiB", order,
				r.BoxLineHarness, r.BoxLineMost>>20, want, most>>20)
		}
	}
}

// BOX_MEMORY_HELD READS THE LAUNCHES WAITING NOW: how many, the seat waiting
// longest and for how long at the reading's instant; nothing where none waits.
//
// Mutation: measure the wait from the reading's start, or fill a reading where
// none waits.
func TestBoxMemoryHeldReadsTheLaunchesWaitingNow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var r statelog.Reading
	boxMemoryHeld(sandbox.MemoryWaits{Launches: 2, Seat: "qa", Since: now.Add(-25 * time.Minute)}, now, &r)
	if r.BoxMemoryHeld != 2 || r.BoxMemoryHeldSeat != "qa" || r.BoxMemoryHeldFor != 25*time.Minute ||
		!raisedOn(r, statelog.KindBoxMemoryHeld) {
		t.Errorf("two launches, qa's waiting 25m, read %+v, want them raised", r)
	}
	var none statelog.Reading
	boxMemoryHeld(sandbox.MemoryWaits{}, now, &none)
	if none.BoxMemoryHeld != 0 || none.BoxMemoryHeldSeat != "" || none.BoxMemoryHeldFor != 0 {
		t.Errorf("no waiting launch filled %d, %q, %s", none.BoxMemoryHeld, none.BoxMemoryHeldSeat,
			none.BoxMemoryHeldFor)
	}
}

// RUN_HOLD_TURNED_AWAY READS THE HELD RUNS NO REPORT OF WHICH IS TAKEN: how many,
// and the seat and the time of the one longest so; nothing where there is none.
//
// Mutation: fill a reading where there is none, or leave the seat out.
func TestHoldsTurnedAwayReadsTheRunsNoReportOfWhichIsTaken(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var r statelog.Reading
	holdsTurnedAway(sandbox.HoldsTurnedAway{Runs: 2, Seat: "qa", Since: now.Add(-3 * time.Hour)}, now, &r)
	if r.HoldsTurnedAway != 2 || r.HoldsTurnedAwaySeat != "qa" || r.HoldsTurnedAwayFor != 3*time.Hour ||
		!raisedOn(r, statelog.KindRunHoldTurnedAway) {
		t.Errorf("two held runs, qa's for 3h, read %+v, want them raised", r)
	}
	var none statelog.Reading
	holdsTurnedAway(sandbox.HoldsTurnedAway{}, now, &none)
	if raisedOn(none, statelog.KindRunHoldTurnedAway) || none.HoldsTurnedAwayFor != 0 {
		t.Errorf("no held run turned away reads %+v", none)
	}
}

// BOTH OF A NODE'S ALARM PASSES READ ITS BOXES: a node without `data` on its
// own loop, and a data node on its retention heartbeat, or the alarms would
// be judged on only one kind of node.
//
// Mutation: leave the boxes out of either node's measures.
func TestBothAlarmPassesReadTheNodesBoxes(t *testing.T) {
	t.Parallel()
	e := &Engine{backends: &Backends{}}
	if e.ownMeasures().boxes == nil {
		t.Error("a node without data measures none of its boxes")
	}
	read := false
	r := onDutysClock(&retention{boxes: func(time.Time, *statelog.Reading) { read = true }})
	r.measures().read(t.Context(), &statelog.Reading{}, time.Now(), nil)
	if !read {
		t.Error("a data node's measures read none of its boxes")
	}
}
