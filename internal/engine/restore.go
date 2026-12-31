package engine

import (
	"cmp"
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
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrNoRestoreHere refuses a restore onto a node that cannot take one: a node
// holding no data, and a member of a cluster that names no other member.
var ErrNoRestoreHere = errors.New("engine: a backup cannot be restored onto this node")

// ErrRestoreTarget refuses a restore whose backup does not fit the node's
// configuration: files that only the broker's bucket can take back, a stream
// estate where the node has none to put it, streams in more copies than its
// broker has servers, more than its broker has room for, or an id that the backup's logs evicted.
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
	// UntoldCopies is how many copies the restored settings of the whole fleet had each stream kept in, another number than the
	// cluster's servers say: the restore took that out of them. 0 for nothing.
	UntoldCopies int
	// Already is a restore onto a cluster that was over before: nothing was restored, and this server ended it where it was stopped in the
	// middle of that.
	Already bool
	// Silent is each server of the cluster that didn't say that it heard of the restore's end, which it finds out by itself.
	Silent []string
	// Unlisted is each stream whose readers may lack messages that they hadn't confirmed, though its copies are whole: the backup doesn't
	// list them, so nobody could count ([shortcopy.Unlisted]).
	Unlisted []string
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
	locks := &storeLocks{held: map[string]func(){}}
	defer locks.release()
	if err := dropMarkerBesideNote(b, locks); err != nil && !errors.Is(err, store.ErrLocked) {
		return err // Locked, it is the mark of a restore that runs.
	}
	if _, err := os.Stat(RestoreMarker(b)); err == nil {
		if ontoCluster(b) {
			mark, _, err := saysOf(RestoreMarker(b))
			if err == nil && mark.neverBegan() {
				return fmt.Errorf("%w: %s", ErrRestoreIncomplete, howWithoutOne(b))
			}
			which := ""
			if mark.Restore != "" {
				which = fmt.Sprintf(" of restore %s, from %s", mark.Restore, mark.From)
			}
			return fmt.Errorf("%w: %s says so%s. Run the same `crewlet restore` here again, with -force where the backup is. If every other server "+
				"has said that the restore is done there, start their engines first: it ends here then, and restores nothing. If not, run "+
				"`crewlet restore -serve` on each of them", ErrRestoreIncomplete, RestoreMarker(b), which)
		}
		return fmt.Errorf("%w: %s says so, and the node holds part of a backup. Run "+
			"`crewlet restore -force` with the backup again, and start the node once it completes",
			ErrRestoreIncomplete, RestoreMarker(b))
	}
	return nil
}

// Restore puts the backup in opts.From back onto the node configured as b,
// whose engine is stopped: it checks what the backup asks of the node (node
// id, keyring), verifies the whole backup and that it fits, refuses a node
// already holding a company unless forced and a broker without the room
// for it, reaches the object store and an external broker, and only then
// writes: the marker, the objects and the streams, the object store's record, the
// usage totals' epoch, the store files and, where they hold emails, the stop of
// email. docs/guides/backup.md, "Restoring", is the procedure.
//
// THE NODE'S STORE LOCKS ARE HELD THROUGHOUT, and its broker's directory from the
// look at it until the streams are in, so an engine starting part way is refused,
// and so is a start after a failure, by the marker.
func Restore(ctx context.Context, b *config.Bootstrap, opts RestoreOptions) (RestoreReport, error) {
	if strings.HasPrefix(opts.From, bucketScheme) {
		return restoreCopy(ctx, b, opts)
	}
	if err := restorable(b); err != nil {
		return RestoreReport{}, err
	}
	began := restoreSays{} // The restore that this server was stopped in the middle of.
	if ontoCluster(b) && !opts.DryRun {
		var over bool
		var err error
		if began, over, err = restoreOverBefore(ctx, b, opts); over || err != nil {
			return RestoreReport{Already: over}, err
		}
	}
	uncut := ctx // Whose end is somebody's wish, and never another server's silence.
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
	defer func() { stopHere(broker, opts.Progress) }()
	var claim *jetstream.StoreClaim // on the directory of the node's own broker, until that starts
	defer func() { claim.Release() }()
	var streams []string // what the broker holds
	var cluster *restoreCluster
	var others map[string]restoreServer
	var meets *jetstream.Coordination // the others, until the restore starts
	defer func() { meets.Close() }()
	switch {
	case ontoCluster(b):
		// BEFORE ITS BROKER RUNS, which none of the others is to hear of where this one can't take part.
		if err = ownStreams(b); err != nil {
			return report, err
		}
		if len(report.Held) > 0 && !opts.Force {
			return report, notEmpty(report, nil)
		}
		if !opts.DryRun {
			cluster, others, meets, err = meetForRestore(ctx, b, began.Restore, opts.Progress)
			if errors.Is(err, errRestoreOver) {
				report.Already, err = true, endRestoreHere(ctx, b, meets, opts, began)
			}
			if err != nil || report.Already {
				return report, err
			}
			for _, node := range cluster.there {
				if others[node].Restore != "" {
					report.Held = append(report.Held, "what an earlier restore left on "+node)
				}
			}
		}
	case b.Stream.URL != "":
		if broker, err = openRestoreBroker(ctx, b, nil); err != nil {
			return report, err
		}
		if err = noNodesUsing(ctx, broker, b); err != nil {
			return report, err
		}
		if len(m.Streams) == 0 {
			err = logsRestored(ctx, broker, m)
		} else {
			streams, err = streamsOn(ctx, broker)
		}
	default:
		streams, claim, err = ownStore(b, opts.DryRun)
	}
	if err != nil {
		return report, err
	}
	replace, leftover := streamsToReplace(streams, broker, m)
	report.Leftover = leftover
	// THE BACKUP'S OWN STREAMS here; a replaced stream it does not name is listed
	// once, among the leftovers.
	for _, name := range replace {
		if backupNames(m, name) {
			report.Held = append(report.Held, "the stream "+name)
		}
	}
	if (len(report.Held) > 0 || len(replace) > 0) && !opts.Force {
		return report, notEmpty(report, broker)
	}
	into := restoreInto{broker: broker}
	if broker != nil {
		into.replace = replace
	}
	if err = into.hasRoom(ctx, b, m); err != nil || opts.DryRun {
		return report, err
	}
	if cluster != nil {
		if err = cluster.roomOnOthers(b, m, others); err != nil {
			return report, err
		}
	}

	// WHAT THE RESTORE WRITES TO ELSEWHERE IS REACHED BEFORE THE MARKER: a wrong
	// credential or an unreachable broker refuses with the node untouched.
	if b.Store.Objects.BackendOrDefault() == config.ObjectBackendS3 {
		if into.objects, err = s3obj.Open(ctx, bucketConfig(b.Store.Objects.S3)); err != nil {
			return report, fmt.Errorf("engine: the object store (store.objects.s3): %w", err)
		}
	}
	// A SERVER THAT STARTS EMPTY HAS ITS MARK FROM BEFORE. One that is alone, since what it held goes then. One of a cluster, since a restore
	// that ends with nothing in leaves the log of a group that the others, who start empty for the next one, aren't in: by its mark the next
	// one knows whose log that is.
	empties := broker == nil && (cluster != nil || len(replace) > 0)
	if empties {
		if err = beginRestore(ctx, b, locks, opts.From, cluster); err != nil {
			return report, err
		}
	}
	if broker == nil {
		switch {
		case cluster != nil:
			broker, err = cluster.start(ctx, b, meets, opts.Progress)
		case empties:
			broker, err = openEmptiedBroker(ctx, b, claim, replace, opts.Progress)
		default:
			broker, err = openRestoreBroker(ctx, b, claim)
		}
		if err == nil {
			// ONCE MORE, by the limit that it started under.
			into.broker = broker
			err = into.hasRoom(ctx, b, m)
		}
		if err != nil && empties {
			err = fmt.Errorf("%w: %w", ErrPartlyRestored, err)
		}
		if err != nil {
			return report, err
		}
	}
	if !empties {
		if err = beginRestore(ctx, b, locks, opts.From, cluster); err != nil {
			return report, err
		}
	}
	stopWatch := func() {}
	if cluster != nil {
		// WHAT IS WRITTEN WITHOUT ONE OF THEM isn't whole there: it ends the restore, whichever step that is in.
		ctx, stopWatch = cluster.watched(ctx, broker.Conn())
		defer stopWatch()
	}
	if note := externalNote(broker); note != "" {
		opts.Progress.Say("%s", strings.TrimPrefix(note, ". "))
	}
	if cluster != nil {
		into.onto = cluster.onto(broker.AwaitGone, opts.Progress)
	}
	in, err := restoreAll(ctx, b, v, &report, into, opts.Progress)
	if err != nil {
		return report, leftHalfway(ctx, cluster, broker, opts.Progress, err)
	}
	if err = v.PlaceStores(ctx, paths[0], paths[1], opts.Progress); err != nil {
		return report, leftHalfway(ctx, cluster, broker, opts.Progress, err)
	}
	// ONCE THE ROWS ARE IN PLACE, which say whether there is an email, and
	// before the broker is sealed, which takes nothing after that.
	if report.EmailStopped, err = stopRestoredEmail(ctx, b, broker, m); err != nil {
		return report, leftHalfway(ctx, cluster, broker, opts.Progress, err)
	}
	if report.EmailStopped {
		opts.Progress.Say("stopped the company's email: the backup holds emails, and what they did since is in none of them")
	}
	if cluster != nil {
		if err = everyCopyWhole(ctx, cluster.copies, append([]string{cluster.self}, cluster.there...),
			shortOf(broker, &in, cluster.copies, cluster.others+1),
			func(ctx context.Context) map[string]uint64 { return cluster.stored(ctx, broker) }, opts.Progress); err != nil {
			return report, leftHalfway(ctx, cluster, broker, opts.Progress, err)
		}
		stopWatch()
		report.Unlisted = shortcopy.Unlisted(in)
		if err = cluster.record(uncut, b, broker, in); err != nil {
			return report, leftHalfway(uncut, cluster, broker, opts.Progress, err)
		}
		opts.Progress.Say("the restore is over: telling the cluster's other servers, and syncing this one")
		report.Silent = cluster.tell(uncut, broker.Conn())
	}
	// THE STREAMS ARE DURABLE BEFORE THE MARKER GOES: the broker stored them
	// with no fsync per write ([jetstream.OpenRestore]).
	if err = broker.Seal(restoreStops); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	// WITH THE DATABASES THEY WERE TAKEN OF: left there, one that reads further than the backup has the node ask what
	// became of that ([statelog.LostRead]), which whoever restored it has answered. ONCE THE BACKUP'S ARE IN PLACE: a
	// restore that ends before that may leave nothing else that reads as far.
	if err = removeSnapshots(b); err != nil {
		return report, fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if cluster == nil {
		return report, removeMarker(b)
	}
	return report, noteRestored(b, cluster.id, opts.From)
}

// restoreOverBefore is whether a restore of opts' backup onto b's cluster is over already: by this server's own note, or, where it was stopped in the
// middle of one, by the cluster's word, after which it ends that here. Where neither says so, it answers what this server was in the middle of.
// BEFORE ANYTHING ELSE, forced or not: the company may run on the others by now.
func restoreOverBefore(ctx context.Context, b *config.Bootstrap, opts RestoreOptions) (began restoreSays, over bool, err error) {
	locks := &storeLocks{held: map[string]func(){}}
	defer locks.release()
	if err = locks.holdNew(storePaths(b)...); err != nil {
		return restoreSays{}, false, err
	}
	if err = dropMarkerBesideNote(b, locks); err != nil {
		return restoreSays{}, false, err
	}
	began, marked, err := saysOf(RestoreMarker(b))
	if err == nil && !marked {
		note, found := noteOf(b)
		return restoreSays{}, found && !note.Ran && note.From == opts.From && !opts.Force, nil
	}
	if err != nil || began.Restore == "" {
		return restoreSays{}, false, err
	}
	opts.Progress.Say("asking the cluster whether the restore that was stopped here is over")
	cfg, err := brokerOf(b)
	if err != nil {
		return restoreSays{}, false, err
	}
	look, cancel := context.WithTimeout(ctx, restoreOverRead)
	defer cancel()
	guest, err := jetstream.OpenGuest(look, cfg)
	if err != nil {
		return began, false, ctx.Err() // None of the others runs, or too few: it is asked for again while they are waited for.
	}
	if over, _ = restoreOver(look, b, guest.JetStream(), began.Restore); !over {
		guest.Close()
		return began, false, ctx.Err()
	}
	return restoreSays{}, true, endRestoreHere(ctx, b, guest, opts, began)
}

// endRestoreHere ends began here, which is over as the cluster said over asks, and refuses where opts would restore another backup than it was of.
func endRestoreHere(ctx context.Context, b *config.Bootstrap, asks *jetstream.Coordination, opts RestoreOptions, began restoreSays) error {
	if began.From != opts.From {
		asks.Close()
		return fmt.Errorf("%w: the restore that was stopped here, of %s, is over on the others. End it here with `crewlet restore` of that "+
			"backup. To replace what the cluster has: %s", ErrClusterHolds, cmp.Or(began.From, onAnotherServer), anewEverywhere)
	}
	return endHere(ctx, b, asks, began, opts.Progress)
}

// notEmpty is [ErrNotEmpty] for what report says that the node holds.
func notEmpty(report RestoreReport, broker *jetstream.Coordination) error {
	holds := "its broker holds streams the backup does not name"
	if len(report.Held) > 0 {
		holds = "it holds " + words.And(report.Held)
	}
	return fmt.Errorf("%w: %s. Restore onto a fresh node, or pass -force to "+
		"replace what it holds with the backup%s%s", ErrNotEmpty, holds,
		leftoverNote(report.Leftover), externalNote(broker))
}

// leftHalfway is [ErrPartlyRestored] for err, over the other server of cluster that is gone where one is.
//
// IT SAYS SO BEFORE THE BROKER STOPS, which may take minutes ([restoreStops]).
func leftHalfway(ctx context.Context, cluster *restoreCluster, broker *jetstream.Coordination, progress backup.Progress, err error) error {
	if cluster != nil {
		err = andNow(cluster.over(ctx, broker.Conn(), err))
	}
	progress.Say("the restore ends before it is over, and this server's broker is being stopped: %v", err)
	return fmt.Errorf("%w: %w", ErrPartlyRestored, err)
}

// andNow is err with what is left to do for whoever ran a restore onto a cluster that ended with it, in the words of the guide
// (docs/guides/backup.md). One that lost a server says the first half itself.
func andNow(err error) error {
	next := "Run `crewlet restore -serve` again on the others where it ended, and the same command with -force here"
	if errors.Is(err, ErrRestoreServer) {
		next = "Run the same command with -force here"
	}
	return fmt.Errorf("%w. %s: every server starts empty for that, and the backup is untouched", err, next)
}

// removeMarker takes [RestoreMarker] away for good, once a restore is over.
func removeMarker(b *config.Bootstrap) error {
	if err := removeForGood(RestoreMarker(b), hostbox.SyncDir); err != nil {
		return fmt.Errorf("%w: remove %s: %w", ErrPartlyRestored, RestoreMarker(b), err)
	}
	return nil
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
	replace []string // the streams on an external one that go first
	onto    backup.Onto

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

// restoreAll restores the objects, the streams, which it answers as they went in, and the object
// store's record, and mints the usage totals a new epoch.
func restoreAll(ctx context.Context, b *config.Bootstrap, v backup.Verified, report *RestoreReport,
	into restoreInto, progress backup.Progress) (in []shortcopy.Restored, err error) {
	broker := into.broker
	if into.objects != nil {
		if report.Objects, err = v.RestoreObjects(ctx, into.objects, progress); err != nil {
			return nil, err
		}
	}
	if len(v.Manifest().Streams) > 0 {
		report.Broker = broker.Where()
		timing := jsprovision.Clustered(clusteredStream(b)).Timing()
		for _, name := range into.replace {
			if err = jsapi.DeleteStream(ctx, timing, broker.JetStream(), name); err != nil {
				return nil, fmt.Errorf("engine: delete the stream %s the node held: %w", name, err)
			}
			progress.Say(deletedStream, name)
		}
		copies := 0 // As the backup has it.
		if ontoCluster(b) {
			copies = copiesOnCluster(b)
		}
		if in, err = v.RestoreStreams(ctx, broker.Conn(), broker.API(), copies, into.onto, progress); err != nil {
			return nil, err
		}
		// ONLY WHERE THIS RESTORE BROUGHT THE REGISTER BACK: one that a cluster kept, or got
		// back with its own restore, knows more of what its nodes read than the backup does.
		if err = restorePositions(ctx, b, broker, v.Manifest()); err != nil {
			return nil, err
		}
		progress.Say("put back where every node stood before the backup's first copy")
	}
	// ONCE THE STREAMS ARE IN, beside which its room was judged, and any bucket that they
	// replace is gone.
	if into.bucket > 0 {
		if report.Objects, err = filesIntoBroker(ctx, b, v, broker, into.bucket, progress); err != nil {
			return nil, err
		}
	}
	if changed, holdErr := holdToLogs(ctx, b, broker, v.Manifest()); holdErr != nil {
		return nil, holdErr
	} else if changed > 0 {
		progress.Say("brought back %d record(s) of the coordination store that counted more than the restored logs hold",
			changed)
	}
	// WITH OR WITHOUT STREAMS IN THE BACKUP: on an external broker the record
	// came back with the cluster's own restore, done before this one.
	if report.MovedObjectStore, report.UntoldObjectStore, err = pointObjectStore(ctx, b, broker); err != nil {
		return nil, err
	}
	if report.MovedObjectStore != "" {
		progress.Say("pointed the fleet's object store record at %s (the backup named %s)",
			b.Store.Objects.Identity(), report.MovedObjectStore)
	}
	if report.UntoldObjectStore != "" {
		progress.Say("took %s out of the settings of the whole fleet, which had the files be there: a company that still keeps its files there would "+
			"lose some to this one. Where none does, say it again once a node runs, with `crewlet fleet set`", report.UntoldObjectStore)
	}
	if ontoCluster(b) {
		if report.UntoldCopies, err = untellCopies(ctx, b, broker); err != nil {
			return nil, err
		}
		if report.UntoldCopies > 0 {
			progress.Say("took stream.replicas=%d out of the settings of the whole fleet: this cluster's servers say %d", report.UntoldCopies, copiesOnCluster(b))
		}
	}
	if report.UsageTotalsEpoch, report.BackupUsageTotalsEpoch, err = renewUsageTotalsEpoch(ctx, b,
		broker); err != nil {
		return nil, err
	}
	progress.Say("minted the usage totals epoch %s: the totals are the backup's again", report.UsageTotalsEpoch)
	return in, nil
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

// beginRestore is a restore's FIRST WRITE: the directories of b's store files, whose locks it takes, then the marker, which only a completed
// restore removes. Cluster is nil for a restore onto this server alone. WHOEVER INTERRUPTED IT BY NOW has the node as it was: what comes next
// may be to delete what it holds, which reads nothing that would end by ctx.
func beginRestore(ctx context.Context, b *config.Bootstrap, locks *storeLocks, from string, cluster *restoreCluster) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("engine: before the restore wrote anything: %w", err)
	}
	if err := locks.holdNew(storePaths(b)...); err != nil {
		return err
	}
	restore := ""
	if cluster != nil {
		restore = cluster.id
	}
	return writeMarker(b, from, restore)
}

// writeMarker writes [RestoreMarker], naming the backup it came from. THE NOTE OF THE RESTORE BEFORE IS GONE FOR GOOD once this returns:
// back beside the mark after a power cut, over a store that is half filled, it would say that all is done ([restoreOverBefore]). RESTORE is which it is, where that
// is known, for a server of a cluster.
func writeMarker(b *config.Bootstrap, from, restore string) error {
	path := RestoreMarker(b)
	is := restoreSays{Says: "A restore onto this node isn't over; `crewlet run` says what to do.", Restore: restore, From: from}
	if err := is.write(path); err != nil {
		return fmt.Errorf("engine: write the restore marker %s: %w", path, err)
	}
	if err := removeForGood(RestoredNote(b), hostbox.SyncDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("engine: remove the note of the restore before: %w", err)
	}
	return nil
}

// removeForGood removes the file at path, which no power cut brings back once this returns: sync has made its directory durable.
func removeForGood(path string, sync func(dir string) error) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return sync(filepath.Dir(path))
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

// sameNode refuses a backup taken on another node id than b's, unless renaming, and any under an id that a state log of it has evicted:
// NOBODY APPLIES WHAT SUCH A NODE WRITES, and it can't have itself back, so on a server alone it would stay so for good.
func sameNode(b *config.Bootstrap, m backup.Manifest, rename bool) error {
	id, err := config.ResolveNodeID(b, nil)
	switch {
	case err != nil:
		return fmt.Errorf("engine: %w", err)
	case slices.Contains(m.Evicted, id):
		return fmt.Errorf("%w: the company's logs have evicted %q, as they do with a server that is removed, and drop what a node writes "+
			"under that id. Set node.id to another one and pass -rename-node (docs/guides/backup.md, \"Restoring\")", ErrRestoreTarget, id)
	case id == m.NodeID || rename:
		return nil
	}
	return fmt.Errorf("%w: it was taken on %q and this node is %q. Set node.id to %q, or pass "+
		"-rename-node to restore it under %q (docs/guides/backup.md, \"Restoring\")",
		ErrNodeRenamed, m.NodeID, id, m.NodeID, id)
}

// restorable refuses a node that no restore goes onto, by the rule
// [OpenFleetStore] applies to reaching the fleet's store.
func restorable(b *config.Bootstrap) error {
	switch {
	case !HoldsEstate(b) || b.BrokerKind() == placement.BrokerLeaf:
		return fmt.Errorf("%w: it holds no data, so a backup's estates are not its to hold; "+
			"restore onto a node with the data role", ErrNoRestoreHere)
	case ontoCluster(b) && b.Stream.Cluster.OtherMembers() == 0:
		return fmt.Errorf("%w: it is a member of the cluster %q, and stream.cluster.peers names no other. A restore onto a cluster needs "+
			"all of its servers", ErrNoRestoreHere, b.Stream.Cluster.Name)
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
	// ITS OWN BROKER.
	switch copies, err := m.StreamsCopies(); {
	case err != nil:
		return err
	case copies == 0:
		return fmt.Errorf("%w: the backup holds no stream snapshots, since it was taken on a "+
			"node of an external NATS cluster, whose streams are backed up at the cluster. "+
			"Restore those there and set stream.url to that cluster", ErrRestoreTarget)
	case copies > 1 && !ontoCluster(b):
		return fmt.Errorf("%w: its streams were kept in %d copies, and this node's broker is one "+
			"server, which refuses a stream of more than one. Restore it onto a cluster of as many servers "+
			"(docs/guides/backup.md, \"Restoring onto a cluster\")", ErrRestoreTarget, copies)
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

// openRestoreBroker reaches the node's broker as [OpenFleetStore] does: its
// own embedded one on its store directory, with no leaf listener and no fsync
// per write until [jetstream.Coordination.Seal], or the external one it dials.
// Claim is the restore's own on that directory, nil where it has none.
func openRestoreBroker(ctx context.Context, b *config.Bootstrap, claim *jetstream.StoreClaim) (*jetstream.Coordination, error) {
	cfg, err := streamConfig(ctx, b)
	if err != nil {
		return nil, err
	}
	cfg.LeafPort, cfg.LeafHost, cfg.LeafAdvertise = 0, "", ""
	broker, err := jetstream.OpenRestore(ctx, cfg, claim)
	if err != nil {
		return nil, fmt.Errorf("engine: reach the broker to restore into: %w", err)
	}
	return broker, nil
}

// deletedStream is what the progress says of a stream that went before the backup's came.
const deletedStream = "deleted the stream %s the node held"

// openEmptiedBroker is [openRestoreBroker] of this node's own broker once all that it held is gone, whose directory claim holds. Replace names
// the streams.
//
// THEIR DIRECTORY GOES BEFORE THE SERVER STARTS, as on each server of a cluster that is restored ([startEmpty]). A server deletes no stream
// that it can't open, and one that was in a cluster can't open those that were kept in several copies there: restored under its name, a
// stream would begin with the messages that are there still, and the restore end halfway.
func openEmptiedBroker(ctx context.Context, b *config.Bootstrap, claim *jetstream.StoreClaim, replace []string,
	progress backup.Progress) (*jetstream.Coordination, error) {
	if err := claim.Empty(); err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	for _, name := range replace {
		progress.Say(deletedStream, name)
	}
	return openRestoreBroker(ctx, b, claim)
}

// Leftover is a stream the broker holds that the backup does not name, and
// whether a forced restore deletes it.
type Leftover struct {
	Name     string
	Replaced bool
}

// streamsToReplace is what a forced restore deletes before restoring, and the
// streams the backup does not name, of those that the broker holds. On the node's
// OWN broker, for which broker is nil, every stream is the replaced company's, so all
// go and nothing of its timeline survives. On an EXTERNAL one only the backup's streams
// and those named as this engine names its own ([jetstream.OwnStream]) go; any other is
// somebody else's.
func streamsToReplace(streams []string, broker *jetstream.Coordination, m backup.Manifest) (replace []string, leftover []Leftover) {
	for _, name := range streams {
		ours := backupNames(m, name)
		goes := ours || broker == nil || jetstream.OwnStream(name)
		if goes {
			replace = append(replace, name)
		}
		if !ours {
			leftover = append(leftover, Leftover{Name: name, Replaced: goes})
		}
	}
	return replace, leftover
}

// streamsOn names the streams that broker holds, sorted: by the metadata leader's list,
// each page asked again while nobody answers it, as a backup lists them
// ([jsapi.Meta.StreamNames]).
func streamsOn(ctx context.Context, broker *jetstream.Coordination) ([]string, error) {
	var names []string
	meta, err := jsapi.NewMeta(broker.JetStream())
	if err == nil {
		err = meta.StreamNames(ctx, func(name string) error {
			names = append(names, name)
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("engine: list the streams on %s: %w", broker.Where(), err)
	}
	slices.Sort(names)
	return names, nil
}

// ownStore names the streams that this node's own broker holds, sorted, READ IN ITS DIRECTORY WITH NO SERVER STARTED THERE. One that was in a
// cluster opens none of those that were kept in several copies there, and names them to nobody. And a start marks the directory as one whose
// server ran alone, which its cluster doesn't take back: neither a dry run nor a refused restore may do that. Those that it only kept something
// of beside its own files are among them ([shortcopy.StreamsBeside]).
//
// THE DIRECTORY IS CLAIMED FROM THE LOOK ON, but by a dry run: an engine that started between that and the marker would run on under it.
func ownStore(b *config.Bootstrap, dryRun bool) (names []string, claim *jetstream.StoreClaim, err error) {
	cfg, err := brokerOf(b)
	if err != nil {
		return nil, nil, err
	}
	if dryRun {
		err = jetstream.ProbeStore(cfg)
	} else {
		claim, err = jetstream.ClaimStore(cfg)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("engine: look at the streams to replace: %w", err)
	}
	names, err = jetstream.StreamsKept(b.Stream.StoreDir)
	beside, unread := shortcopy.StreamsBeside(b.Stream.StoreDir)
	if err = errors.Join(err, unread); err != nil {
		claim.Release()
		return nil, nil, fmt.Errorf("engine: look at the streams to replace: %w", err)
	}
	names = append(names, beside...)
	slices.Sort(names)
	return slices.Compact(names), claim, nil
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
	// Its bucket goes with it.
	if err = untell(ctx, fleet, set, given, map[string]any{"store": map[string]any{"objects": map[string]any{"backend": nil}}}); err != nil {
		return "", err
	}
	return to.Identity(), nil
}

// untellCopies takes the number of each stream's copies out of the restored settings of the whole fleet, unless that is this cluster's,
// and answers what it was, 0 for nothing. The engine would else give the streams that number as soon as it runs, which another
// broker had the servers for.
func untellCopies(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination) (int, error) {
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return 0, err
	}
	set, _, err := fleet.FleetSettings(ctx)
	if err != nil {
		return 0, fmt.Errorf("engine: read the restored settings of the whole fleet: %w", err)
	}
	given, err := config.ReadFleetSettings(set.Settings)
	if err != nil {
		return 0, err
	}
	over, err := given.Over(b)
	if err != nil || over.Stream.Replicas == b.Stream.Replicas {
		return 0, err
	}
	if err = untell(ctx, fleet, set, given, map[string]any{"stream": map[string]any{"replicas": nil}}); err != nil {
		return 0, fmt.Errorf("engine: take the number of copies out of the restored settings of the whole fleet: %w", err)
	}
	return over.Stream.Replicas, nil
}

// untell makes change to set, the restored settings of the whole fleet, which are given.
func untell(ctx context.Context, fleet coord.Fleet, set coord.FleetSettings, given config.FleetSettings, change map[string]any) error {
	to, err := given.Change(change)
	if err != nil {
		return err
	}
	now, err := storeTime(ctx, fleet)
	if err != nil {
		return err
	}
	set.By, set.ByKind, set.OperatorID, set.At = fleetSettingsAuthor.Name, fleetSettingsAuthor.Kind, "", coord.CutAt(now)
	if set.Settings, err = to.Is.Text(); err != nil {
		return err
	}
	switch _, ok, err := fleet.SetFleetSettings(ctx, set); {
	case err != nil:
		return err
	case !ok:
		return ErrFleetSettingsMoved
	}
	return nil
}

// VerifyBackup is [backup.Verify] against the state logs this build registers:
// whether this binary can restore the backup in dir, read without a node.
func VerifyBackup(ctx context.Context, dir string, progress backup.Progress) (backup.Verified, error) {
	return backup.Verify(ctx, dir, registeredLogs(), progress)
}
