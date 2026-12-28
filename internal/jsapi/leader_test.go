package jsapi_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// leaderServer is a broker with no JetStream domain ([jsapitest]'s
// requirement) and one stream, LOG, holding one message on log.a, and a
// leader reader of it through the account's API.
func leaderServer(t *testing.T) (*server.Server, *jsapi.Leader) {
	t.Helper()
	srv, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	return srv, leader
}

// leaderServerFor is [leaderServer]'s broker and a client of its account's
// API built with opts.
func leaderServerFor(t *testing.T, opts ...jetstream.JetStreamOpt) (*server.Server, jetstream.JetStream) {
	t.Helper()
	srv, nc := testBroker(t, "jsapi-leader-test")
	// The account's own API, as [jsapi.Account] builds it — through
	// jetstream.New, which is that API with the client's options.
	js, err := jetstream.New(nc, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if api, err := jsapi.Of(js); err != nil || api != jsapi.Account() {
		t.Fatalf("the case's client speaks %v (%v), want the account's own API", api, err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "LOG", Subjects: []string{"log.>"},
	}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	if _, err := js.Publish(t.Context(), "log.a", []byte("held")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	return srv, js
}

// testBroker is a broker named name with no JetStream domain ([jsapitest]'s
// requirement), in this process and listening nowhere, and a connection to it
// — the one broker every case of this package's own reads stands up.
func testBroker(t *testing.T, name string) (*server.Server, *nats.Conn) {
	t.Helper()
	return testBrokerIn(t, name, brokertest.TempDir(t), "")
}

// testBrokerIn is [testBroker] with its store in dir, which a case that starts it
// again on what it held gives twice, its JetStream serving domain, or none where
// it is empty.
func testBrokerIn(t *testing.T, name, dir, domain string) (*server.Server, *nats.Conn) {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		ServerName:        name,
		JetStream:         true,
		JetStreamDomain:   domain,
		DontListen:        true,
		StoreDir:          dir,
		JetStreamMaxStore: brokertest.StoreMaxBytes,
	})
	if err != nil {
		t.Fatalf("configure the broker: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(30 * time.Second) {
		srv.Shutdown()
		t.Fatal("the broker did not become ready")
	}
	t.Cleanup(func() { stopIdle(srv) })
	nc, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	return srv, nc
}

// stopIdle stops srv, whose connections are closed, once it has taken every request they
// sent. One that is still in its queue as it stops may be taken by a worker that runs only
// then, which finds no JetStream any longer and ends the whole test binary (nats-server
// v2.15.4, server/jetstream_api.go:1074).
func stopIdle(srv *server.Server) {
	for {
		js, err := srv.Jsz(&server.JSzOptions{})
		if err != nil || js.API.Inflight == 0 {
			break // one that a case has stopped already has none
		}
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	srv.Shutdown()
	srv.WaitForShutdown()
}

// A READER THAT HEEDS A REFUSAL IS TOLD OF IT AT ONCE, in words that nothing asks again for, and
// reads as any other where there is none. The one it was made of waits the refusal out still.
//
// Mutation: ask again after the refusal, or change the reader it is made of.
func TestAReaderThatHeedsARefusalIsToldOfIt(t *testing.T) {
	t.Parallel()
	srv, leader := leaderServer(t)
	heeds := leader.Heeding()
	if msg, err := heeds.Last(t.Context(), "log.a"); err != nil || string(msg.Data) != "held" {
		t.Fatalf("a read that nobody refuses = %v, %v", msg, err)
	}
	held := jsapitest.Hold(t, srv, jsapitest.MsgGet("LOG"))
	refuse := func() {
		t.Helper()
		read, err := held.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := read.Leaderless(); err != nil {
			t.Fatal(err)
		}
	}
	answers := make(chan error, 1)
	ask := func(by *jsapi.Leader) {
		go func() {
			_, err := by.Last(t.Context(), "log.a")
			answers <- err
		}()
	}
	ask(heeds)
	refuse()
	if err := <-answers; !errors.Is(err, jsapi.ErrRefused) || jsprovision.Leaderless(err) {
		t.Errorf("a refusal reads as %v, want ErrRefused and nothing to ask again for", err)
	}
	ask(leader)
	refuse()
	read, err := held.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := read.Pass(); err != nil {
		t.Fatal(err)
	}
	if err := <-answers; err != nil {
		t.Errorf("a refusal waited out reads as %v", err)
	}
}

// A LEADER READ A MEMBER DROPS IS ASKED AGAIN.
//
// The broker decides a read when a worker takes it from its API queue, and a
// member that still believes in a leader the group has just lost returns
// without a word: nothing keeps the request to answer later. One request
// waited out its caller's deadline for a reply nobody was going to send — the
// object collector's boot pass lost its read of the files bucket that way, and
// the write fence's floor read is the same request. Asked again after
// the read's term, the second request reaches the leader the first never did.
//
// The context is a few terms long, so a read that never asks again fails it.
func TestALeaderReadAMemberDropsIsAskedAgain(t *testing.T) {
	t.Parallel()
	srv, leader := leaderServer(t)
	held := jsapitest.DropFirst(t, srv, jsapitest.MsgGet("LOG"), 1)

	ctx, cancel := context.WithTimeout(t.Context(), 3*(jsprovision.ReadTerm+jsprovision.ReAsk))
	defer cancel()
	msg, err := leader.Last(ctx, "log.a")
	if err != nil {
		t.Fatalf("a read the broker dropped once was not asked again: %v", err)
	}
	if string(msg.Data) != "held" || msg.Subject != "log.a" {
		t.Errorf("read %q on %s, want \"held\" on log.a", msg.Data, msg.Subject)
	}
	if got := held.Count(); got != 1 {
		t.Errorf("the broker held %d reads, want the 1 it dropped", got)
	}
}

// A LATE ANSWER TO A READ ALREADY ASKED AGAIN IS TAKEN.
//
// A request behind a backed-up API queue is answered late rather than never.
// A request thrown away at its term would have its late reply unheard, and its
// replacement joins the same queue a term behind, so a queue slower than the
// term would take no read at all. So every request stays outstanding while the
// next is sent: here the first is dropped, the second answered only after the
// third has been asked, and the third dropped too.
//
// THE TAP IS THE PROOF that it was the second's: released, the broker hands
// every request on the stream's subject to the tap as well as to the leader,
// and the read must have returned on the second's alone.
func TestALateAnswerToALeaderReadAlreadyAskedAgainIsTaken(t *testing.T) {
	t.Parallel()
	srv, leader := leaderServer(t)
	held := jsapitest.Hold(t, srv, jsapitest.MsgGet("LOG"))
	tap, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tap.Close)
	after, err := tap.SubscribeSync(jsapitest.MsgGet("LOG"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tap.Flush(); err != nil {
		t.Fatal(err)
	}

	type sent struct {
		reply string
		err   error
	}
	answered := make(chan sent, 1)
	go func() {
		ctx := t.Context()
		if _, err := held.Next(ctx); err != nil { // the first, dropped
			answered <- sent{err: err}
			return
		}
		second, err := held.Next(ctx)
		if err != nil {
			answered <- sent{err: err}
			return
		}
		if _, err := held.Next(ctx); err != nil { // the third, dropped
			answered <- sent{err: err}
			return
		}
		held.Release()
		answered <- sent{reply: second.Reply(), err: second.Answer()}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 5*(jsprovision.ReadTerm+jsprovision.ReAsk))
	defer cancel()
	msg, err := leader.Last(ctx, "log.a")
	if err != nil {
		t.Fatalf("a read whose only answer came late, to a request already "+
			"asked again, failed: %v", err)
	}
	if string(msg.Data) != "held" {
		t.Errorf("read %q, want \"held\"", msg.Data)
	}
	second := <-answered
	if second.err != nil {
		t.Fatalf("the case could not answer the second read: %v", second.err)
	}
	if err := tap.Flush(); err != nil {
		t.Fatal(err)
	}
	var reached []string
	for {
		m, err := after.NextMsg(50 * time.Millisecond)
		if errors.Is(err, nats.ErrTimeout) {
			break
		}
		if err != nil {
			t.Fatalf("read the tap: %v", err)
		}
		reached = append(reached, m.Reply)
	}
	if len(reached) != 1 || reached[0] != second.reply {
		t.Errorf("after the release the leader was asked by %q, want only the "+
			"second request's %q: the answer taken was not its late one",
			reached, second.reply)
	}
}

// A READ NOBODY ANSWERS ENDS WITH ITS CALLER, NAMING THE STREAM — every
// request it sent outstanding to the end, and none outliving it.
//
// The caller's deadline falls just short of a fourth request, so the third —
// two terms and two re-asks in — has nearly two seconds to spare, and a timer
// never fires early, so no fourth can be counted.
func TestALeaderReadNobodyAnswersEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	srv, leader := leaderServer(t)
	held := jsapitest.Hold(t, srv, jsapitest.MsgGet("LOG"))

	ctx, cancel := context.WithTimeout(t.Context(),
		3*(jsprovision.ReadTerm+jsprovision.ReAsk)-jsprovision.ReadTerm/10)
	defer cancel()
	_, err := leader.Last(ctx, "log.a")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a read nobody answered returned %v, want its caller's deadline", err)
	}
	if got := held.Count(); got != 3 {
		t.Errorf("the read asked %d times in two terms and two re-asks, want 3", got)
	}
}

// A LEADER READ WHOSE CALLER SET NO DEADLINE ENDS AT ITS CLIENT'S OWN DEFAULT —
// a message read and every page of a listing alike — asked again inside it,
// and never stretched to the lookup ceiling.
//
// Every caller that sets no deadline (a boot's steps, a duty's tick, a
// heartbeat) is sized against the client's DefaultTimeout, and a pod's startup
// window counts each read at it. Hedged, a read asks again inside that bound,
// so a request a member dropped is asked again where the new leader answers
// it, and a broker that never answers costs no longer. The default here is 3.9
// seconds, just short of a third request at four, so each read is asked at
// none and two, and a read held to the thirty-second ceiling is told apart by
// far more than a late timer.
func TestALeaderReadWithNoDeadlineEndsAtItsClientsDefault(t *testing.T) {
	t.Parallel()
	const bound = 3900 * time.Millisecond
	for _, c := range []struct {
		name    string
		subject string
		read    func(context.Context, jetstream.JetStream) error
	}{
		{"a message", jsapitest.MsgGet("LOG"), func(ctx context.Context, js jetstream.JetStream) error {
			l, err := jsapi.NewLeader(js, "LOG")
			if err != nil {
				return err
			}
			_, err = l.Last(ctx, "log.a")
			return err
		}},
		{"a subjects page", jsapitest.StreamInfo("LOG"), func(ctx context.Context, js jetstream.JetStream) error {
			l, err := jsapi.NewLeader(js, "LOG")
			if err != nil {
				return err
			}
			return l.Subjects(ctx, "log.>", func(map[string]uint64) error { return nil })
		}},
		{"a stream names page", jsapitest.StreamNames(), func(ctx context.Context, js jetstream.JetStream) error {
			m, err := jsapi.NewMeta(js)
			if err != nil {
				return err
			}
			return m.StreamNames(ctx, func(string) error { return nil })
		}},
		{"a consumer names page", jsapitest.ConsumerNames("LOG"), func(ctx context.Context, js jetstream.JetStream) error {
			m, err := jsapi.NewMeta(js)
			if err != nil {
				return err
			}
			return m.ConsumerNames(ctx, "LOG", func(string) error { return nil })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, js := leaderServerFor(t, jetstream.WithDefaultTimeout(bound))
			held := jsapitest.Hold(t, srv, c.subject)
			done := make(chan error, 1)
			start := time.Now()
			go func() { done <- c.read(context.Background(), js) }()
			select {
			case err := <-done:
				if !jsprovision.Unanswered(context.Background(), err) {
					t.Errorf("a read nobody answered ended with %v, which its caller "+
						"cannot read as silence", err)
				}
				if took := time.Since(start); took < bound {
					t.Errorf("the read gave up after %v, inside its client's %v", took, bound)
				}
			case <-time.After(jsprovision.LookupBudget / 2):
				t.Fatalf("a read nobody answers was still being asked %v later, past its "+
					"client's %v default (%d requests)", jsprovision.LookupBudget/2, bound,
					held.Count())
			}
			if n := held.Count(); n != 2 {
				t.Errorf("the read was asked %d times inside its client's %v, want 2: at "+
					"none and two seconds", n, bound)
			}
		})
	}
}

// A CARRYING READ WHOSE CALLER SET NO DEADLINE IS GIVEN ITS CROSSING.
//
// The client's own bound is the time the broker takes to answer, with no
// crossing in it. A reader carrying a large reply across a link hears nothing
// until it has crossed, so held to the bound alone it is cut at five seconds
// whatever its term says (a feed's replay of a dead letter's frame sets no
// deadline). Here a piece at a pace that crosses in ten seconds is answered at
// six, past the client's five and inside its term: the read takes the answer.
//
// Mutation: hold a carrying read whose caller set no deadline to the client's
// bound alone, and it fails at five seconds.
func TestACarryingReadWhoseCallerSetNoDeadlineIsGivenItsCrossing(t *testing.T) {
	t.Parallel()
	const piece = 128 << 10
	late := jsapi.RequestTerm + time.Second
	f := fakeBroker(t, fmt.Sprintf(server.JSApiMsgGetT, "OBJ"), func(int, []byte) any {
		time.Sleep(late) //fixedwait:simulated a reply that takes longer than the client's own bound to cross a link
		return server.JSApiMsgGetResponse{
			ApiResponse: server.ApiResponse{Type: server.JSApiMsgGetResponseType},
			Message:     &server.StoredMsg{Subject: "obj.c.x", Sequence: 1, Data: []byte("piece")},
		}
	})
	leader := mustLeader(t, f.js).Carrying(piece, 60*time.Second)
	if leader.Term() <= late {
		t.Fatalf("a piece's term at a minute a mebibyte is %v, which an answer at %v does not "+
			"fall inside", leader.Term(), late)
	}
	msg, err := leader.First(context.Background(), "obj.c.x")
	if err != nil || string(msg.Data) != "piece" {
		t.Fatalf("a carrying read answered past its client's bound and inside its term = %q, %v, "+
			"want the piece", msg.Data, err)
	}
}

// A LEADER READ ANSWERED THAT THE GROUP HAS NO LEADER IS ASKED AGAIN, inside
// its caller's deadline: a member that knows its group is electing answers 503,
// err_code 10008 at once, which says nothing about the message (#2770). The
// first request is answered so; released, the next reaches the leader.
//
// Mutation: hand the hedge every reply as an answer (no [jsapi] leaderless
// check), and the read returns the election.
func TestALeaderReadAnsweredThatItsGroupHasNoLeaderIsAskedAgain(t *testing.T) {
	t.Parallel()
	srv, leader := leaderServer(t)
	held := jsapitest.Hold(t, srv, jsapitest.MsgGet("LOG"))

	ctx, cancel := context.WithTimeout(t.Context(), 3*(jsprovision.ReadTerm+jsprovision.ReAsk))
	defer cancel()
	type read struct {
		msg jsapi.Message
		err error
	}
	done := make(chan read, 1)
	go func() {
		msg, err := leader.Last(ctx, "log.a")
		done <- read{msg, err}
	}()
	first, err := held.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
	if err := first.Leaderless(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("a read answered leaderless was not asked again: %v", got.err)
	}
	if string(got.msg.Data) != "held" || got.msg.Subject != "log.a" {
		t.Errorf("read %q on %s, want \"held\" on log.a", got.msg.Data, got.msg.Subject)
	}
}
