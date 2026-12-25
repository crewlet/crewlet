package sandbox

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
)

// WHAT A JOB'S BOX WAS HANDED IS KEPT BESIDE THE RUN'S ROW, FOR THAT JOB ALONE.
// The set is up to 80 KiB before sealing and the row is read whole by every git
// request of a coding box and every listing, so the set is a part of its own,
// named for the job whose attach wrote it. The next launch's opening hands it on
// as the box's ([PriorBox.Handed]) and the new job has none until its own attach
// writes it: the previous job's set read as the new one's would scrub the new
// session of the wrong values. An earlier job's late write never replaces a
// later job's set.
//
// Mutation: write the set onto the row, skip the job check in [handedSet.of],
// read the set after the reset rather than before, or drop the ordinal check in
// [CoordStore.writeHanded], and a check below goes red.
func TestWhatABoxWasHandedIsKeptBesideItsRowForItsJobAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := memory.NewFleet()
	store := NewCoordStore(fleet, fleetOf(time.Now))
	fence := Fence{Owner: "n1", Epoch: 1}
	seat := uuid.NewString()

	first, err := store.BeginLaunch(ctx, PendingRun{TurnID: "t1", AgentID: seat, AgentHandle: "h",
		Harness: "claude-code"}, fence)
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := store.AttachSandbox(ctx, "t1", BoxRef{SandboxID: "box-1", CommandID: "cmd-1",
		Handed: "sealed-first"}, fence); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	if got, err := store.Handed(ctx, first); err != nil || got != "sealed-first" {
		t.Fatalf("the first job's set reads (%q, %v), want the one its attach wrote", got, err)
	}
	row, _, err := fleet.SandboxRun(ctx, "t1")
	if err != nil {
		t.Fatalf("SandboxRun: %v", err)
	}
	if bytes.Contains(row.Value, []byte("sealed-first")) {
		t.Errorf("the run's row carries what its box was handed: %s", row.Value)
	}
	if _, found, err := fleet.SandboxRunPart(ctx, "t1", coord.RunHanded); err != nil || !found {
		t.Errorf("no handed set beside the row: (%v, %v)", found, err)
	}

	second, err := store.BeginLaunch(ctx, PendingRun{TurnID: "t1", AgentID: seat, AgentHandle: "h",
		Harness: "claude-code", Continues: true}, fence)
	if err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	if second.Prior.SandboxID != "box-1" || second.Prior.Handed != "sealed-first" {
		t.Errorf("the relaunch was handed the box %+v, want box-1 with the first job's set", second.Prior)
	}
	if got, err := store.Handed(ctx, second); err != nil || got != "" {
		t.Errorf("before its attach the relaunch's set reads (%q, %v), want none: the first job's is not its own",
			got, err)
	}

	if err := store.AttachSandbox(ctx, "t1", BoxRef{SandboxID: "box-1", CommandID: "cmd-2",
		Handed: "sealed-both"}, fence); err != nil {
		t.Fatalf("AttachSandbox again: %v", err)
	}
	store.writeHanded(ctx, "t1", handedSet{Launch: first.LaunchID, LaunchSeq: first.LaunchSeq, Sealed: "late"})
	if got, err := store.Handed(ctx, second); err != nil || got != "sealed-both" {
		t.Errorf("the relaunch's set after a late write of the first job reads (%q, %v), want its own", got, err)
	}
	if got, err := store.Handed(ctx, first); err != nil || got != "" {
		t.Errorf("the first job's set reads (%q, %v) once the relaunch replaced it, want none", got, err)
	}
}

// A TOKEN IS RECORDED ONLY IN THE SET OF THE JOB ITS ROW HOLDS RUNNING, before it
// is written into the box. The row is read first: a job it holds launching,
// collected, lost or ending, or a poll's copy of a replaced job, takes nothing,
// add unasked, since an opening or a capture may have read its set for the last
// time. The part's compare-and-swap decides the rest: an unchanged answer writes
// nothing; one that cannot hold the token marks the set, which refuses every
// capture, is never asked again nor replaced by the job's late write; a later
// job's set takes nothing; a job with no set is marked so, add unasked.
//
// Mutation: lose either write's files or keep a lapsed one, skip the row's read or its
// job, grow any set beside the row, write an unchanged set, leave a job with no set
// unmarked, ask a marked set again, or let the late write replace a mark: each goes red.
func TestATokenIsRecordedOnlyInTheSetOfTheJobItsRowHoldsRunning(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newWaiterRig(t)
	asked := 0
	answer := func(next, why string) func(string) (string, string) {
		return func(string) (string, string) {
			asked++
			return next, why
		}
	}
	adds := func(run PendingRun, add func(string) (string, string)) bool {
		t.Helper()
		took, err := rig.pending.AddHanded(ctx, run, HandedFiles{}, add)
		if err != nil {
			t.Fatalf("AddHanded: %v", err)
		}
		return took
	}
	version := func(turnID string) uint64 {
		t.Helper()
		record, _, err := rig.pending.runs.SandboxRunPart(ctx, turnID, coord.RunHanded)
		if err != nil {
			t.Fatalf("reading the part: %v", err)
		}
		return record.Version
	}
	marked := func(run PendingRun, why string) {
		t.Helper()
		if _, err := rig.pending.Handed(ctx, run); !errors.Is(err, ErrHandedIncomplete) ||
			!strings.Contains(err.Error(), why) {
			t.Errorf("the job's set reads (%v), want it marked: %s", err, why)
		}
	}
	setFor := func(run PendingRun, sealed string) {
		rig.pending.writeHanded(ctx, run.TurnID, handedSet{Launch: run.LaunchID, LaunchSeq: run.LaunchSeq,
			Sealed: sealed})
	}

	if adds(rig.launching("t0"), answer("sealed-grown", "")) || asked != 0 {
		t.Errorf("a launching job's set took a token (asked %d)", asked)
	}

	run := rig.launch("t1")
	setFor(run, "sealed-first")
	if !adds(run, answer("sealed-grown", "")) || asked != 1 {
		t.Fatalf("the running job's set did not take the token (asked %d)", asked)
	}
	if got, err := rig.pending.Handed(ctx, run); err != nil || got != "sealed-grown" {
		t.Fatalf("the job's set reads (%q, %v), want the one add answered", got, err)
	}
	before := version("t1")
	if !adds(run, answer("sealed-grown", "")) || version("t1") != before {
		t.Error("an answer that left the set as it was was written again")
	}

	for name, shape := range map[string]func(*PendingRun){
		"read back by a collection": func(r *PendingRun) { r.Launch.Collected = true },
		"lost":                      func(r *PendingRun) { r.Lost = &JobLoss{Cause: LossBoxGone} },
		"ending":                    func(r *PendingRun) { r.Ending = &RecordedEnding{ID: "e-1"} },
		"replaced by a newer job that runs": func(r *PendingRun) {
			r.LaunchID, r.LaunchSeq = "a-newer-job", r.LaunchSeq+1
		},
	} {
		turnID := "t-" + strings.ReplaceAll(name, " ", "-")
		job := rig.launch(turnID)
		setFor(job, "sealed-"+turnID)
		if _, _, err := rig.pending.mutateAny(ctx, turnID, func(r *PendingRun) bool {
			shape(r)
			return true
		}); err != nil {
			t.Fatalf("%s: shaping the row: %v", name, err)
		}
		asked = 0
		if adds(job, answer("sealed-grown", "")) || asked != 0 {
			t.Errorf("a job %s took a token (asked %d)", name, asked)
		}
	}

	asked = 0
	if !adds(run, answer("", handedOverflowed)) || asked != 1 {
		t.Fatalf("a set that cannot hold the token refused it (asked %d): the run is left without it", asked)
	}
	marked(run, handedOverflowed)
	if !adds(run, answer("sealed-again", "")) || asked != 1 {
		t.Errorf("a marked set was asked again (%d asks)", asked)
	}
	setFor(run, "sealed-late")
	marked(run, handedOverflowed)

	setFor(PendingRun{TurnID: "t1", LaunchID: "a-later-job", LaunchSeq: run.LaunchSeq + 1}, "sealed-later")
	asked = 0
	if adds(run, answer("sealed-grown", "")) || asked != 0 {
		t.Errorf("a later job's set took this job's token (asked %d)", asked)
	}
	if _, err := rig.pending.BeginLaunch(ctx, PendingRun{TurnID: "t1", AgentHandle: "swe", AgentID: sweID,
		Role: "SWE", Harness: "claude-code", Continues: true}, rigLease); err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	if adds(run, answer("sealed-grown", "")) || asked != 0 {
		t.Errorf("a poll's copy of a job its relaunch replaced took a token (asked %d)", asked)
	}

	unkept := rig.launch("t2")
	if !adds(unkept, answer("sealed-grown", "")) || asked != 0 {
		t.Fatalf("a job with no set refused the token, or asked add of a set it has not (asked %d)", asked)
	}
	marked(unkept, handedUnkept)
	setFor(unkept, "sealed-late")
	marked(unkept, handedUnkept)

	// WHERE EACH WAS WRITTEN IS KEPT BY BOTH WRITES, the lapsed ones dropped.
	late := rig.launch("t3")
	var polled, handed HandedFiles
	polled.wrote("polled", "a-token", time.Time{})
	handed.wrote("handed", "a-token", time.Time{})
	handed.wrote("lapsed", "a-token", time.Unix(1, 0))
	handed.Whole = true
	if took, err := rig.pending.AddHanded(ctx, late, polled, answer("", "")); err != nil || !took {
		t.Fatalf("AddHanded = %v, %v", took, err)
	}
	rig.pending.writeHanded(ctx, "t3", handedSet{Launch: late.LaunchID, LaunchSeq: late.LaunchSeq, Files: handed})
	marked(late, handedUnkept)
	kept, err := rig.pending.readHanded(ctx, "t3")
	if err != nil {
		t.Fatalf("readHanded: %v", err)
	}
	if in := kept.Files; !in.Whole || !in.names("polled", "a-token") || !in.names("handed", "a-token") ||
		len(in.Digests) != 2 {
		t.Errorf("the job's record names the files %+v, want the launch's and the poll's, the whole of them", in)
	}

	// WHERE THE JOB'S OWN RECORD IS MISSING, what an earlier job's names stays, and is
	// no longer the whole.
	bare := rig.launch("t4")
	rig.pending.writeHanded(ctx, "t4", handedSet{Launch: "an-earlier-job", LaunchSeq: bare.LaunchSeq - 1, Files: handed})
	if took, err := rig.pending.AddHanded(ctx, bare, polled, answer("", "")); err != nil || !took {
		t.Fatalf("AddHanded = %v, %v", took, err)
	}
	if kept, err = rig.pending.readHanded(ctx, "t4"); err != nil {
		t.Fatalf("readHanded: %v", err)
	}
	if in := kept.filesFor(bare.LaunchID); in.Whole || !in.names("polled", "a-token") || !in.names("handed", "a-token") {
		t.Errorf("after a lost record the job's names the files %+v, want the earlier job's and the poll's, not the whole", in)
	}
}
