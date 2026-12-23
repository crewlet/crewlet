package backup_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/statelog"
)

// taken is a finished backup of a new store, and the service that took it on a disk
// with free bytes on it.
func taken(t *testing.T, free func() int64) (*backup.Service, string, backup.Manifest) {
	t.Helper()
	s, _ := roomy(t, openStore(t), nil, nil, true, free)
	dir := filepath.Join(t.TempDir(), "backup")
	manifest, err := s.Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("Take: %v", err)
	}
	return s, dir, manifest
}

func always(free int64) func() int64 { return func() int64 { return free } }

// rewrite edits dir's manifest as the JSON it is.
func rewrite(t *testing.T, dir string, edit func(manifest map[string]any)) {
	t.Helper()
	at := filepath.Join(dir, backup.ManifestName)
	body, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	if body, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// damage changes a byte of the first store copy, leaving its size.
func damage(t *testing.T, dir string, m backup.Manifest) {
	t.Helper()
	at := filepath.Join(dir, m.Stores[0].File)
	body, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)/2] ^= 0xff
	if err := os.WriteFile(at, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// neverADatabase puts bytes no engine opens in place of the last store copy, under
// their own digest, as a disk that lied while the backup was written leaves them.
func neverADatabase(t *testing.T, dir string, m backup.Manifest) {
	t.Helper()
	last := len(m.Stores) - 1
	body := bytes.Repeat([]byte("not a page "), int(m.Stores[last].Bytes)/11+1)[:m.Stores[last].Bytes]
	if err := os.WriteFile(filepath.Join(dir, m.Stores[last].File), body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	rewrite(t, dir, func(manifest map[string]any) {
		manifest["stores"].([]any)[last].(map[string]any)["sha256"] = hex.EncodeToString(sum[:])
	})
}

// scratchDir is where a case's test restore writes, which it has to leave empty.
func scratchDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Errorf("a test restore left %v (%v)", left, err)
		}
	})
	return dir
}

// A TEST RESTORE FINDS WHAT NO RESTORE WOULD TAKE, and tells it from a newer build's
// backup, which that build can restore. It opens each copy as well as reading it:
// bytes can be the ones recorded and still be no database.
//
// Mutation: stop at the digests, and the fourth passes.
func TestATestRestoreFindsWhatNoRestoreWouldTake(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		spoil func(t *testing.T, dir string, m backup.Manifest)
		want  error
	}{
		"as it was taken": {func(*testing.T, string, backup.Manifest) {}, nil},
		"a byte changed":  {damage, backup.ErrUnverified},
		"no manifest": {func(t *testing.T, dir string, _ backup.Manifest) {
			if err := os.Remove(filepath.Join(dir, backup.ManifestName)); err != nil {
				t.Fatal(err)
			}
		}, backup.ErrUnverified},
		"never a database": {neverADatabase, backup.ErrUnverified},
		"a newer build's": {func(t *testing.T, dir string, _ backup.Manifest) {
			rewrite(t, dir, func(m map[string]any) { m["invented_later"] = true })
		}, backup.ErrIncompatible},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir, m := taken(t, always(plenty))
			if len(m.Stores) != 2 {
				t.Fatalf("the backup holds %d store copies, want both", len(m.Stores))
			}
			tc.spoil(t, dir, m)
			if err := s.Test(t.Context(), dir, scratchDir(t)); !errors.Is(err, tc.want) {
				t.Errorf("a test restore answers %v, want %v", err, tc.want)
			}
		})
	}
}

// A TEST RESTORE THAT CANNOT FIT IS REFUSED BEFORE IT READS A BYTE, and leaves the
// node what a scheduled backup does: with a byte more it runs, and finds what is
// wrong with the backup.
//
// Mutations: leave the node nothing, or weigh every copy at once, and one of the two
// answers the other's.
func TestATestRestoreThatCannotFitIsRefusedBeforeItReads(t *testing.T) {
	t.Parallel()
	free := plenty
	s, dir, m := taken(t, func() int64 { return free })
	damage(t, dir, m)
	scratch := scratchDir(t)
	room, err := s.Room(scratch)
	if err != nil {
		t.Fatal(err)
	}
	if room.Leaves < backup.NodeReserve {
		t.Fatalf("the case leaves the node %d bytes, want its reserve at least", room.Leaves)
	}
	needs := max(m.Stores[0].Bytes, m.Stores[1].Bytes) + backup.OpenRoom + room.Leaves
	free = needs - 1
	var short *backup.NoRoomError
	if err := s.Test(t.Context(), dir, scratch); !errors.As(err, &short) {
		t.Fatalf("a byte short a test restore answers %v, want a NoRoomError", err)
	}
	if !short.Testing || short.Needs != needs || short.Free != free || short.Dir != scratch {
		t.Errorf("it is refused with %+v, want %d of %d bytes in %s", short, free, needs, scratch)
	}
	free = needs
	if err := s.Test(t.Context(), dir, scratch); !errors.Is(err, backup.ErrUnverified) {
		t.Errorf("with the room a test restore answers %v, want %v", err, backup.ErrUnverified)
	}
}

// A COPY THAT WILL NOT OPEN ON A DISK THAT FILLED MEANWHILE IS NO BAD BACKUP: it is
// told as the disk's, for an amount nobody can say.
//
// Mutation: never ask the disk again, and a good backup is given up for a full one.
func TestADiskThatFillsUnderATestRestoreIsToldAsTheDisks(t *testing.T) {
	t.Parallel()
	s, dir, m := taken(t, always(plenty))
	neverADatabase(t, dir, m)
	free := plenty
	backup.SetVolumeFree(s, func(string) (int64, error) {
		now := free
		free = 0
		return now, nil
	})
	var short *backup.NoRoomError
	if err := s.Test(t.Context(), dir, scratchDir(t)); !errors.As(err, &short) || !short.Testing || short.Needs != 0 || short.Free != plenty {
		t.Errorf("a test restore whose disk filled answers %v, want a NoRoomError that names no need", err)
	}
}

// A TEST CUT SHORT SAYS NOTHING OF ITS BACKUP, by a stop or by a backup that begins:
// what it was reading then reads as a bad file, which it is not.
//
// Mutation: answer as the reading did, and a good backup is given up at each.
func TestATestRestoreCutShortSaysWhatEndedIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cut  func(s *backup.Service, stop func())
		want error
	}{
		"a stop":               {func(_ *backup.Service, stop func()) { stop() }, context.Canceled},
		"a backup that begins": {func(s *backup.Service, _ func()) { backup.StopTest(s) }, backup.ErrBackupRunning},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir, _ := taken(t, always(plenty))
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			backup.SetVolumeFree(s, func(string) (int64, error) {
				tc.cut(s, stop)
				return plenty, nil
			})
			if err := s.Test(ctx, dir, scratchDir(t)); !errors.Is(err, tc.want) || errors.Is(err, backup.ErrUnverified) {
				t.Errorf("a test restore cut short by %s answers %v, want %v alone", name, err, tc.want)
			}
		})
	}
}

// A BACKUP TAKES A TEST RESTORE'S PLACE: none begins beside one, and one that begins
// meanwhile goes on as soon as the test has ended.
//
// Mutations: ask nobody whether a backup runs, and the first test reads beside it;
// never say that a test has ended, and the second backup waits for ever.
func TestABackupTakesATestRestoresPlace(t *testing.T) {
	t.Parallel()
	s, dir, _ := taken(t, always(plenty))
	scratch := scratchDir(t)
	asked := false
	backup.SetVolumeFree(s, func(string) (int64, error) {
		if !asked {
			asked = true
			if err := s.Test(t.Context(), dir, scratch); !errors.Is(err, backup.ErrBackupRunning) {
				t.Errorf("a test restore beside a running backup answers %v, want %v", err, backup.ErrBackupRunning)
			}
		}
		return plenty, nil
	})
	if _, err := s.Take(t.Context(), filepath.Join(t.TempDir(), "second")); err != nil || !asked {
		t.Fatalf("Take beside a test restore: %v (asked %v)", err, asked)
	}

	var third <-chan error
	at := filepath.Join(t.TempDir(), "third")
	backup.SetVolumeFree(s, func(of string) (int64, error) {
		if of == scratch && third == nil {
			third = takeAsync(t, s, at)
		}
		return plenty, nil
	})
	if err := s.Test(t.Context(), dir, scratch); err != nil && !errors.Is(err, backup.ErrBackupRunning) {
		t.Errorf("a test restore a backup met answers %v", err)
	}
	if err := <-third; err != nil {
		t.Errorf("the backup that met a test restore: %v", err)
	}
}

// A BACKUP TAKEN BACK IS COUNTED BY NOBODY AND STILL KNOWN: the row says where it is
// and what it reaches, for whoever looks into it. Only that backup's: one announced
// since is another, and another node's row is not this one's to change.
//
// Mutations: forget which directory was asked about, and the newer one goes with it;
// remove the row, and nobody can say what became of the backup; take a register that
// did not answer for an empty one, and the backup stays counted.
func TestABackupTakenBackIsCountedByNobody(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	seedCursor(t, db, trackerLogStream, 1, 5)
	fleet := memory.NewFleet()
	s := build(t, backup.Options{Store: db, Estate: backup.HoldsReplicated, NodeID: "node-0", Holds: fleet,
		Backups: fleet, Now: func() time.Time { return clock }})
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	row := func() coord.BackupPoint {
		t.Helper()
		points, err := fleet.BackupPoints(t.Context())
		if err != nil || len(points) != 2 {
			t.Fatalf("the register holds %+v (%v), want this node's row and the other's", points, err)
		}
		if !points[1].Verified {
			t.Errorf("another node's backup in the same directory was taken back")
		}
		return points[0]
	}
	if _, err := s.Take(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	points, err := fleet.BackupPoints(t.Context())
	if err != nil || len(points) != 1 {
		t.Fatalf("the register holds %+v (%v), want one row", points, err)
	}
	others := points[0]
	others.Owner = "node-1"
	if err := fleet.PutBackupPoint(t.Context(), others); err != nil {
		t.Fatal(err)
	}

	want := row()
	want.Verified = false
	if err := s.Withdraw(t.Context(), first+string(filepath.Separator)); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	if got := row(); got.Verified || got.Dir != want.Dir || !got.At.Equal(want.At) || len(got.Streams) != len(want.Streams) {
		t.Errorf("taken back, the row is %+v, want %+v", got, want)
	}
	if _, counted := coord.NewestBackupOf([]coord.BackupPoint{row()}, trackerLogStream, statelog.MaxGeneration, false); counted {
		t.Error("the trim still counts it")
	}
	if _, err := s.Take(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	if err := s.Withdraw(t.Context(), first); err != nil {
		t.Fatalf("Withdraw of one no longer announced: %v", err)
	}
	if got := row(); !got.Verified || got.Dir != second {
		t.Errorf("the row is %+v, want the second backup's as it was announced", got)
	}
	deaf := build(t, backup.Options{Store: db, Estate: backup.HoldsReplicated, NodeID: "node-0", Holds: fleet,
		Backups: deafRegister{fleet}, Now: func() time.Time { return clock }})
	if err := deaf.Withdraw(t.Context(), second); !errors.Is(err, errDeaf) {
		t.Errorf("Withdraw where the register does not answer: %v, want %v", err, errDeaf)
	}
}

// deafRegister is a backup register that cannot be read.
type deafRegister struct{ coord.BackupRegister }

const errDeaf = errorString("the coordination store did not answer")

func (deafRegister) BackupPoints(context.Context) ([]coord.BackupPoint, error) { return nil, errDeaf }
