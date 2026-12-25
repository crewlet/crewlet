package jetstream

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// emptyBox is a mailbox whose newest empty read was sent at since. Anything else asked
// of it panics on the nil embedded interface.
type emptyBox struct {
	mailbox
	name  string
	since time.Time
	waits []mail
}

func (b *emptyBox) emptySince() time.Time { return b.since }
func (b *emptyBox) consumer() string      { return b.name }
func (b *emptyBox) held() []mail          { return b.waits }

// MAIL THE BROKER SHOULD HAVE HANDED OUT IS HANDED BACK AGAIN, once a read sent after it
// was due came back empty, and by nothing less: not by a read sent before, not by the
// other mailbox's, not where another reader may be running it, not once this node lets go
// of the seat, and no longer than the broker leaves it to this node.
//
// Mutations, each red: judge by the moment the answer came; read either mailbox's; take a
// topic with several readers; repeat past the window; ask for a gone message at every
// read; keep a message that came again; take one that waits here; go on once detached, or
// once quiesced.
func TestMailTheBrokerNeverTookBackIsHandedBackAgain(t *testing.T) {
	t.Parallel()
	const wait, window = 4 * time.Second, 10 * time.Minute
	for name, tc := range map[string]struct {
		empty   []time.Duration // when each empty read was sent, from the hand-back
		lane    bool            // the reads are the lane's, not the topic's
		readers bool            // the topic has others
		again   bool            // the message came again before them
		here    bool            // it waits here for the next read
		letGo   func(*attachment)
		want    int
	}{
		"no read came back empty":             {want: 0},
		"a read sent before it was due":       {empty: []time.Duration{wait - 1}, want: 0},
		"a read sent as it may be on its way": {empty: []time.Duration{wait + returnLate}, want: 0},
		"a read sent after":                   {empty: []time.Duration{wait + returnLate + 1}, want: 1},
		"the other mailbox's":                 {empty: []time.Duration{time.Minute}, lane: true, want: 0},
		"a topic others read too":             {empty: []time.Duration{time.Minute}, readers: true, want: 0},
		"it came again":                       {empty: []time.Duration{time.Minute}, again: true, want: 0},
		"it waits here for the next read":     {empty: []time.Duration{time.Minute}, here: true, want: 0},
		"the node let go of the seat":         {empty: []time.Duration{time.Minute}, letGo: func(a *attachment) { a.detached.Store(true) }, want: 0},
		"the node was told to stop reading":   {empty: []time.Duration{time.Minute}, letGo: func(a *attachment) { a.quiesced.Store(true) }, want: 0},
		"the broker gives it out by now":      {empty: []time.Duration{window}, want: 0},
		"each repeat is given twice the time": {empty: everySecond(20 * time.Second), want: 2},
		"a message gone at the broker":        {empty: everySecond(2 * window), want: 8},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var logged bytes.Buffer
				cons, lane := &emptyBox{name: "topic"}, &emptyBox{name: "lane"}
				a := &attachment{q: &Queue{cfg: Config{AckWait: window}}, cons: cons, lane: lane,
					log: slog.New(slog.NewTextHandler(&logged, nil))}
				if tc.readers {
					a.lane = nil
				}
				msg := &answeredMsg{md: &jetstream.MsgMetadata{Consumer: "topic", NumDelivered: 1,
					Sequence: jetstream.SequencePair{Stream: 7}}}
				back := time.Now()
				a.spaced = []spacedReturn{{msg: msg, seq: 7, delay: wait}}
				a.sendSpaced()
				if tc.again {
					a.supersede(delivery{seq: 7})
				}
				if tc.letGo != nil {
					tc.letGo(a)
				}
				box := cons
				if tc.lane {
					box = lane
				}
				if tc.here {
					box.waits = []mail{msg}
				}
				for _, at := range tc.empty {
					time.Sleep(time.Until(back.Add(at)))
					box.since = time.Now()
					a.repeatLost(box)
				}
				if tc.again != (msg.came == 1) {
					t.Errorf("its hand-back was ended %d times, and the message came again: %v", msg.came, tc.again)
				}
				if msg.again != tc.want {
					t.Errorf("handed back again %d times, want %d", msg.again, tc.want)
				}
				if n := strings.Count(logged.String(), "return_sent_again"); n != min(tc.want, 1) {
					t.Errorf("%d lines say so, want one for the message:\n%s", n, logged.String())
				}
			})
		})
	}
}

// everySecond is each second up to end.
func everySecond(end time.Duration) (at []time.Duration) {
	for d := time.Second; d <= end; d += time.Second {
		at = append(at, d)
	}
	return at
}

// EVERY OTHER HAND-BACK IS AWAITED TOO: one made at once, and that of a message whose dead
// letter could not be kept.
//
// Mutations, each red: remember the spaced returns alone; forget the unkept one.
func TestEveryHandBackIsAwaited(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]func(context.Context, *attachment, *answeredMsg){
		"made at once": func(ctx context.Context, a *attachment, msg *answeredMsg) {
			a.handBack(ctx, msg, nil, "the case hands it back")
		},
		"its dead letter wasn't kept": func(ctx context.Context, a *attachment, msg *answeredMsg) {
			a.keepFailed(ctx, msg, msg.md, "dead", errors.New("the case keeps nothing"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cons := &emptyBox{name: "topic"}
				a := &attachment{q: &Queue{cfg: Config{AckWait: time.Hour}}, cons: cons, lane: &emptyBox{name: "lane"},
					log: slog.New(slog.DiscardHandler)}
				msg := &answeredMsg{md: &jetstream.MsgMetadata{Consumer: "topic", NumDelivered: 1,
					Sequence: jetstream.SequencePair{Stream: 7}}}
				back(t.Context(), a, msg)
				time.Sleep(time.Minute)
				cons.since = time.Now()
				a.repeatLost(cons)
				if msg.again != 1 {
					t.Errorf("handed back again %d times, want once", msg.again)
				}
			})
		})
	}
}

// ONLY THE LEADER'S OWN WORD THAT NOTHING WAS DUE COUNTS, for the read it answers, by when
// that was sent: a pull refused, cut off or presumed gone says nothing of the mail.
//
// Mutations: take every status that ends a pull quietly; take the moment it came.
func TestAnEmptyReadIsTheLeadersWord(t *testing.T) {
	t.Parallel()
	for status, empty := range map[string]bool{
		"404 No Messages": true, "408 Request Timeout": true, "408 Requests Pending": false,
		"409 Leadership Change": false, "409 Consumer Deleted": false, "409 Exceeded MaxWaiting": false,
		"503 ": false,
	} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p, sent := scriptedPuller()
				done := readingNow(t.Context(), p, 1, time.Minute)
				reply, at := <-sent, time.Now()
				time.Sleep(time.Second)
				code, description, _ := strings.Cut(status, " ")
				p.deliver(&nats.Msg{Subject: reply, Header: nats.Header{"Status": {code}, "Description": {description}}})
				<-done
				want := time.Time{}
				if empty {
					want = at
				}
				if got := p.emptySince(); !got.Equal(want) {
					t.Errorf("empty since %s, want %s", got, want)
				}
			})
		})
	}
}

// A MAILBOX AT ITS BOUND OF UNACKNOWLEDGED MESSAGES STILL HANDS OUT WHAT IS DUE AGAIN, on
// the pinned server, so its empty read says as much as any other's ([jsapi.HeldNothing]).
// One that held due mail back there would make a message handed back look lost.
//
// Mutation: acknowledge nothing and hand nothing back, and the read is empty.
func TestAMailboxAtItsBoundStillHandsOutWhatIsDue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t, testTimings(Config{}))
	q := clientUnderTest(t, srv, srv.Server)
	stream, err := q.js.CreateStream(ctx, jetstream.StreamConfig{Name: "full", Subjects: []string{"full"},
		MaxBytes: 1 << 20, Storage: jetstream.MemoryStorage})
	if err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "full",
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour, MaxAckPending: 2})
	if err != nil {
		t.Fatalf("CreateConsumer: %v", err)
	}
	for range 3 {
		if _, err := q.js.Publish(ctx, "full", []byte("mail")); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	take := func() (seq uint64, reply string) {
		t.Helper()
		msg, err := consumer.Next(jetstream.FetchMaxWait(30 * time.Second))
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		md, err := msg.Metadata()
		if err != nil {
			t.Fatalf("Metadata: %v", err)
		}
		return md.Sequence.Stream, msg.Reply()
	}
	first, reply := take()
	take()
	if msg, err := consumer.Next(jetstream.FetchMaxWait(100 * time.Millisecond)); err == nil {
		t.Fatalf("handed %q out past its bound", msg.Data())
	}
	if _, err := q.nc.Request(reply, nakAfter(time.Millisecond), 30*time.Second); err != nil {
		t.Fatalf("hand back: %v", err)
	}
	if again, _ := take(); again != first {
		t.Errorf("handed out message %d, want %d, the one due again", again, first)
	}
}

// A REPEAT TAKEN BEFORE THE NEXT READ COSTS NOTHING WHERE THE FIRST WAS ONLY LATE: the
// broker hands nothing out with no read standing, so the message is due but in nobody's
// hands, and the next read gets it once. Taken after the read, it has the message back
// from under its turn, which is why the read waits for it ([Queue.awaitReturned]).
//
// Mutation: read before the repeat, as the second case does.
func TestARepeatOfAHandBackOnlyLateCostsNoDelivery(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		readFirst bool
		want      uint64
	}{
		"the repeat, then the read": {want: 2},
		"the read, then the repeat": {readFirst: true, want: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			srv := startTestServer(t, testTimings(Config{}))
			q := clientUnderTest(t, srv, srv.Server)
			stream, err := q.js.CreateStream(ctx, jetstream.StreamConfig{Name: "late", Subjects: []string{"late"},
				MaxBytes: 1 << 20, Storage: jetstream.MemoryStorage})
			if err != nil {
				t.Fatalf("CreateStream: %v", err)
			}
			consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "late",
				AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour})
			if err != nil {
				t.Fatalf("CreateConsumer: %v", err)
			}
			if _, err := q.js.Publish(ctx, "late", []byte("mail")); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			next := func(wait time.Duration) (delivery uint64, reply string) {
				t.Helper()
				msg, err := consumer.Next(jetstream.FetchMaxWait(wait))
				if err != nil {
					return 0, ""
				}
				md, err := msg.Metadata()
				if err != nil {
					t.Fatalf("Metadata: %v", err)
				}
				return md.NumDelivered, msg.Reply()
			}
			_, reply := next(30 * time.Second)
			if reply == "" {
				t.Fatal("the message never came")
			}
			tell := func(bodies ...[]byte) {
				t.Helper()
				for _, body := range bodies {
					if _, err := q.nc.Request(reply, body, 30*time.Second); err != nil {
						t.Fatalf("hand back: %v", err)
					}
				}
			}
			tell(nakAfter(time.Millisecond))
			newest := uint64(0)
			if tc.readFirst {
				newest, _ = next(30 * time.Second)
			}
			tell(nakAfter(handBackKept), server.AckNak)
			for {
				got, _ := next(2 * handBackKept)
				if got == 0 {
					break
				}
				newest = got
			}
			if newest != tc.want {
				t.Errorf("the message was delivered %d times, want %d", newest, tc.want)
			}
		})
	}
}
