package jetstream

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// refusedPath is q's data path, whose one probe was answered "not available", as every member's is
// while one of them no longer writes its list of streams; and a stream to write to.
func refusedPath(t *testing.T, q *Queue) func() error {
	t.Helper()
	if _, err := q.js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "WRITTEN", Subjects: []string{"written.>"}}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	q.pathTiming = dataPathTiming{every: time.Hour, bound: time.Hour, notAvailable: time.Nanosecond, cap: time.Hour,
		probe: func(context.Context) error { return refusal }}
	path := q.ProveDataPath()
	until(t, "the path refused", func() bool { return errors.Is(path(), ErrDataPathUnproven) })
	return path
}

// keeps has q know how many copies stream keeps, as its leader would have said.
func keeps(q *Queue, stream string, copies int) {
	q.copies.mu.Lock()
	defer q.copies.mu.Unlock()
	q.copies.of = map[string]copiesSaid{stream: {copies, time.Now()}}
}

func written(t *testing.T, js jetstream.JetStream) {
	t.Helper()
	if _, err := js.PublishMsg(t.Context(), &nats.Msg{Subject: "written.once"}); err != nil {
		t.Fatalf("write to the stream: %v", err)
	}
}

func clientOn(t *testing.T, q *Queue, nc *nats.Conn) jetstream.JetStream {
	t.Helper()
	js, err := q.cfg.API().Client(nc)
	if err != nil {
		t.Fatalf("a client: %v", err)
	}
	return js
}

// AN ACKNOWLEDGED WRITE PROVES THE LINK IT CROSSED AND NO OTHER, though the probe hears "not
// available": a leaf's lease link may land on a member that is well while its data link is on one cut
// off from its peers, so a lease written says nothing of the data path. On a member both
// connections end in its own server.
//
// Mutations: no write proves anything; a lease write proves a leaf's data path; none proves a
// member's.
func TestAnAcknowledgedWriteProvesTheLinkItCrossed(t *testing.T) {
	t.Parallel()
	f := newPathFleet(t)
	t.Run("a leaf", func(t *testing.T) {
		q := f.q
		path, leases := refusedPath(t, q), clientOn(t, q, leasesOf(t, q))
		keeps(q, "WRITTEN", 3)
		written(t, q.LeaseWrites(leases))
		if err := path(); !errors.Is(err, ErrDataPathUnproven) {
			t.Errorf("after a write over the lease link the data path reads %v, want it unproven", err)
		}
		if got := q.leaseLinks(); !slices.Equal(got, []*dataPath{q.leasePath}) {
			t.Errorf("a lease write proves %d links, want the lease link alone", len(got))
		}
		written(t, q.DataWrites(q.js))
		if err := path(); err != nil {
			t.Errorf("after a write over the data link the data path reads %v", err)
		}
	})
	t.Run("a member", func(t *testing.T) {
		q := clientOf(t, f.member)
		if err := q.js.DeleteStream(t.Context(), "WRITTEN"); err != nil {
			t.Fatal(err)
		}
		path, leases := refusedPath(t, q), clientOn(t, q, leasesOf(t, q))
		keeps(q, "WRITTEN", 3)
		written(t, q.LeaseWrites(leases))
		if err := path(); err != nil {
			t.Errorf("after a lease written through the member's own server its data path reads %v", err)
		}
	})
}

// refusal is what every probe is answered while a member no longer writes its list of streams.
var refusal = &jetstream.APIError{Code: 503, ErrorCode: 10008}

// A WRITE PROVES NOTHING OF A LINK THAT CAME UP AFTER IT BEGAN, nor one that wasn't acknowledged, nor
// one whose stream isn't known to keep several copies: a member cut off from its peers acknowledges
// that one alone.
//
// Mutations: the proof read once the write has ended; a refused write counted; one copy enough; a
// stream nobody asked about counted.
func TestAWriteProvesOnlyTheLinkItBeganOn(t *testing.T) {
	t.Parallel()
	nothing := func(*dataPath) {}
	for name, c := range map[string]struct {
		copies    int
		meanwhile func(*dataPath)
		answer    error
		proven    bool
	}{
		"acknowledged by most of three":      {3, nothing, nil, true},
		"by most of two":                     {2, nothing, nil, true},
		"by the only copy":                   {1, nothing, nil, false},
		"by a stream not asked about yet":    {0, nothing, nil, false},
		"the link came up anew meanwhile":    {3, func(d *dataPath) { d.restart(d.proven); d.refused = refusal }, nil, false},
		"refused, or without acknowledgment": {3, nothing, refusal, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &dataPath{firstHop: func() error { return nil }, refused: refusal}
			known := &streamCopies{}
			if c.copies > 0 {
				known.of = map[string]copiesSaid{"S": {copies: c.copies}}
			}
			err := proving{links: func() []*dataPath { return []*dataPath{d} }, copies: known}.writes(func() (string, error) {
				c.meanwhile(d)
				return "S", c.answer
			})
			if got := d.refused == nil; got != c.proven || !errors.Is(err, c.answer) {
				t.Errorf("proven %v with %v, want %v with %v", got, err, c.proven, c.answer)
			}
		})
	}
}

// EVERY KIND OF WRITE PROVES THE LINK, a bucket's own among them: an idle satellite's one steady write
// is a Put, and with only the conditional ones counted it gave up its agents all the same.
//
// Mutations: each kind sent on the client underneath.
func TestEveryKindOfWriteProvesTheLink(t *testing.T) {
	t.Parallel()
	q := newPathFleet(t).q
	path := refusedPath(t, q)
	if _, err := q.js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "kinds"}); err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	client := q.DataWrites(q.js)
	bucket, err := client.KeyValue(t.Context(), "kinds")
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	var revision uint64
	for _, kind := range []struct {
		name  string
		write func(context.Context) error
	}{
		{"client.PublishMsg", func(ctx context.Context) error {
			_, err := client.PublishMsg(ctx, &nats.Msg{Subject: "written.once"})
			return err
		}},
		{"client.Publish", func(ctx context.Context) error { _, err := client.Publish(ctx, "written.once", nil); return err }},
		{"bucket.Create", func(ctx context.Context) (err error) { revision, err = bucket.Create(ctx, "a", nil); return err }},
		{"bucket.Update", func(ctx context.Context) error { _, err := bucket.Update(ctx, "a", nil, revision); return err }},
		{"bucket.Put", func(ctx context.Context) error { _, err := bucket.Put(ctx, "a", nil); return err }},
		{"bucket.PutString", func(ctx context.Context) error { _, err := bucket.PutString(ctx, "a", ""); return err }},
		{"bucket.Delete", func(ctx context.Context) error { return bucket.Delete(ctx, "a") }},
		{"bucket.Purge", func(ctx context.Context) error { return bucket.Purge(ctx, "a") }},
	} {
		q.path.mu.Lock()
		q.path.proven, q.path.refused = time.Time{}, refusal
		q.path.mu.Unlock()
		keeps(q, "WRITTEN", 3)
		q.copies.of["KV_kinds"] = copiesSaid{3, time.Now()}
		if err := path(); !errors.Is(err, ErrDataPathUnproven) {
			t.Fatalf("premise: before %s the data path reads %v", kind.name, err)
		}
		if err := kind.write(t.Context()); err != nil {
			t.Fatalf("%s: %v", kind.name, err)
		}
		if err := path(); err != nil {
			t.Errorf("after %s the data path reads %v", kind.name, err)
		}
	}
}

// HOW MANY COPIES A STREAM KEEPS IS WHAT ITS LEADER SAYS, asked for once something was written to it
// and again ten minutes later; what was said last stands while nobody answers, and one that is gone
// is asked for no more.
//
// Mutations: read once for good; forgotten on a refusal; a deleted stream kept.
func TestAStreamsCopiesAreWhatItsLeaderSays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var c streamCopies
		copies, refused, asked := map[string]int{"S": 3}, error(nil), 0
		read := func(stream string) (int, error) {
			asked++
			if n := copies[stream]; n > 0 || refused != nil {
				return n, refused
			}
			return 0, jetstream.ErrStreamNotFound
		}
		want := func(when string, several bool, times int) {
			t.Helper()
			if got := c.several("S"); got != several || asked != times {
				t.Errorf("%s: several %v after %d readings, want %v after %d", when, got, asked, several, times)
			}
		}
		c.learn(read)
		want("before anything was read", false, 0)
		c.learn(read)
		c.learn(read)
		want("read once", true, 1)
		time.Sleep(copiesReadAgain)
		refused = refusal
		c.learn(read)
		want("asked again in vain", true, 2)
		refused, copies["S"] = nil, 1
		c.learn(read)
		want("lowered to one", false, 3)
		time.Sleep(copiesReadAgain)
		delete(copies, "S")
		c.learn(read)
		c.learn(read)
		if asked != 4 || len(c.of) != 0 {
			t.Errorf("a deleted stream was asked for %d times and %v is kept, want 4 and nothing", asked, c.of)
		}
	})
}

// THE PROBE'S GOROUTINE READS IT, once the fleet answered: from the stream itself, whatever the node's
// own configuration says.
//
// Mutation: nothing read after a probe.
func TestAnAnsweredProbeReadsTheCopies(t *testing.T) {
	t.Parallel()
	q := newPathFleet(t).q
	if _, err := q.js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "WRITTEN", Subjects: []string{"written.>"}}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	q.ProveDataPath()
	written(t, q.DataWrites(q.js))
	until(t, "the stream's copies read", func() bool {
		q.copies.mu.Lock()
		defer q.copies.mu.Unlock()
		return q.copies.of["WRITTEN"].copies == 1
	})
}
