package backup_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/jsapi"
)

// registerReader is a register that answers through read.
type registerReader func() ([]coord.NodePositions, error)

func (r registerReader) Positions(context.Context) ([]coord.NodePositions, error) { return r() }

// WHERE EVERY NODE STANDS IS READ BEFORE ANYTHING IS COPIED, the node's own database included, and stands in the
// manifest: read later, a row names records that no copy holds. ONE THAT CAN'T BE READ FAILS THE BACKUP, since a
// manifest without it says that its node had read nothing.
//
// Mutations: read the rows after the databases; go on without them.
func TestABackupReadsWhereEveryNodeStandsBeforeItsFirstCopy(t *testing.T) {
	t.Parallel()
	ran := coord.StoredOn[coord.InPositions](clock.Add(-time.Hour))
	unread := errors.New("the register doesn't answer")
	for name, fails := range map[string]error{"read": nil, "unread": unread} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "b")
			db, fleet := openStore(t), memory.NewFleet()
			nc := embeddedNATS(t)
			seedStream(t, nc, "CREWLET_AGENT", "crewlet.agent.>", 1)
			m, err := build(t, backup.Options{
				Store: db, Estate: backup.HoldsReplicated, Conn: nc, API: jsapi.Embedded(), Timing: soloTiming,
				NodeID: "node-0", Holds: fleet, Backups: fleet, Now: func() time.Time { return clock },
				Register: registerReader(func() ([]coord.NodePositions, error) {
					if held, readErr := os.ReadDir(dir); readErr != nil || len(held) != 0 {
						t.Errorf("the rows are read with %v copied (%v), want nothing yet", held, readErr)
					}
					return []coord.NodePositions{{NodeID: "node-1", At: clock, StoredAt: ran}}, fails
				}),
			}).Take(t.Context(), dir)
			if !errors.Is(err, fails) {
				t.Fatalf("the backup answers %v, want %v", err, fails)
			}
			_, readErr := backup.ReadManifest(dir)
			if fails != nil {
				if readErr == nil {
					t.Error("a manifest is there though the rows couldn't be read")
				}
				return
			}
			row, found := m.Positions[coord.PositionKey("node-1")]
			if readErr != nil || !found || !row.At.Equal(clock) || row.LastRan != ran {
				t.Errorf("the manifest says %+v of node-1 (%v), want its row, and that an engine last ran there at %v",
					row, readErr, ran)
			}
		})
	}
}
