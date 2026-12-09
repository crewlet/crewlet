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
		counted.Readings = l.Readings
		if want := counted.MemoryPools(memory) * 10 / 9; l.Runtime != want || l.Readings == 0 {
			t.Errorf("the runtime's line is %d keeping %d readings, want the pools and those readings over "+
				"nine tenths, %d", l.Runtime, l.Readings, want)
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

// A NODE KEEPS AS MANY READINGS OF ITS RUNS AS ITS BOX LINE ADMITS RUNS, in its
// runtime's line: the most the line its other lines leave holds at the
// lightest one-turn base among its harnesses, each beside its reading's own
// line, never squeezing the box line below its floor; the runtime's line holds
// each beside its pools, and the box line is the rest past them. None on a
// node hosting no boxes. A node with no line is held to its memory in
// TestANodeWithNoBoxLineKeepsTheReadingsItsMemoryLeavesRoomFor.
//
// Mutations, each red: count readings at the heaviest harness's base; leave
// them out of the runtime's line; count them off the line as if they took
// nothing of it; let them squeeze the line below its floor.
func TestANodeKeepsAsManyReadingsAsItsBoxLineAdmitsRuns(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	light := min(baseOf(t, "claude-code"), baseOf(t, "opencode"))
	each := int64(executor.ReadingPoolBytes) * 10 / 9
	for _, memory := range []int64{4 * gib, 8 * gib, 32 * gib} {
		n := seatsNode("claude-code", "opencode")
		l := n.Of(memory, 0)
		bare := n.Work
		// The line the readings were counted off is the box line before
		// they took their share of the memory.
		before := l.Boxes + l.Runtime - bare.MemoryPools(memory)*10/9
		floor, _ := n.BoxFloor()
		more := int64(l.Readings) + 1
		if l.Boxes < floor || l.Readings > 1 && l.Boxes/light < int64(l.Readings) ||
			before-more*each >= more*light && before-more*each >= floor {
			t.Errorf("%d GiB: %d readings leave a box line of %d MiB (%d MiB before them, its floor %d); "+
				"want the most whose runs the line left admits at the lightest base, %d MiB, above the floor",
				memory/gib, l.Readings, l.Boxes>>20, before>>20, floor>>20, light>>20)
		}
		with := bare
		with.Readings = l.Readings
		if l.Runtime != with.MemoryPools(memory)*10/9 || with.MemoryPools(memory) <= bare.MemoryPools(memory) {
			t.Errorf("%d GiB: the runtime's line %d does not hold the %d readings beside the pools", memory/gib,
				l.Runtime, l.Readings)
		}
		if l.Kept() != memory {
			t.Errorf("%d GiB: the lines keep %d; the box line takes the rest past the readings", memory/gib,
				l.Kept())
		}
	}
	set := seatsNode("claude-code")
	set.BoxRuns = 3
	if got := set.Of(8*gib, 0).Readings; got != 3 {
		t.Errorf("node.max_box_runs 3 keeps %d readings, want three", got)
	}
	if got := (nodebudget.Node{Work: executor.NodeWork{Turns: 8}}).Of(8*gib, 0).Readings; got != 0 {
		t.Errorf("a node hosting no boxes keeps %d readings, want none", got)
	}
}

// A NODE WITH NO BOX LINE KEEPS THE READINGS ITS MEMORY LEAVES ROOM FOR, one
// for each turn at most: past its other lines and, in the box line's order of
// keeping, the engine's own share or Gitlet's one transfer, each reading at
// its line (executor.ReadingPoolBytes over nine tenths); one where nothing is
// left, and one for each turn where its memory could not be read.
//
// Mutations, each red: lift the ceiling of one a turn; leave the engine's own
// share out; leave Gitlet's transfer out; keep none where nothing is left.
func TestANodeWithNoBoxLineKeepsTheReadingsItsMemoryLeavesRoomFor(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	n := seatsNode()
	turns := n.Work.Turns
	each := int64(executor.ReadingPoolBytes) * 10 / 9
	if got := n.Of(64*gib, 0).Readings; got != turns {
		t.Errorf("64 GiB: %d readings, want one for each of its %d turns", got, turns)
	}
	if got := n.UnsizedReadings(); got != turns {
		t.Errorf("memory unread: %d readings, want one for each of its %d turns", got, turns)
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
		if l.Readings < 1 || l.Readings >= turns {
			t.Fatalf("%d GiB, %d read slots: %d readings, want fewer than its %d turns and at least one",
				tc.memory/gib, tc.slots, l.Readings, turns)
		}
		if left := tc.memory - l.Kept() - tc.share; left < 0 || left >= each {
			t.Errorf("%d GiB, %d read slots: %d readings leave %d MiB past the lines and the %d MiB share; "+
				"want less than one more reading's %d MiB, and no less than nothing", tc.memory/gib, tc.slots,
				l.Readings, left>>20, tc.share>>20, each>>20)
		}
	}
	if got := n.Of(2*gib, 0).Readings; got != 1 {
		t.Errorf("2 GiB, its other lines past its memory: %d readings, want one", got)
	}
}
