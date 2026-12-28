package jetstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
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
	q.copies.of = map[string]copiesSaid{stream: {copies: copies, at: time.Now()}}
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

// NO SIDE WITHOUT MOST OF THE MEMBERS ACKNOWLEDGES A WRITE THAT COUNTS: two of five that are cut off
// together can hold two of a stream's three copies, and two of four as well.
//
// Mutations: more than one copy enough; half of an even number of members taken for less.
func TestNoMinorityAcknowledgesAWriteThatCounts(t *testing.T) {
	t.Parallel()
	for members, counts := range map[int]map[int]bool{
		1: {1: true},
		2: {1: false, 2: true},
		3: {1: false, 2: true, 3: true},
		4: {1: false, 3: false},
		5: {1: false, 3: false, 5: true},
		7: {1: false, 3: false, 5: false, 7: true},
	} {
		for copies, want := range counts {
			known := &streamCopies{voters: members, of: map[string]copiesSaid{"S": {copies: copies}}}
			if got := known.prove("S"); got != want {
				t.Errorf("a write that %d copies on %d members acknowledged proves its link: %v, want %v", copies, members, got, want)
			}
		}
	}
}

// A NODE THAT IS NO MEMBER KNOWS AS MANY AS ITS STREAMS ARE KEPT ON, and takes a broker that it knows less
// of for one of three: a stream with one copy says nothing of it.
//
// Mutations: the servers not counted; no fewest number.
func TestASatelliteCountsTheMembersItsStreamsAreOn(t *testing.T) {
	t.Parallel()
	of := func(copies int, on ...string) copiesSaid { return copiesSaid{copies: copies, on: on} }
	for name, c := range map[string]struct {
		known *streamCopies
		want  bool
	}{
		"one copy on the only member it knows": {&streamCopies{of: map[string]copiesSaid{"S": of(1, "a")}}, false},
		"three copies on three":                {&streamCopies{of: map[string]copiesSaid{"S": of(3, "a", "b", "c"), "T": of(1, "b")}}, true},
		"three copies, others on two more": {&streamCopies{of: map[string]copiesSaid{
			"S": of(3, "a", "b", "c"), "T": of(3, "c", "d", "e")}}, false},
		"a member goes by its own server": {&streamCopies{voters: 5, of: map[string]copiesSaid{"S": of(3, "a", "b", "c")}}, false},
	} {
		if got := c.known.prove("S"); got != c.want {
			t.Errorf("%s: a write proves its link: %v, want %v", name, got, c.want)
		}
	}
}

// A NODE'S OWN SERVER SAYS HOW MANY MEMBERS IT COUNTS, and none where it is no member: a satellite's
// server knows of no other's.
//
// Mutations: the server not asked; a satellite's taken for a member that is alone.
func TestAMemberKnowsHowManyItsServerCounts(t *testing.T) {
	t.Parallel()
	f := newPathFleet(t)
	member := clientOf(t, f.member)
	member.ProveDataPath()
	until(t, "the members counted", func() bool {
		member.copies.mu.Lock()
		defer member.copies.mu.Unlock()
		return member.copies.voters == 1
	})
	if got := f.q.embedded.voters(); got != 0 {
		t.Errorf("a satellite's own server counts %d members, want none", got)
	}
}

// AN ACKNOWLEDGEMENT OF A MESSAGE THAT WAS THERE ALREADY PROVES NOTHING: a leader that was just cut off
// gives it out of its own memory.
//
// Mutation: a duplicate counted.
func TestADuplicatesAcknowledgementProvesNothing(t *testing.T) {
	t.Parallel()
	q := newPathFleet(t).q
	path := refusedPath(t, q)
	keeps(q, "WRITTEN", 3)
	write := func(js jetstream.JetStream) *jetstream.PubAck {
		t.Helper()
		ack, err := js.Publish(t.Context(), "written.once", nil, jetstream.WithMsgID("same"))
		if err != nil {
			t.Fatalf("write to the stream: %v", err)
		}
		return ack
	}
	write(q.js) // On the client underneath, which proves nothing.
	if ack := write(q.DataWrites(q.js)); !ack.Duplicate {
		t.Fatalf("premise: the second write is acknowledged as %+v, want a duplicate", ack)
	}
	if err := path(); !errors.Is(err, ErrDataPathUnproven) {
		t.Errorf("after a duplicate's acknowledgement the data path reads %v, want it unproven", err)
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
		q.copies.of["KV_kinds"] = copiesSaid{copies: 3, at: time.Now()}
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
// Mutations: read once for good; forgotten on a refusal; asked again at once; a deleted stream kept.
func TestAStreamsCopiesAreWhatItsLeaderSays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var c streamCopies
		copies, refused, asked := map[string]int{"S": 3}, error(nil), 0
		read := func(stream string) (copiesSaid, error) {
			asked++
			if n := copies[stream]; n > 0 || refused != nil {
				return copiesSaid{copies: n}, refused
			}
			return copiesSaid{}, jetstream.ErrStreamNotFound
		}
		want := func(when string, proves bool, times int) {
			t.Helper()
			if got := c.prove("S"); got != proves || asked != times {
				t.Errorf("%s: a write proves its link %v after %d readings, want %v after %d", when, got, asked, proves, times)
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
		c.learn(read)
		want("asked again in vain", true, 2)
		refused, copies["S"] = nil, 1
		time.Sleep(copiesAskAgain)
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

// FEWER COPIES ARE GONE BY AS SOON AS THE WHOLE FLEET HAS THEM SET: a node that is cut off reads nothing more, and the
// one copy left may be its own. What it read before stands until each stream was read again, which nobody can while the
// list of streams answers nobody, but never for more than was set meanwhile; and one that hears no more of what is set
// proves nothing.
//
// Mutations: go by what was read alone; forget it at a change; take back with what is set the bound it gave; read nothing
// again; go by a word of long ago.
func TestFewerCopiesAreGoneByAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var c streamCopies
		has, asked := 3, 0
		read := func(string) (copiesSaid, error) {
			asked++
			return copiesSaid{copies: has}, nil
		}
		want := func(when string, proves bool, times int) {
			t.Helper()
			if got := c.prove("S"); got != proves || asked != times {
				t.Errorf("%s: a write proves its link %v after %d readings, want %v after %d", when, got, asked, proves, times)
			}
		}
		c.goBy(0)
		c.prove("S")
		c.learn(read)
		want("three copies", true, 1)
		c.goBy(0)
		c.learn(read)
		want("nothing set, as before", true, 1)
		c.goBy(1)
		want("one set, and nothing read since", false, 1)
		c.learn(read)
		want("one set, and three there still", false, 2)
		c.goBy(0)
		want("taken back, and nothing read since", false, 2)
		c.learn(read)
		want("taken back, with three there", true, 3)
		c.goBy(5)
		want("five set, and nothing read since", true, 3)
		time.Sleep(copiesHeardFor)
		want("no word for long", false, 3)
		c.goBy(5)
		want("the same word again", true, 3)
	})
}

// STREAMS THAT NOBODY ANSWERS FOR KEEP THE OTHERS' NUMBERS UNREAD ONLY ONCE EACH, though they are so
// many that the first is due again before the last was tried.
//
// Mutations: a vain asking not noted; the streams asked about by name alone.
func TestAStreamNobodyAnswersForWaitsItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, silent := streamCopies{of: map[string]copiesSaid{}}, []string{}
		for i := range 30 {
			stream := fmt.Sprintf("S%02d", i)
			c.of[stream] = copiesSaid{}
			if i < 14 {
				silent = append(silent, stream)
			}
		}
		var asked []string
		read := func(stream string) (copiesSaid, error) {
			if slices.Contains(silent, stream) {
				asked = append(asked, stream)
				time.Sleep(dataPathBound)
				return copiesSaid{}, nats.ErrTimeout
			}
			return copiesSaid{copies: 3}, nil
		}
		for range len(silent) + 1 {
			c.learn(read)
		}
		for stream, said := range c.of {
			if known := said.copies == 3; known == slices.Contains(silent, stream) {
				t.Errorf("after %d readings the copies of %s are known: %v", len(silent)+1, stream, known)
			}
		}
		if want := append(slices.Clone(silent), silent[0]); !slices.Equal(asked, want) {
			t.Errorf("asked in vain about %q, want %q: each once, and the first again a minute later", asked, want)
		}
	})
}

// A READING THAT NOBODY ANSWERS HOLDS NO PROBE UP, so a link that dies meanwhile is refused as soon as
// any: a probe goes out every five seconds, and there is one reading at a time.
//
// Mutations: the reading run in the probe's own turn; one more begun with each probe.
func TestAReadingHoldsNoProbeUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var last time.Time
		var longest time.Duration
		readings, most := 0, 0
		d := startDataPath(dataPathTiming{every: dataPathProbeEvery, bound: dataPathBound, notAvailable: time.Hour, cap: time.Hour,
			probe: func(context.Context) error {
				mu.Lock()
				defer mu.Unlock()
				if !last.IsZero() {
					longest = max(longest, time.Since(last))
				}
				last = time.Now()
				return nil
			},
			after: func(ctx context.Context) {
				mu.Lock()
				readings++
				most = max(most, readings)
				mu.Unlock()
				select {
				case <-ctx.Done():
				case <-time.After(3 * dataPathProbeEvery):
				}
				mu.Lock()
				readings--
				mu.Unlock()
			}}, func() error { return nil }, nil, slog.New(slog.DiscardHandler), time.Now())
		time.Sleep(20 * dataPathProbeEvery)
		d.stop()
		mu.Lock()
		defer mu.Unlock()
		if longest != dataPathProbeEvery || most != 1 || readings != 0 {
			t.Errorf("%v between two probes at most, %d readings at once and %d left at the end, want %v, one and none",
				longest, most, readings, dataPathProbeEvery)
		}
	})
}

// AN ANSWERED PROBE HAS IT READ: from the stream itself, whatever the node's
// own configuration says.
//
// Mutation: nothing read after a probe.
func TestAnAnsweredProbeReadsTheCopies(t *testing.T) {
	t.Parallel()
	f := newPathFleet(t)
	q := f.q
	if _, err := q.js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "WRITTEN", Subjects: []string{"written.>"}}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	q.ProveDataPath()
	written(t, q.DataWrites(q.js))
	until(t, "the stream's copies read", func() bool {
		q.copies.mu.Lock()
		defer q.copies.mu.Unlock()
		said := q.copies.of["WRITTEN"]
		return said.copies == 1 && slices.Equal(said.on, []string{f.member.embedded.ns.Name()})
	})
}
