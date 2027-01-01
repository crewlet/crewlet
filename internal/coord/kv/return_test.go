package kv

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// returningBroker is an external server that two nodes run through the returns of, each on a
// connection of its own.
type returningBroker struct {
	t            *testing.T
	srv          *externaltest.Server
	conns        [2]*nats.Conn
	mine, theirs jetstream.JetStream
	copied       string
	away         atomic.Bool // whether the first client gets no connection
}

// Dial is the first client's way to the server.
func (b *returningBroker) Dial(network, address string) (net.Conn, error) {
	if b.away.Load() {
		return nil, errors.New("the case keeps this client away")
	}
	return net.Dial(network, address)
}

func newReturningBroker(t *testing.T) *returningBroker {
	t.Helper()
	// It keeps its name, as an operator's does: by another a gate knows at once that its view is over.
	named := func(o *server.Options) { o.ServerName = "the-operators" }
	b := &returningBroker{t: t, srv: externaltest.Start(t, int32(queue.MaxPayloadBytes), named),
		copied: filepath.Join(t.TempDir(), "copy")}
	var clients [2]jetstream.JetStream
	for i := range b.conns {
		opts := []nats.Option{nats.Token(externaltest.Token), nats.MaxReconnects(-1), nats.ReconnectWait(20 * time.Millisecond)}
		if i == 0 {
			opts = append(opts, nats.SetCustomDialer(b))
		}
		nc, err := nats.Connect(b.srv.URL(), opts...)
		if err != nil {
			t.Fatalf("dial the external server: %v", err)
		}
		t.Cleanup(nc.Close)
		b.conns[i] = nc
		if clients[i], err = jsapi.Account().Client(nc); err != nil {
			t.Fatal(err)
		}
	}
	b.mine, b.theirs = clients[0], clients[1]
	return b
}

// restarted is the server gone and back, with change run on its store meanwhile.
func (b *returningBroker) restarted(change func(store string) error) {
	b.t.Helper()
	b.srv.RestartAfter(int32(queue.MaxPayloadBytes), func(store string) {
		if err := change(store); err != nil {
			b.t.Fatalf("change the store of the server that is down: %v", err)
		}
	}, b.conns[1])
}

// copyStore takes the copy, and putBack has the server come back with it: for the first client once the others
// have done what they do first.
func (b *returningBroker) copyStore() {
	b.t.Helper()
	b.restarted(func(store string) error { return copyTree(b.copied, store) })
}

func (b *returningBroker) putBack(first func()) {
	b.t.Helper()
	b.away.Store(true)
	defer b.away.Store(false)
	b.restarted(func(store string) error { return errors.Join(os.RemoveAll(store), copyTree(store, b.copied)) })
	first()
}

// copyTree copies the store at src but for what the server was still writing under another name.
func copyTree(dst, src string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		case strings.HasSuffix(path, ".tmp"):
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), raw, 0o600)
	})
}

// follower watches through open for as long as the case runs and begins anew wherever a watch ends,
// as every caller of one does.
type follower[U any] struct {
	began  chan struct{}
	opened atomic.Int64
	heard  chan U
}

func follow[U any](t *testing.T, open func(context.Context) (<-chan U, error)) *follower[U] {
	t.Helper()
	f := &follower[U]{began: make(chan struct{}), heard: make(chan U, 4096)}
	ctx, stop := context.WithCancel(t.Context())
	var done sync.WaitGroup
	var first sync.Once
	done.Go(func() {
		for ctx.Err() == nil {
			updates, err := open(ctx)
			if err != nil {
				continue
			}
			f.opened.Add(1)
			for u := range updates {
				first.Do(func() { close(f.began) })
				f.heard <- u
			}
		}
	})
	t.Cleanup(func() { stop(); done.Wait() })
	select {
	case <-f.began:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("a watch gave no first answer")
	}
	return f
}

// hears waits for an update that is what the case wrote.
func (f *follower[U]) hears(t *testing.T, what string, is func(U) bool) {
	t.Helper()
	stalled := time.After(time.Minute) //fixedwait:liveness
	for {
		select {
		case u := <-f.heard:
			if is(u) {
				return
			}
		case <-stalled:
			t.Fatalf("nobody who watches heard of %s, opened %d times", what, f.opened.Load())
		}
	}
}

// watchedByMine is what one node watches of a fleet's stores, and what the other writes there.
type watchedByMine struct {
	mine, theirs *FleetStore
	pauses       *follower[coord.SeatPauseUpdate]
	reads        *follower[coord.ChatReadUpdate]
	meets        *follower[coord.MeetUpdate]
	runs         *follower[coord.SandboxRunUpdate]
	settings     *follower[coord.FleetSettingsUpdate] // of the families that go through [watchEntries]
	paused       pausesBook
}

const watchedRun = "turn-watched"

func watchedStores(t *testing.T, b *returningBroker) *watchedByMine {
	t.Helper()
	prefix := fmt.Sprintf("f%d", bucketSeq.Add(1))
	w := &watchedByMine{mine: openFleetOf(t, b.mine, prefix, func(*FleetConfig) {}),
		theirs: openFleetOf(t, b.theirs, prefix, func(*FleetConfig) {})}
	createRaceMeet(t, w.theirs)
	if _, err := w.theirs.CreateSandboxRun(t.Context(), watchedRun, []byte(`{"n":0}`), nil); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *watchedByMine) watch(t *testing.T) {
	t.Helper()
	w.pauses = follow(t, w.paused.of(w.mine.WatchSeatPauses))
	w.reads = follow(t, w.mine.WatchChatReads)
	w.meets = follow(t, func(ctx context.Context) (<-chan coord.MeetUpdate, error) {
		return w.mine.WatchMeet(ctx, raceMeet)
	})
	w.runs = follow(t, func(ctx context.Context) (<-chan coord.SandboxRunUpdate, error) {
		return w.mine.WatchSandboxRun(ctx, watchedRun)
	})
	w.settings = follow(t, w.mine.WatchFleetSettings)
}

// takes has a write taken, as a node writes again what its store could not answer, on a busy machine or while
// the server comes back.
func takes(t *testing.T, what string, write func() error) {
	t.Helper()
	stalled := time.After(time.Minute) //fixedwait:liveness
	for {
		err := write()
		if err == nil {
			return
		}
		if !errors.Is(err, coord.ErrUnavailable) {
			t.Fatalf("%s: %v", what, err)
		}
		select {
		case <-stalled:
			t.Fatalf("%s: %v", what, err)
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// written is one change of each kind by the other node, which n tells from every other.
func (w *watchedByMine) written(t *testing.T, n int) {
	t.Helper()
	seat := uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "seat-%d", n))
	takes(t, "pause a seat", func() error {
		_, _, err := w.theirs.CreateSeatPause(t.Context(), coord.SeatPause{Seat: seat, By: "omar-ali",
			ByKind: iam.ActorHuman, Reason: fmt.Sprint(n), At: time.Now().UTC()})
		return err
	})
	takes(t, "read a room", func() error {
		_, err := w.theirs.AdvanceChatRead(t.Context(), "founder", coord.ChatReadDelta{
			Cursors: map[string]int64{coordtest.ChatID("room"): int64(n)}, At: time.Now().UTC()})
		return err
	})
	takes(t, "write the meet", func() error {
		_, _, err := w.theirs.UpdateMeet(t.Context(), raceMeet, func(m coord.Meet) (coord.Meet, error) {
			m.Seq = n
			return m, nil
		})
		return err
	})
	takes(t, "write the run", func() error {
		_, _, err := w.theirs.MutateSandboxRun(t.Context(), watchedRun, func(coord.Record) (coord.SandboxRunChange, error) {
			return coord.SandboxRunChange{Put: fmt.Appendf(nil, `{"n":%d}`, n)}, nil
		})
		return err
	})
	takes(t, "write the settings", func() error {
		s, _, err := w.theirs.FleetSettings(t.Context())
		if err != nil {
			return err
		}
		s.Settings, s.By, s.ByKind, s.At = fmt.Appendf(nil, `{"n":%d}`, n), "omar-ali", iam.ActorHuman, time.Now().UTC()
		_, taken, err := w.theirs.SetFleetSettings(t.Context(), s)
		if err == nil && !taken {
			t.Errorf("the settings were written by somebody else")
		}
		return err
	})
}

// heard waits until each watch has heard of the change that n tells from every other.
func (w *watchedByMine) heard(t *testing.T, n int) {
	t.Helper()
	w.pauses.hears(t, "the seat that was paused", func(u coord.SeatPauseUpdate) bool {
		return u.Pause != nil && u.Pause.Reason == fmt.Sprint(n)
	})
	w.reads.hears(t, "the room that was read", func(u coord.ChatReadUpdate) bool {
		return u.State != nil && u.State.Cursors[coordtest.ChatID("room")] == int64(n)
	})
	w.meets.hears(t, "the meet's change", func(u coord.MeetUpdate) bool { return u.Found && u.Meet.Seq == n })
	w.runs.hears(t, "the run's change", func(u coord.SandboxRunUpdate) bool {
		return u.Found && string(u.Record.Value) == fmt.Sprintf(`{"n":%d}`, n)
	})
	w.settings.hears(t, "the settings", func(u coord.FleetSettingsUpdate) bool {
		return u.Settings != nil && string(u.Settings.Settings) == fmt.Sprintf(`{"n":%d}`, n)
	})
}

// pausesBook is what somebody holds who goes by a watch of the pauses, seat by seat: the reason, begun anew
// with each watch.
type pausesBook struct {
	mu   sync.Mutex
	held map[uuid.UUID]string
}

func (b *pausesBook) of(open func(context.Context) (<-chan coord.SeatPauseUpdate, error)) func(context.Context) (<-chan coord.SeatPauseUpdate, error) {
	return func(ctx context.Context) (<-chan coord.SeatPauseUpdate, error) {
		updates, err := open(ctx)
		if err != nil {
			return nil, err
		}
		b.mu.Lock()
		b.held = map[uuid.UUID]string{}
		b.mu.Unlock()
		told := make(chan coord.SeatPauseUpdate)
		go func() {
			defer close(told)
			for u := range updates {
				b.mu.Lock()
				if delete(b.held, u.Seat); u.Pause != nil {
					b.held[u.Seat] = u.Pause.Reason
				}
				b.mu.Unlock()
				told <- u
			}
		}()
		return told, nil
	}
}

// is waits until the book is what the store holds.
func (b *pausesBook) is(t *testing.T, store *FleetStore) {
	t.Helper()
	pauses, err := store.ListSeatPauses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]string{}
	for _, p := range pauses {
		want[p.Seat] = p.Reason
	}
	stalled := time.After(time.Minute) //fixedwait:liveness
	for {
		b.mu.Lock()
		held := maps.Clone(b.held)
		b.mu.Unlock()
		if maps.Equal(held, want) {
			return
		}
		select {
		case <-stalled:
			t.Fatalf("who goes by the watch holds the pauses %v, and the store %v", held, want)
		case <-time.After(10 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// openings is how often each watch was opened.
func (w *watchedByMine) openings() map[string]int64 {
	return map[string]int64{"pauses": w.pauses.opened.Load(), "chat reads": w.reads.opened.Load(),
		"meet": w.meets.opened.Load(), "run": w.runs.opened.Load(), "settings": w.settings.opened.Load()}
}

// A NODE THAT RUNS THROUGH ITS BROKER'S RETURN FROM AN OLDER COPY HEARS WHAT IS WRITTEN AFTER IT, and holds
// what the store does, in every bucket that it watches and though it writes nothing itself: whether the
// others are yet to write past what it had heard, where whoever asks for what comes after that hears nothing,
// or have, where it would miss what lies below.
//
// Mutations: in [watching.again] go on wherever a new watcher was had; in [watching.holds] go by where the
// bucket ends alone.
func TestAWatchHearsWhatIsWrittenAfterItsBrokerCameBackOlder(t *testing.T) {
	t.Parallel()
	const lost = 8
	for name, after := range map[string]int{"fewer than were lost": 1, "more than were lost": 3 * lost} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newReturningBroker(t)
			w := watchedStores(t, b)
			w.written(t, 1)
			b.copyStore()
			w.watch(t)
			for n := range lost {
				w.written(t, 2+n)
			}
			w.heard(t, 1+lost)

			b.putBack(func() {
				for n := range after {
					w.written(t, 2+lost+n)
				}
			})
			w.heard(t, 1+lost+after)
			w.paused.is(t, w.theirs)

			// AND GOES ON as before: what it knows is of the buckets as they are now.
			opened := w.openings()
			w.written(t, 2+lost+after)
			w.heard(t, 2+lost+after)
			if now := w.openings(); !maps.Equal(now, opened) {
				t.Errorf("the watches were opened %v times, and %v once they had heard of the return", now, opened)
			}
		})
	}
}

// valuesKV counts the listings that read values.
type valuesKV struct {
	settledBucket
	read *atomic.Int64
}

func (k valuesKV) passUnder(ctx context.Context, keys []string, headers bool, index jsapi.Index) (map[string]jetstream.KeyValueEntry, error) {
	if !headers {
		k.read.Add(1)
	}
	return k.settledBucket.passUnder(ctx, keys, headers, index)
}

// A BROKER THAT COMES BACK WITH ALL IT HAD ENDS NO WATCH, and no value is read again for it, or each of its
// restarts would have every node of the fleet read every bucket whole.
//
// Mutations: have [watching.again] go on nowhere; have it list the values.
func TestABrokerThatComesBackWithAllItHadEndsNoWatch(t *testing.T) {
	t.Parallel()
	b := newReturningBroker(t)
	w := watchedStores(t, b)
	var read atomic.Int64
	for _, bucket := range []*jetstream.KeyValue{&w.mine.positions, &w.mine.chatReads, &w.mine.meets, &w.mine.runs} {
		*bucket = valuesKV{(*bucket).(settledBucket), &read}
	}
	w.watch(t)
	w.written(t, 1)
	w.heard(t, 1)
	first := read.Load()
	if first == 0 {
		t.Fatal("the premise: the watches began without a listing")
	}

	b.restarted(func(string) error { return nil })
	w.written(t, 2)
	w.heard(t, 2)
	w.paused.is(t, w.theirs)
	for what, n := range w.openings() {
		if n != 1 {
			t.Errorf("the watch of the %s was opened %d times", what, n)
		}
	}
	if n := read.Load(); n != first {
		t.Errorf("values were listed %d times after the restart", n-first)
	}
}

// watchersKV keeps hold of the watchers that it hands out.
type watchersKV struct {
	settledBucket
	made chan *bucketWatcher
}

func (k watchersKV) watchPast(ctx context.Context, keys string, revision uint64) (jetstream.KeyWatcher, error) {
	w, err := k.settledBucket.watchPast(ctx, keys, revision)
	if err == nil {
		k.made <- w.(*bucketWatcher)
	}
	return w, err
}

// A WATCH WHOSE BUCKET ENDS BEFORE WHERE IT DID AS THE WATCH BEGAN is none, and is asked for again: its
// watcher waits for what lies past that. That one is over with it.
//
// Mutations: in [watchUnder] leave the comparison out; leave the watcher be where there is no watch.
func TestAWatchOfABucketThatWentBackAsItBeganIsNone(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, f.meets, "org", 1)
	held := jsapitest.Hold(t, ns, jsapitest.StreamInfo(bucketStream(f.meets)))
	kept := watchersKV{f.meets.(settledBucket), make(chan *bucketWatcher, 1)}
	opened := make(chan error, 1)
	go func() {
		on, err := watchUnder(t.Context(), f.js, kept, jetstream.AllKeys, "the case")
		if err == nil {
			_ = on.w.Stop()
		}
		opened <- err
	}()
	began, err := held.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := began.Changed(func(info *server.StreamInfo) { info.State.LastSeq += 1000 }); err != nil {
		t.Fatal(err)
	}
	held.Release()
	if err := <-opened; !errors.Is(err, errWentBack) || !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("the watch = %v, want that it can't be had now", err)
	}
	select {
	case <-(<-kept.made).over:
	default:
		t.Error("its watcher reads on, and nobody has a hold of it")
	}
}

// endedWatcher is a watcher that is over, with its consumer or by its caller.
type endedWatcher struct {
	stubWatcher
	consumer bool
}

func (w endedWatcher) lost() bool { return w.consumer }

// stoppedWatcher knows whether it was stopped.
type stoppedWatcher struct {
	stubWatcher
	stopped bool
}

func (w *stoppedWatcher) Stop() error { w.stopped = true; return nil }

// A WATCH GOES ON WITH ANOTHER CONSUMER ONLY WHERE ITS BUCKET IS STILL THE ONE IT HEARD: each key at the very
// message heard or at one that is yet to be delivered. Told by its headers alone, from where it had heard up
// to. Any other is over, and leaves no watcher behind. NO OPERATOR IS TOLD OF A STORE THAT WENT BACK where a
// record alone is missing and more was written since: whoever removed it may have been swept.
//
// Mutations: each comparison of [watching.holds] left out by itself; the end of [watching.again] that stops
// what it had begun.
func TestAWatchGoesOnOnlyWhereItsBucketIsTheOneItHeard(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	entry := func(key string, revision uint64, later time.Duration) jetstream.KeyValueEntry {
		return leaderEntry{key: key, revision: revision, created: at.Add(later), op: jetstream.KeyValuePut}
	}
	marker := func(key string, revision uint64) jetstream.KeyValueEntry {
		return leaderEntry{key: key, revision: revision, created: at, op: jetstream.KeyValueDelete}
	}
	same := []jetstream.KeyValueEntry{entry("a", 3, 0), entry("read-late", 12, 0), marker("removed", 7)}
	for name, tc := range map[string]struct {
		now    []jetstream.KeyValueEntry
		upTo   uint64
		caller bool // the watch ended by its caller, not with its consumer
		noNext error
		noList error
		goesOn bool
		is     error // of [watching.holds]
	}{
		"the same":                                    {now: same, upTo: 10, goesOn: true},
		"written since":                               {now: append([]jetstream.KeyValueEntry{entry("b", 13, 0)}, same...), upTo: 13, goesOn: true},
		"a key written again since":                   {now: []jetstream.KeyValueEntry{entry("a", 13, 0), same[1], same[2]}, upTo: 13, goesOn: true},
		"a removal's message swept":                   {now: same[:2], upTo: 10, goesOn: true},
		"it ends before, and all else is the same":    {now: same[:2], upTo: 9, is: errWentBack},
		"a key it holds is gone":                      {now: same[1:], upTo: 10, is: errWentBack},
		"a key it holds is gone, and more is there":   {now: same[1:], upTo: 11, is: errUntold},
		"a key it never heard of":                     {now: append([]jetstream.KeyValueEntry{entry("b", 5, 0)}, same...), upTo: 10, is: errWentBack},
		"a key at an older message":                   {now: []jetstream.KeyValueEntry{entry("a", 2, 0), same[1], same[2]}, upTo: 10, is: errWentBack},
		"another message at the same revision":        {now: []jetstream.KeyValueEntry{entry("a", 3, time.Second), same[1], same[2]}, upTo: 10, is: errWentBack},
		"another where one was read late":             {now: []jetstream.KeyValueEntry{same[0], entry("read-late", 12, time.Second), same[2]}, upTo: 12, is: errWentBack},
		"one read late at a message from before that": {now: []jetstream.KeyValueEntry{same[0], entry("read-late", 11, 0), same[2]}, upTo: 12, is: errWentBack},
		"no other consumer is to be had":              {now: same, upTo: 10, noNext: errors.New("none")},
		"its bucket can't be listed":                  {noList: errors.New("none")},
		"its caller ended it":                         {now: same, upTo: 10, caller: true},
	} {
		next, past, now := &stoppedWatcher{}, uint64(0), answer{upTo: tc.upTo, latest: map[string]jetstream.KeyValueEntry{}}
		for _, kve := range tc.now {
			now.latest[kve.Key()] = kve
		}
		on := &watching{w: endedWatcher{consumer: !tc.caller}, seen: 10, held: map[string]heard{
			"a": {revision: 3, created: at}, "read-late": {revision: 12, created: at}, "removed": {revision: 7, created: at, removed: true}},
			past: func(_ context.Context, revision uint64) (jetstream.KeyWatcher, error) {
				past = revision
				return next, tc.noNext
			},
			list: func(_ context.Context, headers bool) (answer, error) {
				if !headers {
					t.Errorf("%s: its values were read", name)
				}
				return now, tc.noList
			}}
		if err := on.holds(now); tc.noList == nil && !errors.Is(err, tc.is) {
			t.Errorf("%s: the bucket is told by %v, want %v", name, err, tc.is)
		}
		if goesOn := on.again(t.Context()); goesOn != tc.goesOn {
			t.Errorf("%s: it goes on = %v, want %v", name, goesOn, tc.goesOn)
		}
		if !tc.caller && past != 10 {
			t.Errorf("%s: the next watcher was asked for from after %d, and it had heard up to 10", name, past)
		}
		if began := !tc.caller && tc.noNext == nil; began && next.stopped == tc.goesOn {
			t.Errorf("%s: the next watcher was stopped = %v", name, next.stopped)
		}
	}
}

// THE PROTOCOL GATE ANSWERS UNKNOWN RATHER THAN BY WHAT ITS VIEW HELD BEFORE ITS BROKER CAME BACK
// OLDER: a node of an older build that had left is there again, and a claim let past it holds a
// seat beside one that doesn't know what that means. It goes by what is there once its view has
// lost its watch.
//
// Mutation: let the barrier be reached by an end below what the view has taken in.
func TestTheProtocolGateIsNotJudgedByWhatWasThereBeforeItsBrokerCameBackOlder(t *testing.T) {
	t.Parallel()
	b := newReturningBroker(t)
	prefix := fmt.Sprintf("t%d", bucketSeq.Add(1))
	mine := openStoreAt(t, b.mine, InProcess, coordtest.LongTTL, prefix)
	t.Cleanup(mine.Close)
	theirs := openStoreAt(t, b.theirs, InProcess, coordtest.LongTTL, prefix)
	t.Cleanup(theirs.Close)
	older := coord.AcquireOptions{Owner: "node-b/1", TTL: coordtest.LongTTL, Protocol: olderProtocol, Ungated: true}
	held, _, err := theirs.TryAcquire(t.Context(), coord.ClassSeat.Resource("older"), older)
	if err != nil || held == nil {
		t.Fatalf("hold a seat at an older protocol: %v, %v", held, err)
	}
	b.copyStore()
	if blocked, err := mine.gate.blocked(t.Context(), newerProtocol); err != nil || !blocked {
		t.Fatalf("the premise: a seat held at an older protocol blocks = %v, %v", blocked, err)
	}
	if gone, err := theirs.Release(t.Context(), held.Resource, held.Owner, held.Epoch); err != nil || !gone {
		t.Fatalf("release it: %v, %v", gone, err)
	}
	// With nothing held, the gate lets the newer protocol through — so the view tracked the release,
	// and the "unknown" it answers after the restore is of the seat the older copy brings back, not a
	// lease it never cleared.
	if blocked, err := mine.gate.blocked(t.Context(), newerProtocol); err != nil || blocked {
		t.Fatalf("the premise: with the older seat released the newer protocol is let through = %v, %v", blocked, err)
	}

	b.putBack(func() {})
	bounded, enough := context.WithTimeout(t.Context(), time.Second)
	defer enough()
	if blocked, err := mine.gate.blocked(bounded, newerProtocol); !errors.Is(err, coord.ErrUnavailable) {
		t.Fatalf("the gate as its broker is back = %v, %v, want that it can't be told", blocked, err)
	}
	for {
		blocked, err := mine.gate.blocked(t.Context(), newerProtocol)
		switch {
		case blocked:
			return
		case err == nil:
			t.Fatal("the gate let a newer protocol past a seat that is held at an older one")
		case !errors.Is(err, coord.ErrUnavailable) || t.Context().Err() != nil:
			t.Fatalf("the gate = %v, want that it can't be told", err)
		}
	}
}

// A CLAIM IS ANSWERED THOUGH THE LEADER'S WORD IS A WRITE BEHIND THE VIEW'S, at whichever of the
// claim's questions: the member that the view hears may apply a write before the leader that
// committed it does. Called unknown, a claim that stands would be taken for none.
//
// Mutation: have [gateView.settle] answer unknown at the first word that is below.
func TestAClaimIsAnsweredWhereTheLeaderIsAWriteBehindTheView(t *testing.T) {
	t.Parallel()
	for question := int64(1); question <= 4; question++ {
		t.Run(fmt.Sprintf("question %d", question), func(t *testing.T) {
			t.Parallel()
			ns, nc := embeddedServer(t)
			s := openStore(t, nc, coordtest.LongTTL)
			t.Cleanup(s.Close)
			claim := func(seat string) (*coord.Lease, error) {
				lease, _, err := s.TryAcquire(t.Context(), coord.ClassSeat.Resource(seat), coord.AcquireOptions{
					Owner: "node-a/1", TTL: coordtest.LongTTL, Protocol: newerProtocol})
				return lease, err
			}
			if lease, err := claim("first"); err != nil || lease == nil {
				t.Fatalf("the premise, a claim: %v, %v", lease, err)
			}
			held := jsapitest.Hold(t, ns, jsapitest.StreamInfo(bucketStream(s.leases.kv)))
			var asked atomic.Int64
			go func() {
				for {
					read, err := held.Next(t.Context())
					switch {
					case err != nil:
						return
					case asked.Add(1) == question:
						_ = read.Changed(func(info *server.StreamInfo) { info.State.LastSeq-- })
					default:
						_ = read.Pass()
					}
				}
			}()
			if lease, err := claim("second"); err != nil || lease == nil {
				t.Errorf("the claim = %v, %v, though all of it is there", lease, err)
			}
			if asked.Load() < question {
				t.Errorf("the claim asked %d times where the leader's stream ends, and the case is of question %d",
					asked.Load(), question)
			}
		})
	}
}

// A BUCKET WITH NOTHING IN IT ENDS NOWHERE, whatever the view took in before every lease of it ran out: its gate
// is judged at once, by the deadlines that the view has.
//
// Mutation: hold its end, which is zero, against what the view has taken in.
func TestTheGateOfAnEmptiedBucketIsJudged(t *testing.T) {
	t.Parallel()
	s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
	t.Cleanup(s.Close)
	claimUngated(t.Context(), t, s, coord.ClassSeat.Resource("ada"), "node-a/1", coordtest.LongTTL)
	if _, err := s.gate.blocked(t.Context(), newerProtocol); err != nil {
		t.Fatal(err)
	}
	stream, err := s.js.Stream(t.Context(), bucketStream(s.leases.kv))
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.gate.blocked(t.Context(), newerProtocol); err != nil {
		t.Errorf("the gate = %v", err)
	}
}

// gateOver is a store whose gate has a view, and a hand on every word of its lease bucket's leader: change
// alters each, for as long as it isn't nil, and asked counts them.
type gateOver struct {
	*Store
	ns     *server.Server
	change atomic.Pointer[func(*server.StreamInfo)]
	asked  atomic.Int64
}

func newGateOver(t *testing.T) *gateOver {
	t.Helper()
	ns, nc := embeddedServer(t)
	g := &gateOver{Store: openStore(t, nc, coordtest.LongTTL), ns: ns}
	t.Cleanup(g.Close)
	claimUngated(t.Context(), t, g.Store, coord.ClassSeat.Resource("ada"), "node-a/1", coordtest.LongTTL)
	if _, err := g.gate.blocked(t.Context(), newerProtocol); err != nil {
		t.Fatal(err)
	}
	held := jsapitest.Hold(t, ns, jsapitest.StreamInfo(bucketStream(g.leases.kv)))
	go func() {
		for {
			read, err := held.Next(t.Context())
			if err != nil {
				return
			}
			g.asked.Add(1)
			if change := g.change.Load(); change != nil {
				_ = read.Changed(*change)
			} else {
				_ = read.Pass()
			}
		}
	}()
	return g
}

func (g *gateOver) says(change func(*server.StreamInfo)) { g.change.Store(&change) }

// view is the run of the gate's view.
func (g *gateOver) view() *gateRun {
	g.gate.mu.Lock()
	defer g.gate.mu.Unlock()
	return g.gate.run
}

// THE GATE IS JUDGED WHERE THE BUCKET ENDS WITH THE VERY MESSAGE THAT ITS VIEW TOOK IN LAST: at the same revision
// another's is that of a bucket that went back, and what the view holds need not be there. The leader is asked
// again meanwhile, and not as fast as it answers.
//
// Mutations: hold the revisions alone against each other in [gateView.look]; ask again without a rest.
func TestTheGateIsNotJudgedByAnotherMessageAtItsLastRevision(t *testing.T) {
	t.Parallel()
	g := newGateOver(t)
	g.says(func(info *server.StreamInfo) { info.State.LastTime = info.State.LastTime.Add(time.Second) })
	bounded, enough := context.WithTimeout(t.Context(), time.Second)
	defer enough()
	if blocked, err := g.gate.blocked(bounded, newerProtocol); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("the gate = %v, %v; want that it can't be told", blocked, err)
	}
	if most := int64(2 * time.Second / askAgainMost); g.asked.Load() > most {
		t.Errorf("the leader was asked %d times in a second, want %d at most", g.asked.Load(), most)
	}
}

// A GATE WHOSE VIEW IS OVER GOES ON WITH ANOTHER, within its own time: one whose watch ended while the gate waited,
// and one that reads the copy of a member that leads no more, which may stand still. That one is ended by the
// first word of who leads now, or every claim waited until the view found it out by itself.
//
// Mutations: in [gateView.settle] answer unknown once the view is over; in [gateView.reach] leave out who leads.
func TestAGateGoesOnWithAnotherViewWhereItsOwnIsOver(t *testing.T) {
	t.Parallel()
	since := time.Now()
	for name, over := range map[string]struct {
		says      func(*server.StreamInfo)
		meanwhile func(*testing.T, *gateOver, *gateRun)
	}{
		"its watch ended": {func(info *server.StreamInfo) { info.State.LastSeq-- }, func(t *testing.T, g *gateOver, first *gateRun) {
			pollUntil(t, "the gate to ask again", func() bool { return g.asked.Load() > 1 })
			g.gate.mu.Lock()
			g.gate.fail(first, errors.New("its watch ended"))
			g.gate.mu.Unlock()
			g.change.Store(nil) // Only now, or the gate could still be judged by that view.
		}},
		"another leads": {func(info *server.StreamInfo) {
			info.Cluster = &server.ClusterInfo{Leader: "another", LeaderSince: &since}
		}, func(*testing.T, *gateOver, *gateRun) {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGateOver(t)
			first := g.view()
			g.says(over.says)
			judged := make(chan error, 1)
			go func() {
				_, err := g.gate.blocked(t.Context(), newerProtocol)
				judged <- err
			}()
			over.meanwhile(t, g, first)
			if err := <-judged; err != nil {
				t.Errorf("the gate = %v", err)
			}
			if g.view() == first {
				t.Error("the gate was judged by the view that is over")
			}
		})
	}
}

// A WORD OF THE FORMER LEADER ENDS NO VIEW THAT BEGAN SINCE IT WAS ASKED FOR: the view may read the copy of the one
// that leads now, and every gate that waits for it would have another begin, one after another at each such word.
// The leader is asked again.
//
// Mutation: in [gateView.look] end a run of another lead whether it had begun or not.
func TestAWordOfTheFormerLeaderEndsNoNewerView(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	s := openStore(t, nc, coordtest.LongTTL)
	t.Cleanup(s.Close)
	infos := jsapitest.Hold(t, ns, jsapitest.StreamInfo(bucketStream(s.leases.kv)))
	creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate(bucketStream(s.leases.kv)))
	since := time.Now()
	led := func(by string) error {
		read, err := infos.Next(t.Context())
		if err != nil {
			return err
		}
		return read.Changed(func(info *server.StreamInfo) { info.Cluster = &server.ClusterInfo{Leader: by, LeaderSince: &since} })
	}
	began := s.gate.ensure(t.Context())
	if err := led("now"); err != nil {
		t.Fatal(err)
	}
	create, err := creates.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	judged := make(chan error, 1)
	go func() {
		_, err := s.gate.blocked(t.Context(), newerProtocol)
		judged <- err
	}()
	if err := led("before"); err != nil {
		t.Fatal(err)
	}
	go func() {
		for led("now") == nil {
		}
	}()
	if err := create.Pass(); err != nil {
		t.Fatal(err)
	}
	if err := <-judged; err != nil {
		t.Errorf("the gate = %v", err)
	}
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	if s.gate.run != began || began.failed != nil {
		t.Errorf("the view that read the copy of the leader ended: %v", began.failed)
	}
}

// WHAT IS JUDGED IS WHAT WAS FOUND EXACT: the view takes in nothing between the two. Its next message may be the
// release of one lease, past the taking of another that was renewed before the view came to it, and for that moment
// it shows neither, though one of the two was held all along.
//
// Mutation: in [gateView.look] judge once the lock is given back.
func TestTheViewTakesNothingInWhileItIsJudged(t *testing.T) {
	t.Parallel()
	_, nc := embeddedServer(t)
	s := openStore(t, nc, coordtest.LongTTL)
	t.Cleanup(s.Close)
	judged := 0
	if err := s.gate.settle(t.Context(), func(*gateRun, gateClock) {
		judged++
		if s.gate.mu.TryLock() {
			s.gate.mu.Unlock()
			t.Error("the view could go on while it was judged")
		}
	}); err != nil || judged != 1 {
		t.Errorf("the view was judged %d times, and %v", judged, err)
	}
}

// WHERE THE BROKER REFUSES THE VIEW ITS WATCH THE GATE SAYS SO AT ONCE, and whoever asked comes again at their own
// pace: a gate that went on would ask a broker that is out of room for a consumer ten times a second.
//
// Mutation: in [gateView.settle] begin another view after one that could not begin.
func TestAGateWhoseViewIsRefusedItsWatchIsUnknownAtOnce(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	s := openStore(t, nc, coordtest.LongTTL)
	t.Cleanup(s.Close)
	creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate(bucketStream(s.leases.kv)))
	judged := make(chan error, 1)
	go func() {
		_, err := s.gate.blocked(t.Context(), newerProtocol)
		judged <- err
	}()
	create, err := creates.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := create.Refuse(&server.ApiError{Code: 503, ErrCode: uint16(server.JSInsufficientResourcesErr),
		Description: "insufficient resources"}); err != nil {
		t.Fatal(err)
	}
	if err := <-judged; !errors.Is(err, coord.ErrUnavailable) || !strings.Contains(err.Error(), "insufficient resources") {
		t.Errorf("the gate = %v, want that it can't be told, and the broker's word", err)
	}
	if asked := creates.Count(); asked != 1 {
		t.Errorf("the gate asked for %d watches, want one", asked)
	}
	creates.Release()
	if _, err := s.gate.blocked(t.Context(), newerProtocol); err != nil {
		t.Errorf("the next gate, whose view can begin = %v", err)
	}
}

// NO GATE WAITS PAST ITS OWN TIME FOR A VIEW TO BEGIN, or holds up another: where nobody leads the bucket its
// watch is asked for as long as a metadata write is. Three gates whose time is over leave while that is still
// asked for, and the view that they gave up on is the next one's.
//
// Mutation: in [gateView.ensure] ask for the watch under the lock.
func TestAGateDoesNotWaitPastItsTimeForItsViewToBegin(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	s := openStore(t, nc, coordtest.LongTTL)
	t.Cleanup(s.Close)
	creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate(bucketStream(s.leases.kv)))
	ctx, over := context.WithCancel(t.Context())
	defer over()
	var gates sync.WaitGroup
	for range 3 {
		gates.Go(func() {
			if _, err := s.gate.blocked(ctx, newerProtocol); !errors.Is(err, coord.ErrUnavailable) {
				t.Errorf("a gate without a view = %v, want that it can't be told", err)
			}
		})
	}
	create, err := creates.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	over()
	gates.Wait()
	s.gate.mu.Lock()
	beginning := s.gate.run
	s.gate.mu.Unlock()
	if beginning == nil || beginning.failed != nil {
		t.Fatal("three gates whose time was over waited until their view could not begin")
	}
	if err := create.Pass(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.gate.blocked(t.Context(), newerProtocol); err != nil {
		t.Errorf("the gate once its view can begin = %v", err)
	}
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	if s.gate.run != beginning {
		t.Error("the next gate began another view beside the one that was beginning")
	}
}
