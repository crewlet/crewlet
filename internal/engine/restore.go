package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrNoRestoreHere refuses a restore onto a node that cannot take one alone: a
// node holding no data, and a member of a clustered broker, which started alone
// never reaches the quorum its streams need. Its message names the way round.
var ErrNoRestoreHere = errors.New("engine: a backup cannot be restored onto this node alone")

// ErrRestoreTarget refuses a restore whose backup does not fit the node's
// configuration: files that only the broker's bucket can take back, a stream
// estate where the node has none to put it, streams in more copies than its
// broker has servers, or more than its broker has room for.
var ErrRestoreTarget = errors.New("engine: the backup does not fit this node's configuration")

// ErrNotEmpty refuses a restore onto a node that already holds a company: a
// store file, a stream a forced restore replaces, or an unfinished restore's
// marker.
// [RestoreOptions.Force] replaces it.
var ErrNotEmpty = errors.New("engine: the node already holds a company")

// ErrNodeRenamed refuses a backup taken on another node id than the target's,
// unless [RestoreOptions.RenameNode] says so.
var ErrNodeRenamed = errors.New("engine: the backup was taken on another node")

// ErrKeyMissing refuses a restore onto a node whose file has no key that opens
// the fleet's own, which everything in the backup is sealed and signed under.
var ErrKeyMissing = errors.New("engine: no key in the node's file opens the backup's")

// ErrNodesRunning refuses a restore onto an external broker while a node uses it:
// it holds a live presence lease there, or is only away.
var ErrNodesRunning = errors.New("engine: a node is still using the broker")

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
	// From is the backup directory, or the address of a copy in the bucket this
	// node's `backup.offsite.s3` names ([BackupCopies]).
	From string
	// DryRun verifies the backup and reports what the restore would replace,
	// writing nothing.
	DryRun bool
	// Force replaces what the node already holds: its store files and the
	// streams [streamsToReplace] names.
	Force bool
	// RenameNode restores a backup taken on another node id under this
	// node's own (docs/guides/backup.md, "Restoring").
	RenameNode bool
	// Progress receives a line per finished step; nil reports nothing.
	Progress backup.Progress

	// manifestRead, when set, runs between the manifest's first read and the
	// verification: the seam a case rewrites the manifest through.
	manifestRead func()
}

// RestoreReport is what a restore found and did.
type RestoreReport struct {
	// Manifest is the backup's.
	Manifest backup.Manifest
	// Held is what the node held before the restore: its store files, its snapshots, the
	// streams the backup names that its broker holds, and an unfinished
	// restore's marker, each named. A forced restore replaced them.
	Held []string
	// Leftover is every stream the broker held that the backup does not
	// name, and whether a forced restore deletes it.
	Leftover []Leftover
	// Fetched is where a copy fetched from a bucket is, which a dry run and a failed
	// restore leave there; empty where there is none.
	Fetched string
	// Broker names where the streams went, empty when the backup has none.
	Broker string
	// Objects is what the restore put into the object store, nothing where the
	// files came back with the streams.
	Objects backup.ObjectsRestored
	// MovedObjectStore is the object store the backup's record named, when
	// the restore pointed that record at this node's store instead.
	MovedObjectStore string
	// UntoldObjectStore is the one that the restored settings of the whole fleet had the files be in, another than this node's: the restore
	// took that out of them ([untellObjectStore]).
	UntoldObjectStore string
	// UsageTotalsEpoch is the epoch the restore minted for the usage totals,
	// which go back to the backup's; BackupUsageTotalsEpoch is the one the
	// restored record held, empty where it held none.
	UsageTotalsEpoch, BackupUsageTotalsEpoch string
	// EmailStopped is whether the agents' email is stopped, since the backup
	// holds emails ([stopRestoredEmail]).
	EmailStopped bool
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
// whose engine is stopped: it checks what the backup asks of the node (node
// id, keyring), verifies the whole backup and that it fits, refuses a node
// already holding a company unless forced and one whose broker has no room,
// reaches the object store and the broker, and only then writes: the marker, the
// objects and the streams, the object store's record, the usage totals' epoch, the
// store files and, where they hold emails, the stop of email.
// docs/guides/backup.md, "Restoring", is the procedure.
//
// THE NODE'S STORE LOCKS ARE HELD THROUGHOUT and its broker's directory lock
// while the streams are restored, so an engine starting part way is refused,
// and so is a start after a failure, by the marker.
func Restore(ctx context.Context, b *config.Bootstrap, opts RestoreOptions) (RestoreReport, error) {
	if strings.HasPrefix(opts.From, bucketScheme) {
		return restoreCopy(ctx, b, opts)
	}
	if err := restorable(b); err != nil {
		return RestoreReport{}, err
	}
	// WHAT THE BACKUP ASKS OF THE NODE, before every byte is hashed.
	m, err := backup.ReadManifest(opts.From)
	if err != nil {
		return RestoreReport{}, err
	}
	report := RestoreReport{Manifest: m}
	if err = sameNode(b, m, opts.RenameNode); err != nil {
		return report, err
	}
	if err = keysHeld(b, m); err != nil {
		return report, err
	}
	if opts.manifestRead != nil {
		opts.manifestRead()
	}
	v, err := VerifyBackup(ctx, opts.From, opts.Progress)
	if err != nil {
		return report, err
	}
	// EVERY LATER STEP READS THE VERIFIED MANIFEST, and the one checked above
	// must be it: a manifest rewritten between the two reads is refused.
	if !reflect.DeepEqual(m, v.Manifest()) {
		return report, fmt.Errorf("%w: %s changed while the backup was being verified",
			backup.ErrUnverified, backup.ManifestName)
	}
	m = v.Manifest()
	report.Manifest = m
	if err = fits(b, m); err != nil {
		return report, err
	}

	paths := storePaths(b)
	locks := &storeLocks{held: map[string]func(){}}
	defer locks.release()
	if err = locks.holdExisting(opts.DryRun, paths...); err != nil {
		return report, err
	}
	report.Held = storesHeld(b, m)

	var broker *jetstream.Coordination
	defer func() { broker.Close() }()
	var replace []string
	if brokerMayHold(b) {
		if broker, err = openRestoreBroker(ctx, b); err != nil {
			return report, err
		}
		if broker.External() {
			if err = noNodesUsing(ctx, broker, b); err != nil {
				return report, err
			}
		}
		if len(m.Streams) > 0 {
			if replace, report.Leftover, err = streamsToReplace(ctx, broker, m); err != nil {
				return report, err
			}
			// THE BACKUP'S OWN STREAMS here; a replaced stream it does not
			// name is listed once, among the leftovers.
			for _, name := range replace {
				if backupNames(m, name) {
					report.Held = append(report.Held, "the stream "+name)
				}
			}
		} else if err = logsRestored(ctx, broker, m); err != nil {
			return report, err
		}
	}
	if (len(report.Held) > 0 || len(replace) > 0) && !opts.Force {
		holds := "its broker holds streams the backup does not name"
		if len(report.Held) > 0 {
			holds = "it holds " + words.And(report.Held)
		}
		return report, fmt.Errorf("%w: %s. Restore onto a fresh node, or pass -force to "+
			"replace what it holds with the backup%s%s", ErrNotEmpty, holds,
			leftoverNote(report.Leftover), externalNote(broker))
	}
	into := restoreInto{broker: broker, replace: replace}
	if err = into.hasRoom(ctx, b, m); err != nil || opts.DryRun {
		return report, err
	}

	// EVERYTHING THE RESTORE WRITES TO IS REACHED BEFORE THE MARKER: a wrong
	// credential or an unreachable broker refuses with the node untouched.
	if b.Store.Objects.BackendOrDefault() == config.ObjectBackendS3 {
		if into.objects, err = s3obj.Open(ctx, bucketConfig(b.Store.Objects.S3)); err != nil {
			return report, fmt.Errorf("engine: the object store (store.objects.s3): %w", err)
		}
	}
	if broker == nil {
		if broker, err = openRestoreBroker(ctx, b); err != nil {
			return report, err
		}
		// ONCE MORE, by the limit that it started under.
		into.broker = broker
		if err = into.hasRoom(ctx, b, m); err != nil {
			return report, err
		}
	}

	// THE FIRST WRITE: the directories, then the marker, which only a
	// completed restore removes.
	if err = locks.holdNew(paths...); err != nil {
		return report, err
	}
	if err = writeMarker(b, opts.From); err != nil {
		return report, err
	}
	if note := externalNote(broker); note != "" {
		opts.Progress.Say("%s", strings.TrimPrefix(note, ". "))
	}
	if err = restoreAll(ctx, b, v, &report, into, opts.Progress); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if err = v.PlaceStores(ctx, paths[0], paths[1], opts.Progress); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	// ONCE THE ROWS ARE IN PLACE, which say whether there is an email, and
	// before the broker is sealed, which takes nothing after that.
	if report.EmailStopped, err = stopRestoredEmail(ctx, b, broker, m); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if report.EmailStopped {
		opts.Progress.Say("stopped the company's email: the backup holds emails, and what they did since is in none of them")
	}
	// THE STREAMS ARE DURABLE BEFORE THE MARKER GOES: the broker stored them
	// with no fsync per write ([jetstream.OpenRestore]).
	if err = broker.Seal(); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	// WITH THE DATABASES THEY WERE TAKEN OF: left there, one that reads further than the backup has the node ask what
	// became of that ([statelog.LostRead]), which whoever restored it has answered. ONCE THE BACKUP'S ARE IN PLACE: a
	// restore that ends before that may leave nothing else that reads as far.
	if err = removeSnapshots(b); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if err = os.Remove(RestoreMarker(b)); err != nil {
		return report, fmt.Errorf("%w: remove %s: %w", ErrPartlyRestored, RestoreMarker(b), err)
	}
	return report, nil
}

// removeSnapshots removes this node's own snapshots.
func removeSnapshots(b *config.Bootstrap) error {
	files, err := statelog.SnapshotFiles(b.Store.SnapshotDirFor())
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := os.Remove(file); err != nil {
			return fmt.Errorf("engine: remove this node's snapshot: %w", err)
		}
	}
	return nil
}

// restoreInto is what a restore writes into beside the node's own files.
type restoreInto struct {
	broker  *jetstream.Coordination
	replace []string // its streams that go first

	// objects is the S3 store that the backup's files go into, and bucket how much the
	// broker's own may hold where they go into that one instead: nil and 0 for neither.
	objects objstore.Backend
	bucket  int64
}

// hasRoom refuses m where the broker hasn't the room for it, and sets how much the bucket
// for its files may hold ([bucketFor]).
func (i *restoreInto) hasRoom(ctx context.Context, b *config.Bootstrap, m backup.Manifest) error {
	room, err := roomOn(ctx, b, i.broker, i.replace)
	if err == nil {
		i.bucket, err = bucketFor(b, m, room)
	}
	return err
}

// restoreAll restores the objects, the streams and the object store's record,
// and mints the usage totals a new epoch.
func restoreAll(ctx context.Context, b *config.Bootstrap, v backup.Verified, report *RestoreReport,
	into restoreInto, progress backup.Progress) error {
	broker := into.broker
	var err error
	if into.objects != nil {
		if report.Objects, err = v.RestoreObjects(ctx, into.objects, progress); err != nil {
			return err
		}
	}
	if len(v.Manifest().Streams) > 0 {
		report.Broker = broker.Where()
		timing := jsprovision.Clustered(clusteredStream(b)).Timing()
		for _, name := range into.replace {
			if err = deleteStream(ctx, broker.JetStream(), timing, name); err != nil {
				return fmt.Errorf("engine: delete the stream %s the node held: %w", name, err)
			}
			progress.Say("deleted the stream %s the node held", name)
		}
		if err = v.RestoreStreams(ctx, broker.Conn(), broker.API(), progress); err != nil {
			return err
		}
		// ONLY WHERE THIS RESTORE BROUGHT THE REGISTER BACK: one that a cluster kept, or got
		// back with its own restore, knows more of what its nodes read than the backup does.
		if err = restorePositions(ctx, b, broker, v.Manifest()); err != nil {
			return err
		}
		progress.Say("put back where every node stood before the backup's first copy")
	}
	// ONCE THE STREAMS ARE IN, beside which its room was judged, and any bucket that they
	// replace is gone.
	if into.bucket > 0 {
		if report.Objects, err = filesIntoBroker(ctx, b, v, broker, into.bucket, progress); err != nil {
			return err
		}
	}
	if changed, holdErr := holdToLogs(ctx, b, broker, v.Manifest()); holdErr != nil {
		return holdErr
	} else if changed > 0 {
		progress.Say("brought back %d record(s) of the coordination store that counted more than the restored logs hold",
			changed)
	}
	// WITH OR WITHOUT STREAMS IN THE BACKUP: on an external broker the record
	// came back with the cluster's own restore, done before this one.
	if report.MovedObjectStore, report.UntoldObjectStore, err = pointObjectStore(ctx, b, broker); err != nil {
		return err
	}
	if report.MovedObjectStore != "" {
		progress.Say("pointed the fleet's object store record at %s (the backup named %s)",
			b.Store.Objects.Identity(), report.MovedObjectStore)
	}
	if report.UntoldObjectStore != "" {
		progress.Say("took %s out of the settings of the whole fleet, which had the files be there: a company that still keeps its files there would "+
			"lose some to this one. Where none does, say it again once a node runs, with `crewlet fleet set`", report.UntoldObjectStore)
	}
	if report.UsageTotalsEpoch, report.BackupUsageTotalsEpoch, err = renewUsageTotalsEpoch(ctx, b,
		broker); err != nil {
		return err
	}
	progress.Say("minted the usage totals epoch %s: the totals are the backup's again", report.UsageTotalsEpoch)
	return nil
}

// openRestoredFleet is the coordination store as the restore left it.
func openRestoredFleet(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination) (*kv.FleetStore, error) {
	ctx, cancel := context.WithTimeout(ctx, jsprovision.Clustered(clusteredStream(b)).SequenceBudget())
	defer cancel()
	fleet, err := kv.OpenFleet(ctx, broker.JetStream(), coordinationStoresOf(b).fleet)
	if err != nil {
		return nil, fmt.Errorf("engine: open the restored fleet store: %w", err)
	}
	return fleet, nil
}

// restorePositions makes the restored register say what m does ([backup.Manifest.Positions]).
func restorePositions(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, m backup.Manifest) error {
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return err
	}
	if _, err = fleet.RestorePositions(ctx, m.Positions, m.PositionsUnread); err != nil {
		return fmt.Errorf("engine: put back where every node stood: %w", err)
	}
	return nil
}

// renewUsageTotalsEpoch mints the usage totals a new epoch, since a restore
// takes them back to the backup's (ADR-0190), and answers it with the one the
// restored record held.
func renewUsageTotalsEpoch(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination) (
	minted, previous string, err error) {
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return "", "", err
	}
	next := coord.MintUsageTotalsSeries(time.Now()).Epoch
	if previous, err = fleet.RenewUsageTotalsEpoch(ctx, next); err != nil {
		return "", "", fmt.Errorf("engine: mint the usage totals a new epoch: %w", err)
	}
	return next.Value, previous, nil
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
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		return fmt.Errorf("engine: write the restore marker %s: %w", path, err)
	}
	return nil
}

// syncDir makes a file just created in dir survive a crash: its directory
// entry is durable only once the directory is synced.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// leftoverNote names the streams the broker holds that the backup does not.
func leftoverNote(leftover []Leftover) string {
	if len(leftover) == 0 {
		return ""
	}
	var replaced, kept []string
	for _, l := range leftover {
		if l.Replaced {
			replaced = append(replaced, l.Name)
		} else {
			kept = append(kept, l.Name)
		}
	}
	var out string
	if len(replaced) > 0 {
		out += ". The broker also holds " + words.And(replaced) + ", which the backup does not " +
			"name and -force deletes"
	}
	if len(kept) > 0 {
		out += ". It holds " + words.And(kept) + ", which " + agree(len(kept), "is", "are") +
			" not this engine's and " + agree(len(kept), "is", "are") + " left untouched"
	}
	return out
}

// agree is one or many, by n.
func agree(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// backupNames reports whether the backup holds a snapshot of the stream name.
func backupNames(m backup.Manifest, name string) bool {
	return slices.ContainsFunc(m.Streams, func(s backup.StreamArtifact) bool { return s.Name == name })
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

// keysHeld refuses a node whose file has none of the keys that the backup's node had in its own, compared by fingerprint. ONE OF THEM
// IS ENOUGH: each of the fleet's keys, which are in the backup, is sealed under every one of those.
func keysHeld(b *config.Bootstrap, m backup.Manifest) error {
	if len(m.Keys) == 0 {
		return nil
	}
	file, err := keysIn(b)
	if err != nil {
		return err
	}
	var takes, other []string
	for _, want := range m.Keys {
		takes = append(takes, want.ID)
		key, has := file.Keys[want.ID]
		if !has {
			continue
		}
		if fp, err := backup.KeyFingerprint(secrets.EncodeKey(key)); err == nil && fp == want.Fingerprint {
			return nil
		}
		other = append(other, want.ID)
	}
	if len(other) > 0 {
		return fmt.Errorf("%w: secrets.keys has another key called %s than the backup's node did (the fingerprints differ), so nothing "+
			"in the backup would open. Put that node's into secrets.keys", ErrKeyMissing, words.Or(other))
	}
	return fmt.Errorf("%w: the fleet's keys in the backup are sealed under %s, and secrets.keys has %s, so nothing in it would open. Put %s "+
		"into secrets.keys", ErrKeyMissing, words.And(takes), words.And(slices.Sorted(maps.Keys(file.Keys))), words.Or(takes))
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
	if o := m.Objects; o != nil && o.Stream != "" && backend != config.ObjectBackendNATS {
		return fmt.Errorf("%w: the backup's files ride the broker's bucket (%s) and "+
			"store.objects.backend is %s. Restore onto store.objects.backend: nats, and once a node "+
			"runs have the files moved (`crewlet fleet set store.objects.backend=%s …`)", ErrRestoreTarget, o.Stream, backend, backend)
	}
	if b.Stream.URL != "" {
		return nil
	}
	// ITS OWN BROKER, which [restorable] found to be a server by itself.
	switch copies, err := m.StreamsCopies(); {
	case err != nil:
		return err
	case copies == 0:
		return fmt.Errorf("%w: the backup holds no stream snapshots, since it was taken on a "+
			"node of an external NATS cluster, whose streams are backed up at the cluster. "+
			"Restore those there and set stream.url to that cluster", ErrRestoreTarget)
	case copies > 1:
		return fmt.Errorf("%w: its streams were kept in %d copies, and this node's broker is one "+
			"server, which refuses a stream of more than one. Restore it onto a cluster by the "+
			"procedure in the backup guide (\"Restoring by hand\")", ErrRestoreTarget, copies)
	}
	return nil
}

// storeLocks holds the node's two store locks for a restore, refusing while
// its engine runs; held is each locked path's release.
type storeLocks struct{ held map[string]func() }

func (l *storeLocks) release() {
	for path, r := range l.held {
		r()
		delete(l.held, path)
	}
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

// holdNew creates each path's directory and takes every lock not yet held.
func (l *storeLocks) holdNew(paths ...string) error {
	for _, path := range paths {
		if _, held := l.held[path]; held {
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
	if _, held := l.held[path]; held {
		return nil
	}
	r, err := store.Hold(path)
	if err == nil {
		l.held[path] = r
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
// own embedded one on its store directory, with no leaf listener and no fsync
// per write until [jetstream.Coordination.Seal], or the external one it dials.
func openRestoreBroker(ctx context.Context, b *config.Bootstrap) (*jetstream.Coordination, error) {
	cfg, err := streamConfig(ctx, b)
	if err != nil {
		return nil, err
	}
	cfg.LeafPort, cfg.LeafHost, cfg.LeafAdvertise = 0, "", ""
	broker, err := jetstream.OpenRestore(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("engine: reach the broker to restore into: %w", err)
	}
	return broker, nil
}

// Leftover is a stream the broker holds that the backup does not name, and
// whether a forced restore deletes it.
type Leftover struct {
	Name     string
	Replaced bool
}

// deleteStream deletes the stream named name, a metadata write asked as one is
// ([jsprovision.Timing.Write]): a loaded member's answer outlasts the client's
// five seconds (#2482). A stream a second ask finds gone is the first ask's
// deletion, answered to nobody.
func deleteStream(ctx context.Context, js natsjs.JetStream, timing jsprovision.Timing, name string) error {
	return timing.Write(ctx, func(ctx context.Context) error {
		err := js.DeleteStream(ctx, name)
		if errors.Is(err, natsjs.ErrStreamNotFound) {
			return nil
		}
		return err
	}, nil)
}

// streamsToReplace is what a forced restore deletes before restoring, and the
// streams the backup does not name. On the node's OWN broker every stream is
// the replaced company's, so all go and nothing of its timeline survives. On
// an EXTERNAL one only the backup's streams and those named as this engine
// names its own ([jetstream.OwnStream]) go; any other is somebody else's. Listed by
// the metadata leader, each page asked again while nobody answers it, as a
// backup lists them ([jsapi.Meta.StreamNames]).
func streamsToReplace(ctx context.Context, broker *jetstream.Coordination, m backup.Manifest) (
	replace []string, leftover []Leftover, err error) {
	meta, err := jsapi.NewMeta(broker.JetStream())
	if err == nil {
		err = meta.StreamNames(ctx, func(name string) error {
			ours := backupNames(m, name)
			goes := ours || !broker.External() || jetstream.OwnStream(name)
			if goes {
				replace = append(replace, name)
			}
			if !ours {
				leftover = append(leftover, Leftover{Name: name, Replaced: goes})
			}
			return nil
		})
	}
	if err != nil {
		return nil, nil, fmt.Errorf("engine: list the streams on %s: %w", broker.Where(), err)
	}
	slices.Sort(replace)
	slices.SortFunc(leftover, func(a, b Leftover) int { return strings.Compare(a.Name, b.Name) })
	return replace, leftover, nil
}

// logsRestored refuses a backup without streams until the cluster holds every
// state log the manifest places: restored there first, as the guide says, or
// the record would be pointed on a cluster about to be replaced.
func logsRestored(ctx context.Context, broker *jetstream.Coordination, m backup.Manifest) error {
	var missing []string
	for log := range m.Domains {
		_, err := jsapi.SettingsOf(ctx, jsprovision.Clustered(true).Timing(), broker.JetStream(), log)
		switch {
		case errors.Is(err, natsjs.ErrStreamNotFound):
			missing = append(missing, log)
		case err != nil:
			return fmt.Errorf("engine: ask %s for the stream %s: %w", broker.Where(), log, err)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("%w: the backup holds no streams and %s does not hold %s. Restore the "+
			"cluster's streams from the same moment first (`nats account restore`)",
			ErrRestoreTarget, broker.Where(), words.And(missing))
	}
	return nil
}

// noNodesUsing refuses a restore onto an external broker while any node uses the streams it
// replaces: one holds a presence lease there, or is only away, which runs without a lease or
// comes back (away.go). Read-only ([kv.LivePresences], [kv.FindPositions]), so a dry run
// changes nothing on the broker.
func noNodesUsing(ctx context.Context, broker *jetstream.Coordination, b *config.Bootstrap) error {
	fleet := coordinationStoresOf(b).fleet
	// THE NODES AWAY ON BOTH SIDES OF THE LEASES, as [Engine.whereAll] reads them.
	before, err := standingAway(ctx, broker, fleet)
	if err != nil {
		return err
	}
	live, err := kv.LivePresences(ctx, broker.JetStream(), fleet.BucketPrefix, fleet.Clustered)
	if err != nil {
		return fmt.Errorf("engine: read the presence leases on %s: %w", broker.Where(), err)
	}
	after, err := standingAway(ctx, broker, fleet)
	if err != nil {
		return err
	}
	away := map[string]coord.NodeAway{}
	for _, n := range slices.Concat(before, after) {
		if _, holds := live[n.Node]; !holds {
			away[n.Node] = n
		}
	}
	var using []string
	if len(live) > 0 {
		using = append(using, fmt.Sprintf("%s holds a live presence lease for %s", broker.Where(),
			words.And(slices.Sorted(maps.Keys(live)))))
	}
	until := "their leases have lapsed"
	if len(away) > 0 {
		said := make([]words.Said, 0, len(away))
		for _, node := range slices.Sorted(maps.Keys(away)) {
			n := away[node]
			said = append(said, words.Said(node+" "+awayAs(n)))
			if n.State == coord.AwayGone {
				said[len(said)-1] += words.Said(" (it has stopped, and is waited for until " +
					n.Until.Shown().UTC().Format(time.RFC3339) + ")")
			}
		}
		using = append(using, words.And(said))
		until = "none is left"
	}
	if len(using) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s. Stop every node using %s and restore once %s", ErrNodesRunning,
		strings.Join(using, "; "), broker.Where(), until)
}

// standingAway is every node that stands on broker's record of the nodes away, by the clock of
// the store that keeps it. A broker that keeps none has had no node.
func standingAway(ctx context.Context, broker *jetstream.Coordination, fleet kv.FleetConfig) ([]coord.NodeAway, error) {
	records, err := kv.FindPositions(ctx, broker.JetStream(), fleet)
	if errors.Is(err, natsjs.ErrBucketNotFound) {
		return nil, nil
	}
	var away coord.NodesAway
	if err == nil {
		away, err = records.NodesAway(ctx)
	}
	var now fleettime.Clock
	if err == nil {
		now, err = storeTime(ctx, records)
	}
	if err != nil {
		return nil, fmt.Errorf("engine: read the nodes away on %s: %w", broker.Where(), err)
	}
	return away.Others("", now), nil
}

// pointObjectStore makes the restored record of which object store holds the
// fleet's files name this node's AND NO OTHER, answering the one it named before,
// or empty when it already did. A backup restored into another bucket carries the
// old one's record, which every node would otherwise refuse to boot against; and one
// taken while the files were being moved says where else they were, of which the
// restore put none anywhere but here. untold is the one that the restored settings
// had them be in instead ([untellObjectStore]).
func pointObjectStore(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination) (moved, untold string, _ error) {
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return "", "", err
	}
	held, err := agreeObjects(ctx, fleet, b.Store.Objects)
	var in config.StoreObjects
	if err == nil {
		in, err = storeObjectsOf(held.In)
	}
	if err != nil {
		return "", "", fmt.Errorf("engine: read the restored object store record: %w", err)
	}
	recorded, identity := in.Identity(), b.Store.Objects.Identity()
	if err = pointObjects(ctx, fleet, recorded, b.Store.Objects); err != nil {
		return "", "", fmt.Errorf("engine: point the restored object store record at %s: %w", identity, err)
	}
	if untold, err = untellObjectStore(ctx, fleet, b.Store.Objects); err != nil {
		return "", "", fmt.Errorf("engine: take where the files are to be out of the restored settings of the whole fleet: %w", err)
	}
	if recorded == identity {
		return "", untold, nil
	}
	return recorded, untold, nil
}

// untellObjectStore takes where the company's files are to be out of the restored settings of the whole fleet, unless that is own, this
// node's store, and answers where it was, "" for nothing.
//
// A COPY OF A COMPANY THAT STILL RUNS WOULD ELSE MOVE ITS FILES IN WITH THE OTHER'S, which its own records name as well, and then delete
// there what the other has stored since the backup, which they don't name.
func untellObjectStore(ctx context.Context, fleet coord.Fleet, own config.StoreObjects) (string, error) {
	set, _, err := fleet.FleetSettings(ctx)
	if err != nil {
		return "", err
	}
	given, err := config.ReadFleetSettings(set.Settings)
	if err != nil {
		return "", err
	}
	to, told, err := given.Files()
	if err != nil || !told || to.Identity() == own.Identity() {
		return "", err
	}
	change, err := given.Change(map[string]any{"store": map[string]any{"objects": map[string]any{"backend": nil}}}) // Its bucket goes with it.
	if err != nil {
		return "", err
	}
	now, err := storeTime(ctx, fleet)
	if err != nil {
		return "", err
	}
	set.By, set.ByKind, set.OperatorID, set.At = fleetSettingsAuthor.Name, fleetSettingsAuthor.Kind, "", coord.CutAt(now)
	if set.Settings, err = change.Is.Text(); err != nil {
		return "", err
	}
	switch _, ok, err := fleet.SetFleetSettings(ctx, set); {
	case err != nil:
		return "", err
	case !ok:
		return "", ErrFleetSettingsMoved
	}
	return to.Identity(), nil
}

// VerifyBackup is [backup.Verify] against the state logs this build registers:
// whether this binary can restore the backup in dir, read without a node.
func VerifyBackup(ctx context.Context, dir string, progress backup.Progress) (backup.Verified, error) {
	return backup.Verify(ctx, dir, registeredLogs(), progress)
}
