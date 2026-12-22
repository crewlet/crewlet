package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/store"
)

// Backups is this node's backup service: the ONE its schedule and everybody who
// asks for a backup share, so one runs at a time ([backup.ErrBackupRunning]).
func (e *Engine) Backups() *backup.Service { return e.backups }

// buildBackups makes the service, in every mode: a backup appends to no log, so
// somebody may ask a node in a maintenance mode for one.
func (e *Engine) buildBackups() error {
	opts, err := e.backupOptions()
	if err != nil {
		return err
	}
	e.backups, err = backup.New(opts)
	return err
}

// startBackupSchedule starts the schedule of a node that backs itself up
// ([config.Bootstrap.BacksUp]). Never in a maintenance mode, whose window ends
// with a stop that would wait for a copy the store cannot cut.
func (e *Engine) startBackupSchedule(ctx context.Context) error {
	if !e.boot.BacksUp() {
		return nil
	}
	set, err := e.backupSchedule(time.Now)
	if err != nil {
		return err
	}
	schedule, err := backupschedule.New(set)
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "backup_schedule_on", "dir", set.Dir, "interval", set.Interval.String(),
		"keep_last", set.Keep.Last, "keep_daily", set.Keep.Daily)
	e.startBackupLoop(ctx, schedule.Run)
	return nil
}

// startBackupLoop runs the schedule until the teardown, which ends it at once and
// joins it with the snapshot loop, whose copy is as uncuttable
// ([Engine.waitCopies]).
func (e *Engine) startBackupLoop(ctx context.Context, run func(context.Context) time.Duration) {
	e.backupLoop = startLoop(ctx, sleep, run)
	e.storeCopies.Go(e.backupLoop.wait)
}

// backupSchedule is this node's schedule as its Tier A sets it, on now's clock.
func (e *Engine) backupSchedule(now func() time.Time) (backupschedule.Options, error) {
	conf, nodeID := e.boot.Backup, e.Node().ID()
	dir, err := backupsDir(e.boot, nodeID)
	if err != nil {
		return backupschedule.Options{}, err
	}
	return backupschedule.Options{
		Taker:    e.backups,
		Dir:      dir,
		NodeID:   nodeID,
		Interval: conf.Interval(e.boot.Stream.TrackerRetention),
		Keep:     backupschedule.Keep{Last: conf.Last(), Daily: conf.Daily()},
		Ready:    e.backupReady,
		Now:      now,
		Log:      log,
	}, nil
}

// backupsDir is where a node's schedule keeps its backups: ONE DIRECTORY PER
// NODE, so nodes may share the one Tier A names. ABSOLUTE, for the fleet's register
// names each backup by it: a store path written relative, as the default is, is
// read against the directory the engine started in, as the store itself is.
func backupsDir(b *config.Bootstrap, nodeID string) (string, error) {
	dir, err := filepath.Abs(filepath.Join(b.Backup.DirFor(b.Store), nodeID))
	if err != nil {
		return "", fmt.Errorf("engine: backup.dir: %w", err)
	}
	return dir, nil
}

// backupsOn is how much of dir's disk this node's scheduled backups take up, and
// nothing where they are on another or no schedule makes them give way.
func backupsOn(ctx context.Context, b *config.Bootstrap, dir string) int64 {
	// An id that does not resolve is refused by name where the broker's own is
	// ([streamConfig]), before anything is sized.
	nodeID, err := config.ResolveNodeID(b, nil)
	if err != nil || !b.BacksUp() {
		return 0
	}
	var bytes int64
	at, err := backupsDir(b, nodeID)
	if err == nil && machine.SameVolume(dir, at) {
		bytes, err = backupschedule.Holds(at)
	}
	if err != nil {
		log.WarnContext(ctx, "own_backups_unmeasured", "dir", at, "error", err,
			"detail", "this start counts the node's own backups there as used rather than "+
				"as free, so what it sizes from free space may come out smaller than at the last")
		return 0
	}
	return bytes
}

// freeBesideBackups is the free space a start sizes this node from: what dir's
// disk has, and what the node's own scheduled backups there give back as it
// fills. Counted as used, every one of them would shrink the broker, the logs and
// the git cache at the next restart (backupschedule's package doc).
func freeBesideBackups(ctx context.Context, b *config.Bootstrap, dir string) (int64, error) {
	free, err := machine.FreeBytes(dir)
	if err != nil {
		return 0, err
	}
	return free + backupsOn(ctx, b, dir), nil
}

// boxRoom is where this node makes its own boxes and what a new one wants free
// there, which a scheduled backup leaves it. Read live: an apply may bring the
// cells up, or move them.
func (e *Engine) boxRoom() (dir string, wants int64) {
	if manager := e.sandboxManager(); manager != nil {
		return manager.HostRoom()
	}
	return "", 0
}

// backupReady says why this node begins no scheduled backup now. A STOP that has
// begun would wait for a copy the store cannot cut, and a copy of a node behind
// its logs is an older company than another node's.
func (e *Engine) backupReady(ctx context.Context) (backupschedule.Skip, string) {
	if e.ShuttingDown() {
		return backupschedule.SkipStopping, "the next backup is taken once this node is back"
	}
	c := e.core.Load()
	if c == nil {
		return backupschedule.SkipBehind, "this node has not opened the company's logs"
	}
	if ok, refusal := c.log.Established(ctx, true); !ok {
		return backupschedule.SkipBehind, string(refusal)
	}
	return "", ""
}

// waitCopies returns once every loop that copies this node's databases has: the
// peer snapshots', which the state log's stop ended, and the backup schedule's,
// which the teardown did first. The store cannot cut a copy, so that is as long
// as the copy one is in takes: it says so as often as the store's close does.
func (e *Engine) waitCopies(ctx context.Context) {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		e.storeCopies.Wait()
	}()
	began := time.Now()
	tick := time.NewTicker(store.CloseWaitReport)
	defer tick.Stop()
	for {
		select {
		case <-ended:
			return
		case <-tick.C:
			log.WarnContext(ctx, "store_copy_stop_waiting",
				"waited", time.Since(began).String(),
				"detail", "the stop goes on once the copy of a database still running, a "+
					"snapshot's or a scheduled backup's, has ended; a node killed now loses "+
					"only that copy")
		}
	}
}

// backupOptions is the backup service as the engine alone can wire it. Logs is
// the register's, so a domain registered later is in every manifest.
func (e *Engine) backupOptions() (backup.Options, error) {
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
		Boxes:     e.boxRoom,
		// The fleet's time the announced point is stamped on, so every
		// node's trim ages this node's copy alike.
		Clock: e.FleetTime(),
		// The teardown, not the drain: a drain waits for running turns with no
		// bound, and a backup finishes during it as on any other day.
		Closing: e.tornDown,
	}, nil
}
