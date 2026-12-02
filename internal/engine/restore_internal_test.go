package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/store"
)

// restoreTarget is a fresh node to restore onto: boot with its store and
// broker moved under a new directory, which holds nothing yet.
func restoreTarget(t *testing.T, boot config.Bootstrap) *config.Bootstrap {
	t.Helper()
	into := brokertest.TempDir(t)
	boot.Store.Path = filepath.Join(into, "crewlet.db")
	boot.Store.ReplicatedPath = ""
	brokertest.StoreIn(&boot.Stream, filepath.Join(into, "stream"))
	return &boot
}

// copyBackup copies the backup in dir into a new directory, for a case that
// damages or edits it without touching the one the other cases share.
func copyBackup(t *testing.T, dir string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "backup")
	if err := os.CopyFS(to, os.DirFS(dir)); err != nil {
		t.Fatalf("copy the backup: %v", err)
	}
	return to
}

// editManifest rewrites the backup's manifest through edit, as raw JSON, so a
// case can add what this build's own Manifest type cannot hold.
func editManifest(t *testing.T, dir string, edit func(m map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, backup.ManifestName)
	body, err := os.ReadFile(path)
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
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// flipByte damages one byte in the middle of path, keeping its size.
func flipByte(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)/2] ^= 0xff
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// wroteNothing fails unless the target holds neither store file nor a
// broker directory: a refused restore leaves the node as it found it.
func wroteNothing(t *testing.T, boot *config.Bootstrap) {
	t.Helper()
	for _, path := range []string{boot.Store.Path,
		store.ReplicatedPath(boot.Store.Path, boot.Store.ReplicatedPath), boot.Stream.StoreDir} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a refused restore left %s behind (%v)", path, err)
		}
	}
}

// A RESTORE REFUSES A BACKUP THAT DOES NOT VERIFY, BEFORE IT WRITES ANYTHING:
// a store copy or a stream snapshot damaged in place (same size, so only the
// digest can tell), one cut short, and a directory with no manifest, which is
// an unfinished backup. The dry run refuses the same backups.
func TestARestoreRefusesACorruptedBackupAndWritesNothing(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, manifest := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	cases := map[string]func(t *testing.T, dir string){
		"a store copy damaged in place": func(t *testing.T, dir string) {
			flipByte(t, filepath.Join(dir, manifest.Stores[0].File))
		},
		"a stream snapshot damaged in place": func(t *testing.T, dir string) {
			flipByte(t, filepath.Join(dir, manifest.Streams[0].File))
		},
		"a store copy cut short": func(t *testing.T, dir string) {
			path := filepath.Join(dir, manifest.Stores[1].File)
			if err := os.Truncate(path, manifest.Stores[1].Bytes/2); err != nil {
				t.Fatal(err)
			}
		},
		"a missing stream snapshot": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, manifest.Streams[0].File)); err != nil {
				t.Fatal(err)
			}
		},
		"no manifest": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, backup.ManifestName)); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			damaged := copyBackup(t, dir)
			damage(t, damaged)
			for _, dry := range []bool{true, false} {
				target := restoreTarget(t, boot)
				_, err := Restore(t.Context(), target, RestoreOptions{From: damaged, DryRun: dry})
				if !errors.Is(err, backup.ErrUnverified) {
					t.Fatalf("restore (dry run %v) of %s = %v, want ErrUnverified", dry, name, err)
				}
				wroteNothing(t, target)
			}
		})
	}
}

// A RESTORE REFUSES A BACKUP A NEWER BUILD TOOK, naming the build: a store copy
// at a schema version this binary does not carry, a position on a state log it
// does not register, and a manifest field it does not know. Each would restore
// something this build cannot read or would leave behind.
func TestARestoreRefusesAnIncompatibleBackup(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	cases := map[string]func(m map[string]any){
		"a newer schema": func(m map[string]any) {
			st := m["stores"].([]any)[0].(map[string]any)
			st["migrations"] = append(st["migrations"].([]any), "9999_from_a_newer_build.sql")
		},
		"a log this build does not register": func(m map[string]any) {
			m["domains"].(map[string]any)["CREWLET_NEWER_LOG"] = map[string]any{"seq": 1}
		},
		"a field this build does not know": func(m map[string]any) {
			m["newer_estate"] = map[string]any{"file": "newer.db"}
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			newer := copyBackup(t, dir)
			editManifest(t, newer, func(m map[string]any) {
				m["engine_version"] = "v9.9.9"
				edit(m)
			})
			target := restoreTarget(t, boot)
			_, err := Restore(t.Context(), target, RestoreOptions{From: newer})
			if !errors.Is(err, backup.ErrIncompatible) || !strings.Contains(err.Error(), "v9.9.9") {
				t.Fatalf("restore of a backup with %s = %v, want ErrIncompatible naming v9.9.9", name, err)
			}
			wroteNothing(t, target)
		})
	}
}

// A RESTORE ONTO A NODE THAT HOLDS A COMPANY IS REFUSED, naming what it holds,
// unless forced; the dry run reports the same without writing; forced, it
// replaces the store files and every stream, and the node boots on the backup.
func TestARestoreOverACompanyIsRefusedUnlessForced(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	dir, manifest := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	target := restoreTarget(t, boot)
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
		t.Fatalf("the first restore: %v", err)
	}
	before, err := os.Stat(target.Store.Path)
	if err != nil {
		t.Fatal(err)
	}

	report, err := Restore(ctx, target, RestoreOptions{From: dir, DryRun: true})
	if !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("a dry run onto a node holding a company = %v, want ErrNotEmpty", err)
	}
	if len(report.Held) != 2+len(manifest.Streams) {
		t.Errorf("the dry run reports the node holding %v, want its two store files and "+
			"the %d streams restored into it", report.Held, len(manifest.Streams))
	}
	_, err = Restore(ctx, target, RestoreOptions{From: dir})
	if !errors.Is(err, ErrNotEmpty) || !strings.Contains(err.Error(), target.Store.Path) ||
		!strings.Contains(err.Error(), manifest.Streams[0].Name) {
		t.Fatalf("a restore onto a node holding a company = %v, want ErrNotEmpty naming "+
			"its store file and its streams", err)
	}
	if after, err := os.Stat(target.Store.Path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("a refused restore replaced the node's store file (%v)", err)
	}

	report, err = Restore(ctx, target, RestoreOptions{From: dir, Force: true})
	if err != nil {
		t.Fatalf("a forced restore: %v", err)
	}
	if len(report.Held) == 0 {
		t.Error("the forced restore reports replacing nothing")
	}
	if after, err := os.Stat(target.Store.Path); err != nil || os.SameFile(before, after) {
		t.Fatalf("the forced restore kept the node's old store file (%v)", err)
	}
	restored, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
	if err != nil {
		t.Fatalf("boot the node a forced restore replaced: %v", err)
	}
	restored.Stop(context.Background())
}

// A RESTORE REFUSES WHILE THE NODE'S ENGINE RUNS, forced or not: its broker's
// directory is the engine's. (Its store lock refuses another process first; in
// this one the engine's claim is shared, so the broker's lock is what answers.)
func TestARestoreOntoARunningNodeIsRefused(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	before, err := os.Stat(e.boot.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Restore(t.Context(), e.boot, RestoreOptions{From: dir, Force: true})
	if !errors.Is(err, store.ErrLocked) && !errors.Is(err, jetstream.ErrStoreDirHeld) {
		t.Fatalf("a restore onto a running node = %v, want its store or broker refusing", err)
	}
	if after, err := os.Stat(e.boot.Store.Path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("a refused restore replaced the running node's store file (%v)", err)
	}
}
