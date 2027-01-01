package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// restoreRoom is what a broker has room for, which a restore asks before its first
// write: what is refused after that leaves the node partly restored.
//
// WHAT THE BROKER WOULD TAKE IS NEVER REFUSED, so a figure that nobody can read refuses
// nothing.
type restoreRoom struct {
	// limit is what the broker's streams may reserve between them, and where it states
	// none what this node sizes its own by instead ([unstatedLimit]).
	limit int64

	// left is how much of that a restore may take, negative where the broker states no
	// limit, and source who sets that one.
	left   int64
	source jetstream.BudgetSource

	// bucket is how much the bucket for the company's files may hold where there is one
	// that the restore leaves, else 0. One that rests is given as much as a new one gets.
	bucket int64
}

// roomOn is what broker has room for once the streams that replace names are gone. No
// broker is this node's own that holds nothing yet, which isn't started to be asked.
func roomOn(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, replace []string) (restoreRoom, error) {
	if broker == nil {
		return roomOnceStarted(ctx, b, 0), nil
	}
	budget, err := broker.StreamBudget(ctx, max(b.Stream.Replicas, 1))
	if err != nil {
		return restoreRoom{}, fmt.Errorf("engine: ask %s what it has room for: %w", broker.Where(), err)
	}
	room := restoreRoom{limit: budget.Limit, left: budget.Limit, source: budget.Source}
	if budget.Limit < 0 {
		free, _ := freeForStreams(ctx, b)
		room.limit = unstatedLimit(free)
	}
	if !broker.External() {
		return room, nil // EVERY STREAM ON IT GOES ([streamsToReplace]).
	}
	stays := budget.Committed
	for _, name := range replace {
		goes, askErr := mayHold(ctx, broker, name)
		if askErr != nil {
			return restoreRoom{}, askErr
		}
		stays -= goes
	}
	if room.left >= 0 {
		room.left = max(room.left-stays, 0)
	}
	if !slices.Contains(replace, natsobj.Stream) {
		if room.bucket, err = mayHold(ctx, broker, natsobj.Stream); room.bucket == natsobj.AtRest {
			room.bucket = 0
		}
	}
	return room, err
}

// roomOnceStarted is what this node's own broker has room for once it has started, with
// every stream on it replaced and coming more bytes on its disk by then.
func roomOnceStarted(ctx context.Context, b *config.Bootstrap, coming int64) restoreRoom {
	free, kept := freeForStreams(ctx, b)
	if b.Stream.URL != "" {
		return restoreRoom{limit: unstatedLimit(free), left: -1, source: jetstream.BudgetUnstated}
	}
	limit := b.Stream.StoreMaxBytes
	if limit <= 0 {
		// AS [brokerLimit] AND nats-server DERIVE IT, from what is free and what the broker
		// holds already. Where neither says anything the broker itself is asked.
		stored, err := machine.TreeBytes(b.Stream.StoreDir)
		if err != nil || free <= 0 {
			return restoreRoom{limit: unstatedLimit(free), left: -1, source: jetstream.BudgetUnstated}
		}
		limit = unstatedLimit(max(free+stored-kept-coming, 0)) // Both have what is kept of whole copies.
	}
	return restoreRoom{limit: limit, left: limit, source: jetstream.BudgetServerStore}
}

// freeForStreams is what is free on the volume of this node's streams, 0 where it doesn't
// say, with what gives way there, of which kept is what the broker keeps of whole copies.
func freeForStreams(ctx context.Context, b *config.Bootstrap) (free, kept int64) {
	free, err := machine.FreeBytes(streamVolume(b))
	if err != nil {
		return 0, 0
	}
	backups, kept := givesWayOn(ctx, b, streamVolume(b))
	return free + backups + kept, kept
}

// mayHold is how much the stream named name may hold on broker, 0 where there is none.
func mayHold(ctx context.Context, broker *jetstream.Coordination, name string) (int64, error) {
	set, err := jsapi.SettingsOf(ctx, jsprovision.Clustered(true).Timing(), broker.JetStream(), name)
	switch {
	case errors.Is(err, natsjs.ErrStreamNotFound):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("engine: ask %s how much the stream %s may hold: %w", broker.Where(), name, err)
	}
	return max(set.Config.MaxBytes, 0), nil
}

// intoBroker reports whether m's files go into the broker's own bucket: the backup has
// each by itself, as it has them from a bucket, and this node keeps them on the broker.
func intoBroker(b *config.Bootstrap, m backup.Manifest) bool {
	return m.Objects != nil && m.Objects.Dir != "" && b.Store.Objects.BackendOrDefault() == config.ObjectBackendNATS
}

// bucketFor is how much the bucket that m's files go into may hold on a broker with room, 0
// where none go there. It refuses a backup that the broker would refuse part way.
//
// WHAT A NODE GIVES A BUCKET THAT IT MAKES, or HALF AS MUCH AGAIN AS THE FILES where that is
// more, so that the bucket isn't near its ceiling as the company starts. It leaves the
// coordination records their room ([objectsCoordinationFloor]) for as long as the files
// themselves have theirs.
func bucketFor(b *config.Bootstrap, m backup.Manifest, room restoreRoom) (int64, error) {
	needs, takes, err := m.StreamsRoom(max(b.Stream.Replicas, 1), ontoCluster(b))
	if err != nil {
		return 0, err
	}
	sizes := func(needs, has int64) (string, string) { return (&backup.NoRoomError{Needs: needs, Free: has}).Sizes() }
	if room.left >= 0 && needs > room.left {
		wants, has := sizes(needs, room.left)
		return 0, fmt.Errorf("%w: its streams need %s of the broker's limit, and %s of it is left: %s", ErrRestoreTarget,
			wants, has, limitSource(room.source, streamVolume(b)))
	}
	if !intoBroker(b, m) {
		return 0, nil
	}
	files, written := natsobj.RoomFor(m.Objects.Objects, m.Objects.Bytes), b.Store.Objects.NatsMaxBytes
	switch {
	case room.bucket > 0 && files > room.bucket:
		wants, has := sizes(files, room.bucket)
		return 0, fmt.Errorf("%w: its files need %s, and the bucket that the broker has for them (the stream %s) may hold %s. "+
			"Raise that stream's max_bytes first", ErrRestoreTarget, wants, natsobj.Stream, has)
	case room.bucket > 0:
		return room.bucket, nil
	case written > 0 && files > written:
		wants, has := sizes(files, written)
		return 0, fmt.Errorf("%w: its files need %s, and store.objects.nats_max_bytes has the broker's bucket hold %s. "+
			"Raise it, or leave it out", ErrRestoreTarget, wants, has)
	}
	left := config.NatsObjectsMaxBytesCeiling
	if room.left >= 0 {
		left = min(left, room.left-takes)
	}
	least := max(files, written)
	if written <= 0 {
		least = max(files, config.NatsObjectsMaxBytesFloor)
	}
	if least > left {
		wants, has := sizes(least, left)
		return 0, fmt.Errorf("%w: beside its streams, the bucket for its files needs %s of the broker's limit, and %s of it is "+
			"left: %s. Or restore them into an S3 bucket (store.objects.backend: s3)", ErrRestoreTarget, wants, has,
			limitSource(room.source, streamVolume(b)))
	}
	if written > 0 {
		return written, nil
	}
	wants := max(derivedObjectsReservation(room.limit, b.Stream.DeclaredLogCeilings()), files+files/2)
	return max(min(wants, left-objectsCoordinationFloor), least), nil
}

// filesIntoBroker puts the backup's files into broker's own bucket. One that it makes may
// hold ceiling, and so may one from now on that rests since they are elsewhere.
func filesIntoBroker(ctx context.Context, b *config.Bootstrap, v backup.Verified, broker *jetstream.Coordination, ceiling int64,
	progress backup.Progress) (backup.ObjectsRestored, error) {
	opening, cancel := context.WithTimeout(ctx, jsprovision.Clustered(clusteredStream(b)).SequenceBudget())
	defer cancel()
	has, err := mayHold(opening, broker, natsobj.Stream)
	if err != nil {
		return backup.ObjectsRestored{}, err
	}
	if has == natsobj.AtRest {
		if err = broker.SetStreamSize(opening, natsobj.Stream, uint64(ceiling)); err != nil {
			return backup.ObjectsRestored{}, fmt.Errorf("engine: give the bucket for the files on %s room: %w", broker.Where(), err)
		}
	}
	bucket, err := openBucketOn(opening, b, broker.JetStream(), ceiling, b.Store.Objects.NatsMaxBytes > 0, jsapi.NewLinkWindow(), nil)
	if err != nil {
		return backup.ObjectsRestored{}, fmt.Errorf("engine: open the bucket for the files on %s: %w", broker.Where(), err)
	}
	return v.RestoreObjects(ctx, bucket, progress)
}
