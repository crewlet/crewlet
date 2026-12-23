package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// boxCompanyDoc is a company whose one seat runs Claude Code in a box placed
// in runIn, with local.run_args extra; a direct box reads no image, and a kubernetes
// one signs in with a key.
func boxCompanyDoc(runIn, runArgs string) string {
	backend, signIn := "local: {}", ""
	switch runIn {
	case "container":
		backend = "local: {image: img" + runArgs + "}"
	case "kubernetes":
		backend = "kubernetes: {namespace: acme-box, image: \"registry.example/box@sha256:" +
			strings.Repeat("01234567", 8) + "\", runtime_class: gvisor, " +
			"default_size: {cpu_millicores: 500, memory_mib: 1024}, " +
			"ceiling: {cpu_millicores: 2000, memory_mib: 4096}, max_run_seconds: 21600}"
		signIn = "      auth: {mode: api-key, api_key: \"${BOX_KEY}\"}\n"
	}
	return "name: Acme\nproviders:\n  sandbox:\n" +
		"    " + backend + "\n    default_run_in: " + runIn + "\n" +
		"  llm:\n    main:\n      model: claude-golden\n" + signIn +
		"roles:\n  - name: SWE\n    llm: [main]\n"
}

// raisedOn reports whether the node's own table raises kind on r.
func raisedOn(r statelog.Reading, kind statelog.Kind) bool {
	return slices.ContainsFunc(statelog.EvaluateLocal(r), func(a statelog.Alarm) bool { return a.Kind == kind })
}

// BOX_LINE_SHORT NAMES THE HOST HARNESS WHOSE LARGEST RESUMED SESSION THE NODE HAS
// NO ROOM FOR, judged on the company the node runs now against the room it
// kept at its start: it names the harness, its peak, and the largest session
// that room resumes. A container whose own limit the room holds never raises it,
// since more memory on the node would resume no more there; one whose limit is past
// the room does. Nor does a node keeping no room, and a revision moving the heavy
// harness off the host clears it. Claude Code resumes its largest session at 2,737
// MiB and a direct job's supervisor beside it; the room is 2 GiB.
//
// Mutations, each red: judge a container's run by its peak alone, judge a node
// keeping no room, read the company the node started with, or name the
// largest session past what the room holds.
func TestBoxLineShortNamesTheHostHarnessTheLineCannotResume(t *testing.T) {
	t.Parallel()
	const line = int64(2 << 30)
	claude, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
	e := &Engine{}
	e.boxMemory.Store(&boxMemory{room: sandbox.BoxRoom{Memory: line}})
	read := func(doc string) statelog.Reading {
		e.epoch.current.Store(&Company{Config: parseCompany(t, doc)})
		var r statelog.Reading
		e.boxReading(time.Now(), &r)
		return r
	}
	r := read(boxCompanyDoc("direct", ""))
	if !raisedOn(r, statelog.KindBoxLineShort) || r.BoxLineHarness != executor.ClaudeCodeName ||
		r.BoxLine != line || r.BoxLineMost != claude.MostResumed() || r.BoxLineResumes != claude.LargestWithin(line) {
		t.Fatalf("a direct Claude Code box in 2 GiB of room reads %+v, want it raised naming claude-code "+
			"at %d MiB, resuming up to %d bytes", r, claude.MostResumed()>>20, claude.LargestWithin(line))
	}
	if r := read(boxCompanyDoc("container", `, run_args: ["--memory", "2g"]`)); raisedOn(r, statelog.KindBoxLineShort) {
		t.Errorf("containers held to no more than the room raise %+v", r)
	}
	bare, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Container)
	if r := read(boxCompanyDoc("container", `, run_args: ["--memory", "8g"]`)); !raisedOn(r, statelog.KindBoxLineShort) ||
		r.BoxLineMost != bare.MostResumed() {
		t.Errorf("containers held to more than the room read %+v, want them raised at %d MiB", r, bare.MostResumed()>>20)
	}
	if r := read(boxCompanyDoc("kubernetes", "")); raisedOn(r, statelog.KindBoxLineShort) {
		t.Errorf("the revision moving the harness onto Kubernetes still raises %+v", r)
	}
	e.boxMemory.Store(&boxMemory{})
	if r := read(boxCompanyDoc("direct", "")); raisedOn(r, statelog.KindBoxLineShort) {
		t.Errorf("a node keeping no room raises %+v", r)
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

// BOX_ROOM_HELD READS THE RUNS WAITING NOW, a launch's and those an agent with none has
// mail waiting for alike: how many, the seat waiting longest and for how long at the
// reading's instant, and what the first in line is short of; nothing where none waits.
//
// Mutations, each red: count the launches alone, or the agents; measure the wait from
// the reading's start; leave out what is short; fill a reading where none waits.
func TestBoxRoomHeldReadsTheRunsWaitingNow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, waits := range []sandbox.RoomWaits{{Launches: 2}, {Agents: 2}, {Launches: 1, Agents: 1}} {
		waits.Seat, waits.Since = "qa", now.Add(-25*time.Minute)
		waits.Short = sandbox.BoxRoom{Memory: 1 << 30, CPU: 250}
		var r statelog.Reading
		boxRoomHeld(waits, now, &r)
		if r.BoxRoomHeld != 2 || r.BoxRoomHeldSeat != "qa" || r.BoxRoomHeldFor != 25*time.Minute ||
			r.BoxRoomLacksMemory != 1<<30 || r.BoxRoomLacksCPU != 250 || !raisedOn(r, statelog.KindBoxRoomHeld) {
			t.Errorf("%+v, qa's waiting 25m, read %+v, want two runs raised", waits, r)
		}
	}
	var none statelog.Reading
	boxRoomHeld(sandbox.RoomWaits{}, now, &none)
	if none.BoxRoomHeld != 0 || none.BoxRoomHeldSeat != "" || none.BoxRoomHeldFor != 0 || none.BoxRoomLacksMemory != 0 {
		t.Errorf("no waiting run filled %d, %q, %s", none.BoxRoomHeld, none.BoxRoomHeldSeat,
			none.BoxRoomHeldFor)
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
