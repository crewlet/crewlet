package natsobj_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
)

// A READ THAT MEETS A STREAM WITH NO LEADER WAITS THE ELECTION OUT inside its
// caller's deadline, on every path that asks the broker something only a
// leader answers: a member that knows its group is leaderless answers 503,
// err_code 10008, which is an election under way and not the read's answer
// (crewlet/crewlet#2096, where a git read failed on it mid-election).
//
// Each case holds the first request on its path, has the broker's member answer
// it leaderless, and lets the rest through: the read must ask again and finish.
//
// Mutant: natsobj's reads return the first leaderless answer (no
// ThroughElection) — every case fails on the 10008.
func TestAReadWaitsOutAStreamWithNoLeader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, subject string
		read          func(context.Context, *natsobj.Backend, string) error
	}{
		{name: "a stat's metadata read", subject: jsapitest.MsgGet(natsobj.Stream), read: stat},
		{name: "a get's consumer", subject: jsapitest.ConsumerCreate(natsobj.Stream), read: get},
		{name: "a listing's read of the bucket's size", subject: jsapitest.StreamInfo(natsobj.Stream),
			read: list},
		{name: "a usage reading", subject: jsapitest.StreamInfo(natsobj.Stream), read: usage},
		{name: "the sweep's piece listing", subject: jsapitest.StreamInfo(natsobj.Stream), read: pending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, b, name := accountBucket(t)
			ctx := deadline(t)
			held := jsapitest.Hold(t, srv, tc.subject)
			done := make(chan error, 1)
			go func() { done <- tc.read(ctx, b, name) }()
			first, err := held.Next(ctx)
			if err != nil {
				t.Fatalf("the read never asked: %v", err)
			}
			held.Release()
			if err := first.Leaderless(); err != nil {
				t.Fatalf("answer the read leaderless: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatalf("a read whose first answer was a stream with no leader failed rather "+
					"than asking again once the election could have ended: %v", err)
			}
		})
	}
}

// AN INFO A MEMBER ANSWERS FROM ITS OWN COPY IS WAITED OUT TOO, on every path
// that asks one: while its group elects, a member asked what the stream holds
// refuses nothing and names no leader. Taken, its copy leaves out what it had not
// applied; refused at once, the listing failed and the sweep skipped its round.
//
// Each case has a member answer the first request of one kind so, from a copy
// that holds nothing, and passes every other on: the read must ask again and
// answer what the leader holds.
//
// Mutant: [jsapi.LeaderlessInfo] without its code: every page's case fails on the
// first answer; [natsobj.Backend]'s info taken as it comes: its cases answer the copy.
func TestAReadWaitsOutAMemberAnsweringFromItsOwnCopy(t *testing.T) {
	t.Parallel()
	whole := func(server.JSApiStreamInfoRequest) bool { return true }
	page := func(filter string, names bool) func(server.JSApiStreamInfoRequest) bool {
		return func(req server.JSApiStreamInfoRequest) bool {
			return strings.HasPrefix(req.SubjectsFilter, filter) && names == (req.Offset == 0)
		}
	}
	pieces, metadata := strings.TrimSuffix(natsobj.PieceSubject("x"), "x"), natsobj.MetaSubject("")
	for _, tc := range []struct {
		name  string
		alone func(server.JSApiStreamInfoRequest) bool
		read  func(context.Context, *natsobj.Backend, string, string) error
	}{
		{"a usage reading", whole, func(ctx context.Context, b *natsobj.Backend, _, _ string) error {
			usage, err := b.Usage(ctx)
			if err == nil && usage.Bytes == 0 {
				return errors.New("a bucket holding an object uses no bytes")
			}
			return err
		}},
		{"the bucket's clock", whole, func(ctx context.Context, b *natsobj.Backend, _, _ string) error {
			at, err := b.Clock(ctx)
			if err == nil && at.Equal(jsapitest.OwnClock) {
				return errors.New("the bucket's clock is that member's own")
			}
			return err
		}},
		{"a listing's count of its names", page(metadata, false),
			func(ctx context.Context, b *natsobj.Backend, name, _ string) error { return list(ctx, b, name) }},
		{"the sweep's read of who leads", whole, left},
		{"the sweep's piece listing", page(pieces, true), left},
		{"the sweep's count of the names", page(metadata, false), left},
		{"the sweep's read of the names", page(metadata, true), left},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, b, name := accountBucket(t)
			upload := unfinished(t, b).ID
			ctx := deadline(t)
			alone := answerAlone(t, srv, tc.alone)
			if err := tc.read(ctx, b, name, upload); err != nil {
				t.Errorf("a read whose first answer was a member's own copy failed rather than "+
					"asking again once the election could have ended: %v", err)
			}
			if !alone.Load() {
				t.Error("the read asked no info of the kind the case answers from a member's own copy")
			}
		})
	}
}

// answerAlone has a member answer the first info of the bucket's stream that
// first says from its own copy, and the stream's leader every other, until the
// case ends. It answers whether one has been.
func answerAlone(t *testing.T, srv *server.Server, first func(server.JSApiStreamInfoRequest) bool) *atomic.Bool {
	t.Helper()
	held := jsapitest.Hold(t, srv, jsapitest.StreamInfo(natsobj.Stream))
	ctx, stop := context.WithCancel(t.Context())
	var answering sync.WaitGroup
	t.Cleanup(func() { stop(); answering.Wait() })
	alone := &atomic.Bool{}
	answering.Go(func() {
		for {
			r, err := held.Next(ctx)
			if err != nil {
				return
			}
			var req server.JSApiStreamInfoRequest
			if body := r.Request(); len(body) > 0 {
				if err := json.Unmarshal(body, &req); err != nil {
					t.Errorf("the read asked %q: %v", body, err)
				}
			}
			answer := r.Pass
			if first(req) && alone.CompareAndSwap(false, true) {
				answer = r.OwnCopy
			}
			if err := answer(); err != nil {
				t.Errorf("answer the read: %v", err)
			}
		}
	})
	return alone
}

// left is the pass over the unfinished uploads, which must answer upload alone.
func left(ctx context.Context, b *natsobj.Backend, _, upload string) error {
	var ids []string
	err := b.Pending(ctx, func(p objstore.Pending) error {
		ids = append(ids, p.ID)
		return nil
	})
	if err == nil && (len(ids) != 1 || ids[0] != upload) {
		return fmt.Errorf("the pass answered the uploads %q, want %q alone", ids, upload)
	}
	return err
}

// A READ WHOSE DEADLINE ENDS WHILE ITS STREAM HAS NO LEADER FAILS SAYING SO:
// still bounded by its caller, and naming the stream, so whoever reads the
// error knows it was an election rather than the object.
//
// Mutant: the wait ends without [jsprovision.NoLeader] (the last answer handed
// up) — the error names no stream without a leader.
func TestAReadWhoseDeadlineEndsWhileItsStreamHasNoLeaderSaysSo(t *testing.T) {
	t.Parallel()
	srv, b, name := accountBucket(t)
	held := jsapitest.Hold(t, srv, jsapitest.MsgGet(natsobj.Stream))
	answering, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		for {
			r, err := held.Next(answering)
			if err != nil {
				return
			}
			if err := r.Leaderless(); err != nil {
				t.Errorf("answer the read leaderless: %v", err)
				return
			}
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err := b.Stat(ctx, name)
	want := fmt.Sprintf("the %s stream had no leader", natsobj.Stream)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("a stat whose stream had no leader until its deadline answered %v, want an "+
			"error saying %q", err, want)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the error %v is not its deadline's, so a caller cannot tell it from the "+
			"object's own answer", err)
	}
	if held.Count() < 2 {
		t.Errorf("the stat asked %d times, want it asked again while it waited", held.Count())
	}
}

// ONLY A GROUP WITH NO LEADER IS WAITED OUT: a stream the broker answers is
// not there is that answer, at once, since no election brings it back.
//
// Mutant: every 503 waited out, the stream's absence among them — the stat
// asks again until its deadline.
func TestAReadOfAStreamThatIsNotThereFailsAtOnce(t *testing.T) {
	t.Parallel()
	srv, b, name := accountBucket(t)
	held := jsapitest.Hold(t, srv, jsapitest.MsgGet(natsobj.Stream))
	ctx := deadline(t)
	done := make(chan error, 1)
	go func() { done <- stat(ctx, b, name) }()
	first, err := held.Next(ctx)
	if err != nil {
		t.Fatalf("the stat never asked: %v", err)
	}
	if err := first.Refuse(server.NewJSStreamNotFoundError()); err != nil {
		t.Fatalf("answer the stat not found: %v", err)
	}
	err = <-done
	if err == nil || strings.Contains(err.Error(), "had no leader") {
		t.Fatalf("a stat answered that its stream is not there = %v, want that answer", err)
	}
	if n := held.Count(); n != 1 {
		t.Errorf("the stat asked %d times, want once: no wait brings a stream back", n)
	}
}

// A READ WHOSE CONSUMER'S CREATE A MEMBER DROPS ASKS FOR ANOTHER inside a
// write's term, never waiting the first out: a member that is leaving, or that
// does not lead the metadata group, drops the create without a word, and the
// reply never comes. The broker here has no peers and is asked as one with peers
// is.
//
// Mutant: the create asked as a metadata write is — the get fails at its
// deadline.
func TestAReadWhoseConsumerCreateWasDroppedAsksAgain(t *testing.T) {
	t.Parallel()
	srv, _, name := accountBucket(t)
	nc, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	client, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	b, err := natsobj.OpenAt(t.Context(), client, natsobj.Config{MaxBytes: testCeiling, Replicas: 1},
		jsprovision.Clustered(true).Timing())
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	dropped := jsapitest.DropFirst(t, srv, jsapitest.ConsumerCreate(natsobj.Stream), 1)
	ctx, cancel := context.WithTimeout(t.Context(), jsprovision.AskTerm(true)-jsprovision.ReadTerm)
	defer cancel()
	if err := get(ctx, b, name); err != nil {
		t.Fatalf("a get whose consumer's first create was dropped failed rather than asking "+
			"again: %v", err)
	}
	if n := dropped.Count(); n != 1 {
		t.Errorf("the broker dropped %d creates, want the 1 the case staged", n)
	}
}

// A GET GIVES UP EVERY CONSUMER IT ASKED FOR, the one it read and one nobody
// answered for, each by the name its create carried: its own member's client numbers
// the consumer it makes, and a link's does not. And each says whose it is.
//
// Mutation: give up only a consumer that was made, or a member's by the name without
// its number, or a link's by the one with it, and the lost one is not.
func TestAGetGivesUpEveryConsumerItAskedFor(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]natsobj.Config{
		"on its own member": {MaxBytes: testCeiling, Replicas: 1},
		"across a link": {MaxBytes: testCeiling, Replicas: 1, AcrossLink: true,
			Window: jsapi.NewLinkWindow()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _, object := accountBucket(t)
			nc, err := nats.Connect("", nats.InProcessServer(srv))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(nc.Close)
			api := jsapi.Account().For("object.node", "object-process")
			client, err := api.Client(nc)
			if err != nil {
				t.Fatal(err)
			}
			b, err := natsobj.OpenAt(t.Context(), client, cfg, jsprovision.Clustered(true).Timing())
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate(natsobj.Stream))
			removals := jsapitest.Hold(t, srv, jsapitest.ConsumerDelete(natsobj.Stream))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- get(ctx, b, object) }()
			lost, err := creates.Next(ctx)
			if err != nil {
				t.Fatalf("the get never asked for a consumer: %v", err)
			}
			again, err := creates.Next(ctx)
			if err != nil {
				t.Fatalf("a get whose consumer nobody answered for asked for no other: %v", err)
			}
			if whose := api.OwnConsumer("object", ""); !strings.HasPrefix(lost.Consumer(), whose) {
				t.Errorf("the get asked for the consumer %q, want one of its own under %q", lost.Consumer(), whose)
			}
			if err := again.Pass(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Errorf("the get given its second consumer = %v", err)
			}
			if err := removals.GivenUp(ctx, lost, again); err != nil {
				t.Errorf("the get is over: %v", err)
			}
		})
	}
}

// A GET IS DONE ONCE IT HAS ITS OBJECT, not once the broker has said its consumer
// is gone: the removal is a request to the metadata leader, and one lost with a
// member that left would hold a download that had every byte.
//
// Mutant: the removal asked for and waited on — the get is still closing when it
// is asked for and unanswered.
func TestAGetDoesNotWaitForItsConsumersRemoval(t *testing.T) {
	t.Parallel()
	srv, b, name := accountBucket(t)
	removals := jsapitest.Hold(t, srv, jsapitest.ConsumerDelete(natsobj.Stream))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- get(ctx, b, name) }()
	if _, err := removals.Next(ctx); err != nil {
		t.Fatalf("the get never had its consumer removed: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the get = %v", err)
		}
	case <-time.After(jsprovision.ReadTerm * 5): //fixedwait:liveness
		t.Error("the get has its object and still waits for its consumer's removal")
	}
}

func stat(ctx context.Context, b *natsobj.Backend, name string) error {
	_, err := b.Stat(ctx, name)
	return err
}

func get(ctx context.Context, b *natsobj.Backend, name string) error {
	rc, err := b.Get(ctx, name, 0, -1)
	if err != nil {
		return err
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err == nil && string(body) != "held" {
		return fmt.Errorf("read %q, want %q", body, "held")
	}
	return err
}

func list(ctx context.Context, b *natsobj.Backend, name string) error {
	var names []string
	err := b.List(ctx, func(info objstore.Info) error {
		names = append(names, info.Name)
		return nil
	})
	if err == nil && (len(names) != 1 || names[0] != name) {
		return fmt.Errorf("listed %q, want %q alone", names, name)
	}
	return err
}

func usage(ctx context.Context, b *natsobj.Backend, _ string) error {
	_, err := b.Usage(ctx)
	return err
}

func pending(ctx context.Context, b *natsobj.Backend, _ string) error {
	return b.Pending(ctx, func(p objstore.Pending) error {
		return fmt.Errorf("the one put finished, and %s is pending", p.ID)
	})
}
