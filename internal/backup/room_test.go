package backup_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// plenty is a disk no backup here comes near filling.
const plenty int64 = 1 << 40

// roomy is a service over db whose disks a case states: whether the backup's is
// the one the node keeps its own files on, and what it has free.
func roomy(t *testing.T, db *store.DB, nc *nats.Conn, objs *backup.Objects, shared bool,
	free func() int64) (*backup.Service, *watchedHolds) {

	t.Helper()
	fleet := memory.NewFleet()
	held := &watchedHolds{HoldRegister: fleet}
	opts := backup.Options{Store: db, Estate: backup.HoldsReplicated, NodeID: "node-0", Holds: held,
		Backups: fleet, Objects: objs, Now: func() time.Time { return clock }}
	if nc != nil {
		opts.Conn, opts.API, opts.Timing, opts.Register = nc, jsapi.Embedded(), soloTiming, fleet
	}
	s := build(t, opts)
	backup.SetSameVolume(s, func(string, string) bool { return shared })
	backup.SetVolumeFree(s, func(string) (int64, error) { return free(), nil })
	return s, held
}

// filesOf is what db's two files take on disk now.
func filesOf(t *testing.T, db *store.DB) int64 {
	t.Helper()
	replicated, err := db.ReplicatedDB()
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, path := range []string{db.Path(), replicated.Path()} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	return total
}

// refusedFor takes a backup into dir, which has to be refused for want of room
// with nothing of it left, and answers the refusal.
func refusedFor(t *testing.T, s *backup.Service, dir string) *backup.NoRoomError {
	t.Helper()
	_, err := s.Take(t.Context(), dir)
	var short *backup.NoRoomError
	if !errors.As(err, &short) {
		t.Fatalf("a backup with no room for it answered %v, want a NoRoomError", err)
	}
	if _, statErr := os.Stat(dir); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a backup with no room for it left %s behind (%v)", dir, statErr)
	}
	return short
}

// A BACKUP THAT CANNOT FIT IS REFUSED BEFORE IT BEGINS: a byte short of what it
// needs it pins nothing, copies nothing and leaves no directory, and says how
// much it needs and what there is; with exactly that much it runs.
//
// WHAT IT NEEDS DEPENDS ON WHOSE DISK IT IS. On one the node keeps its own files
// on, a gibibyte stays free besides: a full one stops the node, not the backup.
//
// Mutation: drop the reserve and the second row runs a byte short; reserve it on
// every disk and the first is refused with room.
func TestABackupThatCannotFitIsRefusedBeforeItBegins(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		shared bool
		leaves int64
	}{
		"a disk of its own":                      {false, 0},
		"a disk the node keeps its own files on": {true, backup.NodeReserve},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openStore(t)
			seedCursor(t, db, "CREWLET_TRACKER_LOG", 1, 41)
			needs := filesOf(t, db) + c.leaves
			free := needs - 1
			s, held := roomy(t, db, nil, nil, c.shared, func() int64 { return free })
			dir := filepath.Join(t.TempDir(), "b")
			short := refusedFor(t, s, dir)
			if short.Needs != needs || short.Leaves != c.leaves || short.Free != free || short.Database != "" {
				t.Errorf("refused as %+v, want %d needed, %d of it left free, and %d there",
					short, needs, c.leaves, free)
			}
			if len(held.put) != 0 {
				t.Errorf("a backup refused for room pinned the log %d time(s) first", len(held.put))
			}
			free = needs
			if _, err := s.Take(t.Context(), dir); err != nil {
				t.Fatalf("a backup with exactly the room it needs was refused: %v", err)
			}
		})
	}
}

// THE NODE'S OWN SCHEDULE LEAVES ITS DISK WHAT THE DISK ALARM ASKS FOR, a
// quarter more than its databases take, beside the gibibyte everybody leaves:
// nobody chose that backup's moment, so it never raises `volume_low`. On a disk
// of its own it leaves nothing, like any other.
//
// Mutation: weigh it as somebody's own and the first refusal is a backup.
func TestAScheduledBackupLeavesWhatTheDiskAlarmAsksFor(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	seedCursor(t, db, "CREWLET_TRACKER_LOG", 1, 41)
	files := filesOf(t, db)
	leaves := backup.NodeReserve + int64(math.Ceil(statelog.VolumeClearFactor*float64(files)))
	free, shared := files+leaves-1, true
	s, _ := roomy(t, db, nil, nil, true, func() int64 { return free })
	backup.SetSameVolume(s, func(string, string) bool { return shared })
	root := t.TempDir()

	var short *backup.NoRoomError
	_, err := s.TakeScheduled(t.Context(), filepath.Join(root, "a"))
	if !errors.As(err, &short) || short.Leaves != leaves || short.Needs != files+leaves {
		t.Fatalf("a byte short, a scheduled backup answered %v (%+v), want one needing %d and leaving %d",
			err, short, files+leaves, leaves)
	}
	want := backup.Room{Free: free, Leaves: leaves, Reserve: backup.NodeReserve}
	if room, err := s.Room(root); err != nil || room != want {
		t.Errorf("the disk weighs %+v (%v), want %+v", room, err, want)
	}
	if wants, err := s.Wants(root); err != nil || wants != short.Needs {
		t.Errorf("the next one is said to want %d (%v), and is refused for %d", wants, err, short.Needs)
	}
	if _, err := s.Take(t.Context(), filepath.Join(root, "b")); err != nil {
		t.Errorf("a backup somebody asked for was held to the schedule's room: %v", err)
	}

	shared = false
	if room, err := s.Room(root); err != nil || room != (backup.Room{Free: free}) {
		t.Errorf("a disk of the backups' own weighs %+v (%v), want nothing left alone", room, err)
	}
	free = filesOf(t, db)
	if _, err := s.TakeScheduled(t.Context(), filepath.Join(root, "c")); err != nil {
		t.Errorf("a scheduled backup that fits a disk of its own was refused: %v", err)
	}
}

// A NEW BOX'S ROOM IS LEFT TOO on the disk this node makes its boxes on, since a
// build fills it within minutes of a turn's start: the larger of it and the disk
// alarm's, never both, and nothing where the boxes are elsewhere. It is no part of
// what the node cannot go on writing without.
//
// Mutations: never ask where the boxes are, and a disk that has them leaves them
// nothing; add the two rooms up, and one with both leaves too much.
func TestAScheduledBackupLeavesANewBoxItsRoom(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files := filesOf(t, db)
	alarm := int64(math.Ceil(statelog.VolumeClearFactor * float64(files)))
	const reserve = backup.NodeReserve
	for name, c := range map[string]struct {
		node, boxes bool // on the backups' disk
		wants       int64
		room        backup.Room
	}{
		"a box wants more than the alarm": {true, true, alarm + 1, backup.Room{Leaves: reserve + alarm + 1, Reserve: reserve}},
		"the alarm asks for more":         {true, true, alarm - 1, backup.Room{Leaves: reserve + alarm, Reserve: reserve}},
		"the boxes are elsewhere":         {true, false, alarm + 1, backup.Room{Leaves: reserve + alarm, Reserve: reserve}},
		"only the boxes are there":        {false, true, alarm + 1, backup.Room{Leaves: reserve + alarm + 1}},
		"a node that makes no boxes":      {false, true, 0, backup.Room{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := build(t, backup.Options{Store: db, Estate: backup.HoldsReplicated, NodeID: "node-0",
				Holds: memory.NewFleet(), Backups: memory.NewFleet(), Now: func() time.Time { return clock },
				Boxes: func() (string, int64) { return "/boxes", c.wants }})
			backup.SetVolumeFree(s, func(string) (int64, error) { return 0, nil })
			backup.SetSameVolume(s, func(_, at string) bool {
				if at == "/boxes" {
					return c.boxes
				}
				return c.node
			})
			if room, err := s.Room(t.TempDir()); err != nil || room != c.room {
				t.Errorf("the disk weighs %+v (%v), want %+v", room, err, c.room)
			}
		})
	}
}

// A STREAM IS WEIGHED AS ITS LAST SNAPSHOT SHRANK, never at the size it stores:
// the broker compresses what it sends, by a rate only a snapshot shows. So a
// first backup counts no stream, and runs where the databases alone fit; the
// next counts each at its last snapshot's rate; and one deleted since counts
// nothing.
//
// Mutation: count a stream at what it stores and the first backup is refused;
// ignore the last one's manifest and the second runs without the room, or is said to want
// less than it is refused for.
func TestAStreamIsWeighedAsItsLastSnapshotShrank(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	js := backup.SetupClient(t, nc)
	for _, name := range []string{"CREWLET_AGENT", "CREWLET_GONE"} {
		if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: name,
			Subjects: []string{name}, Storage: jetstream.FileStorage}); err != nil {
			t.Fatal(err)
		}
		if _, err := js.Publish(t.Context(), name, []byte(strings.Repeat("a line that repeats. ", 5000))); err != nil {
			t.Fatal(err)
		}
	}
	db := openStore(t)
	free := filesOf(t, db)
	s, _ := roomy(t, db, nc, nil, false, func() int64 { return free })
	root := t.TempDir()
	first, err := s.Take(t.Context(), filepath.Join(root, "first"))
	if err != nil {
		t.Fatalf("a first backup, whose streams nothing has measured, was refused: %v", err)
	}
	var agent, all int64
	for _, a := range first.Streams {
		all += a.Bytes
		if a.Name == "CREWLET_AGENT" {
			agent = a.Bytes
		}
	}
	stream, err := js.Stream(t.Context(), "CREWLET_AGENT")
	if err != nil {
		t.Fatal(err)
	}
	if stored := int64(stream.CachedInfo().State.Bytes); agent == 0 || agent >= stored/2 {
		t.Fatalf("the snapshot of %d stored bytes took %d, so this case tells no rate apart", stored, agent)
	}

	free = filesOf(t, db) + all - 1
	if short := refusedFor(t, s, filepath.Join(root, "second")); short.Needs != free+1 {
		t.Errorf("the second backup needs %d, want the files and the last snapshots: %d", short.Needs, free+1)
	}
	if wants, err := s.Wants(root); err != nil || wants != free+1 {
		t.Errorf("it is said to want %d (%v), want %d", wants, err, free+1)
	}
	if err := js.DeleteStream(t.Context(), "CREWLET_GONE"); err != nil {
		t.Fatal(err)
	}
	free = filesOf(t, db) + agent - 1
	if short := refusedFor(t, s, filepath.Join(root, "third")); short.Needs != free+1 {
		t.Errorf("with a stream deleted the backup needs %d, want %d", short.Needs, free+1)
	}
	free++
	if _, err := s.Take(t.Context(), filepath.Join(root, "fourth")); err != nil {
		t.Errorf("a backup with exactly the room its files and stream need was refused: %v", err)
	}
}

// A BUCKET THAT THE FILES HAVE LEFT IS IN NO BACKUP. Each file is copied by itself then, from wherever it is, and a
// restore would bring the bucket back for nobody: it takes its whole reservation of the broker, and a sealed one refuses
// the files that are put into it. Nor does a backup wait for the room that it took in the last.
//
// Mutations: copy it all the same; leave it out while every file is in it; weigh it.
func TestABucketThatTheFilesHaveLeftIsInNoBackup(t *testing.T) {
	t.Parallel()
	db, nc := openStore(t), embeddedNATS(t)
	trackerLog(t, nc)
	appendBarriers(t, nc, 2)
	seedStream(t, nc, "OBJ_files", "objects.>", 200)
	ridden, free := "OBJ_files", plenty
	files, _ := filesStore(t)
	s, _ := roomy(t, db, nc, &backup.Objects{Open: files.Open, Bucket: "OBJ_files",
		Stream: func() (string, func(context.Context) error) { return rides(ridden)() }}, false, func() int64 { return free })
	root := t.TempDir()
	has := func(name string, want ...string) (bytes int64) {
		t.Helper()
		manifest, err := s.Take(t.Context(), filepath.Join(root, name))
		if err != nil {
			t.Fatalf("the %s backup: %v", name, err)
		}
		var streams []string
		for _, a := range manifest.Streams {
			if streams = append(streams, a.Name); a.Name != "OBJ_files" {
				bytes += a.Bytes
			}
		}
		if !slices.Equal(streams, want) {
			t.Errorf("the %s backup has %v, want %v", name, streams, want)
		}
		return bytes
	}

	others := has("first", trackerLogStream, "OBJ_files")
	ridden, free = "", filesOf(t, db)+others
	has("second", trackerLogStream)
}

// ONLY THE FILES A BACKUP CANNOT LINK FROM THE LAST ONE ARE WEIGHED (`s3`), each
// at its row's size, and by looking rather than by comparing the two totals: a
// file replaced by another as large leaves the total where it was and still has
// to be written. Where nothing can be linked, every file is weighed.
//
// Mutation: compare totals and the replacement is not weighed; skip the probe
// and the last row is refused nothing.
func TestOnlyFilesTheLastBackupLacksAreWeighed(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, _ := filesStore(t)
	kept, replaced, fresh := strings.Repeat("k", 3000), strings.Repeat("r", 5000), strings.Repeat("f", 5000)
	held := upload(t, files, kept, replaced, fresh)
	filesNaming(t, db, held[0], held[1])
	free := plenty
	s, _ := roomy(t, db, nil, &backup.Objects{Open: files.Open}, false, func() int64 { return free })
	root := t.TempDir()
	first := filepath.Join(root, "first")

	// THE FIRST has every file to write.
	free = filesOf(t, db) + 8000 - 1
	if short := refusedFor(t, s, first); short.Needs != free+1 {
		t.Errorf("the first backup needs %d, want %d with both files", short.Needs, free+1)
	}
	free++
	if _, err := s.Take(t.Context(), first); err != nil {
		t.Fatal(err)
	}

	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		o := held[2].object
		_, err := tx.ExecContext(t.Context(), `UPDATE tracker_files SET hash = ?, size = ?, object = ?
			WHERE id = 'ENG.1'`, string(o.Hash), o.Size, o.Key.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	free = filesOf(t, db) + 5000 - 1
	if short := refusedFor(t, s, filepath.Join(root, "second")); short.Needs != free+1 {
		t.Errorf("with one file replaced the backup needs %d, want %d", short.Needs, free+1)
	}

	// AN INDEX THAT CANNOT BE LINKED stands for a last backup on another
	// filesystem.
	if err := os.Remove(filepath.Join(first, "objects", backup.ObjectIndexName)); err != nil {
		t.Fatal(err)
	}
	if short := refusedFor(t, s, filepath.Join(root, "third")); short.Needs != filesOf(t, db)+8000 {
		t.Errorf("with nothing to link the backup needs %d, want both files: %d", short.Needs,
			filesOf(t, db)+8000)
	}
}

// A BACKUP NEVER TAKES THE LAST GIBIBYTE OF A DISK THE NODE WRITES TO. What it
// writes past what could be weighed is seen as it is written: it stops, removes
// what it wrote, since that is the room the node is short of, and lets the log
// go. The same directory then takes the backup once there is room.
//
// Mutation: let a write through unread and the backup completes; keep what it
// wrote and the directory is still there.
func TestABackupNeverTakesTheLastOfTheNodesDisk(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		part string // what is written when the disk runs short
		file bool
	}{
		"writing a stream": {"streams", false},
		"writing a file":   {"objects", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openStore(t)
			seedCursor(t, db, "CREWLET_TRACKER_LOG", 1, 0)
			var nc *nats.Conn
			var objs *backup.Objects
			if c.file {
				files, _ := filesStore(t)
				filesNaming(t, db, upload(t, files, "a file")...)
				objs = &backup.Objects{Open: files.Open}
			} else {
				nc = embeddedNATS(t)
				seedStream(t, nc, "CREWLET_AGENT", "crewlet.agent.a", 5)
			}
			dir := filepath.Join(t.TempDir(), "b")
			full := true
			s, held := roomy(t, db, nc, objs, true, func() int64 {
				if _, err := os.Stat(filepath.Join(dir, c.part)); err == nil && full {
					return backup.NodeReserve - 1
				}
				return plenty
			})
			short := refusedFor(t, s, dir)
			if short.Needs != 0 || short.Free != plenty || short.Leaves != backup.NodeReserve {
				t.Errorf("stopped as %+v, want what was free when it began and no need it never measured", short)
			}
			if len(held.put) == 0 || held.released != 1 {
				t.Errorf("a stopped backup pinned the log %d time(s) and let it go %d", len(held.put), held.released)
			}
			full = false
			if _, err := s.Take(t.Context(), dir); err != nil {
				t.Fatalf("the directory a stopped backup cleared took no other: %v", err)
			}
		})
	}
}

// A DISK OF THE BACKUP'S OWN MAY BE FILLED: nothing of the node's is on it, so a
// backup that fits runs however little it leaves.
//
// Mutation: hold every disk to the node's reserve and it is stopped.
func TestADiskOfTheBackupsOwnMayBeFilled(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, _ := filesStore(t)
	filesNaming(t, db, upload(t, files, "a file")...)
	dir := filepath.Join(t.TempDir(), "b")
	s, _ := roomy(t, db, nil, &backup.Objects{Open: files.Open}, false, func() int64 {
		if _, err := os.Stat(filepath.Join(dir, "objects")); err == nil {
			return 1
		}
		return plenty
	})
	if _, err := s.Take(t.Context(), dir); err != nil {
		t.Fatalf("a backup filling a disk of its own was stopped: %v", err)
	}
}

// ONLY THE BACKUP'S OWN EMPTY DIRECTORY GOES. One the operator made stays when
// a backup into it is refused; and one holding part of a failed backup stays,
// since what is in it is evidence.
//
// Mutation: remove the directory whoever made it, and the first is gone.
func TestAFailedBackupRemovesOnlyAnEmptyDirectoryItMade(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, _ := filesStore(t)
	filesNaming(t, db, upload(t, files, "a file")...)
	free := int64(0)
	s, _ := roomy(t, db, nil, &backup.Objects{Open: func(context.Context, objstore.Object) (io.ReadCloser, error) {
		return nil, errors.New("the store is away")
	}}, false, func() int64 { return free })
	mine := t.TempDir()
	if _, err := s.Take(t.Context(), mine); err == nil {
		t.Fatal("a backup with no room was taken")
	}
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("a directory the operator made is gone after a refused backup: %v", err)
	}
	free = plenty
	part := filepath.Join(t.TempDir(), "b")
	if _, err := s.Take(t.Context(), part); !errors.Is(err, backup.ErrObjectsUnreachable) {
		t.Fatalf("Take = %v, want the unreachable store's refusal", err)
	}
	if entries, err := os.ReadDir(part); err != nil || len(entries) == 0 {
		t.Errorf("the part of a failed backup is gone (%d entries, %v)", len(entries), err)
	}
}
