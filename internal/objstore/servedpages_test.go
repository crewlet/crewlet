package objstore_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE CONCEPT PAGE STATES THE NODE'S SERVED READS AND GZIP SLOTS as the store
// holds them: ServedReads downloads streaming at once, on either backend, and
// StreamedGzips of them compressed as they stream.
//
// Mutation: change ServedReads or StreamedGzips, and the page goes stale.
func TestTheConceptPageStatesTheServedReadsAndGzipSlots(t *testing.T) {
	t.Parallel()
	gzips, ok := map[int]string{1: "one", 2: "two", 3: "three", 4: "four"}[objstore.StreamedGzips]
	if !ok {
		t.Fatalf("%d gzip slots is no count the page spells: write it on the page as a figure, and here",
			objstore.StreamedGzips)
	}
	path := filepath.Join("docs", "concepts", "object-store.md")
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{
		fmt.Sprintf("**A node streams at most %d downloads at once**, on either backend", objstore.ServedReads),
		fmt.Sprintf("At most %s of them are compressed as they stream", gzips),
		fmt.Sprintf("a download past those %s is sent uncompressed", gzips),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not say %q", path, want)
		}
	}
}
