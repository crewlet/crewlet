package jsprovision

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// natsServerRead is the nats-server release the tree was last read against on
// a bump: [Election]'s raft defaults, the 10008 arms the package doc reasons
// from, and the other comments that cite the server's code.
const natsServerRead = "v2.15.4"

// natsServerModule is the module those readings are of.
const natsServerModule = "github.com/nats-io/nats-server/v2"

// citesServerSource is a comment naming a file of nats-server's source, the
// form a reading of it takes when it names no release.
var citesServerSource = regexp.MustCompile(`\b(server/[a-z_]+\.go|jetstream_api\.go|jetstream_cluster\.go|raft\.go|leafnode\.go)\b`)

// namesServerRelease is a line naming a release of nats-server: a 2.x.y beside
// the server's name or its source.
var namesServerRelease = regexp.MustCompile(`(?i)(nats|server/|jetstream).*\bv?2\.\d+\.\d+\b|\bv?2\.\d+\.\d+\b.*(nats|server/|jetstream)`)

// A BUMP OF NATS-SERVER FAILS UNTIL ITS READINGS ARE MADE AGAIN: an election's
// length, which answers a server makes before it proposes, how a leaf link is
// evicted are read off the server's source into comments and constants, and
// nothing else fails when a bump changes them. So a build linking another
// release than natsServerRead fails here, naming every file that cites the
// server's source or a release of it.
//
// Mutation: set natsServerRead to another release, and this goes red.
func TestABumpOfNATSServerFailsUntilItsReadingsAreMadeAgain(t *testing.T) {
	t.Parallel()
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("the test binary carries no build info, so the nats-server it links is unknown")
	}
	var linked string
	for _, dep := range info.Deps {
		if dep.Path == natsServerModule {
			linked = dep.Version
			if dep.Replace != nil {
				linked = dep.Replace.Version
			}
		}
	}
	if linked == "" {
		t.Fatalf("the test binary does not link %s", natsServerModule)
	}
	if linked == natsServerRead {
		return
	}
	// THE TREE IS READ ONLY HERE, for the message: a walk of every file costs
	// a slow runner over a minute, and it names nothing a passing run needs.
	named, cited := readings(t)
	t.Errorf("this build links %s %s, and the tree's readings of its source were made on %s. "+
		"Read each again on %s and correct what changed, then set natsServerRead to it. "+
		"Files naming a release of it: %s. Files citing its source without one: %s",
		natsServerModule, linked, natsServerRead, linked,
		strings.Join(named, ", "), strings.Join(cited, ", "))
}

// readings is every Go and Markdown file of the tree with a line naming a
// release of nats-server, and every other one citing a file of its source.
func readings(t *testing.T) (named, cited []string) {
	t.Helper()
	root := sourcetree.Root(t)
	err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if ext := filepath.Ext(path); ext != ".go" && ext != ".md" {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		switch {
		case rel == filepath.Join("internal", "jsprovision", "natsversion_test.go"):
		case namesServerRelease.Match(text):
			named = append(named, rel)
		case citesServerSource.Match(text):
			cited = append(cited, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(named)
	slices.Sort(cited)
	return named, cited
}
