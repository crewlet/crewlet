package search_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// vectorCall is a call of one of the store driver's functions over vectors: what
// makes one, takes one apart, or ranks by the distance between two.
var vectorCall = regexp.MustCompile(
	`\bvector(\d+(bit|_sparse)?|_distance_[a-z0-9]+|_(extract|concat|slice))\s*\(`)

// vectorHistory is every migration that names one. An applied migration is
// history, and what these built is dropped by the ones that cite ADR-3368.
var vectorHistory = []string{
	"internal/store/schema/node/0002_learning.sql",
	"internal/store/schema/replicated/0003_the_vector_domain_lands.sql",
	"internal/store/schema/replicated/0006_the_corpus_gets_shards.sql",
}

// NOTHING IS RANKED BY A VECTOR. It is one half of the gate behind ADR-3368. A
// search by meaning takes something that computes an embedding, and a distance
// between two of them: internal/providers/llm refuses the import of every model
// vendor's client (TestNoModelIsReachedOverAVendorsHTTPAPI), and this walk every
// statement that calls one of the driver's vector functions. A distance computed
// in Go it cannot see.
func TestNoStatementRanksByAVector(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	var found []string
	for _, dir := range []string{"internal", "cmd"} {
		err := sourcetree.Walk(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || filepath.Base(path) == "novectors_test.go" ||
				!strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".sql") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !vectorCall.Match(body) {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			found = append(found, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(found)
	// THE HISTORY IS THE PRESENCE that tells a clean tree from a walk that read
	// nothing, and from a pattern that matches nothing.
	if !slices.Equal(found, vectorHistory) {
		t.Fatalf("the driver's vector functions are called in\n  %s\nwant only the migrations that "+
			"are history\n  %s\nA search ranks by the words a document holds (ADR-3368)",
			strings.Join(found, "\n  "), strings.Join(vectorHistory, "\n  "))
	}
}
