package engine

import (
	"errors"
	"fmt"
	"math"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/store"
)

// limitsSet records each memory limit an engine sets, in place of the runtime.
type limitsSet struct {
	mu     sync.Mutex
	limits []int64
}

func (l *limitsSet) set(n int64) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limits = append(l.limits, n)
	return math.MaxInt64
}

func (l *limitsSet) seen() []int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.limits)
}

func (l *limitsSet) option(o *Options) { o.setMemoryLimit = l.set }

// runtimeOverhead is what this test binary's runtime holds outside its heap's
// objects and spans (its metadata, its stacks and the rest): what a limit must
// leave past the pools for the runtime itself. Never total less live, which in
// a binary running many engines at once counts their garbage too.
func runtimeOverhead() int64 {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/free:bytes"}, {Name: "/memory/classes/heap/released:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"}}
	metrics.Read(s)
	n := int64(s[0].Value.Uint64())
	for _, heap := range s[1:] {
		n -= int64(heap.Value.Uint64())
	}
	return n
}

// A GITLET NODE'S RESERVE AND ITS GO MEMORY LIMIT KEEP THE SAME LINES, at every
// shape the reference page's table sizes that holds what it keeps, each booted
// at its default transfers (defaultTransfers): Gitlet keeps the runtime's share,
// the page cache and the read lane from its background work, its serving share
// giving way for the budget's floor; the limit takes out the page cache, the
// read lane, git's transfers, that budget, a seats node's rebuilds and the
// engine's parent process, so it holds the executor's pools with the heap's room
// and the runtime's overhead.
//
// Mutations, each red: drop a line from what Gitlet keeps or the limit takes out;
// size the limit by the whole memory; boot a shape at the fixture's transfers.
func TestAGitletNodesReserveAndLimitKeepTheSameLines(t *testing.T) {
	t.Parallel()
	every, withoutSeats := []string(nil), []string{"data", "gitlet", "ingress", "workers"}
	for _, shape := range []struct {
		roles  []string
		cores  int
		memory int64
	}{
		{withoutSeats, 1, 2 << 30}, {every, 2, 8 << 30}, {every, 4, 12 << 30}, {withoutSeats, 8, 16 << 30},
	} {
		lane := defaultTransfers(t, shape.roles, shape.cores, shape.memory)
		t.Run(fmt.Sprintf("%d cores %d bytes roles %v", shape.cores, shape.memory, shape.roles), func(t *testing.T) {
			t.Parallel()
			var l limitsSet
			e := bootSizedCodeNode(t, shape.roles, shape.memory, l.option, func(o *Options) {
				o.Bootstrap.Gitlet.MaxProcesses, o.Bootstrap.Gitlet.MaxTransfers = shape.cores, lane
				o.HasParent = true // as the page's nodes run
			})
			n := e.native.Load()
			if n == nil || n.gitCache == nil {
				t.Fatalf("the premise: the node built no git cache")
			}
			boot := testBootstrap(t)
			boot.Node.Roles = shape.roles
			transfers := int64(lane) * gitproc.TransferMemory
			lines := e.budgetNode(&boot).WithSets(shape.memory, shape.cores, transfers+cache.MaintenanceFloor())
			kept := lines.Kept()
			left := max(0, shape.memory-kept)
			serving := min(int64(shape.cores)*cache.ServingMemoryPerCore,
				left/(gitproc.CoreMemory>>20)*(cache.ServingMemoryPerCore>>20),
				max(0, shape.memory-kept-transfers-cache.MaintenanceFloor()))
			budget := n.gitCache.BackgroundBudget()
			if want := max(0, shape.memory-kept-transfers-serving); budget != want {
				t.Errorf("the background budget is %d, want %d: the memory less every line (%+v), the transfers "+
					"and the serving share, given way for the floor", budget, want, lines)
			}
			limit := (shape.memory - transfers - budget - lines.PageCache - lines.ReadLane - lines.Rebuild -
				lines.Parent) / 10 * 9
			if got := l.seen(); !slices.Equal(got, []int64{limit}) || (shape.roles == nil) != (lines.Rebuild > 0) ||
				lines.Parent == 0 {
				t.Errorf("the node set limits %v, want [%d]: nine tenths of the memory less the transfers, the "+
					"budget, the page cache, the read lane, its stores' rebuilds (%d) and its engine's parent (%d)",
					got, limit, lines.Rebuild, lines.Parent)
			}
			pools := nodeshape.Work(boot.Profile("node-a"), &boot, []config.StoreObjects{boot.Store.Objects}).MemoryPools(shape.memory)
			if overhead := runtimeOverhead(); limit < pools+overhead {
				t.Errorf("the limit %d is short of the pools %d with the runtime's overhead %d", limit, pools,
					overhead)
			}
		})
	}
}

// defaultTransfers is the transfers a Gitlet node of roles runs at its default
// lanes on cores and memory bytes, as the reference page prints them.
func defaultTransfers(t *testing.T, roles []string, cores int, memory int64) int {
	t.Helper()
	boot := testBootstrap(t)
	boot.Node.Roles = roles
	d, err := nodeshape.Divide(nodeshape.Node(boot.Profile("node-a"), &boot, []config.StoreObjects{boot.Store.Objects}, cores),
		config.Gitlet{}, memory, cores)
	if err != nil {
		t.Fatalf("the premise: %d cores, %d bytes, roles %v size no lanes: %v", cores, memory, roles, err)
	}
	if d.Short() > 0 {
		t.Fatalf("the premise: %d cores, %d bytes, roles %v are refused at boot, %d bytes short", cores, memory,
			roles, d.Short())
	}
	return int(d.Lanes.Transfers)
}

// A GITLET NODE'S DEFAULT LANES ARE SIZED BEFORE ITS SETS OF STAGE BUFFERS
// PAST THE FIRST (nodebudget's package doc, "Gitlet's lanes come first"): a
// node running seats half a set past four transfers' shares runs those four
// on its two cores and keeps sets past the first, the cache keeping them
// beside Gitlet; one half a set past one transfer and the floor keeps one set
// and its background at the floor. Read through the limit each sets, which
// takes out its transfers, its budget and its lines held outside.
//
// Mutations, each red: count the sets in Gitlet's reserve (a transfer is
// lost); size them before the lanes or the floor; keep them from the cache.
func TestAGitletNodesDefaultLanesAreSizedBeforeItsSets(t *testing.T) {
	t.Parallel()
	const cores = 2
	unset := func(o *Options) {
		o.gitCores, o.Bootstrap.Gitlet.MaxProcesses, o.Bootstrap.Gitlet.MaxTransfers = cores, 0, 0
	}
	ctx := SizedByTheMachine(t.Context(), "this case is about the lanes a Gitlet node derives from its memory")
	boot := func(memory int64, with ...func(*Options)) *Engine {
		e, err := newSizedCodeNodeIn(ctx, t, nil, memory, append([]func(*Options){unset}, with...)...)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return e
	}
	bootstrap := testBootstrap(t)
	node := boot(16 << 30).budgetNode(&bootstrap)
	one := node.Of(0, cores)
	if one.Boxes != 0 || node.PageCacheSized || node.LiveAdvancesAtMost < 2 {
		t.Fatalf("the premise: a seats node keeping no box line, its page cache unsized, with room for two "+
			"sets: %+v at most %d", one, node.LiveAdvancesAtMost)
	}
	half, floor := executor.LiveAdvancePoolBytes()*10/9/2, cache.MaintenanceFloor()
	for _, tc := range []struct {
		name      string
		memory    int64
		transfers int
		sets      bool
	}{
		{"half a set past four transfers' shares", one.Kept() + 4*gitproc.TransferShare + half, 4, true},
		{"half a set past one transfer and the floor", one.Kept() + gitproc.TransferMemory + floor + half, 1,
			false},
	} {
		var l limitsSet
		e := boot(tc.memory, l.option)
		transfers := int64(tc.transfers) * gitproc.TransferMemory
		lines := node.WithSets(tc.memory, cores, transfers+floor)
		left := tc.memory - lines.Kept()
		serving := min(cores*cache.ServingMemoryPerCore,
			left/(gitproc.CoreMemory>>20)*(cache.ServingMemoryPerCore>>20), max(0, left-transfers-floor))
		budget := left - transfers - serving
		limit := nodebudget.Limit(tc.memory, transfers+budget+lines.Outside())
		kept := 0
		if s := e.stageSets.Load(); s != nil {
			kept = s.n
		}
		if got := e.native.Load().gitCache.BackgroundBudget(); got != budget || got < floor ||
			!slices.Equal(l.seen(), []int64{limit}) || kept != lines.LiveAdvances || (kept > 1) != tc.sets {
			t.Errorf("%s: a budget of %d, limits %v and %d sets; want %d transfers on %d cores, a budget of "+
				"%d, no less than the floor, a limit of %d, and the %d sets past them (more than one: %v)",
				tc.name, got, l.seen(), kept, tc.transfers, cores, budget, limit, lines.LiveAdvances, tc.sets)
		}
	}
}

// A GITLET NODE'S DEFAULT LANES MAKE ROOM FOR THE READINGS' FLOOR: the cap
// search sizes them against the lines at the floors (nodebudget.Node.Of), the
// readings' floor among them, so a seats node of two cores whose second read
// slot leaves its one transfer and background floor no room beside that
// floor, though room without it, runs one slot and boots. Its lanes set by
// hand to two processes, it is refused naming gitlet.max_processes, the one
// its memory holds and the shortfall.
//
// Mutation: size the lanes against the lines without the readings' floor, and
// the unset node keeps two slots and is refused.
func TestAGitletNodesDefaultLanesMakeRoomForTheReadingsFloor(t *testing.T) {
	t.Parallel()
	const cores = 2
	unset := func(o *Options) {
		o.gitCores, o.Bootstrap.Gitlet.MaxProcesses, o.Bootstrap.Gitlet.MaxTransfers = cores, 0, 0
	}
	ctx := SizedByTheMachine(t.Context(), "this case is about the lanes a Gitlet node derives from its memory")
	e, err := newSizedCodeNodeIn(ctx, t, nil, 16<<30, unset)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	bootstrap := testBootstrap(t)
	node := e.budgetNode(&bootstrap)
	two, floor, transfers := node.Of(0, cores), cache.MaintenanceFloor(), gitproc.TransferMemory
	if two.Boxes != 0 || node.PageCacheSized || two.ReadingBudget == 0 ||
		two.Kept()-node.Of(0, 1).Kept() <= nodebudget.ReadingsFloorLine()/2 {
		t.Fatalf("the premise: a seats node keeping no box line, its page cache unsized, its readings' floor "+
			"kept, a read slot past half that floor: %+v", two)
	}
	memory := two.Kept() + transfers + floor - nodebudget.ReadingsFloorLine()/2
	var l limitsSet
	e, err = newSizedCodeNodeIn(ctx, t, nil, memory, unset, l.option)
	if err != nil {
		t.Fatalf("a node short of a second read slot beside the readings' floor is refused: %v", err)
	}
	lines := node.WithSets(memory, 1, transfers+floor)
	left := memory - lines.Kept()
	serving := min(cache.ServingMemoryPerCore, left/(gitproc.CoreMemory>>20)*(cache.ServingMemoryPerCore>>20),
		max(0, left-transfers-floor))
	budget := left - transfers - serving
	limit := nodebudget.Limit(memory, transfers+budget+lines.Outside())
	if got := e.native.Load().gitCache.BackgroundBudget(); got != budget || got < floor ||
		!slices.Equal(l.seen(), []int64{limit}) {
		t.Errorf("a budget of %d and limits %v; want one read slot and one transfer, a budget of %d, no less "+
			"than the floor, and a limit of %d", got, l.seen(), budget, limit)
	}
	byHand := func(o *Options) { o.Bootstrap.Gitlet.MaxProcesses = cores }
	_, err = newSizedCodeNodeIn(ctx, t, nil, memory, unset, byHand)
	for _, want := range []string{"gitlet.max_processes is 2, past the 1", "Set gitlet.max_processes to 1",
		fmt.Sprintf("%d MiB short", mibUp(two.Kept()+transfers+floor-memory))} {
		if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(fmt.Sprint(err), want) {
			t.Errorf("two processes set by hand: %v, want %v saying %q", err, ErrMaintenanceFloorShort, want)
		}
	}
}

// A GITLET NODE SHORT OF ITS BACKGROUND'S FLOOR IS REFUSED AS IT BOOTS, never
// booted to log code_cache_memory_short: 2 GiB running seats beside Gitlet keeps
// more than its memory for its lines and its one transfer, naming the readings'
// floor among its lines, and 8 GiB holds them with the floor beside them
// ([maintenanceFits]).
//
// Mutation: drop the check from limitMemory, and the 2 GiB node boots.
func TestAGitletNodeShortOfItsFloorIsRefusedAsItBoots(t *testing.T) {
	t.Parallel()
	one := func(o *Options) { o.Bootstrap.Gitlet.MaxProcesses, o.Bootstrap.Gitlet.MaxTransfers = 1, 1 }
	_, err := newSizedCodeNode(t, nil, 2<<30, one)
	readings := fmt.Sprintf("%d MiB the readings' floor", nodebudget.ReadingsFloorLine()>>20)
	if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(err.Error(), "MiB short") ||
		!strings.Contains(err.Error(), readings) {
		t.Fatalf("2 GiB running seats beside Gitlet booted as %v, want ErrMaintenanceFloorShort naming its "+
			"shortfall and %q among its lines", err, readings)
	}
	bootSizedCodeNode(t, nil, 8<<30, func(o *Options) {
		o.Bootstrap.Gitlet.MaxProcesses, o.Bootstrap.Gitlet.MaxTransfers = 2, 2
	})
}

// AN UNSET gitlet.max_processes BOOTS AT THE READ SLOTS THE MEMORY HOLDS: a
// node of 64 cores on 8 GiB, whose one slot a core would take all of it for
// the read lane alone, runs the most whose lanes keep its background work's
// floor (gitproc's default). Set by hand to 64 it is refused naming that most;
// set to it, it boots with the lanes and the limit the unset count sized; one
// past it is refused naming it again.
//
// Mutation: size an unset count by the cores alone, and the 64-core node is
// refused.
func TestAnUnsetProcessCountBootsAtWhatTheMemoryHolds(t *testing.T) {
	t.Parallel()
	const memory = 8 << 30
	withoutSeats := []string{"data", "gitlet", "ingress", "workers"}
	processes := func(set int) func(*Options) {
		return func(o *Options) { o.gitCores, o.Bootstrap.Gitlet.MaxProcesses = 64, set }
	}
	var unset limitsSet
	bootSizedCodeNode(t, withoutSeats, memory, unset.option, processes(0))
	_, err := newSizedCodeNode(t, withoutSeats, memory, processes(64))
	const says = "gitlet.max_processes is 64, past the "
	i := strings.Index(fmt.Sprint(err), says)
	if !errors.Is(err, ErrMaintenanceFloorShort) || i < 0 {
		t.Fatalf("64 processes set by hand on 8 GiB booted as %v, want %v saying %q", err,
			ErrMaintenanceFloorShort, says)
	}
	var held int
	if _, scan := fmt.Sscanf(fmt.Sprint(err)[i+len(says):], "%d", &held); scan != nil || held < 1 || held >= 64 {
		t.Fatalf("the refusal names %d processes (%v), want the most below 64 that 8 GiB holds: %v", held, scan, err)
	}
	var at limitsSet
	bootSizedCodeNode(t, withoutSeats, memory, at.option, processes(held))
	if len(unset.seen()) != 1 || !slices.Equal(unset.seen(), at.seen()) {
		t.Errorf("the unset count set limits %v, and %d set by hand %v: want the lanes the most held sizes",
			unset.seen(), held, at.seen())
	}
	_, err = newSizedCodeNode(t, withoutSeats, memory, processes(held+1))
	want := fmt.Sprintf("gitlet.max_processes is %d, past the %d", held+1, held)
	if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(fmt.Sprint(err), want) {
		t.Errorf("one process past the most booted as %v, want %v saying %q", err, ErrMaintenanceFloorShort, want)
	}
}

// A NODE WITHOUT GITLET LIMITS ITS HEAP TO NINE TENTHS OF ITS MEMORY LESS ITS
// PAGE CACHE AND ITS STORES' REBUILDS, since no git process shares it; a rebuild
// is a process of its own.
//
// Mutations, each red: set no limit where no Gitlet runs; leave the page
// cache or the rebuilds' line in; size it by the machine running the case, whose
// memory [Engine.holdCompanyWork] doesn't go by.
func TestANodeWithoutGitletLimitsItsHeapByItsMemory(t *testing.T) {
	t.Parallel()
	const memory = int64(brokertest.GitletMemory)
	var l limitsSet
	roles := []string{"data", "ingress", "seats", "workers"}
	bootSizedCodeNode(t, roles, memory, l.option)
	boot := testBootstrap(t)
	boot.Node.Roles = roles
	cached := store.PageCacheShare(0, storeOptions(&boot, 0).NodeConnections(nodeshape.HeldLogs(&boot)))
	rebuilds := executorkeep.StoreRoomMemoryBytes
	if got, want := l.seen(), []int64{(memory - cached - rebuilds) / 10 * 9}; !slices.Equal(got, want) {
		t.Errorf("a node without the gitlet role set limits %v, want %v (nine tenths of %d less its %d of "+
			"page cache and its %d of rebuilds)", got, want, memory, cached, rebuilds)
	}
}

// AN EXPLICIT GOMEMLIMIT WINS, "off" included: the engine sets none.
// brokertest.GitletMemory: the fixture's declared shape holds its pinned lanes.
//
// Mutation: set the limit whatever GOMEMLIMIT says.
func TestAnExplicitGOMEMLIMITWins(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "off")
	var l limitsSet
	bootSizedCodeNode(t, nil, brokertest.GitletMemory, l.option)
	if got := l.seen(); len(got) != 0 {
		t.Errorf("with GOMEMLIMIT=off the engine set limits %v, want none", got)
	}
}
