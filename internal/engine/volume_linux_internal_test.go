package engine

import (
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/query"
	"github.com/crewlet/crewlet/internal/machine"
)

// ANOTHER FILESYSTEM IS ANOTHER VOLUME, read off the machine, not a fake:
// procfs at /proc is a filesystem with no space, so it shares nothing with the
// case's temporary directory, and a cache whose store lives there has a volume
// of its own and takes seven eighths of its room. Linux alone, because /proc
// is the one directory known to be another filesystem on every Linux machine;
// the arithmetic is held on every platform by the cases beside it.
//
// Mutation: make machine.SameVolume answer true whatever it reads, and both halves go
// red.
func TestAnotherFilesystemIsAnotherVolume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if machine.SameVolume(dir, "/proc") {
		t.Fatalf("%s and /proc read as one volume", dir)
	}
	if !machine.SameVolume(dir, filepath.Join(dir, "beside")) {
		t.Fatalf("two directories of %s read as two volumes", dir)
	}

	const gib = int64(1) << 30
	b := config.DefaultBootstrap()
	b.Store.Path = "/proc/crewlet.db"
	layout := prepareCache(t, filepath.Join(dir, "git"))
	defer layout.Release()
	size, err := codeCacheBudget(&b, layout, 16, cacheVolume{
		free:   func(string) (int64, error) { return 100 * gib, nil },
		same:   machine.SameVolume,
		broker: noBroker,
	})
	if err != nil {
		t.Fatalf("codeCacheBudget: %v", err)
	}
	// THE ROOM: the free space less the request spools' gibibyte and the
	// revision facts' patch spools, plus what the cache holds.
	room := 99*gib - query.PatchSpoolAllowance + layout.Held
	if !size.dedicated || size.budget != config.DerivedCacheMaxBytes(size.room, true) ||
		size.budget != room/8*7+room%8*7/8 {
		t.Fatalf("a cache whose store, snapshots and estate are on another filesystem sized %+v, "+
			"want a volume of its own and seven eighths of its room", size)
	}
}
