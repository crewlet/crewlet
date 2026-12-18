package jetstream

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// wakeEvent is the event the cases' deliveries carry, for their lines.
var wakeEvent = &events.Event{Type: "external_notification"}

// A MESSAGE'S OWN FAILURE IS MARKED ONCE, AND A NODE'S NEVER: a mark is asked
// for at the message's own failure until this attachment has written it, never
// at the node's own (queue.NakNode), which judges nothing of the message; every
// failure counts towards the spacing, whoever's it is.
//
// Mutation: answer a mark at a node's own failure, or again once written, and
// its row is red.
func TestAMessagesOwnFailureIsMarkedOnceAndANodesNever(t *testing.T) {
	t.Parallel()
	a := &attachment{}
	if count, mark := a.failed(3, false); count != 1 || mark {
		t.Errorf("a node's own failure counted %d and asked for a mark %v, want 1 and none",
			count, mark)
	}
	if count, mark := a.failed(3, true); count != 2 || !mark {
		t.Errorf("the message's own failure counted %d and asked for a mark %v, want 2 and one",
			count, mark)
	}
	if count, mark := a.failed(3, true); count != 3 || !mark {
		t.Errorf("its failure again, the mark not yet written, counted %d and asked for a mark "+
			"%v, want 3 and one", count, mark)
	}
	a.marked(3, 101)
	if count, mark := a.failed(3, true); count != 4 || mark {
		t.Errorf("its failure once marked counted %d and asked for a mark %v, want 4 and none",
			count, mark)
	}
	if !a.failedItself(3) || a.failedItself(4) {
		t.Errorf("the record says message 3 failed as itself %v and message 4 %v, want only 3",
			a.failedItself(3), a.failedItself(4))
	}
	if mark := a.settled(3); mark != 101 {
		t.Errorf("settling a message this attachment marked at 101 answered %d: its mark is "+
			"never deleted", mark)
	}
}

// A MESSAGE THAT FAILED AS ITSELF IS MARKED ON THE BROKER, AND THE MARK GOES
// ONCE IT IS SETTLED: the member whose return spends the budget is rarely the
// one that saw the failure, so it is marked where every member reads it before
// the message goes back (markFailed), and its writer deletes it on settling,
// here by acknowledging. Read off the broker, the leader's own answer.
//
// Mutation: write no mark at the message's own failure, and the broker holds
// none; delete nothing when the message settles, and the mark stays.
func TestAMessageThatFailedIsMarkedUntilItIsSettled(t *testing.T) {
	t.Parallel()
	const topic, group = "marked.failures", "grp"
	q := openForTest(t, Config{})
	a := &attachment{q: q, key: attachKey{topic: topic, group: group},
		log: slog.New(slog.DiscardHandler)}
	md := &jetstream.MsgMetadata{NumDelivered: 1, Stream: "CREWLET_NOTIFICATIONS",
		Sequence: jetstream.SequencePair{Stream: 41}, Timestamp: time.Now().UTC()}
	subject := failureSubject(a.key, md)

	a.apply(t.Context(), delivery{msg: &answeredMsg{md: md}, ev: wakeEvent}, queue.Nak(errors.New("the message cannot be handled")))
	if _, marked, err := q.failureMarked(t.Context(), subject); err != nil || !marked {
		t.Fatalf("after the message's own failure the broker holds its mark %v (%v), want it held",
			marked, err)
	}

	again := *md
	again.NumDelivered++
	acked := &answeredMsg{md: &again}
	a.apply(t.Context(), delivery{msg: acked, ev: wakeEvent}, queue.Ack())
	if acked.acked != 1 {
		t.Fatalf("the message was acknowledged %d times, want once", acked.acked)
	}
	if _, marked, err := q.failureMarked(t.Context(), subject); err != nil || marked {
		t.Errorf("once the message is settled the broker holds its mark %v (%v), want it gone",
			marked, err)
	}
}

// A NODE'S OWN FAILURE WRITES NO MARK: it judges nothing of the message, which
// is kept with its group's unhandled deliveries should a return spend its
// budget.
//
// Mutation: mark at a node's own failure, and the broker holds one.
func TestANodesOwnFailureWritesNoMark(t *testing.T) {
	t.Parallel()
	const topic, group = "unmarked.failures", "grp"
	q := openForTest(t, Config{})
	a := &attachment{q: q, key: attachKey{topic: topic, group: group},
		log: slog.New(slog.DiscardHandler)}
	md := &jetstream.MsgMetadata{NumDelivered: 1, Stream: "CREWLET_NOTIFICATIONS",
		Sequence: jetstream.SequencePair{Stream: 42}, Timestamp: time.Now().UTC()}

	a.apply(t.Context(), delivery{msg: &answeredMsg{md: md}, ev: wakeEvent}, queue.NakNode(errors.New("the broker did not answer")))
	if _, marked, err := q.failureMarked(t.Context(), failureSubject(a.key, md)); err != nil || marked {
		t.Errorf("after the node's own failure the broker holds a mark %v (%v), want none", marked, err)
	}
}

// A MARK NAMES ONE MESSAGE OF ONE PAIR: its pair, stream, sequence and stored
// instant, so the message a stream deleted and made again stores at a reused
// sequence, or the same message delivered to another group, is never taken
// for one that failed.
//
// Mutation: leave any of the five out of the subject, and its row collides.
func TestAFailureMarkNamesOneMessageOfOnePair(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	key := attachKey{topic: "crewlet.notifications.inbound", group: "notify-inbound"}
	md := jetstream.MsgMetadata{Stream: "CREWLET_NOTIFICATIONS",
		Sequence: jetstream.SequencePair{Stream: 7}, Timestamp: at}
	base := failureSubject(key, &md)
	for name, tc := range map[string]struct {
		key attachKey
		md  func(m jetstream.MsgMetadata) jetstream.MsgMetadata
	}{
		"another topic": {attachKey{topic: "crewlet.notifications.other", group: key.group},
			func(m jetstream.MsgMetadata) jetstream.MsgMetadata { return m }},
		"another group": {attachKey{topic: key.topic, group: "another"},
			func(m jetstream.MsgMetadata) jetstream.MsgMetadata { return m }},
		"another stream": {key, func(m jetstream.MsgMetadata) jetstream.MsgMetadata {
			m.Stream = "CREWLET_AGENT"
			return m
		}},
		"another sequence": {key, func(m jetstream.MsgMetadata) jetstream.MsgMetadata {
			m.Sequence.Stream = 8
			return m
		}},
		"a reused sequence, stored again": {key, func(m jetstream.MsgMetadata) jetstream.MsgMetadata {
			m.Timestamp = at.Add(time.Nanosecond)
			return m
		}},
	} {
		other := tc.md(md)
		if got := failureSubject(tc.key, &other); got == base {
			t.Errorf("%s marks %s, the message's own subject", name, got)
		}
	}
	again := md
	again.NumDelivered = 9
	if got := failureSubject(key, &again); got != base {
		t.Errorf("a later delivery of the message marks %s, want its own %s", got, base)
	}
}

// heldOpenJS answers a stream's lookup at once, except to a caller whose
// context carries heldOpen: that one waits until released, as a read waiting
// out an election does.
type heldOpenJS struct {
	jetstream.JetStream
	entered chan struct{}
	enter   sync.Once
	release chan struct{}
}

// heldOpen marks the caller [heldOpenJS] holds.
type heldOpen struct{}

func (f *heldOpenJS) Stream(ctx context.Context, _ string) (jetstream.Stream, error) {
	if ctx.Value(heldOpen{}) == nil {
		return firstSurvivorStream{first: 2}, nil
	}
	f.enter.Do(func() { close(f.entered) })
	select {
	case <-f.release:
		return firstSurvivorStream{first: 1}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A CALLER WHOSE FIRST OPEN OF THE MARKS STREAM WAITS HOLDS NO OTHER: the open
// waits out an election up to its deadline, so it is read outside the lock
// every caller of the marks takes. Two first opens answer one stream, and the
// first stored is the one every caller is handed.
//
// Mutation: read under the lock, and the second caller waits on the first.
func TestAWaitingOpenOfTheFailureMarksHoldsNoOtherCaller(t *testing.T) {
	t.Parallel()
	js := &heldOpenJS{entered: make(chan struct{}), release: make(chan struct{})}
	q := &Queue{js: js, cfg: Config{}, streams: map[string]struct{}{streamFailures: {}},
		log: slog.New(slog.DiscardHandler)}

	type opened struct {
		st  jetstream.Stream
		err error
	}
	first := make(chan opened, 1)
	go func() {
		st, err := q.failureStream(context.WithValue(t.Context(), heldOpen{}, true))
		first <- opened{st, err}
	}()
	<-js.entered
	second := make(chan opened, 1)
	go func() {
		st, err := q.failureStream(t.Context())
		second <- opened{st, err}
	}()
	var got opened
	select {
	case got = <-second:
	// WELL INSIDE the thirty seconds the held open waits before its read ends
	// ([jsprovision.LookupBudget]), which would free a lock it held.
	case <-time.After(10 * time.Second): //fixedwait:liveness
		close(js.release)
		t.Fatal("a second open of the failure marks waited on a first one waiting out an election")
	}
	close(js.release)
	if got.err != nil {
		t.Fatalf("the second open: %v", got.err)
	}
	held := <-first
	if held.err != nil {
		t.Fatalf("the first open: %v", held.err)
	}
	if held.st != got.st {
		t.Errorf("the first open was handed %v and the second %v: the stream stored first is "+
			"the one every caller is handed", held.st, got.st)
	}
}
