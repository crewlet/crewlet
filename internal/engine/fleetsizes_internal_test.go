package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

const trackerSize, bucketSize = "stream.tracker_log_max_bytes", "store.objects.nats_max_bytes"

var trackerLog, usageLog = worklet.Domain{}.Stream().Name, usage.Domain{}.Stream().Name

// sizeAt is a change that gives the setting at path so many bytes.
func sizeAt(path string, bytes uint64) string {
	blocks := strings.Split(path, ".")
	return fmt.Sprintf(`{"%s":%d%s`, strings.Join(blocks, `":{"`), bytes, strings.Repeat("}", len(blocks)))
}

// A STREAM IS MADE SMALLER ONLY WHILE IT HOLDS LITTLE ENOUGH TO GO ON TAKING WRITES, and larger at once: a full one refuses
// what is new, so one that holds too much stays as it is until it holds less, and nobody has to do anything about that. A size
// is about its own stream alone, and the bucket has none once it is closed.
//
// Mutations: write what holds too much; hold it to all of the size, or to all but the reserve; let one that grows wait; write
// another stream; have the files' closed bucket count, or the one that rests until they go there again; say of one that waits for something else
// that it holds too much.
func TestAStreamIsMadeSmallerOnlyWhileItHoldsLittle(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	tracker := statelog.ReservationOf(worklet.Domain{})
	// Nine tenths of what is written to a log of 2 GiB, and four fifths of a bucket of 2 GiB.
	log, bucket := tracker.Ordinary(2*gib)/10*9, uint64(2*gib)/5*4
	for name, tc := range map[string]struct {
		path, stream  string
		is, holds, to uint64
		sealed        bool
		waits         string
	}{
		"a log that holds little":            {trackerSize, trackerLog, 4 * gib, 100, 2 * gib, false, ""},
		"as much as leaves it room":          {trackerSize, trackerLog, 4 * gib, log - 10, 2 * gib, false, ""},
		"more than that":                     {trackerSize, trackerLog, 4 * gib, log + 10, 2 * gib, false, "1728 MiB"},
		"a log that never had a limit":       {trackerSize, trackerLog, 0, log + 10, 2 * gib, false, "1728 MiB"},
		"one that grows, full as it is":      {trackerSize, trackerLog, 2*gib - 100, 2*gib - 200, 2 * gib, false, ""},
		"the files' bucket, with room":       {bucketSize, natsobj.Stream, 4 * gib, bucket - 10, 2 * gib, false, ""},
		"the files' bucket, holding more":    {bucketSize, natsobj.Stream, 4 * gib, bucket + 10, 2 * gib, false, "1.6 GiB"},
		"the bucket of files that have gone": {bucketSize, natsobj.Stream, 4 * gib, 100, 2 * gib, true, ""},
		"the bucket that waits for files":    {bucketSize, natsobj.Stream, natsobj.AtRest, 0, 2 * gib, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := streamsOf(t, map[string]uint64{tc.stream: tc.holds, "OTHER": 100})
			w.streams[tc.stream].MaxBytes, w.streams[tc.stream].Sealed = tc.is, tc.sealed
			w.streams["OTHER"].MaxBytes = 8 * gib
			f := w.holder("node-a")
			w.wants(sizeAt(tc.path, tc.to))
			written, none := fmt.Sprintf("%s=%d", tc.stream, tc.to), tc.sealed || tc.is == natsobj.AtRest
			switch {
			case none:
				w.looks(f, tc.path, "0 of 0 have null")
			case tc.waits != "":
				said := fmt.Sprintf("0 of 1 have %d: %q holds too much, and comes down to that once it holds less than %s", tc.is, tc.stream, tc.waits)
				if next := w.looks(f, tc.path, said); next != fleetSettingsLook || !w.state().Settings[tc.path].HoldsMore {
					t.Errorf("it looks again after %s, and says %+v", next, w.state().Settings[tc.path])
				}
				w.streams[tc.stream].Unread = errors.New("no leader")
				w.looks(f, tc.path, fmt.Sprintf("0 of 1 have %d: %q can't be read: its servers may be away", tc.is, tc.stream))
				if w.state().Settings[tc.path].HoldsMore {
					t.Error("one that can't be read is said to hold too much")
				}
				w.streams[tc.stream].Unread, w.streams[tc.stream].Bytes = nil, 100
				w.looks(f, tc.path, fmt.Sprintf("0 of 1 have %d", tc.is), written)
			default:
				w.looks(f, tc.path, fmt.Sprintf("0 of 1 have %d", tc.is), written)
			}
			if !none {
				w.looks(f, tc.path, fmt.Sprintf("1 of 1 have %d", tc.to))
			}
		})
	}
}

// A STREAM IS MADE LARGER ONCE EACH OF ITS SERVERS HAS THE ROOM, by their own word: one that lacks it would keep its copy as it was, which
// nobody sees by the stream. The room that one size takes is there for no other, what one leaves free is there once each server says so, and
// a size is there once each has taken it.
//
// Mutations: write it whoever has the room; go by the leader's word for whether it is there; have the next one count on the room that the
// first takes, or on what it is only to leave; never write again what a server refused.
func TestAStreamIsMadeLargerOnceEachServerHasTheRoom(t *testing.T) {
	t.Parallel()
	const gib, usageSize = 1 << 30, "stream.usage_log_max_bytes"
	const more = ": give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"
	w := streamsOf(t, map[string]uint64{trackerLog: 100, usageLog: 100})
	for _, name := range []string{trackerLog, usageLog} {
		w.streams[name].MaxBytes = 4 * gib
		w.has(name, 3)
	}
	w.room, w.promised = map[string]int64{"node-b": 14 * gib}, map[string]int64{"node-b": 8 * gib}
	f := w.holder("node-a")
	w.wants(fmt.Sprintf(`{"stream":{"tracker_log_max_bytes":%d,"usage_log_max_bytes":%[1]d}}`, 8*gib))
	waits := fmt.Sprintf("0 of 1 have %d: %q can't keep 8 GiB: node-b has room for 2 GiB more", 4*gib, usageLog) + more
	w.looks(f, usageSize, waits, fmt.Sprintf("%s=%d", trackerLog, 8*gib))
	w.looks(f, usageSize, waits)
	if got, want := w.stands(trackerSize), fmt.Sprintf("1 of 1 have %d", 8*gib); got != want {
		t.Errorf("the one with the room stands at %q, want %q", got, want)
	}
	w.room["node-b"] = 16 * gib
	w.looks(f, usageSize, fmt.Sprintf("0 of 1 have %d", 4*gib), fmt.Sprintf("%s=%d", usageLog, 8*gib))
	w.looks(f, usageSize, fmt.Sprintf("1 of 1 have %d", 8*gib))

	w.room["node-b"] = 18 * gib
	w.wants(sizeAt(trackerSize, 10*gib))
	w.refuses = func(string) error { w.room["node-b"] = 17 * gib; return nil } // It has less room just then.
	stays := fmt.Sprintf("0 of 1 have %d: %q can't keep 10 GiB: ", 8*gib, trackerLog)
	w.looks(f, trackerSize, stays+"the broker may store less than its streams could then take together"+more, fmt.Sprintf("%s=%d", trackerLog, 10*gib))
	w.refuses = nil
	w.looks(f, trackerSize, stays+"node-b has room for 1 GiB more"+more)
	w.room["node-b"] = 18 * gib
	w.looks(f, trackerSize, fmt.Sprintf("0 of 1 have %d: node-b hasn't taken that yet for its copy of %q", 8*gib, trackerLog))
	w.now = w.now.Add(fleetSettingsQuiet)
	w.looks(f, trackerSize, fmt.Sprintf("0 of 1 have %d", 8*gib), fmt.Sprintf("%s=%d", trackerLog, 10*gib))
	w.looks(f, trackerSize, fmt.Sprintf("1 of 1 have %d", 10*gib))

	w.wants(fmt.Sprintf(`{"stream":{"tracker_log_max_bytes":%d,"usage_log_max_bytes":%d}}`, 4*gib, 12*gib))
	w.looks(f, usageSize, fmt.Sprintf("0 of 1 have %d: %q can't keep 12 GiB: node-b has no room for more", 8*gib, usageLog)+more,
		fmt.Sprintf("%s=%d", trackerLog, 4*gib))
	w.looks(f, usageSize, fmt.Sprintf("0 of 1 have %d", 8*gib), fmt.Sprintf("%s=%d", usageLog, 12*gib))
	w.looks(f, usageSize, fmt.Sprintf("1 of 1 have %d", 12*gib))
}

// A SERVER THAT MAY STORE LESS THAN ITS STREAMS MAY TAKE HOLDS A SMALLER SIZE UP AS WELL, though that asks for no room: it refuses any
// change. That is what the size waits for, and somebody's to repair, whatever else the stream holds too much for.
//
// Mutations: ask only about a larger one; say that it holds too much, and that nobody has to do anything.
func TestASmallerSizeWaitsForAServerThatTakesNoChange(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	w := streamsOf(t, map[string]uint64{trackerLog: 3 * gib})
	w.streams[trackerLog].MaxBytes = 4 * gib
	w.has(trackerLog, 3)
	w.room, w.promised = map[string]int64{"node-c": 6 * gib}, map[string]int64{"node-c": 8 * gib}
	f := w.holder("node-a")
	w.wants(sizeAt(trackerSize, 2*gib))
	stays := fmt.Sprintf("0 of 1 have %d: ", 4*gib)
	short := stays + fmt.Sprintf("%q can't keep 2 GiB: node-c may store 6.0 GiB, less than the 8.0 GiB that its streams may take together: ", trackerLog) +
		"give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"
	for _, holds := range []uint64{3 * gib, 100} {
		w.streams[trackerLog].Bytes = holds
		if w.looks(f, trackerSize, short); w.state().Settings[trackerSize].HoldsMore {
			t.Errorf("holding %d bytes it is said to wait for nothing but to hold less", holds)
		}
	}
	w.room["node-c"], w.streams[trackerLog].Bytes = 8*gib, 3*gib
	w.looks(f, trackerSize, stays+fmt.Sprintf("%q holds too much, and comes down to that once it holds less than 1728 MiB", trackerLog))
	if !w.state().Settings[trackerSize].HoldsMore {
		t.Error("with room at each server it isn't said to wait for nothing but to hold less")
	}
}

// oneStreamQueue is a node's queue over the one stream that a case has, and what its broker has room for.
type oneStreamQueue struct {
	queue.EventQueue
	streamSettings
	stream jetstream.FleetStream
	gone   bool  // whether the broker has no such stream
	err    error // why it doesn't say which it has
	budget jetstream.StorageBudget
	unread error
	left   int64 // what is left of this node's broker beside every size, below 0 for a limit that nobody knows
	copies int   // how many copies it was asked to find room for
}

func (q *oneStreamQueue) FleetStreams(context.Context) ([]jetstream.FleetStream, error) {
	switch {
	case q.err != nil:
		return nil, q.err
	case q.gone:
		return []jetstream.FleetStream{{Name: "OTHER"}}, nil
	}
	return []jetstream.FleetStream{{Name: "OTHER"}, q.stream}, nil
}

func (q *oneStreamQueue) GrowthBudget(_ context.Context, copies int) (jetstream.StorageBudget, error) {
	q.copies = copies
	return q.budget, q.unread
}

func (q *oneStreamQueue) RoomOnce(string, int64) (int64, bool, error) {
	return q.left, q.left >= 0, nil
}

// WHAT A SIZE BRINGS IS SAID BEFOREHAND, AND KEEPS NOBODY FROM IT: that the stream holds too much for it as yet, isn't there or can't be
// read, that the broker lacks the room and what the most is, that too little is left of it for what has no size of its own, and
// that a log would fill up before its trim comes round.
//
// Mutations: say nothing of any of these, or say it of a size that fits; judge the room by all of the size rather than by what
// it has more of, or for one copy where the stream has three; judge a stream that is made smaller by the room, or one that is
// closed; leave the bucket out that has no room for files yet.
func TestWhatASizeBringsIsSaidBeforehand(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	server := func(limit, committed int64) jetstream.StorageBudget {
		return jetstream.StorageBudget{Limit: limit, Committed: committed, Source: jetstream.BudgetServerMemory}
	}
	const inMemory = "that limit is three quarters of this host's memory, because stream.store_dir is unset and the embedded broker keeps " +
		"its streams in memory"
	for name, tc := range map[string]struct {
		path, stream string
		queue        oneStreamQueue
		to           uint64
		want         string
	}{
		"smaller, and it holds little": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib, Bytes: 100}}, 2 * gib, ""},
		"smaller than what it holds": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib, Bytes: 3 * gib}}, 2 * gib,
			trackerLog + " holds 3 GiB, so it stays as it is until it holds less than 1728 MiB"},
		"not there yet": {trackerSize, trackerLog, oneStreamQueue{gone: true}, 2 * gib, trackerLog + " isn't there yet, and gets this size once it is"},
		"unread": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{Unread: errStoreDown}}, 2 * gib,
			trackerLog + " can't be read, so whether the size fits it isn't known"},
		"unlisted": {trackerSize, trackerLog, oneStreamQueue{err: errStoreDown}, 2 * gib,
			"the broker's servers don't say what they hold: " + errStoreDown.Error()},
		"closed for good": {bucketSize, natsobj.Stream, oneStreamQueue{stream: jetstream.FleetStream{Sealed: true, MaxBytes: 4 * gib}, budget: server(gib, gib)}, 8 * gib,
			natsobj.Stream + " is closed for good, since the company's files have moved, and stays as it is"},
		"larger, and the broker has just that": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib, Copies: 3},
			budget: server(20*gib, 16*gib), left: 2 * gib}, 8 * gib, ""},
		"larger than there is room for": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib, Copies: 3},
			budget: server(20*gib, 17*gib-1), left: 2 * gib}, 8 * gib,
			"the broker has room for 3.0 GiB more, so 7.0 GiB is the most that " + trackerLog + " can be: " + inMemory},
		"larger, and nobody states a limit": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib, Copies: 1},
			budget: jetstream.StorageBudget{Limit: -1, Source: jetstream.BudgetUnstated}, left: -1}, 8 * gib, ""},
		"larger, and the room can't be read": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib, Copies: 1},
			unread: errStoreDown}, 8 * gib, "whether the broker has the room can't be told now: " + errStoreDown.Error()},
		"a first limit, with no room for it": {trackerSize, trackerLog, oneStreamQueue{stream: jetstream.FleetStream{Bytes: 100, Copies: 1},
			budget: server(20*gib, 17*gib), left: 2 * gib}, 8 * gib,
			"the broker has room for 3 GiB more, so 3 GiB is the most that " + trackerLog + " can be: " + inMemory},
		"the files' bucket, which rests": {bucketSize, natsobj.Stream, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: natsobj.AtRest, Copies: 1},
			budget: server(20*gib, 16*gib), left: 2 * gib}, 8 * gib,
			"the broker has room for 4 GiB more, so 4097 MiB is the most that " + natsobj.Stream + " can be: " + inMemory},
		"larger, and little is left for the rest": {bucketSize, natsobj.Stream, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib, Copies: 1},
			budget: server(20*gib, 16*gib), left: gib / 2}, 8 * gib,
			"it leaves 512 MiB of this node's broker for all that has no size of its own, such as what waits for the agents and what the " +
				"nodes agree on, which are to have 1 GiB: give `stream.store_max_bytes` more first"},
		"too little for what the trim keeps": {"stream.usage_log_max_bytes", usageLog, oneStreamQueue{stream: jetstream.FleetStream{MaxBytes: 4 * gib}}, 2 * gib,
			"at the 1.0 GiB a day this log took in over the last day, a ceiling of 2.0 GiB holds 48h of records, and the trim keeps 168h: " +
				"it fills up, and then takes no change"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, e := serversOf(t, []string{"node-a"})
			q := tc.queue
			q.EventQueue, q.stream.Name = e.backends.Queue, tc.stream
			e.backends.Queue, e.boot = &q, &config.Bootstrap{}
			r := onDutysClock(&retention{fleet: fleet.record, nodeID: "node-a"})
			r.rates = map[string]*uint64{"usage": statelog.PerDay(gib), "tracker": statelog.PerDay(1 << 20)}
			e.retention.Store(r)
			out, err := e.FleetSettings().Change(t.Context(), fleetAsks(sizeAt(tc.path, tc.to)))
			want := tc.want
			if want != "" {
				want = tc.path + ": " + want
			}
			if said := warned(out.Warnings); err != nil || said != want || out.Deletes != "" || len(out.Moves) != 1 {
				t.Errorf("it ends with %v, moves %d, deletes %q and warns\n%q, want\n%q", err, len(out.Moves), out.Deletes, said, want)
			}
			if grows := q.stream.Copies > 0 && tc.to > q.stream.MaxBytes; grows && q.copies != q.stream.Copies {
				t.Errorf("the room is judged for %d copies, want %d", q.copies, q.stream.Copies)
			}
			if version, _, _ := fleet.kept(t); version != 1 {
				t.Errorf("the record is at %d, want the change in it", version)
			}
		})
	}
}

// WHAT A SIZE BRINGS TO A FLEET IS TOLD BY ITS SERVERS: which of them lacks the room, with what the other sizes of the same change take
// and leave free, and which is left too little for what has no size of its own.
//
// Mutations: judge each size as if it were alone, or in the order that they are listed in; count what one leaves free that holds too much
// to be made smaller; ask this node's broker alone; pass over the files' bucket where it rests, which has no room by then, or have it take none.
func TestASizeIsJudgedByEachServersRoom(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	three := []string{"node-a", "node-b", "node-c"}
	tight := func(path, log string, to int, room string) string {
		return fmt.Sprintf("%s: %q can't keep %d GiB yet: node-b has %s: give it a larger volume, or more `stream.store_max_bytes` where that "+
			"is set, and restart it", path, log, to, room)
	}
	const usageSize = "stream.usage_log_max_bytes"
	for name, tc := range map[string]struct {
		tracker, usage uint64 // how large each is to get, in GiB, of which it has 4
		holds          uint64 // how many GiB the tracker's holds
		bucket         uint64 // how large the files' bucket is to get, which rests, 0 where nobody says
		limit          int64  // how many node-b may store
		want           string
	}{
		"room for both":                  {tracker: 8, usage: 8, limit: 17},
		"room for the one that is first": {tracker: 8, usage: 8, limit: 14, want: tight(usageSize, usageLog, 8, "room for 2 GiB more")},
		"no room":                        {tracker: 8, usage: 4, limit: 8, want: tight(trackerSize, trackerLog, 8, "no room for more")},
		"the one leaves the other room":  {tracker: 8, usage: 1, limit: 10},
		"the other leaves the one room":  {tracker: 1, usage: 8, limit: 10},
		"the one holds too much to leave the other room": {tracker: 2, holds: 3, usage: 6, limit: 9, want: trackerSize + ": " + trackerLog +
			" holds 3 GiB, so it stays as it is until it holds less than 1728 MiB\n" + tight(usageSize, usageLog, 6, "room for 1 GiB more")},
		"little is left for the rest": {tracker: 8, usage: 4, limit: 12, want: trackerSize + ": it leaves 0 bytes of node-b's broker for all that " +
			"has no size of its own, such as what waits for the agents and what the nodes agree on, which are to have 1 GiB: give " +
			"`stream.store_max_bytes` more first"},
		"no room for the files' bucket": {tracker: 4, usage: 4, bucket: 8, limit: 12, want: tight(bucketSize, natsobj.Stream, 8, "room for 4 GiB more")},
		"room for what takes less first": {tracker: 8, usage: 4, bucket: 8, limit: 19,
			want: tight(bucketSize, natsobj.Stream, 8, "room for 7 GiB more")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, e := serversOf(t, three)
			own := map[string]shortcopy.Copy{trackerLog: {MaxBytes: 4 * gib, Whole: true}, usageLog: {MaxBytes: 4 * gib, Whole: true},
				natsobj.Stream: {MaxBytes: natsobj.AtRest, Whole: true}}
			e.backends.broker.(*fakeMember).stores = []shortcopy.Member{{Node: "node-a", Limit: -1, Copies: own},
				{Node: "node-b", Limit: tc.limit * gib, Reserved: 8 * gib, Copies: own}, {Node: "node-c", Limit: 90 * gib, Reserved: 8 * gib, Copies: own}}
			e.backends.Queue = &listedQueue{EventQueue: e.backends.Queue, streams: []jetstream.FleetStream{
				{Name: trackerLog, Copies: 3, Sure: 3, MaxBytes: 4 * gib, Bytes: tc.holds * gib, On: peersOf(three...)},
				{Name: usageLog, Copies: 3, Sure: 3, MaxBytes: 4 * gib, On: peersOf(three...)},
				{Name: natsobj.Stream, Copies: 3, Sure: 3, MaxBytes: natsobj.AtRest, On: peersOf(three...)}}}
			e.boot = &config.Bootstrap{}
			ask := fmt.Sprintf(`{"stream":{"tracker_log_max_bytes":%d,"usage_log_max_bytes":%d}`, tc.tracker*gib, tc.usage*gib)
			if tc.bucket > 0 {
				ask += fmt.Sprintf(`,"store":{"objects":{"nats_max_bytes":%d}}`, tc.bucket*gib)
			}
			if out, err := e.FleetSettings().Change(t.Context(), fleetAsks(ask+"}")); err != nil || warned(out.Warnings) != tc.want {
				t.Errorf("it ends with %v and warns\n%q, want\n%q", err, warned(out.Warnings), tc.want)
			}
		})
	}
}

// THE SIZE OF A BUCKET THAT THE FILES AREN'T IN IS REFUSED, as a node's file with both is, and one that was set before is taken back.
//
// Mutations: take it; refuse a log's size as well, or the null; go by the node's own file, or by where new files go alone.
func TestASizeForFilesThatAreElsewhereIsRefused(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	fleet, e := serversOf(t, []string{"node-a"})
	e.backends.Queue, e.boot = &listedQueue{EventQueue: e.backends.Queue}, &config.Bootstrap{}
	if _, err := e.FleetSettings().Change(t.Context(), fleetAsks(sizeAt(bucketSize, 8*gib))); err != nil {
		t.Fatal(err)
	}
	e.boot.Store.Objects.Backend = config.ObjectBackendS3
	_, err := e.FleetSettings().Change(t.Context(), fleetAsks(sizeAt(bucketSize, 9*gib)))
	if refused, is := errors.AsType[*SettingsInvalid](err); !is || len(refused.Problems) != 1 || refused.Problems[0].Path != bucketSize ||
		refused.Problems[0].Kind != "conflict" || !strings.Contains(refused.Problems[0].Message, `store.objects.backend is "s3"`) {
		t.Errorf("with the files in a bucket of S3 it ends with %+v, want it refused", err)
	}
	for _, patch := range []string{sizeAt(trackerSize, 8*gib), `{"store":{"objects":{"nats_max_bytes":null}}}`} {
		if out, err := e.FleetSettings().Change(t.Context(), fleetAsks(patch)); err != nil || len(out.Moves) != 1 {
			t.Errorf("%s ends with (%+v, %v), want it taken", patch, out, err)
		}
	}
	if version, _, _ := fleet.kept(t); version == 0 {
		t.Error("nothing is kept")
	}
	in, broker := bucketNamed("a"), config.StoreObjects{Backend: config.ObjectBackendNATS}
	e.backends.Objects = filesTold(t, coordmemory.NewFleet(), in, broker)
	if _, err := e.FleetSettings().Change(t.Context(), fleetAsks(sizeAt(bucketSize, 9*gib))); err != nil {
		t.Errorf("while the files leave the broker it ends with %v, want it taken", err)
	}
	e.backends.Objects = filesTold(t, coordmemory.NewFleet(), in)
	e.boot.Store.Objects = broker
	_, err = e.FleetSettings().Change(t.Context(), fleetAsks(sizeAt(bucketSize, 8*gib)))
	if refused, is := errors.AsType[*SettingsInvalid](err); !is || !strings.Contains(refused.Problems[0].Message, `store.objects.backend is "s3"`) {
		t.Errorf("once they have left it, which every node is told, it ends with %v, want it refused", err)
	}
}
