package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tracing"
)

// NodeBackups is this node's backups as somebody asks for one: the ONE service
// they share with its schedule, so one runs at a time
// ([backup.ErrBackupRunning]), and that schedule, nil where none runs.
type NodeBackups struct {
	*backup.Service
	schedule *backupschedule.Schedule
}

// Backups is this node's backups.
func (e *Engine) Backups() NodeBackups {
	return NodeBackups{Service: e.backups, schedule: e.ownBackups.Load()}
}

// TakeNow takes one beside the schedule's own ([backupschedule.Schedule.TakeNow]),
// and is [backupschedule.ErrOff] on a node that runs no schedule.
func (b NodeBackups) TakeNow(ctx context.Context) (string, backup.Manifest, error) {
	if b.schedule == nil {
		return "", backup.Manifest{}, backupschedule.ErrOff
	}
	return b.schedule.TakeNow(ctx)
}

// buildBackups makes the service, on every node, so that somebody may ask any for
// a backup.
func (e *Engine) buildBackups() error {
	opts, err := e.backupOptions()
	if err != nil {
		return err
	}
	e.backups, err = backup.New(opts)
	return err
}

// startBackupSchedule starts the schedule of a node that backs itself up
// ([config.Bootstrap.BacksUp]).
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
	e.ownBackups.Store(schedule)
	e.startBackupLoop(ctx, schedule.Run)
	return e.startBackupCopies(ctx, schedule)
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
		Ended:    e.backupEnded,
		Tested:   e.backupTested,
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

// givesWayOn is what this node removes from dir's disk as it fills: its scheduled
// backups ([backupsOn]), and the blocks its broker keeps of whole copies beside its own
// ([shortcopy.KeptBeside]).
func givesWayOn(ctx context.Context, b *config.Bootstrap, dir string) (backups, kept int64) {
	backups = backupsOn(ctx, b, dir)
	at := b.Stream.StoreDir
	if b.Stream.URL != "" || at == "" || !machine.SameVolume(dir, at) {
		return backups, 0
	}
	kept, err := shortcopy.KeptBeside(at)
	if err != nil {
		log.WarnContext(ctx, "whole_copies_unmeasured", "dir", at, "error", err,
			"detail", "what can't be read of the blocks that the broker keeps of whole copies counts as used rather "+
				"than as free, so what this start sizes from free space may come out smaller than at the last")
	}
	return backups, kept
}

// freeBesideWhatGivesWay is the free space a start sizes this node from: what dir's
// disk has, and what the node itself removes there as it fills ([givesWayOn]). Counted
// as used, every backup would shrink the broker, the logs and the git cache at the next
// restart (backupschedule's package doc).
func freeBesideWhatGivesWay(ctx context.Context, b *config.Bootstrap, dir string) (int64, error) {
	free, err := machine.FreeBytes(dir)
	if err != nil {
		return 0, err
	}
	backups, kept := givesWayOn(ctx, b, dir)
	return free + backups + kept, nil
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

// backupEnded puts one of the schedule's own backups in this node's history.
func (e *Engine) backupEnded(ctx context.Context, ran backupschedule.Ran) {
	var failure string
	if ran.Err != nil {
		failure = events.Diagnostic(ran.Err.Error())
	}
	e.publishLifecycle(ctx, events.New(
		types.NewScheduledBackupEnded(ran.Dir, len(ran.Manifest.Streams), failure), tracing.TraceOf(ctx)))
}

// backupTested puts a test restore of one of this node's backups in its history.
func (e *Engine) backupTested(ctx context.Context, test backupschedule.Test) {
	var kind types.BackupTestFailure
	var failure string
	if test.Err != nil {
		kind, failure = types.BackupTestNotRun, events.Diagnostic(test.Err.Error())
	}
	if test.Refused() {
		kind = types.BackupUnrestorable
	}
	e.publishLifecycle(ctx, events.New(types.NewBackupTested(test.Dir, kind, failure), tracing.TraceOf(ctx)))
}

// backupStatus is where this node's schedule stands, as its status record carries
// it, nil where none runs.
func (e *Engine) backupStatus() *coord.BackupSchedule {
	schedule := e.ownBackups.Load()
	if schedule == nil {
		return nil
	}
	s := schedule.Status()
	return &coord.BackupSchedule{Dir: s.Dir, Interval: s.Interval, Kept: s.Kept, Bytes: s.Bytes,
		Newest: s.Newest, Next: s.Next, Taking: s.Taking, Owed: string(s.Owed), Since: s.Since,
		Needs: s.Needs, Free: s.Free, Tests: coord.BackupTests{Passed: s.Test.Passed,
			Refused: s.Test.Refused, InARow: s.Test.InARow, Since: s.Test.Since, Owed: string(s.Test.Owed),
			Needs: s.Test.Needs, Free: s.Test.Free, Unproven: s.Test.Unproven}, Copies: e.copyStatus()}
}

// waitCopies returns once every loop that copies this node's databases has: the
// peer snapshots', which the state log's stop ended, and the backup schedule's and
// that of its backups' copies to a bucket, which the teardown did first. The store
// cannot cut a copy, so that is as long as the copy one is in takes, or the check a
// test restore is in of one: it says so as often as the store's close does. An upload
// is cut at once, and at most asks the bucket to forget it.
func (e *Engine) waitCopies(ctx context.Context) {
	e.awaitsCopy.Store(true)
	defer e.awaitsCopy.Store(false)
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
					"snapshot's or a scheduled backup's, or a test restore's check of one, "+
					"has ended; a node killed now loses only that")
		}
	}
}

// goneFromLog is [backup.Options.GoneBelow] at now: first on a log that claims identity,
// and on the usage log what the trim removed or age may have. A trim's row about another
// stream than the copy's says nothing of either one here: first too.
//
// NO ROW, OR A DAMAGED ONE, IS NO GAP, but nobody can tell ([statelog.ErrRemovedUnstated]): newer
// records may only have replaced the ones the copy lacks. The next copy stands past them, and once
// a trim has written the row its number stays, so what is replaced after that counts for nothing.
func goneFromLog(ctx context.Context, fleet coord.Fleet, stream string, at statelog.FileCursor,
	first, last uint64, now time.Time) (uint64, error) {
	for _, domain := range registeredDomains() {
		if domain.Stream().Name != stream || domain.ClaimsIdentity() {
			continue
		}
		floors := readFloorsOf(ctx, fleet, []string{domain.Name()})
		row, found, err := floors.row(domain.Name())
		switch {
		case err == nil && !found, errors.Is(err, coord.ErrFloorUnreadable):
			return 0, fmt.Errorf("the trim's row for %s is missing or damaged, and the trim writes it anew on its next run, "+
				"as its node starts and every %d minutes: %w", stream, int(statelog.TrimInterval.Minutes()), statelog.ErrRemovedUnstated)
		case err != nil:
			return 0, fmt.Errorf("read what the trim removed of %s: %w", stream, err)
		}
		if ofAnotherStream(row, at.StreamCreatedAt) {
			return first, nil
		}
		gone, err := floors.removed(domain.Name(), at.StreamCreatedAt, last)
		if err != nil {
			return 0, err
		}
		return gone.GoneBelow(first, at.StoredAt, at.StreamCreatedAt, domain.Stream().MaxAge, now), nil
	}
	return first, nil
}

// backupOptions is the backup service as the engine alone can wire it. Logs is
// the register's, so a domain registered later is in every manifest.
func (e *Engine) backupOptions() (backup.Options, error) {
	var streamDir string
	var file secrets.Keyring
	if e.boot != nil {
		streamDir = e.boot.Stream.StoreDir
		var err error
		if file, err = keysIn(e.boot); err != nil {
			return backup.Options{}, err
		}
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
		// Every node's row, read before the first copy.
		Register: e.backends.Fleet,
		// The resolved id, never the raw node.id field: it keys this node's
		// trim hold and its announced backup point.
		NodeID:  e.Node().ID(),
		Objects: &backup.Objects{Open: e.OpenObject, Stat: e.StatObject, Stream: e.objectsRide, Bucket: natsobj.Stream},
		// What the appliers open every record with, since the records that a
		// restore replays past the copy are read for the files they name.
		Keyring: e.keys.Signing(),
		File:    file,
		// Where the fleet's keys are, so what is sealed under one has it.
		KeysStream: kv.PositionsStream,
		Metrics:    e.metrics,
		Logs:       registeredLogs(),
		GoneBelow: func(ctx context.Context, stream string, at statelog.FileCursor, first, last uint64) (uint64, error) {
			return goneFromLog(ctx, e.backends.Fleet, stream, at, first, last, time.Now())
		},
		Evicted: e.evictedAnywhere,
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
