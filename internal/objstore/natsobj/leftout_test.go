package natsobj_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A BUCKET THE BROKER CANNOT READ WHOLE IS NOT LISTED SHORT, whichever of its
// files is the unreadable one: the listing fails, and a pass over the
// unfinished uploads with it, rather than hand the collector the pieces of
// finished objects to abandon. The broker says nothing of such a file (package
// doc), which here opens and fails every read, as a bad disk's does.
//
// Mutation: take the leader's "no message" for an answer (jsapi's confirmed), and
// every case goes red.
func TestABucketTheBrokerCannotReadWholeIsNotListedShort(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// broken picks the unreadable files among the bucket's, oldest first.
		broken func(blocks []string) []string
	}{
		{"its_oldest_file", func(blocks []string) []string { return blocks[:1] }},
		{"a_later_file", func(blocks []string) []string { return blocks[1:2] }},
		{"its_newest_file", func(blocks []string) []string { return blocks[len(blocks)-1:] }},
		{"every_file", func(blocks []string) []string { return blocks }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b, want, mend := brokenBucket(t, c.broken)
			natsobj.SetStall(b, 2*natsobj.QuietWait)

			var names []string
			err := b.List(deadline(t), func(info objstore.Info) error {
				names = append(names, info.Name)
				return nil
			})
			if err == nil {
				t.Errorf("a listing passed naming %d of %d objects", len(names), len(want))
			}
			var pending []objstore.Pending
			err = b.Pending(deadline(t), func(p objstore.Pending) error {
				pending = append(pending, p)
				return nil
			})
			if err == nil || len(pending) != 0 {
				t.Errorf("a pass over the unfinished uploads answered the pieces of %d finished objects, "+
					"and ended %v: the collector abandons them", len(pending), err)
			}

			// AND IT IS THE FILES ALONE: readable again, every name is listed.
			mend()
			names = nil
			if err := b.List(deadline(t), func(info objstore.Info) error {
				names = append(names, info.Name)
				return nil
			}); err != nil {
				t.Fatalf("a listing with every file readable again: %v", err)
			}
			slices.Sort(names)
			if !slices.Equal(names, want) {
				t.Fatalf("with every file readable again a listing named %q, want %q", names, want)
			}
		})
	}
}

// AN UPLOAD THAT ARRIVES MEANWHILE ENDS NO SHORT LISTING. A name the broker
// steps over stays counted as still to come only until it has read to the
// stream's end. The next upload's name then says that nothing follows it, so a
// bucket in use passed its short listing as whole where an idle one waited.
//
// Uploads arrive until the listing ends, however long the broker takes to read
// to the end, each deleting the one before it, so they never fill the bucket.
//
// Mutation: drop [natsobj.Backend]'s look at what a listing left out, or step over
// a name there that the leader cannot read, and this goes red.
func TestAnUploadMeanwhileEndsNoShortListing(t *testing.T) {
	t.Parallel()
	b, want, _ := brokenBucket(t, func(blocks []string) []string { return blocks[1:2] })
	ended, stopped := make(chan struct{}), make(chan error, 1)
	upload := func(i int) error {
		if err := b.Put(t.Context(), fmt.Sprint("files/new-", i), strings.NewReader("x"), objstore.PutMeta{}); err != nil {
			return err
		}
		return b.Delete(t.Context(), fmt.Sprint("files/new-", i-1))
	}
	go func() {
		for i := 0; ; i++ {
			select {
			case <-ended:
				stopped <- nil
				return
			case <-time.After(20 * time.Millisecond): //fixedwait:simulated the time between two uploads
			}
			if err := upload(i); err != nil {
				stopped <- err
				return
			}
		}
	}()
	kept := 0
	err := b.List(deadline(t), func(info objstore.Info) error {
		if strings.HasPrefix(info.Name, "files/kept-") {
			kept++
		}
		return nil
	})
	close(ended)
	if perr := <-stopped; perr != nil {
		t.Fatalf("an upload meanwhile: %v", perr)
	}
	if err == nil {
		t.Fatalf("a listing passed naming %d of the %d objects held before it", kept, len(want))
	}
	if !errors.Is(err, jsapi.ErrUnread) {
		t.Fatalf("a listing with uploads arriving ended %v, want ErrUnread", err)
	}
}

// brokenBucket is a bucket of finished objects kept in three files, those broken
// picks among them, oldest first, unreadable until mend: on a member just
// restarted, which holds no message in memory. The bucket's ceiling is small
// enough for files of 32 kB.
func brokenBucket(t *testing.T, broken func(blocks []string) []string) (b *natsobj.Backend, want []string, mend func()) {
	t.Helper()
	dir := brokertest.TempDir(t)
	start := func() (*js.Server, *natsobj.Backend) {
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: "member", StoreDir: dir,
			StoreMaxBytes: brokertest.StoreMaxBytes})
		if err != nil {
			t.Fatalf("start the member: %v", err)
		}
		t.Cleanup(srv.Shutdown)
		return srv, openWith(t, client(t, srv), natsobj.Config{MaxBytes: 127_000, Replicas: 1})
	}
	srv, b := start()
	var blocks []string
	for i := 0; len(blocks) < 3; i++ {
		name := fmt.Sprintf("files/kept-%02d", i)
		if err := b.Put(t.Context(), name, bytes.NewReader(bytes.Repeat([]byte{byte(i)}, 6<<10)),
			objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
		want, blocks = append(want, name), blockFiles(t, dir)
	}
	srv.Shutdown()
	_, b = start()
	var each []func()
	for _, file := range broken(blocks) {
		each = append(each, unreadable(t, file))
	}
	return b, want, func() {
		for _, back := range each {
			back()
		}
	}
}

// blockFiles is the files the bucket's stream is kept in under a member's store
// directory dir, oldest first.
func blockFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "jetstream", "*", "streams", natsobj.Stream, "msgs", "*.blk"))
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(files, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	return files
}

// unreadable makes file one that opens and fails every read, a directory standing
// in its place, until mend puts it back.
func unreadable(t *testing.T, file string) (mend func()) {
	t.Helper()
	away := file + ".away"
	if err := os.Rename(file, away); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, file); err != nil {
			t.Fatal(err)
		}
	}
}

// A NAME THE BROKER DROPPED FROM A LISTING IS READ FROM THE LEADER, and one
// deleted or put meanwhile, ordinary traffic, fails nothing.
//
// The consumer is an [omittingStream]'s, which leaves "asked" out silently; a
// case writes just before it is made. The listing keeps its minute's stall, the
// case's whole deadline, so one that waits for the dropped name fails.
//
// Mutation: pass a listing on what it was handed, and this goes red; end the
// walk only where the broker says nothing follows, and "still_counted" waits.
func TestANameTheBrokerDroppedIsReadFromTheLeader(t *testing.T) {
	t.Parallel()
	put := func(ctx context.Context, b *natsobj.Backend, name, body string) error {
		return b.Put(ctx, name, strings.NewReader(body), objstore.PutMeta{})
	}
	nothing := func(context.Context, *natsobj.Backend) error { return nil }
	all := map[string]int64{"first": 1, "asked": 1, "last": 1}
	for _, c := range []struct {
		name string
		// counted says the broker goes on counting the name as to come.
		counted bool
		// meanwhile is what is written while the listing runs.
		meanwhile func(ctx context.Context, b *natsobj.Backend) error
		want      map[string]int64
	}{
		{"held_as_it_was", false, nothing, all},
		{"still_counted", true, nothing, all},
		{"another_put_meanwhile", false, func(ctx context.Context, b *natsobj.Backend) error {
			return put(ctx, b, "new", "new")
		}, map[string]int64{"first": 1, "asked": 1, "last": 1, "new": 3}},
		{"deleted_meanwhile", false, func(ctx context.Context, b *natsobj.Backend) error {
			return b.Delete(ctx, "asked")
		}, map[string]int64{"first": 1, "last": 1}},
		{"put_again_meanwhile", false, func(ctx context.Context, b *natsobj.Backend) error {
			return put(ctx, b, "asked", "again")
		}, map[string]int64{"first": 1, "asked": 5, "last": 1}},
		{"deleted_and_another_put_meanwhile", false, func(ctx context.Context, b *natsobj.Backend) error {
			if err := put(ctx, b, "new", "new"); err != nil {
				return err
			}
			return b.Delete(ctx, "asked")
		}, map[string]int64{"first": 1, "new": 3, "last": 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			client := memberClient(t)
			b := open(t, client)
			for _, name := range []string{"first", "asked", "last"} {
				if err := put(t.Context(), b, name, "x"); err != nil {
					t.Fatal(err)
				}
			}
			writer := open(t, client)
			natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
				return &omittingStream{Stream: s, subjects: []string{natsobj.MetaSubject("asked")},
					counted: c.counted, meanwhile: func(ctx context.Context) error { return c.meanwhile(ctx, writer) }}
			})
			got := map[string]int64{}
			if err := b.List(deadline(t), func(info objstore.Info) error {
				got[info.Name] = info.Size
				return nil
			}); err != nil {
				t.Fatalf("a listing the leader could answer whole failed: %v", err)
			}
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("a listing named %v, want %v", got, c.want)
			}
		})
	}
}

// A NAME PUT ONCE THE NAMES ARE COUNTED NEVER MAKES UP FOR ONE LEFT OUT, though
// the listing is then handed as many names as the leader counted. It is put
// while the listing's next question, the newest name, is on its way.
//
// Mutation: count every name handed over, not only those stored by the count,
// and the listing passes short of the first.
func TestANamePutAfterTheCountNeverMakesUpForOneLeftOut(t *testing.T) {
	t.Parallel()
	srv, b, first := accountBucketAt(t, natsobj.Config{MaxBytes: testCeiling, Replicas: 1})
	nc, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	client, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string) error {
		_, err := client.Publish(t.Context(), natsobj.MetaSubject(name),
			fmt.Appendf(nil, `{"name":%q,"bucket":%q}`, name, natsobj.Bucket))
		return err
	}
	if err := put("second"); err != nil {
		t.Fatal(err)
	}
	natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
		return &omittingStream{Stream: s, subjects: []string{natsobj.MetaSubject(first)}}
	})
	held := jsapitest.Hold(t, srv, jsapitest.MsgGet(natsobj.Stream))
	answered := make(chan error, 1)
	go func() {
		r, err := held.Next(t.Context())
		if err == nil {
			err = put("third")
		}
		if err == nil {
			held.Release()
			err = r.Answer()
		}
		answered <- err
	}()
	names := listed(t, b)
	if err := <-answered; err != nil {
		t.Fatalf("put a name behind the count: %v", err)
	}
	if want := []string{first, "second", "third"}; !slices.Equal(names, want) {
		t.Fatalf("the listing named %q, want %q", names, want)
	}
}

// A LISTING ACROSS A LINK WHOSE PULLS RUN OUT NAMES EVERY OBJECT. The server
// takes a name off a listing's list before it finds that the pull has run out,
// and never delivers it: a bucket on a slow disk lost one a pull. Each pull
// here is served a millisecond, some of the names, and the case lists until a
// listing has lost one.
//
// Mutation: pass a listing on what it was handed, and this goes red.
func TestAListingWhosePullsRunOutNamesEveryObject(t *testing.T) {
	t.Parallel()
	leaf := leafClient(t)
	b := openWith(t, leaf, acrossLink())
	want := publishMetadata(t, leaf, natsobj.LeftOutMost)
	natsobj.SetExpiry(b, time.Millisecond)
	// Only the newest name is waited for, where that is the one lost.
	natsobj.SetStall(b, 2*natsobj.QuietWait)
	lists := watch(b)
	for ctx, short := deadline(t), false; !short; {
		if ctx.Err() != nil {
			t.Fatal("no pull of a millisecond ran out in the middle of a listing")
		}
		var names []string
		if names, short = lists.run(t, b); !slices.Equal(names, want) {
			t.Fatalf("a listing whose pulls ran out named %d of %d objects", len(names), len(want))
		}
	}
}

// watched tells whether the broker handed a backend's listing across a link
// every name: one it did not asks who leads the stream once it has made its
// consumer.
type watched struct{ walking, short atomic.Bool }

func watch(b *natsobj.Backend) *watched {
	w := &watched{}
	natsobj.SwapClient(b, func(inner jetstream.JetStream) jetstream.JetStream {
		return watchedClient{JetStream: inner, w: w}
	})
	natsobj.SwapStream(b, func(inner jetstream.Stream) jetstream.Stream {
		return &slowMakingStream{Stream: inner, making: func() { w.walking.Store(true) }}
	})
	return w
}

// run is one listing of b's, its names sorted, and whether it was short of any.
func (w *watched) run(t *testing.T, b *natsobj.Backend) (names []string, short bool) {
	t.Helper()
	w.walking.Store(false)
	w.short.Store(false)
	return listed(t, b), w.short.Load()
}

type watchedClient struct {
	jetstream.JetStream
	w *watched
}

func (c watchedClient) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if c.w.walking.Load() {
		c.w.short.Store(true)
	}
	return c.JetStream.Stream(ctx, name)
}

// MORE NAMES LEFT OUT THAN A PULL'S WORTH FAIL THE LISTING, whether the broker
// stepped over them, ended it before them, as a member behind does, or fell
// silent, which the error then says: each is a round trip of its own. A pull's
// worth is read.
func TestAListingShortOfMoreThanAPullsWorthFails(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		left int
		// how the broker leaves them out, and says what the error says.
		how, says string
	}{
		{"a_pulls_worth_dropped", natsobj.LeftOutMost, "dropped", ""},
		{"one_more_dropped", natsobj.LeftOutMost + 1, "dropped", "list again"},
		{"a_pulls_worth_behind", natsobj.LeftOutMost, "behind", ""},
		{"one_more_behind", natsobj.LeftOutMost + 1, "behind", "list again"},
		{"a_pulls_worth_unheard", natsobj.LeftOutMost, "silent", ""},
		{"one_more_unheard", natsobj.LeftOutMost + 1, "silent", "no message arrived"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			client := memberClient(t)
			b := open(t, client)
			before := lastSeq(t, client)
			want := publishMetadata(t, client, c.left+2)
			natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
				switch c.how {
				case "behind":
					lag := &laggingStream{Stream: s, holds: before + 2}
					lag.lagging.Store(1)
					return lag
				case "silent":
					natsobj.SetStall(b, 2*natsobj.QuietWait)
					return &skippingStream{Stream: s, after: 2, forever: true}
				}
				var subjects []string
				for _, name := range want[1 : c.left+1] {
					subjects = append(subjects, natsobj.MetaSubject(name))
				}
				return &omittingStream{Stream: s, subjects: subjects}
			})
			var names []string
			err := b.List(deadline(t), func(info objstore.Info) error {
				names = append(names, info.Name)
				return nil
			})
			slices.Sort(names)
			switch {
			case c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)):
				t.Errorf("a listing short of %d names ended %v, want it to say %q", c.left, err, c.says)
			case c.says == "" && (err != nil || !slices.Equal(names, want)):
				t.Errorf("a listing short of %d names ended %v naming %d of %d", c.left, err, len(names), len(want))
			}
		})
	}
}

// A LISTING ANSWERED FROM THE LEADER'S NAMES IS ONE LEADER'S WORD. Once the lead
// has moved the names are another member's, which may hold fewer than the one
// that counted them, and the listing fails, to be run again; so does one whose
// leader lost the lead and won it back. A pass over the unfinished uploads has
// handed nothing on by then, so it runs again itself, once.
//
// Mutation: drop [natsobj.Backend]'s second question of who leads, and none
// fails; drop the pass's second run, or run it without end, and one of its cases
// goes red.
func TestAListingWhoseLeaderChangedMeanwhileFails(t *testing.T) {
	t.Parallel()
	since := time.Unix(1_700_000_000, 0)
	for _, c := range []struct {
		name string
		// then leads after each of the first moves walks.
		then  string
		moves int64
		// listed and passed are whether a listing and a pass get their answer.
		listed, passed bool
	}{
		{"the_same_leader", "a", 0, true, true},
		{"another_leader", "b", 1, false, true},
		{"lost_and_won_back", "a", 1, false, true},
		{"moved_in_every_walk", "b", 1 << 30, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := open(t, memberClient(t))
			for _, name := range []string{"first", "asked", "last"} {
				if err := b.Put(t.Context(), name, strings.NewReader("x"), objstore.PutMeta{}); err != nil {
					t.Fatal(err)
				}
			}
			led := &ledClient{}
			natsobj.SwapClient(b, func(inner jetstream.JetStream) jetstream.JetStream { led.JetStream = inner; return led })
			var walks atomic.Int64
			natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
				return &omittingStream{Stream: s, subjects: []string{natsobj.MetaSubject("asked")},
					meanwhile: func(context.Context) error {
						if n := walks.Add(1); n <= c.moves {
							later := since.Add(time.Duration(n) * time.Second)
							led.lead.Store(&jetstream.ClusterInfo{Leader: c.then, LeaderSince: &later})
						}
						return nil
					}}
			})
			for _, pass := range []struct {
				name string
				want bool
				run  func() error
			}{
				{"a listing", c.listed, func() error {
					return b.List(deadline(t), func(objstore.Info) error { return nil })
				}},
				{"a pass over the unfinished uploads", c.passed, func() error {
					return b.Pending(deadline(t), func(p objstore.Pending) error {
						return fmt.Errorf("the pieces %s of a finished object were answered", p.ID)
					})
				}},
			} {
				walks.Store(0)
				led.lead.Store(&jetstream.ClusterInfo{Leader: "a", LeaderSince: &since})
				err := pass.run()
				if pass.want && err != nil {
					t.Errorf("%s whose lead moved in %d walks: %v", pass.name, c.moves, err)
				}
				if !pass.want && (err == nil || !strings.Contains(err.Error(), "lead moved")) {
					t.Errorf("%s whose leader changed ended %v, want it to say so", pass.name, err)
				}
				// AT MOST TWICE, whatever the lead does: a second move is
				// the next round's.
				if n := walks.Load(); n > 2 {
					t.Errorf("%s walked the names %d times, want twice at most", pass.name, n)
				}
			}
		})
	}
}

// A PASS STARTED OVER TAKES NOTHING FROM ITS FIRST RUN: the collector abandons
// what a pass answers, so an upload that finished between the two is not
// answered on the first's word, whether its pieces name it or, an older
// build's, name nothing; and one begun between them is dated by its own first
// piece.
//
// Mutation: hand on the first run's uploads, alone or beside the second's, and
// the finished one whose pieces name nothing is answered; judge the second run
// by the leader the first began under, and the pass fails.
func TestAPassStartedOverTakesNothingFromItsFirstRun(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	// A finished object, or there is no name to walk.
	if err := b.Put(t.Context(), "finished", strings.NewReader("x"), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	const named, nameless, begun = "finishes", "finishes without a name", "begun"
	ids := map[string]string{named: leave(t, client, named), nameless: unfinished(t, b).ID}
	stays := leave(t, client, "stays")
	finish := func(ctx context.Context, name string) error {
		_, err := client.Publish(ctx, natsobj.MetaSubject(name), fmt.Appendf(nil,
			`{"name":%q,"bucket":%q,"nuid":%q,"size":7,"chunks":1}`, name, natsobj.Bucket, ids[name]))
		return err
	}

	// THE FIRST RUN'S LAST QUESTION, who leads now, is where its answer is
	// complete and the second has not begun.
	since := time.Unix(1_700_000_000, 0)
	later := since.Add(time.Second)
	var walked atomic.Bool
	var between sync.Once
	led := &ledClient{}
	led.lead.Store(&jetstream.ClusterInfo{Leader: "a", LeaderSince: &since})
	led.asked = func(ctx context.Context) (err error) {
		if !walked.Load() {
			return nil
		}
		between.Do(func() {
			ids[begun] = nuid.Next()
			_, err = client.PublishMsg(ctx, natsobj.NamedPiece(begun, ids[begun], []byte("a piece")))
			err = errors.Join(err, finish(ctx, named), finish(ctx, nameless))
			led.lead.Store(&jetstream.ClusterInfo{Leader: "b", LeaderSince: &later})
		})
		return err
	}
	natsobj.SwapClient(b, func(inner jetstream.JetStream) jetstream.JetStream { led.JetStream = inner; return led })
	natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
		return &omittingStream{Stream: s, meanwhile: func(context.Context) error { walked.Store(true); return nil }}
	})

	answered := map[string]objstore.Pending{}
	for _, p := range uploads(t, b) {
		answered[p.ID] = p
	}
	if ids[begun] == "" {
		t.Fatal("the pass never asked who leads once it had walked the names, so it never started over")
	}
	for _, name := range []string{named, nameless} {
		if p, ok := answered[ids[name]]; ok {
			t.Errorf("an upload that finished between the two runs was answered as unfinished: %+v", p)
		}
	}
	if _, ok := answered[stays]; !ok {
		t.Error("the upload that never finished was not answered")
	}
	bucket, err := client.Stream(t.Context(), natsobj.Stream)
	if err != nil {
		t.Fatal(err)
	}
	first, err := bucket.GetLastMsgForSubject(t.Context(), natsobj.PieceSubject(ids[begun]))
	if err != nil {
		t.Fatal(err)
	}
	if p := answered[ids[begun]]; p.Name != begun || !p.Started.Equal(first.Time) {
		t.Errorf("the upload begun between the two runs was answered as %+v, want it dated %s, "+
			"as its one piece is", p, first.Time)
	}
}

// ledClient is a client whose streams say lead leads them, asked, where set, run
// before each is looked up.
type ledClient struct {
	jetstream.JetStream
	lead  atomic.Pointer[jetstream.ClusterInfo]
	asked func(context.Context) error
}

func (c *ledClient) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if c.asked != nil {
		if err := c.asked(ctx); err != nil {
			return nil, err
		}
	}
	s, err := c.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return ledStream{Stream: s, lead: c.lead.Load()}, nil
}

type ledStream struct {
	jetstream.Stream
	lead *jetstream.ClusterInfo
}

func (s ledStream) CachedInfo() *jetstream.StreamInfo {
	info := *s.Stream.CachedInfo()
	info.Cluster = s.lead
	return &info
}

// A DELETED NAME NEVER MAKES UP FOR ONE LEFT OUT where an upload's pieces are
// judged. A replica behind still hands over a name deleted since, so a listing
// short of "asked" was handed as many names as the leader counted, and "asked"'s
// pieces were answered as an unfinished upload, for the collector to abandon.
//
// Mutation: go by the count alone though pieces are left, and this goes red.
func TestADeletedNameNeverMakesUpForOneLeftOut(t *testing.T) {
	t.Parallel()
	b := open(t, memberClient(t))
	for _, name := range []string{"first", "asked", "last"} {
		if err := b.Put(t.Context(), name, strings.NewReader("x"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
		return &omittingStream{Stream: s, subjects: []string{natsobj.MetaSubject("asked")},
			deleted: natsobj.MetaSubject("deleted")}
	})
	if err := b.Pending(deadline(t), func(p objstore.Pending) error {
		return fmt.Errorf("the pieces %s of a finished object were answered as an unfinished upload", p.ID)
	}); err != nil {
		t.Error(err)
	}
}

// AN OBJECT PUT AGAIN IS NOT TAKEN FOR AN UNFINISHED UPLOAD on the word of a
// replica that holds only its older metadata. That names the pieces the put
// replaced, so the listing was handed the name and the new pieces were nobody's.
// And a listing names it once, though it reads both.
//
// Mutation: hand on only names the walk was not handed, not what the leader
// holds past where it ended, and the pieces are answered; visit a name again,
// and the listing names it twice.
func TestAnObjectPutAgainIsNotJudgedByItsOlderMetadata(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	put := func(body string) {
		t.Helper()
		if err := b.Put(t.Context(), "asked", strings.NewReader(body), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	put("older")
	bucket, err := client.Stream(t.Context(), natsobj.Stream)
	if err != nil {
		t.Fatal(err)
	}
	cons, err := bucket.OrderedConsumer(t.Context(), jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{natsobj.MetaSubject("asked")}})
	if err != nil {
		t.Fatal(err)
	}
	older, err := cons.Next(jetstream.FetchMaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	put("newer")
	natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream { return olderStream{Stream: s, older: older} })
	if names := listed(t, b); !slices.Equal(names, []string{"asked"}) {
		t.Errorf("a listing named %q, want the one object once", names)
	}
	if err := b.Pending(deadline(t), func(p objstore.Pending) error {
		return fmt.Errorf("the pieces %s of a finished object were answered as an unfinished upload", p.ID)
	}); err != nil {
		t.Error(err)
	}
}

// olderStream makes each ordered consumer one on a replica that holds older and
// nothing after it.
type olderStream struct {
	jetstream.Stream
	older jetstream.Msg
}

func (s olderStream) OrderedConsumer(ctx context.Context, cfg jetstream.OrderedConsumerConfig) (jetstream.Consumer, error) {
	cons, err := s.Stream.OrderedConsumer(ctx, cfg)
	return olderConsumer{Consumer: cons, older: s.older}, err
}

type olderConsumer struct {
	jetstream.Consumer
	older jetstream.Msg
}

func (c olderConsumer) Messages(opts ...jetstream.PullMessagesOpt) (jetstream.MessagesContext, error) {
	msgs, err := c.Consumer.Messages(opts...)
	return olderMessages{MessagesContext: msgs, older: c.older}, err
}

type olderMessages struct {
	jetstream.MessagesContext
	older jetstream.Msg
}

func (m olderMessages) Next(...jetstream.NextOpt) (jetstream.Msg, error) {
	return lastHeld{Msg: m.older}, nil
}

// A SORT OF EVERY NAME IS GIVEN WHAT ITS LISTING'S BEGINNING IS, past the
// client's own bound, the count's and that of the pieces an unfinished upload is
// looked for among: the leader's outgrows the client's five seconds at two to
// three million names, past which no collection completed.
//
// Mutation: ask either at the client's bound, and its case goes red.
func TestAListingsSortOfEveryNameIsGivenPastItsClientsBound(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	for _, c := range []struct {
		name string
		// run asks its sort of names first of all.
		run func(ctx context.Context, b *natsobj.Backend) error
	}{
		{"the_count", func(ctx context.Context, b *natsobj.Backend) error {
			return b.List(ctx, func(objstore.Info) error { return nil })
		}},
		{"the_pieces", func(ctx context.Context, b *natsobj.Backend) error {
			return b.Pending(ctx, func(objstore.Pending) error { return nil })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, b, _ := accountBucketAt(t, natsobj.Config{MaxBytes: testCeiling, Replicas: 1},
				jetstream.WithDefaultTimeout(bound))
			natsobj.SetBeginPace(b, 4*bound)
			natsobj.SetWriteTerm(b, bound)
			// THE BUCKET'S SIZE IS KNOWN, so the first stream info held is the sort.
			natsobj.SwapClient(b, func(inner jetstream.JetStream) jetstream.JetStream {
				s, err := inner.Stream(t.Context(), natsobj.Stream)
				if err != nil {
					t.Fatal(err)
				}
				return knownClient{JetStream: inner, stream: s}
			})
			held := jsapitest.Hold(t, srv, jsapitest.StreamInfo(natsobj.Stream))
			answered := make(chan error, 1)
			go func() {
				r, err := held.Next(t.Context())
				if err == nil {
					time.Sleep(2 * bound) //fixedwait:simulated a leader sorting more names than its client's bound allows
					held.Release()
					err = r.Answer()
				}
				answered <- err
			}()
			// NO DEADLINE OF THE CALLER'S, as the collector sets none.
			err := c.run(context.Background(), b)
			if aerr := <-answered; aerr != nil {
				t.Fatalf("answer the sort: %v", aerr)
			}
			if err != nil {
				t.Fatalf("a sort answered in %v, past its client's %v, failed: %v", 2*bound, bound, err)
			}
		})
	}
}

// knownClient is a client that answers stream without asking the broker.
type knownClient struct {
	jetstream.JetStream
	stream jetstream.Stream
}

func (c knownClient) Stream(context.Context, string) (jetstream.Stream, error) { return c.stream, nil }

// publishMetadata stores the metadata of n objects of no pieces, and answers
// their names, sorted and in the order they were stored.
func publishMetadata(t *testing.T, client jetstream.JetStream, n int) []string {
	t.Helper()
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("files/%04d", i)
		if _, err := client.Publish(t.Context(), natsobj.MetaSubject(names[i]),
			fmt.Appendf(nil, `{"name":%q,"bucket":%q}`, names[i], natsobj.Bucket)); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// listed is every name of b, sorted.
func listed(t *testing.T, b *natsobj.Backend) []string {
	t.Helper()
	var names []string
	if err := b.List(deadline(t), func(info objstore.Info) error {
		names = append(names, info.Name)
		return nil
	}); err != nil {
		t.Errorf("a listing of a healthy bucket: %v", err)
	}
	slices.Sort(names)
	return names
}

// A NAME DELETED AS IT IS ASKED ABOUT IS GONE, not left out: the delete landed
// after the leader's names were read and before the leader was asked for this
// one, whose index then holds it no more.
func TestANameDeletedAsItIsAskedAboutFailsNoListing(t *testing.T) {
	t.Parallel()
	b := open(t, memberClient(t))
	if err := b.Put(t.Context(), "kept", strings.NewReader("x"), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	visited := 0
	if err := natsobj.LeftOut(deadline(t), b, []string{natsobj.MetaSubject("deleted")}, 0,
		func() { visited++ }); err != nil || visited != 0 {
		t.Fatalf("a name deleted meanwhile was handed over %d times and answered %v, want neither", visited, err)
	}
}

// omittingStream stands between a backend and its bucket's stream, runs
// meanwhile before it makes each ordered consumer it is asked for, and leaves
// the messages on subjects out of what that hands over: uncounted, each message
// before one saying one fewer follows, or counted, each after one saying one
// more does. deleted, where set, is a name's subject handed over beside the
// first message, one the leader no longer holds.
type omittingStream struct {
	jetstream.Stream
	subjects  []string
	counted   bool
	deleted   string
	meanwhile func(context.Context) error
}

func (s *omittingStream) OrderedConsumer(ctx context.Context, cfg jetstream.OrderedConsumerConfig) (jetstream.Consumer, error) {
	if s.meanwhile != nil {
		if err := s.meanwhile(ctx); err != nil {
			return nil, fmt.Errorf("meanwhile: %w", err)
		}
	}
	left := map[uint64]bool{}
	for _, subject := range s.subjects {
		msg, err := s.Stream.GetLastMsgForSubject(ctx, subject)
		switch {
		case errors.Is(err, jetstream.ErrMsgNotFound):
		case err != nil:
			return nil, err
		default:
			left[msg.Sequence] = true
		}
	}
	cons, err := s.Stream.OrderedConsumer(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &omittingConsumer{Consumer: cons, s: s, left: left}, nil
}

type omittingConsumer struct {
	jetstream.Consumer
	s    *omittingStream
	left map[uint64]bool
}

func (c *omittingConsumer) Messages(opts ...jetstream.PullMessagesOpt) (jetstream.MessagesContext, error) {
	msgs, err := c.Consumer.Messages(opts...)
	if err != nil {
		return nil, err
	}
	return &omittingMessages{MessagesContext: msgs, c: c, deleted: c.s.deleted}, nil
}

type omittingMessages struct {
	jetstream.MessagesContext
	c *omittingConsumer
	// deleted is the subject still to hand over beside first.
	deleted string
	first   jetstream.Msg
}

func (m *omittingMessages) Next(opts ...jetstream.NextOpt) (jetstream.Msg, error) {
	if m.first != nil && m.deleted != "" {
		msg := renamed{Msg: m.first, subject: m.deleted}
		m.deleted = ""
		return msg, nil
	}
	for {
		msg, err := m.MessagesContext.Next(opts...)
		if err != nil {
			return nil, err
		}
		meta, err := msg.Metadata()
		if err != nil {
			return nil, err
		}
		if m.c.left[meta.Sequence.Stream] {
			continue
		}
		says := *meta
		for seq := range m.c.left {
			switch {
			case m.c.s.counted && seq < meta.Sequence.Stream:
				says.NumPending++
			case !m.c.s.counted && seq > meta.Sequence.Stream:
				says.NumPending--
			}
		}
		m.first = saying{Msg: msg, meta: says}
		return m.first, nil
	}
}

// saying is a message whose consumer says meta of it.
type saying struct {
	jetstream.Msg
	meta jetstream.MsgMetadata
}

func (m saying) Metadata() (*jetstream.MsgMetadata, error) { return &m.meta, nil }

// renamed is a message on another subject.
type renamed struct {
	jetstream.Msg
	subject string
}

func (m renamed) Subject() string { return m.subject }

// A LISTING WAITS FOR A NAME NO LONGER THAN ITS STALL, and then reads what the
// leader holds past the last it was handed. Where the name the broker dropped
// is the newest, none after it tells the listing that it has ended. The
// consumer is a [skippingStream]'s that hears nothing after the first name,
// which said another follows it.
//
// Mutation: wait with no bound, or fail once the stall is out, and this goes
// red.
func TestAListingWaitsForANameNoLongerThanItsStall(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	want := []string{"first", "never handed over"}
	for _, name := range want {
		if err := b.Put(t.Context(), name, strings.NewReader("x"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
		return &skippingStream{Stream: s, after: 1, forever: true}
	})
	natsobj.SetStall(b, 2*natsobj.QuietWait)
	if names := listed(t, b); !slices.Equal(names, want) {
		t.Errorf("a listing whose newest name never came named %q, want %q", names, want)
	}
	if left := consumers(t, client); left != 0 {
		t.Fatalf("the listing left %d consumers behind", left)
	}
}

// A LISTING'S STALL COUNTS ITS WAIT FOR A NAME, never its visitor, which
// judges and deletes as it goes and may hold a name longer than any stall; nor
// the making of its consumer, which has a bound of its own.
//
// Across a link the silence was counted from the last message heard, or from
// before the consumer was made. The second name's metadata takes two seconds
// to cross the link, so its pull is judged on the way, and the link is not
// metered, so time alone judges it.
func TestAListingsStallCountsOnlyItsWaitForAName(t *testing.T) {
	t.Parallel()
	const (
		stall = 5 * natsobj.QuietWait
		// rate is the link's, four times the floor: the metadata crosses in
		// two seconds, and what the case sets up first in a few.
		rate = 4 * floorRate
	)
	pause := func() {
		time.Sleep(stall + natsobj.QuietWait) //fixedwait:simulated a visitor, or a broker making the consumer, slower than the stall
	}
	for _, c := range []struct {
		name          string
		across        bool
		visit, making func()
	}{
		{"a_slow_visitor_on_a_member", false, pause, func() {}},
		{"a_slow_visitor_across_a_link", true, pause, func() {}},
		{"a_slow_making_across_a_link", true, func() {}, pause},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var member, reader jetstream.JetStream
			cfg := natsobj.Config{MaxBytes: testCeiling, Replicas: 1}
			if c.across {
				link := kvtest.SlowLeaf(t, rate)
				member, reader, cfg = client(t, link.MemberBroker), client(t, link.LeafBroker), acrossLink()
			} else {
				member = memberClient(t)
				reader = member
			}
			open(t, member)
			b := openWith(t, reader, cfg)
			want := []string{"first", "second"}
			for _, name := range want {
				if _, err := member.Publish(t.Context(), natsobj.MetaSubject(name),
					fmt.Appendf(nil, `{"name":%q,"bucket":%q,"description":%q}`, name, natsobj.Bucket,
						base64.StdEncoding.EncodeToString(randomBytes(t, int(rate*3/2))))); err != nil {
					t.Fatal(err)
				}
			}
			natsobj.SetStall(b, stall)
			if c.across {
				// ONE NAME A PULL, so the second is asked for once the
				// visitor has returned.
				one, err := jsapi.NewWindow(natsobj.ListedName)
				if err != nil {
					t.Fatal(err)
				}
				natsobj.SetWindow(b, one)
			}
			natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
				return &slowMakingStream{Stream: s, making: c.making}
			})
			var names []string
			if err := b.List(deadline(t), func(info objstore.Info) error {
				names = append(names, info.Name)
				if len(names) == 1 {
					c.visit()
				}
				return nil
			}); err != nil {
				t.Fatalf("a listing ended after %q for time it did not wait: %v", names, err)
			}
			if !slices.Equal(names, want) {
				t.Fatalf("the listing named %q, want %q", names, want)
			}
		})
	}
}

// slowMakingStream makes each consumer once making has returned.
type slowMakingStream struct {
	jetstream.Stream
	making func()
}

func (s *slowMakingStream) CreateConsumer(ctx context.Context, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	s.making()
	return s.Stream.CreateConsumer(ctx, cfg)
}
