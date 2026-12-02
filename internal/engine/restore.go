package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrNoRestoreHere refuses a restore onto a node that cannot take one alone: a
// node holding no data, and a member of a clustered broker, which started alone
// never reaches the quorum its streams need. Its message names the way round.
var ErrNoRestoreHere = errors.New("engine: a backup cannot be restored onto this node alone")

// ErrRestoreTarget refuses a restore whose backup does not fit the node's
// configuration: its files on another kind of object store, or its stream
// estate where the node has none to put it.
var ErrRestoreTarget = errors.New("engine: the backup does not fit this node's configuration")

// ErrNotEmpty refuses a restore onto a node that already holds a company: a
// store file, a stream the backup names, or an unfinished restore's marker.
// [RestoreOptions.Force] replaces it.
var ErrNotEmpty = errors.New("engine: the node already holds a company")

// ErrNodeRenamed refuses a backup taken on another node id than the target's,
// unless [RestoreOptions.RenameNode] says so.
var ErrNodeRenamed = errors.New("engine: the backup was taken on another node")

// ErrKeyMissing refuses a restore onto a node whose keyring lacks a key the
// backup's sealed values and signed records may be under.
var ErrKeyMissing = errors.New("engine: the node's keyring lacks a key the backup needs")

// ErrPartlyRestored wraps every failure after a restore's first write: the
// node holds part of the backup and its marker ([RestoreMarker]) keeps it from
// starting until a restore completes.
var ErrPartlyRestored = errors.New("engine: the node is partly restored; do not start it; " +
	"run `crewlet restore -force` again")

// ErrRestoreIncomplete refuses to start a node whose last restore did not
// finish ([RestoreMarker]).
var ErrRestoreIncomplete = errors.New("engine: a restore onto this node did not finish")

// RestoreOptions is one restore of a backup onto a stopped node.
type RestoreOptions struct {
	// From is the backup directory.
	From string
	// DryRun verifies the backup and reports what the restore would replace,
	// writing nothing.
	DryRun bool
	// Force replaces what the node already holds: its store files and the
	// streams the backup names.
	Force bool
	// RenameNode restores a backup taken on another node id under this
	// node's own (docs/guides/backup.md, "Restoring").
	RenameNode bool
	// Progress receives a line per finished step; nil reports nothing.
	Progress backup.Progress
}

// RestoreReport is what a restore found and did.
type RestoreReport struct {
	// Manifest is the backup's.
	Manifest backup.Manifest
	// Held is what the node held before the restore: its store files, the
	// streams the backup names that its broker holds, and an unfinished
	// restore's marker, each named. A forced restore replaced them.
	Held []string
	// Broker names where the streams went, empty when the backup has none.
	Broker string
	// Objects is what the restore wrote into an `s3` object store.
	Objects backup.ObjectsRestored
	// MovedObjectStore is the object store the backup's record named, when
	// the restore pointed that record at this node's store instead.
	MovedObjectStore string
}

// RestoreMarker is the file a restore writes beside the node's store before
// its first write and removes once it completes: while it exists the node is
// partly restored, and its engine refuses to start.
func RestoreMarker(b *config.Bootstrap) string { return b.Store.Path + ".restore-incomplete" }

// refuseUnfinishedRestore is the start's check of [RestoreMarker].
func refuseUnfinishedRestore(b *config.Bootstrap) error {
	if b.Store.Scratch || b.Store.Path == "" {
		return nil
	}
	if _, err := os.Stat(RestoreMarker(b)); err == nil {
		return fmt.Errorf("%w: %s says so, and the node holds part of a backup. Run "+
			"`crewlet restore -force` with the backup again, and start the node once it completes",
			ErrRestoreIncomplete, RestoreMarker(b))
	}
	return nil
}

// Restore puts the backup in opts.From back onto the node configured as b,
// whose engine is stopped: it verifies the whole backup and that it fits the
// node (object store, keyring, node id) first, refuses a node already holding
// a company unless forced, then restores the objects, the streams, the object
// store's record and, last, the store files. docs/guides/backup.md,
// "Restoring", is the procedure.
//
// THE NODE'S STORE LOCKS ARE HELD THROUGHOUT and its broker's directory lock
// while the streams are restored, so an engine starting part way is refused,
// and so is a start after a failure, by the marker.
func Restore(ctx context.Context, b *config.Bootstrap, opts RestoreOptions) (RestoreReport, error) {
	if err := restorable(b); err != nil {
		return RestoreReport{}, err
	}
	v, err := VerifyBackup(ctx, opts.From, opts.Progress)
	if err != nil {
		return RestoreReport{}, err
	}
	m := v.Manifest()
	report := RestoreReport{Manifest: m}
	if err = fits(b, m); err != nil {
		return report, err
	}
	if err = keysHeld(b, m); err != nil {
		return report, err
	}
	if err = sameNode(b, m, opts.RenameNode); err != nil {
		return report, err
	}

	nodePath := b.Store.Path
	replicatedPath := store.ReplicatedPath(nodePath, b.Store.ReplicatedPath)
	locks := &storeLocks{}
	defer locks.release()
	if err = locks.holdExisting(opts.DryRun, nodePath, replicatedPath); err != nil {
		return report, err
	}
	for _, path := range []string{nodePath, replicatedPath} {
		if databaseAt(path) {
			report.Held = append(report.Held, "the store file "+path)
		}
	}
	if _, statErr := os.Stat(RestoreMarker(b)); statErr == nil {
		report.Held = append(report.Held, "an unfinished restore ("+RestoreMarker(b)+")")
	}

	var broker *jetstream.Coordination
	defer func() { broker.Close() }()
	var existing []string
	if brokerMayHold(b) {
		if broker, err = openRestoreBroker(ctx, b); err != nil {
			return report, err
		}
		if existing, err = namedStreams(ctx, broker, m); err != nil {
			return report, err
		}
		for _, name := range existing {
			report.Held = append(report.Held, "the stream "+name)
		}
	}
	if len(report.Held) > 0 && !opts.Force {
		return report, fmt.Errorf("%w: it holds %s. Restore onto a fresh node, or pass "+
			"-force to replace what it holds with the backup%s", ErrNotEmpty,
			words.And(report.Held), externalNote(broker))
	}
	if opts.DryRun {
		return report, nil
	}

	// THE FIRST WRITE: the directories, then the marker, which only a
	// completed restore removes.
	if err = locks.holdNew(nodePath, replicatedPath); err != nil {
		return report, err
	}
	if err = writeMarker(b, opts.From); err != nil {
		return report, err
	}
	if note := externalNote(broker); note != "" {
		opts.Progress.Say("%s", strings.TrimPrefix(note, ". "))
	}
	if err = restoreAll(ctx, b, v, &report, broker, existing, opts.Progress); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if err = v.PlaceStores(ctx, nodePath, replicatedPath, opts.Progress); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if err = os.Remove(RestoreMarker(b)); err != nil {
		return report, fmt.Errorf("%w: remove %s: %w", ErrPartlyRestored, RestoreMarker(b), err)
	}
	return report, nil
}

// restoreAll restores the objects, the streams and the object store's record,
// reaching the broker when an earlier step has not.
func restoreAll(ctx context.Context, b *config.Bootstrap, v backup.Verified, report *RestoreReport,
	broker *jetstream.Coordination, existing []string, progress backup.Progress) error {
	var err error
	if b.Store.Objects.BackendOrDefault() == config.ObjectBackendS3 {
		s3 := b.Store.Objects.S3
		target, openErr := s3obj.Open(ctx, s3obj.Config{
			Endpoint: s3.Endpoint, Region: s3.Region, Bucket: s3.Bucket, Prefix: s3.Prefix,
			PathStyle: s3.PathStyle, AccessKeyID: s3.AccessKeyID, SecretAccessKey: s3.SecretAccessKey,
		})
		if openErr != nil {
			return fmt.Errorf("engine: the object store (store.objects.s3): %w", openErr)
		}
		if report.Objects, err = v.RestoreObjects(ctx, target, progress); err != nil {
			return err
		}
	}
	if broker == nil {
		if broker, err = openRestoreBroker(ctx, b); err != nil {
			return err
		}
		defer broker.Close()
	}
	if len(v.Manifest().Streams) > 0 {
		report.Broker = broker.Where()
		for _, name := range existing {
			if err = broker.JetStream().DeleteStream(ctx, name); err != nil {
				return fmt.Errorf("engine: delete the stream %s the node held: %w", name, err)
			}
			progress.Say("deleted the stream %s the node held", name)
		}
		if err = v.RestoreStreams(ctx, broker.Conn(), broker.API(), progress); err != nil {
			return err
		}
	}
	// WITH OR WITHOUT STREAMS IN THE BACKUP: on an external broker the record
	// came back with the cluster's own restore, done before this one.
	if report.MovedObjectStore, err = pointObjectStore(ctx, b, broker); err != nil {
		return err
	}
	if report.MovedObjectStore != "" {
		progress.Say("pointed the fleet's object store record at %s (the backup named %s)",
			b.Store.Objects.Identity(), report.MovedObjectStore)
	}
	return nil
}

// writeMarker writes [RestoreMarker], naming the backup it came from.
func writeMarker(b *config.Bootstrap, from string) error {
	path := RestoreMarker(b)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("engine: write the restore marker %s: %w", path, err)
	}
	_, err = fmt.Fprintf(f, "a restore from %s has not completed; run `crewlet restore -force`\n", from)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("engine: write the restore marker %s: %w", path, err)
	}
	return nil
}

// externalNote is what a refusal and the progress say on an external broker
// (always open by then), whose streams other nodes may be using.
func externalNote(broker *jetstream.Coordination) string {
	if broker == nil || !broker.External() {
		return ""
	}
	return ". The streams are on " + broker.Where() + ": every node using them must be " +
		"stopped before restoring"
}

// keysHeld refuses a node whose keyring lacks a key the backup's node held.
func keysHeld(b *config.Bootstrap, m backup.Manifest) error {
	var missing []string
	for _, id := range m.KeyIDs {
		if !slices.ContainsFunc(b.Secrets.Keys, func(k config.SecretKey) bool { return k.ID == id }) {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: the backup's node held the key(s) %s, which secrets.keys does not, "+
			"so values sealed and records signed under them would not open. Add them to secrets.keys",
			ErrKeyMissing, words.And(missing))
	}
	return nil
}

// sameNode refuses a backup taken on another node id than b's, unless renaming.
func sameNode(b *config.Bootstrap, m backup.Manifest, rename bool) error {
	id, err := config.ResolveNodeID(b, nil)
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	if id == m.NodeID || rename {
		return nil
	}
	return fmt.Errorf("%w: it was taken on %q and this node is %q. Set node.id to %q, or pass "+
		"-rename-node to restore it under %q (docs/guides/backup.md, \"Restoring\")",
		ErrNodeRenamed, m.NodeID, id, m.NodeID, id)
}

// restorable refuses a node a restore cannot complete alone, by the rule
// [OpenFleetStore] applies to reaching the fleet's store.
func restorable(b *config.Bootstrap) error {
	switch {
	case !HoldsEstate(b) || b.BrokerKind() == placement.BrokerLeaf:
		return fmt.Errorf("%w: it holds no data, so a backup's estates are not its to hold; "+
			"restore onto a node with the data role", ErrNoRestoreHere)
	case b.BrokerKind() == placement.BrokerMember && b.Stream.Cluster.Name != "":
		return fmt.Errorf("%w: it is a member of the cluster %q, and a member started alone "+
			"never reaches the quorum its streams need. Restore a cluster by the procedure in "+
			"the backup guide (\"Restoring\"), every member stopped",
			ErrNoRestoreHere, b.Stream.Cluster.Name)
	}
	return nil
}

// fits refuses a backup this node's configuration cannot take whole.
func fits(b *config.Bootstrap, m backup.Manifest) error {
	backend := b.Store.Objects.BackendOrDefault()
	if o := m.Objects; o != nil {
		switch {
		case o.Stream != "" && backend != config.ObjectBackendNATS:
			return fmt.Errorf("%w: the backup's files ride the broker's bucket (%s) and "+
				"store.objects.backend is %s. Restore onto store.objects.backend: nats, then move "+
				"the files with `crewlet objects migrate`", ErrRestoreTarget, o.Stream, backend)
		case o.Dir != "" && backend != config.ObjectBackendS3:
			return fmt.Errorf("%w: the backup's files are in its %s directory, from an s3 "+
				"object store, and store.objects.backend is %s. Restore onto store.objects.backend: s3",
				ErrRestoreTarget, o.Dir, backend)
		}
	}
	if len(m.Streams) == 0 && b.Stream.URL == "" {
		return fmt.Errorf("%w: the backup holds no stream snapshots, since it was taken on a "+
			"node of an external NATS cluster, whose streams are backed up at the cluster. "+
			"Restore those there and set stream.url to that cluster", ErrRestoreTarget)
	}
	return nil
}

// storeLocks holds the node's two store locks for a restore, refusing while
// its engine runs.
type storeLocks struct{ releases []func() }

func (l *storeLocks) release() {
	for _, r := range l.releases {
		r()
	}
	l.releases = nil
}

// holdExisting takes the lock of each path whose directory exists (a dry run
// only asks), creating nothing: a directory that does not exist holds nothing.
func (l *storeLocks) holdExisting(dryRun bool, paths ...string) error {
	for _, path := range paths {
		if _, err := os.Stat(filepath.Dir(path)); err != nil {
			continue
		}
		var err error
		if dryRun {
			err = store.Probe(path)
		} else {
			err = l.hold(path)
		}
		if err != nil {
			return lockRefusal(err)
		}
	}
	return nil
}

// holdNew creates each path's directory and takes the locks not yet held.
func (l *storeLocks) holdNew(paths ...string) error {
	for _, path := range paths {
		if _, err := os.Stat(filepath.Dir(path)); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("engine: create the directory of %s: %w", path, err)
		}
		if err := l.hold(path); err != nil {
			return lockRefusal(err)
		}
	}
	return nil
}

func (l *storeLocks) hold(path string) error {
	r, err := store.Hold(path)
	if err == nil {
		l.releases = append(l.releases, r)
	}
	return err
}

func lockRefusal(err error) error {
	if errors.Is(err, store.ErrLocked) {
		return fmt.Errorf("%w. Stop the node's engine before restoring onto it", err)
	}
	return err
}

// databaseAt reports whether a database file, or the write-ahead log of one, is at path.
func databaseAt(path string) bool {
	for _, p := range []string{path, path + "-wal"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// brokerMayHold reports whether the node's broker may hold a stream: an
// external one always may, and an embedded one only where its store directory
// holds anything, so a fresh node's is never started to be asked.
func brokerMayHold(b *config.Bootstrap) bool {
	if b.Stream.URL != "" {
		return true
	}
	entries, err := os.ReadDir(b.Stream.StoreDir)
	return err != nil && !errors.Is(err, os.ErrNotExist) || len(entries) > 0
}

// openRestoreBroker reaches the node's broker as [OpenFleetStore] does: its
// own embedded one on its store directory, with no leaf listener, or the
// external one it dials.
func openRestoreBroker(ctx context.Context, b *config.Bootstrap) (*jetstream.Coordination, error) {
	cfg, err := streamConfig(b)
	if err != nil {
		return nil, err
	}
	cfg.LeafPort, cfg.LeafHost, cfg.LeafAdvertise = 0, "", ""
	broker, err := jetstream.OpenCoordination(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("engine: reach the broker to restore into: %w", err)
	}
	return broker, nil
}

// namedStreams is every stream the backup names that the broker holds: the
// only streams a restore considers or replaces, so a stream of somebody else's
// on a shared broker is never touched.
func namedStreams(ctx context.Context, broker *jetstream.Coordination, m backup.Manifest) ([]string, error) {
	var names []string
	for _, s := range m.Streams {
		_, err := broker.JetStream().Stream(ctx, s.Name)
		switch {
		case err == nil:
			names = append(names, s.Name)
		case !errors.Is(err, natsjs.ErrStreamNotFound):
			return nil, fmt.Errorf("engine: ask %s for the stream %s: %w", broker.Where(), s.Name, err)
		}
	}
	return names, nil
}

// pointObjectStore makes the restored record of which object store holds the
// fleet's files name this node's, answering the one it named before, or empty
// when it already did. A backup restored into another bucket carries the old
// one's record, which every node would otherwise refuse to boot against.
func pointObjectStore(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination) (string, error) {
	openCtx, cancel := context.WithTimeout(ctx, jsprovision.Clustered(clusteredStream(b)).SequenceBudget())
	defer cancel()
	fleet, err := kv.OpenFleet(openCtx, broker.JetStream(), coordinationStoresOf(b).fleet)
	if err != nil {
		return "", fmt.Errorf("engine: open the restored fleet store: %w", err)
	}
	identity := b.Store.Objects.Identity()
	recorded, err := fleet.AgreeObjectBackend(ctx, identity)
	if err != nil {
		return "", fmt.Errorf("engine: read the restored object store record: %w", err)
	}
	if recorded == identity {
		return "", nil
	}
	if err := fleet.MoveObjectBackend(ctx, recorded, identity); err != nil {
		return "", fmt.Errorf("engine: point the restored object store record at %s: %w", identity, err)
	}
	return recorded, nil
}

// VerifyBackup is [backup.Verify] against the state logs this build registers:
// whether this binary can restore the backup in dir, read without a node.
func VerifyBackup(ctx context.Context, dir string, progress backup.Progress) (backup.Verified, error) {
	return backup.Verify(ctx, dir, registeredLogs(), progress)
}
