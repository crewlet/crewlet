//go:build unix

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CONTAINER BOX WHOSE PAUSE FAILED IS NOT RECORDED PAUSED. A collection
// stamps paused_at once its box answers the pause, and a reader of the stamp
// takes it for a box the runtime froze ([PendingRun.Paused]), where a refused
// pause leaves the container running. The stand-in runtime refuses every
// `pause` and answers `inspect` from a file the case writes: running, the
// collection stamps nothing; already paused, as a collection made again finds
// it, the refused pause is still a pause and the stamp lands.
//
// Mutation: answer nil from the container box's Pause whatever the runtime
// said, and the first collection stamps a pause that never took.
func TestAContainerBoxWhosePauseFailedIsNotRecordedPaused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	calls, state := filepath.Join(dir, "calls"), filepath.Join(dir, "paused")
	runtime := filepath.Join(dir, "runtime")
	writeExecutable(t, runtime, "#!/bin/sh\necho \"$@\" >> "+shellword.Quote(calls)+"\n"+
		"case \"$1\" in\n"+
		"pause) echo 'Error response from daemon: the case refuses to pause the container' >&2; exit 1;;\n"+
		"inspect) read s < "+shellword.Quote(state)+"; echo \"$s\";;\n"+
		"esac\n")
	local := &Local{opts: LocalOptions{Placement: Container}, root: filepath.Join(dir, "boxes"),
		cli: containerCLI{path: runtime}}
	layout, err := local.layout("box1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(layout.meta(), 0o700); err != nil {
		t.Fatal(err)
	}
	madeBy(t, local, layout)
	says := func(paused string) {
		t.Helper()
		if err := os.WriteFile(state, []byte(paused+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rig := collectingRig(t, Container, local, "box1")

	says("false")
	collectRun(t, rig)
	logged, _ := os.ReadFile(calls)
	if !strings.Contains(string(logged), "pause "+ContainerPrefix+"box1") {
		t.Fatalf("the premise: the collection never asked the runtime to pause the container: %q", logged)
	}
	if run := rig.get("t1"); run.Paused() {
		t.Fatalf("the run is recorded paused at %v, though the runtime refused the pause and the container "+
			"runs", run.PausedAt)
	}

	says("true")
	box, err := local.reattach(t.Context(), "box1")
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Pause(t.Context()); err != nil {
		t.Fatalf("a container already paused answered its refused pause with %v; want nil, a pause", err)
	}
	collectRun(t, rig)
	if !rig.get("t1").Paused() {
		t.Fatal("a collection whose box is paused recorded no pause, so the case's first collection " +
			"proves nothing")
	}
}

// A DIRECT BOX WHOSE STOP WAS WITHHELD IS NOT RECORDED PAUSED. Its pause is a
// SIGSTOP to the job's group, withheld where the box cannot tell whether the
// group is still the job ([signalJob]): here its job record is a directory,
// which [readRecord] refuses as no regular file, for any user, root included.
// The pause answers that, naming the record, and the collection stamps nothing.
// With no job left to stop the pause is no failure, and the stamp lands.
// [TestARecycledPidIsNeverSignalled] holds the pause that signals nothing.
//
// Mutation: answer nil from the direct box's Pause whatever signalJob said,
// and the first collection stamps a pause that never took.
func TestADirectBoxWhoseStopWasWithheldIsNotRecordedPaused(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	box := mustCreate(t, local, Spec{})
	record := layoutOf(t, box).pidFile()
	if err := os.MkdirAll(record, 0o700); err != nil {
		t.Fatal(err)
	}
	rig := collectingRig(t, Direct, local, box.ID())

	collectRun(t, rig)
	if run := rig.get("t1"); run.Paused() {
		t.Fatalf("the run is recorded paused at %v, though its box's stop was withheld", run.PausedAt)
	}
	if err := box.Pause(t.Context()); err == nil || !strings.Contains(err.Error(), record) {
		t.Fatalf("a direct box whose job record cannot be read answered its pause with %v; want the "+
			"stop withheld, naming %s", err, record)
	}

	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := box.Pause(t.Context()); err != nil {
		t.Fatalf("a direct box with no job left to stop answered its pause with %v; want nil", err)
	}
	collectRun(t, rig)
	if !rig.get("t1").Paused() {
		t.Fatal("a collection whose box had no job left to stop recorded no pause, so the case's first " +
			"collection proves nothing")
	}
}

// collectingRig is a coordinator whose one backend for cell is provider, and
// run t1, its job finished, running in that backend's box boxID: a collection
// of t1 reads, and pauses, that box.
func collectingRig(t *testing.T, cell Placement, provider Provider, boxID string) *coordRig {
	t.Helper()
	ctx := t.Context()
	rig := newCoordRig(t)
	manager, err := NewManager(ManagerOptions{
		Providers: map[Placement]Provider{cell: provider},
		Runners:   map[string]Runner{"claude-code": rig.runner},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	rig.coordinator.SetManager(manager)
	if _, err := rig.pending.BeginLaunch(ctx, PendingRun{
		TurnID: "t1", AgentHandle: "swe", AgentID: sweID, Role: "SWE",
		Harness: "claude-code", TraceID: "tr-1", CreatedAt: rig.now,
	}, rigLease); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := rig.pending.AttachSandbox(ctx, "t1", BoxRef{
		SandboxID: boxID, CommandID: "cmd-1", Placement: string(cell),
		Harness: "claude-code", PauseTTLSec: DefaultPauseTTL.Seconds(),
	}, rigLease); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	rig.suspend("t1")
	rig.runner.Finish(Result{Success: true})
	return rig
}

// collectRun reads t1's box as its job's completion does, failing the case on
// an error: what is asked of it is the row the read leaves.
func collectRun(t *testing.T, rig *coordRig) {
	t.Helper()
	if _, _, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect); err != nil {
		t.Fatalf("collecting t1's box: %v", err)
	}
}
