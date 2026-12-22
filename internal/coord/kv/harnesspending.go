// A WAITING CAPTURE'S HEAD rides the message of its body ([headStated]), one
// header in the one conditional publish that writes both, so a listing reads
// every head over a pass of headers alone and no body is stored without one.
// Unlike a run's standing it varies with what waits, so its class counts it.

package kv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// ---- the harness memory that waits -------------------------------------- //

// HarnessPendingStream is the stream of the bucket of a company on the default
// prefix, the one every node opens.
const HarnessPendingStream = "KV_" + defaultBucketPrefix + harnessPendingSuffix

// harnessPendingHeader is the header a capture's head rides in.
const harnessPendingHeader = "Crewlet-Harness-Pending"

// headStated is a capture's head beside its body ([stated]), counted by its
// class as [coord.EncodeHarnessPending] counts it. The header's name is within
// what [kvHeaderBytes] keeps for a standing, which no capture states.
type headStated string

func (h headStated) header() nats.Header { return nats.Header{harnessPendingHeader: {string(h)}} }

func (h headStated) counted() int { return len(h) }

// pendingBucket is the harness pending bucket, the one bucket a company may not
// have ([coord.ErrNoHarnessPendingRoom]): made after everything else reserved on
// the broker ([FleetStore.KeepHarnessPending]), where [OpenFleet] runs before.
type pendingBucket struct {
	js        jetstream.JetStream
	cfg       jetstream.KeyValueConfig
	reach     Reach
	clustered jsprovision.Clustered

	// found is the bucket once this process has seen it. KEPT FOR GOOD: from
	// then on a broker that lost it fails each call, never "no queue".
	mu    sync.Mutex
	found jetstream.KeyValue
}

// openPending is the bucket, LOOKED UP UNTIL IT IS FOUND, since a peer may make it
// after this node opened its store: [coord.ErrNoHarnessPendingRoom] where the
// broker says there is none, [coord.ErrUnavailable] where it does not say. A
// function of b, so the key classes' gate reads which bucket it answers.
func openPending(ctx context.Context, b *pendingBucket) (jetstream.KeyValue, error) {
	b.mu.Lock()
	found := b.found
	b.mu.Unlock()
	if found != nil {
		return found, nil
	}
	bucket, err := jsprovision.LookupBucket(ctx, b.js, b.cfg.Bucket)
	switch {
	case errors.Is(err, jetstream.ErrBucketNotFound):
		return nil, fmt.Errorf("%w: the company has no %s bucket, which a data node makes at its start where "+
			"the broker has room for its %d bytes", coord.ErrNoHarnessPendingRoom, b.cfg.Bucket, b.cfg.MaxBytes)
	case err != nil:
		return nil, unavailable("look up the harness memory that waits", err)
	}
	return b.hold(bucket), nil
}

// hold keeps bucket as the one this process works on, settled.
func (b *pendingBucket) hold(bucket jetstream.KeyValue) jetstream.KeyValue {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.found == nil {
		b.found = settled(b.js, bucket, b.reach, bool(b.clustered), harnessPendingHolding)
	}
	return b.found
}

// create makes the bucket, asked ONCE of a broker that answers: every log is
// placed by now, so an unplaceable create is peers with no room, never a
// cluster still forming ([createKeyValue]).
func (b *pendingBucket) create(ctx context.Context) (jetstream.KeyValue, error) {
	createCtx, cancel := context.WithTimeout(ctx, b.clustered.Budget())
	defer cancel()
	var made jetstream.KeyValue
	err := jsprovision.Ask(createCtx, b.clustered.AskTerm(), func(ctx context.Context) error {
		var e error
		made, e = b.js.CreateKeyValue(ctx, b.cfg)
		return e
	}, nil)
	switch {
	case err == nil:
		return made, nil
	case jsprovision.OutOfCapacity(err), jsprovision.Unplaceable(err), jsprovision.NoApplicableLimit(err):
		return nil, fmt.Errorf("%w: the broker refused %s its %d bytes: %w", coord.ErrNoHarnessPendingRoom,
			b.cfg.Bucket, b.cfg.MaxBytes, err)
	case jsprovision.Refused(err):
		return nil, fmt.Errorf("coord/kv: create %s: %w", b.cfg.Bucket, err)
	}
	// A PEER MAY HAVE MADE IT, as in [openBucket].
	made, readErr := jsprovision.Settle(ctx,
		func(ctx context.Context) (jetstream.KeyValue, error) { return b.js.KeyValue(ctx, b.cfg.Bucket) })
	if readErr != nil {
		return nil, unavailable("create "+b.cfg.Bucket, fmt.Errorf("%w (and reading it back: %w)", err, readErr))
	}
	return made, nil
}

// KeepHarnessPending makes the company's queue for harness memory where it has
// none, once room says the broker can reserve its ceiling: a data node's to call,
// after its logs have theirs. A nil error is a company that keeps one, whoever
// made it; [coord.ErrNoHarnessPendingRoom] one that keeps none, by room's own
// answer or the broker's; any other a broker that did not answer, or a bucket on
// fewer replicas than this node is configured for ([observeBucket]).
func (f *FleetStore) KeepHarnessPending(ctx context.Context, room func(context.Context) error) error {
	b := f.harnessPending
	bucket, err := openPending(ctx, b)
	if errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		if err = room(ctx); err != nil {
			return err
		}
		bucket, err = b.create(ctx)
	}
	if err != nil {
		return err
	}
	bucket, facts, err := observeBucket(ctx, f.js, b.hold(bucket), b.cfg)
	if err != nil {
		return err
	}
	reportRetention(ctx, bucket.Bucket(), b.cfg.TTL, facts)
	return nil
}

// HarnessPendingHeads is the head of every capture that waits.
func (f *FleetStore) HarnessPendingHeads(ctx context.Context) ([]coord.HarnessPendingHead, error) {
	listing, err := f.ListHarnessPending(ctx, "")
	if err != nil {
		return nil, err
	}
	return listing.Whole()
}

// SeatHarnessPendingHeads is the head of every capture of one seat's.
func (f *FleetStore) SeatHarnessPendingHeads(ctx context.Context, handle string) ([]coord.HarnessPendingHead, error) {
	if handle == "" {
		return nil, errors.New("coord/kv: a seat's waiting harness memory needs its handle")
	}
	listing, err := f.ListHarnessPending(ctx, handle)
	if err != nil {
		return nil, err
	}
	return listing.Whole()
}

// ListHarnessPending lists what waits, of one seat's or of every one's: a
// certified pass of headers alone ([listHeadersUnder]).
func (f *FleetStore) ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error) {
	keys, what := coord.DocumentFilter(coord.HarnessPendingClass), "the harness memory that waits"
	if handle != "" {
		keys, what = coord.DocumentFilter(coord.HarnessPendingClass, handle), what+" for "+handle
	}
	var out coord.HarnessPendingListing
	bucket, err := openPending(ctx, f.harnessPending)
	switch {
	case errors.Is(err, coord.ErrNoHarnessPendingRoom):
		return out, nil
	case err != nil:
		return out, err
	}
	err = listHeadersUnder(ctx, f.js, bucket, keys, what, func(kve jetstream.KeyValueEntry) error {
		head, unread := harnessPendingHeadOf(kve)
		if unread != nil {
			// THE PASS GOES ON: whether one record that does not read ends the
			// answer is its reader's to say ([coord.HarnessPendingListing.Whole]).
			out.Unread = append(out.Unread, harnessPendingUnread(kve, unread))
			return nil
		}
		out.Heads = append(out.Heads, head)
		return nil
	})
	if err != nil {
		return coord.HarnessPendingListing{}, err
	}
	out.Sort()
	return out, nil
}

// harnessPendingUnread is an entry whose head does not read, by err.
func harnessPendingUnread(kve jetstream.KeyValueEntry, err error) coord.UnreadHarnessPending {
	id, _ := coord.HarnessPendingIDOf(kve.Key())
	return coord.UnreadHarnessPending{Key: kve.Key(), ID: id, Version: kve.Revision(), Err: err}
}

// harnessPendingHeadOf is the head an entry's message states.
func harnessPendingHeadOf(kve jetstream.KeyValueEntry) (coord.HarnessPendingHead, error) {
	id, ok := coord.HarnessPendingIDOf(kve.Key())
	if !ok {
		return coord.HarnessPendingHead{}, fmt.Errorf("coord/kv: %s holds %q, which names no waiting capture, "+
			"so what it keeps cannot be told", kve.Bucket(), kve.Key())
	}
	return coord.DecodeHarnessPendingHead(id, headersOf(kve).Get(harnessPendingHeader), kve.Revision())
}

// HarnessPending reads one capture whole from the stream leader.
func (f *FleetStore) HarnessPending(ctx context.Context, id coord.HarnessPendingID) (coord.HarnessPending, bool, error) {
	if err := id.Validate(); err != nil {
		return coord.HarnessPending{}, false, err
	}
	bucket, err := openPending(ctx, f.harnessPending)
	switch {
	case errors.Is(err, coord.ErrNoHarnessPendingRoom):
		return coord.HarnessPending{}, false, nil
	case err != nil:
		return coord.HarnessPending{}, false, err
	}
	entry, err := f.get(ctx, bucket, coord.HarnessPendingKey(id))
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return coord.HarnessPending{}, false, nil
	case err != nil:
		return coord.HarnessPending{}, false, unavailable("read the harness memory that waits", err)
	}
	head, err := harnessPendingHeadOf(entry)
	if err != nil {
		return coord.HarnessPending{}, false, err
	}
	return coord.HarnessPending{HarnessPendingHead: head, Body: bytes.Clone(entry.Value())}, true, nil
}

// CreateHarnessPending files p where nothing waits under its id.
func (f *FleetStore) CreateHarnessPending(ctx context.Context, p coord.HarnessPending) (bool, error) {
	head, err := coord.EncodeHarnessPending(p)
	if err != nil {
		return false, err
	}
	bucket, err := openPending(ctx, f.harnessPending)
	if err != nil {
		return false, err
	}
	_, err = createKey(ctx, f.js, bucket, coord.HarnessPendingKey(p.ID), p.Body, headStated(head))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, jetstream.ErrKeyExists):
		return false, nil
	}
	return false, pendingUnwritten("file harness memory to wait", err)
}

// pendingUnwritten is a write of a capture that did not land: a refusal where
// the bucket holds its ceiling, which the broker decides before it stores
// anything, and otherwise the store that did not answer.
func pendingUnwritten(what string, err error) error {
	if jsprovision.StreamFull(err) {
		return fmt.Errorf("%w: %s: the bucket holds its ceiling: %w", coord.ErrNoHarnessPendingRoom, what, err)
	}
	return unavailable(what, err)
}

// UpdateHarnessPending writes p over its record at p.Version.
func (f *FleetStore) UpdateHarnessPending(ctx context.Context, p coord.HarnessPending) (coord.HarnessPendingHead, bool, error) {
	head, err := coord.EncodeHarnessPending(p)
	if err != nil {
		return coord.HarnessPendingHead{}, false, err
	}
	if p.Version == 0 {
		// THE BROKER READS ZERO AS "no message yet": a create.
		return coord.HarnessPendingHead{}, false, nil
	}
	bucket, err := openPending(ctx, f.harnessPending)
	switch {
	case errors.Is(err, coord.ErrNoHarnessPendingRoom):
		return coord.HarnessPendingHead{}, false, nil
	case err != nil:
		return coord.HarnessPendingHead{}, false, err
	}
	h, ok := bucket.(headedWriter)
	if !ok {
		return coord.HarnessPendingHead{}, false, fmt.Errorf("coord/kv: %s is not a bucket settled where it was "+
			"opened, so nothing states a capture's head beside it", bucket.Bucket())
	}
	revision, err := h.update(ctx, coord.HarnessPendingKey(p.ID), p.Body, p.Version, headStated(head))
	switch {
	case err == nil:
	case lostUpdateRace(err):
		return coord.HarnessPendingHead{}, false, nil
	default:
		return coord.HarnessPendingHead{}, false, pendingUnwritten("change harness memory that waits", err)
	}
	written, err := coord.DecodeHarnessPendingHead(p.ID, head, revision)
	return written, err == nil, err
}

// PurgeHarnessPending removes id's record at or below version with the purge
// the marker sweep makes ([leaderPurge.through]), never the bucket's own: a KV
// removal writes a marker, which a stream at its limit refuses just when a
// drain must make room.
func (f *FleetStore) PurgeHarnessPending(ctx context.Context, id coord.HarnessPendingID, version uint64) (bool, error) {
	if err := id.Validate(); err != nil {
		return false, err
	}
	if version == 0 {
		return false, nil
	}
	bucket, err := openPending(ctx, f.harnessPending)
	switch {
	case errors.Is(err, coord.ErrNoHarnessPendingRoom):
		return false, nil
	case err != nil:
		return false, err
	}
	purge, err := newLeaderPurge(f.js, bucket)
	if err != nil {
		return false, err
	}
	removed, err := purge.through(ctx, coord.HarnessPendingKey(id), version)
	if err != nil {
		return false, unavailable("remove harness memory that waited", err)
	}
	return removed > 0, nil
}

// PurgeSeatHarnessPending removes what waits under handle's keys, whatever it
// holds ([coord.HarnessPendings]). A record that does not go holds up no other.
func (f *FleetStore) PurgeSeatHarnessPending(ctx context.Context, handle, harness string) (int, error) {
	of, err := coord.HarnessPendingOf(handle, harness)
	if err != nil {
		return 0, err
	}
	bucket, err := openPending(ctx, f.harnessPending)
	switch {
	case errors.Is(err, coord.ErrNoHarnessPendingRoom):
		return 0, nil
	case err != nil:
		return 0, err
	}
	purge, err := newLeaderPurge(f.js, bucket)
	if err != nil {
		return 0, err
	}
	listed := map[string]uint64{}
	err = listHeadersUnder(ctx, f.js, bucket, coord.DocumentFilter(of...),
		"the harness memory that waits for "+handle, func(kve jetstream.KeyValueEntry) error {
			listed[kve.Key()] = kve.Revision()
			return nil
		})
	if err != nil {
		return 0, err
	}
	gone := 0
	var failed []error
	for key, version := range listed {
		removed, err := purge.through(ctx, key, version)
		if err != nil {
			failed = append(failed, unavailable("remove the harness memory that waits under "+key, err))
			continue
		}
		if removed > 0 {
			gone++
		}
	}
	return gone, errors.Join(failed...)
}

// HarnessPendingBytes is what the bucket's stream stores, as its leader counts.
func (f *FleetStore) HarnessPendingBytes(ctx context.Context) (int64, error) {
	bucket, err := openPending(ctx, f.harnessPending)
	switch {
	case errors.Is(err, coord.ErrNoHarnessPendingRoom):
		return 0, nil
	case err != nil:
		return 0, err
	}
	info, err := leaderInfo(ctx, f.js, bucketStream(bucket))
	if err != nil {
		return 0, unavailable("measure the harness memory that waits", err)
	}
	return int64(info.State.Bytes), nil
}
