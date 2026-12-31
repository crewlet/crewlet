package kv

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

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
	// held is each key's newest message, answered or delivered, and seen the revision up to
	// which that is all there was.
	held map[string]heard
	seen uint64

	past func(ctx context.Context, revision uint64) (jetstream.KeyWatcher, error) // of the writes past revision
	list func(ctx context.Context, headers bool) (answer, error)
	what string
}

// heard is what a watch keeps of a key's newest message, by which it knows that one again.
type heard struct {
	revision uint64
	created  time.Time
	removed  bool
}

func heardOf(kve jetstream.KeyValueEntry) heard {
	return heard{revision: kve.Revision(), created: kve.Created(), removed: removed(kve)}
}

// errWentBack is a bucket that is no more the one that a watch of it knew.
var errWentBack = errors.New("coord/kv: the bucket does not hold what was known of it")

// errUntold is a record that a watch knew and the bucket has no word of. Who removed it may have been swept since,
// or the store went back: nobody can tell which.
var errUntold = errors.New("coord/kv: a record is gone with nothing that says so: removed so long ago that its " +
	"marker was swept, or lost where the broker came back from an older copy of its store")

// watchUnder opens a watch. The caller owns the watcher and stops it; on a failure
// there is none.
//
// THE WATCHER, THEN THE LISTING, from where the leader's stream ended before either: so no write
// falls between the two, whichever member leads by then, and a broker that came back from an older
// copy after the listing has taken the watcher with it ([watching.again]). What the two both have is
// told once ([watching.news]).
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
	on := &watching{what: what, held: map[string]heard{},
		past: func(ctx context.Context, revision uint64) (jetstream.KeyWatcher, error) {
			return later.watchPast(ctx, keys, revision)
		},
		list: func(ctx context.Context, headers bool) (answer, error) {
			return answerUnder(ctx, js, read, kv, []string{keys}, what, headers)
		}}
	stream, err := read.leader.Info(ctx)
	if err != nil {
		return nil, unavailable("watch "+what, err)
	}
	if on.w, err = on.past(ctx, stream.State.LastSeq); err != nil {
		return nil, unavailable("watch "+what, err)
	}
	if on.answer, err = on.list(ctx, false); err == nil && on.upTo < stream.State.LastSeq {
		err = unavailable("watch "+what, errWentBack)
	}
	if err != nil {
		_ = on.w.Stop()
		return nil, err
	}
	on.seen = on.upTo
	for key, kve := range on.latest {
		on.held[key] = heardOf(kve)
	}
	return on, nil
}

// news reports whether kve, which the watcher delivered, says anything the watch did not
// know, and counts it as known.
//
// NOT NEWS is a write that the listing has as well, or something older than what it has of the
// key, which it may have read later. Sent on, either would undo what is newer until the watcher
// got there. A nil entry is none either.
func (w *watching) news(kve jetstream.KeyValueEntry) bool {
	if kve == nil {
		return false
	}
	is := kve.Revision() > w.known(kve.Key())
	if w.seen = max(w.seen, kve.Revision()); is {
		w.held[kve.Key()] = heardOf(kve)
	}
	return is
}

// known is the revision up to which nothing of key is news.
func (w *watching) known(key string) uint64 { return max(w.seen, w.held[key].revision) }

// next waits for the next entry that is news, and is false once the watch is over: by its caller, with
// the connection, or because the bucket is no more the one it heard. That is "stopped hearing", so the
// caller watches again and never reads it as a removal.
func (w *watching) next(ctx context.Context) (jetstream.KeyValueEntry, bool) {
	for {
		select {
		case <-ctx.Done():
			return nil, false
		case kve, ok := <-w.w.Updates():
			switch {
			case !ok && !w.again(ctx):
				return nil, false
			case ok && w.news(kve):
				return kve, true
			}
		}
	}
}

// again goes on after the watcher lost its consumer, and reports whether it does. A BROKER THAT
// RESTARTS LOSES THEM ALL, and mostly nothing else: so a new watcher begins where the last one ended,
// and the keys' headers show whether the bucket still holds what was heard ([watching.holds]).
//
// ONE THAT CAME BACK FROM AN OLDER COPY of its store does not, and there the watch is over, to be begun
// anew with a whole answer: what was heard may be gone, and what was written since can lie below it.
func (w *watching) again(ctx context.Context) bool {
	if over, ok := w.w.(interface{ lost() bool }); !ok || !over.lost() {
		return false
	}
	on, err := w.past(ctx, w.seen)
	if err != nil {
		log.InfoContext(ctx, "coord_kv_watch_not_resumed", "watch", w.what, "error", err)
		return false
	}
	now, err := w.list(ctx, true)
	if err == nil {
		err = w.holds(now)
	}
	switch {
	case err == nil:
		w.w = on
		return true
	case errors.Is(err, errWentBack):
		log.WarnContext(ctx, "coord_kv_went_back", "watch", w.what, "heard_up_to", w.seen, "ends_at", now.upTo,
			"detail", "the broker came back with other records than this node had heard of, as after its store was "+
				"put back from an older copy; the watch begins anew, so what this node knows is what the store holds now")
	default:
		log.InfoContext(ctx, "coord_kv_watch_not_resumed", "watch", w.what, "error", err)
	}
	_ = on.Stop()
	return false
}

// holds is nil where the bucket that now is the answer of is still the one the watch heard: each key is at the
// very message heard, or at one that is news. A removal's own message may be gone, swept since. Else it is
// [errWentBack], or [errUntold] where more was written since and only a record is missing.
func (w *watching) holds(now answer) error {
	if now.upTo < w.seen {
		return errWentBack
	}
	for key, kve := range now.latest {
		if was := w.held[key]; kve.Revision() <= w.known(key) &&
			(was.revision != kve.Revision() || !was.created.Equal(kve.Created())) {
			return errWentBack
		}
	}
	for key, was := range w.held {
		if _, there := now.latest[key]; !there && !was.removed {
			if now.upTo == w.seen {
				return errWentBack // Its removal would have been written past that.
			}
			return errUntold
		}
	}
	return nil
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
// channel. Later changes come off the stream leader's own copy: in order, none
// undoing a newer one ([watching.news]), and LATE while a member that leads no
// more is still read (internal/jsapi's Follow). Each family's doc says why it can
// carry that lag.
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
			kve, ok := on.next(ctx)
			if !ok {
				return
			}
			if !family.ours(kve.Key()) {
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
	}()
	return out, nil
}

// removed reports an entry that is a key's removal rather than a record.
func removed(kve jetstream.KeyValueEntry) bool {
	op := kve.Operation()
	return op == jetstream.KeyValueDelete || op == jetstream.KeyValuePurge
}
