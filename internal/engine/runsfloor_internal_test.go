package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
)

// THE DEPLOYMENT GUIDE SAYS THE LEAST MEMORY A NODE HOSTING BOXES WITH NO LINE
// OF ITS OWN BOOTS AT, as the engine computes it ([floors.fit]): the least,
// to the mebibyte, whose lines at their floors it holds, its page cache sized
// by its memory as a running node's is, on eight cores or fewer (the store's
// reader connections, store.MinReaderConns). Two shapes: data, ingress and
// seats at the default node.max_concurrent; seats alone at 8; and what each
// needs where its objects are in a bucket, so it seals and restores its kept
// boxes.
//
// Mutation: change a constant the floors are made of, or leave the seal or
// the first restore out of them, and the guide's figure goes stale.
func TestTheDeploymentGuideSaysTheLeastANodeWithNoBoxLineBootsAt(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	least := func(roles []string, maxConcurrent int, objects config.ObjectBackend) int64 {
		boot := testBootstrap(t)
		boot.Node.Roles, boot.Node.MaxConcurrent = roles, maxConcurrent
		boot.Store.Objects.Backend = objects
		n := nodebudget.Node{Work: gitWork(boot.Profile("node-a"), &boot), PageCacheSized: true,
			Conns: store.Options{MaxOpenConns: store.MinReaderConns}.NodeConnections(heldLogs(&boot))}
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
		return hi >> 20
	}
	spaced := func(n int64) string {
		s := fmt.Sprint(n)
		if len(s) > 3 {
			s = s[:len(s)-3] + " " + s[len(s)-3:]
		}
		return s
	}
	all, seats := least([]string{"data", "ingress", "seats"}, 0, ""), least([]string{"seats"}, 8, "")
	// EACH SHAPE'S OWN s3 FIGURE, never one increment: the page cache and the
	// readings' share move with the memory, so the two differ by a mebibyte.
	allS3, seatsS3 := least([]string{"data", "ingress", "seats"}, 0, config.ObjectBackendS3),
		least([]string{"seats"}, 8, config.ObjectBackendS3)
	if allS3 <= all || seatsS3 <= seats {
		t.Fatalf("sealing needs %d and %d MiB, no more than %d and %d without: the floors keep no seal",
			allS3, seatsS3, all, seats)
	}
	want := fmt.Sprintf("On eight cores or fewer such a node needs %s MiB with `data`, `ingress` and `seats` at "+
		"the default `node.max_concurrent`, and %s MiB running only seats at `node.max_concurrent` 8; where its "+
		"objects are in a bucket (`store.objects.backend: s3`), so it seals and restores its kept boxes, these "+
		"are %s MiB and %s MiB", spaced(all), spaced(seats), spaced(allS3), spaced(seatsS3))
	path := filepath.Join(sourcetree.Root(t), "docs", "guides", "deployment.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(raw)), " "), want) {
		t.Errorf("%s does not say %q", path, want)
	}
}

// THE PAGES SAY WHAT A SEAL AND A RESTORE KEEP: the runtime's line a node
// that seals keeps for one seal and one restore at its floors
// (nodebudget.ArchivesFloorLine), what each further restore adds, and what
// each holds of the heap (executor.SealHeldBytes, executor.RestoreHeldBytes).
//
// Mutation: change a figure the lines are made of, and a page goes stale.
func TestThePagesSayWhatASealAndARestoreKeep(t *testing.T) {
	t.Parallel()
	mib := func(n int64) int64 { return (n + 1<<19) >> 20 }
	if executor.SealHeldBytes != executor.RestoreHeldBytes {
		t.Fatalf("a seal holds %d and a restore %d: the code-sandbox page states one figure for both",
			executor.SealHeldBytes, executor.RestoreHeldBytes)
	}
	for path, wants := range map[string][]string{
		filepath.Join("docs", "guides", "deployment.md"): {fmt.Sprintf("so its floors keep one seal and one "+
			"restore too, %d MiB of the runtime's line, and past them it keeps more restores at once, %d MiB "+
			"each", mib(nodebudget.ArchivesFloorLine()), mib(executor.RestorePoolBytes()*10/9))},
		filepath.Join("docs", "concepts", "code-sandbox.md"): {fmt.Sprintf("a seal holds at most %d MiB of the "+
			"engine's heap and a restore %d MiB", mib(executor.SealHeldBytes), mib(executor.RestoreHeldBytes)),
			fmt.Sprintf("at most %d minutes, the slowest restore at the bound measured",
				int(sandbox.RestoreWait/time.Minute))},
	} {
		raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), path))
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := strings.Join(strings.Fields(string(raw)), " ")
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", path, want)
			}
		}
	}
}
