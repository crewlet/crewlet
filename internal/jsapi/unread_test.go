package jsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// startedAgain is a stream LOG holding what fill published, on a broker started
// again since, so it has none of LOG's messages in memory, as it has none it has
// not used for a while; the directory it keeps them in; and a leader reader of it.
func startedAgain(t *testing.T, fill func(jetstream.JetStream)) (dir string, js jetstream.JetStream, leader *jsapi.Leader) {
	t.Helper()
	dir = brokertest.TempDir(t)
	client := func() (*server.Server, jetstream.JetStream) {
		srv, nc := testBrokerIn(t, "jsapi-unread-test", dir)
		js, err := jetstream.New(nc)
		if err != nil {
			t.Fatal(err)
		}
		return srv, js
	}
	srv, js := client()
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	fill(js)
	srv.Shutdown()
	srv.WaitForShutdown()
	_, js = client()
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	return dir, js, leader
}

// published puts body on subject, answering its sequence.
func published(t *testing.T, js jetstream.JetStream, subject string, body []byte) uint64 {
	t.Helper()
	ack, err := js.Publish(t.Context(), subject, body)
	if err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
	return ack.Sequence
}

// serverSays is the server's own answer to q.
func serverSays(t *testing.T, js jetstream.JetStream, q server.JSApiMsgGetRequest) (said server.JSApiMsgGetResponse) {
	t.Helper()
	body, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := js.Conn().RequestWithContext(t.Context(), jsapitest.MsgGet("LOG"), body)
	if err != nil {
		t.Fatalf("ask the server %s: %v", body, err)
	}
	if err := json.Unmarshal(reply.Data, &said); err != nil {
		t.Fatal(err)
	}
	return said
}

// saysNoMessage fails the case unless the server itself answers q with "no
// message", which is the answer the case is about.
func saysNoMessage(t *testing.T, js jetstream.JetStream, q server.JSApiMsgGetRequest) {
	t.Helper()
	if said := serverSays(t, js, q); said.Error == nil || !server.IsNatsErr(said.Error, server.JSNoMessageFoundErr) {
		t.Fatalf("the server answered %+v with %+v, %+v: the case's fault is not there", q, said.Error, said.Message)
	}
}

// A MESSAGE THE LEADER COULD NOT READ IS NEVER ANSWERED AS ABSENT, and is read
// once its file opens. The server says "no message" for both, and every caller
// acts on it: a run's box was killed, a spend counter began again.
//
// Mutations, each red: take the server's word in [jsapi.Leader.Confirm], or in
// [jsapi.Leader.At]; take what follows a sequence for the message at it.
func TestAMessageTheLeaderCouldNotReadIsNotAbsent(t *testing.T) {
	t.Parallel()
	before := time.Now().Add(-time.Minute)
	dir, js, leader := startedAgain(t, func(js jetstream.JetStream) {
		published(t, js, "log.a", []byte("one"))
		published(t, js, "log.b", []byte("two"))
		published(t, js, "log.a", []byte("three"))
	})
	reads := []struct {
		name string
		q    server.JSApiMsgGetRequest
		read func(context.Context) (jsapi.Message, error)
		want string
	}{
		{"the newest on a subject", server.JSApiMsgGetRequest{LastFor: "log.a"},
			func(ctx context.Context) (jsapi.Message, error) { return leader.Last(ctx, "log.a") }, "three"},
		{"the newest under a filter", server.JSApiMsgGetRequest{LastFor: "log.>"},
			func(ctx context.Context) (jsapi.Message, error) { return leader.Last(ctx, "log.>") }, "three"},
		{"the oldest on a subject", server.JSApiMsgGetRequest{NextFor: "log.b"},
			func(ctx context.Context) (jsapi.Message, error) { return leader.First(ctx, "log.b") }, "two"},
		{"the next from a sequence", server.JSApiMsgGetRequest{Seq: 2, NextFor: "log.a"},
			func(ctx context.Context) (jsapi.Message, error) { return leader.Next(ctx, "log.a", 2) }, "three"},
		{"the oldest since an instant", server.JSApiMsgGetRequest{StartTime: &before, NextFor: ">"},
			func(ctx context.Context) (jsapi.Message, error) { return leader.Since(ctx, before) }, "one"},
		{"the message at a sequence", server.JSApiMsgGetRequest{Seq: 2},
			func(ctx context.Context) (jsapi.Message, error) { return leader.At(ctx, ">", 2) }, "two"},
	}
	mend := brokertest.Unopenable(t, dir, "LOG")
	for _, r := range reads {
		saysNoMessage(t, js, r.q)
		if msg, err := r.read(t.Context()); !errors.Is(err, jsapi.ErrUnread) || errors.Is(err, jsapi.ErrNoMessage) {
			t.Errorf("%s, its file unreadable = %q, %v; want ErrUnread", r.name, msg.Data, err)
		}
	}
	// WHAT WAS NEVER WRITTEN STAYS ABSENT meanwhile: the index is in memory.
	if msg, err := leader.Last(t.Context(), "log.never"); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a subject never written = %q, %v; want ErrNoMessage", msg.Data, err)
	}
	mend()
	for _, r := range reads {
		if msg, err := r.read(t.Context()); err != nil || string(msg.Data) != r.want {
			t.Errorf("%s, its file readable again = %q, %v; want %q", r.name, msg.Data, err, r.want)
		}
	}
	// AND WHAT WAS REMOVED IS ABSENT, never the message that follows it.
	stream, err := js.Stream(t.Context(), "LOG")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if msg, err := leader.At(t.Context(), ">", 2); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a removed message = %q, %v; want ErrNoMessage", msg.Data, err)
	}
}

// A STREAM WHOSE LAST MESSAGE WAS REMOVED HOLDS THE ONES BEFORE IT, and nothing past
// them. Asked for the newest on ">", the server looks at the last sequence alone and
// says "none", which beside an index that names messages would read as a file that
// does not open: every read past the newest message failing for good.
//
// Mutation: ask for ">" as for any filter, and all three fail with ErrUnread.
func TestAStreamsNewestIsFoundWhereItsLastMessageWasRemoved(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	published(t, js, "log.b", []byte("removed"))
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), "LOG")
	if err != nil {
		t.Fatal(err)
	}
	last, err := leader.Last(t.Context(), ">")
	if err != nil || string(last.Data) != "removed" {
		t.Fatalf("the newest message = %q, %v", last.Data, err)
	}
	if err := stream.DeleteMsg(t.Context(), last.Sequence); err != nil {
		t.Fatal(err)
	}
	newest, err := leader.Last(t.Context(), ">")
	if err != nil || newest.Sequence != last.Sequence-1 {
		t.Errorf("the newest message = %d, %v; want %d", newest.Sequence, err, last.Sequence-1)
	}
	if msg, err := leader.At(t.Context(), ">", last.Sequence); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("the removed message = %q, %v; want ErrNoMessage", msg.Data, err)
	}
	if msg, err := leader.Since(t.Context(), last.Time); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a message since the removed one's instant = %q, %v; want ErrNoMessage", msg.Data, err)
	}
}

// ONE FILE THAT CAN'T BE READ NEVER ENDS A WALK EARLY: asked for what follows a
// sequence whose file does not open, the server says "no message" though it holds
// more, and goes on saying it while it still answers the newest message and names
// every subject. What follows the newest message is nothing still.
//
// Mutation: confirm a read from a sequence by the index alone, and the end of the
// stream is ErrUnread; by nothing, and the walk ends at the bad file.
func TestAWalkIsNotEndedByAFileTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	const messages = 12
	var last uint64
	dir, js, leader := startedAgain(t, func(js jetstream.JetStream) {
		for i := range messages {
			// 900 KB each, so the stream's files, which end at 8 MB or
			// sooner, are several.
			last = published(t, js, fmt.Sprintf("log.%d", i), make([]byte, 900<<10))
		}
	})
	brokertest.UnopenableBlock(t, dir, "LOG", 1)
	saysNoMessage(t, js, server.JSApiMsgGetRequest{Seq: 2, NextFor: "log.>"})
	if msg, err := leader.Last(t.Context(), "log.>"); err != nil || msg.Sequence != last {
		t.Fatalf("the newest message, in a file that opens = %d, %v; want %d", msg.Sequence, err, last)
	}
	if msg, err := leader.Next(t.Context(), "log.>", 2); !errors.Is(err, jsapi.ErrUnread) {
		t.Errorf("the next message from 2, its file unreadable = %d, %v; want ErrUnread", msg.Sequence, err)
	}
	if msg, err := leader.Next(t.Context(), "log.>", last+1); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("the next message past the newest = %d, %v; want ErrNoMessage", msg.Sequence, err)
	}
}

// THE OLDEST SINCE AN INSTANT IS NEVER THE FIRST OF THE NEXT FILE because the leader
// could not read the one it stands in: the server's search takes that file for a gap,
// and a trim that keeps from its answer removes what it was to keep.
//
// Mutation: take the read's answer for one with an older message before it
// ([jsapi.Leader.ConfirmSince]).
func TestTheOldestSinceAnInstantIsNeverPastAFileTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	const messages, asked = 12, 3
	stored := map[uint64]time.Time{}
	dir, js, leader := startedAgain(t, func(js jetstream.JetStream) {
		stream, err := js.Stream(t.Context(), "LOG")
		if err != nil {
			t.Fatal(err)
		}
		for i := range messages {
			// Several files, as above.
			seq := published(t, js, fmt.Sprintf("log.%d", i), make([]byte, 900<<10))
			msg, err := stream.GetMsg(t.Context(), seq)
			if err != nil {
				t.Fatalf("read %d: %v", seq, err)
			}
			stored[seq] = msg.Time
		}
	})
	mend := brokertest.UnopenableBlock(t, dir, "LOG", 1)
	at := stored[asked]
	if passed := serverSays(t, js, server.JSApiMsgGetRequest{StartTime: &at, NextFor: ">"}); passed.Message == nil ||
		passed.Message.Sequence <= asked {
		t.Fatalf("the server answered %+v for the oldest since %d's instant: the case's fault is not there",
			passed.Message, asked)
	}
	if msg, err := leader.Since(t.Context(), at); !errors.Is(err, jsapi.ErrUnread) {
		t.Errorf("the oldest since %d's instant, its file unreadable = %d, %v; want ErrUnread", asked, msg.Sequence, err)
	}
	if msg, err := leader.Since(t.Context(), stored[messages]); err != nil || msg.Sequence != messages {
		t.Errorf("the oldest since the newest's instant, in a file that opens = %d, %v; want %d", msg.Sequence, err, messages)
	}
	if msg, err := leader.Since(t.Context(), stored[messages].Add(1)); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("the oldest past the newest = %d, %v; want ErrNoMessage", msg.Sequence, err)
	}
	mend()
	if msg, err := leader.Since(t.Context(), at); err != nil || msg.Sequence != asked {
		t.Errorf("the oldest since %d's instant, once its file opens = %d, %v", asked, msg.Sequence, err)
	}
}

// WHAT CHANGED BETWEEN THE TWO QUESTIONS IS ANSWERED AS IT NOW IS: a message
// removed after the index named it is plainly absent, and one written after the
// read found nothing is answered.
//
// Mutation: answer ErrUnread, or ErrNoMessage, on the index's word without the
// second read, and a case goes red.
func TestAMessageThatCameOrWentBetweenTheQuestionsIsAnsweredAsItIs(t *testing.T) {
	t.Parallel()
	none := server.NewJSNoMessageFoundError()
	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		srv, js := leaderServerFor(t)
		leader, err := jsapi.NewLeader(js, "LOG")
		if err != nil {
			t.Fatal(err)
		}
		reads := jsapitest.Hold(t, srv, jsapitest.MsgGet("LOG"))
		answered := answering(t, func(ctx context.Context) error {
			first, err := reads.Next(ctx)
			if err != nil {
				return err
			}
			if err := first.Refuse(none); err != nil {
				return err
			}
			// ASKED AGAIN, so the index has named it.
			second, err := reads.Next(ctx)
			if err != nil {
				return err
			}
			stream, err := js.Stream(ctx, "LOG")
			if err != nil {
				return err
			}
			if err := stream.Purge(ctx); err != nil {
				return err
			}
			return second.Refuse(none)
		})
		if msg, err := leader.Last(t.Context(), "log.a"); !errors.Is(err, jsapi.ErrNoMessage) {
			t.Errorf("a message removed between the questions = %q, %v; want ErrNoMessage", msg.Data, err)
		}
		answered()
	})
	t.Run("written", func(t *testing.T) {
		t.Parallel()
		srv, leader := leaderServer(t)
		reads := jsapitest.Hold(t, srv, jsapitest.MsgGet("LOG"))
		answered := answering(t, func(ctx context.Context) error {
			first, err := reads.Next(ctx)
			if err != nil {
				return err
			}
			reads.Release()
			return first.Refuse(none)
		})
		if msg, err := leader.Last(t.Context(), "log.a"); err != nil || string(msg.Data) != "held" {
			t.Errorf("a message written between the questions = %q, %v; want it", msg.Data, err)
		}
		answered()
	})
}

// ONLY A READ THAT FINDS NOTHING COSTS A SECOND QUESTION, one page of the index,
// and an index that does not answer leaves the read unknown, never "no message".
//
// Mutation: ask before or beside every read, and the first count is not 0; take
// an unanswered index for an empty one, and the last read is ErrNoMessage.
func TestTheIndexIsAskedOnlyWhereAReadFindsNothing(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	index := jsapitest.Hold(t, srv, jsapitest.StreamInfo("LOG"))
	if _, err := leader.Last(t.Context(), "log.a"); err != nil {
		t.Fatalf("a held message: %v", err)
	}
	if n, err := index.Fence(t.Context(), js.Conn()); err != nil || n != 0 {
		t.Errorf("a read that found its message asked the index %d times (%v), want none", n, err)
	}
	answered := answering(t, func(ctx context.Context) error {
		asked, err := index.Next(ctx)
		if err != nil {
			return err
		}
		return asked.Refuse(server.NewJSInsufficientResourcesError())
	})
	if msg, err := leader.Last(t.Context(), "log.never"); err == nil || errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a read whose second question failed = %q, %v; want that failure", msg.Data, err)
	}
	answered()
}

// answering runs answer beside the read a case makes. The returned function is
// called once that read is over: a question answer still waits for then was never
// asked, which fails the case.
func answering(t *testing.T, answer func(context.Context) error) (over func()) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- answer(ctx) }()
	return func() {
		t.Helper()
		stop()
		if err := <-done; err != nil {
			t.Errorf("answering the leader's requests: %v", err)
		}
	}
}

// THE INDEX'S ANSWER IS SMALL, HOWEVER MANY SUBJECTS IT NAMES: it is asked for where
// no file opens, on any filter, and a page of a hundred thousand names is past what a
// leaf's link takes, which closes on it.
//
// Mutation: ask for the first page, and every name comes with it.
func TestTheIndexsAnswerNamesNothing(t *testing.T) {
	t.Parallel()
	_, nc := testBrokerIn(t, "jsapi-names-test", brokertest.TempDir(t))
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	names := 0
	for i := range 200 {
		subject := fmt.Sprintf("log.%s.%d", strings.Repeat("s", 64), i)
		published(t, js, subject, nil)
		names += len(subject)
	}
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	before := nc.Stats().InBytes
	if named, err := leader.Names(t.Context(), "log.>"); err != nil || !named {
		t.Fatalf("Names of a filter that matches 200 subjects = %v, %v", named, err)
	}
	if took := nc.Stats().InBytes - before; took >= uint64(names) {
		t.Errorf("the answer took %d bytes and its subjects' names are %d: it listed them", took, names)
	}
}
