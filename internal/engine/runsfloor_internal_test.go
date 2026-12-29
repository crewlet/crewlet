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
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
)

// THE REFERENCE SAYS THE LEAST MEMORY A NODE HOSTING BOXES WITH NO LINE
// OF ITS OWN BOOTS AT, as the engine computes it ([floors.fit]): the least,
// to the mebibyte, whose lines at their floors it holds, its page cache sized
// by its memory as a running node's is, on eight cores or fewer (the store's
// reader connections, store.MinReaderConns). Two shapes: data, ingress and
// seats at the default node.max_concurrent; seats alone at 8; and what each
// needs where its objects are in a bucket, so it seals and restores its kept
// boxes.
//
// Mutation: change a constant the floors are made of, or leave the seal or
// the first restore out of them, in the generator alone.
func TestTheReferenceSaysTheLeastANodeWithNoBoxLineBootsAt(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	least := func(roles []string, maxConcurrent int, objects config.ObjectBackend) int64 {
		boot := testBootstrap(t)
		boot.Node.Roles, boot.Node.MaxConcurrent = roles, maxConcurrent
		boot.Store.Objects.Backend = objects
		n := nodebudget.Node{Work: nodeshape.Work(boot.Profile("node-a"), &boot, []config.StoreObjects{boot.Store.Objects}), PageCacheSized: true,
			Conns: store.Options{MaxOpenConns: store.MinReaderConns}.NodeConnections(nodeshape.HeldLogs(&boot))}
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
	all, seats := least([]string{"data", "ingress", "seats"}, 0, ""), least([]string{"seats"}, 8, "")
	// EACH SHAPE'S OWN s3 FIGURE, never one increment: the page cache and the
	// readings' share move with the memory, so the two differ by a mebibyte.
	allS3, seatsS3 := least([]string{"data", "ingress", "seats"}, 0, config.ObjectBackendS3),
		least([]string{"seats"}, 8, config.ObjectBackendS3)
	if allS3 <= all || seatsS3 <= seats {
		t.Fatalf("sealing needs %d and %d MiB, no more than %d and %d without: the floors keep no seal",
			allS3, seatsS3, all, seats)
	}
	page := nodeshape.MemoryReference()
	for _, want := range []string{
		fmt.Sprintf("| `data`, `ingress` and `seats` at the default `node.max_concurrent` | %s MiB | %s MiB |",
			spacedCount(all), spacedCount(allS3)),
		fmt.Sprintf("| `seats` alone at `node.max_concurrent` 8 | %s MiB | %s MiB |", spacedCount(seats),
			spacedCount(seatsS3)),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("crewlet reference memory does not say %q", want)
		}
	}
}

// spacedCount is n, under a million, as the pages write one: 5 961.
func spacedCount(n int64) string {
	s := fmt.Sprint(n)
	if len(s) > 3 {
		s = s[:len(s)-3] + " " + s[len(s)-3:]
	}
	return s
}

// THE REFERENCE SAYS WHAT A SEAL AND A RESTORE KEEP of the runtime's line: one
// of each at a node's floors (nodebudget.ArchivesFloorLine) and what each
// further restore adds. The code-sandbox page says what each holds of the heap
// (executor.SealHeldBytes, executor.RestoreHeldBytes) and the parts its
// transfer takes from the object store's buffers, constants of one operation.
//
// Mutation: change a figure the lines are made of, and a page goes stale.
func TestTheReferenceSaysWhatASealAndARestoreKeep(t *testing.T) {
	t.Parallel()
	mib := func(n int64) int64 { return (n + 1<<19) >> 20 }
	if executor.SealHeldBytes != executor.RestoreHeldBytes {
		t.Fatalf("a seal holds %d and a restore %d: the code-sandbox page states one figure for both",
			executor.SealHeldBytes, executor.RestoreHeldBytes)
	}
	referenceGives(t, "Seal and first restore", fmt.Sprintf("%d MiB of the line", mib(nodebudget.ArchivesFloorLine())))
	referenceGives(t, "Further restore", fmt.Sprintf("%d MiB of the line", mib(executor.RestorePoolBytes()*10/9)))
	for path, wants := range map[string][]string{
		filepath.Join("docs", "concepts", "code-sandbox.md"): {fmt.Sprintf("each transfer holds at most %s parts "+
			"of %d MiB, taken from the object store's buffers", partsWord(t, s3obj.TransferBufferBytes/s3obj.PartBytes),
			s3obj.PartBytes>>20),
			fmt.Sprintf("a seal holds at most %d MiB of the "+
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

// THE REFERENCE SAYS WHAT THE OBJECT STORE'S BUFFERS KEEP OF THE RUNTIME'S LINE
// on each backend: the backend's own BufferBytes, and those with the heap's
// room and the limit's tenth.
//
// Mutation: count a backend's buffers without the heap's room, or change its
// BufferBytes in the generator alone.
func TestTheReferenceSaysWhatTheObjectStoresBuffersKeep(t *testing.T) {
	t.Parallel()
	line := func(backend config.ObjectBackend) int64 {
		buffers := nodeshape.ObjectBuffers(config.StoreObjects{Backend: backend})
		kept := executor.NodeWork{ObjectBuffers: buffers}.MemoryPools(0) - executor.NodeWork{}.MemoryPools(0)
		return (kept*10/9 + 1<<19) >> 20
	}
	s3, nats := line(config.ObjectBackendS3), line(config.ObjectBackendNATS)
	if nodeshape.ObjectBuffers(config.StoreObjects{}) != natsobj.BufferBytes {
		t.Fatalf("a node naming no backend counts %d bytes of buffers, not nats's %d: the pages size the "+
			"default on nats", nodeshape.ObjectBuffers(config.StoreObjects{}), natsobj.BufferBytes)
	}
	tenth := func(n int64) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }
	referenceGives(t, "Object store's buffers", fmt.Sprintf("%d MiB of the line on `nats`, holding %s; %d MiB of the "+
		"line on `s3`, holding %s", nats, tenth(natsobj.BufferBytes), s3, tenth(s3obj.BufferBytes)))
}

// referenceGives fails unless crewlet reference memory defines term with
// figure.
func referenceGives(t *testing.T, term, figure string) {
	t.Helper()
	for line := range strings.Lines(nodeshape.MemoryReference()) {
		if strings.HasPrefix(line, "| **"+term+"** |") {
			if !strings.HasSuffix(line, "| "+figure+" |\n") {
				t.Errorf("crewlet reference memory gives %q as %q, want %q", term, line, figure)
			}
			return
		}
	}
	t.Errorf("crewlet reference memory defines no %q", term)
}

// partsWord is n as the pages spell a count of parts.
func partsWord(t *testing.T, n int) string {
	t.Helper()
	w, ok := map[int]string{2: "two", 4: "four", 8: "eight"}[n]
	if !ok {
		t.Fatalf("%d is no count the pages spell: write it on the page as a figure, and here", n)
	}
	return w
}
