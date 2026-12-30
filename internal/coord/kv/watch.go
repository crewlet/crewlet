package kv

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go/jetstream"
)

// How a record family is WATCHED: every node keeps a copy of the family that a
// watch builds and keeps current (the seat pauses, the chat read state). ONE
// implementation for every family, because a watch's correctness is how the
// first answer is certified and a late change told from a new one, not the
// family's: a second copy is the one whose revision filter drifts.

// watching is a watch over the keys matching one filter: its first answer, certified as a
// listing's is, and the watcher of the writes past it.
type watching struct {
	answer // the first answer, whose markers say which of the keys it knows
	w      jetstream.KeyWatcher
	// held is each key's newest revision, answered or delivered.
	held map[string]uint64
}

// watchUnder opens a watch. The caller owns the watcher and stops it; on a failure
// there is none.
//
// THE LISTING, THEN THE WATCHER FROM THE REVISION THE LISTING ANSWERS FOR, so no write
// falls between the two, whichever member's copy serves the watcher. What that delivers
// again is told apart by its revision ([watching.news]).
func watchUnder(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	keys, what string) (*watching, error) {

	read, err := newLeaderReader(js, kv)
	if err != nil {
		return nil, fmt.Errorf("coord/kv: read %s: %w", what, err)
	}
	later, ok := kv.(laterWatcher)
	if !ok {
		return nil, fmt.Errorf("coord/kv: watch %s: %s is not a bucket settled where it was opened, "+
			"so nothing watches what follows its listing", what, kv.Bucket())
	}
	first, err := answerUnder(ctx, js, read, kv, []string{keys}, what, false)
	if err != nil {
		return nil, err
	}
	w, err := later.watchPast(ctx, keys, first.upTo)
	if err != nil {
		return nil, unavailable("watch "+what, err)
	}
	held := make(map[string]uint64, len(first.latest))
	for key, kve := range first.latest {
		held[key] = kve.Revision()
	}
	return &watching{answer: first, w: w, held: held}, nil
}

// news reports whether kve, which the watcher delivered, says anything the watch did not
// know, and counts it as known.
//
// NOT NEWS is a revision its key had already, or one from before the listing: the
// watcher's consumer, made again after a leader moved, starts over, and a copy that is
// behind holds keys that were gone by then. Sent on, either would undo what is newer
// until the copy caught up. A nil entry is none either.
func (w *watching) news(kve jetstream.KeyValueEntry) bool {
	if kve == nil || kve.Revision() <= max(w.upTo, w.held[kve.Key()]) {
		return false
	}
	w.held[kve.Key()] = kve.Revision()
	return true
}

// recordWatch is what one family hands [watchRecords].
type recordWatch[U any] struct {
	// what names the family in a failure: "the seat pauses".
	what string

	// ours reports whether a key is one this family writes. Any other key
	// the filter matched (a shape this build does not write) is skipped,
	// not fatal.
	ours func(key string) bool

	// update is an entry's update: the key's record for a put, its removal
	// for a delete or purge; an error is a record this build cannot read.
	update func(kve jetstream.KeyValueEntry) (U, error)

	// undecodable reports an unreadable record that arrived as a CHANGE,
	// before the watch ends on it; one in the first answer fails the call.
	undecodable func(ctx context.Context, kve jetstream.KeyValueEntry, err error)

	// current is the marker that ends the first answer.
	current U
}

// watchRecords streams every record of a family that exists, the family's
// marker, then every change. Everything before the marker is the answer a node
// REPLACES its copy with (a record missing from it is gone to that node), so it
// is [watchUnder]'s certified listing, not the client's marker: that ends on a
// count guess, or never once a consumer's pending messages are removed, leaving
// nodes waiting. The call returns once that answer is in hand; failing to
// certify it, or an unreadable record in it, is the call's error, not a closed
// channel. Later changes come off a consumer any member's copy may serve: LATE but in
// order per key, and none undoes a newer one ([watching.news]). Each family's doc says
// why it can carry that lag.
func watchRecords[U any](ctx context.Context, f *FleetStore, kv jetstream.KeyValue,
	filter string, family recordWatch[U]) (<-chan U, error) {

	on, err := watchUnder(ctx, f.js, kv, filter, family.what)
	if err != nil {
		return nil, err
	}
	answer := make([]U, 0, len(on.latest)+1)
	for _, key := range slices.Sorted(maps.Keys(on.latest)) {
		kve := on.latest[key]
		if !family.ours(key) || kve.Operation() != jetstream.KeyValuePut {
			continue
		}
		u, err := family.update(kve)
		if err != nil {
			// RAISED, as the listing raises it: a record dropped from the
			// answer is one every node acts as if it were not there.
			_ = on.w.Stop()
			return nil, err
		}
		answer = append(answer, u)
	}
	answer = append(answer, family.current)

	out := make(chan U)
	go func() {
		defer close(out)
		defer func() { _ = on.w.Stop() }()
		send := func(u U) bool {
			select {
			case out <- u:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for _, u := range answer {
			if !send(u) {
				return
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case kve, ok := <-on.w.Updates():
				if !ok {
					// The client ended the watch. Closing means "stopped
					// hearing": the consumer watches again, never reads it
					// as a removal.
					return
				}
				if !on.news(kve) || !family.ours(kve.Key()) {
					continue
				}
				u, err := family.update(kve)
				if err != nil {
					// An unreadable record ends the watch: skipped, it would
					// be a change every node missed. Watched again, the
					// answer raises the same failure.
					family.undecodable(ctx, kve, err)
					return
				}
				if !send(u) {
					return
				}
			}
		}
	}()
	return out, nil
}

// removed reports an entry that is a key's removal rather than a record.
func removed(kve jetstream.KeyValueEntry) bool {
	op := kve.Operation()
	return op == jetstream.KeyValueDelete || op == jetstream.KeyValuePurge
}
