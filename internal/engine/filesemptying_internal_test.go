package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// bucketServed is the broker's own bucket among the streams of a fleet.
type bucketServed struct{ *fleetOfStreams }

func (b bucketServed) FleetStream(_ context.Context, name string) (jetstream.FleetStream, error) {
	b.writes.Lock()
	defer b.writes.Unlock()
	switch {
	case b.unlisted != nil:
		return jetstream.FleetStream{}, b.unlisted
	case b.streams[name] == nil:
		return jetstream.FleetStream{}, fmt.Errorf("jetstream: read %s: %w", name, natsjs.ErrStreamNotFound)
	}
	return b.led(name), nil
}

func (b bucketServed) EmptyStream(_ context.Context, name string, through uint64, left bool) error {
	return b.write(name, left, fmt.Sprintf(" from %d", through+1), func(s *servedStream) { s.First, s.Bytes = through+1, 0 })
}

// servedBucket is that bucket with a copy on each of three servers, none of which keeps room for files, to a node whose own file gives it 8 GiB.
type servedBucket struct {
	*fleetOfStreams
	own   *brokersBucket
	asked atomic.Int64 // how often its servers were
}

func newServedBucket(t *testing.T) *servedBucket {
	b := &servedBucket{fleetOfStreams: streamsOf(t, map[string]uint64{natsobj.Stream: 0})}
	b.has(natsobj.Stream, 3)
	b.streams[natsobj.Stream].MaxBytes = natsobj.AtRest
	e := &Engine{id: "node-a", boot: &config.Bootstrap{Store: config.Store{Objects: config.StoreObjects{NatsMaxBytes: 8 * gibibyte}}},
		backends: &Backends{Fleet: b.records, Queue: bucketServed{b.fleetOfStreams}}}
	b.own = e.brokersOwn()
	b.own.ask = func(ctx context.Context, streams []jetstream.FleetStream, copies int) (*brokerMembers, error) {
		b.asked.Add(1)
		return b.members(ctx, streams, copies)
	}
	return b
}

// is holds the bucket to be as said while files go there, and its servers to be asked so often for it. While the files are elsewhere none of them is.
func (b *servedBucket) is(want move.OwnState, asked int64) {
	b.t.Helper()
	for _, used := range []bool{true, false} {
		b.asked.Store(0)
		want.Kept, want.Last, want.Wakes = true, 100, want.Wakes && used
		if is, err := b.own.State(b.t.Context(), used); err != nil || is != want || b.asked.Load() != asked {
			b.t.Errorf("used: %t: it is %+v (%v), and its servers are asked %d times\nwant %+v, and %d", used, is, err, b.asked.Load(), want, asked)
		}
		asked = 0
	}
}

// wakes holds it to be given room for files, or not, with an error that begins so, "" for none, and with these writes.
func (b *servedBucket) wakes(says string, writes ...string) {
	b.t.Helper()
	b.wrote = nil
	err := b.own.Wake(b.t.Context())
	if (err == nil) != (says == "") || err != nil && !strings.HasPrefix(err.Error(), says) || !slices.Equal(b.wrote, writes) {
		b.t.Errorf("it is given room with %v, and writes %q\nwant %q, and %q", err, b.wrote, says, writes)
	}
}

// THE BROKER'S BUCKET TAKES FILES ONCE EACH OF ITS SERVERS KEEPS ROOM FOR THEM, by its own word: one that keeps none refuses every file from when it
// leads the bucket's stream. All of them get as much as the whole fleet is told, or else as this node would make a new one with, once each has it to give.
// One that was away as it came, or refused it, is given it again. All of them are asked at each look while files go there, since another node may have had
// it rest and wake meanwhile: whoever says nothing holds nothing up, but that nobody says anything is no word that all is well.
//
// Mutations: go by the leader's word alone; write before each has the room; go by the node's own file whatever the fleet is told; have the one that was
// away take what the bucket would get by now; take one that says nothing for one that has none; take none that can be asked for all of them; ask them
// while the files are elsewhere, or where it rests; write at each look; leave out which one lacks what, or what the broker refused it for, or its rest;
// never write over the mark of a refill that nobody lifts; write over any; count from the last write that met it; take the next refill's for that one,
// whether a write came through between the two or none was made for a while; have the emptying wait for a mark that nobody lifts.
func TestTheBrokersBucketTakesFilesOnceEachServerHasRoom(t *testing.T) {
	t.Parallel()
	const eight, four = natsobj.Stream + "=8589934592", natsobj.Stream + "=4294967296"
	const less = ". `crewlet fleet set store.objects.nats_max_bytes=…` has it take less"
	rests, awake, lacking := move.OwnState{Rests: true}, move.OwnState{}, move.OwnState{Wakes: true}
	away := func(b *servedBucket) { b.streams[natsobj.Stream].sizes["node-b"] = natsobj.AtRest }
	for name, steps := range map[string]func(b *servedBucket){
		"each has room": func(b *servedBucket) {
			b.is(rests, 0)
			b.wakes("", eight)
			b.is(awake, 1)
			b.is(awake, 1)
		},
		"as much as the fleet is told": func(b *servedBucket) {
			b.wants(sizeAt(bucketSize, 4<<30))
			b.wakes("", four)
		},
		"one lacks it": func(b *servedBucket) {
			b.room = map[string]int64{"node-b": 6 * gibibyte}
			b.wakes("it is to take 8 GiB at most, and node-b has room for 6 GiB more: " + moreRoom + less)
			b.is(rests, 0)
			b.wants(sizeAt(bucketSize, 4<<30))
			b.wakes("", four)
		},
		"one was away as it came": func(b *servedBucket) {
			b.wakes("", eight)
			b.is(awake, 1)
			away(b) // By another node, which has had it rest and wake since.
			b.is(lacking, 1)
			b.wakes("node-b hasn't given its own copy of it any yet")
			b.own.wrote = time.Now().Add(-fleetSettingsQuiet)
			b.wants(sizeAt(bucketSize, 4<<30)) // Which the settings' duty sees to: all of them are to have the same.
			b.wakes("", eight)
			b.is(awake, 1)
			b.wakes("")
		},
		"and lacks it by now": func(b *servedBucket) {
			b.streams[natsobj.Stream].MaxBytes = uint64(8 * gibibyte)
			away(b)
			b.room = map[string]int64{"node-b": 6 * gibibyte}
			b.wakes("it is to take 8 GiB at most, and node-b has room for 6 GiB more: " + moreRoom + less)
			b.is(lacking, 1)
		},
		"one is away": func(b *servedBucket) {
			b.wakes("", eight)
			away(b)
			b.down = []string{"node-b"}
			b.is(awake, 1)
			b.is(awake, 1)
			b.down = nil
			b.is(lacking, 1)
		},
		"one hasn't opened its copy": func(b *servedBucket) {
			b.wakes("", eight)
			b.streams[natsobj.Stream].closed = []string{"node-b"}
			b.is(awake, 1)
			b.streams[natsobj.Stream].closed = nil
			b.is(awake, 1)
		},
		"one says nothing": func(b *servedBucket) {
			b.wakes("", eight)
			b.silent = []string{"node-c"}
			b.is(awake, 1)
			b.is(awake, 1)
		},
		"none can be asked": func(b *servedBucket) {
			b.unsaid = errStoreDown
			b.wakes("the broker's servers don't say what they hold: " + errStoreDown.Error())
			b.unsaid = nil
			b.wakes("", eight)
			b.unsaid = errStoreDown
			if is, err := b.own.State(b.t.Context(), true); is != (move.OwnState{}) || err == nil ||
				err.Error() != "the broker's servers don't say what they hold: "+errStoreDown.Error() {
				b.t.Errorf("with nobody to ask it is %+v (%v), want that nobody can tell", is, err)
			}
		},
		"a copy is taken anew": func(b *servedBucket) {
			b.streams[natsobj.Stream].Refilling = true
			for range 2 {
				b.wakes("jetstream: write " + natsobj.Stream + ": " + jetstream.ErrCopyTakenAnew.Error())
				b.own.marked = b.own.marked.Add(-fleetSettingsQuiet / 2)
			}
			b.wakes("", eight) // Whoever began that has left it.
			if err := b.own.Rest(b.t.Context()); !errors.Is(err, jetstream.ErrCopyTakenAnew) {
				b.t.Errorf("another one begins, and it is made to rest with %v, want that waited for as well", err)
			}
			if err := b.own.Empty(b.t.Context(), 100); !errors.Is(err, jetstream.ErrCopyTakenAnew) {
				b.t.Errorf("another one begins, and it is emptied with %v, want that waited for as well", err)
			}
		},
		"a copy was taken anew, and nobody lifts its mark": func(b *servedBucket) {
			b.streams[natsobj.Stream].Refilling = true
			for range 2 {
				if err := b.own.Empty(b.t.Context(), 100); !errors.Is(err, jetstream.ErrCopyTakenAnew) {
					b.t.Errorf("it is emptied with %v, want whoever began that waited for", err)
				}
				b.own.marked = b.own.marked.Add(-fleetSettingsQuiet / 2)
			}
			if err := b.own.Empty(b.t.Context(), 100); err != nil || !slices.Equal(b.wrote, []string{natsobj.Stream + " from 101"}) {
				b.t.Errorf("once that has stood for a while it is emptied with %v, and written is %q, want that done", err, b.wrote)
			}
		},
		"another one is, much later": func(b *servedBucket) {
			b.streams[natsobj.Stream].Refilling = true
			b.own.marked, b.own.met = time.Now().Add(-time.Hour), time.Now().Add(-filesMoveDutyTTL)
			b.wakes("jetstream: write " + natsobj.Stream + ": " + jetstream.ErrCopyTakenAnew.Error())
		},
		"it rests again": func(b *servedBucket) {
			b.wakes("", eight)
			b.is(awake, 1)
			if err := b.own.Rest(b.t.Context()); err != nil {
				b.t.Error(err)
			}
			b.is(rests, 0)
			b.wakes("", eight)
			away(b)
			b.is(lacking, 1)
		},
		"the broker refuses it": func(b *servedBucket) {
			b.refuses = func(string) error {
				return fmt.Errorf("%w: %w", jetstream.ErrInsufficientStorage, &natsjs.APIError{Code: 500, ErrorCode: 10047, Description: "insufficient"})
			}
			const short = "the broker may store less than its streams could then take together: " + moreRoom
			b.wakes("it is to take 8 GiB at most, and " + short + less)
			if err := b.own.Rest(b.t.Context()); err == nil || err.Error() != short {
				b.t.Errorf("it is made to rest with %v, want %q", err, short)
			}
			b.refuses = func(string) error { return errStoreDown }
			b.wakes("jetstream: write " + natsobj.Stream + ": " + errStoreDown.Error())
		},
		"the settings can't be read": func(b *servedBucket) {
			b.own.e.backends.Fleet = &settingsStore{memoryFleet: b.records, unread: true}
			b.wakes(ErrFleetSettingsUnread.Error())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			steps(newServedBucket(t))
		})
	}
}

// A BUCKET THAT NOBODY CAN EMPTY IS NONE, as where it is closed for good, or was never made. One that nobody can read isn't said to be anything.
//
// Mutation: take one that can't be read for none.
func TestABucketThatNobodyCanEmptyIsNone(t *testing.T) {
	t.Parallel()
	b := newServedBucket(t)
	state := func(what string, want move.OwnState, fails error) {
		t.Helper()
		if is, err := b.own.State(t.Context(), true); is != want || !errors.Is(err, fails) {
			t.Errorf("%s: it is %+v (%v), want %+v (%v)", what, is, err, want, fails)
		}
	}
	stream := b.streams[natsobj.Stream]
	stream.First, stream.Bytes = 8, 5
	state("it holds something", move.OwnState{Kept: true, Rests: true, First: 8, Last: 100, Bytes: 5}, nil)
	if err := b.own.Empty(t.Context(), 100); err != nil || !slices.Equal(b.wrote, []string{natsobj.Stream + " from 101"}) {
		t.Errorf("it is emptied with %v, and writes %q", err, b.wrote)
	}
	state("it holds nothing", move.OwnState{Kept: true, Rests: true, First: 101, Last: 100}, nil)
	delete(b.streams, natsobj.Stream)
	state("there is none", move.OwnState{}, nil)
	b.wakes("")
	b.unlisted = errStoreDown
	state("it can't be read", move.OwnState{}, errStoreDown)
	b.wakes(errStoreDown.Error())
}

// WHAT THE FILES LEFT BEHIND IS LOGGED AS IT COMES: that it stays there and until when, what keeps it there for longer, what had to be brought along from
// there after all, that it is gone, and what fails of all that, whether anything waits for it or not, each of them once. What follows a step is looked at a
// second later, and not at the next look that is due anyway.
//
// Mutations: say it at each look; say nothing of one of them; leave what follows a step to the next look; write more of what keeps it there than the
// record takes; say how large a bucket would be made each time somebody asks.
func TestWhatTheFilesLeftBehindIsLogged(t *testing.T) {
	logs, noon := captureLogs(t), time.Date(2030, 1, 7, 12, 0, 0, 0, time.UTC)
	d := &filesMoveDuty{node: "node-a", now: func() time.Time { return noon }}
	stays := func(waits string) *coord.FilesEmptying {
		return &coord.FilesEmptying{Bytes: 5, From: fleettime.New(d.now, nil).DeadlineIn(filesStayBehind), Waits: waits}
	}
	const under = "1 upload into it hasn't ended yet"
	long := strings.Repeat("é", coord.MaxFilesMoveWaitsBytes)
	looked := &move.Looked{Report: move.Report{Copied: objstore.Amount{Objects: 2, Bytes: 7}}, Ended: noon}
	record, seen, was := &coord.ObjectBackends{}, len(logs.records(t)), coord.FilesMove{}
	for i, look := range []struct {
		at   move.Progress
		says string
		soon bool
	}{
		{at: move.Progress{}},
		{at: move.Progress{Emptying: stays(""), Own: move.OwnStep{Write: record}}, says: "files_left_behind 5", soon: true},
		{at: move.Progress{Emptying: stays("")}},
		{at: move.Progress{Emptying: stays(under)}, says: "files_left_behind_stay " + under},
		{at: move.Progress{Emptying: stays(under)}},
		{at: move.Progress{Emptying: stays(long)}, says: "files_left_behind_stay " + coord.FitText(long, coord.MaxFilesMoveWaitsBytes)},
		{at: move.Progress{Emptying: stays(long)}},
		{at: move.Progress{Emptying: stays(""), Looked: looked}, says: "files_brought_along_late 2"},
		{at: move.Progress{Emptying: stays(""), Looked: looked}},
		{at: move.Progress{Emptying: stays(""), Own: move.OwnStep{Through: 9}}, says: "files_left_behind_deleted 9", soon: true},
		{at: move.Progress{Own: move.OwnStep{Rest: true}}, says: "files_bucket_at_rest", soon: true},
		{at: move.Progress{}},
		{at: move.Progress{Own: move.OwnStep{Wake: true}}, says: "files_bucket_has_room", soon: true},
		{at: move.Progress{OwnFails: errStoreDown}, says: "files_bucket_failing " + errStoreDown.Error()},
		{at: move.Progress{OwnFails: errStoreDown}},
		{at: move.Progress{OwnFails: errNoAnswer}, says: "files_bucket_failing " + errNoAnswer.Error()},
		{at: move.Progress{}, says: "files_bucket_passing " + errNoAnswer.Error()},
		{at: move.Progress{}},
	} {
		is := d.stands(3, was, look.at)
		if err := is.Validate(); err != nil {
			t.Errorf("look %d: the record refuses what is said of it: %v", i, err)
		}
		d.say(t.Context(), was, is, look.at)
		next := filesMoveLook
		if look.soon {
			next = filesMoveStep
		}
		if got := d.next(is, look.at); got != next {
			t.Errorf("look %d: the next is due in %s, want %s", i, got, next)
		}
		var said []string
		for _, line := range logs.records(t)[seen:] {
			if about := cmp.Or(line["waits"], line["files"], line["through"], line["bytes"], line["error"], line["was"]); about != nil {
				said = append(said, fmt.Sprintf("%v %v", line["msg"], about))
			} else {
				said = append(said, fmt.Sprint(line["msg"]))
			}
			seen++
		}
		if got := strings.Join(said, ", "); got != look.says {
			t.Errorf("look %d: it logs %q, want %q", i, got, look.says)
		}
		was = is
	}

	e := &Engine{boot: &config.Bootstrap{}, backends: &Backends{}}
	takes := e.newBucketTakes(t.Context())
	if takes < config.NatsObjectsMaxBytesFloor || slices.ContainsFunc(logs.records(t)[seen:], func(line map[string]any) bool {
		return line["msg"] == "objects_reservation_derived"
	}) {
		t.Errorf("a bucket would be made for %d bytes, and that is logged though none is", takes)
	}
}

// WHAT THE FILES LEAVE IN THE BUCKET OF A REAL BROKER IS TAKEN AWAY, and the bucket keeps no room for them from then on. Once they go there again it has as
// much as before: each file is read all the way, and another one goes in. How long it all stays there is long enough for whoever may still name any of it,
// and nobody is told that it is there past its time while it only is looked at once more.
//
// Mutations: take nothing away; leave the bucket as large as it was; have the files go back before it has room; give it what it takes at rest; have what
// they left stay for less than a row may take that names it; raise it all the same.
func TestTheBrokersBucketIsEmptiedAndTakesFilesAgain(t *testing.T) {
	t.Parallel()
	ctx, srv := t.Context(), s3fake.Start(t, "files")
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		b.Node.ID, b.Coordination.Type = coverageNodeID, config.CoordinationEmbeddedKV
	})
	applyIdentityRecord(t, e)
	acme := bucketOn(srv)
	acme.S3.AccessKeyID, acme.S3.SecretAccessKey = "${FILES_ID}", "${FILES_KEY}"
	for name, value := range map[string]string{"FILES_ID": "AKIAEXAMPLE", "FILES_KEY": "example-secret"} {
		if err := fleetsecrets.New(e.backends.Fleet, e.cipher).Set(ctx, name, value, testAuthor, secrets.SourceCLI, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}

	// A CASE LOOKS IN THE PLACE OF THE NODE'S OWN DUTY, for which each day is over at once.
	d := e.objects.mover
	d.stop()
	cfg := e.filesMovedBy(d)
	if cfg.Stays < collect.AuditInterval || cfg.Stays <= objstore.RecordWithin || cfg.Ends <= objstore.RecordWithin {
		t.Errorf("what they left stays for %s, and an upload there has ended after %s: a row may name one for the first time until %s after it began",
			cfg.Stays, cfg.Ends, objstore.RecordWithin)
	}
	cfg.Stays, cfg.Ends = time.Nanosecond, time.Nanosecond
	var err error
	if d.mover, err = move.NewMover(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.mover.End)
	js := jetStreamOf(t, e.backends)
	bucket := func() (holds uint64, takes int64) {
		t.Helper()
		is, askErr := js.Stream(ctx, natsobj.Stream)
		if askErr != nil {
			t.Fatal(askErr)
		}
		return is.CachedInfo().State.Msgs, is.CachedInfo().Config.MaxBytes
	}
	goes := func(to config.StoreObjects, over func() bool) {
		t.Helper()
		filesWanted(ctx, t, e.backends.Fleet, &to)
		waitFor(t, "the files to be in "+filesSaid(to)+" alone", func() bool {
			if _, lookErr := d.look(ctx); lookErr != nil {
				t.Fatalf("a look: %v", lookErr)
			}
			var raised statelog.Reading
			if e.fleetSettingsReading(time.Now(), &raised); raised.FilesLeftWaits != "" {
				t.Errorf("it is raised that what they left is still there, though nobody has to see to it: %s", raised.FilesLeftWaits)
			}
			at, _, readErr := e.backends.Fleet.ObjectBackends(ctx)
			if readErr != nil {
				t.Fatal(readErr)
			}
			return len(at.Named()) == 1 && at.Emptying == nil && storeNamed(at.In) == to.Identity() && over()
		})
	}
	reads := func(what string, o objstore.Object) {
		t.Helper()
		var is []byte
		stored, readErr := e.OpenObject(ctx, o)
		if readErr == nil {
			is, readErr = io.ReadAll(stored)
			_ = stored.Close()
		}
		if readErr != nil || string(is) != what {
			t.Errorf("the file reads %q (%v), want %q", is, readErr, what)
		}
	}

	const left = "what a run left"
	file := keepsAFile(t, e, left)
	holds, takes := bucket()
	if holds == 0 || takes < config.NatsObjectsMaxBytesFloor {
		t.Fatalf("the premise: the bucket holds %d messages, and takes %d bytes", holds, takes)
	}
	goes(acme, func() bool { _, most := bucket(); return most == natsobj.AtRest })
	if holds, _ = bucket(); holds != 0 {
		t.Errorf("it holds %d messages of what they left", holds)
	}
	reads(left, file)

	// How much there is to have room for, which a node counts each minute.
	if err = e.backends.Fleet.RecordStorageCount(ctx, coord.StorageCount{Node: e.id, Files: 1, Bytes: int64(len(left)), CountedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	goes(onBroker, func() bool { return true })
	if _, most := bucket(); most != takes {
		t.Errorf("once they are back it takes %d bytes, want the %d that it took before", most, takes)
	}
	reads(left, file)
	const more = "what another run left"
	another, err := e.objects.store.Put(ctx, strings.NewReader(more), 1<<10, objstore.PutMeta{})
	if err != nil {
		t.Fatalf("another file: %v", err)
	}
	reads(more, another)
}
