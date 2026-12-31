package jetstream

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A LETTER THIS CLIENT MISSED CALLS EVERYONE ON IT WHO LISTENS, since nobody can say
// which mailbox it is in: one whose word was lost before the next came, one that the
// leader has when it is asked, and one of a stream that was made anew. A letter that is
// heard of calls the one who listens to its mailbox, and nobody else.
//
// Mutations: take a sequence that skips for the next, don't ask the leader, or leave the
// end of a stream made anew where the old one was, and one of the calls doesn't come;
// call everyone for each letter, and a busy company has every seat's mail read for each.
func TestALetterThatWasMissedCallsEveryoneWhoListens(t *testing.T) {
	t.Parallel()
	const none, first, both = "nobody", "the first", "both"
	var (
		last    uint64
		refusal error
	)
	one := &hearer{subjects: []string{"heard.one", "heard.one.lane"}, due: make(chan struct{}, 1)}
	two := &hearer{subjects: []string{"heard.two"}, due: make(chan struct{}, 1)}
	s := &hearing{stream: "MAIL", log: slog.New(slog.DiscardHandler), hearers: map[*hearer]struct{}{one: {}, two: {}},
		last: func(context.Context) (uint64, error) { return last, refusal }}
	called := func() string {
		on := map[*hearer]bool{}
		for _, h := range []*hearer{one, two} {
			select {
			case <-h.due:
				on[h] = true
			default:
			}
		}
		switch {
		case on[one] && on[two]:
			return both
		case on[one]:
			return first
		case on[two]:
			return "the second"
		}
		return none
	}
	word := func(subject string, seq uint64) func() {
		return func() { s.heard(wordOf(subject, seq)) }
	}
	look := func(end uint64, err error) func() {
		return func() { last, refusal = end, err; s.look(t.Context()) }
	}
	for _, step := range []struct {
		what string
		do   func()
		want string
	}{
		{"the first look at a stream that has letters", look(7, nil), both},
		{"the next letter", word("heard.one", 8), first},
		{"the next one, on the lane", word("heard.one.lane", 9), first},
		{"the next one, on a mailbox nobody here listens to", word("heard.other", 10), none},
		{"a look at what was heard of", look(10, nil), none},
		{"a letter after one that was missed", word("heard.other", 12), both},
		{"a look at a letter that was missed", look(13, nil), both},
		{"the word of that one, which was on its way", word("heard.one", 13), first},
		{"a look that nobody answers", look(20, errors.New("no leader")), none},
		{"a look at a stream made anew", look(2, nil), both},
		{"its next letter", word("heard.one", 3), first},
		{"a word without its place", func() { s.heard(&nats.Msg{Subject: "heard.other"}) }, both},
	} {
		step.do()
		if got := called(); got != step.want {
			t.Errorf("%s calls %s, want %s", step.what, got, step.want)
		}
	}
}

// heardFor is a hearing of a stream whose leader last speaks for, looked at as a node
// looks, and the calls that one who listens to subject had of it so far.
func heardFor(t *testing.T, subject string, last func(context.Context) (uint64, error)) (*hearing, func() int) {
	t.Helper()
	one := &hearer{subjects: []string{subject}, due: make(chan struct{}, 1)}
	s := &hearing{stream: "MAIL", log: slog.New(slog.DiscardHandler), last: last,
		every: pullHeartbeat, settle: pullHeartbeat / 10,
		done: make(chan struct{}), hearers: map[*hearer]struct{}{one: {}}}
	ctx, stop := context.WithCancel(t.Context())
	var calls atomic.Int64
	go func() {
		for {
			select {
			case <-one.due:
				calls.Add(1)
			case <-ctx.Done():
				return
			}
		}
	}()
	go s.watch(ctx)
	t.Cleanup(func() { stop(); <-s.done })
	return s, func() int { synctest.Wait(); return int(calls.Load()) }
}

// wordOf is what a stream says of the letter it stored on subject as its seq-th.
func wordOf(subject string, seq uint64) *nats.Msg {
	return &nats.Msg{Subject: subject,
		Header: nats.Header{jetstream.SequenceHeader: {strconv.FormatUint(seq, 10)}}}
}

// A LETTER ON ITS WAY IS NOT ONE THAT WAS MISSED: the leader has it before its word is
// here, and in a company with steady mail one always is. Every busy seat's mail would be
// read at every look.
//
// Mutation: judge the leader's answer as it comes.
func TestALetterOnItsWayCallsNobodyElse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var stored atomic.Uint64
		s, calls := heardFor(t, "heard.one", func(context.Context) (uint64, error) { return stored.Load(), nil })
		// A MINUTE OF THIRTY LETTERS A SECOND, each word 100 ms on its way: a dozen looks,
		// each of which finds three letters that aren't here yet.
		for range 1800 {
			seq := stored.Add(1)
			time.AfterFunc(100*time.Millisecond, func() { s.heard(wordOf("heard.other", seq)) })
			time.Sleep(time.Second / 30)
		}
		time.Sleep(time.Minute)
		if got := calls(); got != 0 {
			t.Errorf("1800 letters for another mailbox called this one's listener %d times, want none", got)
		}
	})
}

// A CUT THAT LASTS ENDS IN ONE CALL once it is over, whether a look or the next letter
// tells of it first, and in none before: a leader that can't be asked is no letter.
//
// Mutations: call where the leader can't be asked, or leave what was heard of where it
// was, and each look after the cut calls again.
func TestACutThatLastsEndsInOneCall(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]func(s *hearing, stored *atomic.Uint64){
		"nothing comes after it":     func(*hearing, *atomic.Uint64) {},
		"a letter comes first after": func(s *hearing, stored *atomic.Uint64) { s.heard(wordOf("heard.other", stored.Add(1))) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var (
					stored atomic.Uint64
					away   atomic.Bool
				)
				s, calls := heardFor(t, "heard.one", func(context.Context) (uint64, error) {
					if away.Load() {
						return 0, errors.New("no leader")
					}
					return stored.Load(), nil
				})
				s.heard(wordOf("heard.one", stored.Add(1)))
				if got := calls(); got != 1 {
					t.Fatalf("a letter of its own called the listener %d times, want once", got)
				}
				away.Store(true)
				stored.Add(3)
				time.Sleep(time.Minute)
				if got := calls(); got != 1 {
					t.Fatalf("the listener was called %d times while the link was down, want never", got-1)
				}
				away.Store(false)
				after(s, &stored)
				time.Sleep(pullHeartbeat + time.Second)
				if got := calls(); got != 2 {
					t.Fatalf("the listener was called %d times once the link was back, want once", got-1)
				}
				time.Sleep(time.Minute)
				if got := calls(); got != 2 {
					t.Errorf("the listener was called %d times for one cut, want once", got-1)
				}
			})
		})
	}
}

// WHAT CAME WHILE A NODE'S LINK WAS DOWN IS HEARD OF ONCE IT IS BACK, with no letter
// after it: a person's comment would otherwise wait until its agent's mail is next read
// unasked.
//
// Mutation: don't ask the leader.
func TestALetterStoredWhileTheLinkWasDownIsHeardOf(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newMeterFleet(t, linktest.Lagging)
	near, far := clientOf(t, f.member), clientOf(t, f.leaf)
	far.feedTiming = watchTiming{recheck: 100 * time.Millisecond}
	topic, group := topics.AgentInbox(uuid.New()), "g"
	if _, err := far.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	read := make(chan int, 1024)
	stop, err := far.Hear(ctx, topic, func() {
		// ONLY A READ AT THE CALL COUNTS: a call from before finds no letter, or no broker.
		if mail, err := far.Backlog(ctx, topic, group, 16); err == nil {
			read <- len(mail)
		}
	})
	if err != nil {
		t.Fatalf("Hear: %v", err)
	}
	defer func() { _ = stop(context.WithoutCancel(ctx)) }()
	f.link.Cut(server.DEFAULT_GLOBAL_ACCOUNT)
	if err := near.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish beside the cut link: %v", err)
	}
	f.link.Mend(server.DEFAULT_GLOBAL_ACCOUNT)
	limit := time.After(time.Minute) //fixedwait:liveness
	for {
		select {
		case held := <-read:
			if held == 1 {
				return
			}
		case <-limit:
			t.Fatal("the letter stored while the link was down was not heard of within a minute of its return")
		}
	}
}

// A HEARING ENDS WITH THE LAST WHO LISTENS, and with its client: until then it asks the
// leader every few seconds, for nobody. None begins on a client that is stopping, whose
// hearings may have been ended already.
//
// Mutations: leave it running, end it with the first who stops, or begin one although
// the client is stopping.
func TestAHearingEndsWithTheLastWhoListens(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	hear := func() func(context.Context) error {
		stop, err := q.Hear(ctx, topics.AgentInbox(uuid.New()), func() {})
		if err != nil {
			t.Fatalf("Hear: %v", err)
		}
		return stop
	}
	running := func() *hearing {
		q.hearings.mu.Lock()
		defer q.hearings.mu.Unlock()
		return q.hearings.byStream[streamAgent]
	}
	ended := func(s *hearing) bool {
		select {
		case <-s.done:
			return true
		case <-time.After(30 * time.Second): //fixedwait:liveness
			return false
		}
	}
	one, two := hear(), hear()
	s := running()
	if s == nil || len(s.hearers) != 2 {
		t.Fatalf("two who listen to one stream have the hearing %+v, want one of both", s)
	}
	if err := one(ctx); err != nil || running() != s {
		t.Fatalf("the first of two stopped (%v), and the hearing of the other is %+v", err, running())
	}
	if err := errors.Join(two(ctx), two(ctx)); err != nil || running() != nil || !ended(s) {
		t.Fatalf("nobody listens any more (%v), and the hearing goes on", err)
	}
	stopping := func(is bool) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.closed = is
	}
	stopping(true)
	_, err := q.Hear(ctx, topics.AgentInbox(uuid.New()), func() {})
	begun := running()
	stopping(false)
	if !errors.Is(err, ErrClosed) || begun != nil {
		t.Fatalf("Hear on a client that is stopping = %v, want %v, and it began the hearing %+v", err, ErrClosed, begun)
	}
	hear()
	if s = running(); s == nil {
		t.Fatal("the next who listens has no hearing")
	}
	if err := q.Stop(ctx); err != nil || !ended(s) {
		t.Fatalf("the client has stopped (%v), and its hearing goes on", err)
	}
	if _, err := q.Hear(ctx, topics.AgentInbox(uuid.New()), func() {}); !errors.Is(err, ErrClosed) {
		t.Errorf("Hear on a stopped client = %v, want %v", err, ErrClosed)
	}
}
