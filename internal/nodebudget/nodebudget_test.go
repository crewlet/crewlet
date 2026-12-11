package nodebudget_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/store"
)

// THE LIMIT IS NINE TENTHS OF WHAT THE NODE HOLDS OUTSIDE THE RUNTIME LEAVES,
// never of its whole memory, and none where nothing is left.
//
// Mutations, each red: limit the node's whole memory; leave no tenth; a limit
// at or below nothing.
func TestTheLimitIsNineTenthsOfWhatIsHeldOutsideLeaves(t *testing.T) {
	t.Parallel()
	const gib, mib = int64(1) << 30, int64(1) << 20
	for _, tc := range []struct {
		memory, outside, want int64
	}{
		{2 * gib, 0, 2 * gib / 10 * 9},
		{4 * gib, 4*224*mib + 512*mib, (4*gib - 4*224*mib - 512*mib) / 10 * 9},
		{2 * gib, 2 * gib, 0},
		{2 * gib, 3 * gib, 0},
	} {
		if got := nodebudget.Limit(tc.memory, tc.outside); got != tc.want {
			t.Errorf("a %d-byte node holding %d outside the runtime: limit %d, want %d", tc.memory, tc.outside,
				got, tc.want)
		}
	}
}

// A NODE'S LINES ARE ITS POOLS AND ITS ANSWER BUDGET OVER NINE TENTHS, ITS PAGE
// CACHE AND ITS READ LANE: the runtime's lines keep the limit at the pools and
// the answers in flight where the node holds what it keeps, the page cache is
// sized by the memory only where the node sizes it so, and the read lane is
// its slots at gitproc.ReadMemory. What it keeps is every line; what it holds
// outside the runtime is the page cache and the read lane.
//
// Mutations, each red: count the pools without the tenth; count the answer
// budget without the tenth; size the page cache by the memory where the node
// keeps the floor; count one read slot; leave a line out of what the node
// keeps or holds outside.
func TestANodesLinesAreItsPoolsItsPageCacheAndItsReadLane(t *testing.T) {
	t.Parallel()
	const memory, conns, reads = int64(8) << 30, 32, 4
	work := executor.NodeWork{Boxes: true, Turns: 32, PeerReads: 64, PersonReads: true}
	for _, sized := range []bool{true, false} {
		l := nodebudget.Node{Work: work, Conns: conns, PageCacheSized: sized}.Of(memory, reads)
		sizedBy := int64(0)
		if sized {
			sizedBy = memory
		}
		at := work
		at.ReadingBudget, at.LiveAdvances = l.ReadingBudget, l.LiveAdvances
		if want := at.MemoryPools(memory) * 10 / 9; l.Runtime != want || l.ReadingBudget == 0 || l.LiveAdvances != 1 {
			t.Errorf("the runtime's line is %d keeping a readings' budget of %d at %d sets, want the pools, "+
				"that budget and one set over nine tenths, %d", l.Runtime, l.ReadingBudget, l.LiveAdvances, want)
		}
		if want := int64(queue.AnswerBudgetBytes) * 10 / 9; l.Answers != want {
			t.Errorf("the answers' line is %d, want the answer budget over nine tenths, %d", l.Answers, want)
		}
		if want := store.PageCacheShare(sizedBy, conns); l.PageCache != want {
			t.Errorf("sized by the memory %v: the page cache is %d, want %d", sized, l.PageCache, want)
		}
		if want := reads * gitproc.ReadMemory; l.ReadLane != want {
			t.Errorf("the read lane is %d, want %d slots at %d", l.ReadLane, reads, gitproc.ReadMemory)
		}
		if l.Kept() != l.Runtime+l.Answers+l.PageCache+l.ReadLane || l.Outside() != l.PageCache+l.ReadLane {
			t.Errorf("lines %+v: kept %d, outside %d, want every line and the page cache with the read lane",
				l, l.Kept(), l.Outside())
		}
	}
}

// seatsNode is a node of cores running seats beside its boxes, on a company
// whose boxes on its host run harnesses: its live readings redact at most at
// its cores (executor.LiveAdvancesAtMost, its 32 turns past them).
func seatsNode(cores int, harnesses ...string) nodebudget.Node {
	return nodebudget.Node{Work: executor.NodeWork{Boxes: true, Turns: 32, PeerReads: 64, PersonReads: true},
		Conns: 32, PageCacheSized: true, Harnesses: harnesses, LiveAdvancesAtMost: cores,
		LiveAdvancesAtMostBy: "cores"}
}

// baseOf is name's one-turn peak, as its runner declares it.
func baseOf(t *testing.T, name string) int64 {
	t.Helper()
	p, ok := executor.ResidentPeakOf(name)
	if !ok {
		t.Fatalf("no runner declares %s's peak", name)
	}
	return p.Base()
}

// A NODE KEEPS ITS LINES IN ORDER (#1771): the engine's, then one run at the
// largest one-turn peak among its harnesses, then Gitlet's own shape for each
// read slot what is left backs whole, never under the one transfer it always
// runs and its background's floor beside it, which a node refuses to boot
// without, then its boxes the rest. On the shapes the order was decided on,
// the room Gitlet keeps is that shape exactly and the boxes take what remains.
//
// Mutations, each red: back Gitlet's cores before the run's floor; keep one
// transfer's share without the floor; give the boxes no more than the floor.
func TestANodeKeepsItsBoxesAfterTheEnginesLinesARunAndGitletsShape(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	base := baseOf(t, "claude-code")
	least := gitproc.TransferMemory + cache.MaintenanceFloor()
	for _, tc := range []struct {
		memory int64
		cores  int
		gitlet int64
	}{
		{4 * gib, 2, least},
		{8 * gib, 4, 2 * gitproc.CoreMemory},
		{16 * gib, 4, 4 * gitproc.CoreMemory},
	} {
		l := seatsNode(tc.cores, "claude-code").Of(tc.memory, tc.cores)
		engine := l.Kept() - l.Boxes
		if l.Serving != 0 {
			t.Errorf("%d GiB serving Gitlet: the engine keeps a share of its own, %d, beside Gitlet's",
				tc.memory/gib, l.Serving)
		}
		if got := tc.memory - l.Kept(); got != tc.gitlet {
			t.Errorf("%d GiB on %d cores: Gitlet keeps %d MiB past the lines %+v, want %d", tc.memory/gib,
				tc.cores, got>>20, l, tc.gitlet>>20)
		}
		if l.Boxes < base || l.Boxes != tc.memory-engine-tc.gitlet {
			t.Errorf("%d GiB: the boxes keep %d MiB, want the rest past the engine's %d and Gitlet's %d, "+
				"and at least one run of %d", tc.memory/gib, l.Boxes>>20, engine>>20, tc.gitlet>>20, base>>20)
		}
		if l.Outside() != l.PageCache+l.ReadLane+l.Boxes {
			t.Errorf("%d GiB: outside the runtime %d, want the page cache, the read lane and the boxes",
				tc.memory/gib, l.Outside())
		}
	}
	// AND AT EVERY SIZE BETWEEN, so a core backed before the run's floor is
	// kept shows where the floor crosses a core's boundary.
	for memory := 4 * gib; memory <= 16*gib; memory += 32 << 20 {
		l := seatsNode(4, "claude-code").Of(memory, 4)
		engine := l.Kept() - l.Boxes
		backed := min(4, max(0, memory-engine-base)/gitproc.CoreMemory)
		if memory-engine-base < least {
			continue // Gitlet's floor and the run's do not both fit: the boxes keep theirs
		}
		if want := max(backed*gitproc.CoreMemory, least); memory-l.Kept() != want {
			t.Fatalf("%d MiB on 4 cores: Gitlet keeps %d MiB, want %d cores' shape past the engine's %d MiB "+
				"and one run", memory>>20, (memory-l.Kept())>>20, backed, engine>>20)
		}
	}
}

// A NODE SERVING NO GITLET KEEPS THE ENGINE'S OWN SHARE BESIDE ITS BOXES: once
// Gitlet's serving figure, for the broker, the heap past the pools and the
// store past its page cache, which the boxes would otherwise take; a set
// node.max_box_runs is the line exactly; a node with no box runs keeps neither,
// its lines as before. On 4 GiB and two cores with OpenCode's boxes, the line
// past its floor backs no second set of stage buffers: it keeps one, its
// memory the bound.
//
// Mutations, each red: keep no share; keep it on a node hosting no box runs;
// size a set line by the memory; weigh the runs at the lighter harness; count
// a set per core whatever the memory.
func TestANodeServingNoGitletKeepsTheEnginesShareBesideItsBoxes(t *testing.T) {
	t.Parallel()
	const memory, cores = int64(4) << 30, 2
	l := seatsNode(cores, "claude-code", "opencode").WithSets(memory, 0, 0)
	if floor, _ := seatsNode(cores, "opencode").BoxFloor(); l.LiveAdvances != 1 || l.LiveAdvancesBy != "memory" ||
		l.Boxes != floor+l.PastFloors {
		t.Errorf("4 GiB on two cores keeps %d sets bounded by %q, its boxes %d past a floor of %d, want one "+
			"set bounded by memory and the line past the floor what is past the floors, %d", l.LiveAdvances,
			l.LiveAdvancesBy, l.Boxes, floor, l.PastFloors)
	}
	if l.Serving != cache.ServingMemoryPerCore {
		t.Errorf("the engine's own share is %d, want Gitlet's serving figure once, %d", l.Serving,
			cache.ServingMemoryPerCore)
	}
	if l.Kept() != memory || l.Boxes != memory-(l.Runtime+l.Answers+l.PageCache+l.Serving) {
		t.Errorf("lines %+v keep %d of %d: the boxes take the rest past the engine's", l, l.Kept(), memory)
	}
	if floor, by := seatsNode(cores, "claude-code", "opencode").BoxFloor(); floor != baseOf(t, "opencode") ||
		by != "opencode" {
		t.Errorf("the floor is %d by %s, want one run of the heavier harness, opencode", floor, by)
	}
	set := seatsNode(cores, "claude-code")
	set.BoxRuns = 3
	if got := set.Of(memory, 0).Boxes; got != 3*baseOf(t, "claude-code") {
		t.Errorf("node.max_box_runs 3 keeps %d, want three runs at the one-turn peak", got)
	}
	none := seatsNode(cores)
	if got := none.Of(memory, 0); got.Serving != 0 || got.Boxes != 0 ||
		got.Kept() != got.Runtime+got.Answers+got.PageCache+got.ReadLane {
		t.Errorf("a node with no box runs keeps %+v, want its lines as before", got)
	}
}

// THE SETS OF STAGE BUFFERS PAST THE FIRST COME ONLY FROM WHAT THE MEMORY
// LEAVES PAST THE FLOORS, up to the node's turns or cores: a sized box line
// past its floor; else what is left past the lines and Gitlet's lanes (its
// transfers, its background's floor) where it serves, or the engine's own
// share where it serves none. The first is kept whatever the memory, none
// where no boxes run, and Of (what the lanes are sized against) counts it
// alone. The sets never grow the runtime's line past what is past the floors.
//
// Mutations, each red: count a set per core whatever the memory; keep no
// first set; take the sets past the first before the box floor, before
// Gitlet's lanes or its floor, or before the engine's share; count them in Of;
// size a set at the line rounded down.
func TestTheSetsPastTheFirstComeFromWhatIsPastTheFloors(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	// A set's whole cost: its line rounded up, and down.
	set, down := (executor.LiveAdvancePoolBytes()*10+8)/9, executor.LiveAdvancePoolBytes()*10/9
	// Four transfers and the background's floor: what Gitlet's lanes keep
	// beside the lines of a node of four read slots.
	lanes := 4*gitproc.TransferMemory + cache.MaintenanceFloor()
	fixed := seatsNode(4, "opencode")
	fixed.BoxRuns = 1
	byTurns := seatsNode(8)
	byTurns.LiveAdvancesAtMost, byTurns.LiveAdvancesAtMostBy = 3, "turns"
	unsized := seatsNode(4)
	unsized.PageCacheSized = false
	edge := unsized.Of(0, 0).Kept() + cache.ServingMemoryPerCore + set/2
	gitEdge := unsized.Of(0, 4).Kept() + lanes + set/2
	// Past its share the fewest sets at the line rounded down whose line, as
	// the runtime's sums it, is past them: they back one fewer past the first
	// at its cost, unless the line is whole.
	whole := 1
	for whole < 6 && int64(whole)*executor.LiveAdvancePoolBytes()*10/9 == int64(whole)*down {
		whole++
	}
	wide := seatsNode(8)
	wide.PageCacheSized = false
	snug, snugSets := wide.Of(0, 0).Kept()+cache.ServingMemoryPerCore+int64(whole)*down, whole
	if set == down {
		snugSets++
	}
	for _, tc := range []struct {
		name      string
		node      nodebudget.Node
		memory    int64
		readSlots int
		lanes     int64
		want      int
		by        string
	}{
		{"a box line the memory sizes, wide", seatsNode(8, "opencode"), 16 * gib, 0, 0, 8, "cores"},
		{"a set box line", fixed, 16 * gib, 0, 0, 4, "cores"},
		{"no box line beside Gitlet, past its lanes", seatsNode(4), 16 * gib, 4, lanes, 4, "cores"},
		{"no box line beside Gitlet, half a set past its lanes", unsized, gitEdge, 4, lanes, 1, "memory"},
		{"no box line and no Gitlet", seatsNode(4), 2 * gib, 0, 0, 1, "memory"},
		{"no box line and no Gitlet, at the turns", byTurns, 8 * gib, 0, 0, 3, "turns"},
		{"no box line and no Gitlet, half a set past its share", unsized, edge, 0, 0, 1, "memory"},
		{"no box line and no Gitlet, sets at the line rounded down past its share", wide, snug, 0, 0, snugSets, "memory"},
	} {
		l := tc.node.WithSets(tc.memory, tc.readSlots, tc.lanes)
		n := l.LiveAdvances
		if n != tc.want || l.LiveAdvancesBy != tc.by {
			t.Errorf("%s: %d sets bounded by %q, want %d by %q (past the floors %d MiB)", tc.name, n,
				l.LiveAdvancesBy, tc.want, tc.by, l.PastFloors>>20)
		}
		if int64(n-1)*set > l.PastFloors || n < tc.node.LiveAdvancesAtMost && int64(n)*set <= l.PastFloors {
			t.Errorf("%s: %d sets of %d bytes from %d past the floors, want as many as it backs", tc.name, n,
				set, l.PastFloors)
		}
		at := tc.node.Work
		at.LiveAdvances, at.ReadingBudget = n, l.ReadingBudget
		if l.Runtime != at.MemoryPools(tc.memory)*10/9 {
			t.Errorf("%s: the runtime's line %d does not count its %d sets", tc.name, l.Runtime, n)
		}
		one := tc.node.Of(tc.memory, tc.readSlots)
		at.LiveAdvances, at.ReadingBudget = 1, one.ReadingBudget
		if one.LiveAdvances != 1 || one.Runtime != at.MemoryPools(tc.memory)*10/9 {
			t.Errorf("%s: the lines Gitlet's lanes are sized against count %d sets, want the first alone",
				tc.name, one.LiveAdvances)
		}
		if grew := l.Runtime - one.Runtime; grew > l.PastFloors {
			t.Errorf("%s: the sets past the first grew the runtime's line %d bytes, past the %d past the floors",
				tc.name, grew, l.PastFloors)
		}
		floor, _ := tc.node.BoxFloor()
		var ahead int64
		switch {
		case floor > 0 && tc.node.BoxRuns == 0:
			if got := l.Boxes + int64(n-1)*set - floor - l.PastFloors; got < -int64(n) || got > int64(n) {
				t.Errorf("%s: the sets took %d bytes more or less than the box line past its floor", tc.name, got)
			}
		case tc.readSlots > 0:
			ahead = tc.lanes
		case l.Serving == 0:
			ahead = cache.ServingMemoryPerCore
		}
		if left := tc.memory - l.Kept(); n > 1 && left < ahead {
			t.Errorf("%s: the sets leave %d MiB, short of the %d MiB kept ahead of them", tc.name, left>>20,
				ahead>>20)
		}
		if l.Boxes < floor || tc.node.BoxRuns > 0 && l.Boxes != floor {
			t.Errorf("%s: the boxes keep %d, past a floor of %d", tc.name, l.Boxes, floor)
		}
	}
	if l := (nodebudget.Node{Work: executor.NodeWork{PersonReads: true}, LiveAdvancesAtMost: 4}).WithSets(8*gib,
		0, 0); l.LiveAdvances != 0 {
		t.Errorf("a node hosting no boxes keeps %d sets, want none", l.LiveAdvances)
	}
}

// A NODE SHORT OF ITS FLOOR KEEPS IT ALL THE SAME, so what it keeps passes its
// memory by the shortfall its boot is refused with (internal/engine).
//
// Mutation: shrink the line to what is left, and it goes red.
func TestANodeShortOfItsFloorKeepsItAllTheSame(t *testing.T) {
	t.Parallel()
	n := seatsNode(1, "opencode")
	floor, _ := n.BoxFloor()
	const memory = int64(1) << 30
	short := n.Of(memory, 0)
	if short.Boxes != floor || short.Kept() <= memory {
		t.Errorf("a %d-byte node keeps %d for its boxes and %d in all, want its floor %d and more than "+
			"its memory", memory, short.Boxes, short.Kept(), floor)
	}
}

// THE READINGS' BUDGET SITS BESIDE THE BOX LINE, in the runtime's line: one
// reading at its bound and a typical one for each run the box line admits at
// the lightest one-turn base among its harnesses, the most for which one more
// run beside one more reading would not fit the line before the budget, never
// squeezing the line below its floor or past its ceiling of one a turn; the
// box line is the rest past the budget. A set node.max_box_runs pairs its
// runs. None on a node hosting no boxes.
//
// Mutations, each red: leave the budget out of the runtime's line; size it
// by what the memory leaves, taking the box line to its floor; pair runs at
// the heaviest base; lift the ceiling; ignore a set line's runs; keep one
// where no boxes are hosted.
func TestTheReadingsBudgetSitsBesideTheBoxLine(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	line := func(b int64) int64 { return executor.ReadingPoolBytes(b) * 10 / 9 }
	bound, typical := executor.ReadingAtBoundBytes, executor.ReadingTypicalBytes
	light := min(baseOf(t, "claude-code"), baseOf(t, "opencode"))
	for _, memory := range []int64{4 * gib, 8 * gib, 32 * gib} {
		n := seatsNode(1, "claude-code", "opencode")
		l := n.Of(memory, 0)
		bare := n.Work
		floor, _ := n.BoxFloor()
		ceiling := executor.ReadingBudgetCeiling(bare.Turns)
		bare.LiveAdvances = l.LiveAdvances
		with := bare
		with.ReadingBudget = l.ReadingBudget
		if l.Runtime != with.MemoryPools(memory)*10/9 || with.MemoryPools(memory) <= bare.MemoryPools(memory) {
			t.Errorf("%d GiB: the runtime's line %d does not hold the readings' budget %d beside the pools",
				memory/gib, l.Runtime, l.ReadingBudget)
		}
		runs := (l.ReadingBudget - bound) / typical
		before := l.Boxes + line(l.ReadingBudget)
		more := before >= (runs+1)*light+line(bound+(runs+1)*typical) &&
			before-line(bound+(runs+1)*typical) >= floor
		if l.ReadingBudget > ceiling || (l.ReadingBudget-bound)%typical != 0 || l.Boxes < floor ||
			l.Boxes < runs*light || l.ReadingBudget < ceiling && more {
			t.Errorf("%d GiB: a readings' budget of %d MiB, %d runs' readings past one at its bound, leaves a "+
				"box line of %d MiB (%d before it, floor %d); want the most runs the line admits at %d MiB, "+
				"each beside its reading, at most its ceiling %d MiB", memory/gib, l.ReadingBudget>>20, runs,
				l.Boxes>>20, before>>20, floor>>20, light>>20, ceiling>>20)
		}
		if l.Kept() != memory {
			t.Errorf("%d GiB: the lines keep %d; the box line takes the rest past the budget", memory/gib,
				l.Kept())
		}
	}
	if got, want := seatsNode(1, "claude-code").Of(32*gib, 0).ReadingBudget,
		executor.ReadingBudgetCeiling(32); got != want {
		t.Errorf("32 GiB: a readings' budget of %d, want its ceiling %d", got, want)
	}
	set := seatsNode(1, "claude-code")
	set.BoxRuns = 3
	if got := set.Of(8*gib, 0).ReadingBudget; got != bound+3*typical {
		t.Errorf("node.max_box_runs 3 keeps a readings' budget of %d, want one at its bound and three "+
			"typical, %d", got, bound+3*typical)
	}
	if got := (nodebudget.Node{Work: executor.NodeWork{Turns: 8}}).Of(8*gib, 0).ReadingBudget; got != 0 {
		t.Errorf("a node hosting no boxes keeps a readings' budget of %d, want none", got)
	}
}

// A NODE WITH NO BOX LINE KEEPS THE READINGS' BUDGET ITS MEMORY LEAVES ROOM
// FOR, its ceiling at most: past its other lines and, in the box line's order
// of keeping, the engine's own share or Gitlet's shape (its one transfer and
// its background's floor), the budget at
// its line (executor.ReadingPoolBytes over nine tenths); one reading at its
// bound where nothing is left, and the ceiling where its memory could not be
// read.
//
// Mutations, each red: lift the ceiling; leave the engine's own share out;
// leave Gitlet's transfer out; keep less than one reading at its bound where
// nothing is left.
func TestANodeWithNoBoxLineKeepsTheReadingsBudgetItsMemoryLeavesRoomFor(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	n := seatsNode(1)
	ceiling := executor.ReadingBudgetCeiling(n.Work.Turns)
	if got := n.Of(64*gib, 0).ReadingBudget; got != ceiling {
		t.Errorf("64 GiB: a readings' budget of %d, want its ceiling %d", got, ceiling)
	}
	if got := n.UnsizedReadingBudget(); got != ceiling {
		t.Errorf("memory unread: a readings' budget of %d, want its ceiling %d", got, ceiling)
	}
	for _, tc := range []struct {
		memory int64
		slots  int
		share  int64
	}{
		{4 * gib, 0, cache.ServingMemoryPerCore},
		{4 * gib, 2, gitproc.TransferMemory + cache.MaintenanceFloor()},
	} {
		l := n.Of(tc.memory, tc.slots)
		if l.ReadingBudget <= executor.ReadingAtBoundBytes || l.ReadingBudget >= ceiling {
			t.Fatalf("%d GiB, %d read slots: a readings' budget of %d MiB, want less than its ceiling %d "+
				"and more than one reading at its bound", tc.memory/gib, tc.slots, l.ReadingBudget>>20,
				ceiling>>20)
		}
		if left := tc.memory - l.Kept() - tc.share; left < 0 || left >= 1<<20 {
			t.Errorf("%d GiB, %d read slots: the budget leaves %d bytes past the lines and the %d MiB share; "+
				"want under a mebibyte, and no less than nothing", tc.memory/gib, tc.slots, left,
				tc.share>>20)
		}
	}
	if got := n.Of(2*gib, 0).ReadingBudget; got != executor.ReadingAtBoundBytes {
		t.Errorf("2 GiB, its other lines past its memory: a readings' budget of %d, want one reading at its "+
			"bound, %d", got, executor.ReadingAtBoundBytes)
	}
}
