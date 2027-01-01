// How this package WATCHES a settled bucket: by a consumer of its leader's own ([jsapi.Leader.Follow]),
// never the client's KV watch. That takes its consumer for lost where nothing arrived in ten seconds, and
// no heartbeat passes a delivery still crossing: so across a link a run's value at its bound (three minutes
// raw) is cut there and asked for again every ten seconds, and never lands (ADR-0175 has the measurement).
// Entries are decoded as the client decodes them (nats.go jetstream/kv.go WatchFiltered), so a pass reads
// the same either way.
//
// A WATCHER HAS ONE CONSUMER AND ENDS WITH IT ([jsapi.ErrConsumerLost]). What that is worth is for whoever
// watches: a record family's watch goes on where its bucket still holds what it heard ([watching.again]),
// and a pass or a hint begins anew.

package kv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// headerWatcher is a bucket that watches its keys' headers alone, never their
// values: what the marker sweep walks ([watchWalk]).
type headerWatcher interface {
	watchHeaders(ctx context.Context, keys []string) (jetstream.KeyWatcher, error)
}

// Watch watches the keys under the filter keys with the bucket's own watcher
// ([settledBucket.watch]). It takes NO OPTION: none is read, and no caller
// on a settled handle passes one, so one passed is refused rather than
// dropped.
func (b settledBucket) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if len(opts) > 0 {
		return nil, fmt.Errorf("coord/kv: a watch of %s takes no option: its own watcher reads none", b.Bucket())
	}
	return b.watch(ctx, []string{keys}, fromLast)
}

// askTerm is how long one metadata write on the bucket's stream waits ([askTermer]).
func (b settledBucket) askTerm() time.Duration { return b.timing.AskTerm }

// updateWatcher is a bucket that watches its keys' writes from now on, none
// of what they hold already: what a lease watch reads ([Store.WatchLive]).
type updateWatcher interface {
	watchUpdates(ctx context.Context, keys string) (jetstream.KeyWatcher, error)
}

// laterWatcher is a bucket that watches the writes after one revision: what a watch
// hears past its first answer ([watchUnder]).
type laterWatcher interface {
	watchPast(ctx context.Context, keys string, revision uint64) (jetstream.KeyWatcher, error)
}

// watchPast is [settledBucket.watchUpdates] of the writes after revision, those made
// before the watch began among them. SAID AS A REVISION, never "from now": a member's
// now is what its own copy holds, which can be a write ahead of the leader's a listing
// is read from, and that write would be in neither.
func (b settledBucket) watchPast(ctx context.Context, keys string, revision uint64) (jetstream.KeyWatcher, error) {
	return b.watch(ctx, []string{keys}, fromPast(revision))
}

// watchUpdates is [settledBucket.Watch] of the writes after it begins, as the
// client's watch with UpdatesOnly: no first answer, so no nil entry ending one.
func (b settledBucket) watchUpdates(ctx context.Context, keys string) (jetstream.KeyWatcher, error) {
	return b.watch(ctx, []string{keys}, fromNow)
}

// WatchAll is [settledBucket.Watch] of every key.
func (b settledBucket) WatchAll(ctx context.Context, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return b.Watch(ctx, jetstream.AllKeys, opts...)
}

// errClientWatch is a call the client's handle serves through its own KV
// watch, refused on a settled bucket: that cuts a value still
// crossing a link, so a listing goes through [eachEntryUnder] and a watch
// through [settledBucket.Watch].
var errClientWatch = errors.New("served only through the client's watch, which " +
	"cuts a value still crossing a link")

// refuseClientWatch is method of the bucket refused ([errClientWatch]).
func (b settledBucket) refuseClientWatch(method string) error {
	return fmt.Errorf("coord/kv: %s of %s: %w; list through eachEntryUnder, watch through Watch",
		method, b.Bucket(), errClientWatch)
}

// WatchFiltered is [settledBucket.Watch] of the keys under any of the filters
// keys, in ONE consumer of the bucket's own: a pass over several classes of a
// bucket is one read, never one each.
// It takes no option, for Watch's reason.
func (b settledBucket) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if len(opts) > 0 {
		return nil, fmt.Errorf("coord/kv: a watch of %s takes no option: its own watcher reads none", b.Bucket())
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("coord/kv: a watch of %s names no filter, and none is read as every key", b.Bucket())
	}
	return b.watch(ctx, keys, fromLast)
}

// Keys is refused ([errClientWatch]).
func (b settledBucket) Keys(context.Context, ...jetstream.WatchOpt) ([]string, error) {
	return nil, b.refuseClientWatch("Keys")
}

// ListKeys is refused ([errClientWatch]).
func (b settledBucket) ListKeys(context.Context, ...jetstream.WatchOpt) (jetstream.KeyLister, error) {
	return nil, b.refuseClientWatch("ListKeys")
}

// ListKeysFiltered is refused ([errClientWatch]).
func (b settledBucket) ListKeysFiltered(context.Context, ...string) (jetstream.KeyLister, error) {
	return nil, b.refuseClientWatch("ListKeysFiltered")
}

// History is refused ([errClientWatch]).
func (b settledBucket) History(context.Context, string, ...jetstream.WatchOpt) ([]jetstream.KeyValueEntry, error) {
	return nil, b.refuseClientWatch("History")
}

// watchHeaders is [settledBucket.Watch] delivering each key's headers alone.
func (b settledBucket) watchHeaders(ctx context.Context, keys []string) (jetstream.KeyWatcher, error) {
	return b.watch(ctx, keys, headersFromLast)
}

// watchFrom is what a watch delivers, and whether it has a first answer to end.
type watchFrom struct {
	jsapi.Follow
	answer bool
}

var (
	// fromLast is each key's newest message, then every write.
	fromLast = watchFrom{Follow: jsapi.Follow{Policy: server.DeliverLastPerSubject}, answer: true}
	// headersFromLast is fromLast, each message's headers alone.
	headersFromLast = watchFrom{Follow: jsapi.Follow{Policy: server.DeliverLastPerSubject, HeadersOnly: true}, answer: true}
	// fromNow is every write after the watch begins.
	fromNow = watchFrom{Follow: jsapi.Follow{Policy: server.DeliverNew}}
)

// fromPast is every write after revision.
func fromPast(revision uint64) watchFrom { return watchFrom{Follow: jsapi.Follow{From: revision + 1}} }

// watch follows the keys under any of the filters keys. Begun from each key's
// newest message, its first answer ends with a nil entry, as the client's does.
//
// ctx IS THE WATCH'S LIFE. Its consumer is asked for by [jsprovision.MakeOwn],
// so one lost with a member that left costs a read's term, and one a loaded
// member is still making has a metadata write's.
func (b settledBucket) watch(ctx context.Context, keys []string, from watchFrom) (jetstream.KeyWatcher, error) {
	leader, err := jsapi.NewLeader(b.js, bucketStream(b))
	if err != nil {
		return nil, err
	}
	pre := bucketSubjects(b)
	for _, k := range keys {
		from.Filters = append(from.Filters, pre+k)
	}
	life, end := context.WithCancelCause(ctx)
	on, err := leader.Follow(life, b.timing, from.Follow)
	if err != nil {
		end(nil)
		return nil, err
	}
	w := &bucketWatcher{bucket: b.Bucket(), pre: pre, updates: make(chan jetstream.KeyValueEntry, watchBuffer),
		end: end, over: life.Done(), why: func() error { return context.Cause(life) },
		reads: on.Under, pending: on.Pending, answered: !from.answer}
	go w.run(life, on)
	return w, nil
}

// watchBuffer is the client's own handoff (nats.go jetstream/kv.go
// WatchFiltered): a watcher's reader that falls behind blocks its consumer.
const watchBuffer = 256

// bucketWatcher is a settled bucket's watcher ([settledBucket.watch]).
type bucketWatcher struct {
	bucket, pre string
	updates     chan jetstream.KeyValueEntry
	end         context.CancelCauseFunc // ends the watcher's life
	over        <-chan struct{}         // closed once that ended
	why         func() error            // what ended it
	reads       jsapi.Reign             // the lead whose copy it reads

	// [bucketWatcher.run]'s alone: whether the first answer has ended, how many entries it has, and
	// how many of them have come.
	answered         bool
	pending, arrived uint64
}

// Updates is the watcher's entries; a nil one ends the first answer.
func (w *bucketWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// Stop ends the watcher, closing its updates, and waits for nothing ([jsapi.Following.Stop]).
func (w *bucketWatcher) Stop() error {
	w.end(nil)
	return nil
}

// lost reports whether the watcher ended with its consumer, and not by its caller or with
// the connection.
func (w *bucketWatcher) lost() bool { return errors.Is(w.why(), jsapi.ErrConsumerLost) }

// under is the lead whose copy the watcher reads, which goes on once that is over until its consumer is given up.
func (w *bucketWatcher) under() jsapi.Reign { return w.reads }

// run hands on what the watcher's consumer delivers for as long as both live.
func (w *bucketWatcher) run(life context.Context, on *jsapi.Following) {
	defer close(w.updates)
	if !w.answered && w.pending == 0 {
		w.answered = true
		w.hand(nil)
	}
	err := on.Each(life, w.deliver)
	on.Stop()
	w.end(err)
}

// deliver hands one delivery on as the client's watcher would: its key off the
// subject, its revision, its instant and how many follow.
func (w *bucketWatcher) deliver(d jsapi.Delivery) {
	key, ok := strings.CutPrefix(d.Subject, w.pre)
	if !ok || key == "" {
		return
	}
	w.hand(watchedEntry{leaderEntry: entryOf(w.bucket, key, d), delta: d.Pending})
	if !w.answered {
		w.arrived++
		if w.arrived >= w.pending || d.Pending == 0 {
			w.answered = true
			w.hand(nil)
		}
	}
}

// hand waits for the watcher's reader to have room for e, or for the watch to
// end: a reader that gave up partway reads no more, and a delivery still waiting
// for it would keep the watcher's goroutine and its whole buffer for good.
func (w *bucketWatcher) hand(e jetstream.KeyValueEntry) {
	select {
	case w.updates <- e:
	case <-w.over:
	}
}

// watchedEntry is a key's message as a watch delivered it: how many newer
// messages follow it is its Delta.
type watchedEntry struct {
	leaderEntry
	delta uint64
}

func (e watchedEntry) Delta() uint64 { return e.delta }
