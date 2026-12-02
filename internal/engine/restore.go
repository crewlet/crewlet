package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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
// store file or a stream. [RestoreOptions.Force] replaces it.
var ErrNotEmpty = errors.New("engine: the node already holds a company")

// RestoreOptions is one restore of a backup onto a stopped node.
type RestoreOptions struct {
	// From is the backup directory.
	From string
	// DryRun verifies the backup and reports what the restore would replace,
	// writing nothing.
	DryRun bool
	// Force replaces what the node already holds: its store files and every
	// stream its broker keeps.
	Force bool
	// Progress receives a line per finished step; nil reports nothing.
	Progress backup.Progress
}

// RestoreReport is what a restore found and did.
type RestoreReport struct {
	// Manifest is the backup's.
	Manifest backup.Manifest
	// Held is what the node held before the restore: its store files and
	// its broker's streams, each named. A forced restore replaced them.
	Held []string
	// Broker names where the streams went, empty when the backup has none.
	Broker string
	// Objects is what the restore wrote into an `s3` object store.
	Objects backup.ObjectsRestored
	// MovedObjectStore is the object store the backup's record named, when
	// the restore pointed that record at this node's store instead.
	MovedObjectStore string
}

// Restore puts the backup in opts.From back onto the node configured as b,
// whose engine is stopped: it verifies the whole backup first
// ([backup.Verify]), refuses a node already holding a company unless forced,
// then restores the objects, the streams, the object store's record and, last,
// the store files. docs/guides/backup.md, "Restoring", is the procedure.
//
// THE NODE'S STORE LOCKS ARE HELD THROUGHOUT and its broker's directory lock
// while the streams are restored, so an engine starting part way is refused.
func Restore(ctx context.Context, b *config.Bootstrap, opts RestoreOptions) (RestoreReport, error) {
	if err := restorable(b); err != nil {
		return RestoreReport{}, err
	}
	v, err := VerifyBackup(ctx, opts.From, opts.Progress)
	if err != nil {
		return RestoreReport{}, err
	}
	report := RestoreReport{Manifest: v.Manifest()}
	if err = fits(b, v.Manifest()); err != nil {
		return report, err
	}

	nodePath := b.Store.Path
	replicatedPath := store.ReplicatedPath(nodePath, b.Store.ReplicatedPath)
	release, err := holdStores(opts.DryRun, nodePath, replicatedPath)
	if err != nil {
		return report, err
	}
	defer release()
	for _, path := range []string{nodePath, replicatedPath} {
		if databaseAt(path) {
			report.Held = append(report.Held, "the store file "+path)
		}
	}

	streams := len(v.Manifest().Streams) > 0
	var broker *jetstream.Coordination
	defer func() { broker.Close() }()
	var existing []string
	if streams && brokerHoldsAnything(b) {
		if broker, err = openRestoreBroker(ctx, b); err != nil {
			return report, err
		}
		if existing, err = streamNames(ctx, broker); err != nil {
			return report, err
		}
		for _, name := range existing {
			report.Held = append(report.Held, "the stream "+name)
		}
	}
	if len(report.Held) > 0 && !opts.Force {
		return report, fmt.Errorf("%w: it holds %s. Restore onto a fresh node, or pass "+
			"-force to replace what it holds with the backup", ErrNotEmpty, words.And(report.Held))
	}
	if opts.DryRun {
		return report, nil
	}

	if b.Store.Objects.BackendOrDefault() == config.ObjectBackendS3 {
		s3 := b.Store.Objects.S3
		target, openErr := s3obj.Open(ctx, s3obj.Config{
			Endpoint: s3.Endpoint, Region: s3.Region, Bucket: s3.Bucket, Prefix: s3.Prefix,
			PathStyle: s3.PathStyle, AccessKeyID: s3.AccessKeyID, SecretAccessKey: s3.SecretAccessKey,
		})
		if err = openErr; err != nil {
			return report, fmt.Errorf("engine: the object store (store.objects.s3): %w", err)
		}
		if report.Objects, err = v.RestoreObjects(ctx, target, opts.Progress); err != nil {
			return report, err
		}
	}

	if streams {
		if broker == nil {
			if broker, err = openRestoreBroker(ctx, b); err != nil {
				return report, err
			}
		}
		report.Broker = broker.Where()
		for _, name := range existing {
			if err = broker.JetStream().DeleteStream(ctx, name); err != nil {
				return report, fmt.Errorf("engine: delete the stream %s the node held: %w", name, err)
			}
			opts.Progress.Say("deleted the stream %s the node held", name)
		}
		if err = v.RestoreStreams(ctx, broker.Conn(), broker.API(), opts.Progress); err != nil {
			return report, err
		}
		if report.MovedObjectStore, err = pointObjectStore(ctx, b, broker); err != nil {
			return report, err
		}
		if report.MovedObjectStore != "" {
			opts.Progress.Say("pointed the fleet's object store record at %s (the backup named %s)",
				b.Store.Objects.Identity(), report.MovedObjectStore)
		}
		broker.Close()
		broker = nil
	}

	if err = v.PlaceStores(ctx, nodePath, replicatedPath, opts.Progress); err != nil {
		return report, err
	}
	return report, nil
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

// holdStores takes the node's two store locks for the restore, refusing while
// its engine runs. A dry run only asks, and asks nothing of a directory that
// does not exist yet, where there is nothing to hold.
func holdStores(dryRun bool, paths ...string) (func(), error) {
	var releases []func()
	release := func() {
		for _, r := range releases {
			r()
		}
	}
	for _, path := range paths {
		var err error
		switch {
		case dryRun:
			if _, statErr := os.Stat(filepath.Dir(path)); statErr == nil {
				err = store.Probe(path)
			}
		default:
			if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				err = fmt.Errorf("engine: create the directory of %s: %w", path, err)
				break
			}
			var r func()
			if r, err = store.Hold(path); err == nil {
				releases = append(releases, r)
			}
		}
		if err != nil {
			release()
			if errors.Is(err, store.ErrLocked) {
				return nil, fmt.Errorf("%w. Stop the node's engine before restoring onto it", err)
			}
			return nil, err
		}
	}
	return release, nil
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

// brokerHoldsAnything reports whether the node's broker may hold streams: an
// external one always may, and an embedded one only where its store
// directory holds anything, so a fresh node's is never started to be asked.
func brokerHoldsAnything(b *config.Bootstrap) bool {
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

// streamNames lists every stream the broker holds.
func streamNames(ctx context.Context, broker *jetstream.Coordination) ([]string, error) {
	var names []string
	list := broker.JetStream().StreamNames(ctx)
	for name := range list.Name() {
		names = append(names, name)
	}
	if err := list.Err(); err != nil {
		return nil, fmt.Errorf("engine: list the streams on %s: %w", broker.Where(), err)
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
