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
		counted := work
		counted.ReadingBudget = l.ReadingBudget
		if want := counted.MemoryPools(memory) * 10 / 9; l.Runtime != want || l.ReadingBudget == 0 {
			t.Errorf("the runtime's line is %d keeping a readings' budget of %d, want the pools and that "+
				"budget over nine tenths, %d", l.Runtime, l.ReadingBudget, want)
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

// seatsNode is a node running seats beside its boxes, on a company whose
// boxes on its host run harnesses.
func seatsNode(harnesses ...string) nodebudget.Node {
	return nodebudget.Node{Work: executor.NodeWork{Boxes: true, Turns: 32, PeerReads: 64, PersonReads: true},
		Conns: 32, PageCacheSized: true, Harnesses: harnesses}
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
// runs, then its boxes the rest. On the shapes the order was decided on, the
// room Gitlet keeps is that shape exactly and the boxes take what remains.
//
// Mutations, each red: back Gitlet's cores before the run's floor; drop the
// one-transfer floor; give the boxes no more than the floor.
func TestANodeKeepsItsBoxesAfterTheEnginesLinesARunAndGitletsShape(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	base := baseOf(t, "claude-code")
	for _, tc := range []struct {
		memory int64
		cores  int
		gitlet int64
	}{
		{4 * gib, 2, gitproc.TransferShare},
		{8 * gib, 4, 2 * gitproc.CoreMemory},
		{16 * gib, 4, 4 * gitproc.CoreMemory},
	} {
		l := seatsNode("claude-code").Of(tc.memory, tc.cores)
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
		l := seatsNode("claude-code").Of(memory, 4)
		engine := l.Kept() - l.Boxes
		backed := min(4, max(0, memory-engine-base)/gitproc.CoreMemory)
		if memory-engine-base < gitproc.TransferShare {
			continue // Gitlet's floor and the run's do not both fit: the boxes keep theirs
		}
		if want := max(backed*gitproc.CoreMemory, gitproc.TransferShare); memory-l.Kept() != want {
			t.Fatalf("%d MiB on 4 cores: Gitlet keeps %d MiB, want %d cores' shape past the engine's %d MiB "+
				"and one run", memory>>20, (memory-l.Kept())>>20, backed, engine>>20)
		}
	}
}

// A NODE SERVING NO GITLET KEEPS THE ENGINE'S OWN SHARE BESIDE ITS BOXES: once
// Gitlet's serving figure, for the broker, the heap past the pools and the
// store past its page cache, which the boxes would otherwise take; a set
// node.max_box_runs is the line exactly; a node with no box runs keeps neither,
// its lines as before.
//
// Mutations, each red: keep no share; keep it on a node hosting no box runs;
// size a set line by the memory; weigh the runs at the lighter harness.
func TestANodeServingNoGitletKeepsTheEnginesShareBesideItsBoxes(t *testing.T) {
	t.Parallel()
	const memory = int64(4) << 30
	l := seatsNode("claude-code", "opencode").Of(memory, 0)
	if l.Serving != cache.ServingMemoryPerCore {
		t.Errorf("the engine's own share is %d, want Gitlet's serving figure once, %d", l.Serving,
			cache.ServingMemoryPerCore)
	}
	if l.Kept() != memory || l.Boxes != memory-(l.Runtime+l.Answers+l.PageCache+l.Serving) {
		t.Errorf("lines %+v keep %d of %d: the boxes take the rest past the engine's", l, l.Kept(), memory)
	}
	if floor, by := seatsNode("claude-code", "opencode").BoxFloor(); floor != baseOf(t, "opencode") ||
		by != "opencode" {
		t.Errorf("the floor is %d by %s, want one run of the heavier harness, opencode", floor, by)
	}
	set := seatsNode("claude-code")
	set.BoxRuns = 3
	if got := set.Of(memory, 0).Boxes; got != 3*baseOf(t, "claude-code") {
		t.Errorf("node.max_box_runs 3 keeps %d, want three runs at the one-turn peak", got)
	}
	none := seatsNode()
	if got := none.Of(memory, 0); got.Serving != 0 || got.Boxes != 0 ||
		got.Kept() != got.Runtime+got.Answers+got.PageCache+got.ReadLane {
		t.Errorf("a node with no box runs keeps %+v, want its lines as before", got)
	}
}

// A NODE SHORT OF ITS FLOOR KEEPS IT ALL THE SAME, so what it keeps passes its
// memory by the shortfall its boot is refused with (internal/engine).
//
// Mutation: shrink the line to what is left, and it goes red.
func TestANodeShortOfItsFloorKeepsItAllTheSame(t *testing.T) {
	t.Parallel()
	n := seatsNode("opencode")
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
		n := seatsNode("claude-code", "opencode")
		l := n.Of(memory, 0)
		bare := n.Work
		floor, _ := n.BoxFloor()
		ceiling := executor.ReadingBudgetCeiling(bare.Turns)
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
	if got, want := seatsNode("claude-code").Of(32*gib, 0).ReadingBudget,
		executor.ReadingBudgetCeiling(32); got != want {
		t.Errorf("32 GiB: a readings' budget of %d, want its ceiling %d", got, want)
	}
	set := seatsNode("claude-code")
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
// of keeping, the engine's own share or Gitlet's one transfer, the budget at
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
	n := seatsNode()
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
		{4 * gib, 2, gitproc.TransferShare},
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
