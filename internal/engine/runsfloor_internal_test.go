package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
)

// THE DEPLOYMENT GUIDE SAYS THE LEAST MEMORY A NODE HOSTING BOXES WITH NO LINE
// OF ITS OWN BOOTS AT, as the engine computes it ([floors.fit]): the least,
// to the mebibyte, whose lines at their floors it holds, its page cache sized
// by its memory as a running node's is, on eight cores or fewer (the store's
// reader connections, store.MinReaderConns). Two shapes: data, ingress and
// seats at the default node.max_concurrent; seats alone at 8.
//
// Mutation: change a constant the floors are made of, and the guide's figure
// goes stale.
func TestTheDeploymentGuideSaysTheLeastANodeWithNoBoxLineBootsAt(t *testing.T) {
	t.Parallel()
	least := func(roles []string, maxConcurrent int) string {
		boot := testBootstrap(t)
		boot.Node.Roles, boot.Node.MaxConcurrent = roles, maxConcurrent
		n := nodebudget.Node{Work: gitWork(boot.Profile("node-a"), &boot), PageCacheSized: true,
			Conns: store.Options{MaxOpenConns: store.MinReaderConns}.NodeConnections(heldLogs(&boot))}
		const mib = int64(1) << 20
		lo, hi := int64(0), int64(64)<<30
		for hi-lo > mib {
			if mid := (lo + hi) / 2 / mib * mib; n.Of(mid, 0).Kept() <= mid {
				hi = mid
			} else {
				lo = mid
			}
		}
		if floor, _ := n.BoxFloor(); !n.Work.Boxes || floor != 0 {
			t.Fatalf("the premise: roles %v host boxes with no line of their own (floor %d)", roles, floor)
		}
		s := fmt.Sprint(hi >> 20)
		if len(s) > 3 {
			s = s[:len(s)-3] + " " + s[len(s)-3:]
		}
		return s
	}
	want := fmt.Sprintf("On eight cores or fewer such a node needs %s MiB with `data`, `ingress` and `seats` at "+
		"the default `node.max_concurrent`, and %s MiB running only seats at `node.max_concurrent` 8",
		least([]string{"data", "ingress", "seats"}, 0), least([]string{"seats"}, 8))
	path := filepath.Join(sourcetree.Root(t), "docs", "guides", "deployment.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(raw)), " "), want) {
		t.Errorf("%s does not say %q", path, want)
	}
}
