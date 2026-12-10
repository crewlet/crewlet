package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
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
// A short seats node names its boxes' line among the engine's, and
// node.max_box_runs where it is set. Every refusal says when it is made.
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
	b.Gitlet.MaxTransfers, b.Node.MaxBoxRuns = 0, 3
	boxed := lines
	boxed.Boxes = 600 * mib
	boxed.Runtime -= boxed.Boxes
	err = maintenanceFits(b, node(0, boxed), true)
	for _, want := range []string{"(600 MiB of them for its boxes' harness runs)", "lower node.max_concurrent",
		"lower node.max_box_runs from 3", refusedWhen} {
		if !errors.Is(err, ErrMaintenanceFloorShort) || !strings.Contains(fmt.Sprint(err), want) ||
			strings.Contains(fmt.Sprint(err), "gitlet.max_processes is") {
			t.Errorf("a seats node no process count holds: %v, want the memory short, saying %q", err, want)
		}
	}
}

// A NODE SHORT OF ITS BOXES' FLOOR IS REFUSED, NAMING WHAT TO CHANGE: its
// memory, what the engine keeps, the floor's runs and harness, the shortfall,
// and each lever it has (more memory; a lower node.max_box_runs where it is
// set; fewer Gitlet processes where Gitlet serves). A node whose memory holds
// the floor, or that hosts no box runs, is not refused.
//
// Mutations, each red: refuse a node that fits; let a short one through; name
// a lever the node does not have, or leave one out.
func TestANodeShortOfItsBoxesFloorIsRefusedNamingWhatToChange(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	boot := func(runs int) *config.Bootstrap {
		b := &config.Bootstrap{}
		b.Node.MaxBoxRuns = runs
		return b
	}
	if err := boxesFit(boot(0), 4096*mib, 2048*mib, 626*mib, "opencode", false); err != nil {
		t.Errorf("a node holding its floor is refused: %v", err)
	}
	if err := boxesFit(boot(0), 1024*mib, 2048*mib, 0, "", false); err != nil {
		t.Errorf("a node hosting no box runs is refused: %v", err)
	}
	for _, tc := range []struct {
		runs   int
		gitlet bool
		want   []string
		absent []string
	}{
		{0, false, []string{"1 run(s) of opencode", "626 MiB short", "more memory"},
			[]string{"node.max_box_runs", "gitlet.max_processes"}},
		{3, true, []string{"3 run(s) of opencode", "node.max_box_runs from 3", "gitlet.max_processes"}, nil},
	} {
		err := boxesFit(boot(tc.runs), 2048*mib, 2048*mib, 626*mib, "opencode", tc.gitlet)
		if !errors.Is(err, ErrBoxMemoryShort) {
			t.Fatalf("runs %d: a node 626 MiB short answered %v, want ErrBoxMemoryShort", tc.runs, err)
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("runs %d: the refusal %q does not say %q", tc.runs, err, w)
			}
		}
		for _, a := range tc.absent {
			if strings.Contains(err.Error(), a) {
				t.Errorf("runs %d: the refusal %q names %q, a lever this node does not have", tc.runs, err, a)
			}
		}
	}
}

// A NODE SHORT OF A SECOND SET OF STAGE BUFFERS PAST ITS FLOORS BOOTS WITH ONE
// AND SAYS ITS MEMORY BOUNDED IT; ONE SHORT OF EVEN THE FIRST IS REFUSED,
// NAMING THE SHORTFALL. The first set is a floor beside the box floor; the
// rest come from what the memory leaves past them (nodebudget's package doc).
// The node is 4 GiB on two cores serving no Gitlet, its boxes OpenCode's.
//
// Mutations, each red: count a set per core whatever the memory; keep no
// first set; take the sets past the first before the box floor.
func TestALiveReadingsSetPastTheFloorsIsKeptOnlyWhereTheMemoryBacksIt(t *testing.T) {
	t.Parallel()
	const memory = int64(4) << 30
	node := nodebudget.Node{Work: executor.NodeWork{Boxes: true, Turns: 32, PeerReads: 64, PersonReads: true},
		Conns: 32, PageCacheSized: true, Harnesses: []string{"claude-code", "opencode"},
		LiveAdvancesAtMost: 2, LiveAdvancesAtMostBy: "cores"}
	floor, by := node.BoxFloor()
	l := node.WithSets(memory, 0, 0)
	if err := boxesFit(&config.Bootstrap{}, memory, l.Kept()-l.Boxes, floor, by, false); err != nil {
		t.Fatalf("the 4 GiB node is refused: %v", err)
	}
	n, attrs := liveAdvancesSaid(nodememory.Memory{Bytes: memory}, &l, 2, "cores")
	said := map[string]any{}
	for i := 0; i+1 < len(attrs); i += 2 {
		said[attrs[i].(string)] = attrs[i+1]
	}
	if more, _ := said["more_memory_for_one_more"].(int64); n != 1 || said["bounded_by"] != "memory" || more <= 0 {
		t.Errorf("the 4 GiB node keeps %d sets and says %v, want one, bounded by memory, naming what more "+
			"memory a second needs", n, said)
	}
	set := executor.LiveAdvancePoolBytes() * 10 / 9
	short := l.Kept() - l.Boxes + floor - set/2
	sl := node.Of(short, 0)
	engine := sl.Kept() - sl.Boxes
	if engine-set+floor > short {
		t.Fatalf("the premise: %d bytes hold the floors but the first set (%d past them)", short,
			engine-set+floor-short)
	}
	want := fmt.Sprintf("%d MiB short", (engine+floor-short)>>20)
	if err := boxesFit(&config.Bootstrap{}, short, engine, floor, by, false); !errors.Is(err, ErrBoxMemoryShort) ||
		!strings.Contains(err.Error(), want) {
		t.Errorf("a node holding its floors but not the first set answered %v, want ErrBoxMemoryShort saying %q",
			err, want)
	}
}
