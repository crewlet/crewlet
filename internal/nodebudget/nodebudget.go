// Package nodebudget computes the lines of a node's memory budget that the
// engine keeps beside Gitlet's transfers, serving share and background work:
// the Go runtime's share for the executor's pools and for the payload answers
// in flight, the store's page cache, Gitlet's read lane and the harness runs
// of its boxes. Gitlet's reserve (internal/gitlet/gitproc's
// Options.Reserve) and the Go runtime's memory limit (internal/engine's
// limitMemory) read the same [Lines], so the two cannot disagree on a node's
// memory, and a short node is told so once (internal/gitlet/cache's
// code_cache_memory_short).
//
// # The Go runtime's share and the limit
//
// The limit is nine tenths of what the node holds outside the runtime leaves:
// git's processes (each admitted transfer, the background budget and the read
// lane), the store's page cache, which lives in Turso's native engine, and its
// boxes' harness runs. The tenth is the margin for what no line counts: native
// fragmentation. So the runtime's line is the executor's pools, kept
// with the heap's room under the limit (executor.NodeWork.MemoryPools), over
// nine tenths: what keeps the limit at or above the pools wherever the node
// holds what it keeps. The serving share (internal/gitlet/cache) is the rest of
// the runtime's limit: the broker, the engine's own heap and the store beyond
// its page cache.
//
// # The boxes' harness runs
//
// A run in a `direct` box, or a `container` box held to no memory of its own,
// is its harness's whole runtime in the node's memory beside the engine. A run
// is weighed at least at the largest one-turn peak among the harnesses its
// company places there (internal/sandbox/executor's ResidentPeak,
// config.Company.HostHarnesses). The node's line for them is node.max_box_runs
// such runs where set, else what the memory
// leaves past the engine's lines and Gitlet's own shape, never below one run
// ([Node.Of]'s order of keeping). Each launch is admitted against it by the
// weight of the session it resumes (#1771).
//
// # The readings of its runs
//
// A node hosting boxes keeps a reading of each run it holds (internal/sandbox's
// LiveFeeds): its live view, and the checkpoint its collection goes on from
// rather than reading the run's event stream from its first byte. They are
// the engine's heap, so a term of the runtime's line
// (executor.NodeWork.ReadingBudget), never of a run's weight in the box line,
// which the runtime's limit does not see. A BUDGET OF BYTES, each reading
// charged what it holds after each read, with one at its bound
// (executor.ReadingAtBoundBytes) beside typical ones
// (executor.ReadingTypicalBytes): one for each run the box line admits at
// once, the line keeping each run beside its reading; on a node with no box
// line, what the memory leaves past its other lines and its own share or
// Gitlet's shape. At most one typical reading a turn
// (executor.ReadingBudgetCeiling), never below the one at its bound
// ([Node.readingBudget]). Past it, the readings least recently advanced are
// let go and their collections read from the first byte.
//
// # The answers in flight
//
// Every payload answer the node builds for a peer, and every collection of a
// run's box, holds its weight of the node's answer budget
// (queue.AnswerBudgetBytes) from before its read until its reply is written,
// each weight the bytes it was measured to hold. So the budget is a line of
// its own, inside the runtime like the pools and over nine tenths for the
// same reason; the weights are already what each answer measured at its
// worst, so no heap room is added to them.
package nodebudget

import (
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/store"
)

// Lines is what a node keeps of its memory beside Gitlet's transfers, serving
// share and background budget, each line in bytes.
type Lines struct {
	// Runtime is the Go runtime's share for the executor's pools: the pools
	// over nine tenths, the tenth the limit leaves.
	Runtime int64
	// Answers is the Go runtime's share for the payload answers in flight:
	// the node's answer budget (queue.AnswerBudgetBytes) over nine tenths.
	Answers int64
	// PageCache is the store's page cache across every connection of its
	// files (store.PageCacheShare), outside the runtime.
	PageCache int64
	// ReadLane is Gitlet's read lane at each of its slots
	// (gitproc.ReadMemory), git processes outside the runtime; zero on a node
	// serving no Gitlet.
	ReadLane int64
	// Serving is the engine's own share beside its boxes on a node serving no
	// Gitlet, inside the runtime: the broker, its heap past the pools and the
	// store past its page cache. ONCE cache.ServingMemoryPerCore, the figure
	// Gitlet keeps for exactly those holders on each core it serves (where it
	// serves, that share is already kept), so the two move together. Zero on
	// a node hosting no box runs, whose runtime keeps the slack as before.
	Serving int64
	// Boxes is the boxes' harness runs, outside the runtime: [Node.BoxRuns]
	// runs at the largest one-turn peak, or what the memory leaves past the
	// other lines and Gitlet's own shape, never below [Node.BoxFloor]; zero on
	// a node hosting none of its company's boxes on its own host.
	Boxes int64
	// ReadingBudget is the most bytes the readings of its runs hold at once,
	// inside Runtime ([Node.readingBudget]).
	ReadingBudget int64
}

// Node is what a node's lines are computed from.
type Node struct {
	// Work is what the node runs of the executor's pools.
	Work executor.NodeWork
	// Conns is how many connections its store holds across its files
	// (store.Options.NodeConnections).
	Conns int
	// PageCacheSized is whether its store sizes its page cache by the node's
	// memory, as a running node does, or keeps the floor, as a test binary
	// does (internal/engine's storeSizedBy).
	PageCacheSized bool
	// Harnesses are the harnesses its company runs in boxes on the node's own
	// host (config.Company.HostHarnesses).
	Harnesses []string
	// BoxRuns is node.max_box_runs: the runs its box line is sized for, at
	// the largest one-turn peak among Harnesses; zero sizes the line by what
	// the node's memory leaves ([Node.Of]).
	BoxRuns int
}

// BoxFloor is the least n keeps for its boxes' harness runs, and the harness
// that sets it: [Node.BoxRuns] runs, or one where that is unset, at the
// largest one-turn peak among [Node.Harnesses] (executor.ResidentPeak's Base);
// zero and "" where it hosts no boxes or none on its own host.
func (n Node) BoxFloor() (int64, string) {
	if !n.Work.Boxes {
		return 0, ""
	}
	var most int64
	var by string
	for _, name := range n.Harnesses {
		peak, ok := executor.ResidentPeakOf(name)
		if ok && peak.Base() > most {
			most, by = peak.Base(), name
		}
	}
	return int64(max(1, n.BoxRuns)) * most, by
}

// boxes is n's box line on a node of memory bytes keeping engine of it, with
// readSlots read slots of Gitlet (zero where it serves none). THE ORDER OF
// KEEPING (#1771): the engine's lines (with its own share where Gitlet serves
// none, [Lines.Serving]), then the box floor ([Node.BoxFloor]), the
// run a seats node exists for, then Gitlet's own shape, gitproc.CoreMemory for
// each read slot what is left backs whole and never less than one
// gitproc.TransferShare (the one transfer Gitlet always runs), then the boxes
// the rest. A set [Node.BoxRuns] is the line exactly, the rest Gitlet's as
// before. Each figure is Gitlet's own, so no share is invented; a node short of
// the floor keeps it all the same and is refused at boot (internal/engine).
func (n Node) boxes(memory, engine int64, readSlots int) int64 {
	floor, _ := n.BoxFloor()
	if floor == 0 || n.BoxRuns > 0 {
		return floor
	}
	var gitlet int64
	if readSlots > 0 {
		backed := min(int64(readSlots), max(0, memory-engine-floor)/gitproc.CoreMemory)
		gitlet = max(backed*gitproc.CoreMemory, gitproc.TransferShare)
	}
	return max(floor, memory-engine-gitlet)
}

// Of is n's lines on a node of memory bytes whose Gitlet read lane is
// readSlots wide (zero where it serves none), the readings' budget among the
// runtime's sized off the lines it keeps without it ([Node.readingBudget]): so
// the box line it leaves admits at least the runs it was sized by.
func (n Node) Of(memory int64, readSlots int) Lines {
	n.Work.ReadingBudget = 0
	n.Work.ReadingBudget = n.readingBudget(memory, n.of(memory, readSlots), readSlots)
	l := n.of(memory, readSlots)
	l.ReadingBudget = n.Work.ReadingBudget
	return l
}

// UnsizedReadingBudget is the readings' budget where n's memory could not be
// read: its ceiling (executor.ReadingBudgetCeiling). None where it hosts no
// boxes.
func (n Node) UnsizedReadingBudget() int64 {
	if !n.Work.Boxes {
		return 0
	}
	return executor.ReadingBudgetCeiling(n.Work.Turns)
}

// readingBudget is the readings' budget beside lines l, kept without it on a
// node of memory bytes with readSlots of Gitlet, between one reading at its
// bound and [Node.UnsizedReadingBudget] where n hosts boxes, else none. With
// a box line, one typical reading beside each run it admits at the lightest
// base among n's harnesses: a set line's runs, or those a share of the line
// admits beside their readings above its floor. A COUNT OF RUNS, because a
// budget sized by what the memory leaves would take the box line to its
// floor (a 4 GiB node of Claude Code runs, from two runs to one). With none,
// what the memory leaves past l and, in [Node.boxes]' order, the engine's own
// share or Gitlet's shape, over its line.
func (n Node) readingBudget(memory int64, l Lines, readSlots int) int64 {
	if !n.Work.Boxes {
		return 0
	}
	ceiling, bound, typical := n.UnsizedReadingBudget(), executor.ReadingAtBoundBytes, executor.ReadingTypicalBytes
	if least := n.lightestBase(); l.Boxes > 0 && least > 0 {
		runs := l.Boxes / least
		if n.BoxRuns == 0 {
			floor, _ := n.BoxFloor()
			past := l.Boxes - readingLine(bound)
			runs = max(0, min(past/(least+readingLine(typical)), (past-floor)/readingLine(typical)))
		}
		return min(ceiling, bound+runs*typical)
	}
	left := memory - l.Kept()
	switch {
	case readSlots > 0:
		backed := min(int64(readSlots), max(0, left)/gitproc.CoreMemory)
		left -= max(backed*gitproc.CoreMemory, gitproc.TransferShare)
	case l.Serving == 0:
		left -= cache.ServingMemoryPerCore
	}
	return min(ceiling, max(bound, executor.ReadingBudgetIn(max(0, left)/10*9)))
}

// readingLine is what a readings' budget of budget bytes takes of the
// runtime's line: its pool (executor.ReadingPoolBytes) over nine tenths.
func readingLine(budget int64) int64 { return executor.ReadingPoolBytes(budget) * 10 / 9 }

// lightestBase is the smallest one-turn base among n's harnesses
// (executor.ResidentPeak), zero where none declares one.
func (n Node) lightestBase() int64 {
	var least int64
	for _, name := range n.Harnesses {
		if peak, ok := executor.ResidentPeakOf(name); ok && peak.Base() > 0 && (least == 0 || peak.Base() < least) {
			least = peak.Base()
		}
	}
	return least
}

// of is [Node.Of] with the readings n's work says.
func (n Node) of(memory int64, readSlots int) Lines {
	sizedBy := int64(0)
	if n.PageCacheSized {
		sizedBy = memory
	}
	l := Lines{
		Runtime:   n.Work.MemoryPools(memory) * 10 / 9,
		Answers:   AnswersLine,
		PageCache: store.PageCacheShare(sizedBy, n.Conns),
		ReadLane:  int64(readSlots) * gitproc.ReadMemory,
	}
	if floor, _ := n.BoxFloor(); floor > 0 && readSlots == 0 {
		l.Serving = cache.ServingMemoryPerCore
	}
	l.Boxes = n.boxes(memory, l.Kept(), readSlots)
	return l
}

// AnswersLine is every node's [Lines.Answers]: 284.4 MiB.
const AnswersLine = queue.AnswerBudgetBytes * 10 / 9

// Kept is what the node keeps beside Gitlet before sizing its lanes and its
// background budget: every line.
func (l Lines) Kept() int64 {
	return l.Runtime + l.Answers + l.PageCache + l.ReadLane + l.Serving + l.Boxes
}

// Outside is what of the lines the node holds outside the Go runtime: the
// page cache, the read lane and the boxes' harness runs, which the limit takes
// out beside git's transfers and background budget.
func (l Lines) Outside() int64 { return l.PageCache + l.ReadLane + l.Boxes }

// Limit is the Go runtime's memory limit on a node of memory bytes of which
// outside is held outside the runtime: nine tenths of what that leaves, or
// zero where nothing is left (a limit at nothing would spend half the cores
// collecting and hold nothing).
func Limit(memory, outside int64) int64 {
	left := memory - outside
	if left <= 0 {
		return 0
	}
	return left / 10 * 9
}
