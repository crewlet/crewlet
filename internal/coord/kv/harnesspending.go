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

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the harness memory that waits -------------------------------------- //

// harnessPendingHeader is the header a capture's head rides in.
const harnessPendingHeader = "Crewlet-Harness-Pending"

// headStated is a capture's head beside its body ([stated]), counted by its
// class as [coord.EncodeHarnessPending] counts it. The header's name is within
// what [kvHeaderBytes] keeps for a standing, which no capture states.
type headStated string

func (h headStated) header() nats.Header { return nats.Header{harnessPendingHeader: {string(h)}} }

func (h headStated) counted() int { return len(h) }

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
	err := listHeadersUnder(ctx, f.js, f.harnessPending, keys, what, func(kve jetstream.KeyValueEntry) error {
		head, err := harnessPendingHeadOf(kve)
		if err != nil {
			// THE PASS GOES ON: whether one record that does not read ends the
			// answer is its reader's to say ([coord.HarnessPendingListing.Whole]).
			out.Unread = append(out.Unread, harnessPendingUnread(kve, err))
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
	entry, err := f.get(ctx, f.harnessPending, coord.HarnessPendingKey(id))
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
	_, err = createKey(ctx, f.js, f.harnessPending, coord.HarnessPendingKey(p.ID), p.Body, headStated(head))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, jetstream.ErrKeyExists):
		return false, nil
	}
	return false, unavailable("file harness memory to wait", err)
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
	h, ok := f.harnessPending.(headedWriter)
	if !ok {
		return coord.HarnessPendingHead{}, false, fmt.Errorf("coord/kv: %s is not a bucket settled where it was "+
			"opened, so nothing states a capture's head beside it", f.harnessPending.Bucket())
	}
	revision, err := h.update(ctx, coord.HarnessPendingKey(p.ID), p.Body, p.Version, headStated(head))
	switch {
	case err == nil:
	case lostUpdateRace(err):
		return coord.HarnessPendingHead{}, false, nil
	default:
		return coord.HarnessPendingHead{}, false, unavailable("change harness memory that waits", err)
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
	purge, err := newLeaderPurge(f.js, f.harnessPending)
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
	purge, err := newLeaderPurge(f.js, f.harnessPending)
	if err != nil {
		return 0, err
	}
	listed := map[string]uint64{}
	err = listHeadersUnder(ctx, f.js, f.harnessPending, coord.DocumentFilter(of...),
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
	info, err := leaderInfo(ctx, f.js, bucketStream(f.harnessPending))
	if err != nil {
		return 0, unavailable("measure the harness memory that waits", err)
	}
	return int64(info.State.Bytes), nil
}
