package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A NODE NOBODY CONFIGURED BACKS ITSELF UP: beside its store, in a directory of
// its own, whole, and told to the fleet, so no alarm asks a person for a backup.
// The next look reads it back as a restore would, and the node's record says that
// it passed.
//
// Its first is due within the half hour of its boot, which this reaches by the
// schedule's clock rather than by waiting.
//
// Mutations: leave the service out of the schedule, the node id out of its
// directory, or the tests out of the record, and it is red.
func TestANodeNobodyConfiguredBacksItselfUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	if e.backupLoop == nil {
		t.Fatal("a data node with nothing configured runs no backup schedule")
	}
	// ONE SCHEDULE TO A DIRECTORY: the node's own would clear what a test of this
	// one's is writing.
	e.backupLoop.stop()
	ahead := time.Duration(0)
	set, err := e.backupSchedule(func() time.Time { return time.Now().Add(ahead) })
	if err != nil {
		t.Fatal(err)
	}
	schedule, err := backupschedule.New(set)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(filepath.Dir(e.boot.Store.Path), "backups", coverageNodeID)
	taken := func() []os.DirEntry {
		t.Helper()
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	schedule.Run(ctx)
	if got := taken(); len(got) != 0 {
		t.Fatalf("a backup was taken as the node booted: %v", got)
	}
	ahead = backupschedule.FirstAfter + backupschedule.Spread
	schedule.Run(ctx)
	held := taken()
	if len(held) != 1 {
		t.Fatalf("%d backups after the first half hour, want one", len(held))
	}
	if _, err := VerifyBackup(ctx, filepath.Join(root, held[0].Name()), nil); err != nil {
		t.Errorf("the scheduled backup does not verify: %v", err)
	}
	r := quietRetention(t, e)
	r.beat(ctx)
	if a, up := alarmOf(r.Report(ctx), statelog.KindBackupAge); up {
		t.Errorf("backup_age stands on %+v beside a scheduled backup", a.Domains)
	}
	schedule.Run(ctx)
	e.ownBackups.Store(schedule)
	if at := recordedRows(t, e.statusRecordRows(ctx)).Backups; at == nil || at.Tests.Passed.IsZero() ||
		!at.Tests.Since.IsZero() || !at.Tests.Refused.IsZero() {
		t.Errorf("the node's record after a look at its first backup is %+v, want a test restore that passed", at)
	}
}

// noRoomFor is a [backupschedule.Taker] whose disk has not the needs bytes that every backup wants.
type noRoomFor struct {
	backupschedule.Taker
	needs int64
}

func (n noRoomFor) TakeScheduled(_ context.Context, dir string) (backup.Manifest, error) {
	return backup.Manifest{}, &backup.NoRoomError{Dir: dir, Needs: n.needs}
}

// WHAT THE BROKER KEEPS OF WHOLE COPIES IS NEVER WHY A BACKUP HAS NO ROOM: it leaves what the next one wants on that volume, or
// what the last was refused for where that is more, and on a node that takes none what the disk alarm asks for.
//
// Mutation: leave the backups out, or the refusal.
func TestWhatTheBrokerKeepsLeavesTheBackupsTheirRoom(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	e.backupLoop.stop()
	dir, _, err := e.Backups().TakeNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	needs := func() int64 {
		t.Helper()
		bytes, err := e.brokerVolumeNeeds()
		if err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	wants, err := e.backups.Wants(filepath.Dir(dir))
	if got := needs(); err != nil || got != wants {
		t.Errorf("beside the next backup %d bytes are left, want %d (%v)", got, wants, err)
	}
	var ahead time.Duration
	set, err := e.backupSchedule(func() time.Time { return time.Now().Add(ahead) })
	if err != nil {
		t.Fatal(err)
	}
	set.Taker = noRoomFor{set.Taker, wants + 5}
	schedule, err := backupschedule.New(set)
	if err != nil {
		t.Fatal(err)
	}
	ahead = 24 * time.Hour // PAST ITS FIRST, which it places by its clock as it is made, and past the one that there is
	schedule.Run(ctx)
	e.ownBackups.Store(schedule)
	if got := needs(); got != wants+5 {
		t.Errorf("with one refused for want of %d bytes %d are left, by a schedule that says %+v", wants+5, got, schedule.Status())
	}
	e.ownBackups.Store(nil)
	room, err := e.backups.Room(e.boot.Stream.StoreDir)
	if got := needs(); err != nil || got != room.Leaves || got >= wants {
		t.Errorf("without backups %d bytes are left, want the alarm's %d (%v)", got, room.Leaves, err)
	}
}

// THE COMPANY HEARS WHAT A NODE'S SCHEDULE DOES, from anywhere: its record says
// where its backups and their test restores stand, and its history has a row for
// each one that ended, with what went wrong in the one that failed. One somebody
// asks for with no directory joins them.
//
// Mutations: leave the schedule or its tests out of the record, or the node off the
// row; write a failure's row with no reason; record a test that could not be run as
// a backup no restore would take; build a second schedule for whoever asks.
func TestTheCompanyHearsWhatANodesScheduleDoes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	root := filepath.Join(filepath.Dir(e.boot.Store.Path), "backups", coverageNodeID)
	record := func() coord.BackupSchedule {
		t.Helper()
		at := recordedRows(t, e.statusRecordRows(ctx)).Backups
		if at == nil {
			t.Fatal("the node's record says nothing of its schedule")
		}
		return *at
	}
	if at := record(); at.Dir != root || at.Interval != 6*time.Hour || at.Kept != 0 || at.Next.IsZero() {
		t.Fatalf("a node that has taken none records %+v, want none under %s and when the first may begin", at, root)
	}

	dir, manifest, err := e.Backups().TakeNow(ctx)
	if err != nil || filepath.Dir(dir) != root {
		t.Fatalf("a backup with no directory went to %q (%v), want one under %s", dir, err, root)
	}
	if at := record(); at.Kept != 1 || at.Bytes <= 0 || at.Newest.IsZero() {
		t.Errorf("a node that has taken one records %+v", at)
	}

	e.backupEnded(ctx, backupschedule.Ran{Dir: dir, Manifest: manifest})
	e.backupEnded(ctx, backupschedule.Ran{Dir: dir + "-next", Err: errors.New("the disk is full")})
	var rows []store.EventRecord
	eventually(t, "both backups in the history", func() bool {
		rows, err = e.Backends().Store.Events().List(ctx, store.ListQuery{FloorAt: time.Now(),
			Type: types.ScheduledBackupEnded{}.EventType(), Limit: 10})
		return err == nil && len(rows) == 2
	})
	landed, failed := rows[0], rows[1]
	if landed.Failed {
		landed, failed = failed, landed
	}
	if landed.Failed || landed.Tags["dir"] != dir || landed.Tags["node"] != coverageNodeID {
		t.Errorf("a finished backup's row is %+v, want %s on %s", landed, dir, coverageNodeID)
	}
	if !failed.Failed || failed.Summary != "Scheduled backup failed: the disk is full" ||
		failed.Tags["dir"] != dir+"-next" || failed.Tags["node"] != coverageNodeID {
		t.Errorf("a failed one's row is %+v", failed)
	}

	for _, test := range []backupschedule.Test{{Dir: dir},
		{Dir: dir + "-bad", Err: fmt.Errorf("%w: node.db is not the file", backup.ErrUnverified)},
		{Dir: dir + "-unread", Err: errors.New("the disk is full")}} {
		e.backupTested(ctx, test)
	}
	eventually(t, "the test restores in the history", func() bool {
		rows, err = e.Backends().Store.Events().List(ctx, store.ListQuery{FloorAt: time.Now(),
			Type: types.BackupTested{}.EventType(), Limit: 10})
		return err == nil && len(rows) == 3
	})
	for _, row := range rows {
		of := strings.TrimPrefix(row.Tags["dir"], dir)
		kind := map[string]types.BackupTestFailure{"-bad": types.BackupUnrestorable, "-unread": types.BackupTestNotRun}[of]
		if row.Failed != (of != "") || row.Tags["error_kind"] != string(kind) || row.Tags["node"] != coverageNodeID {
			t.Errorf("the row of the test of %q is %+v", row.Tags["dir"], row)
		}
	}
}

// ONLY A NODE THAT SHOULD RUNS A SCHEDULE: not one told not to, and not one in a
// maintenance mode, whose window ends with a stop that would wait for its copy.
// Each still answers whoever asks it for a backup.
//
// Mutations: start one whatever the node's settings say, or before a maintenance
// mode's boot returns; build the service only after it.
func TestANodeToldNotToRunsNoSchedule(t *testing.T) {
	t.Parallel()
	for name, boot := range map[string]func(*testing.T) *Engine{
		"switched off": func(t *testing.T) *Engine {
			return bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
				off := false
				b.Backup.Enabled = &off
			})
		},
		"in a maintenance mode": func(t *testing.T) *Engine {
			e, _ := aNodeInMode(t, statelog.ModeMaintenance)
			return e
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := boot(t)
			if e.backupLoop != nil {
				t.Error("a schedule runs")
			}
			if at := e.statusRecordRows(t.Context()).Backups; at != nil {
				t.Errorf("its record carries a schedule: %+v", at)
			}
			if e.Backups().Service == nil {
				t.Error("nobody can ask this node for a backup")
			}
			if dir, _, err := e.Backups().TakeNow(t.Context()); !errors.Is(err, backupschedule.ErrOff) {
				t.Errorf("a backup beside its scheduled ones went to %q (%v), want %v", dir, err, backupschedule.ErrOff)
			}
		})
	}
}

// NO SCHEDULED BACKUP BEGINS ON A NODE GOING DOWN, whose stop would wait for a
// copy nothing can cut: from the drain's first moment, which may last as long as
// a turn does.
//
// Mutation: read the teardown instead, and one begins during the drain.
func TestNoScheduledBackupBeginsOnANodeGoingDown(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	if why, detail := e.backupReady(t.Context()); why != "" {
		t.Fatalf("a running node that has caught up is not ready for a backup: %s (%s)", why, detail)
	}
	e.Drain(context.WithoutCancel(t.Context()))
	if why, _ := e.backupReady(t.Context()); why != backupschedule.SkipStopping {
		t.Errorf("a draining node answers %q, want %q", why, backupschedule.SkipStopping)
	}
}

// THE DEFAULT STORE PATH IS RELATIVE AND A BACKUP'S DIRECTORY IS NOT: a node with
// nothing configured keeps its backups beside the store it opens, wherever it was
// started, under one name the whole fleet reads.
//
// Mutation: leave the path as written, and the schedule of every such node is
// refused, and the node with it.
func TestARelativeStorePathNamesOneBackupDirectory(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	started, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(started, "backups", "node-0")
	if got, err := backupsDir(&b, "node-0"); err != nil || got != want {
		t.Errorf("a store at %s has its backups under %q (%v), want %s", b.Store.Path, got, err, want)
	}
}

// A START SIZES THIS NODE AS IF ITS OWN BACKUPS WERE FREE SPACE, which they are as
// the disk fills. nats-server, left to derive its own limit, counts them as used:
// a smaller limit at every start, and once it is under what the streams have
// reserved, no new stream at all.
//
// Each file here is a tebibyte with nothing in it, so what a case finds rests on
// that and not on what the machine has free. (On one with 256 GiB free the logs'
// ceilings alone cannot tell.)
//
// Mutations: leave the backups out of the broker's limit, of the logs' free space
// or of the cache's, or the whole copies out of the bucket's; count another node's, or those no schedule gives up; leave
// out what the broker itself stores, or what it keeps of whole copies.
func TestANodeIsSizedAsIfItsOwnBackupsWereFree(t *testing.T) {
	t.Parallel()
	const tib = int64(1) << 40
	taken := time.Date(2026, 3, 11, 12, 0, 0, 0, time.UTC).Format(backupschedule.Layout)
	file := func(t *testing.T, size int64, path ...string) {
		t.Helper()
		at := filepath.Join(path...)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(at, size); err != nil {
			t.Fatal(err)
		}
	}
	node := func(t *testing.T) (*config.Bootstrap, string) {
		t.Helper()
		b, dir := config.DefaultBootstrap(), t.TempDir()
		b.Node.ID, b.Store.Path = "node-0", filepath.Join(dir, "crewlet.db")
		// NOT MADE YET, as a restore onto an emptied node finds it.
		b.Stream.StoreDir = filepath.Join(dir, "stream")
		return &b, filepath.Join(dir, "backups")
	}
	for name, tc := range map[string]struct {
		set  func(t *testing.T, b *config.Bootstrap, backups string)
		want int64
	}{
		"a node with none": {func(*testing.T, *config.Bootstrap, string) {}, 0},
		"another node's": {func(t *testing.T, _ *config.Bootstrap, backups string) {
			file(t, tib, backups, "node-1", taken, "store.db")
		}, 0},
		"a schedule switched off": {func(t *testing.T, b *config.Bootstrap, backups string) {
			off := false
			b.Backup.Enabled = &off
			file(t, tib, backups, "node-0", taken, "store.db")
		}, 0},
		"a limit somebody wrote": {func(t *testing.T, b *config.Bootstrap, backups string) {
			b.Stream.StoreMaxBytes = 8 << 30
			file(t, tib, backups, "node-0", taken, "store.db")
		}, 8 << 30},
		"a broker somewhere else": {func(t *testing.T, b *config.Bootstrap, backups string) {
			b.Stream.URL = "nats://nats.example.com:4222"
			file(t, tib, backups, "node-0", taken, "store.db")
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, backups := node(t)
			tc.set(t, b, backups)
			if got := brokerLimit(t.Context(), b); got != tc.want {
				t.Errorf("the broker is told %d bytes, want %d", got, tc.want)
			}
		})
	}
	t.Run("its own", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		b, backups := node(t)
		file(t, tib, backups, "node-0", taken, "store.db")
		if got := brokerLimit(ctx, b); got < tib/4*3 {
			t.Errorf("a tebibyte of backups leaves the broker %d bytes, want three quarters of it at least", got)
		}
		cfg, err := streamConfig(ctx, b)
		if err != nil || cfg.StoreMaxBytes < tib/4*3 {
			t.Errorf("the broker is started with a limit of %d (%v)", cfg.StoreMaxBytes, err)
		}
		ceilings, err := ceilingsFor(ctx, sizingHost{unread: errors.New("no responders")}, b)
		if got := ceilings[trackerName].Bytes; err != nil || got != config.DerivedLogMaxBytesCeiling {
			t.Errorf("the mutation log is given %d bytes (%v), want the most a node derives, %d",
				got, err, config.DerivedLogMaxBytesCeiling)
		}
		e := &Engine{boot: b}
		if got, kept := e.cacheVolume(ctx).givesWay(b.Stream.StoreDir); got != tib || kept != 0 {
			t.Errorf("the git cache is told of %d bytes of backups and %d of whole copies, want %d and none", got, kept, tib)
		}
	})
	t.Run("what its broker keeps of whole copies", func(t *testing.T) {
		t.Parallel()
		b, _ := node(t)
		file(t, tib, b.Stream.StoreDir, "last-whole", "S", "msgs", "1.blk")
		file(t, 1, b.Stream.StoreDir, "jetstream", "$G", "streams", "S", "msgs", "2.blk")
		if err := os.Link(filepath.Join(b.Stream.StoreDir, "jetstream", "$G", "streams", "S", "msgs", "2.blk"),
			filepath.Join(b.Stream.StoreDir, "last-whole", "S", "msgs", "2.blk")); err != nil {
			t.Fatal(err)
		}
		if got := brokerLimit(t.Context(), b); got < tib/4*3 {
			t.Errorf("a tebibyte that the broker is done with leaves it %d bytes, want three quarters of it at least", got)
		}
		if got := (&Engine{boot: b, backends: &Backends{}}).newBucketTakes(t.Context()); got < tib/16*3 {
			t.Errorf("a bucket that files go into again is given %d bytes, want a quarter of what the broker has at least", got)
		}
		if backups, kept := (&Engine{boot: b}).cacheVolume(t.Context()).givesWay(b.Stream.StoreDir); backups != 0 || kept != tib {
			t.Errorf("the git cache is told of %d bytes of backups and %d of whole copies, want none and %d", backups, kept, tib)
		}
	})
	t.Run("what the broker stores", func(t *testing.T) {
		t.Parallel()
		b, backups := node(t)
		file(t, 1, backups, "node-0", taken, "store.db")
		file(t, tib, b.Stream.StoreDir, "jetstream", "1.blk")
		if got := brokerLimit(t.Context(), b); got < tib/4*3 {
			t.Errorf("a broker storing a tebibyte beside a backup is given %d bytes, want room for it "+
				"as nats-server gives itself", got)
		}
	})
}

// A SCHEDULED BACKUP LEAVES ROOM WHERE THE NODE'S BOXES ARE NOW, never where they
// were as it started: an apply brings the cells up, or moves them.
//
// Mutation: read the manager once, as the service is built, and a node whose
// company came with a later revision leaves its boxes nothing.
func TestABackupAsksWhereTheBoxesAreNow(t *testing.T) {
	t.Parallel()
	e := sandboxNode(t, nil)
	opts, err := e.backupOptions()
	if err != nil {
		t.Fatal(err)
	}
	if dir, wants := opts.Boxes(); dir != "" || wants != 0 {
		t.Fatalf("a node with no cell wants %d bytes under %q for a new box", wants, dir)
	}
	applyOK(t, e, sandboxWithModelDoc)
	root := t.TempDir()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: local},
		Runners:   sandboxRunners(),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.sandbox.Load().coordinator.SetManager(manager)
	if dir, wants := opts.Boxes(); dir != root || wants <= 0 {
		t.Errorf("a new box wants %d bytes under %q, want some under %s", wants, dir, root)
	}
}
