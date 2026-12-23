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
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A BUCKET THE BROKER CANNOT READ WHOLE IS NOT LISTED SHORT, whichever of its
// files is the unreadable one: the listing fails, and a pass over the
// unfinished uploads with it, rather than hand the collector the pieces of
// finished objects to abandon.
//
// The broker says nothing of such a file. It answers a read of the newest
// metadata "no message found", or makes the listing's consumer at the stream's
// end, or steps over the name and goes on counting it as still to come. The
// file is one that opens and fails every read, as a bad disk's does.
//
// Mutation: drop [natsobj.Backend]'s look at what a listing left out, and this
// goes red; believe the leader's "no message found" for a name left out, and
// "every_file" does.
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
	if !strings.Contains(err.Error(), "the broker left out") {
		t.Fatalf("a listing with uploads arriving ended %v, want it to name an object left out", err)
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

// A NAME A LISTING WAS NOT HANDED IS ASKED ABOUT, and only one the leader
// still holds as it was fails the listing: one deleted meanwhile is gone, and
// one put again meanwhile is listed as it is now. The bucket is written while
// it is listed, so either of those failing it would fail ordinary passes. And
// one put meanwhile never makes up for one left out, though the listing is then
// handed as many names as the leader held before it.
//
// The consumer is an [omittingStream]'s, which leaves "asked" out and says
// nothing about it. What a case writes meanwhile is written once the listing
// has counted the names and before its consumer is made.
//
// Mutation: count every name handed over, not only those stored by the count,
// and "another_put_meanwhile" passes a listing short of "asked".
func TestANameAListingWasNotHandedIsAskedAbout(t *testing.T) {
	t.Parallel()
	put := func(ctx context.Context, b *natsobj.Backend, name, body string) error {
		return b.Put(ctx, name, strings.NewReader(body), objstore.PutMeta{})
	}
	for _, c := range []struct {
		name string
		// meanwhile is what is written while the listing runs.
		meanwhile func(ctx context.Context, b *natsobj.Backend) error
		// want is what the listing names, nil where it must fail.
		want map[string]int64
	}{
		{"held_as_it_was", func(context.Context, *natsobj.Backend) error { return nil }, nil},
		{"another_put_meanwhile", func(ctx context.Context, b *natsobj.Backend) error {
			return put(ctx, b, "new", "new")
		}, nil},
		{"deleted_meanwhile", func(ctx context.Context, b *natsobj.Backend) error {
			return b.Delete(ctx, "asked")
		}, map[string]int64{"first": 1, "last": 1}},
		{"put_again_meanwhile", func(ctx context.Context, b *natsobj.Backend) error {
			return put(ctx, b, "asked", "again")
		}, map[string]int64{"first": 1, "asked": 5, "last": 1}},
		{"deleted_and_another_put_meanwhile", func(ctx context.Context, b *natsobj.Backend) error {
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
				return &omittingStream{Stream: s, subject: natsobj.MetaSubject("asked"),
					meanwhile: func(ctx context.Context) error { return c.meanwhile(ctx, writer) }}
			})
			got := map[string]int64{}
			err := b.List(deadline(t), func(info objstore.Info) error {
				got[info.Name] = info.Size
				return nil
			})
			switch {
			case c.want == nil && err == nil:
				t.Fatalf("a listing left out a name the leader holds, and passed naming %v", got)
			case c.want == nil && !strings.Contains(err.Error(), "asked"):
				t.Fatalf("a listing left out a name the leader holds, and failed without naming it: %v", err)
			case c.want != nil && err != nil:
				t.Fatalf("a listing failed for what was written while it ran: %v", err)
			case c.want != nil && fmt.Sprint(got) != fmt.Sprint(c.want):
				t.Fatalf("a listing named %v, want %v", got, c.want)
			}
		})
	}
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
// meanwhile before it makes the one ordered consumer it is asked for, and
// leaves the message on subject out of what that hands over, uncounted: each
// message before it says one fewer follows.
type omittingStream struct {
	jetstream.Stream
	subject   string
	meanwhile func(context.Context) error
}

func (s *omittingStream) OrderedConsumer(ctx context.Context, cfg jetstream.OrderedConsumerConfig) (jetstream.Consumer, error) {
	if err := s.meanwhile(ctx); err != nil {
		return nil, fmt.Errorf("meanwhile: %w", err)
	}
	left, err := s.Stream.GetLastMsgForSubject(ctx, s.subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		left, err = &jetstream.RawStreamMsg{}, nil
	}
	if err != nil {
		return nil, err
	}
	cons, err := s.Stream.OrderedConsumer(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &omittingConsumer{Consumer: cons, left: left.Sequence}, nil
}

type omittingConsumer struct {
	jetstream.Consumer
	left uint64
}

func (c *omittingConsumer) Messages(opts ...jetstream.PullMessagesOpt) (jetstream.MessagesContext, error) {
	msgs, err := c.Consumer.Messages(opts...)
	if err != nil {
		return nil, err
	}
	return &omittingMessages{MessagesContext: msgs, left: c.left}, nil
}

type omittingMessages struct {
	jetstream.MessagesContext
	left uint64
}

func (m *omittingMessages) Next(opts ...jetstream.NextOpt) (jetstream.Msg, error) {
	for {
		msg, err := m.MessagesContext.Next(opts...)
		if err != nil {
			return nil, err
		}
		meta, err := msg.Metadata()
		if err != nil {
			return nil, err
		}
		switch seq := meta.Sequence.Stream; {
		case seq == m.left:
			continue
		case seq < m.left:
			return oneFewer{Msg: msg}, nil
		}
		return msg, nil
	}
}

// oneFewer is a message that says one fewer follows it than does.
type oneFewer struct{ jetstream.Msg }

func (m oneFewer) Metadata() (*jetstream.MsgMetadata, error) {
	meta, err := m.Msg.Metadata()
	if err != nil {
		return nil, err
	}
	fewer := *meta
	fewer.NumPending--
	return &fewer, nil
}

// A LISTING WAITS FOR A NAME NO LONGER THAN ITS STALL. A broker that cannot
// read a name's metadata steps over it and goes on counting it as still to
// come, so a listing with no bound of its own waited for ever, holding the
// collector's pass. The consumer is a [skippingStream]'s that hears nothing
// after the first name, which said another follows it.
func TestAListingWaitsForANameNoLongerThanItsStall(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	for _, name := range []string{"first", "never handed over"} {
		if err := b.Put(t.Context(), name, strings.NewReader("x"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	natsobj.SwapStream(b, func(s jetstream.Stream) jetstream.Stream {
		return &skippingStream{Stream: s, after: 1, forever: true}
	})
	natsobj.SetStall(b, 2*natsobj.QuietWait)
	ctx := deadline(t)
	var names []string
	err := b.List(ctx, func(info objstore.Info) error {
		names = append(names, info.Name)
		return nil
	})
	if err == nil || ctx.Err() != nil {
		t.Fatalf("a listing whose next name never came = %v naming %q, its caller's deadline %v; "+
			"want it ended by its own stall", err, names, ctx.Err())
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
