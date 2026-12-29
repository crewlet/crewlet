package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/store"
)

// offsiteIn names srv's bucket as `backup.offsite`, under a prefix nodes share.
func offsiteIn(srv *s3fake.Server) config.BackupOffsite {
	return config.BackupOffsite{S3: config.S3Bucket{Endpoint: srv.URL, Region: "us-east-1", Bucket: srv.Bucket(),
		Prefix: "crewlet/", PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}}
}

// copyingNode is a running node told to copy its backups into srv's bucket, which lets it
// reach its own part of that alone. Its own loop is stopped, so a case says when to look.
func copyingNode(t *testing.T, srv *s3fake.Server) *Engine {
	t.Helper()
	srv.AllowOnly("crewlet/" + coverageNodeID + "/")
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		b.Node.ID = coverageNodeID
		b.Backup.Offsite = offsiteIn(srv)
	})
	if e.copyLoop == nil {
		t.Fatal("a node told of a bucket copies nothing to it")
	}
	e.copyLoop.stop()
	return e
}

// A NODE TOLD OF A BUCKET COPIES ITS BACKUPS THERE, under its own id, and says so on its
// record. What is there is what a node is restored from when this one is gone, with its
// configuration and its keyring and nothing else of it.
//
// Mutations: leave the node id out of its part of the bucket; leave the copies out of the
// record; restore onto a node without looking whether it holds a company.
func TestANodesCopiesOutliveIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := s3fake.Start(t, "acme-backups")
	e := copyingNode(t, srv)
	record := func() coord.BackupCopies {
		t.Helper()
		at := recordedRows(t, e.statusRecordRows(ctx)).Backups
		if at == nil || at.Copies == nil {
			t.Fatalf("the node's record says nothing of its copies: %+v", at)
		}
		return *at.Copies
	}
	area := "s3://acme-backups/crewlet/" + coverageNodeID + "/"
	if at := record(); at.Where != area || at.Kept != 0 || !at.Since.IsZero() || at.Failure != "" {
		t.Errorf("a node with nothing to copy records %+v, want none under %s", at, area)
	}
	dir, _, err := e.Backups().TakeNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.ownCopies.Load().Run(ctx)
	if at := record(); at.Kept != 1 || at.Newest.IsZero() || at.Failure != "" || at.Overdue || !at.Since.IsZero() {
		t.Fatalf("a node whose backup is in the bucket records %+v", at)
	}

	boot := *e.boot
	e.Stop(context.Background())
	target := restoreTarget(t, boot)
	copies, err := BackupCopies(ctx, target, coverageNodeID)
	if err != nil || len(copies) != 1 || copies[0].Address != area+filepath.Base(dir) || copies[0].Taken.IsZero() {
		t.Fatalf("the bucket lists %+v (%v), want the one of %s", copies, err, dir)
	}
	report, err := Restore(ctx, target, RestoreOptions{From: copies[0].Address})
	if err != nil {
		t.Fatalf("restore %s: %v", copies[0].Address, err)
	}
	if report.Fetched != "" || !databaseAt(target.Store.Path) || report.Manifest.NodeID != coverageNodeID {
		t.Errorf("the restore reports %+v", report)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(target.Store.Path), "restoring")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a completed restore leaves something of what it fetched (%v)", err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: copies[0].Address}); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("a second restore onto it = %v, want %v", err, ErrNotEmpty)
	}
}

// A BUCKET THAT CANNOT BE REACHED STOPS NOTHING ELSE: the node starts and backs itself up,
// and its record carries the bucket's answer for whoever repairs it. What the bucket is to
// keep is its own setting, not the node's disk's.
//
// Mutations: open the bucket as the node starts; drop the reason; keep there what the
// node's disk does.
func TestABucketThatCannotBeReachedStopsNoNode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := s3fake.Start(t, "acme-backups")
	none := 0
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		b.Node.ID = coverageNodeID
		b.Backup.KeepLast, b.Backup.Offsite = 9, offsiteIn(srv)
		b.Backup.Offsite.S3.Bucket = "no-such-bucket"
		b.Backup.Offsite.KeepLast, b.Backup.Offsite.KeepDaily = 2, &none
	})
	e.copyLoop.stop()
	if got, want := e.backupCopies(e.ownBackups.Load(), time.Now).Keep, (backupschedule.Keep{Last: 2}); got != want {
		t.Errorf("the bucket is to keep %+v, want %+v", got, want)
	}
	if _, _, err := e.Backups().TakeNow(ctx); err != nil {
		t.Fatal(err)
	}
	e.ownCopies.Load().Run(ctx)
	at := recordedRows(t, e.statusRecordRows(ctx)).Backups
	if at == nil || at.Kept != 1 || at.Copies == nil || at.Copies.Kept != 0 || at.Copies.Since.IsZero() ||
		!strings.Contains(at.Copies.Failure, "no-such-bucket") || at.Copies.Overdue {
		t.Errorf("the node records %+v (%+v), want its backup, and why the bucket has none", at, at.Copies)
	}
}

// NO BACKUP IS COPIED TO WHERE THE COMPANY'S FILES ARE OR ARE TO BE, whichever store of the record's that is: its copier would take them for what a
// stop left of its own, and remove them. One that this build can't tell from there holds the copies up too.
//
// Mutations: copy whatever the record names; look at the store that new files go into alone; pass over one that can't be read.
func TestNoBackupIsCopiedToWhereTheFilesAre(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "acme-files")
	e := copyingNode(t, srv)
	apart := e.backupCopies(e.ownBackups.Load(), time.Now).Apart
	if err := apart(); err != nil {
		t.Fatalf("with no file there its copies are held up over %v", err)
	}
	for _, tc := range []struct{ next, says string }{
		{string(toldEntry(t, config.StoreObjects{Backend: config.ObjectBackendS3, S3: offsiteIn(srv).S3}).Settings), "backup.offsite.s3"},
		{`{"backend":"tape"}`, "can't read"},
	} {
		kept, record := e.backends.Objects.Kept(), e.backends.Objects.Record()
		record.Next = &coord.ObjectBackend{Settings: json.RawMessage(tc.next)}
		if _, ok, err := e.backends.Fleet.SetObjectBackends(t.Context(), record); err != nil || !ok {
			t.Fatalf("SetObjectBackends = (%v, %v)", ok, err)
		}
		if moved, err := e.backends.Objects.Moved(t.Context(), kept); err != nil || !moved {
			t.Fatalf("the node hears of it: (%v, %v)", moved, err)
		}
		if err := apart(); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("with the files to go to %s its copies are held up over %v, want %s", tc.next, err, tc.says)
		}
	}
}

// WHAT A COPY'S MANIFEST AND THE NODE CAN REFUSE IS REFUSED BEFORE THE FETCH, which may be
// hours: another node's backup, a key the node has not, files of another kind of object
// store, streams that the broker hasn't the room for, by its own limit or by the disk's, a
// company there already, and an address in no bucket this node names.
//
// Mutation: check any of them after the fetch.
func TestACopyThatCannotBeRestoredIsNotFetched(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := s3fake.Start(t, "acme-backups")
	e := copyingNode(t, srv)
	dir, _, err := e.Backups().TakeNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.ownCopies.Load().Run(ctx)
	boot := *e.boot
	e.Stop(context.Background())
	copies, err := BackupCopies(ctx, &boot, coverageNodeID)
	if err != nil || len(copies) != 1 {
		t.Fatalf("the bucket lists %+v (%v)", copies, err)
	}
	address := copies[0].Address
	another := func(name string, edit func(m map[string]any)) string {
		t.Helper()
		as := copyBackup(t, dir)
		editManifest(t, as, edit)
		body, readErr := os.ReadFile(filepath.Join(as, backup.ManifestName))
		if readErr != nil {
			t.Fatal(readErr)
		}
		srv.Put("crewlet/"+coverageNodeID+"/"+name+"/"+backup.ManifestName, body)
		return strings.TrimSuffix(address, filepath.Base(address)) + name
	}
	// ONE WITH FILES OF THE COMPANY'S, on the broker's own store.
	onNATS := another("with-files", func(m map[string]any) {
		m["objects"] = map[string]any{"stream": "OBJ_crewlet_files", "objects": 1, "bytes": 1}
	})
	// ONE THAT LEAVES THE BROKER TOO LITTLE of the disk once it is there: its databases take 40 % of what is free, a log wants
	// 60 %, and the broker may have three quarters of what is free as it starts.
	free, err := machine.FreeBytes(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fills := another("fills-the-disk", func(m map[string]any) {
		m["stores"].([]any)[0].(map[string]any)["bytes"] = free / 10 * 4
		for i, s := range m["streams"].([]any) {
			most := int64(0)
			if i == 0 {
				most = free / 10 * 6
			}
			s.(map[string]any)["config"].(map[string]any)["max_bytes"] = most
		}
	})
	for name, tc := range map[string]struct {
		amend func(b *config.Bootstrap)
		from  string
		want  error
	}{
		"another node": {func(b *config.Bootstrap) { b.Node.ID = "node-z" }, address, ErrNodeRenamed},
		"a key it has not": {func(b *config.Bootstrap) {
			b.Secrets.Keys = slices.Clone(b.Secrets.Keys)
			b.Secrets.Keys[0].ID, b.Secrets.ActiveKeyID = "another", "another"
		}, address, ErrKeyMissing},
		"another object store": {func(b *config.Bootstrap) {
			b.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3, S3: offsiteIn(srv).S3}
		}, onNATS, ErrRestoreTarget},
		"a broker too small":   {func(b *config.Bootstrap) { b.Stream.StoreMaxBytes = 1 << 20 }, address, ErrRestoreTarget},
		"a disk that it fills": {func(b *config.Bootstrap) { b.Stream.StoreMaxBytes = 0 }, fills, ErrRestoreTarget},
		"a company there": {func(b *config.Bootstrap) {
			if err := os.WriteFile(b.Store.Path, []byte("rows"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, address, ErrNotEmpty},
		"a node with no data":  {func(b *config.Bootstrap) { b.Node.Roles = []string{"seats"} }, address, ErrNoRestoreHere},
		"no bucket named":      {func(b *config.Bootstrap) { b.Backup.Offsite = config.BackupOffsite{} }, address, ErrNoCopy},
		"another bucket":       {nil, strings.Replace(address, "acme-", "other-", 1), ErrNoCopy},
		"a node, and no copy":  {nil, strings.TrimSuffix(address, filepath.Base(address)), ErrNoCopy},
		"a file inside a copy": {nil, address + "/manifest.json", ErrNoCopy},
		"no such copy":         {nil, address + "0", backup.ErrUnverified},
	} {
		target := restoreTarget(t, boot)
		if tc.amend != nil {
			tc.amend(target)
		}
		report, err := Restore(ctx, target, RestoreOptions{From: tc.from})
		if !errors.Is(err, tc.want) || report.Fetched != "" {
			t.Errorf("%s: Restore answers %v and fetched to %q, want %v before any fetch", name, err, report.Fetched, tc.want)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(target.Store.Path), "restoring")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: a refused restore made room for a copy (%v)", name, err)
		}
	}
}

// A FAILED RESTORE KEEPS WHAT IT FETCHED, and the next goes on from it, asking the bucket
// only for what is not there.
//
// Mutation: remove it, or fetch it all again.
func TestAFailedRestoreKeepsWhatItFetched(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := s3fake.Start(t, "acme-backups")
	e := copyingNode(t, srv)
	if _, _, err := e.Backups().TakeNow(ctx); err != nil {
		t.Fatal(err)
	}
	e.ownCopies.Load().Run(ctx)
	boot := *e.boot
	e.Stop(context.Background())
	copies, err := BackupCopies(ctx, &boot, coverageNodeID)
	if err != nil || len(copies) != 1 {
		t.Fatalf("the bucket lists %+v (%v)", copies, err)
	}
	target := restoreTarget(t, boot)
	report, err := Restore(ctx, target, RestoreOptions{From: copies[0].Address, DryRun: true})
	if err != nil || report.Fetched == "" {
		t.Fatalf("the dry run reports %+v (%v), want where the copy is", report, err)
	}
	if _, err := backup.ReadManifest(report.Fetched); err != nil {
		t.Errorf("what the dry run fetched is no backup: %v", err)
	}
	// ITS OWN BROKER'S DIRECTORY IS A FILE, which only the restore itself meets.
	if err := os.WriteFile(target.Stream.StoreDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read := srv.RequestsOf("GetObject")
	failed, err := Restore(ctx, target, RestoreOptions{From: copies[0].Address})
	if err == nil || failed.Fetched != report.Fetched {
		t.Fatalf("a restore into a broken broker reports %+v (%v), want where the copy still is", failed, err)
	}
	// The manifest twice: to check it, and with what it names.
	if more := srv.RequestsOf("GetObject") - read; more != 2 {
		t.Errorf("the second try read %d objects, want the manifest alone, twice", more)
	}
	if err := os.Remove(target.Stream.StoreDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: copies[0].Address}); err != nil {
		t.Errorf("the third try: %v", err)
	}
}

// A DISK THAT CANNOT HOLD WHAT IS FETCHED AND WHAT IS RESTORED FROM IT is refused before
// the first byte, saying what both come to, with what an earlier try left there counted.
//
// Mutations: weigh the copy alone; count what is there again.
func TestACopyTheDiskCannotRestoreIsRefused(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	at := t.TempDir()
	b.Store.Path = filepath.Join(at, "crewlet.db")
	b.Stream.StoreDir = filepath.Join(at, "stream")
	into := filepath.Join(at, "restoring", "node-a-one")
	const exbibyte = 1 << 60
	sized := func(databases int64) backup.Manifest {
		return backup.Manifest{Stores: []backup.StoreArtifact{{Estate: store.EstateReplicated, Bytes: databases}}}
	}
	err := roomToRestore(&b, sized(exbibyte), into)
	if !errors.Is(err, ErrNoRestoreRoom) || !strings.Contains(err.Error(), objstore.SizeWords(2*exbibyte)) {
		t.Errorf("an exbibyte of databases answers %v, want both the copy and the databases counted", err)
	}
	if err := roomToRestore(&b, sized(1), into); err != nil {
		t.Errorf("a byte answers %v", err)
	}
	// THE COMPANY'S FILES are written again where they go into the broker, and not where they go into a bucket.
	files := backup.Manifest{Objects: &backup.ObjectArtifact{Dir: "objects", Bytes: exbibyte}}
	inBucket := b
	inBucket.Store.Objects.Backend = config.ObjectBackendS3
	for want, on := range map[int64]*config.Bootstrap{2 * exbibyte: &b, exbibyte: &inBucket} {
		if err := roomToRestore(on, files, into); !errors.Is(err, ErrNoRestoreRoom) || !strings.Contains(err.Error(), objstore.SizeWords(want)) {
			t.Errorf("an exbibyte of files onto %s answers %v, want room for %s", on.Store.Objects.Identity(), err, objstore.SizeWords(want))
		}
	}
	if err := os.MkdirAll(into, 0o700); err != nil {
		t.Fatal(err)
	}
	// FOUR TEBIBYTES ARE THERE ALREADY, a file with a hole in it, and nothing is restored
	// beside them.
	const there = 4 << 40
	events := filepath.Join(into, "events.snapshot")
	if err := os.WriteFile(events, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(events, there); err != nil {
		t.Fatal(err)
	}
	b.Stream.URL = "nats://broker.example:4222"
	if err := roomToRestore(&b, backup.Manifest{Streams: []backup.StreamArtifact{{Bytes: there}}}, into); err != nil {
		t.Errorf("a copy that is all there already answers %v", err)
	}
}

// NOTHING IS COPIED WHERE NOTHING IS TAKEN: a node whose schedule is off leaves its bucket
// alone.
func TestANodeWithNoScheduleCopiesNothing(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "acme-backups")
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		off := false
		b.Backup.Enabled = &off
		b.Backup.Offsite = offsiteIn(srv)
	})
	if e.copyLoop != nil || e.copyStatus() != nil {
		t.Error("a node with no schedule copies its backups")
	}
}
