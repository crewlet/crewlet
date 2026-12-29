package nodebudget_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	modulehost "github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sourcetree"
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
		if l.Kept() != l.Runtime+l.Answers+l.PageCache+l.ReadLane+l.Rebuild ||
			l.Outside() != l.PageCache+l.ReadLane+l.Rebuild {
			t.Errorf("lines %+v: kept %d, outside %d, want every line, and the page cache with the read lane "+
				"and the rebuilds", l, l.Kept(), l.Outside())
		}
	}
}

// A NODE HOSTING BOXES KEEPS ONE SESSION STORE'S REBUILD AT THE BOUND, outside
// the runtime: the memory its rebuilds share, the data and main stack every
// child of theirs is held within, whatever its memory; a node hosting none
// keeps none.
//
// The reference states the line, and the deployment guide how a store's share is
// figured.
//
// Mutations, each red: keep no rebuild line; keep it inside the runtime (out
// of Outside); keep it on a node hosting no boxes; change the share's base or
// its multiple; leave the stack out of it.
func TestANodeHostingBoxesKeepsOneStoreRebuildAtTheBound(t *testing.T) {
	t.Parallel()
	for _, memory := range []int64{4 << 30, 64 << 30} {
		l := seatsNode(8, "claude-code").WithSets(memory, 0, 0)
		if l.Rebuild != executorkeep.StoreRoomMemoryBytes {
			t.Errorf("at %d bytes: the rebuild line is %d, want the rebuilds' room, %d", memory, l.Rebuild,
				executorkeep.StoreRoomMemoryBytes)
		}
		bare := l
		bare.Rebuild = 0
		if l.Outside()-bare.Outside() != l.Rebuild || l.Kept()-bare.Kept() != l.Rebuild {
			t.Errorf("at %d bytes: the rebuild line is not held outside the runtime and kept", memory)
		}
	}
	if l := (nodebudget.Node{Conns: 32}).Of(8<<30, 0); l.Rebuild != 0 {
		t.Errorf("a node hosting no boxes keeps a rebuild line of %d, want none", l.Rebuild)
	}
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "guides", "deployment.md"))
	if err != nil {
		t.Fatal(err)
	}
	room := executorkeep.StoreRoomMemoryBytes >> 20
	if line := fmt.Sprintf("| %d %03d MiB | running seats |", room/1000, room%1000); !strings.Contains(
		nodeshape.MemoryReference(), line) {
		t.Errorf("crewlet reference memory does not say %q of the stores' rebuilds", line)
	}
	want := fmt.Sprintf("the memory they share, one store at the bound (%d MiB: %d MiB its process may hold "+
		"before its limit, 64 MiB and eleven times its store, and %d MiB for its main thread's stack)",
		executorkeep.StoreMaxBytes>>20,
		executorkeep.StoreRebuildBaseBytes>>20, executorkeep.StoreRebuildStackBytes>>20)
	if executorkeep.StoreRoomMemoryBytes%(1<<20) != 0 ||
		executorkeep.StoreRoomMemoryBytes != executorkeep.StoreRebuildDataBytes(executorkeep.StoreMaxBytes)+
			executorkeep.StoreRebuildStackBytes ||
		executorkeep.StoreRebuildDataBytes(0) != executorkeep.StoreRebuildBaseBytes+64<<20 ||
		executorkeep.StoreRebuildDataBytes(1<<20)-executorkeep.StoreRebuildDataBytes(0) != 11<<20 ||
		!strings.Contains(strings.Join(strings.Fields(string(raw)), " "), want) {
		t.Errorf("docs/guides/deployment.md does not say %q of a rebuild's memory, its base, 64 MiB, eleven "+
			"times its store and its main stack", want)
	}
}

// A NODE COUNTS THE PROCESS ITS ENGINE RUNS BELOW, outside the engine's own memory,
// and none for an engine on its own: its boxes give it up, not the engine's runtime,
// whose limit would otherwise promise the heap what the parent holds.
//
// Mutations, each red: keep no line for it; keep it on an engine on its own; leave it
// out of Outside, or of Kept.
func TestANodeCountsTheProcessItsEngineRunsBelow(t *testing.T) {
	t.Parallel()
	const memory = int64(8) << 30
	n := seatsNode(4, "claude-code")
	alone := n.Of(memory, 0)
	n.Parent = true
	beside := n.Of(memory, 0)
	if alone.Parent != 0 || beside.Parent != engineparent.Memory {
		t.Errorf("the parent's line is %d on its own and %d beside one, want 0 and %d", alone.Parent, beside.Parent,
			engineparent.Memory)
	}
	if beside.Boxes != alone.Boxes-beside.Parent || beside.Outside() != alone.Outside() || beside.Kept() != alone.Kept() {
		t.Errorf("beside a parent the boxes keep %d of %d, with %d and then %d held outside the runtime; want the "+
			"parent's %d to come out of the boxes'", beside.Boxes, alone.Boxes, alone.Outside(), beside.Outside(),
			beside.Parent)
	}
}

// A NODE THAT RUNS MODULES' PROGRAMS COUNTS THE PROCESSES THEY RUN IN, outside the
// engine's own memory, and every other counts none: its boxes give the line up, not
// the engine's runtime, whose limit would otherwise promise the heap what the
// programs hold.
//
// Mutations, each red: keep no line for them; keep it on a node that runs none; leave
// it out of Outside, or of Kept.
func TestANodeCountsItsModulesPrograms(t *testing.T) {
	t.Parallel()
	const memory = int64(16) << 30 // at half of it the boxes would be at their floor beside them
	n := seatsNode(4, "claude-code")
	without := n.Of(memory, 0)
	n.Programs = true
	with := n.Of(memory, 0)
	if want := modulehost.MemoryOf(memory); without.Programs != 0 || with.Programs != want {
		t.Errorf("the programs' line is %d on a node that runs none and %d on one that does, want 0 and %d",
			without.Programs, with.Programs, want)
	}
	if with.Boxes != without.Boxes-with.Programs || with.Outside() != without.Outside() || with.Kept() != without.Kept() {
		t.Errorf("beside programs the boxes keep %d of %d, with %d and then %d held outside the runtime; want the "+
			"programs' %d to come out of the boxes'", with.Boxes, without.Boxes, without.Outside(), with.Outside(),
			with.Programs)
	}
}

// A NODE THAT ANSWERS QUESTIONS FROM A BOX KEEPS THE MEMORY OF ONE, outside the engine's
// own, and every other keeps none: its agents' boxes give it up, so that a question does
// not wait behind them.
//
// Mutations, each red: keep no line for it; keep it on a node that makes none; leave it
// out of Outside, or of Kept.
func TestANodeKeepsTheMemoryOfAQuestionsBox(t *testing.T) {
	t.Parallel()
	const memory = int64(8) << 30
	n := seatsNode(4, "claude-code")
	without := n.Of(memory, 0)
	n.Assistant = true
	with := n.Of(memory, 0)
	if without.Assistant != 0 || with.Assistant != nodebudget.AssistantBox {
		t.Errorf("the box's line is %d on a node that makes none and %d on one that does, want 0 and %d",
			without.Assistant, with.Assistant, nodebudget.AssistantBox)
	}
	if with.Boxes != without.Boxes-with.Assistant || with.Outside() != without.Outside() || with.Kept() != without.Kept() {
		t.Errorf("beside it the agents' boxes keep %d of %d, with %d and then %d held outside the runtime; want its "+
			"%d to come out of theirs", with.Boxes, without.Boxes, without.Outside(), with.Outside(), with.Assistant)
	}
}

// A MAIL SERVER KEEPS THE MEMORY THAT EMAIL MAY TAKE, outside the engine's own, and every other
// node none: its agents' boxes give it up, so that an email that somebody made heavy ends no run.
//
// Mutations, each red: keep no line for it; leave it out of Outside, or of Kept.
func TestAMailServerKeepsTheMemoryOfEmail(t *testing.T) {
	t.Parallel()
	const memory, line = int64(12) << 30, int64(3) << 30
	n := seatsNode(4, "claude-code")
	without := n.Of(memory, 0)
	n.Email = line
	with := n.Of(memory, 0)
	if without.Email != 0 || with.Email != line {
		t.Errorf("email's line is %d on a node that takes none and %d on a mail server, want 0 and %d", without.Email, with.Email, line)
	}
	if with.Boxes != without.Boxes-line || with.Outside() != without.Outside() || with.Kept() != without.Kept() {
		t.Errorf("beside it the agents' boxes keep %d of %d, with %d and then %d held outside the runtime; want its "+
			"%d to come out of theirs", with.Boxes, without.Boxes, without.Outside(), with.Outside(), line)
	}
}

// EMAIL MAY TAKE WHAT ITS PROCESSES MAY, AND A PROGRAM FOR EACH CHECK THAT CAN RUN AT ONCE: every
// member of the fleet that either model is, with all its slots, since nothing else bounds them. A
// model that checks nothing counts for nothing, and one on a harness of the administrator's own as
// much as the heaviest that was measured.
//
// Mutations, each red: count one check; the first model alone; a fleet's first member; a slot too
// few; nothing for a harness that nobody measured.
func TestEmailMayTakeAProgramForEachCheckAtOnce(t *testing.T) {
	t.Parallel()
	base := func(name string) int64 {
		peak, ok := executor.ResidentPeakOf(name)
		if !ok {
			t.Fatalf("the premise: %s was measured", name)
		}
		return peak.Base()
	}
	var heaviest int64
	for _, h := range executor.Registered() {
		heaviest = max(heaviest, base(h.Name()))
	}
	company := func(first, second string) *config.Company {
		c := &config.Company{}
		c.Providers.LLM = map[string]config.LLMProvider{
			"a": {}, "b": {Harness: config.HarnessCodex, MaxConcurrent: 1}, "own": {Harness: config.HarnessCustom, MaxConcurrent: 2}}
		c.Providers.LLMFleets = map[string]config.LLMFleet{"both": {Members: []string{"a", "own"}}}
		c.Email.Checks.Model, c.Email.Checks.SecondModel = first, second
		return c
	}
	for _, tc := range []struct {
		first, second string
		atOnce        int
		programs      int64
	}{
		{"a", "b", 5, 4*base("claude-code") + base("codex")},
		{"b", "b", 2, 2 * base("codex")}, // which config refuses, and here counts for each
		{"fleet:both", "b", 7, 4*base("claude-code") + 2*heaviest + base("codex")},
		{"b", "", 1, base("codex")},
		{"gone", "b", 1, base("codex")},
	} {
		c := company(tc.first, tc.second)
		if atOnce, bytes := nodebudget.EmailChecks(c); atOnce != tc.atOnce || bytes != tc.programs {
			t.Errorf("checked by %q and %q there are %d at once that take %d, want %d and %d", tc.first, tc.second, atOnce, bytes,
				tc.atOnce, tc.programs)
		}
		if got, want := nodebudget.EmailLine(c), mailserver.Memory()+tc.programs; got != want {
			t.Errorf("checked by %q and %q email may take %d, want %d", tc.first, tc.second, got, want)
		}
	}
}

// A NODE HOLDS ITS LINES WHERE ITS MEMORY HAS ROOM FOR THE ENGINE BESIDE THEM: the engine's own
// share is among the lines of a node with boxes, and one without keeps none and needs it too.
//
// Mutations, each red: ask for the lines alone; ask for the share twice of a node with boxes.
func TestANodeHoldsItsLinesBesideTheEngine(t *testing.T) {
	t.Parallel()
	for name, of := range map[string]struct {
		node   nodebudget.Node
		beside int64
	}{
		"without boxes": {nodebudget.Node{Email: 1 << 30}, cache.ServingMemoryPerCore},
		"with boxes":    {seatsNode(1, "claude-code"), 0},
	} {
		said := map[bool]int{}
		for memory := int64(1) << 30; memory < 16<<30; memory += 1 << 20 {
			holds := of.node.Holds(memory)
			if want := of.node.Of(memory, 0).Kept()+of.beside <= memory; holds != want {
				t.Fatalf("%s: of %d it holds its lines %v, want %v", name, memory, holds, want)
			}
			said[holds]++
		}
		if len(said) != 2 {
			t.Errorf("%s: the premise, that some of these are too small and some are not: %v", name, said)
		}
	}
}

// THE LEAST MEMORY IS ENOUGH, AND A MEBIBYTE LESS IS NOT, for whoever is told how much to give a
// server. Where nothing is enough the search ends all the same.
//
// Mutations, each red: give the last that was too small, or the first that was enough; search on.
func TestTheLeastMemoryIsEnoughAndAMebibyteLessIsNot(t *testing.T) {
	t.Parallel()
	const mebi = int64(1) << 20
	for _, needs := range []int64{1, mebi, mebi + 1, 3 * mebi, 5<<30 - 1, 5 << 30, 1<<42 - 1} {
		least := nodebudget.LeastMemory(func(memory int64) bool { return memory >= needs })
		if least%mebi != 0 || least < needs || least-mebi >= needs {
			t.Errorf("where %d bytes are enough, the least to the mebibyte is %d", needs, least)
		}
	}
	if got := nodebudget.LeastMemory(func(int64) bool { return false }); got != 1<<42 {
		t.Errorf("where nothing is enough the search ends at %d", got)
	}
}

// A QUESTION'S BOX HOLDS ITS HARNESS AND AS MUCH AGAIN, for the files and the commands of
// its model, whichever of the harnesses that have a run in one it is.
//
// Mutation: halve the box.
func TestAQuestionsBoxHoldsMoreThanItsHarness(t *testing.T) {
	t.Parallel()
	var boxed []string
	for _, name := range harnessprofile.BuiltinNames() {
		profile, _ := harnessprofile.Builtin(name)
		if _, ok := profile.BoxedRun(); !ok {
			continue
		}
		boxed = append(boxed, name)
		peak, ok := executor.ResidentPeakOn(name, sandbox.Container)
		if !ok || 2*peak.Base() > nodebudget.AssistantBox {
			t.Errorf("%s takes %d at its peak (known: %v) of a box of %d", name, peak.Base(), ok, nodebudget.AssistantBox)
		}
	}
	if len(boxed) == 0 {
		t.Fatal("the premise: some harness has a run in a box")
	}
}

// A NODE'S RUNTIME LINE COUNTS ITS OBJECT STORE'S BUFFERS WHOLE, whatever else
// it runs: the backend's figure with the heap's room, over nine tenths, on a
// node with no other pool and beside a node's boxes alike; none where the
// node holds none.
//
// Mutations, each red: count the buffers only where the node hosts boxes;
// count them without the heap's room; count one part short.
func TestANodesRuntimeLineCountsItsObjectStoresBuffers(t *testing.T) {
	t.Parallel()
	const memory, buffers = int64(8) << 30, int64(160) << 20
	for _, work := range []executor.NodeWork{{}, {Boxes: true, Turns: 32, PeerReads: 64, PersonReads: true}} {
		work.ObjectBuffers = buffers
		l := nodebudget.Node{Work: work, Conns: 32}.Of(memory, 0)
		at := work
		at.ReadingBudget, at.LiveAdvances = l.ReadingBudget, l.LiveAdvances
		bare := at
		bare.ObjectBuffers = 0
		if pools := at.MemoryPools(memory); pools-bare.MemoryPools(memory) != buffers*3/2 ||
			l.Runtime != pools*10/9 {
			t.Errorf("boxes %v: the runtime's line is %d of pools %d, %d past the same pools without %d "+
				"bytes of object buffers; want them with the heap's room, over nine tenths", work.Boxes,
				l.Runtime, pools, pools-bare.MemoryPools(memory), buffers)
		}
	}
	if l := (nodebudget.Node{Conns: 32}).Of(memory, 0); l.Runtime != 0 {
		t.Errorf("a node with no pool and no object buffers keeps a runtime line of %d, want none", l.Runtime)
	}
}

// seatsNode is a node of cores running seats beside its boxes, its objects on
// nats, on a company whose direct boxes run harnesses: its live readings redact
// at most at its cores (executor.LiveAdvancesAtMost, its 32 turns past them).
func seatsNode(cores int, harnesses ...string) nodebudget.Node {
	var runs []config.HostRun
	for _, name := range harnesses {
		runs = append(runs, config.HostRun{Harness: name, Cell: config.PlacementDirect})
	}
	return nodebudget.Node{Work: executor.NodeWork{Boxes: true, Turns: 32, PeerReads: 64, PersonReads: true,
		ObjectBuffers: natsobj.BufferBytes}, Conns: 32, PageCacheSized: true, Runs: runs, LiveAdvancesAtMost: cores,
		LiveAdvancesAtMostBy: "cores"}
}

// baseOf is name's one-turn peak in a direct box, as its runner declares it.
func baseOf(t *testing.T, name string) int64 {
	t.Helper()
	p, ok := executor.ResidentPeakOn(name, sandbox.Direct)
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
		{7 * gib, 2, least},
		{11 * gib, 4, 2 * gitproc.CoreMemory},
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
		if l.Outside() != l.PageCache+l.ReadLane+l.Rebuild+l.Boxes {
			t.Errorf("%d GiB: outside the runtime %d, want the page cache, the read lane, the rebuilds and "+
				"the boxes", tc.memory/gib, l.Outside())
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

// leastHolding is the least memory, to the mebibyte, whose lines at n's
// floors (Of, serving no Gitlet) it holds: the smallest node of n's shape
// that boots.
func leastHolding(n nodebudget.Node) int64 {
	const mib = int64(1) << 20
	lo, hi := int64(0), int64(256)<<30
	for hi-lo > mib {
		if mid := (lo + hi) / 2 / mib * mib; n.Of(mid, 0).Kept() <= mid {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi
}

// What one more typical reading and one more set add to the runtime's line,
// each rounded up as WithSets counts them.
func readingStep() int64 { return (executor.ReadingPoolBytes(executor.ReadingTypicalBytes)*10 + 8) / 9 }
func setStep() int64     { return (executor.LiveAdvancePoolBytes()*10 + 8) / 9 }

// A NODE SERVING NO GITLET KEEPS THE ENGINE'S OWN SHARE BESIDE ITS BOXES: once
// Gitlet's serving figure, for the broker, the heap past the pools and the
// store past its page cache, which the boxes would otherwise take; a node with no
// box runs keeps neither, its lines as before. The smallest node of two cores with
// OpenCode's boxes that holds its floors keeps one set and one reading's floor, its
// memory the bound, and the line past its floor what is past the floors.
//
// Mutations, each red: keep no share; keep it on a node hosting no box runs;
// weigh the runs at the lighter harness; count a set per core whatever the memory.
func TestANodeServingNoGitletKeepsTheEnginesShareBesideItsBoxes(t *testing.T) {
	t.Parallel()
	const cores = 2
	n := seatsNode(cores, "claude-code", "opencode")
	memory := leastHolding(n)
	if short := memory - 1<<20; n.Of(short, 0).Kept() <= short {
		t.Fatalf("the premise: %d MiB is not the least that holds the floors", memory>>20)
	}
	l := n.WithSets(memory, 0, 0)
	if floor, _ := seatsNode(cores, "opencode").BoxFloor(); l.LiveAdvances != 1 || l.LiveAdvancesBy != "memory" ||
		l.Readings != 1 || l.Boxes != floor+l.PastFloors {
		t.Errorf("%d MiB on two cores keeps %d sets bounded by %q and %d readings, its boxes %d past a floor "+
			"of %d; want one set bounded by memory, the readings' floor alone, and the line past the floor "+
			"what is past the floors, %d", memory>>20, l.LiveAdvances, l.LiveAdvancesBy, l.Readings, l.Boxes,
			floor, l.PastFloors)
	}
	if l.Serving != cache.ServingMemoryPerCore {
		t.Errorf("the engine's own share is %d, want Gitlet's serving figure once, %d", l.Serving,
			cache.ServingMemoryPerCore)
	}
	if l.Kept() != memory || l.Boxes != memory-(l.Runtime+l.Answers+l.PageCache+l.Serving+l.Rebuild) {
		t.Errorf("lines %+v keep %d of %d: the boxes take the rest past the engine's", l, l.Kept(), memory)
	}
	if floor, by := n.BoxFloor(); floor != baseOf(t, "opencode") || by != "opencode" {
		t.Errorf("the floor is %d by %s, want one run of the heavier harness, opencode", floor, by)
	}
	none := seatsNode(cores)
	if got := none.Of(memory, 0); got.Serving != 0 || got.Boxes != 0 ||
		got.Kept() != got.Runtime+got.Answers+got.PageCache+got.ReadLane+got.Rebuild {
		t.Errorf("a node with no box runs keeps %+v, want its lines as before", got)
	}
}

// A NODE HOSTING BOXES KEEPS THE READINGS' FLOOR BESIDE ITS FIRST SET at its
// floors (Of, what Gitlet's lanes are sized against): one reading of a run at
// its bound and one typical (executor.ReadingAtBoundBytes,
// ReadingTypicalBytes), in the runtime's line, whatever its memory, box line or
// read lane; ReadingsFloorLine is what that floor takes of the line. A node
// hosting no boxes keeps none; one whose memory could not be read keeps the
// ceiling.
//
// Mutations, each red: drop the typical reading from the floor; keep no
// readings' budget at the floors; leave it out of the runtime's line; size
// ReadingsFloorLine without the heap's room or the limit's tenth.
func TestANodeKeepsTheReadingsFloorBesideItsFirstSet(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	floor := executor.ReadingAtBoundBytes() + executor.ReadingTypicalBytes
	for _, n := range []nodebudget.Node{seatsNode(2, "claude-code"), seatsNode(4)} {
		for _, memory := range []int64{2 * gib, 4 * gib, 64 * gib} {
			for _, slots := range []int{0, 2} {
				l := n.Of(memory, slots)
				at := n.Work
				at.LiveAdvances, at.ReadingBudget = 1, floor
				if l.ReadingBudget != floor || l.Readings != 1 || l.LiveAdvances != 1 ||
					l.Runtime != at.MemoryPools(memory)*10/9 {
					t.Errorf("%v, %d GiB, %d read slots: a readings' budget of %d for %d readings beside %d "+
						"sets in a runtime line of %d; want one at its bound and one typical, %d, beside the "+
						"first set, in the line", n.Runs, memory/gib, slots, l.ReadingBudget, l.Readings,
						l.LiveAdvances, l.Runtime, floor)
				}
				bare := at
				bare.ReadingBudget = 0
				// The half of the pools and the ninths of the line are rounded down over the whole
				// sum, so the floor can take two bytes more in it than on its own.
				if grew := l.Runtime - bare.MemoryPools(memory)*10/9; grew < nodebudget.ReadingsFloorLine() ||
					grew > nodebudget.ReadingsFloorLine()+2 {
					t.Errorf("%d GiB: the readings' floor takes %d of the runtime's line, want "+
						"ReadingsFloorLine %d", memory/gib, grew, nodebudget.ReadingsFloorLine())
				}
			}
		}
	}
	if want := executor.ReadingPoolBytes(floor) * 10 / 9; nodebudget.ReadingsFloorLine() != want {
		t.Errorf("ReadingsFloorLine is %d, want the floor's pool over nine tenths, %d",
			nodebudget.ReadingsFloorLine(), want)
	}
	none := nodebudget.Node{Work: executor.NodeWork{Turns: 8}}
	if l := none.Of(8*gib, 0); l.ReadingBudget != 0 || l.Readings != 0 || none.UnsizedReadingBudget() != 0 {
		t.Errorf("a node hosting no boxes keeps a readings' budget of %d for %d readings, want none",
			l.ReadingBudget, l.Readings)
	}
	n := seatsNode(1)
	if got, want := n.UnsizedReadingBudget(), executor.ReadingBudgetCeiling(n.Work.Turns); got != want {
		t.Errorf("memory unread: a readings' budget of %d, want its ceiling %d", got, want)
	}
}

// THE SETS OF STAGE BUFFERS PAST THE FIRST COME ONLY FROM WHAT THE MEMORY
// LEAVES PAST THE FLOORS, up to the node's turns or cores, beside the readings
// past theirs: a sized box line past its floor; else what is left past the
// lines and Gitlet's lanes and floor, or the engine's own share where Gitlet
// serves none. The first is kept whatever the memory, none where no boxes run,
// and Of counts it alone. Neither outgrows what is past the floors, nor
// leaves room for one more of it.
//
// Mutations, each red: count a set per core whatever the memory; keep no
// first set; take the sets past the first before the box floor, before
// Gitlet's lanes or its floor, or before the engine's share; count them in Of;
// size a set at the line rounded down.
func TestTheSetsPastTheFirstComeFromWhatIsPastTheFloors(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	set, down, step := setStep(), executor.LiveAdvancePoolBytes()*10/9, readingStep()
	bound, typical := executor.ReadingAtBoundBytes(), executor.ReadingTypicalBytes
	// Four transfers and the background's floor: what Gitlet's lanes keep
	// beside the lines of a node of four read slots.
	lanes := 4*gitproc.TransferMemory + cache.MaintenanceFloor()
	byTurns := seatsNode(8)
	byTurns.LiveAdvancesAtMost, byTurns.LiveAdvancesAtMostBy = 3, "turns"
	unsized := seatsNode(4)
	unsized.PageCacheSized = false
	edge := unsized.Of(0, 0).Kept() + cache.ServingMemoryPerCore + min(set, step)/2
	gitEdge := unsized.Of(0, 4).Kept() + lanes + min(set, step)/2
	// Past its share the fewest sets at the line rounded down whose line, as
	// the runtime's sums it, is past them: they back one fewer past the first
	// at its cost, unless the line is whole. One turn: no reading past the
	// floor takes its turn.
	whole := 1
	for whole < 6 && int64(whole)*executor.LiveAdvancePoolBytes()*10/9 == int64(whole)*down {
		whole++
	}
	wide := seatsNode(8)
	wide.PageCacheSized, wide.Work.Turns = false, 1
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
		{"a box line, wide", seatsNode(8, "opencode"), 16 * gib, 0, 0, 8, "cores"},
		{"no box line beside Gitlet, past its lanes", seatsNode(4), 16 * gib, 4, lanes, 4, "cores"},
		{"no box line beside Gitlet, half a step past its lanes", unsized, gitEdge, 4, lanes, 1, "memory"},
		{"no box line and no Gitlet", seatsNode(4), 2 * gib, 0, 0, 1, "memory"},
		{"no box line and no Gitlet, at the turns", byTurns, 8 * gib, 0, 0, 3, "turns"},
		{"no box line and no Gitlet, half a step past its share", unsized, edge, 0, 0, 1, "memory"},
		{"no box line and no Gitlet, sets at the line rounded down past its share", wide, snug, 0, 0, snugSets, "memory"},
	} {
		l := tc.node.WithSets(tc.memory, tc.readSlots, tc.lanes)
		n, r := l.LiveAdvances, l.Readings
		if n != tc.want || l.LiveAdvancesBy != tc.by {
			t.Errorf("%s: %d sets bounded by %q, want %d by %q (past the floors %d MiB)", tc.name, n,
				l.LiveAdvancesBy, tc.want, tc.by, l.PastFloors>>20)
		}
		spent := int64(n-1)*set + int64(r-1)*step
		if spent > l.PastFloors || n < tc.node.LiveAdvancesAtMost && spent+set <= l.PastFloors ||
			l.ReadingsBy == "memory" && spent+step <= l.PastFloors {
			t.Errorf("%s: %d sets of %d bytes and %d readings of %d (bounded by %q) from %d past the floors, "+
				"want as many as it backs", tc.name, n, set, r, step, l.ReadingsBy, l.PastFloors)
		}
		if l.ReadingBudget != bound+int64(r)*typical {
			t.Errorf("%s: a readings' budget of %d for %d readings, want one at its bound and %d typical",
				tc.name, l.ReadingBudget, r, r)
		}
		at := tc.node.Work
		at.LiveAdvances, at.ReadingBudget = n, l.ReadingBudget
		if l.Runtime != at.MemoryPools(tc.memory)*10/9 {
			t.Errorf("%s: the runtime's line %d does not count its %d sets and its readings", tc.name, l.Runtime, n)
		}
		one := tc.node.Of(tc.memory, tc.readSlots)
		at.LiveAdvances, at.ReadingBudget = 1, one.ReadingBudget
		if one.LiveAdvances != 1 || one.Readings != 1 || one.Runtime != at.MemoryPools(tc.memory)*10/9 {
			t.Errorf("%s: the lines Gitlet's lanes are sized against count %d sets and %d readings, want the "+
				"floors alone", tc.name, one.LiveAdvances, one.Readings)
		}
		if grew := l.Runtime - one.Runtime; grew > l.PastFloors {
			t.Errorf("%s: the readings and sets past the floors grew the runtime's line %d bytes, past the %d "+
				"past the floors", tc.name, grew, l.PastFloors)
		}
		floor, _ := tc.node.BoxFloor()
		var ahead int64
		switch {
		case floor > 0:
			if got := l.Boxes + spent - floor - l.PastFloors; got < -int64(n+r) || got > int64(n+r) {
				t.Errorf("%s: the readings and sets took %d bytes more or less than the box line past its floor",
					tc.name, got)
			}
		case tc.readSlots > 0:
			ahead = tc.lanes
		case l.Serving == 0:
			ahead = cache.ServingMemoryPerCore
		}
		if left := tc.memory - l.Kept(); n+r > 2 && left < ahead {
			t.Errorf("%s: the readings and sets leave %d MiB, short of the %d MiB kept ahead of them", tc.name,
				left>>20, ahead>>20)
		}
		if l.Boxes < floor {
			t.Errorf("%s: the boxes keep %d, past a floor of %d", tc.name, l.Boxes, floor)
		}
	}
	if l := (nodebudget.Node{Work: executor.NodeWork{PersonReads: true}, LiveAdvancesAtMost: 4}).WithSets(8*gib,
		0, 0); l.LiveAdvances != 0 || l.Readings != 0 {
		t.Errorf("a node hosting no boxes keeps %d sets and %d readings, want none", l.LiveAdvances, l.Readings)
	}
}

// THE READINGS PAST THEIR FLOOR ARE ONE FOR EACH RUN THE NODE HOLDS AT ONCE,
// a typical one each: as many runs as its box line holds at the lightest one-turn
// base among its harnesses ("runs"); else, with no box line, its turns ("turns");
// and never more than what is past the floors backs ("memory"). A box line's runs
// are those it holds before the sets past the first take their turns from it, so a
// reading is never short of a run the line admits.
//
// Mutations, each red: count the runs at the heaviest base or not at all on a box
// line; count by the turns on a box line; ignore the turns without one; take a
// reading past what is past the floors.
func TestTheReadingsPastTheirFloorAreOneForEachRunTheNodeHolds(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	step := readingStep()
	turns := seatsNode(4)
	turns.Work.Turns = 4
	memoryBound := seatsNode(1)
	memoryBound.PageCacheSized = false
	for _, tc := range []struct {
		name   string
		node   nodebudget.Node
		memory int64
		want   int
		by     string
	}{
		{"no box line, four turns", turns, 16 * gib, 4, "turns"},
		{"no box line, two and a half steps past the floors", memoryBound,
			memoryBound.Of(0, 0).Kept() + cache.ServingMemoryPerCore + 2*step + step/2, 3, "memory"},
	} {
		if l := tc.node.WithSets(tc.memory, 0, 0); l.Readings != tc.want || l.ReadingsBy != tc.by {
			t.Errorf("%s: %d readings bounded by %q, want %d by %q", tc.name, l.Readings, l.ReadingsBy, tc.want,
				tc.by)
		}
	}
	light := baseOf(t, "claude-code")
	for _, memory := range []int64{8 * gib, 16 * gib, 32 * gib} {
		n := seatsNode(8, "claude-code", "opencode")
		l := n.WithSets(memory, 0, 0)
		before := l.Boxes + int64(l.LiveAdvances-1)*setStep()
		if l.ReadingsBy != "runs" || int64(l.Readings)*light > before || int64(l.Readings+1)*light <= l.Boxes-step {
			t.Errorf("%d GiB: %d readings bounded by %q beside a box line of %d MiB; want one for each run of "+
				"%d MiB the line holds, the lightest harness's", memory/gib, l.Readings, l.ReadingsBy,
				l.Boxes>>20, light>>20)
		}
	}
}

// WHAT IS PAST THE FLOORS GOES TO THE READINGS AND THE SETS IN TURNS, one of
// each, each held to its own count, so neither is held at its floor while the
// other takes what is left: past the floors exactly three of each, a node
// keeps three of each past the floors; held to one set past the first, the
// readings take the rest; held to one reading past the floor, the sets do.
//
// Mutations, each red: spend the readings first; spend the sets first; stop
// both when one is held by its count.
func TestWhatIsPastTheFloorsGoesToTheReadingsAndTheSetsInTurns(t *testing.T) {
	t.Parallel()
	step, set := readingStep(), setStep()
	node := func(most, turns int) nodebudget.Node {
		n := seatsNode(most)
		n.PageCacheSized, n.Work.Turns = false, turns
		return n
	}
	for _, tc := range []struct {
		name           string
		node           nodebudget.Node
		past           int64
		readings, sets int
	}{
		{"three of each past the floors", node(8, 32), 3 * (step + set), 4, 4},
		{"held to one set past the first", node(2, 32), set + 5*step, 6, 2},
		{"held to one reading past the floor", node(8, 2), step + 3*set, 2, 4},
	} {
		memory := tc.node.Of(0, 0).Kept() + cache.ServingMemoryPerCore + tc.past
		l := tc.node.WithSets(memory, 0, 0)
		if l.PastFloors != tc.past || l.Readings != tc.readings || l.LiveAdvances != tc.sets {
			t.Errorf("%s: %d readings and %d sets from %d past the floors, want %d and %d from %d", tc.name,
				l.Readings, l.LiveAdvances, l.PastFloors, tc.readings, tc.sets, tc.past)
		}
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

// A NODE THAT SEALS ITS BOXES KEEPS A SEAL AND ITS RESTORES IN THE RUNTIME'S
// LINE: its floors one seal and one restore, ArchivesFloorLine more than a
// node sealing none; past the floors more restores at once, taking their turn
// with the readings and the sets, each held to its own count, up to
// RestoresAtMost ("cores") or what is past the floors backs ("memory"). A node
// sealing none keeps no restore.
//
// Mutations, each red: count the restores one short; count no seal; count the
// restores past the first in the floors; take a restore past RestoresAtMost
// or out of turn.
func TestANodeThatSealsItsBoxesKeepsASealAndItsRestoresInTheRuntimesLine(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	sealing := func(n nodebudget.Node, most int) nodebudget.Node {
		n.Work.Archives, n.RestoresAtMost, n.RestoresAtMostBy = true, most, "cores"
		return n
	}
	runtimeOf := func(n nodebudget.Node, l nodebudget.Lines, memory int64) int64 {
		at := n.Work
		at.LiveAdvances, at.ReadingBudget, at.Restores = l.LiveAdvances, l.ReadingBudget, l.Restores
		return at.MemoryPools(memory) * 10 / 9
	}
	for _, memory := range []int64{2 * gib, 8 * gib, 64 * gib} {
		plain := seatsNode(8)
		sealed := sealing(plain, 8)
		p, s := plain.Of(memory, 0), sealed.Of(memory, 0)
		if p.Restores != 0 || s.Restores != 1 || s.Runtime != runtimeOf(sealed, s, memory) {
			t.Errorf("%d GiB: floors of %d restores sealing none and %d sealing, in a runtime line of %d; want "+
				"none, and one in the line", memory/gib, p.Restores, s.Restores, s.Runtime)
		}
		if grew := s.Runtime - p.Runtime; grew < nodebudget.ArchivesFloorLine()-1 ||
			grew > nodebudget.ArchivesFloorLine()+1 {
			t.Errorf("%d GiB: sealing grew the floors' runtime line %d, want a seal and a restore, "+
				"ArchivesFloorLine %d", memory/gib, grew, nodebudget.ArchivesFloorLine())
		}
	}
	if want := (executor.SealPoolBytes() + executor.RestorePoolBytes()) * 10 / 9; nodebudget.ArchivesFloorLine() !=
		want {
		t.Errorf("ArchivesFloorLine is %d, want a seal's and a restore's pools over nine tenths, %d",
			nodebudget.ArchivesFloorLine(), want)
	}
	step, set := readingStep(), setStep()
	restore := (executor.RestorePoolBytes()*10 + 8) / 9
	node := func(most int) nodebudget.Node {
		n := sealing(seatsNode(8), most)
		n.PageCacheSized = false
		return n
	}
	// Restores alone past the floors: no set past the first, and no reading
	// past the floor, which one turn's runs never reach.
	alone := func(most int) nodebudget.Node {
		n := node(most)
		n.LiveAdvancesAtMost, n.Work.Turns = 1, 1
		return n
	}
	for _, tc := range []struct {
		name                     string
		node                     nodebudget.Node
		past                     int64
		readings, sets, restores int
		by                       string
	}{
		{"three of each past the floors", node(8), 3 * (step + set + restore), 4, 4, 4, "memory"},
		{"held to two restores past the first", alone(3), 5 * restore, 1, 1, 3, "cores"},
		{"two and a half restores past the floors", alone(8), 2*restore + restore/2, 1, 1, 3, "memory"},
	} {
		memory := tc.node.Of(0, 0).Kept() + cache.ServingMemoryPerCore + tc.past
		l := tc.node.WithSets(memory, 0, 0)
		if l.PastFloors != tc.past || l.Readings != tc.readings || l.LiveAdvances != tc.sets ||
			l.Restores != tc.restores || l.RestoresBy != tc.by {
			t.Errorf("%s: %d readings, %d sets and %d restores (bounded by %q) from %d past the floors, want "+
				"%d, %d and %d (by %q) from %d", tc.name, l.Readings, l.LiveAdvances, l.Restores, l.RestoresBy,
				l.PastFloors, tc.readings, tc.sets, tc.restores, tc.by, tc.past)
		}
		if l.Runtime != runtimeOf(tc.node, l, memory) {
			t.Errorf("%s: the runtime's line %d does not count its %d restores", tc.name, l.Runtime, l.Restores)
		}
	}
	if l := seatsNode(8).WithSets(64*gib, 0, 0); l.Restores != 0 || l.RestoresBy != "" {
		t.Errorf("a node sealing none keeps %d restores (%q), want none", l.Restores, l.RestoresBy)
	}
}

// A DIRECT RUN IS WEIGHED WITH ITS SUPERVISOR, which the node holds for as long
// as the run's job does: its floor is the harness's peak with
// sandbox.JobMemory beside it, and a harness run in a container as well is weighed
// by the cell that holds more. Nothing is added where the cell adds nothing.
//
// Mutation: size the line by the harness's peak alone.
func TestADirectRunIsWeighedWithItsSupervisor(t *testing.T) {
	t.Parallel()
	bare, _ := executor.ResidentPeakOf("claude-code")
	direct := config.HostRun{Harness: "claude-code", Cell: config.PlacementDirect}
	shared := config.HostRun{Harness: "claude-code", Cell: config.PlacementContainer}
	supervised := bare.Base() + sandbox.JobMemory(sandbox.Direct)
	for name, tc := range map[string]struct {
		runs []config.HostRun
		most int64
	}{
		"direct":             {[]config.HostRun{direct}, supervised},
		"a container":        {[]config.HostRun{shared}, bare.Base()},
		"the same in both":   {[]config.HostRun{shared, direct}, supervised},
		"both, direct first": {[]config.HostRun{direct, shared}, supervised},
	} {
		n := seatsNode(4)
		n.Runs = tc.runs
		if floor, by := n.BoxFloor(); floor != tc.most || by != "claude-code" {
			t.Errorf("%s: a run keeps %d by %q, want %d by claude-code", name, floor, by, tc.most)
		}
	}
}

// A CONTAINER HELD TO LESS THAN ITS HARNESS'S ONE TURN IS WEIGHED AT ITS OWN
// LIMIT, as the kernel holds it: the node keeps that much for a run and counts its
// readings by it. A limit past the peak changes nothing.
//
// Mutations, each red: weigh the floor by the peak alone; weigh the lightest run
// by it alone.
func TestAContainersRunIsWeighedWithinItsOwnLimit(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	peak, ok := executor.ResidentPeakOn("claude-code", sandbox.Container)
	if !ok {
		t.Fatal("no runner declares claude-code's peak")
	}
	held := func(limit int64) nodebudget.Node {
		n := seatsNode(8)
		n.Runs = []config.HostRun{{Harness: "claude-code", Cell: config.PlacementContainer, Limit: limit}}
		return n
	}
	low, high := peak.Base()/2, 2*peak.Base()
	for limit, want := range map[int64]int64{0: peak.Base(), low: low, high: peak.Base()} {
		if floor, by := held(limit).BoxFloor(); floor != want || by != "claude-code" {
			t.Errorf("a container held to %d bytes keeps %d by %q, want %d by claude-code", limit, floor, by, want)
		}
	}
	free, small := held(0).WithSets(8*gib, 0, 0), held(low).WithSets(8*gib, 0, 0)
	if free.ReadingsBy != "runs" || small.ReadingsBy != "runs" || small.Readings <= free.Readings {
		t.Errorf("a node keeps %d readings by %q for runs held to half a peak and %d by %q for whole ones, want "+
			"more for the smaller, each by its runs", small.Readings, small.ReadingsBy, free.Readings, free.ReadingsBy)
	}
}

// referenceRow is the cells of the row where crewlet reference memory defines
// term, the term's own first.
func referenceRow(t *testing.T, term string) []string {
	t.Helper()
	for line := range strings.Lines(nodeshape.MemoryReference()) {
		if strings.HasPrefix(line, "| **"+term+"** |") {
			return strings.Split(strings.Trim(line, "| \n"), " | ")
		}
	}
	t.Fatalf("crewlet reference memory defines no %q", term)
	return nil
}

// mib and tenth are n bytes in mebibytes as the pages write them: whole, with
// thousands spaced, and to one place.
func mib(n int64) string {
	whole := fmt.Sprintf("%.0f", float64(n)/(1<<20))
	if len(whole) > 3 {
		whole = whole[:len(whole)-3] + " " + whole[len(whole)-3:]
	}
	return whole + " MiB"
}
func tenth(n int64) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }

// THE REFERENCE STATES THE LINES A NODE KEEPS AND WHAT EACH TERM ADDS TO THEM,
// as the budget sizes them for a node put together by hand: the executor's pools
// with seats and without, the answers, the stores' rebuilds and the engine's
// share, and, of the executor's pools, the transcript reads, one more turn's
// reads, one more reading and one more set of stage buffers.
//
// Mutations, each red: leave the object store's buffers out of the generator's
// node; print another term's figure in any of these rows; print a turn's reads
// without the limit's tenth.
func TestTheReferenceStatesTheLinesANodeKeeps(t *testing.T) {
	t.Parallel()
	const memory = int64(64) << 30
	n := seatsNode(2, "claude-code")
	with := n.Of(memory, 0)
	seatless := nodebudget.Node{Work: executor.NodeWork{PersonReads: true, ObjectBuffers: natsobj.BufferBytes}}
	unread, busier, poolless := n, n, seatless
	unread.Work.PersonReads = false
	busier.Work.Turns++
	poolless.Work.PersonReads = false
	// A node running seats without ingress keeps its seats' own reads: what is
	// left of ingress's once what people add beside seats is taken out.
	reads := seatless.Of(memory, 0).Runtime - poolless.Of(memory, 0).Runtime
	seatReads := reads - (with.Runtime - unread.Of(memory, 0).Runtime)
	claude, _ := executor.ResidentPeakOf("claude-code")
	programs := fmt.Sprintf("one part in %d of the memory, from %s to %s", 6<<30/modulehost.MemoryOf(6<<30),
		mib(modulehost.MemoryOf(0)), mib(modulehost.MemoryOf(memory)))
	for term, want := range map[string]string{
		"Executor's pools":  mib(with.Runtime) + " with seats and " + mib(seatless.Of(memory, 0).Runtime) + " without",
		"Answers in flight": mib(with.Answers),
		"Stores' rebuilds":  mib(with.Rebuild),
		"Engine's share":    mib(with.Serving),
		"Parent process":    mib(engineparent.Memory),
		"Modules' programs": programs,
		"Agents' email": mib(mailserver.Memory()) + ", and one program at one turn for each check that the two models have a slot " +
			"for, " + mib(claude.Base()) + " in Claude Code",
		"Transcript reads":     mib(reads) + " of the line serving ingress, " + mib(seatReads) + " without",
		"Turn's reads":         tenth(busier.Of(memory, 0).Runtime-with.Runtime) + " of the line",
		"Further reading":      mib(readingStep()) + " of the line",
		"Set of stage buffers": mib(setStep()) + " of the line",
	} {
		if got := referenceRow(t, term)[2]; got != want && !strings.HasPrefix(got, want+", ") {
			t.Errorf("crewlet reference memory gives %q a figure of %q, want %q", term, got, want)
		}
	}
	if got := referenceRow(t, "Answers in flight")[1]; !strings.Contains(got, ", "+mib(queue.AnswerBudgetBytes)+",") {
		t.Errorf("crewlet reference memory says %q of the answer budget, want %s", got, mib(queue.AnswerBudgetBytes))
	}
}

// THE REFERENCE STATES THE READINGS A NODE KEEPS, as this build sizes them: the
// floor and its two parts, and the budget of a two-core node with its boxes'
// memory their own and of one running Claude Code's direct runs, each here from a
// node put together by hand. A bound that grows moves every one of them.
//
// Mutations, each red: leave the object store's buffers out of the
// generator's node; print the readings' line for their budget.
func TestTheReferenceStatesTheReadingsANodeKeeps(t *testing.T) {
	t.Parallel()
	page := nodeshape.MemoryReference()
	const gib = int64(1) << 30
	wants := []string{
		"One reading of a run at its bound, " + tenth(executor.ReadingAtBoundBytes()) + ", and one typical, 11.75 MiB | " +
			mib(nodebudget.ReadingsFloorLine()) + " of the line, holding " + tenth(executor.ReadingsFloorBytes()) + " |",
	}
	for _, of := range []struct {
		says      string
		harnesses []string
		memories  []int64
	}{
		{"on Kubernetes", nil, []int64{7, 8, 16}},
		{"`direct`, running Claude Code", []string{"claude-code"}, []int64{8, 16, 32}},
	} {
		n := seatsNode(2, of.harnesses...)
		n.Parent = len(of.harnesses) > 0 // beside the engine on a server, and in no pod
		for _, memory := range of.memories {
			l := n.WithSets(memory*gib, 0, 0)
			wants = append(wants, fmt.Sprintf("| %s | %d GiB | %s | %s | %d | %s |", of.says, memory,
				mib(l.ReadingBudget), mib(executor.ReadingPoolBytes(l.ReadingBudget)*10/9), l.Readings, l.ReadingsBy))
		}
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Errorf("crewlet reference memory does not say %q", want)
		}
	}
	if executor.ReadingTypicalBytes != 47<<20/4 {
		t.Errorf("a typical reading is %d bytes, and this test says 11.75 MiB", executor.ReadingTypicalBytes)
	}
}
