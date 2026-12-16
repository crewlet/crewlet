package natsobj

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
// its constant holds it: the concept page's budget of messages and what the
// uploads hold, and the deployment guide's account of what the node's memory
// limit keeps for them.
//
// Mutation: change a term of BufferBytes, and a page goes stale.
func TestThePagesStateTheBuffersTheBackendCounts(t *testing.T) {
	t.Parallel()
	uploads := putBuffersBytes + memberWindow*MessageBytes
	for path, wants := range map[string][]string{
		filepath.Join("docs", "concepts", "object-store.md"): {
			fmt.Sprintf("take that memory from one budget of %s messages, the window's count, in the order "+
				"they arrive, so a node holds about %d MiB for its uploads, their messages awaiting the broker's "+
				"acknowledgement included", pagesWord(t, memberWindow), (uploads+objstore.MiB/2)/objstore.MiB),
		},
		filepath.Join("docs", "guides", "deployment.md"): {
			fmt.Sprintf("On `nats` it is %s MiB: %s %d KiB messages being filled, each with what its put "+
				"holds, and %s awaiting the broker, %d KiB for each of the %d downloads (its hand of %s "+
				"messages and the API's own buffers) and the same %s compressors",
				strconv.FormatFloat(float64(BufferBytes)/objstore.MiB, 'f', 1, 64), pagesWord(t, memberWindow),
				MessageBytes>>10, pagesWord(t, memberWindow), servedGetHeldBytes>>10, objstore.ServedReads,
				pagesWord(t, readAhead), pagesWord(t, objstore.StreamedGzips)),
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

// pagesWord is n as the pages spell a small count.
func pagesWord(t *testing.T, n int) string {
	t.Helper()
	w, ok := map[int]string{2: "two", 4: "four", 8: "eight", 16: "sixteen"}[n]
	if !ok {
		t.Fatalf("%d is no count the pages spell: write it on the page as a figure, and here", n)
	}
	return w
}
