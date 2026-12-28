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
// fragmentation. So the runtime's line is the executor's pools, the object
// store's transfer buffers among them on every node (internal/objstore's "The
// buffers a put holds"), kept with the heap's room under the limit
// (executor.NodeWork.MemoryPools), over nine tenths: what keeps the limit at
// or above the pools wherever the node holds what it keeps. The serving share (internal/gitlet/cache) is the rest of
// the runtime's limit: the broker, the engine's own heap and the store beyond
// its page cache.
//
// # The boxes' harness runs
//
// A run in a `direct` or `container` box is its harness's whole runtime, with
// all it starts, in the node's memory beside the engine. The node's line for them
// is what the memory leaves past the engine's lines and Gitlet's own shape, never
// below one run ([Node.Of]'s order of keeping): the largest one-turn peak among
// the runs its company places there (config.Company.HostRuns), its harness's
// (internal/sandbox/executor's ResidentPeak) with what its cell holds for a job
// beside it, a `direct` one's supervisor (internal/sandbox's JobMemory), and never
// past a container's own limit. Each launch is admitted against it by what its run
// may hold (internal/sandbox's BoxBudget).
//
// node.boxes.max_memory_mib IS NOT READ HERE. It admits less than the line holds
// (internal/engine), on a machine that runs something else too, so no share of the
// engine's may count on what it leaves.
//
// # The readings of its runs
//
// A node hosting boxes keeps a reading of each run it holds (internal/sandbox's
// LiveFeeds): its live view, and the checkpoint its collection goes on from
// rather than reading the run's event stream from its first byte. They are
// the engine's heap, so a term of the runtime's line
// (executor.NodeWork.ReadingBudget), never of what a run holds of the box line,
// which the runtime's limit does not see. A BUDGET OF BYTES, each reading
// charged what it holds after each read; past it, the readings least recently
// advanced are let go and their collections read from the first byte.
//
// # The readings' floor
//
// One reading at its bound (executor.ReadingAtBoundBytes) and one typical
// (executor.ReadingTypicalBytes, measured) are a floor, kept beside the box
// floor, the first set of stage buffers and, on a Gitlet node, its one
// transfer and its background's floor: a node whose memory cannot hold them
// all is refused at boot (internal/engine's keepBoxes, maintenanceFits). The
// bound is the most a reading's text holds at ONE moment between reads, so
// a term held only apart from another is not summed with it:
//
//	term                                held with          measured counterpart
//	parked redaction: StreamHeldBytes   every term below   redact.Stream.Retained
//	  + LookBack (live text unsettled)
//	record's halves: MaxRunTextBytes    every term         the halves' capacity
//	view: 3 x LiveHoldBytes (written,   every term         writtenText, endRing
//	  not final, twice; shown, once)
//	line buffers (readingLineBytes)     every term         pending, chunk, held,
//	                                                       the reader's, head, tail
//	host's text (hostTextBytes)         every term         internal/sandbox's snapshot
//	the error stream's text             NONE: let go once  (its redaction and view,
//	                                    the transcript      each under the event
//	                                    spoke               stream's)
//	a set of stage buffers              NONE: lent per     MemoryPools counts the sets
//	                                    read, given back
//
// # What is past the floors
//
// Readings past the floor, a typical one each, and the sets of stage buffers
// past the first (executor.NodeWork.LiveAdvances) are concurrency, and come
// only from what the memory leaves past the floors ([Node.WithSets], the one
// place it is spent): on a node keeping a box line, the line past its floor;
// elsewhere what is left past the other lines and the engine's share where Gitlet
// serves none, or, where it serves, past its lanes as they resolved and its
// background's floor beside them. Each is
// held to its own count: a set to [Node.LiveAdvancesAtMost]; a reading to a
// run the node may hold at once, which a box line counts (what is left of the
// line over the lightest base among its harnesses), and which, with no box line,
// nothing on the node bounds below the turns it runs at once
// (executor.ReadingBudgetCeiling): node.max_concurrent bounds a turn's segments,
// which a parked run leaves while its box goes on. The two take turns, one of each
// ([keptOrder]), so on no node is one held at its floor while the other takes
// what is left; a run's reading is counted against the line before the sets
// past the first take theirs, so a run the line admits never lacks one.
//
// GITLET'S LANES COME FIRST ABOVE THE FLOORS: they are sized against
// [Node.Of], the lines with every floor and nothing past them (gitproc's
// Options.Reserve, and the read slots an unset gitlet.max_processes
// searches), so an unset lane count gives way to the floors down to one
// transfer, and a hand-set one the floors leave no room for is refused at
// boot. What is past the floors is sized once, after the lanes, and takes
// from Gitlet's serving share and its background past its floor
// (internal/gitlet/cache's KeptPastLanes), elastic shares that give way by
// themselves, never from a transfer or the floor.
//
// # The sealed boxes
//
// A node hosting boxes whose company's objects are in a bucket seals its
// evicted kept boxes to move and restores the sealed ones its launches find
// (internal/sandbox's boxrestore.go; executor.NodeWork.Archives). Both stream
// through the engine's heap, so they are terms of the runtime's line, each at
// the live bytes its test measured (internal/sandbox/executor's pools.go). A
// term is the codec alone: the transfer's part buffers are the object
// store's, counted once in its backend's buffers (executor.NodeWork's
// ObjectBuffers).
//
//	term                            at once                     measured by
//	a seal: SealHeldBytes, its      SealsAtOnce, one, held by   TestASealHoldsAtMostItsFigure
//	  codec                         a semaphore
//	a restore: RestoreHeldBytes,    Restores: one in the        TestARestoreHoldsAtMostItsFigure
//	  its codec                     floors, more of what is
//	                                past them, up to
//	                                RestoresAtMost
//
// The seal and the first restore are a floor beside the readings' ([Node.Of]),
// so the least a node boots at rises by [ArchivesFloorLine]; the restores
// past the first are concurrency, taking their turn of what is past the
// floors with the readings and the sets ([keptOrder]), held to
// [Node.RestoresAtMost], and the node restores no more at once than its lines
// count (internal/sandbox's CoordinatorOptions.Restores).
//
// # A session store's rebuild
//
// A node hosting boxes rebuilds the SQLite stores their kept sessions hold
// (internal/sandbox/executor's storerebuild.go), each in a process of its own
// beside the engine, outside the runtime, held to data (private writable
// memory, RLIMIT_DATA) by its store's size
// (executorkeep.StoreRebuildDataBytes), and its main thread's stack, which the
// kernel counts apart, to 8 MiB (executorkeep.StoreRebuildStackBytes). Its
// rebuilds share one room of the two, a store at the bound's
// (executorkeep.StoreRoomMemoryBytes), so their line is that room: ONE rebuild
// at the bound, however many smaller ones run side by side within it.
// The child goes before the engine when memory runs out (internal/sandbox's
// RaiseOOMScoreAsBox), but a cgroup that ends every process at once ends the
// engine with it, so the line keeps it from being needed.
//
// # Its modules' programs
//
// A module's program runs in a process of its own beside the engine, started from
// the engine's binary (internal/module/host). The line is what all of those
// processes hold at once, each with its runs, and a compile: the host admits a run
// where the line has room for it, and ends the worker used least recently where it
// has none, so a node with many modules keeps no more than one with two.
//
// A NODE KEEPS IT WHERE ITS FIRST COMPANY HAS A MODULE WITH A PROGRAM: each may have
// something to ask one, and most companies have none. ONE WITHOUT THE LINE RUNS THEM ALL
// THE SAME, since a module must not keep a node from starting: a node too small for it
// beside its floors, and one whose first program came later, until it starts again. Its
// boxes then wait for what they take (internal/sandbox's BoxBudget counts what others
// hold), and where the memory runs out, the kernel ends one of them before the engine.
//
// # Ask Crewlet's box
//
// Ask Crewlet answers from a container of its own beside the engine (internal/sandbox's
// RunClosed), and somebody is waiting for the answer, so its memory is not the agents':
// their runs would fill it, and a question that waited behind one would wait for as long
// as an agent works. The line is ONE box's, whichever model answers: two questions at the
// same moment are rare, and the second takes room that the agents leave free or is
// answered without a box. It is kept as the programs' is, by a node whose first company
// answers in a box there, and given up where the node is too small for it.
//
// # Its agents' email
//
// A mail server opens each email in a process of its own beside the engine, speaks with
// other mail servers in such processes (internal/email/mailserver), and has two models check
// what comes and one what leaves, each check in a program of its model's harness. A STRANGER
// CHOOSES WHAT THE FIRST ARE AT, so their part of the line is what they may take and not what
// was measured of them (mailserver.Memory). The other is one program at its one-turn peak for
// each check that the two models' entries have a slot for (providers.llm's max_concurrent,
// which nothing else holds them to).
//
// It is kept by a node that can be a mail server and whose first company has email on, and
// given up where the node is too small for it. SUCH A NODE TAKES NO EMAIL (the test `memory`,
// internal/engine's testEmailMemory), while programs and questions do without their lines, so
// this one is kept before those two.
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
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	modulehost "github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/store"
)

// AssistantBox is what the box that Ask Crewlet answers one question from may hold: its
// harness, some 150 MiB at one turn, the files that its model works on, which are the box's
// memory too, and what the commands of its model take.
const AssistantBox int64 = 512 << 20

// EmailLine is what a mail server of c keeps for its agents' email: what the processes may
// take that emails are opened in and carried by, and [EmailChecks]' programs.
func EmailLine(c *config.Company) int64 {
	_, programs := EmailChecks(c)
	return mailserver.Memory() + programs
}

// EmailChecks is how many checks of c's emails may run at once on one node, a slot for each
// that an entry of the two checking models has, and what their programs hold together.
func EmailChecks(c *config.Company) (atOnce int, bytes int64) {
	checks := c.Email.Checks
	for _, key := range slices.Concat(c.FleetMembers(checks.Model), c.FleetMembers(checks.SecondModel)) {
		if entry, ok := c.Providers.LLM[key]; ok { // and in one of the two alone (config's rules)
			atOnce += entry.Concurrency()
			bytes += int64(entry.Concurrency()) * checkPeak(entry.HarnessName())
		}
	}
	return atOnce, bytes
}

// checkPeak is what the program of one check holds on the harness called name: as much as the
// heaviest there is, where that is an administrator's own, which nobody has measured.
func checkPeak(name string) (bytes int64) {
	if peak, ok := executor.ResidentPeakOf(name); ok {
		return peak.Base()
	}
	for _, h := range executor.Registered() {
		bytes = max(bytes, h.ResidentPeak().Base())
	}
	return bytes
}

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
	// Boxes is the boxes' runs, outside the runtime: what the memory leaves past
	// the other lines and Gitlet's own shape, never below [Node.BoxFloor]; zero
	// on a node hosting none of its company's boxes on its own host.
	Boxes int64
	// Rebuild is its session stores' rebuilds, processes of their own outside
	// the runtime: the memory they share (executorkeep.StoreRoomMemoryBytes),
	// each child's data and main thread's stack, HARD bounds the kernel holds
	// it to (RLIMIT_DATA, RLIMIT_STACK), within which all its resident
	// anonymous memory lies; its file pages are the engine's own binary's page
	// cache. Zero on a node hosting no boxes.
	Rebuild int64
	// Parent is the process the engine runs below ([engineparent.Memory]),
	// outside the runtime. Zero for an engine on its own.
	Parent int64
	// Programs is the processes that run its modules' programs
	// ([modulehost.MemoryOf]), outside the runtime. Zero on a node that runs none.
	Programs int64
	// Assistant is the box that Ask Crewlet answers a question from ([AssistantBox]),
	// outside the runtime. Zero on a node that makes none.
	Assistant int64
	// Email is the processes of its agents' email ([EmailLine]), outside the runtime. Zero
	// on a node that is no mail server of a company with email.
	Email int64
	// ReadingBudget is the most bytes the readings of its runs hold at once,
	// inside Runtime: the readings' floor and a typical reading for each of
	// Readings past its one, of what is past the floors ([Node.WithSets]);
	// zero on a node hosting no boxes. Readings counts the typical readings,
	// the floor's included, and ReadingsBy what bounded them: "runs" (its box
	// line's), "turns" or "memory".
	ReadingBudget int64
	Readings      int
	ReadingsBy    string
	// LiveAdvances is how many reads of the node's live readings redact at
	// once, the sets of stage buffers [Lines.Runtime] counts: at least one,
	// at most [Node.LiveAdvancesAtMost], the rest what the memory past the
	// floors backs; zero on a node hosting no boxes. LiveAdvancesBy is what
	// bounded it: "turns", "cores" or "memory".
	LiveAdvances   int
	LiveAdvancesBy string
	// Restores is how many sealed boxes the node restores at once, each a
	// restore [Lines.Runtime] counts: one in its floors, at most
	// [Node.RestoresAtMost], the rest what the memory past the floors backs;
	// zero on a node sealing none (executor.NodeWork.Archives). RestoresBy is
	// what bounded it: "turns", "cores" or "memory".
	Restores   int
	RestoresBy string
	// PastFloors is what the memory left past the floors, which the readings
	// and the sets past them took from ([Node.WithSets]).
	PastFloors int64
}

// MoreForLiveAdvances is how much more memory would back n sets on the node
// these lines are of, beside the readings past the floor it keeps: zero where
// they are backed.
func (l Lines) MoreForLiveAdvances(n int) int64 {
	return max(0, int64(n-1)*liveAdvanceLine()+int64(max(0, l.Readings-1))*readingStep()+
		int64(max(0, l.Restores-1))*restoreLine()-l.PastFloors)
}

// restoreLine is the most one more restore at once adds to the runtime's line,
// rounded up as [liveAdvanceLine] is.
func restoreLine() int64 { return (executor.RestorePoolBytes()*10 + 8) / 9 }

// ArchivesFloorLine is what the floors of a node that seals its boxes add to
// the runtime's line: one seal and one restore over nine tenths, the term at
// the smallest node it admits.
func ArchivesFloorLine() int64 {
	return (executor.SealPoolBytes() + executor.RestorePoolBytes()) * 10 / 9
}

// liveAdvanceLine is the most one more set adds to the runtime's line: its
// pool over nine tenths, rounded up, since the line rounds the whole sum down
// and k sets at the rounded-down figure could take a byte past what they had.
func liveAdvanceLine() int64 { return (executor.LiveAdvancePoolBytes()*10 + 8) / 9 }

// ReadingsFloorLine is what the readings' floor (executor.ReadingsFloorBytes)
// takes of the runtime's line: its pool over nine tenths.
func ReadingsFloorLine() int64 {
	return executor.ReadingPoolBytes(executor.ReadingsFloorBytes()) * 10 / 9
}

// readingStep is the most one more typical reading adds to the runtime's
// line, rounded up as [liveAdvanceLine] is.
func readingStep() int64 { return (executor.ReadingPoolBytes(executor.ReadingTypicalBytes)*10 + 8) / 9 }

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
	// Runs are the kinds of run its company makes in boxes on the node's own
	// host (config.Company.HostRuns).
	Runs []config.HostRun
	// Parent is whether a parent process stays beside its engine, as under
	// `crewlet run` ([engineparent.Parent.Beside]).
	Parent bool
	// Programs is whether its company's modules bring programs
	// (config.Company.RunsPrograms).
	Programs bool
	// Assistant is whether it answers its company's questions from a box of its own
	// making (config.Company.AssistantBoxes).
	Assistant bool
	// Email is what its company's email may take of it ([EmailLine]), 0 where it is no mail
	// server of a company with email.
	Email int64
	// LiveAdvancesAtMost is the most reads of its live readings may redact at
	// once, and LiveAdvancesAtMostBy what bounds it
	// (executor.LiveAdvancesAtMost); [Node.WithSets] keeps as many as its
	// memory backs. Work.LiveAdvances is not read: Of and WithSets set it.
	LiveAdvancesAtMost   int
	LiveAdvancesAtMostBy string
	// RestoresAtMost is the most sealed boxes it may restore at once where it
	// seals them, and RestoresAtMostBy what bounds it
	// (internal/sandbox's RestoresAtMost); [Node.WithSets] keeps as many as
	// its memory backs. Work.Restores is not read: Of and WithSets set it.
	RestoresAtMost   int
	RestoresAtMostBy string
}

// BoxFloor is the least n keeps for its boxes' runs, and the harness that sets
// it: one run at the largest one-turn peak among [Node.Runs]
// (executor.ResidentPeakOn's Base), held to its box's own limit; zero and "" where
// it hosts no boxes or none on its own host.
func (n Node) BoxFloor() (int64, string) {
	if !n.Work.Boxes {
		return 0, ""
	}
	var most int64
	var by string
	for _, run := range n.Runs {
		if base := oneTurn(run); base > most {
			most, by = base, run.Harness
		}
	}
	return most, by
}

// oneTurn is what run holds of the node's memory at its harness's one-turn peak,
// zero where nothing declares one.
func oneTurn(run config.HostRun) int64 {
	peak, ok := executor.ResidentPeakOn(run.Harness, sandbox.Placement(run.Cell))
	if !ok {
		return 0
	}
	return run.Holds(peak.Base())
}

// boxes is n's box line on a node of memory bytes keeping engine of it, with
// readSlots read slots of Gitlet (zero where it serves none). THE ORDER OF
// KEEPING (#1771): the engine's lines (with its own share where Gitlet serves
// none, [Lines.Serving]), the box floor ([Node.BoxFloor]), the run a seats
// node exists for, then Gitlet's own shape, gitproc.CoreMemory for each read
// slot what is left backs whole, never less than its one transfer and its
// background's floor (gitproc.TransferMemory, cache.MaintenanceFloor: a node
// is refused at boot without them), then the readings and sets past their
// floors, of the line past its floor ([Node.WithSets]), then the boxes the
// rest. Each figure is Gitlet's own, so no share is invented; a node short of the
// floor keeps it all the same and is refused at boot (internal/engine).
func (n Node) boxes(memory, engine int64, readSlots int) int64 {
	floor, _ := n.BoxFloor()
	if floor == 0 {
		return 0
	}
	var gitlet int64
	if readSlots > 0 {
		backed := min(int64(readSlots), max(0, memory-engine-floor)/gitproc.CoreMemory)
		gitlet = max(backed*gitproc.CoreMemory, gitproc.TransferMemory+cache.MaintenanceFloor())
	}
	return max(floor, memory-engine-gitlet)
}

// Of is n's lines on a node of memory bytes whose Gitlet read lane is
// readSlots wide (zero where it serves none) at its floors: where it hosts
// boxes, the readings' floor and the first set of stage buffers, what
// Gitlet's lanes are sized against (the package doc's "Gitlet's lanes come
// first above the floors").
func (n Node) Of(memory int64, readSlots int) Lines {
	if !n.Work.Boxes {
		n.Work.ReadingBudget = 0
		return n.at(memory, readSlots, 0, 0)
	}
	n.Work.ReadingBudget = executor.ReadingsFloorBytes()
	l := n.at(memory, readSlots, 1, 1)
	l.Readings = 1
	return l
}

// Holds reports whether a node of memory bytes that serves no Gitlet holds n's lines at their
// floors and the engine's own share beside them, for which one hosting none of its company's
// boxes keeps no line ([Lines.Serving]).
func (n Node) Holds(memory int64) bool {
	l := n.Of(memory, 0)
	if l.Serving == 0 {
		l.Serving = cache.ServingMemoryPerCore
	}
	return l.Kept() <= memory
}

// LeastMemory is the least memory, to the mebibyte, that is enough, where all above it is enough
// too. It asks about 4 TiB at most: what doesn't fit there wants something else than memory.
func LeastMemory(enough func(memory int64) bool) int64 {
	const mebi, most = 1 << 20, 4 << 20
	below, at := int64(0), int64(1)
	for at < most && !enough(at*mebi) {
		below, at = at, 2*at
	}
	for at-below > 1 {
		if mid := below + (at-below)/2; enough(mid * mebi) {
			at = mid
		} else {
			below = mid
		}
	}
	return at * mebi
}

// WithSets is n's lines on a node of memory bytes once Gitlet's lanes are
// sized, readSlots wide and keeping lanes bytes beside the lines (their
// transfers and the background's floor; zero where it serves none): [Node.Of]'s,
// with as many readings past the floor and sets of stage buffers past the
// first as what the memory leaves past those floors backs ([Node.pastFloors]).
func (n Node) WithSets(memory int64, readSlots int, lanes int64) Lines {
	l := n.Of(memory, readSlots)
	if !n.Work.Boxes {
		return l
	}
	past := n.pastFloors(memory, readSlots, lanes, l)
	// WHAT IS PAST THE FLOORS IS SPENT HERE, and only here, in pastOrder's
	// turns. Whatever else grows into it takes its turn in this one place.
	took := n.spend(past, l.Boxes, keptOrder)
	n.Work.ReadingBudget = executor.ReadingsFloorBytes() + int64(took.readings)*executor.ReadingTypicalBytes
	l = n.at(memory, readSlots, 1+took.sets, 1+took.restores)
	l.Readings, l.ReadingsBy = 1+took.readings, took.by
	l.PastFloors, l.LiveAdvancesBy = past, n.LiveAdvancesAtMostBy
	if l.LiveAdvances < max(1, n.LiveAdvancesAtMost) {
		l.LiveAdvancesBy = "memory"
	}
	if l.Restores > 0 {
		l.RestoresBy = n.RestoresAtMostBy
		if l.Restores < max(1, n.RestoresAtMost) {
			l.RestoresBy = "memory"
		}
	}
	return l
}

// pastOrder is the turns the readings past the floor, the sets of stage
// buffers past the first and the restores past the first take of what is
// past the floors, each held to its own count: all of the readings, or all of
// the sets, first and the others after; or one of each in turn.
type pastOrder int

const (
	readingsFirst pastOrder = iota
	setsFirst
	alternating
)

// keptOrder is the order [Node.WithSets] keeps.
const keptOrder = alternating

// pastTaken is what [Node.spend] took past the floors: readings past the
// floor and what bounded them, sets past the first, restores past the first.
type pastTaken struct {
	readings, sets, restores int
	by                       string
}

// spend is what past bytes back in order past the floors, on a node whose box
// line at its floors is boxes ([Node.readsMore]).
func (n Node) spend(past, boxes int64, order pastOrder) pastTaken {
	reading, set, restore := readingStep(), liveAdvanceLine(), restoreLine()
	most := max(1, n.LiveAdvancesAtMost) - 1
	mostRestores := 0
	if n.Work.Archives {
		mostRestores = max(1, n.RestoresAtMost) - 1
	}
	var spent int64
	var readings, sets, restores int
	by := "memory"
	takeReading := func() bool {
		if spent+reading > past {
			return false
		}
		if bound := n.readsMore(readings, boxes-spent-reading); bound != "" {
			by = bound
			return false
		}
		spent += reading
		readings++
		return true
	}
	takeSet := func() bool {
		if sets >= most || spent+set > past {
			return false
		}
		spent += set
		sets++
		return true
	}
	takeRestore := func() bool {
		if restores >= mostRestores || spent+restore > past {
			return false
		}
		spent += restore
		restores++
		return true
	}
	switch order {
	case readingsFirst:
		for takeReading() {
		}
		for takeSet() {
		}
		for takeRestore() {
		}
	case setsFirst:
		for takeSet() {
		}
		for takeReading() {
		}
		for takeRestore() {
		}
	default:
		for r, s, a := true, true, true; r || s || a; {
			r, s, a = r && takeReading(), s && takeSet(), a && takeRestore()
		}
	}
	return pastTaken{readings: readings, sets: sets, restores: restores, by: by}
}

// readsMore is "" where a node keeping readings typical readings past the
// floor may keep one more, its box line then line, else what bounds them: a
// run the node holds at once each (the package doc's "What is past the
// floors"), its box line's ("runs") or, with none, its turns ("turns").
func (n Node) readsMore(readings int, line int64) string {
	runs := 2 + readings
	floor, _ := n.BoxFloor()
	switch {
	case floor > 0:
		if least := n.lightestBase(); least <= 0 || int64(runs) > line/least {
			return "runs"
		}
	case runs > max(1, n.Work.Turns):
		return "turns"
	}
	return ""
}

// pastFloors is what a node of memory bytes leaves past its floors, given its
// lines l at its floors: the box line past its floor where it keeps one
// (Gitlet's shape is kept ahead of it, [Node.boxes]), else what is
// left past l and lanes where Gitlet serves, or past l and the engine's share
// where it serves none ([cache.ServingMemoryPerCore]).
func (n Node) pastFloors(memory int64, readSlots int, lanes int64, l Lines) int64 {
	if floor, _ := n.BoxFloor(); floor > 0 {
		return l.Boxes - floor
	}
	left := memory - l.Kept()
	switch {
	case readSlots > 0:
		left -= lanes
	case l.Serving == 0:
		left -= cache.ServingMemoryPerCore
	}
	return max(0, left)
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

// lightestBase is the smallest one-turn base among n's runs ([oneTurn]), zero
// where none declares one.
func (n Node) lightestBase() int64 {
	var least int64
	for _, run := range n.Runs {
		if base := oneTurn(run); base > 0 && (least == 0 || base < least) {
			least = base
		}
	}
	return least
}

// at is n's lines on a node of memory bytes with readSlots read slots,
// advances sets of stage buffers and, where it seals its boxes, restores
// restores at once.
func (n Node) at(memory int64, readSlots, advances, restores int) Lines {
	sizedBy := int64(0)
	if n.PageCacheSized {
		sizedBy = memory
	}
	if !n.Work.Archives {
		restores = 0
	}
	n.Work.LiveAdvances, n.Work.Restores = advances, restores
	l := Lines{
		Runtime:       n.Work.MemoryPools(memory) * 10 / 9,
		Answers:       AnswersLine,
		PageCache:     store.PageCacheShare(sizedBy, n.Conns),
		ReadLane:      int64(readSlots) * gitproc.ReadMemory,
		Email:         n.Email,
		ReadingBudget: n.Work.ReadingBudget,
		LiveAdvances:  advances,
		Restores:      restores,
	}
	if floor, _ := n.BoxFloor(); floor > 0 && readSlots == 0 {
		l.Serving = cache.ServingMemoryPerCore
	}
	// Every box node keeps the line, whatever its company runs now: a revision
	// can hand any box node a store-holding seat without a restart, and a line
	// keyed to the boot-time company would refuse that seat's stores until one,
	// limiting a harness feature. crewlet/crewlet#2888 sizes lines per revision.
	if n.Work.Boxes {
		l.Rebuild = executorkeep.StoreRoomMemoryBytes
	}
	if n.Parent {
		l.Parent = engineparent.Memory
	}
	if n.Programs {
		l.Programs = modulehost.MemoryOf(memory)
	}
	if n.Assistant {
		l.Assistant = AssistantBox
	}
	l.Boxes = n.boxes(memory, l.Kept(), readSlots)
	return l
}

// AnswersLine is every node's [Lines.Answers]: 284.4 MiB.
const AnswersLine = queue.AnswerBudgetBytes * 10 / 9

// Kept is what the node keeps beside Gitlet before sizing its lanes and its
// background budget: every line.
func (l Lines) Kept() int64 {
	return l.Runtime + l.Answers + l.Serving + l.Outside()
}

// Outside is what of the lines the node holds outside the Go runtime: the
// page cache, the read lane, the stores' rebuilds, the engine's parent process,
// its modules' programs, Ask Crewlet's box, its agents' email and the boxes' harness
// runs, which the limit takes out beside git's transfers and background budget.
func (l Lines) Outside() int64 {
	return l.PageCache + l.ReadLane + l.Rebuild + l.Parent + l.Programs + l.Assistant + l.Email + l.Boxes
}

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
