// How this package WATCHES a settled bucket: an ordered push consumer of its
// own, never the client's KV watch. The client fixes that consumer's heartbeat
// at five seconds and resets it when nothing arrived in two: no heartbeat
// passes a delivery still crossing, so across a link a run's value at its
// bound (three minutes raw) is cut and asked for again every ten seconds and
// never lands. Here the heartbeat is the quiet of the pass or watch reading
// it ([settledBucket.quiet]): a value lands whole before the consumer is
// presumed lost, at the cost of noticing a lost one after twice that. Entries
// are decoded as the client decodes them (nats.go jetstream/kv.go
// WatchFiltered), so a pass reads the same either way. ADR-0175 has the
// measurement.

package kv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// headerWatcher is a bucket that watches its keys' headers alone, never their
// values, beating at the quiet of the pass that reads them: what the marker
// sweep walks ([watchWalk]).
type headerWatcher interface {
	watchHeaders(ctx context.Context, keys []string, beat time.Duration) (jetstream.KeyWatcher, error)
}

// Watch watches the keys under the filter keys with the bucket's own watcher
// ([settledBucket.watch]). It takes NO OPTION: none is read, and no caller
// on a settled handle passes one, so one passed is refused rather than
// dropped.
func (b settledBucket) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if len(opts) > 0 {
		return nil, fmt.Errorf("coord/kv: a watch of %s takes no option: its own watcher reads none", b.Bucket())
	}
	return b.watch(ctx, []string{keys}, fromLast, b.quiet(keys))
}

// askTerm is how long one metadata write on the bucket's stream waits ([askTermer]).
func (b settledBucket) askTerm() time.Duration { return b.timing.AskTerm }

// updateWatcher is a bucket that watches its keys' writes from now on, none
// of what they hold already: what a lease watch reads ([Store.WatchLive]).
type updateWatcher interface {
	watchUpdates(ctx context.Context, keys string) (jetstream.KeyWatcher, error)
}

// laterWatcher is a bucket that watches the writes after one revision: what a watch
// reads past its first answer ([watchUnder]).
type laterWatcher interface {
	watchPast(ctx context.Context, keys string, revision uint64) (jetstream.KeyWatcher, error)
}

// watchPast is [settledBucket.watchUpdates] of the writes after revision, those made
// before the watch began among them. SAID AS A REVISION, never "from now": a member's
// now is what its own copy holds, which can be a write ahead of the leader's a listing
// was read from, and that write would be in neither.
func (b settledBucket) watchPast(ctx context.Context, keys string, revision uint64) (jetstream.KeyWatcher, error) {
	return b.watch(ctx, []string{keys}, fromPast(revision), b.quiet(keys))
}

// watchUpdates is [settledBucket.Watch] of the writes after it begins, as the
// client's watch with UpdatesOnly: no first answer, so no nil entry ending one.
func (b settledBucket) watchUpdates(ctx context.Context, keys string) (jetstream.KeyWatcher, error) {
	return b.watch(ctx, []string{keys}, fromNow, b.quiet(keys))
}

// WatchAll is [settledBucket.Watch] of every key.
func (b settledBucket) WatchAll(ctx context.Context, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return b.Watch(ctx, jetstream.AllKeys, opts...)
}

// errClientWatch is a call the client's handle serves through its own KV
// watch, refused on a settled bucket: its heartbeat cuts a value still
// crossing a link, so a listing goes through [eachEntryUnder] and a watch
// through [settledBucket.Watch].
var errClientWatch = errors.New("served only through the client's watch, whose " +
	"five-second heartbeat cuts a value still crossing a link")

// refuseClientWatch is method of the bucket refused ([errClientWatch]).
func (b settledBucket) refuseClientWatch(method string) error {
	return fmt.Errorf("coord/kv: %s of %s: %w; list through eachEntryUnder, watch through Watch",
		method, b.Bucket(), errClientWatch)
}

// WatchFiltered is [settledBucket.Watch] of the keys under any of the filters
// keys, in ONE consumer of the bucket's own, beating at the widest filter's
// quiet: a pass over several classes of a bucket is one read, never one each.
// It takes no option, for Watch's reason.
func (b settledBucket) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if len(opts) > 0 {
		return nil, fmt.Errorf("coord/kv: a watch of %s takes no option: its own watcher reads none", b.Bucket())
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("coord/kv: a watch of %s names no filter, and none is read as every key", b.Bucket())
	}
	return b.watch(ctx, keys, fromLast, b.quietUnder(keys))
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

// watchHeaders is [settledBucket.Watch] delivering each key's headers alone,
// beating at beat: the quiet of the pass reading it, since a header waits
// behind whatever else its connection carries.
func (b settledBucket) watchHeaders(ctx context.Context, keys []string, beat time.Duration) (jetstream.KeyWatcher, error) {
	return b.watch(ctx, keys, headersFromLast, beat)
}

// watchFrom is what a watch delivers, and whether it has a first answer to end.
type watchFrom struct {
	opts   []nats.SubOpt
	answer bool
}

var (
	// fromLast is each key's newest message, then every write.
	fromLast = watchFrom{opts: []nats.SubOpt{nats.DeliverLastPerSubject()}, answer: true}
	// headersFromLast is fromLast, each message's headers alone.
	headersFromLast = watchFrom{opts: []nats.SubOpt{nats.DeliverLastPerSubject(), nats.HeadersOnly()}, answer: true}
	// fromNow is every write after the watch begins.
	fromNow = watchFrom{opts: []nats.SubOpt{nats.DeliverNew()}}
)

// fromPast is every write after revision.
func fromPast(revision uint64) watchFrom {
	return watchFrom{opts: []nats.SubOpt{nats.StartSequence(revision + 1)}}
}

// watch subscribes an ordered push consumer to the keys under any of the
// filters keys, as the client's KV watch does (its WatchFiltered for several),
// with a heartbeat of beat. Begun from each key's
// newest message, the consumer's first answer ends with a nil entry, as the
// client's does.
//
// ctx IS THE WATCH'S LIFE: the client unsubscribes once it ends (nats.go js.go
// subscribe). Its consumer is asked for by [jsprovision.MakeOwn], so one lost
// with a member that left costs a read's term, and one a loaded member is still
// making has a metadata write's. It says whose it is ([jsapi.API.OwnConsumer]);
// one the client makes in place of a lost one does not, and goes as the client
// removes it or the broker reaps it.
func (b settledBucket) watch(ctx context.Context, keys []string, from watchFrom,
	beat time.Duration) (jetstream.KeyWatcher, error) {

	api, err := jsapi.Of(b.js)
	if err != nil {
		return nil, err
	}
	push, err := api.Push(b.js.Conn(), b.askTerm())
	if err != nil {
		return nil, err
	}
	w, err := jsprovision.MakeOwn(ctx, b.timing, func(ask context.Context, id string) (*bucketWatcher, error) {
		return b.subscribe(ctx, ask, push, api.OwnConsumer("bucket", id), keys, from, beat)
	}, func(id string, w *bucketWatcher) {
		if w != nil {
			_ = w.Stop()
			return
		}
		api.DiscardNamed(b.js.Conn(), bucketStream(b), api.OwnConsumer("bucket", id))
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// subscribe is one ask of [settledBucket.watch]: a watcher of the consumer it
// makes as name, living as long as ctx, and given up with ask where nobody had
// answered for its consumer by then. The watcher's LIFE is a context of its
// own, the one way it ends: the client removes the consumer once it is over,
// and a subscription the client closed ends it.
func (b settledBucket) subscribe(ctx, ask context.Context, push nats.JetStreamContext, name string,
	keys []string, from watchFrom, beat time.Duration) (*bucketWatcher, error) {

	life, end := context.WithCancel(ctx)
	answered := context.AfterFunc(ask, end)
	opts := []nats.SubOpt{nats.BindStream(bucketStream(b)), nats.OrderedConsumer(),
		nats.ConsumerName(name), nats.Context(life), nats.IdleHeartbeat(beat)}
	opts = append(opts, from.opts...)
	w := &bucketWatcher{bucket: b.Bucket(), pre: bucketSubjects(b),
		updates: make(chan jetstream.KeyValueEntry, watchBuffer), end: end, over: life.Done()}
	context.AfterFunc(life, w.finish)
	// One filter is the subscription's subject; several are the consumer's
	// filters, which the client takes only bound to the stream with none.
	subject := w.pre + keys[0]
	if len(keys) > 1 {
		filters := make([]string, len(keys))
		for i, k := range keys {
			filters[i] = w.pre + k
		}
		subject, opts = "", append(opts, nats.ConsumerFilterSubjects(filters...))
	}
	// Held until the first answer's size is known, so no delivery is
	// counted against it before it is.
	w.mu.Lock()
	defer w.mu.Unlock()
	//metaterm:bound asked by watch, through jsprovision.MakeOwn, within the bucket's ask term
	sub, err := push.Subscribe(subject, w.deliver, opts...)
	if errors.Is(err, nats.ErrJetStreamNotEnabled) {
		// WHAT THIS CLIENT MAKES OF A REQUEST NOBODY WAS THERE TO HEAR (nats.go
		// jsm.go upsertConsumer), which is asked again as silence is.
		err = fmt.Errorf("%w: %w", nats.ErrNoResponders, err)
	}
	if err != nil {
		end()
		return nil, err
	}
	sub.SetClosedHandler(func(string) { end() })
	if !from.answer {
		w.initDone = true
	} else if pending, known := sub.InitialConsumerPending(); known == nil {
		if pending == 0 {
			w.initDone = true
			w.updates <- nil
		} else {
			w.initPending = pending
		}
	}
	w.sub = sub
	if !answered() {
		return nil, ask.Err()
	}
	return w, nil
}

// watchBuffer is the client's own handoff (nats.go jetstream/kv.go
// WatchFiltered): a watcher's reader that falls behind blocks its consumer.
const watchBuffer = 256

// bucketWatcher is a settled bucket's watcher ([settledBucket.watch]).
type bucketWatcher struct {
	bucket, pre string
	updates     chan jetstream.KeyValueEntry
	sub         *nats.Subscription
	end         context.CancelFunc // ends the watcher's life
	over        <-chan struct{}    // closed once that ended

	mu          sync.Mutex
	finished    bool // updates is closed
	initDone    bool
	initPending uint64
	received    uint64
}

// Updates is the watcher's entries; a nil one ends the first answer.
func (w *bucketWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// Stop ends the watcher, closing its updates, and WAITS FOR NOTHING: the client
// removes the consumer on a goroutine of its own, and the broker one nobody has
// listened to for five seconds. Waited for, a removal lost with a broker member
// that left held a listing that had its answer for fifteen seconds more.
func (w *bucketWatcher) Stop() error {
	w.end()
	return nil
}

// finish closes the watcher's updates, its life over.
func (w *bucketWatcher) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finished = true
	close(w.updates)
}

// deliver hands one delivery on as the client's watcher would: its key off
// the subject, its revision, instant and how many follow off its metadata.
func (w *bucketWatcher) deliver(m *nats.Msg) {
	meta, err := m.Metadata()
	if err != nil {
		return
	}
	key, ok := strings.CutPrefix(m.Subject, w.pre)
	if !ok || key == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.finished {
		return
	}
	w.hand(watchedEntry{leaderEntry: leaderEntry{bucket: w.bucket, key: key, value: m.Data,
		revision: meta.Sequence.Stream, created: meta.Timestamp, op: operationOfHeader(m.Header),
		header: m.Header}, delta: meta.NumPending})
	if !w.initDone {
		w.received++
		if w.received >= w.initPending || meta.NumPending == 0 {
			w.initDone = true
			w.hand(nil)
		}
	}
}

// hand waits for the watcher's reader to have room for e, or for the watch to
// end: a reader that gave up partway reads no more, and a delivery still waiting
// for it would keep the client's goroutine and the whole buffer for good.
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
