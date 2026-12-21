package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE ROOMS A NODE ASKS OF ITS TEMPORARY DIRECTORY ARE THE ROOMS IT HOLDS: the
// deployment guide and the code sandbox's page state the rebuild room and the
// two rooms together as the engine sizes them, and a store's rebuild reserves
// the store and each of the two files its child may write up to its
// file-size limit, which holds a log of the store's pages each as a frame, a
// page of 512 bytes at least and its 24-byte header, beside the log's slack.
//
// Mutations, each red: reserve a store's rebuild as twice the store and the
// log's slack; hold the copy's files to the store and the slack alone.
func TestTheRoomsANodeAsksForAreTheRoomsItHolds(t *testing.T) {
	t.Parallel()
	for _, n := range []int64{0, 1 << 20, executorkeep.StoreMaxBytes} {
		if got, want := executorkeep.StoreRebuildBytes(n), n+2*executorkeep.StoreCopyBytes(n); got != want {
			t.Errorf("a store of %d bytes reserves %d to rebuild, want the store and two files at the "+
				"child's limit, %d", n, got, want)
		}
		if frames := (n+511)/512*(512+24) + executorkeep.StoreLogMaxBytes; executorkeep.StoreCopyBytes(n) < frames {
			t.Errorf("a store of %d bytes may rebuild into files of %d, under the %d a log of its 512-byte "+
				"pages' frames and the slack take", n, executorkeep.StoreCopyBytes(n), frames)
		}
	}
	rebuild := fmt.Sprintf("%d MiB", rebuildRoomBytes/objstore.MiB)
	both := fmt.Sprintf("%.2f MiB", float64(spoolRoomBytes+rebuildRoomBytes)/objstore.MiB)
	for _, page := range [][]string{{"guides", "deployment.md"}, {"concepts", "code-sandbox.md"}} {
		raw, err := os.ReadFile(filepath.Join(append([]string{sourcetree.Root(t), "docs"}, page...)...))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(strings.Fields(string(raw)), " ")
		for _, figure := range []string{rebuild, both} {
			if !strings.Contains(text, figure) {
				t.Errorf("docs/%s does not state %s, the room the engine holds", filepath.Join(page...), figure)
			}
		}
	}
}
