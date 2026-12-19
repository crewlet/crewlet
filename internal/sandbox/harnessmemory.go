package sandbox

import (
	"context"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A HARNESS'S OWN MEMORY TRAVELS WITH ITS SEAT (ADR-0211): a launch hands the box
// the seat's stored set for its harness ([RunRequest.Memory]), the runner
// restores it and records what it restored, and a take's final points take
// what the run changed and apply it onto the executor log through the
// engine ([MemoryWrites]). The box's record of its launch is the model's to
// rewrite, so its digest rides the run's record ([LaunchRecord.MemoryLaunch]),
// and a take whose box no longer holds that record applies nothing.

// HarnessMemory is a seat's stored memory for one harness, as a launch hands
// it to the box: every file whole, at its path under the runner's root.
type HarnessMemory struct {
	Files []HarnessMemoryFile

	// Placed is, by a memory directory's stored path, where its harness last
	// said it kept it, under the box's home: the runner restores it there as
	// well as where it places it.
	Placed map[string]string
}

// HarnessMemoryFile is one stored file of a [HarnessMemory].
type HarnessMemoryFile struct {
	Path    string `untrusted:"name"`
	Content string `untrusted:"fence"`

	// Executable is whether the box is given it with its executable bit.
	Executable bool
}

// MemoryTake is what a runner took of its harness's memory at a take's final
// point ([MemoryTaker]): each file the run changed against what its launch
// restored, scrubbed of the values the job was handed, and each it could not
// take, named. Launch is the digest of the box's record of its launch, empty
// where the box holds none (a launch that carried nothing).
type MemoryTake struct {
	Harness string
	Launch  string
	Changes []executorkeep.FileChange
	LeftOut executorkeep.LeftOuts

	// Placed is where the harness said it kept each memory directory it kept
	// elsewhere than its launch placed it, which the seat's set keeps as its
	// place ([HarnessMemory.Placed]) until another take names another.
	Placed map[string]string

	// Web says the run's stream shows the harness's own web tool, which reads
	// words nobody in the company wrote and no fence names.
	Web bool
}

// Empty reports whether the take carries nothing to apply or name.
func (t MemoryTake) Empty() bool { return len(t.Changes) == 0 && t.LeftOut.Empty() && len(t.Placed) == 0 }

// MemoryTaker is a runner that carries its harness's own memory.
type MemoryTaker interface {
	// TakeMemory takes box's memory as [MemoryTake] says, scrubbing each
	// captured file of scrub.
	TakeMemory(ctx context.Context, box Sandbox, scrub []string) (MemoryTake, error)
}

// MemoryCapture is a turn's take of its seat's harness memory, as the
// engine applies it ([MemoryWrites]).
type MemoryCapture struct {
	Handle     string
	Harness    string
	Provenance executorkeep.TurnProvenance
	Changes    []executorkeep.FileChange
	LeftOut    executorkeep.LeftOuts
	Placed     map[string]string
}

// MemoryWrites applies a turn's take of its harness memory onto the
// executor log: the engine's, which seals what the request has no room for
// inline and routes the apply. It answers what the apply left out, each
// file no node applied named [executorkeep.LeftUnapplied] or
// [executorkeep.LeftReadersUnknown].
type MemoryWrites interface {
	ApplyMemory(ctx context.Context, c MemoryCapture) (executorkeep.LeftOuts, error)
}

// keepMemory takes run's harness memory from box at a read that is the job's
// last and applies it, recording on the run what was left out. A job still
// running (over false: its stop or cap did not end it) has every change named
// [executorkeep.LeftStillRunning] instead, a harness mid-write leaving files
// no merge can trust. Best effort: a failure is logged and costs this turn's
// memory, never the take of its session.
func (c *Coordinator) keepMemory(ctx context.Context, run PendingRun, box Sandbox, runner Runner, over bool) {
	taker, ok := runner.(MemoryTaker)
	if !ok || c.memory == nil {
		return
	}
	scrub, err := c.scrubValues(ctx, run, box)
	if err != nil {
		log.WarnContext(ctx, "harness_memory_not_kept", "run", run.TurnID, "detail", err.Error())
		return
	}
	take, err := taker.TakeMemory(ctx, box, scrub)
	if err != nil {
		log.WarnContext(ctx, "harness_memory_not_kept", "run", run.TurnID, "detail", err.Error())
		return
	}
	if !over {
		take = take.leftAll(executorkeep.LeftStillRunning)
	}
	c.applyMemory(ctx, run, take)
}

// leftAll is take with every change named left out for why instead, ahead of
// what it already left out: applied, it changes no file and keeps the naming.
func (t MemoryTake) leftAll(why executorkeep.LeftOutReason) MemoryTake {
	var left executorkeep.LeftOuts
	for _, f := range t.Changes {
		left.Add(f.Path, why)
	}
	left.Join(t.LeftOut)
	t.Changes, t.LeftOut, t.Placed = nil, left, nil
	return t
}

// applyMemory applies take of run's box, against the row as it stands now:
// its ledger has grown with every call since the read's copy was claimed. A
// take naming files left out is applied with them whether or not it changes
// any, so the executor log keeps them beside the seat's set once the run's
// record is gone.
func (c *Coordinator) applyMemory(ctx context.Context, run PendingRun, take MemoryTake) {
	if take.Launch == "" {
		return
	}
	current, found, err := c.pending.Get(ctx, run.TurnID)
	switch {
	case err != nil:
		log.WarnContext(ctx, "harness_memory_not_kept", "run", run.TurnID, "detail",
			"the run's record could not be read: "+err.Error())
		return
	case !found || current.LaunchID != run.LaunchID:
		return
	case take.Launch != current.Launch.MemoryLaunch:
		// THE BOX'S RECORD OF ITS LAUNCH IS NOT THE ONE THE LAUNCH WROTE: the
		// run rewrote it, or another launch did. Nothing is applied against a
		// base this turn cannot vouch for.
		take = take.leftAll(executorkeep.LeftUnbased)
	}
	if take.Empty() {
		c.recordMemoryLeftOut(ctx, current, executorkeep.LeftOuts{})
		return
	}
	prov := current.MemoryAuthors.TurnProvenance
	prov.Turn, prov.Web = current.TurnID, prov.Web || take.Web
	left, err := c.memory.ApplyMemory(ctx, MemoryCapture{Handle: current.AgentHandle, Harness: take.Harness,
		Provenance: prov, Changes: take.Changes, LeftOut: take.LeftOut, Placed: take.Placed})
	if err != nil {
		log.WarnContext(ctx, "harness_memory_not_kept", "run", run.TurnID, "files", len(take.Changes),
			"detail", err.Error())
		return
	}
	c.recordMemoryLeftOut(ctx, current, left)
}

// recordMemoryLeftOut puts left on run's record, logging each file named so
// the operator sees what the turn's memory lost without opening the run.
func (c *Coordinator) recordMemoryLeftOut(ctx context.Context, run PendingRun, left executorkeep.LeftOuts) {
	if !left.Empty() {
		log.InfoContext(ctx, "harness_memory_left_out", "run", run.TurnID, "files", left.Files,
			"more", left.More)
	}
	if _, err := c.pending.RecordMemoryLeftOut(ctx, run.TurnID, run.LaunchID, left); err != nil {
		log.WarnContext(ctx, "harness_memory_left_out_unrecorded", "run", run.TurnID, "detail", err.Error())
	}
}
