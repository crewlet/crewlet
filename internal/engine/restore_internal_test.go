package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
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

// A RESTORE REFUSES A BACKUP HOLDING WHAT THIS BUILD DOES NOT KNOW: a store copy
// at a schema version this binary does not carry, a position on a state log it
// does not register, and a manifest field it does not know. Each would restore
// something this build cannot read or would leave behind. It sends the reader to
// the build that took the backup and no newer one, which may know it no better.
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
			const says = "by engine v9.9.9, so restore it with that build"
			if !errors.Is(err, backup.ErrIncompatible) || !strings.HasSuffix(err.Error(), says) {
				t.Fatalf("restore of a backup with %s = %v, want ErrIncompatible ending %q", name, err, says)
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

	// ITS OWN SNAPSHOT, which reads every log further than the backup, and a file that isn't of one.
	snapshots := target.Store.SnapshotDirFor()
	snapshot, strange := filepath.Join(snapshots, "snapshot-later.json"), filepath.Join(snapshots, "notes.txt")
	if err = os.MkdirAll(snapshots, 0o700); err != nil {
		t.Fatal(err)
	}
	further := statelog.Manifest{V: statelog.ManifestVersion, TakenAt: time.Now().UTC(), Domains: map[string]statelog.DomainPosition{}}
	for _, d := range registeredDomains() {
		further.Domains[d.Name()] = statelog.DomainPosition{Stream: d.Stream().Name, Seq: 1<<20 + 1,
			Holds: statelog.ConsumedRecord{Seq: 1 << 20}}
	}
	taken, err := json.Marshal(further)
	if err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string][]byte{snapshot: taken, strange: []byte("{")} {
		if err = os.WriteFile(file, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	report, err := Restore(ctx, target, RestoreOptions{From: dir, DryRun: true})
	if !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("a dry run onto a node holding a company = %v, want ErrNotEmpty", err)
	}
	if len(report.Held) != 3+len(manifest.Streams) || !strings.Contains(err.Error(), snapshots) {
		t.Errorf("the dry run reports the node holding %v (%v), want its two store files, its snapshots and "+
			"the %d streams restored into it", report.Held, err, len(manifest.Streams))
	}
	_, err = Restore(ctx, target, RestoreOptions{From: dir})
	if !errors.Is(err, ErrNotEmpty) || !strings.Contains(err.Error(), target.Store.Path) ||
		!strings.Contains(err.Error(), manifest.Streams[0].Name) {
		t.Fatalf("a restore onto a node holding a company = %v, want ErrNotEmpty naming "+
			"its store file and its streams", err)
	}
	for _, d := range registeredDomains() {
		reads := " up to 1048576 "
		if !d.ClaimsIdentity() {
			reads = " up to 1048577 " // its rows name no record, so how far they read is all there is
		}
		if !strings.Contains(err.Error(), d.Stream().Name+reads) {
			t.Errorf("the refusal %v doesn't say that the snapshot reads %s further", err, d.Stream().Name)
		}
	}
	if after, err := os.Stat(target.Store.Path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("a refused restore replaced the node's store file (%v)", err)
	}
	if _, err = os.Stat(snapshot); err != nil {
		t.Fatalf("a refused restore removed the node's snapshot (%v)", err)
	}

	// ONE THAT CAN'T PLACE THE DATABASES leaves the snapshots, which may be all that is left of what they held.
	inTheWay := target.Store.Path + ".restoring"
	if err = os.MkdirAll(filepath.Join(inTheWay, "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err = Restore(ctx, target, RestoreOptions{From: dir, Force: true}); !errors.Is(err, ErrPartlyRestored) {
		t.Fatalf("a restore that can't place a database = %v, want ErrPartlyRestored", err)
	}
	if _, err = os.Stat(snapshot); err != nil {
		t.Fatalf("it removed the node's snapshot (%v)", err)
	}
	if err = os.RemoveAll(inTheWay); err != nil {
		t.Fatal(err)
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
	if _, err = os.Stat(snapshot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the forced restore kept a snapshot of the rows it replaced (%v)", err)
	}
	if _, err = os.Stat(strange); err != nil {
		t.Fatalf("the forced restore removed a file that is no snapshot (%v)", err)
	}
	restored, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
	if err != nil {
		t.Fatalf("boot the node a forced restore replaced: %v", err)
	}
	asksNothing(t, restored)
	restored.Stop(context.Background())
}

// A RESTORE REFUSES WHILE THE NODE'S ENGINE RUNS, forced or not and in a dry run
// too, and leaves no marker: its broker's directory is the engine's, whatever store
// file the restore would write. (Its store lock refuses another process first; in
// this one the engine's claim is shared, so the broker's lock is what answers.)
//
// Mutation: find out as the directory is emptied.
func TestARestoreOntoARunningNodeIsRefused(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	before, err := os.Stat(e.boot.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	beside := restoreTarget(t, *e.boot)
	beside.Stream.StoreDir = e.boot.Stream.StoreDir
	for name, onto := range map[string]*config.Bootstrap{"a running node": e.boot, "a new store beside its broker's": beside} {
		for _, opts := range []RestoreOptions{{From: dir, DryRun: true}, {From: dir, Force: true}} {
			if _, err = Restore(t.Context(), onto, opts); !errors.Is(err, store.ErrLocked) && !errors.Is(err, jetstream.ErrStoreDirHeld) {
				t.Fatalf("a restore onto %s (forced: %t) = %v, want its store or broker refusing", name, opts.Force, err)
			}
			if _, err = os.Stat(RestoreMarker(onto)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused restore onto %s (forced: %t) left its marker (%v)", name, opts.Force, err)
			}
		}
	}
	if after, err := os.Stat(e.boot.Store.Path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("a refused restore replaced the running node's store file (%v)", err)
	}
}

// A RESTORE IS REFUSED ON A NODE THAT CANNOT TAKE ONE ALONE, before the backup
// is read: a node without the data role, and a member of a clustered broker.
func TestARestoreIsRefusedOnANodeThatCannotTakeOneAlone(t *testing.T) {
	t.Parallel()
	cases := map[string]func(b *config.Bootstrap){
		"no data role":     func(b *config.Bootstrap) { b.Node.Roles = []string{"seats"} },
		"a cluster member": func(b *config.Bootstrap) { b.Stream.Cluster.Name = "acme" },
	}
	for name, amend := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			amend(&b)
			_, err := Restore(t.Context(), &b, RestoreOptions{From: t.TempDir()})
			if !errors.Is(err, ErrNoRestoreHere) {
				t.Fatalf("restore onto a node with %s = %v, want ErrNoRestoreHere", name, err)
			}
		})
	}
}

// A RESTORE THAT WAITS FOR ITS CLUSTER'S OTHER SERVERS NO LONGER THAN IT IS GIVEN has written nothing where they don't come: whoever gave
// it that time goes on with what there was.
//
// Mutations: wait for as long as it takes; begin without them.
func TestARestoreWaitsForTheOthersAsLongAsItIsGiven(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())
	target := restoreTarget(t, boot)
	target.Stream.Replicas = 3
	target.Stream.Cluster = config.StreamCluster{Name: "acme", Host: "127.0.0.1", Port: freeLoopbackPort(t),
		Peers: []string{fmt.Sprintf("nats://127.0.0.1:%d", freeLoopbackPort(t)), fmt.Sprintf("nats://127.0.0.1:%d", freeLoopbackPort(t))}}
	_, err := Restore(t.Context(), target, RestoreOptions{From: dir, meetWithin: time.Second})
	if !errors.Is(err, ErrRestoreServer) || !strings.Contains(err.Error(), "within 1s") {
		t.Errorf("a restore that nobody else came to ends with %v, want the others that weren't there", err)
	}
	if _, err := os.Stat(RestoreMarker(target)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it left its marker (%v)", err)
	}
	for _, path := range []string{target.Store.Path, store.ReplicatedPath(target.Store.Path, "")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("it left %s behind (%v)", path, err)
		}
	}
}

// A BACKUP IS REFUSED ON A NODE THAT CANNOT TAKE ALL OF IT: files that ride the
// broker's bucket onto `s3`, and a backup without streams onto the node's own
// broker, which has them from nowhere else. IN HOW MANY COPIES THE STREAMS WERE
// KEPT refuses none, and files in a directory go wherever the node says.
func TestABackupThatDoesNotFitTheNodeIsRefused(t *testing.T) {
	t.Parallel()
	nats, s3, external := testBootstrap(t), testBootstrap(t), testBootstrap(t)
	s3.Store.Objects.Backend = config.ObjectBackendS3
	external.Stream = config.Stream{Type: config.StreamNATS, URL: "nats://broker.example:4222"}
	streams := func(copies int) []backup.StreamArtifact {
		return []backup.StreamArtifact{{Name: "CREWLET_A", Config: json.RawMessage("{}"), State: json.RawMessage("{}")},
			{Name: "OBJ_crewlet_files", Config: json.RawMessage(fmt.Sprintf(`{"num_replicas":%d}`, copies)), State: json.RawMessage("{}")}}
	}
	rides, apart := &backup.ObjectArtifact{Stream: "OBJ_crewlet_files"}, &backup.ObjectArtifact{Dir: "objects"}
	for name, c := range map[string]struct {
		b    *config.Bootstrap
		m    backup.Manifest
		want error
	}{
		"bucket files onto s3":                     {&s3, backup.Manifest{Streams: streams(1), Objects: rides}, ErrRestoreTarget},
		"bucket files onto nats":                   {&nats, backup.Manifest{Streams: streams(1), Objects: rides}, nil},
		"an s3 directory onto s3":                  {&s3, backup.Manifest{Streams: streams(1), Objects: apart}, nil},
		"an s3 directory onto nats":                {&nats, backup.Manifest{Streams: streams(1), Objects: apart}, nil},
		"no streams onto an embedded broker":       {&nats, backup.Manifest{}, ErrRestoreTarget},
		"no streams onto an external one":          {&external, backup.Manifest{}, nil},
		"three copies onto one server":             {&nats, backup.Manifest{Streams: streams(3)}, nil},
		"three copies onto an external one":        {&external, backup.Manifest{Streams: streams(3)}, nil},
		"an s3 directory onto an external cluster": {&external, backup.Manifest{Objects: apart}, nil},
	} {
		if err := fits(c.b, c.m); !errors.Is(err, c.want) {
			t.Errorf("%s = %v, want %v", name, err, c.want)
		}
	}
}

// A MANIFEST NAMING A FILE OUTSIDE THE BACKUP IS REFUSED, whether by a path
// leaving it, an absolute one or a link out of it, and so is one naming no
// position on any state log, which leaves a restore nothing to replay from.
func TestAManifestNamingAFileOutsideTheBackupIsRefused(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, manifest := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())
	outside := filepath.Join(t.TempDir(), "elsewhere.db")
	if err := os.WriteFile(outside, []byte("a local file"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := map[string]func(t *testing.T, dir string){
		"a path leaving it": func(t *testing.T, dir string) {
			editManifest(t, dir, func(m map[string]any) {
				m["stores"].([]any)[0].(map[string]any)["file"] = "../elsewhere.db"
			})
		},
		"an absolute path": func(t *testing.T, dir string) {
			editManifest(t, dir, func(m map[string]any) {
				m["stores"].([]any)[0].(map[string]any)["file"] = outside
			})
		},
		"a link out of it": func(t *testing.T, dir string) {
			path := filepath.Join(dir, manifest.Stores[0].File)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
		},
		"no domain position": func(t *testing.T, dir string) {
			editManifest(t, dir, func(m map[string]any) { delete(m, "domains") })
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			copied := copyBackup(t, dir)
			edit(t, copied)
			target := restoreTarget(t, boot)
			if _, err := Restore(t.Context(), target, RestoreOptions{From: copied}); !errors.Is(err, backup.ErrUnverified) {
				t.Fatalf("restore of a backup with %s = %v, want ErrUnverified", name, err)
			}
			wroteNothing(t, target)
		})
	}
}

// A RESTORE THAT FAILS AFTER ITS FIRST WRITE LEAVES ITS MARKER, and the node
// refuses to start until a forced restore completes and removes it. The stream
// whose recorded end is not where its snapshot ends fails part way, after the
// streams before it are restored.
func TestARestoreThatFailsPartWayKeepsTheNodeFromStarting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	dir, manifest := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	broken := copyBackup(t, dir)
	last := len(manifest.Streams) - 1
	editManifest(t, broken, func(m map[string]any) {
		state := m["streams"].([]any)[last].(map[string]any)["state"].(map[string]any)
		state["last_seq"] = state["last_seq"].(float64) + 1
	})
	target := restoreTarget(t, boot)
	_, err := Restore(ctx, target, RestoreOptions{From: broken})
	if !errors.Is(err, ErrPartlyRestored) || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("a restore failing part way = %v, want ErrPartlyRestored naming -force", err)
	}
	if _, err := os.Stat(RestoreMarker(target)); err != nil {
		t.Fatalf("a restore failing part way left no marker: %v", err)
	}
	if _, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)}); !errors.Is(err, ErrRestoreIncomplete) {
		t.Fatalf("a start after a failed restore = %v, want ErrRestoreIncomplete", err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("a restore over a partly restored node without -force = %v, want ErrNotEmpty", err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, Force: true}); err != nil {
		t.Fatalf("the forced restore: %v", err)
	}
	if _, err := os.Stat(RestoreMarker(target)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a completed restore left its marker (%v)", err)
	}
	restored, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
	if err != nil {
		t.Fatalf("boot the node once the restore completed: %v", err)
	}
	restored.Stop(context.Background())
}

// ON AN EXTERNAL BROKER A FORCED RESTORE REPLACES THE BACKUP'S STREAMS AND
// THIS ENGINE'S, AND NO OTHER: a stream named as the engine names its own that
// the backup does not hold (a later timeline's) goes, one of somebody else's
// on the same broker survives, the refusal and the dry run list both, and the
// refusal says every node using the streams must stop.
func TestARestoreOntoAnExternalBrokerTouchesOnlyTheBackupsStreams(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	dir, manifest := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := natsjs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, natsjs.StreamConfig{Name: "ACME_OTHER", Subjects: []string{"acme.other.>"}}); err != nil {
		t.Fatalf("create somebody else's stream: %v", err)
	}
	target := restoreTarget(t, boot)
	target.Stream = config.Stream{Type: config.StreamNATS, URL: srv.URL(), Token: externaltest.Token}

	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
		t.Fatalf("restore onto the external broker: %v", err)
	}
	if _, err := js.CreateStream(ctx, natsjs.StreamConfig{Name: "CREWLET_LATER", Subjects: []string{"crewlet.later.>"}}); err != nil {
		t.Fatalf("create a later timeline's stream: %v", err)
	}
	report, err := Restore(ctx, target, RestoreOptions{From: dir, DryRun: true})
	if !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("a dry run onto the restored node = %v, want ErrNotEmpty", err)
	}
	want := []Leftover{{Name: "ACME_OTHER"}, {Name: "CREWLET_LATER", Replaced: true}}
	if !slices.Equal(report.Leftover, want) {
		t.Errorf("the dry run lists the streams the backup does not name as %+v, want %+v",
			report.Leftover, want)
	}
	_, err = Restore(ctx, target, RestoreOptions{From: dir})
	if !errors.Is(err, ErrNotEmpty) || !strings.Contains(err.Error(), "every node using them must be stopped") ||
		!strings.Contains(err.Error(), `"ACME_OTHER", which is not this engine's and is left untouched`) ||
		!strings.Contains(err.Error(), `"CREWLET_LATER", which the backup does not name and -force deletes`) {
		t.Fatalf("a second restore = %v, want ErrNotEmpty listing the leftover streams and "+
			"saying every node using them must stop", err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, Force: true}); err != nil {
		t.Fatalf("a forced restore onto the external broker: %v", err)
	}
	if _, err := js.Stream(ctx, "ACME_OTHER"); err != nil {
		t.Fatalf("somebody else's stream did not survive the forced restore: %v", err)
	}
	if _, err := js.Stream(ctx, "CREWLET_LATER"); !errors.Is(err, natsjs.ErrStreamNotFound) {
		t.Fatalf("the later timeline's stream survived the forced restore: %v", err)
	}
	for _, s := range manifest.Streams {
		if _, err := js.Stream(ctx, s.Name); err != nil {
			t.Errorf("the backup's stream %s is not on the external broker: %v", s.Name, err)
		}
	}
}

// offTheRecord takes nodes off record, as the time each entry stands does of itself.
func offTheRecord(ctx context.Context, t *testing.T, record coord.NodesAwayRecords, nodes ...string) {
	t.Helper()
	if err := writeAway(ctx, record, clockHere, func(away coord.NodesAway, now fleettime.Clock) (coord.NodesAway, error) {
		for _, node := range nodes {
			away = away.Without(node, now)
		}
		return away, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// ON THE NODE'S OWN BROKER A FORCED RESTORE REPLACES EVERY STREAM: whatever the
// replaced company's broker held, named by the backup or not, goes, so nothing
// of its timeline survives the restore.
func TestAForcedRestoreOntoTheNodesOwnBrokerReplacesEveryStream(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	target := restoreTarget(t, boot)
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
		t.Fatalf("the first restore: %v", err)
	}
	broker, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.JetStream().CreateStream(ctx, natsjs.StreamConfig{Name: "ACME_STALE",
		Subjects: []string{"acme.stale.>"}}); err != nil {
		t.Fatalf("create a stream the backup does not name: %v", err)
	}
	broker.Close()

	report, err := Restore(ctx, target, RestoreOptions{From: dir, DryRun: true})
	if !errors.Is(err, ErrNotEmpty) || !slices.Equal(report.Leftover, []Leftover{{Name: "ACME_STALE", Replaced: true}}) {
		t.Fatalf("a dry run = %v listing %+v, want ErrNotEmpty listing ACME_STALE as deleted", err, report.Leftover)
	}
	// ONCE: among the leftovers, not again among what the node holds.
	if slices.Contains(report.Held, "the stream ACME_STALE") || strings.Count(err.Error(), "ACME_STALE") != 1 {
		t.Errorf("the dry run lists ACME_STALE more than once: held %v, refusal %v", report.Held, err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, Force: true}); err != nil {
		t.Fatalf("the forced restore: %v", err)
	}
	if broker, err = openRestoreBroker(ctx, target, nil); err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	if _, err := broker.JetStream().Stream(ctx, "ACME_STALE"); !errors.Is(err, natsjs.ErrStreamNotFound) {
		t.Fatalf("a stream of the replaced company survived the forced restore: %v", err)
	}
}

// A STREAM THAT THE NODE'S OWN BROKER CAN'T OPEN IS SEEN AND REPLACED TOO, with what it kept of one beside its streams: a server that was in a
// cluster opens none of those kept in several copies there once it is alone, and one restored under such a name would begin with the messages
// that are there still. No server starts there for the look, which would mark the directory as one that its cluster takes back no more, and no
// other from then on. NOTHING GOES BEFORE THE MARKER IS THERE: who interrupts the restore by then, or whose marker can't be written, has all that
// the node held.
//
// Mutations: ask the broker what it holds; start it for the look; leave the directory to the broker, or what was kept beside; look without a
// claim; empty it before the marker is there, or for somebody who went away.
func TestAForcedRestoreReplacesAStreamThatTheNodesBrokerCantOpen(t *testing.T) {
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
	// WITHOUT ITS META FILE a stream is one that the server passes over as it starts, with its messages there.
	shut := manifest.Streams[slices.IndexFunc(manifest.Streams, func(s backup.StreamArtifact) bool {
		return s.Name == iamdomain.Domain{}.Stream().Name
	})]
	meta, err := filepath.Glob(filepath.Join(target.Stream.StoreDir, server.JetStreamStoreDir, "*", "streams", shut.Name, server.JetStreamMetaFile))
	if err != nil || len(meta) != 1 || shut.Messages == 0 {
		t.Fatalf("the premise: %s has %d messages, and its meta file is %v (%v)", shut.Name, shut.Messages, meta, err)
	}
	alone, beside := filepath.Join(target.Stream.StoreDir, "ran-alone"), filepath.Join(target.Stream.StoreDir, "last-whole", "ACME_KEPT", "msgs")
	if err = errors.Join(os.Remove(meta[0]), os.Remove(alone), os.MkdirAll(beside, 0o700)); err != nil {
		t.Fatal(err)
	}

	for _, opts := range []RestoreOptions{{From: dir, DryRun: true}, {From: dir}} {
		report, err := Restore(ctx, target, opts)
		if !errors.Is(err, ErrNotEmpty) || !slices.Contains(report.Held, "the stream "+shut.Name) || !slices.Contains(report.Leftover, Leftover{Name: "ACME_KEPT", Replaced: true}) {
			t.Errorf("a restore onto it (a dry run: %t) = %v listing %v and %v, want ErrNotEmpty listing %s and ACME_KEPT", opts.DryRun, err,
				report.Held, report.Leftover, shut.Name)
		}
	}

	// IN THREE COPIES, which it says last before it writes.
	three := copyBackup(t, dir)
	editManifest(t, three, func(m map[string]any) {
		for _, stream := range m["streams"].([]any) {
			stream.(map[string]any)["config"].(map[string]any)["num_replicas"] = 3
		}
	})
	gone, leave := context.WithCancel(ctx)
	defer leave()
	own, err := brokerOf(target)
	if err != nil {
		t.Fatal(err)
	}
	nowhere, link := *target, filepath.Join(t.TempDir(), "link")
	nowhere.Store.Path = filepath.Join(link, "crewlet.db") // In a directory that isn't there and can't be made.
	if err = os.Symlink(filepath.Join(t.TempDir(), "gone"), link); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		ctx  context.Context
		onto *config.Bootstrap
		said func(line string)
	}{
		"interrupted": {gone, target, func(line string) {
			if !strings.HasPrefix(line, "each stream is to be kept in 1 copy") {
				return
			}
			if claim, err := jetstream.ClaimStore(own); !errors.Is(err, jetstream.ErrStoreDirHeld) {
				claim.Release()
				t.Errorf("a broker could start on the directory after the restore looked at it (%v)", err)
			}
			leave()
		}},
		"without a marker": {ctx, &nowhere, func(string) {}},
	} {
		_, err := Restore(tc.ctx, tc.onto, RestoreOptions{From: three, Force: true, Progress: tc.said})
		held, unread := jetstream.StreamsKept(target.Stream.StoreDir)
		if err == nil || errors.Is(err, ErrPartlyRestored) || unread != nil || len(held) != len(manifest.Streams) {
			t.Errorf("a forced restore, %s = %v, with %q there (%v), want it to end with all %d streams there", name, err, held, unread, len(manifest.Streams))
		}
		if _, err = os.Stat(RestoreMarker(target)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a forced restore, %s, left the marker (%v)", name, err)
		}
	}
	if gone.Err() == nil {
		t.Error("the premise: the restore ended before somebody interrupted it")
	}
	if _, err = os.Stat(alone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a server was started on the directory before the restore began (%v)", err)
	}

	deleted, marked := false, false
	if _, err = Restore(ctx, target, RestoreOptions{From: dir, Force: true, Progress: func(line string) {
		if line == fmt.Sprintf(deletedStream, shut.Name) {
			_, unmarked := os.Stat(RestoreMarker(target))
			deleted, marked = true, unmarked == nil
		}
	}}); err != nil {
		t.Fatalf("the forced restore: %v", err)
	}
	if !deleted || !marked {
		t.Errorf("the forced restore says that it deleted %s: %t, with its marker there by then: %t", shut.Name, deleted, marked)
	}
	if _, err = os.Stat(beside); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("what the broker had kept beside its streams is still there after the forced restore (%v)", err)
	}
	broker, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	stream, err := broker.JetStream().Stream(ctx, shut.Name)
	if err != nil {
		t.Fatalf("%s isn't there after the forced restore: %v", shut.Name, err)
	}
	if got := stream.CachedInfo().State.Msgs; got != shut.Messages {
		t.Errorf("%s has %d messages after the forced restore, want the backup's %d", shut.Name, got, shut.Messages)
	}
}

// A RESTORE MINTS THE USAGE TOTALS A NEW EPOCH AND KEEPS THEIR SOURCE, and a
// boot and restart of the restored node move neither. Mutation: drop the
// renewal from the restore.
func TestARestoreMintsTheUsageTotalsANewEpochAndKeepsTheirSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	before, err := e.Backends().Fleet.AgreeUsageTotals(ctx, coord.MintUsageTotalsSeries(time.Now()))
	if err != nil {
		t.Fatalf("agree the usage totals series: %v", err)
	}
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	target := restoreTarget(t, boot)
	report, err := Restore(ctx, target, RestoreOptions{From: dir})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if report.BackupUsageTotalsEpoch != before.Epoch.Value || report.UsageTotalsEpoch == "" ||
		report.UsageTotalsEpoch == before.Epoch.Value {
		t.Fatalf("the restore reports epoch %q replacing %q, want a new one replacing the backup's %q",
			report.UsageTotalsEpoch, report.BackupUsageTotalsEpoch, before.Epoch.Value)
	}
	for _, step := range []string{"boot", "restart"} {
		restored, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
		if err != nil {
			t.Fatalf("%s the restored node: %v", step, err)
		}
		series, err := restored.Backends().Fleet.AgreeUsageTotals(ctx, coord.MintUsageTotalsSeries(time.Now()))
		restored.Stop(context.Background())
		if err != nil || series.Source.Value != before.Source.Value || series.Epoch.Value != report.UsageTotalsEpoch {
			t.Fatalf("after the %s the series is %+v (%v), want source %q and the restore's epoch %q", step,
				series, err, before.Source.Value, report.UsageTotalsEpoch)
		}
	}
}

// A RESTORE INTO A STORE DIRECTORY THAT DOES NOT EXIST YET takes both store
// locks, the node's and the replicated estate's in the one new directory, and
// the node boots; a restore -rename-node boots it under its new id.
func TestARestoreIntoANewDirectoryUnderAnotherIDBoots(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	target := restoreTarget(t, boot)
	target.Store.Path = filepath.Join(filepath.Dir(target.Store.Path), "not", "yet", "crewlet.db")
	target.Node.ID = "renamed-node"
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); !errors.Is(err, ErrNodeRenamed) {
		t.Fatalf("a restore under another node id without -rename-node = %v, want ErrNodeRenamed", err)
	}
	if _, err := os.Stat(filepath.Dir(target.Store.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused restore created the store directory (%v)", err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, RenameNode: true}); err != nil {
		t.Fatalf("restore -rename-node into a new directory: %v", err)
	}
	restored, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
	if err != nil {
		t.Fatalf("boot the renamed node: %v", err)
	}
	defer restored.Stop(context.Background())
	if got := restored.Node().ID(); got != "renamed-node" {
		t.Fatalf("the restored node runs as %q, want its new id renamed-node", got)
	}
}

// A WRONG OBJECT STORE REFUSES BEFORE THE MARKER: the restore reaches the
// bucket before its first write, so a store it cannot reach leaves the node
// without a marker and able to take a corrected restore.
func TestARestoreThatCannotReachItsObjectStoreLeavesNoMarker(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	bucket := s3fake.Start(t, "acme-files")
	target := restoreTarget(t, boot)
	target.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
		Endpoint: bucket.URL, Region: "us-east-1", Bucket: "no-such-bucket", PathStyle: true,
		AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret",
	}}
	_, err := Restore(t.Context(), target, RestoreOptions{From: dir})
	if err == nil || errors.Is(err, ErrPartlyRestored) || !strings.Contains(err.Error(), "store.objects.s3") {
		t.Fatalf("a restore onto an unreachable bucket = %v, want the object store's refusal "+
			"before the first write", err)
	}
	if _, err := os.Stat(RestoreMarker(target)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refusal before the first write left a marker (%v)", err)
	}
}

// A BACKUP WITHOUT STREAMS STILL POINTS THE OBJECT STORE RECORD: a node on an
// external broker backs up its store files alone, the cluster's streams are
// restored there (here, they never left), and a restore onto a node whose
// bucket is another points the record the cluster holds at it, and takes the
// old one out of the settings of the whole fleet. While a node still holds a
// presence lease on that broker, the restore is refused.
func TestARestoreOfABackupWithoutStreamsPointsTheObjectStoreRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	bucketA, bucketB := s3fake.Start(t, "acme-files"), s3fake.Start(t, "acme-files")
	onBucket := func(b *config.Bootstrap, url string) {
		b.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
			Endpoint: url, Region: "us-east-1", Bucket: "acme-files", PathStyle: true,
			AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret",
		}}
	}
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		b.Node.ID = coverageNodeID
		b.Stream = config.Stream{Type: config.StreamNATS, URL: srv.URL(), Token: externaltest.Token}
		onBucket(b, bucketA.URL)
	})
	written, err := e.IAMWriter().InvalidateAll(ctx, statelog.NewOpID(time.Now(), "restore-record"),
		"a record on one log")
	if err != nil {
		t.Fatalf("write a record to the identity log: %v", err)
	}
	if err := e.WaitReached(ctx, written.Result.Position); err != nil {
		t.Fatalf("apply the identity record: %v", err)
	}
	dir, manifest := backUp(t, e)
	if len(manifest.Streams) != 0 {
		t.Fatalf("a node on an external broker backed up %d streams, want none", len(manifest.Streams))
	}
	boot := *e.boot
	target := restoreTarget(t, boot)
	target.Stream = boot.Stream
	onBucket(target, bucketB.URL)
	e.StopInstead() // By what runs it, so that nobody waits for it.
	e.Stop(context.Background())

	// WHILE A NODE HOLDS A PRESENCE LEASE ON THE BROKER it is using the
	// streams, and the restore is refused naming it.
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := natsjs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	leases, err := kv.Open(ctx, js, js, coordinationStoresOf(target).leases)
	if err != nil {
		t.Fatal(err)
	}
	lease, _, err := leases.TryAcquire(ctx, coord.NodeResource("acme-node"),
		coord.AcquireOptions{Owner: "acme-node", TTL: leaseTTL(target)})
	if err != nil || lease == nil {
		t.Fatalf("take a presence lease: %v", err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, DryRun: true}); !errors.Is(err, ErrNodesRunning) ||
		!strings.Contains(err.Error(), "acme-node") {
		t.Fatalf("a restore while a node holds a presence lease = %v, want ErrNodesRunning naming it", err)
	}
	if _, err := leases.Release(ctx, lease.Resource, lease.Owner, lease.Epoch); err != nil {
		t.Fatalf("release the presence lease: %v", err)
	}

	// AND WHILE ONE IS ONLY AWAY: it runs without a lease, or comes back.
	record, err := kv.FindPositions(ctx, js, coordinationStoresOf(target).fleet)
	if err != nil {
		t.Fatal(err)
	}
	drained, stopped, lapsed := isAway("other-node", coord.AwayDrained), isAway("third-node", coord.AwayGone),
		isAway("old-node", coord.AwayDrained)
	drained.Reason, lapsed.Until = coord.AwayDrain, clockHere().DeadlineIn(-time.Hour)
	writesAway(ctx, t, record, drained, stopped, lapsed)
	_, err = Restore(ctx, target, RestoreOptions{From: dir, DryRun: true})
	if !errors.Is(err, ErrNodesRunning) || strings.Contains(err.Error(), "old-node") ||
		!strings.Contains(err.Error(), "other-node is drained and third-node is restarting (it has stopped, and is "+
			"waited for until "+stopped.Until.Shown().UTC().Format(time.RFC3339)+")") {
		t.Fatalf("a restore while nodes are only away = %v, want ErrNodesRunning saying what each does", err)
	}
	offTheRecord(ctx, t, record, "other-node", "third-node")

	// A CLUSTER WHOSE STREAMS WERE NOT RESTORED FIRST is refused, naming them.
	empty := restoreTarget(t, boot)
	empty.Stream = config.Stream{Type: config.StreamNATS, URL: externaltest.Start(t, queue.MaxPayloadBytes).URL(),
		Token: externaltest.Token}
	onBucket(empty, bucketB.URL)
	if _, err := Restore(ctx, empty, RestoreOptions{From: dir}); !errors.Is(err, ErrRestoreTarget) ||
		!strings.Contains(err.Error(), "CREWLET_IAM_LOG") || !strings.Contains(err.Error(), "nats account restore") {
		t.Fatalf("a backup without streams onto a cluster without its logs = %v, want ErrRestoreTarget "+
			"naming the logs", err)
	}

	fleet, err := kv.OpenFleet(ctx, js, coordinationStoresOf(target).fleet)
	if err != nil {
		t.Fatal(err)
	}
	told, err := json.Marshal(map[string]any{"store": map[string]any{"objects": config.StoreObjects{Backend: config.ObjectBackendS3,
		S3: config.S3Bucket{Endpoint: bucketA.URL, Region: "us-east-1", Bucket: "acme-files", PathStyle: true}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, setErr := fleet.SetFleetSettings(ctx, coord.FleetSettings{Settings: told, By: "alice", ByKind: iam.ActorHuman,
		At: time.Now().UTC()}); setErr != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, setErr)
	}
	report, err := Restore(ctx, target, RestoreOptions{From: dir})
	if err != nil {
		t.Fatalf("restore a backup without streams: %v", err)
	}
	if old := boot.Store.Objects.Identity(); report.MovedObjectStore != old || report.UntoldObjectStore != old {
		t.Fatalf("the restore moved the object store record from %q and took %q out of the settings, want the backed-up node's %q for both",
			report.MovedObjectStore, report.UntoldObjectStore, old)
	}
}

// BOTH STORE LOCKS ARE TAKEN IN A DIRECTORY THAT DID NOT EXIST, the node's and
// the replicated estate's beside it: the second path's directory exists once
// the first is made, and must not be read as one already held. ASKED BY A
// SECOND PROCESS, the only asker a store lock refuses (this process's own
// claim is shared): each path is locked while the restore holds it, and free
// once it lets go.
func TestARestoreHoldsBothStoreLocksInANewDirectory(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "not", "yet")
	node, replicated := filepath.Join(dir, "crewlet.db"), filepath.Join(dir, "crewlet-replicated.db")
	locks := &storeLocks{held: map[string]func(){}}
	defer locks.release()
	if err := locks.holdExisting(false, node, replicated); err != nil {
		t.Fatal(err)
	}
	if err := locks.holdNew(node, replicated); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{node, replicated} {
		if code, out := probeInSubprocess(t, path); code != probeLocked {
			t.Errorf("a second process probing %s exits %d (%s), want %d: the restore does not "+
				"hold its lock", path, code, out, probeLocked)
		}
	}
	locks.release()
	for _, path := range []string{node, replicated} {
		if code, out := probeInSubprocess(t, path); code != 0 {
			t.Errorf("a second process probing %s once the restore let go exits %d (%s), want 0",
				path, code, out)
		}
	}
}

// ProbeStoreEnv names the store path the test binary, re-executed as a second
// process, probes ([RunStoreProbe]) instead of running tests.
const ProbeStoreEnv = "CREWLET_TEST_PROBE_STORE"

// probeLocked is the exit status of a probe that found the store locked.
const probeLocked = 3

// RunStoreProbe is the second process: store.Probe on path, answered as an
// exit status, 0 free, [probeLocked] locked, 4 any other failure.
func RunStoreProbe(path string) int {
	err := store.Probe(path)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, store.ErrLocked):
		fmt.Println(err)
		return probeLocked
	}
	fmt.Println(err)
	return 4
}

// probeInSubprocess re-executes the test binary to probe path from another
// process, with the race runtime's exit sleep off, and answers its exit status
// and output.
func probeInSubprocess(t *testing.T, path string) (int, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=NoSuchTest")
	cmd.Env = append(os.Environ(), procgrouptest.GORACE+"="+procgrouptest.StandInRaceOptions(),
		ProbeStoreEnv+"="+path)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	}
	t.Fatalf("run the probe: %v", err)
	return -1, ""
}

// A DRY RUN CHANGES NOTHING ON AN EXTERNAL BROKER: reading the presence leases
// creates no coordination bucket and leaves the lease bucket's age as it was.
func TestADryRunOntoAnExternalBrokerChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := natsjs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(ctx, natsjs.KeyValueConfig{Bucket: kv.LeasesBucket(""), TTL: time.Minute}); err != nil {
		t.Fatalf("create a lease bucket: %v", err)
	}
	streamsOn := func() map[string]time.Duration {
		out := map[string]time.Duration{}
		for info := range js.ListStreams(ctx).Info() {
			out[info.Config.Name] = info.Config.MaxAge
		}
		return out
	}
	before := streamsOn()
	target := restoreTarget(t, boot)
	target.Stream = config.Stream{Type: config.StreamNATS, URL: srv.URL(), Token: externaltest.Token}
	// Refused, since the lease bucket is named as the engine names its own:
	// what is asked is that reading it changed nothing.
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, DryRun: true}); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("a dry run onto the external broker = %v, want ErrNotEmpty over the lease bucket", err)
	}
	if after := streamsOn(); !maps.Equal(before, after) {
		t.Fatalf("the dry run changed the broker's streams from %v to %v", before, after)
	}
}

// A MANIFEST REWRITTEN WHILE THE BACKUP IS VERIFIED IS REFUSED: the checks made
// on its first read must hold for the manifest every later step reads.
func TestAManifestChangedDuringVerificationIsRefused(t *testing.T) {
	t.Parallel()
	e := mixedNode(t)
	dir, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	changed := copyBackup(t, dir)
	target := restoreTarget(t, boot)
	_, err := Restore(t.Context(), target, RestoreOptions{From: changed, manifestRead: func() {
		editManifest(t, changed, func(m map[string]any) { m["node_id"] = "another-node" })
	}})
	if !errors.Is(err, backup.ErrUnverified) || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("a manifest changed during verification = %v, want ErrUnverified", err)
	}
	wroteNothing(t, target)
}
