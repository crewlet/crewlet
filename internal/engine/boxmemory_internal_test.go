package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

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
	l := node.Of(memory, 0)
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
