package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A GITLET NODE SHORT OF ITS BACKGROUND'S FLOOR IS REFUSED AT BOOT, naming
// the shortfall in whole mebibytes, one at the least, and the memory that
// holds it: its pushes would in time be refused for a compaction of a
// repository its transfers serve. A hand-set gitlet.max_transfers past the
// most that keep the floor is refused naming that most; one at it boots. A
// node at the floor boots, with seats or without.
//
// Mutations, each red: admit a node a byte or a MiB short; refuse one at the
// floor; admit a hand-set lane one past the most; name another most.
func TestAGitletNodeShortOfItsBackgroundFloorIsRefused(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	floor := cache.MaintenanceFloor()
	lines := nodebudget.Lines{Runtime: 2000 * mib}
	at := func(transfers int) int64 { return lines.Kept() + int64(transfers)*gitproc.TransferMemory + floor }
	node := func(memory int64, transfers int) *gitletMemory {
		return &gitletMemory{memory: nodememory.Memory{Bytes: memory}, transfers: transfers, lines: lines,
			needed: at(transfers)}
	}
	boot := func(transfers int) *config.Bootstrap {
		b := &config.Bootstrap{}
		b.Gitlet.MaxTransfers = transfers
		return b
	}
	for _, seats := range []bool{false, true} {
		if err := maintenanceFits(boot(0), node(at(2), 2), seats); err != nil {
			t.Errorf("a node (seats %v) whose budget is the floor was refused: %v", seats, err)
		}
		for _, short := range []int64{1, mib, 300 * mib} {
			err := maintenanceFits(boot(0), node(at(2)-short, 2), seats)
			want := fmt.Sprintf("%d MiB short", (short+mib-1)/mib)
			needed := fmt.Sprintf("%d MiB in all", (at(2)+mib-1)/mib)
			if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(fmt.Sprint(err), want) ||
				!strings.Contains(fmt.Sprint(err), needed) ||
				strings.Contains(fmt.Sprint(err), "node.max_concurrent") != seats {
				t.Errorf("a node (seats %v) %d bytes short of its background's floor: %v, want %v saying %q "+
					"and %q, and node.max_concurrent only with seats", seats, short, err, ErrMaintenanceFloorShort,
					want, needed)
			}
		}
	}
	memory := at(3)
	if err := maintenanceFits(boot(3), node(memory, 3), false); err != nil {
		t.Errorf("gitlet.max_transfers at the most that keep the floor was refused: %v", err)
	}
	err := maintenanceFits(boot(4), node(memory, 4), false)
	for _, want := range []string{"gitlet.max_transfers is 4, past the 3", "Set gitlet.max_transfers to 3 or fewer",
		fmt.Sprintf("%d MiB short", gitproc.TransferMemory/mib), refusedWhen} {
		if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(fmt.Sprint(err), want) {
			t.Errorf("gitlet.max_transfers one past the most that keep the floor: %v, want %v saying %q", err,
				ErrMaintenanceFloorShort, want)
		}
	}
}

// A HAND-SET gitlet.max_processes PAST THE MOST WHOSE LANES KEEP THE FLOOR IS
// REFUSED NAMING THAT MOST (gitproc.Pool.ProcessesHeld), before the transfers
// it sets too; where not even one slot keeps it, the memory is what is short.
// A short seats node names its boxes' line among the engine's. Every refusal says
// when it is made.
//
// Mutations, each red: name max_transfers before max_processes; name a
// process count where none holds; leave the boxes' line or a lever unsaid;
// drop when it is refused.
func TestAGitletNodePastTheProcessesItsMemoryHoldsIsRefusedNamingThem(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	lines := nodebudget.Lines{Runtime: 2000 * mib}
	short := lines.Kept() + 2*gitproc.TransferMemory + cache.MaintenanceFloor() - mib
	node := func(held int, l nodebudget.Lines) *gitletMemory {
		return &gitletMemory{memory: nodememory.Memory{Bytes: short}, transfers: 2, lines: l, held: held}
	}
	b := &config.Bootstrap{}
	b.Gitlet.MaxProcesses, b.Gitlet.MaxTransfers = 8, 2
	err := maintenanceFits(b, node(5, lines), false)
	for _, want := range []string{"gitlet.max_processes is 8, past the 5", "Set gitlet.max_processes to 5,",
		"1 MiB short", refusedWhen} {
		if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(fmt.Sprint(err), want) {
			t.Errorf("gitlet.max_processes past the five that keep the floor: %v, want %v saying %q", err,
				ErrMaintenanceFloorShort, want)
		}
	}
	b.Gitlet.MaxTransfers = 0
	boxed := lines
	boxed.Boxes = 600 * mib
	boxed.Runtime -= boxed.Boxes
	err = maintenanceFits(b, node(0, boxed), true)
	for _, want := range []string{"(600 MiB of them for its boxes' runs)", "lower node.max_concurrent",
		refusedWhen} {
		if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(fmt.Sprint(err), want) ||
			strings.Contains(fmt.Sprint(err), "gitlet.max_processes is") {
			t.Errorf("a seats node no process count holds: %v, want the memory short, saying %q", err, want)
		}
	}
}

// boxShape is a node hosting harnesses' boxes on its own host, its turns the
// default's, its objects on nats, its page cache at its floor as a test binary keeps
// it.
func boxShape(harnesses ...string) nodebudget.Node {
	return nodebudget.Node{Work: executor.NodeWork{Boxes: true, Turns: node.TurnsAtOnce(0), PeerReads: 64,
		PersonReads: true, ObjectBuffers: natsobj.BufferBytes}, Conns: 32, Runs: directRuns(harnesses...),
		LiveAdvancesAtMost: 2, LiveAdvancesAtMostBy: "cores"}
}

// directRuns is a run of each of harnesses in a direct box.
func directRuns(harnesses ...string) []config.HostRun {
	var runs []config.HostRun
	for _, name := range harnesses {
		runs = append(runs, config.HostRun{Harness: name, Cell: config.PlacementDirect})
	}
	return runs
}

// A NODE ONE BYTE SHORT OF ITS FLOORS IS REFUSED, NAMING WHAT TO CHANGE; ONE
// AT THEM BOOTS. The floors come from the constants: the engine's lines with
// the readings' floor among them, and the box line's floor (none where its boxes
// are on Kubernetes). The refusal names the memory and where it was read, the
// readings' floor, the shortfall, and each lever with the most that fits:
// node.max_concurrent, gitlet.max_processes where Gitlet serves; never node.boxes,
// which gives no memory back. A node hosting no boxes is not refused.
//
// Mutations, each red: refuse a node at its floors; let one a byte short
// through; drop the typical reading from the readings' floor; name a turn count
// that does not fit, or less than the most that does; name a lever the node lacks,
// or leave one out.
func TestANodeOneByteShortOfItsFloorsIsRefusedNamingWhatToChange(t *testing.T) {
	t.Parallel()
	const from = "/sys/fs/cgroup/memory.max"
	readings := executor.ReadingPoolBytes(executor.ReadingAtBoundBytes()+executor.ReadingTypicalBytes) * 10 / 9
	for _, tc := range []struct {
		name   string
		node   nodebudget.Node
		slots  int
		err    error
		want   []string
		absent []string
	}{
		{"a box line", boxShape("claude-code", "opencode"), 0, ErrBoxMemoryShort,
			[]string{"one run of opencode"}, []string{"node.boxes", "gitlet.max_processes"}},
		{"a box line beside Gitlet", boxShape("opencode"), 2, ErrBoxMemoryShort,
			[]string{"one run of opencode", "gitlet.max_processes"}, []string{"node.boxes"}},
		{"no box line", boxShape(), 0, ErrRunsFloorShort, nil,
			[]string{"node.boxes", "gitlet.max_processes", "one run of"}},
	} {
		boot := &config.Bootstrap{}
		at := tc.node.Of(0, tc.slots)
		floor, _ := tc.node.BoxFloor()
		memory := at.Kept() - at.Boxes + floor
		if l := tc.node.Of(memory, tc.slots); l.Kept() != memory {
			t.Fatalf("%s: the premise: the lines at the floors keep %d at %d bytes", tc.name, l.Kept(), memory)
		}
		fits := func(memory int64) error {
			lines := tc.node.WithSets(memory, tc.slots, 0)
			return floorsOf(tc.node, boot, nodememory.Memory{Bytes: memory, From: from}, lines).fit(boot)
		}
		if err := fits(memory); err != nil {
			t.Errorf("%s: a node at its floors, %d bytes, is refused: %v", tc.name, memory, err)
		}
		err := fits(memory - 1)
		if !errors.Is(err, tc.err) {
			t.Fatalf("%s: a node a byte short of its floors answered %v, want %v", tc.name, err, tc.err)
		}
		for _, w := range append(tc.want, "1 MiB short", "read from "+from,
			fmt.Sprintf("%d MiB of them the readings' floor", readings>>20)) {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: the refusal %q does not say %q", tc.name, err, w)
			}
		}
		for _, a := range tc.absent {
			if strings.Contains(err.Error(), a) {
				t.Errorf("%s: the refusal %q names %q, a lever this node does not have", tc.name, err, a)
			}
		}
		const says = "set node.max_concurrent to "
		i := strings.Index(err.Error(), says)
		var turns int
		if i < 0 {
			t.Fatalf("%s: the refusal %q names no turn count that fits", tc.name, err)
		}
		if _, scan := fmt.Sscanf(err.Error()[i+len(says):], "%d", &turns); scan != nil {
			t.Fatalf("%s: the refusal %q names no turn count: %v", tc.name, err, scan)
		}
		held := func(turns int) bool {
			n := tc.node
			n.Work.Turns = turns
			l := n.Of(memory-1, tc.slots)
			return l.Kept()-l.Boxes+floor <= memory-1
		}
		if !held(turns) || held(turns+1) && turns+1 < node.TurnsAtOnce(0) {
			t.Errorf("%s: the refusal names %d turns, want the most below the node's own that fit", tc.name, turns)
		}
	}
	if err := (floors{memory: nodememory.Memory{Bytes: 1 << 20}, engine: 2 << 30}).fit(&config.Bootstrap{}); err != nil {
		t.Errorf("a node hosting no boxes is refused: %v", err)
	}
}

// A NODE THAT GIVES ITS BOXES LESS THAN ONE RUN TAKES IS REFUSED, as it boots and at
// a later revision whose harness needs more, naming the harness and the least that
// starts one: no run of it would ever fit. One run's worth, or no limit, is
// accepted, and so is any limit where no box runs on the machine. A node short of
// memory itself is told that first, since no limit gives any back.
//
// Mutations, each red: judge the limit at the boot alone; at a revision alone; name
// the limit before the memory; judge it on a node with no box of its own.
func TestALimitBelowOneRunIsRefusedNamingWhatOneTakes(t *testing.T) {
	t.Parallel()
	const memory = int64(64) << 30
	limited := func(mib int64) *config.Bootstrap {
		b := &config.Bootstrap{}
		b.Node.Boxes.MaxMemoryMiB = int(mib)
		return b
	}
	boots := func(n nodebudget.Node, memory, limit int64) error {
		return floorsOf(n, limited(limit), nodememory.Memory{Bytes: memory}, n.WithSets(memory, 0, 0)).fit(limited(limit))
	}
	revises := func(limit int64) error {
		boot := testBootstrap(t)
		boot.Node.Boxes.MaxMemoryMiB = int(limit)
		e := &Engine{boot: &boot, profile: boot.Profile("node-a"), cores: 4}
		e.boxMemory.Store(&boxMemory{memory: memory, engine: 1 << 30, room: sandbox.BoxRoom{Memory: limit << 20}})
		return e.boxesWanted(t.Context(), parseCompany(t, boxCompanyDoc("direct", "")))
	}
	n := boxShape(executor.ClaudeCodeName)
	floor, _ := n.BoxFloor()
	least := mibUp(floor)
	for limit, refused := range map[int64]bool{0: false, least: false, least - 1: true} {
		for when, err := range map[string]error{"as it boots": boots(n, memory, limit), "at a revision": revises(limit)} {
			if errors.Is(err, ErrBoxLimitShort) != refused || (err != nil) != refused {
				t.Errorf("%s with node.boxes.max_memory_mib %d, one run taking %d: %v, want refused %v", when, limit,
					least, err, refused)
			}
			if refused && err != nil && (!strings.Contains(err.Error(), "one run of claude-code") ||
				!strings.Contains(err.Error(), fmt.Sprintf("set it to %d or more", least))) {
				t.Errorf("%s: the refusal %q names no harness, or no least that starts a run of it", when, err)
			}
		}
	}
	if err := boots(boxShape(), memory, 1); err != nil {
		t.Errorf("a node with no box on its machine is refused for the limit: %v", err)
	}
	if err := boots(n, 1<<20, 1); !errors.Is(err, ErrBoxMemoryShort) {
		t.Errorf("a node short of memory with a limit below one run answered %v, want its memory named", err)
	}
}

// THE ROOM FOR A NODE'S BOXES IS WHAT THE MACHINE LEAVES, NO MORE THAN node.boxes
// GIVES: each of the two on its own, a fraction of a core counted, and a limit past
// what the machine has changing nothing. A machine that gives no whole thousandth
// of a core still admits one run.
//
// Mutations, each red: take the limit as the room; ignore either; cap one by the
// other's.
func TestTheRoomForBoxesIsWhatTheMachineLeavesWithinItsLimits(t *testing.T) {
	t.Parallel()
	const gib = int64(1) << 30
	for name, tc := range map[string]struct {
		cores float64
		most  config.NodeBoxes
		want  sandbox.BoxRoom
	}{
		"no limit":           {8, config.NodeBoxes{}, sandbox.BoxRoom{Memory: 20 * gib, CPU: 8000}},
		"a limit on cores":   {8, config.NodeBoxes{MaxCores: 2.5}, sandbox.BoxRoom{Memory: 20 * gib, CPU: 2500}},
		"a limit on memory":  {8, config.NodeBoxes{MaxMemoryMiB: 4096}, sandbox.BoxRoom{Memory: 4 * gib, CPU: 8000}},
		"limits past both":   {8, config.NodeBoxes{MaxCores: 64, MaxMemoryMiB: 1 << 20}, sandbox.BoxRoom{Memory: 20 * gib, CPU: 8000}},
		"half a core":        {0.5, config.NodeBoxes{}, sandbox.BoxRoom{Memory: 20 * gib, CPU: 500}},
		"next to no cores":   {0.0001, config.NodeBoxes{}, sandbox.BoxRoom{Memory: 20 * gib, CPU: 1}},
		"a sliver of a core": {8, config.NodeBoxes{MaxCores: 0.0001}, sandbox.BoxRoom{Memory: 20 * gib, CPU: 1}},
	} {
		if got := roomFor(20*gib, tc.cores, tc.most); got != tc.want {
			t.Errorf("%s: the room is %+v, want %+v", name, got, tc.want)
		}
	}
}

// A NODE SHORT OF A SECOND SET OF STAGE BUFFERS PAST ITS FLOORS BOOTS WITH ONE
// AND SAYS ITS MEMORY BOUNDED IT; ONE SHORT OF EVEN THE FIRST IS REFUSED,
// NAMING THE SHORTFALL. The first set is a floor beside the box floor and the
// readings' floor; the rest come from what the memory leaves past them
// (nodebudget's package doc). The node is the smallest of two cores serving no
// Gitlet that holds its floors, its boxes OpenCode's.
//
// Mutations, each red: count a set per core whatever the memory; keep no
// first set; take the sets past the first before the box floor.
func TestALiveReadingsSetPastTheFloorsIsKeptOnlyWhereTheMemoryBacksIt(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	n := boxShape("claude-code", "opencode")
	n.PageCacheSized = true
	lo, memory := int64(0), int64(256)<<30
	for memory-lo > mib {
		if mid := (lo + memory) / 2 / mib * mib; n.Of(mid, 0).Kept() <= mid {
			memory = mid
		} else {
			lo = mid
		}
	}
	floor, _ := n.BoxFloor()
	boot := &config.Bootstrap{}
	l := n.WithSets(memory, 0, 0)
	if err := floorsOf(n, boot, nodememory.Memory{Bytes: memory}, l).fit(boot); err != nil {
		t.Fatalf("the %d MiB node is refused: %v", memory>>20, err)
	}
	said, attrs := liveAdvancesSaid(nodememory.Memory{Bytes: memory}, &l, 2, "cores")
	kv := map[string]any{}
	for i := 0; i+1 < len(attrs); i += 2 {
		kv[attrs[i].(string)] = attrs[i+1]
	}
	if more, _ := kv["more_memory_for_one_more"].(int64); said != 1 || kv["bounded_by"] != "memory" || more <= 0 {
		t.Errorf("the %d MiB node keeps %d sets and says %v, want one, bounded by memory, naming what more "+
			"memory a second needs", memory>>20, said, kv)
	}
	set := executor.LiveAdvancePoolBytes() * 10 / 9
	short := l.Kept() - l.Boxes + floor - set/2
	sl := n.Of(short, 0)
	engine := sl.Kept() - sl.Boxes
	if engine-set+floor > short {
		t.Fatalf("the premise: %d bytes hold the floors but the first set (%d past them)", short,
			engine-set+floor-short)
	}
	want := fmt.Sprintf("%d MiB short", mibUp(engine+floor-short))
	err := floorsOf(n, boot, nodememory.Memory{Bytes: short}, n.WithSets(short, 0, 0)).fit(boot)
	if !errors.Is(err, ErrBoxMemoryShort) || !strings.Contains(err.Error(), want) {
		t.Errorf("a node holding its floors but not the first set answered %v, want ErrBoxMemoryShort saying %q",
			err, want)
	}
}

// A REFUSAL NAMES THE MEMORY THAT BOUND THE NODE (nodememory.Memory.From): its
// container's or EngineClass's limit where that is the least, else the
// machine's own memory, for a node short of its floors and a Gitlet node
// short of its background's floor alike.
//
// Mutation: name the container's limit whatever bound the node, and it goes
// red.
func TestARefusalNamesTheMemoryThatBoundTheNode(t *testing.T) {
	t.Parallel()
	const limit = "/sys/fs/cgroup/memory.max"
	container := "its container's or EngineClass's memory limit, read from " + limit
	machine := "the machine's own memory, read from " + nodememory.FromMemTotal + "; no container limit is less"
	n := boxShape("opencode")
	at := n.Of(0, 0)
	floor, _ := n.BoxFloor()
	short := at.Kept() - at.Boxes + floor - 1
	boot := &config.Bootstrap{}
	lines := nodebudget.Lines{Runtime: 2000 << 20}
	for _, tc := range []struct{ from, want, not string }{
		{limit, container, "the machine's own memory"},
		{nodememory.FromMemTotal, machine, "memory limit, read from"},
	} {
		m := nodememory.Memory{Bytes: short, From: tc.from}
		gitShort := &gitletMemory{memory: nodememory.Memory{Bytes: lines.Kept(), From: tc.from}, transfers: 1,
			lines: lines, needed: lines.Kept() + gitproc.TransferMemory + cache.MaintenanceFloor()}
		for name, err := range map[string]error{
			"short of its floors":     floorsOf(n, boot, m, n.WithSets(short, 0, 0)).fit(boot),
			"short of Gitlet's floor": maintenanceFits(boot, gitShort, true),
		} {
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.not) {
				t.Errorf("a node %s, its memory from %s: %v, want it to say %q", name, tc.from, err, tc.want)
			}
		}
	}
}

// A NODE RESTORES AT ONCE WHAT ITS LINES COUNT: the coordinator's restores
// are the lines' figure (nodebudget.Lines.Restores), one before they are
// sized or where its memory was not read, fixed once a process; a node
// sealing none (its objects on the broker) sizes none.
//
// Mutation: hand the coordinator RestoresAtMost, resize it at a later apply,
// or size it on a node sealing none, and this goes red.
func TestANodeRestoresAtOnceWhatItsLinesCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		objects config.ObjectBackend
		lines   *nodebudget.Lines
		want    int
	}{
		{"its lines' figure", config.ObjectBackendS3, &nodebudget.Lines{Restores: 3, RestoresBy: "memory"}, 3},
		{"its memory unread", config.ObjectBackendS3, nil, 1},
		{"sealing none", "", &nodebudget.Lines{Restores: 3}, 1},
	} {
		boot := testBootstrap(t)
		boot.Node.Roles, boot.Store.Objects.Backend = []string{"seats"}, tc.objects
		e := &Engine{profile: boot.Profile("node-a"), cores: 8}
		if got := e.restoresAtOnce(); got != 1 {
			t.Errorf("%s: %d restores at once before the lines are sized, want one", tc.name, got)
		}
		e.keepRestores(&boot, tc.lines)
		e.keepRestores(&boot, &nodebudget.Lines{Restores: 5, RestoresBy: "memory"})
		if got := e.restoresAtOnce(); got != tc.want {
			t.Errorf("%s: %d restores at once, want %d", tc.name, got, tc.want)
		}
		if got := e.boxRestores.Load(); tc.objects == "" && got != 0 {
			t.Errorf("%s: a node sealing none sized %d restores", tc.name, got)
		}
	}
}
