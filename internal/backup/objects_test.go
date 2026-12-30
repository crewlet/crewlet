package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/store"
)

// stored is an object in a test's store: what a row names, and its bytes.
type stored struct {
	object objstore.Object
	data   []byte
}

// filesStore is an object store over the in-memory twin, its keys minted at
// the backup suite's clock.
func filesStore(t *testing.T) (*objstore.Store, *memobj.Backend) {
	t.Helper()
	backend := memobj.New()
	s, err := objstore.NewStoreAt(backend, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	return s, backend
}

// upload puts each body into s as an object of its own.
func upload(t *testing.T, s *objstore.Store, bodies ...string) []stored {
	t.Helper()
	var out []stored
	for _, body := range bodies {
		o, err := s.Put(t.Context(), bytes.NewReader([]byte(body)), 1<<20, objstore.PutMeta{})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, stored{object: o, data: []byte(body)})
	}
	return out
}

// filesNaming puts one file row per object straight into the replicated
// estate, as the applier would have — `ENG/file-<i>` naming the i-th — and a
// removed row naming none, which no backup may count.
func filesNaming(t *testing.T, db *store.DB, objects ...stored) {
	t.Helper()
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for i, o := range objects {
			if _, err := tx.ExecContext(t.Context(), `INSERT INTO tracker_files
				(id, project_key, path, hash, size, object, created_at, updated_at, version, document)
				VALUES (?, 'ENG', ?, ?, ?, ?, 0, 0, 1, x'7b7d')`,
				fmt.Sprintf("ENG.%d", i), fmt.Sprintf("file-%d", i), string(o.object.Hash),
				o.object.Size, o.object.Key.String()); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(t.Context(), `INSERT INTO tracker_files
			(id, project_key, path, hash, size, object, created_at, updated_at, removed_at, version, document)
			VALUES ('ENG.gone', 'ENG', 'gone', '', 0, NULL, 0, 0, 1, 2, x'7b7d')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// retiredRefs, derivedRefs and expendableRefs declare test_retired_objects,
// test_derived_objects and test_expendable_objects, tables [naming] writes: one
// row per object, which keeps the object from the collector and names nothing
// the company is owed — a replaced object, one the engine builds again, or one
// a reader goes on without (ADR-0081). No migration creates any of them, so
// none is ever in references.All; a case hands one to
// the backup through [backup.SetReferenceTables].
var (
	retiredRefs = objstore.ReferenceTable{Domain: "tracker", Table: "test_retired_objects",
		Key: "object", Hash: "hash", Size: "size", Owner: []string{"owner"}, Standing: objstore.Retired}
	derivedRefs = objstore.ReferenceTable{Domain: "tracker", Table: "test_derived_objects",
		Key: "object", Hash: "hash", Size: "size", Owner: []string{"owner"}, Standing: objstore.Derived}
	expendableRefs = objstore.ReferenceTable{Domain: "tracker", Table: "test_expendable_objects",
		Key: "object", Hash: "hash", Size: "size", Owner: []string{"owner"}, Standing: objstore.Expendable}
)

// naming creates ref's table in the replicated estate, indexed on its key as
// the references gate requires of a declared table, and writes one row per
// object, owned by `<standing>-<i>`.
func naming(t *testing.T, db *store.DB, ref objstore.ReferenceTable, objects ...stored) {
	t.Helper()
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE ` + ref.Table + ` (object TEXT, hash TEXT NOT NULL,
				size INTEGER NOT NULL, owner TEXT NOT NULL)`,
			`CREATE INDEX ` + ref.Table + `_object_idx ON ` + ref.Table + ` (object)`,
		} {
			if _, err := tx.ExecContext(t.Context(), stmt); err != nil {
				return err
			}
		}
		for i, o := range objects {
			if _, err := tx.ExecContext(t.Context(), `INSERT INTO `+ref.Table+`
				(object, hash, size, owner) VALUES (?, ?, ?, ?)`,
				o.object.Key.String(), string(o.object.Hash), o.object.Size,
				fmt.Sprintf("%s-%d", ref.Standing, i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A BACKUP CARRIES NO RETIRED REFERENCE (ADR-0081). A retired row keeps a
// replaced object from the collector for a grace and names nothing the company
// is owed, so the backup neither copies it nor asks after it nor records it
// lost — on S3, a GET per retired object per backup for bytes no restore wants;
// on the broker's bucket, a retired object the store already let go of
// reported as a lost file. The copy's retired rows restore without their
// objects, which nothing owes them.
func TestABackupCarriesNoRetiredReference(t *testing.T) {
	t.Parallel()
	carriesNoObjectOf(t, retiredRefs)
}

// A BACKUP CARRIES NO DERIVED OBJECT (ADR-0081). A derived row names an object
// the engine can build again from what the company is owed, so the backup
// neither copies it, asks after it nor records it lost — on S3, a GET per
// derived object per backup for bytes a restore can do without, and every
// backup that much larger; on the broker's bucket, an object the engine
// rebuilds reported as a lost file. The copy's derived rows restore without
// their objects, which the engine builds again.
func TestABackupCarriesNoDerivedObject(t *testing.T) {
	t.Parallel()
	carriesNoObjectOf(t, derivedRefs)
}

// A BACKUP CARRIES NO EXPENDABLE OBJECT (ADR-0081). An expendable row names an
// object a reader goes on without — a box sealed for a conversation's next
// turn, gigabytes a restore would only start in a new box without — so the
// backup neither copies it, asks after it nor records it lost.
func TestABackupCarriesNoExpendableObject(t *testing.T) {
	t.Parallel()
	carriesNoObjectOf(t, expendableRefs)
}

// carriesNoObjectOf backs up a copy naming one live file and two objects only
// unowed's rows name — one the store holds, one it has lost — on both object
// backends, and holds the backup to carrying, counting and asking after the
// live file alone.
func carriesNoObjectOf(t *testing.T, unowed objstore.ReferenceTable) {
	t.Helper()
	fixture := func(t *testing.T) (*store.DB, *objstore.Store, []stored) {
		t.Helper()
		db := openStore(t)
		files, _ := filesStore(t)
		held := upload(t, files, "a live file", "an object only a "+string(unowed.Standing)+" row names",
			"an object only a "+string(unowed.Standing)+" row names, which the store has lost")
		filesNaming(t, db, held[0])
		naming(t, db, unowed, held[1], held[2])
		if err := files.Delete(t.Context(), held[2].object.Key); err != nil {
			t.Fatal(err)
		}
		return db, files, held
	}
	declared := append(slices.Clone(references.All), unowed)

	t.Run("copied", func(t *testing.T) {
		t.Parallel()
		db, files, held := fixture(t)
		fleet := memory.NewFleet()
		svc := build(t, backup.Options{
			Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
			Now: func() time.Time { return clock },
			Objects: &backup.Objects{Open: func(ctx context.Context, o objstore.Object) (io.ReadCloser, error) {
				if o.Key != held[0].object.Key {
					t.Errorf("the backup read %s, which only a %s row names", o.Key, unowed.Standing)
				}
				return files.Open(ctx, o)
			}},
		})
		backup.SetReferenceTables(svc, declared)
		dir := filepath.Join(t.TempDir(), "with-"+string(unowed.Standing))
		manifest, err := svc.Take(t.Context(), dir)
		if err != nil {
			t.Fatalf("Take: %v", err)
		}
		o := manifest.Objects
		if o == nil || o.Objects != 1 || o.Bytes != int64(len("a live file")) || len(o.Lost) != 0 {
			t.Fatalf("manifest objects = %+v, want the live file alone carried and nothing lost", o)
		}
		entries, err := os.ReadDir(filepath.Join(dir, o.Dir, "files"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != held[0].object.Key.String() {
			t.Fatalf("the object directory holds %v, want the live file's object alone", entries)
		}
		restoresWhole(t, filepath.Join(dir, o.Dir), held[:1])
	})

	t.Run("in a stream", func(t *testing.T) {
		t.Parallel()
		db, files, held := fixture(t)
		fleet := memory.NewFleet()
		svc := build(t, backup.Options{
			Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
			Now: func() time.Time { return clock },
			Objects: &backup.Objects{Stream: rides("OBJ_crewlet_files"),
				Stat: func(ctx context.Context, k objstore.Key) (objstore.Info, error) {
					if k != held[0].object.Key {
						t.Errorf("the backup asked after %s, which only a %s row names", k, unowed.Standing)
					}
					return files.Stat(ctx, k)
				},
				Open: func(context.Context, objstore.Object) (io.ReadCloser, error) {
					t.Error("an object was read although the stream snapshot carries it")
					return nil, errors.New("not expected")
				}},
		})
		backup.SetReferenceTables(svc, declared)
		dir := filepath.Join(t.TempDir(), "in-stream-with-"+string(unowed.Standing))
		manifest, err := svc.Take(t.Context(), dir)
		if err != nil {
			t.Fatalf("Take: %v", err)
		}
		o := manifest.Objects
		if o == nil || o.Stream != "OBJ_crewlet_files" || o.Objects != 1 || len(o.Lost) != 0 {
			t.Fatalf("manifest objects = %+v, want the live file alone counted and nothing lost", o)
		}
		if _, err := os.Stat(filepath.Join(dir, "objects")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("an object directory was written beside a stream that carries the objects")
		}
	})
}

// A DECLARATION THAT STATES NO STANDING REFUSES THE BACKUP (ADR-0081). Sorted
// as though it were retired, a live table's objects would be left out of the
// backup with nothing failing — the very default a standing has none of — so
// every declaration the backup is handed is validated before any is left out,
// as the collector validates every one at boot. A standing nobody defined is
// refused for the same reason.
func TestABackupRefusesADeclarationThatStatesNoStanding(t *testing.T) {
	t.Parallel()
	for name, standing := range map[string]objstore.Standing{
		"none":    "",
		"unknown": "live",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openStore(t)
			files, _ := filesStore(t)
			held := upload(t, files, "a live file", "an object only the undeclared table names")
			filesNaming(t, db, held[0])
			naming(t, db, retiredRefs, held[1])
			undeclared := retiredRefs
			undeclared.Standing = standing
			fleet := memory.NewFleet()
			svc := build(t, backup.Options{
				Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
				Now:     func() time.Time { return clock },
				Objects: &backup.Objects{Open: files.Open},
			})
			backup.SetReferenceTables(svc, append(slices.Clone(references.All), undeclared))
			dir := filepath.Join(t.TempDir(), "undeclared")
			if _, err := svc.Take(t.Context(), dir); err == nil ||
				!strings.Contains(err.Error(), "Standing") ||
				!strings.Contains(err.Error(), undeclared.Table) {
				t.Fatalf("Take = %v; want it refused for %s's standing", err, undeclared.Table)
			}
			if _, err := os.Stat(filepath.Join(dir, backup.ManifestName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused backup wrote its manifest (stat: %v)", err)
			}
		})
	}
}

// counting wraps s's Open, counting every object it is asked for.
func counting(s *objstore.Store, n *atomic.Int32) func(context.Context, objstore.Object) (io.ReadCloser, error) {
	return func(ctx context.Context, o objstore.Object) (io.ReadCloser, error) {
		n.Add(1)
		return s.Open(ctx, o)
	}
}

// A BACKUP CARRIES EVERY OBJECT THE STORE COPY NAMES, each under the name the
// store keeps it under — the key layout an S3 backend's bucket has, so a
// restore is one sync of the directory — verified against the row that names
// it, and says how many.
func TestABackupCarriesTheObjectsItsCopyNames(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, _ := filesStore(t)
	held := upload(t, files, "one file", "another file")
	filesNaming(t, db, held...)
	fleet := memory.NewFleet()
	svc := build(t, backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
		Now:     func() time.Time { return clock },
		Objects: &backup.Objects{Open: files.Open},
	})
	dir := filepath.Join(t.TempDir(), "with-files")
	manifest, err := svc.Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	if manifest.Objects == nil || manifest.Objects.Objects != 2 || len(manifest.Objects.Lost) != 0 ||
		manifest.Objects.Bytes != int64(len("one file")+len("another file")) {
		t.Fatalf("manifest objects = %+v", manifest.Objects)
	}
	restoresWhole(t, filepath.Join(dir, manifest.Objects.Dir), held)
}

// AN OBJECT WHOSE BYTES ARE NOT THE ROW'S IS RECORDED LOST AND NOT CARRIED: the
// store's read ends short of the object rather than handing over its last
// byte, and the backup leaves no file under the object's name — a restore
// that synced a damaged copy back would overwrite nothing better, but it would
// certify bytes the row says are wrong.
func TestABackupDoesNotCarryBytesThatAreNotTheRows(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, backend := filesStore(t)
	held := upload(t, files, "intact", "this one rots")
	backend.Corrupt(held[1].object.Key.Name(), []byte("this one rot!"))
	filesNaming(t, db, held...)
	fleet := memory.NewFleet()
	svc := build(t, backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
		Now:     func() time.Time { return clock },
		Objects: &backup.Objects{Open: files.Open},
	})
	dir := filepath.Join(t.TempDir(), "with-a-damaged-file")
	manifest, err := svc.Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	o := manifest.Objects
	if o == nil || o.Objects != 1 || len(o.Lost) != 1 || o.Lost[0].Object != held[1].object.Key ||
		o.Lost[0].NamedBy != "ENG/file-1" {
		t.Fatalf("manifest objects = %+v, want the damaged file named lost", o)
	}
	entries, err := os.ReadDir(filepath.Join(dir, o.Dir, "files"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != held[0].object.Key.String() {
		t.Fatalf("the object directory holds %v, want the intact object alone — no "+
			"damaged copy, no partial file", entries)
	}
	restoresWhole(t, filepath.Join(dir, o.Dir), held[:1])
}

// A BACKUP WHOSE OBJECTS LIVE IN A STREAM IT SNAPSHOTS COPIES NONE BESIDE IT:
// the NATS backend's bucket is a stream, and its snapshot is the copy. What it
// does instead is ASK THE STORE for every object the copy names once the
// snapshot is taken, recording what the store does not hold — or holds as
// other bytes — as lost: a NATS backup used to count the references and check
// none of them, so an object the collector deleted before the snapshot was
// simply absent from it, and the manifest said nothing. A name the store
// holds no readable object under is lost too: the store answers it as corrupt,
// definitely, and refusing the backup over it would refuse every one after.
func TestABackupOfObjectsInAStreamAsksTheStoreForEach(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, backend := filesStore(t)
	held := upload(t, files, "one file", "another", "a third", "a fourth")
	filesNaming(t, db, held...)
	if err := files.Delete(t.Context(), held[1].object.Key); err != nil {
		t.Fatal(err)
	}
	// A DIFFERENT SIZE, which a stat sees: what a stat cannot see — the same
	// number of other bytes — is the audit's and a restore's to find.
	backend.Corrupt(held[2].object.Key.Name(), []byte("a third, longer"))
	fleet := memory.NewFleet()
	svc := build(t, backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
		Now: func() time.Time { return clock },
		Objects: &backup.Objects{Stream: rides("OBJ_crewlet_files"),
			Stat: func(ctx context.Context, k objstore.Key) (objstore.Info, error) {
				if k == held[3].object.Key {
					return objstore.Info{}, fmt.Errorf("%w: its metadata does not decode", objstore.ErrCorrupt)
				}
				return files.Stat(ctx, k)
			},
			Open: func(context.Context, objstore.Object) (io.ReadCloser, error) {
				t.Error("an object was read although the stream snapshot carries it")
				return nil, errors.New("not expected")
			}},
	})
	dir := filepath.Join(t.TempDir(), "in-stream")
	manifest, err := svc.Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	o := manifest.Objects
	if o == nil || o.Stream != "OBJ_crewlet_files" || o.Objects != 1 || o.Dir != "" ||
		len(o.Lost) != 3 {
		t.Fatalf("manifest objects = %+v, want the stream named, one object held and three lost", o)
	}
	for _, lost := range o.Lost {
		if lost.Object == held[0].object.Key {
			t.Errorf("%s was recorded lost and the store holds it whole", lost.Object)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "objects")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an object directory was written beside a stream that carries the objects")
	}
}

// A COPY NAMING AN OBJECT NOBODY COULD SUPPLY — AND WHOSE ABSENCE IS NOT
// DEFINITE — IS NOT A BACKUP: no manifest is written, because the object may
// be intact in a store that did not answer, and a restore from it would bring
// back files whose bytes the store still had.
func TestABackupMissingAnObjectWritesNoManifest(t *testing.T) {
	t.Parallel()
	unanswered := errors.New("the store did not answer")
	for name, objects := range map[string]*backup.Objects{
		"an object nobody answered for": {Open: func(context.Context, objstore.Object) (io.ReadCloser, error) {
			return nil, unanswered
		}},
		"a stream nobody answered for": {Stream: rides("OBJ_crewlet_files"),
			Open: func(context.Context, objstore.Object) (io.ReadCloser, error) { return nil, unanswered },
			Stat: func(context.Context, objstore.Key) (objstore.Info, error) {
				return objstore.Info{}, unanswered
			}},
		"no object client at all": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openStore(t)
			files, _ := filesStore(t)
			filesNaming(t, db, upload(t, files, "unreachable")...)
			fleet := memory.NewFleet()
			svc := build(t, backup.Options{
				Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
				Now: func() time.Time { return clock }, Objects: objects,
			})
			dir := filepath.Join(t.TempDir(), "incomplete")
			if _, err := svc.Take(t.Context(), dir); !errors.Is(err, backup.ErrObjectsUnreachable) {
				t.Fatalf("Take = %v, want ErrObjectsUnreachable", err)
			}
			if _, err := os.Stat(filepath.Join(dir, backup.ManifestName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a backup missing an object wrote its manifest")
			}
		})
	}
}

// AN OBJECT THE STORE HAS LOST IS RECORDED, NOT REFUSED. Refused, it refused
// every later backup too, and the trim's backup term — which waits on a backup
// it can see — stopped every log in the fleet from being trimmed over one lost
// file. An object the store ANSWERED it does not hold is gone whatever the
// backup does; the backup carries the rest, names the lost one by the file it
// belonged to, and is announced like any other.
func TestABackupRecordsAnObjectTheStoreHasLostAndCompletes(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, _ := filesStore(t)
	held := upload(t, files, "still held", "held by nobody")
	if err := files.Delete(t.Context(), held[1].object.Key); err != nil {
		t.Fatal(err)
	}
	filesNaming(t, db, held...)
	// A TRACKER CHECKPOINT, as any data node with files has: a copy with no
	// log position has nothing to announce.
	seedCursor(t, db, "CREWLET_TRACKER_LOG", 1, 7)
	fleet := memory.NewFleet()
	svc := build(t, backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
		Now:     func() time.Time { return clock },
		Objects: &backup.Objects{Open: files.Open},
	})
	dir := filepath.Join(t.TempDir(), "with-a-lost-object")
	manifest, err := svc.Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("Take = %v, want a backup naming the lost object", err)
	}
	if o := manifest.Objects; o == nil || o.Objects != 1 || len(o.Lost) != 1 ||
		o.Lost[0] != (backup.LostObject{Object: held[1].object.Key, NamedBy: "ENG/file-1"}) {
		t.Fatalf("manifest objects = %+v, want one object carried and the other named lost", o)
	}
	if _, err := os.Stat(filepath.Join(dir, backup.ManifestName)); err != nil {
		t.Fatalf("the backup wrote no manifest: %v", err)
	}
	points, err := fleet.BackupPoints(t.Context())
	if err != nil || len(points) != 1 || points[0].Owner != "n" {
		t.Fatalf("announced %+v, %v — a backup the trim cannot see does not unblock it", points, err)
	}
	// THE WHOLE ARTEFACT, objects included.
	var whole int64
	for _, st := range manifest.Stores {
		whole += st.Bytes
	}
	for _, st := range manifest.Streams {
		whole += st.Bytes
	}
	whole += manifest.Objects.Bytes
	if points[0].Bytes != whole {
		t.Errorf("announced %d bytes, want the whole artefact's %d", points[0].Bytes, whole)
	}
}

// A BACKUP TAKES WHAT ITS PREVIOUS ONE HOLDS, from this host's disk rather
// than from the store: a key is minted for one upload and never names other
// bytes, so an object an earlier backup already holds is the same object. A
// copy that rotted in the earlier artefact is read back against its row — by
// a streaming hash, never a whole read into memory — and read from the store
// again rather than carried forward, and the earlier file is left exactly as
// it was.
func TestABackupTakesWhatItsPreviousBackupHolds(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, _ := filesStore(t)
	held := upload(t, files, "first file", "second file")
	filesNaming(t, db, held...)
	var read atomic.Int32
	fleet := memory.NewFleet()
	svc := build(t, backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
		Now:     func() time.Time { return clock },
		Objects: &backup.Objects{Open: counting(files, &read)},
	})
	root := t.TempDir()
	first := filepath.Join(root, "first")
	if _, err := svc.Take(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if got := read.Load(); got != 2 {
		t.Fatalf("the first backup read %d objects, want 2", got)
	}

	second := filepath.Join(root, "second")
	manifest, err := svc.Take(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if got := read.Load(); got != 2 {
		t.Errorf("the second backup read %d more objects its predecessor already held", got-2)
	}
	if o := manifest.Objects; o == nil || o.Objects != 2 || o.Reused != 2 ||
		o.ReusedFrom != filepath.Join(first, "objects") {
		t.Fatalf("manifest objects = %+v, want both objects reused from the first backup", o)
	}
	restoresWhole(t, filepath.Join(second, manifest.Objects.Dir), held)

	// A ROTTEN COPY IN THE EARLIER ARTEFACT IS READ AGAIN — one of the
	// same size, so only the hash can tell. The second backup linked the
	// first's files, so a third is the one that finds the rot, written
	// over the second's copy, the newest previous backup.
	rotten := filepath.Join(second, manifest.Objects.Dir, "files", held[0].object.Key.String())
	if err := os.Remove(rotten); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rotten, []byte("first fil3"), 0o600); err != nil {
		t.Fatal(err)
	}
	third := filepath.Join(root, "third")
	manifest, err = svc.Take(t.Context(), third)
	if err != nil {
		t.Fatal(err)
	}
	if got := read.Load(); got != 3 {
		t.Errorf("the third backup read %d objects, want only the rotten one", got-2)
	}
	if o := manifest.Objects; o.Reused != 1 || o.Objects != 2 {
		t.Fatalf("manifest objects = %+v, want one reused and one read", o)
	}
	restoresWhole(t, filepath.Join(third, manifest.Objects.Dir), held)
	if b, err := os.ReadFile(rotten); err != nil || string(b) != "first fil3" {
		t.Errorf("the earlier artefact's file was changed: %q, %v", b, err)
	}
}

// A BACKUP LINKS ITS FILES FROM THE ONE BESIDE IT, though this node announced a
// newer one elsewhere: its schedule announces from the node's own disk several
// times a day, and nothing there can be linked onto the disk a person backs up
// to, so each of theirs would hold a whole copy of the company's files. Another
// node's neighbour is not this node's to read; and with none of its own there,
// what this node last announced is.
//
// Mutation: read the register alone and the third takes its files from the
// second; take any neighbour and it takes them from the other node's.
func TestABackupLinksItsFilesFromTheOneBesideIt(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	files, _ := filesStore(t)
	filesNaming(t, db, upload(t, files, "first file", "second file")...)
	seedCursor(t, db, "CREWLET_TRACKER_LOG", 1, 7)
	fleet := memory.NewFleet()
	service := func(node string) *backup.Service {
		return build(t, backup.Options{Store: db, Estate: backup.HoldsReplicated, NodeID: node,
			Holds: fleet, Backups: fleet, Now: func() time.Time { return clock },
			Objects: &backup.Objects{Open: files.Open}})
	}
	ours, theirs := service("ours"), service("theirs")
	reusedFrom := func(s *backup.Service, dir string) string {
		t.Helper()
		manifest, err := s.Take(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		return manifest.Objects.ReusedFrom
	}
	disk, elsewhere := t.TempDir(), t.TempDir()
	first := filepath.Join(disk, "first")
	if got := reusedFrom(ours, first); got != "" {
		t.Fatalf("the first backup took its files from %s", got)
	}
	want := filepath.Join(first, "objects")
	if got := reusedFrom(ours, filepath.Join(elsewhere, "second")); got != want {
		t.Errorf("with none beside it the second took its files from %q, want the last announced, %s", got, want)
	}
	if got := reusedFrom(theirs, filepath.Join(disk, "another-node")); got != "" {
		t.Errorf("another node's first backup took its files from %s", got)
	}
	if got := reusedFrom(ours, filepath.Join(disk, "third")); got != want {
		t.Errorf("the third took its files from %q, want this node's own beside it, %s", got, want)
	}
}

// restoresWhole fails unless dir holds every object of held under the name the
// store keeps it under — the layout a sync into an S3 bucket's prefix
// restores.
func restoresWhole(t *testing.T, dir string, held []stored) {
	t.Helper()
	for _, o := range held {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(o.object.Key.Name())))
		if err != nil || !bytes.Equal(got, o.data) {
			t.Fatalf("object %s from %s = %q, %v", o.object.Key, dir, got, err)
		}
	}
}

// A RESTORE WRITES THE BACKUP'S OBJECTS INTO A STORE, CHECKED AGAINST THEIR
// INDEX: each object the directory carries lands under its own name, one the
// store already holds is left, and a file damaged since the backup (same size,
// so only its digest tells) fails its put and leaves the store nothing of it. A
// store that nobody serves yet, as a bucket just made, gets every file whole
// once somebody does.
//
// Mutation: put each file once.
func TestARestoreWritesTheObjectsItsIndexListsAndRefusesADamagedOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openStore(t)
	files, _ := filesStore(t)
	held := upload(t, files, "one file", "another file")
	filesNaming(t, db, held...)
	fleet := memory.NewFleet()
	svc := build(t, backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
		Now:     func() time.Time { return clock },
		Objects: &backup.Objects{Open: files.Open},
	})
	dir := filepath.Join(t.TempDir(), "with-files")
	manifest, err := svc.Take(ctx, dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	index, err := os.ReadFile(filepath.Join(dir, manifest.Objects.Dir, backup.ObjectIndexName))
	if err != nil {
		t.Fatalf("the backup wrote no object index: %v", err)
	}
	for _, o := range held {
		if line := string(o.object.Hash) + "  " + o.object.Key.Name() + "\n"; !strings.Contains(string(index), line) {
			t.Fatalf("the object index lacks %q:\n%s", line, index)
		}
	}

	target := memobj.New()
	if err := target.Put(ctx, held[0].object.Key.Name(), bytes.NewReader(held[0].data), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	got, err := backup.Unverified(dir, manifest).RestoreObjects(ctx, target, nil)
	if err != nil || got.Put != 1 || got.Held != 1 {
		t.Fatalf("restore the objects = %+v, %v; want one written and one already held", got, err)
	}
	for _, o := range held {
		info, err := target.Stat(ctx, o.object.Key.Name())
		if err != nil || info.Size != o.object.Size {
			t.Fatalf("the store holds %s as %+v, %v", o.object.Key, info, err)
		}
	}

	late := &servedLate{Backend: memobj.New()}
	late.nobody.Store(3)
	if got, err = backup.Unverified(dir, manifest).RestoreObjects(ctx, late, nil); err != nil || got.Put != len(held) {
		t.Fatalf("restore into a store that is served late = %+v, %v; want %d written", got, err, len(held))
	}
	for _, o := range held {
		if info, err := late.Stat(ctx, o.object.Key.Name()); err != nil || info.Size != o.object.Size {
			t.Fatalf("the store that was served late holds %s as %+v, %v", o.object.Key, info, err)
		}
	}

	path := filepath.Join(dir, manifest.Objects.Dir, filepath.FromSlash(held[1].object.Key.Name()))
	damaged := append([]byte(nil), held[1].data...)
	damaged[0] ^= 0xff
	if err := os.WriteFile(path, damaged, 0o600); err != nil {
		t.Fatal(err)
	}
	empty := memobj.New()
	if _, err := backup.Unverified(dir, manifest).RestoreObjects(ctx, empty, nil); !errors.Is(err, backup.ErrUnverified) {
		t.Fatalf("restore of a damaged object = %v, want ErrUnverified", err)
	}
	if _, err := empty.Stat(ctx, held[1].object.Key.Name()); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("the store kept the damaged object: %v", err)
	}
}

// servedLate is a store whose first puts nobody takes, though each has read of its file by then.
type servedLate struct {
	objstore.Backend
	nobody atomic.Int64 // puts left that nobody takes
}

func (s *servedLate) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	if s.nobody.Add(-1) < 0 {
		return s.Backend.Put(ctx, name, r, m)
	}
	_, _ = r.Read(make([]byte, 4))
	return fmt.Errorf("put %s: %w", name, jetstream.ErrNoStreamResponse)
}

// VERIFY REFUSES A BACKUP WHOSE OBJECTS ARE NOT THE ONES IT CARRIED: an index
// edited since (its digest is in the manifest), an object damaged in place at
// its size (its digest is in the index), and a manifest counting other objects
// than the index lists. The untouched backup verifies.
func TestVerifyRefusesObjectsThatAreNotTheOnesTheBackupCarried(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openStore(t)
	files, _ := filesStore(t)
	held := upload(t, files, "one file", "another file")
	filesNaming(t, db, held...)
	fleet := memory.NewFleet()
	svc := build(t, backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "n", Holds: fleet, Backups: fleet,
		Now:     func() time.Time { return clock },
		Objects: &backup.Objects{Open: files.Open},
	})
	dir := filepath.Join(t.TempDir(), "with-files")
	manifest, err := svc.Take(ctx, dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	logs := slices.Collect(maps.Keys(manifest.Domains))
	if _, err := backup.Verify(ctx, dir, logs, nil); err != nil {
		t.Fatalf("the untouched backup does not verify: %v", err)
	}

	cases := map[string]func(t *testing.T, dir string){
		"an edited index": func(t *testing.T, dir string) {
			path := filepath.Join(dir, manifest.Objects.Dir, backup.ObjectIndexName)
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(string(held[0].object.Hash) + "  " + held[0].object.Key.Name() + "\n")
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				t.Fatal(err)
			}
		},
		"a damaged object": func(t *testing.T, dir string) {
			path := filepath.Join(dir, manifest.Objects.Dir, filepath.FromSlash(held[1].object.Key.Name()))
			damaged := append([]byte(nil), held[1].data...)
			damaged[0] ^= 0xff
			if err := os.WriteFile(path, damaged, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a manifest counting another number": func(t *testing.T, dir string) {
			m := manifest
			o := *m.Objects
			o.Objects++
			m.Objects = &o
			body, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, backup.ManifestName), body, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			copied := filepath.Join(t.TempDir(), "backup")
			if err := os.CopyFS(copied, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			damage(t, copied)
			if _, err := backup.Verify(ctx, copied, logs, nil); !errors.Is(err, backup.ErrUnverified) {
				t.Fatalf("Verify of a backup with %s = %v, want ErrUnverified", name, err)
			}
		})
	}
}
