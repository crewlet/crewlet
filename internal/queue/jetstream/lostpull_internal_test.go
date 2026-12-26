package jetstream

import (
	"bytes"
	"context"
	"encoding/json"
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

// lossyPull is a pull whose broker is the case's: every request it sends is read off
// sent, and every question whether one was lost is answered by lost.
type lossyPull struct {
	*puller
	sent  chan sentPull
	asked int
	said  bytes.Buffer
}

type sentPull struct {
	reply string
	batch int
	// wait is the expiry it states, zero for none.
	wait time.Duration
}

func newLossyPull(t *testing.T, lost func(ctx context.Context, question int) bool) *lossyPull {
	t.Helper()
	p, _ := scriptedPuller()
	l := &lossyPull{puller: p, sent: make(chan sentPull, 64)}
	p.log = slog.New(slog.NewTextHandler(&l.said, nil))
	p.send = func(_, reply string, body []byte) error {
		var request server.JSApiConsumerGetNextRequest
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode a pull: %v", err)
		}
		l.sent <- sentPull{reply, request.Batch, request.Expires}
		return nil
	}
	p.loss = func() lossOf {
		return func(ctx context.Context) string {
			l.asked++
			if lost(ctx, l.asked) {
				return "the case says so"
			}
			return ""
		}
	}
	return l
}

func (l *lossyPull) mail(to sentPull) { l.deliver(&nats.Msg{Subject: to.reply, Data: []byte("{}")}) }

func (l *lossyPull) nothing(to sentPull) { l.status(to, "404", "No Messages") }

func (l *lossyPull) ranOut(to sentPull) { l.status(to, "408", "Request Timeout") }

func (l *lossyPull) status(to sentPull, code, description string) {
	l.deliver(&nats.Msg{Subject: to.reply, Header: nats.Header{
		"Status": []string{code}, "Description": []string{description}}})
}

// stillReading fails t when the read has returned.
func stillReading(t *testing.T, done <-chan readResult, why string) {
	t.Helper()
	synctest.Wait()
	select {
	case r := <-done:
		t.Fatalf("the read returned %d record(s), answered %v, %v: %s", len(r.got), r.answered, r.err, why)
	default:
	}
}

// A PULL THE BROKER LOST IS SENT AGAIN, for what the lost one had not brought, and the
// read ends on the second one's answer: a lead that moved dropped it in silence, and the
// read stood out its bound with a person's message behind it. One question finds it out,
// so seats whose leads move together cost the broker one info each.
//
// Mutation: never send again, and the read stands to its bound; send the whole batch
// again, and it asks for three; leave the lost one counted, and the read never ends; say
// nothing of it, and no log shows it.
func TestAPullTheBrokerLostIsSentAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newLossyPull(t, func(context.Context, int) bool { return true })
		done := readingNow(t.Context(), p.puller, 3, time.Hour)
		p.mail(<-p.sent)
		time.Sleep(firstLostCheck - time.Nanosecond)
		stillReading(t, done, "its pull was not answered")
		if len(p.sent) != 0 {
			t.Fatal("the pull was sent again before it was due a question")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		again := <-p.sent
		if again.batch != 2 {
			t.Errorf("the pull sent again asks for %d, want the 2 the lost one had not brought", again.batch)
		}
		p.mail(again)
		p.mail(again)
		if r := <-done; len(r.got) != 3 || !r.answered || r.err != nil {
			t.Fatalf("the read returned %d record(s), answered %v, %v; want all 3", len(r.got), r.answered, r.err)
		}
		if p.asked != 1 {
			t.Errorf("one lost pull took %d questions, want 1", p.asked)
		}
		if said := p.said.String(); strings.Count(said, "pull_sent_again") != 1 || !strings.Contains(said, "after=1s") {
			t.Errorf("the log says %q, want the one pull sent again after a second", said)
		}
	})
}

// A PULL NO QUESTION FINDS LOST IS NEVER SENT AGAIN, however long it is silent: a second one
// would be told there is nothing while the first one's mail waits for its group. And THE
// BOUND IS THE FIRST PULL'S, whatever was sent since.
//
// Mutation: send again on silence alone, and the held pull is sent twice; count the bound
// from the last pull, and the read outlives it.
func TestAReadKeepsItsPullAndItsBound(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]bool{"held": false, "lost_every_time": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const bound = 10 * time.Minute
				p := newLossyPull(t, func(context.Context, int) bool { return lost })
				begun := time.Now()
				r := <-readingNow(t.Context(), p.puller, 1, bound)
				if took := time.Since(begun); !errors.Is(r.err, errUnanswered) || took != bound {
					t.Fatalf("the read ended after %v with %v, want errUnanswered at %v", took, r.err, bound)
				}
				want := 1
				if lost {
					want += p.asked
				}
				if len(p.sent) != want || p.asked == 0 {
					t.Errorf("%d pulls sent and %d questions asked, want %d pulls", len(p.sent), p.asked, want)
				}
			})
		})
	}
}

// MAIL THE LOST PULL BROUGHT AFTER ALL IS RUN, ONCE: the old leader's last delivery can
// still be on its way as the next one says there is nothing. The read ends empty, and the
// next one hands the message over before it asks for more. Its order is what it cost.
//
// Mutation: drop what a pull no longer counted delivers, and the message is nobody's.
func TestMailOfAPullSentAgainIsTheNextReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newLossyPull(t, func(context.Context, int) bool { return true })
		p.owner = func(*record) { t.Error("the late message was handed back, which spends a delivery") }
		p.lent = true
		done := readingNow(t.Context(), p.puller, 1, time.Hour)
		first := <-p.sent
		p.nothing(<-p.sent)
		if r := <-done; len(r.got) != 0 || !r.answered || r.err != nil {
			t.Fatalf("the read returned %d record(s), answered %v, %v; want it answered empty", len(r.got), r.answered, r.err)
		}
		p.mail(first)
		got, _, err := p.ask(t.Context(), 1, 0, 0, time.Hour)
		if len(got) != 1 || err != nil {
			t.Fatalf("the next read returned %d record(s), %v; want the late one", len(got), err)
		}
		if len(p.sent) != 0 {
			t.Error("the next read asked the broker before it handed the late message over")
		}
		if left := p.drained(); len(left) != 0 {
			t.Errorf("%d record(s) are left behind it, want the message once", len(left))
		}
	})
}

// A QUESTION STILL OUT KEEPS NOTHING WAITING: neither the pull's own answer nor a stop, a
// pause or a hold, which end the read by its context.
//
// Mutation: ask in the read's own loop, and both wait for the question.
func TestAQuestionStillOutHoldsNoReadUp(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"answered", "stopped"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newLossyPull(t, func(ctx context.Context, _ int) bool {
					<-ctx.Done()
					return true
				})
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				done := readingNow(ctx, p.puller, 1, time.Hour)
				sent := <-p.sent
				time.Sleep(firstLostCheck)
				stillReading(t, done, "nothing had answered it")
				if p.asked != 1 {
					t.Fatalf("%d questions are out, want 1", p.asked)
				}
				begun := time.Now()
				if name == "answered" {
					p.mail(sent)
				} else {
					stop()
				}
				r := <-done
				if took := time.Since(begun); took != 0 {
					t.Errorf("the read ended %v late", took)
				}
				if answered := name == "answered"; r.answered != answered || (r.err == nil) != answered {
					t.Errorf("the read ended answered %v, %v", r.answered, r.err)
				}
				synctest.Wait()
				if len(p.sent) != 0 || p.said.Len() != 0 {
					t.Errorf("a read that had ended sent its pull again, or said so: %q", p.said.String())
				}
			})
		})
	}
}

// A LEADER NEVER HEARD A PULL SENT BEFORE ITS ELECTION, nor one another leader held at an
// earlier question, which a member cut off from its group does past the next election. Any
// other holds it, and a consumer of one copy, or a broker that names no election, proves
// nothing.
//
// Mutation: allow the election a margin, and a leader that holds the pull is asked twice;
// forget who led at the question before, and a pull its old leader dropped stands.
func TestALeaderHeardThePullsSentSinceItsElection(t *testing.T) {
	t.Parallel()
	const age = time.Minute
	now := time.Now()
	led := func(name string, ago time.Duration) *jetstream.ClusterInfo {
		since := now.Add(-ago)
		return &jetstream.ClusterInfo{Leader: name, LeaderSince: &since}
	}
	for name, c := range map[string]struct {
		before, cluster *jetstream.ClusterInfo
		want            bool
	}{
		"elected since":            {nil, led("node-1", age-time.Nanosecond), true},
		"elected as it was sent":   {nil, led("node-1", age), false},
		"leading for a long time":  {nil, led("node-1", time.Hour), false},
		"another led before":       {led("node-0", time.Hour), led("node-1", 2*age), true},
		"the same led before":      {led("node-1", time.Hour), led("node-1", time.Hour), false},
		"names no election":        {nil, &jetstream.ClusterInfo{Leader: "node-1"}, false},
		"one copy, and no cluster": {nil, nil, false},
	} {
		var lead pullLead
		if c.before != nil && lead.movedSince(&jetstream.ConsumerInfo{TimeStamp: now, Cluster: c.before}, age) {
			t.Errorf("%s: the first question found the pull lost", name)
		}
		if got := lead.movedSince(&jetstream.ConsumerInfo{TimeStamp: now, Cluster: c.cluster}, age); got != c.want {
			t.Errorf("%s: a pull sent %v ago is lost %v, want %v", name, age, got, c.want)
		}
	}
}

// A PULL ITS LEADER HOLDS NONE OF IS LOST AT THE THIRD ANSWER IN A ROW that says so: a link
// between two brokers took it, and neither a lead nor this connection moved. Any other
// answer, and a question nobody answered, starts the row anew, as does another pull.
//
// Mutation: take the first or the second answer, count past a held pull or past a failed
// question, or count a consumer of one copy never, and one case each is red.
func TestAPullItsLeaderHoldsNoneOfIsLostAtTheThirdAnswer(t *testing.T) {
	t.Parallel()
	const none, held, failed = 0, 1, -1
	for name, c := range map[string]struct {
		answers []int
		single  bool
		want    int // The answer that finds it lost, from 1; 0 where none does.
	}{
		"none held":               {answers: []int{none, none, none}, want: 3},
		"one copy, and no lead":   {answers: []int{none, none, none}, single: true, want: 3},
		"held once between":       {answers: []int{none, none, held, none, none}},
		"unanswered once between": {answers: []int{none, none, failed, none, none}},
		"three after it was held": {answers: []int{none, held, none, none, none}, want: 5},
		"always held":             {answers: []int{held, held, held, held, held}},
		"never answered":          {answers: []int{failed, failed, failed, failed, failed}},
	} {
		now := time.Now()
		since := now.Add(-time.Hour)
		var lead pullLead
		found := 0
		for i, answer := range c.answers {
			info, err := &jetstream.ConsumerInfo{TimeStamp: now, NumWaiting: answer}, error(nil)
			if !c.single {
				info.Cluster = &jetstream.ClusterInfo{Leader: "node-1", LeaderSince: &since}
			}
			if answer == failed {
				info, err = nil, context.DeadlineExceeded
			}
			if lead.lost(info, err, time.Minute) != "" {
				found = i + 1
				break
			}
		}
		if found != c.want {
			t.Errorf("%s: answer %d found the pull lost, want %d", name, found, c.want)
		}
	}
}

// THE ROW IS ONE PULL'S, on a real broker: the pull sent in a lost one's place is asked
// about from the start, and one the broker holds is not lost however often it is asked.
//
// Mutation: keep the count between pulls, and the second is sent again at its first
// question; read nothing of what the broker holds, and the held one is lost.
func TestTheRowOfAnswersIsOnePulls(t *testing.T) {
	t.Parallel()
	const topic, group = "lost.row", "grp"
	q := openForTest(t, Config{})
	stream := subscribed(t, q, topic, group)
	key := pullKey{stream, consumerName(topic, group)}
	asking := q.pullLoss(key)
	for _, pull := range []string{"the first", "the one sent in its place"} {
		lost := asking()
		for question := 1; question <= heldByNone; question++ {
			if why := lost(t.Context()); (why != "") != (question == heldByNone) {
				t.Errorf("%s pull is held lost %q at question %d, want it lost at %d", pull, why, question, heldByNone)
			}
		}
	}

	p, err := q.newPuller(key.stream, key.consumer)
	if err != nil {
		t.Fatalf("newPuller: %v", err)
	}
	t.Cleanup(p.close)
	p.mu.Lock()
	_, err = p.request(1, 0, time.Minute)
	p.mu.Unlock()
	if err != nil {
		t.Fatalf("send a pull that stands: %v", err)
	}
	// THE BROKER TAKES A PULL IN AFTER IT WAS SENT, so on a busy machine questions asked
	// right behind it find none.
	awaitConsumer(t, q, topic, group, "the pull to be open", pullOpen)
	lost := asking()
	for question := 1; question <= heldByNone+1; question++ {
		if why := lost(t.Context()); why != "" {
			t.Errorf("a pull the broker holds is held lost %q at question %d", why, question)
		}
	}
}

// A READ COUNTS NO PULL AN ENDED ONE LEFT: a stop ended the first with its pull lost, and
// the second's mail, counted against that one, left the read standing to its bound with a
// person's message in hand.
//
// Mutation: keep the pulls an ended read left, and the second read never ends.
func TestAReadCountsNoPullAnEndedReadLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newLossyPull(t, func(context.Context, int) bool { return false })
		ctx, stop := context.WithCancel(t.Context())
		first := readingNow(ctx, p.puller, 1, time.Hour)
		<-p.sent
		stop()
		if r := <-first; !errors.Is(r.err, context.Canceled) {
			t.Fatalf("the stopped read ended with %v", r.err)
		}
		begun := time.Now()
		second := readingNow(t.Context(), p.puller, 1, time.Hour)
		p.mail(<-p.sent)
		if r := <-second; len(r.got) != 1 || !r.answered || r.err != nil || time.Since(begun) != 0 {
			t.Errorf("the next read returned %d record(s), answered %v, %v after %v; want its message at once",
				len(r.got), r.answered, r.err, time.Since(begun))
		}
	})
}

// A PULL IS LOST ONLY ON WHAT THE BROKER SAYS: a connection renewed since, or a consumer
// gone since, whose next pull is told so. One that stands with nothing moved may still hold
// it, and a question nobody answered says nothing, since the broker may be answering the
// pull meanwhile.
//
// Mutation: read a failed question as a loss, ask no renewal, or read a consumer that is
// gone as a question that failed, and one case each is red.
func TestAPullIsLostOnlyOnWhatTheBrokerSays(t *testing.T) {
	t.Parallel()
	const topic, group = "lost.pull", "grp"
	for _, c := range []struct {
		name  string
		since func(t *testing.T, q *Queue, stream string)
		ctx   func(ctx context.Context) context.Context
		want  bool
	}{
		{name: "nothing moved", since: func(*testing.T, *Queue, string) {}},
		{name: "the connection was renewed", since: renewConnection, want: true},
		{name: "the consumer is gone", since: func(t *testing.T, q *Queue, stream string) {
			if err := q.deleteConsumer(t.Context(), stream, consumerName(topic, group)); err != nil {
				t.Fatalf("delete the consumer: %v", err)
			}
		}, want: true},
		{name: "the question failed", since: func(*testing.T, *Queue, string) {},
			ctx: func(ctx context.Context) context.Context {
				ended, end := context.WithCancel(ctx)
				end()
				return ended
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := openForTest(t, Config{})
			stream := subscribed(t, q, topic, group)
			lost := q.pullLoss(pullKey{stream, consumerName(topic, group)})()
			c.since(t, q, stream)
			ctx := t.Context()
			if c.ctx != nil {
				ctx = c.ctx(ctx)
			}
			if why := lost(ctx); (why != "") != c.want {
				t.Errorf("the pull is held lost %q, want it lost %v", why, c.want)
			}
		})
	}
}

// renewConnection breaks q's connection to its broker and waits for the next.
func renewConnection(t *testing.T, q *Queue, _ string) {
	t.Helper()
	before := q.nc.Stats().Reconnects
	if err := q.nc.ForceReconnect(); err != nil {
		t.Fatalf("break the connection: %v", err)
	}
	for end := time.Now().Add(loopEndsWithin); !q.nc.IsConnected() || q.nc.Stats().Reconnects == before; {
		if time.Until(end) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the connection did not come back within %v", loopEndsWithin)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}
