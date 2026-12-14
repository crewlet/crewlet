package s3obj

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE PAGES STATE THE BUFFERS THE BACKEND COUNTS, each term of BufferBytes as
// its constant holds it: the concept page's budget of first parts, the
// engine's connections, the served downloads and the two reaches' totals, and
// the deployment guide's line-by-line account of what the node's memory limit
// keeps for them.
//
// Mutation: change a term of BufferBytes, and a page goes stale.
func TestThePagesStateTheBuffersTheBackendCounts(t *testing.T) {
	t.Parallel()
	for path, wants := range map[string][]string{
		filepath.Join("docs", "concepts", "object-store.md"): {
			fmt.Sprintf("comes from one budget of %s parts the node's uploads take in the order they arrive",
				pagesWord(t, firstPartsAtOnce)),
			fmt.Sprintf("at most %d downloads stream from the bucket per node", servedConns),
			fmt.Sprintf("The engine's own work holds at most %d connections", engineConns),
			fmt.Sprintf("bound the engine's own transfers however they mix: %s MiB, and %s MiB with the "+
				"downloads the node serves", pagesMiB(engineBufferBytes), pagesMiB(BufferBytes)),
		},
		filepath.Join("docs", "guides", "deployment.md"): {
			fmt.Sprintf("On `s3` that is %s MiB: for the engine's own work, %s first parts of uploads",
				pagesMiB(BufferBytes), pagesWord(t, firstPartsAtOnce)),
			fmt.Sprintf("and %s parts an upload or a read borrows only while one is free, each %d MiB with what "+
				"its request holds, and %d KiB for each of its %d connections", pagesWord(t, spareParts),
				PartBytes/objstore.MiB, connectionHeldBytes>>10, engineConns),
			fmt.Sprintf("%d KiB for each of their %d connections and %d KiB for what each download holds as its "+
				"client reads it", connectionHeldBytes>>10, servedConns, servedGetHeldBytes>>10),
			fmt.Sprintf("and %s KiB for the compressor of each of the %s the node gzips as they stream at once "+
				"(a %s is sent uncompressed)", pagesSpaced(objstore.GzipHeldBytes>>10),
				pagesWord(t, objstore.StreamedGzips), pagesOrdinal(t, objstore.StreamedGzips+1)),
		},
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

// pagesMiB is n bytes in MiB as the pages write a buffer total, to a tenth.
func pagesMiB(n int64) string { return strconv.FormatFloat(float64(n)/objstore.MiB, 'f', 1, 64) }

// pagesSpaced is n as the pages write a figure past a thousand: 1 893.
func pagesSpaced(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + " " + s[i:]
	}
	return s
}

// pagesWord is n as the pages spell a small count.
func pagesWord(t *testing.T, n int) string {
	t.Helper()
	w, ok := map[int]string{2: "two", 4: "four", 8: "eight", 12: "twelve", 16: "sixteen"}[n]
	if !ok {
		t.Fatalf("%d is no count the pages spell: write it on the page as a figure, and here", n)
	}
	return w
}

// pagesOrdinal is n as the pages spell its place in a queue.
func pagesOrdinal(t *testing.T, n int) string {
	t.Helper()
	w, ok := map[int]string{2: "second", 3: "third", 4: "fourth", 5: "fifth"}[n]
	if !ok {
		t.Fatalf("%d is no place the pages spell: write it on the page as a figure, and here", n)
	}
	return w
}
