package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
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
