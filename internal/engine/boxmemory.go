package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE NODE'S LINE FOR ITS BOXES' HARNESS RUNS (internal/nodebudget's
// Lines.Boxes, #1771): sized with the runtime's limit from the node's first
// company, since Gitlet's lanes are sized once a process; a node whose memory
// cannot hold the engine's lines and the line's floor beside them is refused
// at boot, naming what to change. A later revision placing a heavier harness
// is refused only where its floor no longer fits, and told the node reserves
// less than it wants until it restarts. Two of the node's own alarms read
// it ([Engine.boxReading]): `box_line_short`, a harness whose largest resumed
// session the line cannot hold, and `box_memory_held`, launches waiting on it.

// ErrBoxMemoryShort is a node whose memory cannot hold the engine's lines and
// the floor of its boxes' harness runs beside them.
var ErrBoxMemoryShort = errors.New("engine: this node's memory cannot hold its boxes' harness runs")

// boxMemory is what the node sized its box line by: its memory, the engine's
// other lines, and the line.
type boxMemory struct {
	memory, engine, line int64
}

// keepBoxes holds the node's box line as boot and lines sized it on a node of
// m, or refuses a node short of its floor ([nodebudget.Node.BoxFloor]).
func (e *Engine) keepBoxes(boot *config.Bootstrap, m nodememory.Memory, lines nodebudget.Lines) error {
	engine := lines.Kept() - lines.Boxes
	floor, by := e.budgetNode(boot).BoxFloor()
	if err := boxesFit(boot, m.Bytes, engine, floor, by, lines.ReadLane > 0); err != nil {
		return err
	}
	e.boxMemory.Store(&boxMemory{memory: m.Bytes, engine: engine, line: lines.Boxes})
	return nil
}

// boxesWanted judges a later revision's harnesses against the line the node
// sized: refused where its floor no longer fits beside the engine's lines,
// logged where it is past the line kept. Nothing on a node not yet sized.
func (e *Engine) boxesWanted(ctx context.Context, cfg *config.Company) error {
	kept := e.boxMemory.Load()
	if kept == nil {
		return nil
	}
	n := e.budgetNode(e.boot)
	n.Harnesses = cfg.HostHarnesses()
	floor, by := n.BoxFloor()
	if err := boxesFit(e.boot, kept.memory, kept.engine, floor, by, false); err != nil {
		return err
	}
	if floor > kept.line {
		log.WarnContext(ctx, "node_box_memory_reserved_short", "line", kept.line, "floor", floor,
			"harness", by, "detail", "this revision places a harness whose runs need more of the node's "+
				"memory than it reserved for its boxes when it started; launches wait for room within "+
				"what it reserved until the node restarts and sizes its lines again")
	}
	return nil
}

// boxesFit refuses a node of memory bytes keeping engine of it that cannot
// keep floor beside, naming the setting, the harness and the shortfall.
func boxesFit(boot *config.Bootstrap, memory, engine, floor int64, by string, gitlet bool) error {
	short := engine + floor - memory
	if floor == 0 || short <= 0 {
		return nil
	}
	runs := max(1, boot.Node.MaxBoxRuns)
	levers := "give the node more memory (its container's or EngineClass's memory limit)"
	if boot.Node.MaxBoxRuns > 0 {
		levers += fmt.Sprintf(", or lower node.max_box_runs from %d", boot.Node.MaxBoxRuns)
	}
	if gitlet {
		levers += ", or run fewer Gitlet processes (gitlet.max_processes)"
	}
	return fmt.Errorf("%w: it has %d MiB and keeps %d MiB for the engine's lines and %d MiB for %d run(s) of "+
		"%s at its one-turn peak, %d MiB short: %s", ErrBoxMemoryShort, memory>>20, engine>>20, floor>>20, runs,
		by, short>>20, levers)
}

// ErrMaintenanceFloorShort is a Gitlet node whose memory cannot keep its
// background work's floor (cache.MaintenanceFloor) beside the engine's lines
// and its git transfers.
var ErrMaintenanceFloorShort = errors.New("engine: this node's memory cannot hold Gitlet's background work")

// maintenanceFits refuses a Gitlet node short of its background's floor, its
// serving share given way (cache.FloorShortfall): it would refuse the
// compaction of a repository its transfers serve, and in time its pushes. A
// hand-set gitlet.max_processes, then gitlet.max_transfers, past the most that
// keep the floor is named with that most; otherwise the memory is short, by
// MiB rounded up. Each refusal says when it is made ([refusedWhen]).
func maintenanceFits(boot *config.Bootstrap, git *gitletMemory, seats bool) error {
	memory, kept := git.memory.Bytes, git.lines.Kept()
	short := cache.FloorShortfall(memory, kept, git.transfers)
	if short <= 0 {
		return nil
	}
	floor, transfers := cache.MaintenanceFloor(), int64(git.transfers)*gitproc.TransferMemory
	if boot.Gitlet.MaxProcesses > 0 && git.held > 0 {
		return fmt.Errorf("%w: gitlet.max_processes is %d, past the %d this node's memory holds with their "+
			"read lane and transfers and its background work's floor beside them: it has %d MiB and keeps %d "+
			"MiB for the engine's lines and the read lane and %d MiB for the transfers, %d MiB short of the %d "+
			"MiB one compaction of a repository of %d objects needs. Set gitlet.max_processes to %d, unset it, "+
			"or give the node more memory%s", ErrMaintenanceFloorShort, boot.Gitlet.MaxProcesses, git.held,
			memory>>20, kept>>20, transfers>>20, mibUp(short), floor>>20, cache.FloorObjects, git.held,
			refusedWhen)
	}
	if held := cache.TransfersHeld(memory, kept); boot.Gitlet.MaxTransfers > 0 && held > 0 {
		return fmt.Errorf("%w: gitlet.max_transfers is %d, past the %d this node's memory holds with its "+
			"background work's floor beside them: it has %d MiB and keeps %d MiB for the engine's lines and %d "+
			"MiB for the transfers, %d MiB short of the %d MiB one compaction of a repository of %d objects "+
			"needs. Set gitlet.max_transfers to %d or fewer, unset it, or give the node more memory%s",
			ErrMaintenanceFloorShort, boot.Gitlet.MaxTransfers, held, memory>>20, kept>>20, transfers>>20,
			mibUp(short), floor>>20, cache.FloorObjects, held, refusedWhen)
	}
	levers, boxes := "give the node more memory (its container's or EngineClass's memory limit)", ""
	if seats {
		levers += ", lower node.max_concurrent"
	}
	if git.lines.Boxes > 0 {
		boxes = fmt.Sprintf(" (%d MiB of them for its boxes' harness runs)", git.lines.Boxes>>20)
		if boot.Node.MaxBoxRuns > 0 {
			levers += fmt.Sprintf(", lower node.max_box_runs from %d", boot.Node.MaxBoxRuns)
		}
	}
	return fmt.Errorf("%w: it has %d MiB and keeps %d MiB for the engine's lines%s and %d MiB for %d git "+
		"transfer(s), %d MiB short of the %d MiB one compaction of a repository of %d objects needs beside "+
		"them, %d MiB in all: %s, or run Gitlet on a node of its own%s", ErrMaintenanceFloorShort, memory>>20,
		kept>>20, boxes, transfers>>20, git.transfers, mibUp(short), floor>>20, cache.FloorObjects,
		mibUp(git.needed), levers, refusedWhen)
}

// refusedWhen ends each of maintenanceFits' refusals, made once a process
// where the node sizes its lines: as it boots on a company or, on a node that
// has run none, at the activation that first sizes them, whose retries would
// size the same memory the same way ([applyRetries]).
const refusedWhen = " (refused as the node boots on a company or, on a node that has run none, at the " +
	"activation that first sizes its lines, which no retry of that activation clears)"

// mibUp is n bytes in whole mebibytes, rounded up: a shortfall named one less
// would leave the node short.
func mibUp(n int64) int64 { return (n + 1<<20 - 1) >> 20 }

// boxReading fills the alarm reading's half about the node's box line: the
// harness the company it runs now places in boxes on its host whose largest
// resumed session the line cannot hold (`box_line_short`), and the launches
// waiting for the line at now (`box_memory_held`). Nothing on a node that
// keeps no line, where no launch is weighed.
func (e *Engine) boxReading(now time.Time, out *statelog.Reading) {
	kept := e.boxMemory.Load()
	if kept == nil || kept.line == 0 {
		return
	}
	if c := e.Company(); c != nil && c.Config != nil {
		boxLineShort(c.Config.HostHarnesses(), kept.line, out)
	}
	if rt := e.sandbox.Load(); rt != nil && rt.coordinator != nil {
		boxMemoryHeld(rt.coordinator.MemoryWaits(), now, out)
	}
}

// boxMemoryHeld fills out with the launches waiting for the box line at now;
// nothing where none waits.
func boxMemoryHeld(w sandbox.MemoryWaits, now time.Time, out *statelog.Reading) {
	if w.Launches == 0 {
		return
	}
	out.BoxMemoryHeld, out.BoxMemoryHeldSeat = w.Launches, w.Seat
	out.BoxMemoryHeldFor = max(now.Sub(w.Since), 0)
}

// boxLineShort fills out with the harness of harnesses whose run resuming the
// largest session it resumes passes line furthest, ties to the first named;
// nothing where every one fits.
func boxLineShort(harnesses []string, line int64, out *statelog.Reading) {
	for _, name := range harnesses {
		peak, ok := executor.ResidentPeakOf(name)
		if !ok {
			continue
		}
		most := peak.MostResumed()
		if most <= line || (out.BoxLineHarness != "" && most-line <= out.BoxLineMost-out.BoxLine) {
			continue
		}
		out.BoxLineHarness, out.BoxLine, out.BoxLineMost = name, line, most
		out.BoxLineResumes = peak.LargestWithin(line)
	}
}
