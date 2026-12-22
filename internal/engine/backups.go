package engine

import (
	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// BackupOptions is this node's backup service as the engine alone can wire it,
// so `crewlet run` and every suite standing a node up build the one service.
// Logs is the register's, so a domain registered later is in every manifest.
func (e *Engine) BackupOptions() (backup.Options, error) {
	// The keyring the appliers open every record with, since the records a
	// restore replays past the copy are read for the files they name.
	records, err := e.RecordKeyring()
	if err != nil {
		return backup.Options{}, err
	}
	var streamDir string
	if e.boot != nil {
		streamDir = e.boot.Stream.StoreDir
	}
	return backup.Options{
		Store: e.backends.Store,
		// WHAT THIS NODE HOLDS, never whether the replicated estate is open,
		// which it is not while an adoption replaces it.
		Estate: backup.HoldingFor(HoldsEstate(e.boot)),
		// Nil on a node that dialled an external cluster, whose streams are
		// backed up there.
		Conn: e.backends.Conn(),
		API:  e.backends.API(),
		// The stream's topology's terms; an engine with no bootstrap is the
		// one embedded server HoldsEstate takes it for.
		Timing: jsprovision.Clustered(e.boot != nil && clusteredStream(e.boot)).Timing(),
		// The trim-hold register, and where a finished copy is announced: the
		// one fleet store the trim's backup term and the backup alarm read.
		Holds:   e.backends.Fleet,
		Backups: e.backends.Fleet,
		// The resolved id, never the raw node.id field: it keys this node's
		// trim hold and its announced backup point.
		NodeID: e.Node().ID(),
		Objects: &backup.Objects{Open: e.OpenObject, Stat: e.StatObject,
			Stream: e.ObjectsStream()},
		Keyring: records,
		Metrics: e.metrics,
		Logs:    registeredLogs(),
		// Empty on a leaf and beside an external cluster, whose streams are
		// on their members' disks.
		StreamDir: streamDir,
		// The fleet's time the announced point is stamped on, so every
		// node's trim ages this node's copy alike.
		Clock: e.FleetTime(),
		// The teardown, not the drain: a drain waits for running turns with no
		// bound, and a backup finishes during it as on any other day.
		Closing: e.tornDown,
	}, nil
}
