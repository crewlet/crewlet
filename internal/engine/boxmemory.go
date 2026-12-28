package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE ROOM A NODE HAS FOR ITS BOXES (#1771, #3093): the memory it keeps for them
// (internal/nodebudget's Lines.Boxes), sized with the runtime's limit from the
// node's first company, since Gitlet's lanes are sized once a process, and the
// processors it may use, each no more than node.boxes gives them. A node whose
// memory cannot hold one run beside the engine is refused at boot, naming what to
// change. A later revision placing a heavier harness is refused only where one run
// of it no longer fits, and told the node reserves less than it wants until it
// restarts. Two of the node's own alarms read it ([Engine.boxReading]):
// `box_line_short`, a harness whose largest resumed session it cannot hold, and
// `box_room_held`, runs waiting for it.

// ErrBoxMemoryShort is a node whose memory cannot hold the engine's lines and
// the floor of its boxes' runs beside them.
var ErrBoxMemoryShort = errors.New("engine: this node's memory cannot hold its boxes' runs")

// ErrBoxLimitShort is a node whose configuration gives its boxes less memory than
// one run takes.
var ErrBoxLimitShort = errors.New("engine: node.boxes.max_memory_mib is less than one run takes")

// ErrRunsFloorShort is a node hosting boxes with no line of its own for their
// runs whose memory cannot hold the engine's lines with the floors of the
// runs it hosts among them: the readings' and the first set of stage buffers.
var ErrRunsFloorShort = errors.New("engine: this node's memory cannot hold the engine's lines for the runs it hosts")

// boxMemory is what the node sized its boxes' room by, its memory and where it
// read it, the engine's other lines, the ones that it can do without among them (for its
// modules' programs, for Ask Crewlet's box and for its agents' email), and whether it serves
// Gitlet, and the room.
type boxMemory struct {
	memory, engine             int64
	programs, assistant, email int64
	from                       string
	gitlet                     bool
	room                       sandbox.BoxRoom
}

// runsRoom is the room a node that keeps line bytes for its boxes has for the runs
// in them, said once as it starts; none where it keeps no line. A node whose
// processors cannot be counted has as many as the Go runtime was given.
func (e *Engine) runsRoom(boot *config.Bootstrap, line int64) sandbox.BoxRoom {
	if line == 0 {
		return sandbox.BoxRoom{}
	}
	cores, err := machine.Cores()
	if err != nil {
		cores = float64(e.cores)
		log.Warn("engine_box_cores_unread", "error", err.Error(), "taken", cores)
	}
	room := roomFor(line, cores, boot.Node.Boxes)
	log.Info("engine_box_room", "room", room, "line_mib", line>>20, "cores", cores,
		"max_memory_mib", boot.Node.Boxes.MaxMemoryMiB, "max_cores", boot.Node.Boxes.MaxCores)
	return room
}

// roomFor is line bytes and cores processors, each no more than most gives. A
// LIMIT IS NEVER A RESERVATION: one past what the node has changes nothing.
func roomFor(line int64, cores float64, most config.NodeBoxes) sandbox.BoxRoom {
	room := sandbox.BoxRoom{Memory: line, CPU: max(1, int64(cores*1000))}
	if set := most.Memory(); set > 0 {
		room.Memory = min(room.Memory, set)
	}
	if set := most.CPU(); set > 0 {
		room.CPU = min(room.CPU, set)
	}
	return room
}

// floorsOf is the floors of n, as boot configures it, on a node of m whose
// lines are lines.
func floorsOf(n nodebudget.Node, boot *config.Bootstrap, m nodememory.Memory, lines nodebudget.Lines) floors {
	f := floors{memory: m, engine: lines.Kept() - lines.Boxes, gitlet: lines.ReadLane > 0}
	f.boxes, f.harness = n.BoxFloor()
	if n.Work.Boxes {
		f.readings = nodebudget.ReadingsFloorLine()
		f.turns = turnsThatFit(n, m.Bytes, lines.ReadLane/gitproc.ReadMemory, boot.Node.MaxConcurrent)
	}
	return f
}

// turnsThatFit is the most turns at once, below the node's own (configured,
// node.max_concurrent), at which n's floors fit a node of memory bytes with
// readSlots read slots of Gitlet; zero where none does, or its own fit.
func turnsThatFit(n nodebudget.Node, memory int64, readSlots int64, configured int) int {
	floor, _ := n.BoxFloor()
	for turns := node.TurnsAtOnce(configured) - 1; turns >= 1; turns-- {
		n.Work.Turns = turns
		if l := n.Of(memory, int(readSlots)); l.Kept()-l.Boxes+floor <= memory {
			return turns
		}
	}
	return 0
}

// boxesWanted judges a later revision's runs against the room the node has:
// refused where one of them no longer fits beside the engine's lines but the ones that
// it can do without, or in what node.boxes gives, logged where it is past the memory
// kept. Nothing on a node not yet sized.
func (e *Engine) boxesWanted(ctx context.Context, cfg *config.Company) error {
	kept := e.boxMemory.Load()
	if kept == nil {
		return nil
	}
	n := e.budgetNode(e.boot)
	n.Runs = cfg.HostRuns()
	floor, by := n.BoxFloor()
	f := floors{memory: nodememory.Memory{Bytes: kept.memory, From: kept.from},
		engine: kept.engine - kept.programs - kept.assistant - kept.email, boxes: floor, harness: by}
	if err := f.fit(e.boot); err != nil {
		return err
	}
	e.linesUnreserved(ctx, cfg, kept.memory)
	if floor > kept.room.Memory {
		log.WarnContext(ctx, "node_box_memory_reserved_short", "line", kept.room.Memory, "floor", floor,
			"harness", by, "detail", "this revision places a harness whose runs need more of the node's "+
				"memory than it reserved for its boxes when it started; launches wait for room within "+
				"what it reserved until the node restarts and sizes its lines again")
	}
	return nil
}

// floors is what a node keeps that it cannot do without: its memory and
// where it read it, the engine's lines at their floors (readings of them for
// the readings' floor, nodebudget's package doc), and boxes for its box
// line's floor, the runs of harness; gitlet whether it serves Gitlet, and
// turns the most turns at once its floors fit at, below its own (zero, none).
type floors struct {
	memory                  nodememory.Memory
	engine, readings, boxes int64
	harness                 string
	gitlet                  bool
	turns                   int
}

// fit refuses a node that cannot keep its floors: the engine's lines and its
// box line's floor beside them, or, hosting boxes with no line of its own and
// serving no Gitlet, the engine's lines alone (a Gitlet node keeps them beside
// a transfer and its background's floor, or [maintenanceFits] refuses it). It
// names its memory and where it read it, the readings' floor among the
// engine's lines, the shortfall, and each lever with the most of it that fits.
// A node that keeps them and gives its boxes less than one run is refused too.
func (f floors) fit(boot *config.Bootstrap) error {
	short := f.engine + f.boxes - f.memory.Bytes
	if f.boxes == 0 && (f.readings == 0 || f.gitlet) || short <= 0 {
		if most := boot.Node.Boxes.Memory(); most > 0 && most < f.boxes {
			return fmt.Errorf("%w: it is %d, and one run of %s takes up to %d MiB before it has a "+
				"conversation to continue: set it to %d or more, or leave it out", ErrBoxLimitShort, most>>20,
				f.harness, mibUp(f.boxes), mibUp(f.boxes))
		}
		return nil
	}
	levers := moreMemory(f.memory)
	if f.turns > 0 {
		levers += fmt.Sprintf(", set node.max_concurrent to %d or fewer", f.turns)
	}
	if f.gitlet {
		levers += ", or run fewer Gitlet processes (gitlet.max_processes)"
	}
	engine := fmt.Sprintf("%d MiB for the engine's lines", f.engine>>20)
	if f.readings > 0 {
		engine += fmt.Sprintf(" (%d MiB of them the readings' floor: one reading of a run at its bound and "+
			"one typical)", f.readings>>20)
	}
	if f.boxes == 0 {
		return fmt.Errorf("%w: it has %d MiB and keeps %s, %d MiB short: %s", ErrRunsFloorShort,
			f.memory.Bytes>>20, engine, mibUp(short), levers)
	}
	return fmt.Errorf("%w: it has %d MiB and keeps %s and %d MiB for one run of %s at its one-turn peak, "+
		"%d MiB short: %s", ErrBoxMemoryShort, f.memory.Bytes>>20, engine, f.boxes>>20, f.harness,
		mibUp(short), levers)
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
	levers, boxes := moreMemory(git.memory), ""
	if seats {
		levers += ", lower node.max_concurrent"
	}
	var of []string
	if git.lines.Boxes > 0 {
		of = append(of, fmt.Sprintf("%d MiB of them for its boxes' runs", git.lines.Boxes>>20))
	}
	if git.lines.ReadingBudget > 0 {
		of = append(of, fmt.Sprintf("%d MiB the readings' floor", nodebudget.ReadingsFloorLine()>>20))
	}
	if len(of) > 0 {
		boxes = " (" + strings.Join(of, ", ") + ")"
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

// moreMemory is the lever of more memory for a node of m, named by what bound
// it: its container's limit, or the machine's own memory where none is less.
func moreMemory(m nodememory.Memory) string {
	switch {
	case m.Machines():
		return "give the node more memory (the machine's own memory, read from " + m.From +
			"; no container limit is less)"
	case m.From != "":
		return "give the node more memory (its container's or EngineClass's memory limit, read from " +
			m.From + ")"
	}
	return "give the node more memory"
}

// mibUp is n bytes in whole mebibytes, rounded up: a shortfall named one less
// would leave the node short.
func mibUp(n int64) int64 { return (n + 1<<20 - 1) >> 20 }

// boxReading fills the alarm reading's half about the node's boxes: the
// harness the company it runs now places in boxes on its host whose largest
// resumed session the node has no room for (`box_line_short`), and the runs waiting
// for room at now (`box_room_held`), nothing of which on a node that keeps no room,
// where every launch starts at once; and, on any node, its agents waiting for room in
// the quota of the boxes' namespace (`box_quota_held`), the counts of its capped runs
// kept apart from their readings ([Engine.readingCounts]), the held runs whose
// reports are turned away (`run_hold_turned_away`) and the conversations waiting for
// their box, with the boxes waiting to be sealed (`sealed_box_waits`).
func (e *Engine) boxReading(now time.Time, out *statelog.Reading) {
	e.readingCounts(out)
	e.sealedBoxesHeld(now, out)
	if w := e.sandboxWaiter.Load(); w != nil {
		holdsTurnedAway(w.HoldsTurnedAway(), now, out)
	}
	rt := e.sandbox.Load()
	if rt != nil && rt.coordinator != nil {
		boxQuotaHeld(rt.coordinator.PodWaits(), now, out)
	}
	kept := e.boxMemory.Load()
	if kept == nil || kept.room.Memory == 0 {
		return
	}
	if c := e.Company(); c != nil && c.Config != nil {
		boxLineShort(c.Config.HostRuns(), kept.room.Memory, out)
	}
	if rt != nil && rt.coordinator != nil {
		boxRoomHeld(rt.coordinator.RoomWaits(), now, out)
	}
}

// holdsTurnedAway fills out with the held runs whose reports are turned away at
// now; nothing where there is none.
func holdsTurnedAway(h sandbox.HoldsTurnedAway, now time.Time, out *statelog.Reading) {
	if h.Runs == 0 {
		return
	}
	out.HoldsTurnedAway, out.HoldsTurnedAwaySeat = h.Runs, h.Seat
	out.HoldsTurnedAwayFor = max(now.Sub(h.Since), 0)
}

// boxRoomHeld fills out with the runs waiting for room at now, those a launch waits
// for and those an agent's messages do, and what the first in line lacks; nothing
// where none waits.
func boxRoomHeld(w sandbox.RoomWaits, now time.Time, out *statelog.Reading) {
	if w.Launches+w.Agents == 0 {
		return
	}
	out.BoxRoomHeld, out.BoxRoomHeldSeat = w.Launches+w.Agents, w.Seat
	out.BoxRoomHeldFor = max(now.Sub(w.Since), 0)
	out.BoxRoomLacksMemory, out.BoxRoomLacksCPU = w.Short.Memory, w.Short.CPU
}

// boxQuotaHeld fills out with the agents whose messages wait at now for room in the
// quota of the boxes' namespace, and what it lacks for the first in line; nothing where
// none waits.
func boxQuotaHeld(w sandbox.RoomWaits, now time.Time, out *statelog.Reading) {
	if w.Agents == 0 {
		return
	}
	out.BoxQuotaHeld, out.BoxQuotaHeldSeat = w.Agents, w.Seat
	out.BoxQuotaHeldFor, out.BoxQuotaLacks = max(now.Sub(w.Since), 0), w.QuotaShort
}

// boxLineShort fills out with the harness of runs whose run resuming the
// largest session it resumes, or all its container's own limit gives it, passes
// line furthest, ties to the first named; nothing where every one fits.
func boxLineShort(runs []config.HostRun, line int64, out *statelog.Reading) {
	for _, run := range runs {
		peak, ok := executor.ResidentPeakOn(run.Harness, sandbox.Placement(run.Cell))
		if !ok {
			continue
		}
		most := run.Holds(peak.MostResumed())
		if most <= line || (out.BoxLineHarness != "" && most-line <= out.BoxLineMost-out.BoxLine) {
			continue
		}
		out.BoxLineHarness, out.BoxLine, out.BoxLineMost = run.Harness, line, most
		out.BoxLineResumes = peak.LargestWithin(line)
	}
}
