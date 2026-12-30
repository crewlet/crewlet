package jetstream

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/shortcopy"
)

// STREAMS BESIDE THE MARK, AND ONLY THEY, KEEP A STORE OUT OF A CLUSTER. A mark with no stream goes, or it would refuse
// the member's next start, by which it has some. What to do says whether there is a cluster to go back to.
//
// Mutations: refuse any marked store; leave the mark; look at one account's streams alone; take an unreadable mark for
// none; name one way for both.
func TestWhichStoreStartsInACluster(t *testing.T) {
	t.Parallel()
	stream := func(account, name string) string {
		return filepath.Join(server.JetStreamStoreDir, account, "streams", name)
	}
	list, err := filepath.Rel("/", shortcopy.GroupDir("/", shortcopy.ListGroup))
	if err != nil {
		t.Fatal(err)
	}
	const external, back = "onto an external NATS server", "it copies what the others hold"
	for name, tc := range map[string]struct {
		dirs  []string
		alone bool
		says  []string // Nothing where it starts.
	}{
		"a new one":                   {},
		"a member's":                  {dirs: []string{list, stream("$G", "A")}},
		"ran alone without a stream":  {dirs: []string{stream("$G", "")}, alone: true},
		"ran alone":                   {dirs: []string{stream("$G", "B"), stream("$G", "A")}, alone: true, says: []string{`("A" and "B")`, external}},
		"ran alone with many streams": {dirs: []string{stream("$G", "A"), stream("$G", "B"), stream("$G", "C"), stream("$G", "D")}, alone: true, says: []string{`("A", "B", "C" and 1 more)`}},
		"ran alone, on an account":    {dirs: []string{stream("$G", ""), stream("ACME", "A")}, alone: true, says: []string{`("A")`}},
		"a member's that ran alone":   {dirs: []string{list, stream("$G", "A")}, alone: true, says: []string{`("A")`, back}},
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
			if strings.Contains(err.Error(), external) && strings.Contains(err.Error(), back) {
				t.Errorf("the start names both ways: %q", err)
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
