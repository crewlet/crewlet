package backup_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/jsapi"
)

// registerReader is a register that answers through read.
type registerReader func() ([]coord.NodePositions, []string, error)

func (r registerReader) ReadablePositions(context.Context) ([]coord.NodePositions, []string, error) {
	return r()
}

// WHERE EVERY NODE STANDS IS READ BEFORE ANYTHING IS COPIED, the node's own database included, and stands in the
// manifest: read later, a row names records that no copy holds. ONE THAT CAN'T BE READ FAILS THE BACKUP, since a
// manifest without it says that its node had read nothing. A row that doesn't decode is named, and fails nothing.
//
// Mutations: read the rows after the databases; go on without them; name no damaged row.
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
				Register: registerReader(func() ([]coord.NodePositions, []string, error) {
					if held, readErr := os.ReadDir(dir); readErr != nil || len(held) != 0 {
						t.Errorf("the rows are read with %v copied (%v), want nothing yet", held, readErr)
					}
					return []coord.NodePositions{{NodeID: "node-1", At: clock, StoredAt: ran}}, []string{"node-2"}, fails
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
			if !slices.Equal(m.PositionsUnread, []string{"node-2"}) {
				t.Errorf("the manifest names %v as unread, want node-2", m.PositionsUnread)
			}
		})
	}
}

// THE MANIFEST NAMES EVERY NODE ID THAT THE LOGS HAD EVICTED AS THE BACKUP BEGAN OR ENDED, since no restore may make a node under one: its copy of
// a log may still evict who was readmitted meanwhile, or do so already. A log that can't say fails nothing, and what the others say is kept.
//
// Mutations: read them before the first copy alone; after the last alone; keep none; fail the backup.
func TestABackupNamesTheNodeIDsThatTheLogsEvicted(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]error{"every log says": nil, "one can't say": errors.New("the log has no leader")} {
		dir, fleet := filepath.Join(t.TempDir(), "b"), memory.NewFleet()
		if _, err := build(t, backup.Options{
			Store: openStore(t), Estate: backup.HoldsReplicated, NodeID: "node-0", Holds: fleet, Backups: fleet,
			Now: func() time.Time { return clock },
			Evicted: func(context.Context) ([]string, error) {
				if copied, err := filepath.Glob(filepath.Join(dir, "*.db")); err != nil || len(copied) == 0 {
					return []string{"node-1", "node-2"}, errors.Join(err, unread)
				}
				return []string{"node-1", "node-4"}, unread
			},
		}).Take(t.Context(), dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if m, err := backup.ReadManifest(dir); err != nil || !slices.Equal(m.Evicted, []string{"node-1", "node-2", "node-4"}) {
			t.Errorf("%s: the manifest names %q (%v), want node-1, node-2 and node-4", name, m.Evicted, err)
		}
	}
}
