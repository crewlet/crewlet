// Package nodebudget computes the lines of a node's memory budget that the
// engine keeps beside Gitlet's transfers, serving share and background work:
// the Go runtime's share for the executor's pools and for the payload answers
// in flight, the store's page cache, Gitlet's read lane and the harness runs
// of its boxes. Gitlet's reserve (internal/gitlet/gitproc's
// Options.Reserve) and the Go runtime's memory limit (internal/engine's
// limitMemory) read the same [Lines], so the two cannot disagree on a node's
// memory; a node whose lines leave Gitlet's background less than its floor is
// refused at boot (limitMemory), and one whose memory is lowered short in
// place is told so once (internal/gitlet/cache's code_cache_memory_short).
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
// readSlots wide (zero where it serves none).
func (n Node) Of(memory int64, readSlots int) Lines {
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
