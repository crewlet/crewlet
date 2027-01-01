package jetstream

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/shortcopy"
)

// STREAMS BESIDE THE MARK, AND ONLY THEY, KEEP A STORE OUT OF A CLUSTER. A mark with no stream goes, or it would refuse
// the member's next start, by which it has some. ONE THAT WAS A MEMBER is told to copy from the others only while its cluster
// runs, since it may be all that is left of it; one that never was is told nothing of others.
//
// Mutations: refuse any marked store; leave the mark; look at one account's streams alone; take one that was being deleted
// for a stream; take an unreadable mark for none; send a former member to the others whatever is left of them, or to a backup alone; send any other to them.
func TestWhichStoreStartsInACluster(t *testing.T) {
	t.Parallel()
	stream := func(account, name string) string {
		return filepath.Join(server.JetStreamStoreDir, account, "streams", name)
	}
	list, err := filepath.Rel("/", shortcopy.GroupDir("/", shortcopy.ListGroup))
	if err != nil {
		t.Fatal(err)
	}
	const external, back, left = "onto all servers of the new cluster at once", "If the cluster it was in still runs, give it a new stream.store_dir",
		"If this server is all that is left of that cluster, it has the only copy of the company"
	for name, tc := range map[string]struct {
		dirs  []string
		alone bool
		says  []string // Nothing where it starts.
	}{
		"a new one":                    {},
		"a member's":                   {dirs: []string{list, stream("$G", "A")}},
		"ran alone without a stream":   {dirs: []string{stream("$G", "")}, alone: true},
		"ran alone, deleting its last": {dirs: []string{stream("$G", ".A.kq2")}, alone: true},
		"ran alone":                    {dirs: []string{stream("$G", "B"), stream("$G", "A")}, alone: true, says: []string{`("A" and "B")`, external}},
		"ran alone with many streams":  {dirs: []string{stream("$G", "A"), stream("$G", "B"), stream("$G", "C"), stream("$G", "D")}, alone: true, says: []string{`("A", "B", "C" and 1 more)`}},
		"ran alone, on an account":     {dirs: []string{stream("$G", ""), stream("ACME", "A")}, alone: true, says: []string{`("A")`}},
		"a member's that ran alone":    {dirs: []string{list, stream("$G", "A")}, alone: true, says: []string{`("A")`, back, left, external}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, d := range tc.dirs {
				if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.alone {
				if err := startsAlone(dir); err != nil {
					t.Fatal(err)
				}
			}
			err := startsInCluster(dir)
			_, marked := os.Stat(filepath.Join(dir, aloneFile))
			if len(tc.says) == 0 {
				if err != nil || !errors.Is(marked, fs.ErrNotExist) {
					t.Errorf("the start says %v, and the mark %v; want neither", err, marked)
				}
				return
			}
			if !errors.Is(err, ErrStoreRanAlone) || marked != nil {
				t.Fatalf("the start says %v, and the mark %v; want ErrStoreRanAlone and the mark kept", err, marked)
			}
			for _, says := range append(tc.says, dir) {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the start says %q, without %q", err, says)
				}
			}
			if !slices.Contains(tc.dirs, list) && strings.Contains(err.Error(), "the others") {
				t.Errorf("the start sends a server that was never a member to others: %q", err)
			}
		})
	}

	t.Run("a mark that can't be read", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Symlink(aloneFile, filepath.Join(dir, aloneFile)); err != nil { // One to itself.
			t.Fatal(err)
		}
		if err := startsInCluster(dir); err == nil || errors.Is(err, ErrStoreRanAlone) {
			t.Errorf("the start says %v, want that it can't be read", err)
		}
	})
}
