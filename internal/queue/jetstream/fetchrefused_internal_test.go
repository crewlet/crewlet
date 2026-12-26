package jetstream

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
)

// scriptedConsumer is a mailbox whose broker answers each pull request with
// the next of its answers, the last one standing for every pull after it.
// fetches is the clock at each pull, read inside the test's bubble where it
// has one.
type scriptedConsumer struct {
	t       *testing.T
	answers []pullAnswer
	fetches []time.Time

	// clock, where set, is moved on by step at every pull: a broker whose
	// every answer takes that long by the clock a drain ends its linger
	// window on (Config.clock).
	clock *queuetest.Clock
	step  time.Duration

	// emptied is the newest pull, by its number, the broker answered with
	// nothing left ([mailbox.emptiedAfter]).
	emptied uint64

	// waiting is what an earlier pull left in the mailbox, handed over ahead
	// of the next take's answer ([scriptedConsumer.leave]). Under mu, as the
	// loop takes it while the keeper reads it ([attachment.keepHeld]).
	mu      sync.Mutex
	waiting []mail
}

// pullAnswer is the broker's answer to one pull request: the messages it
// delivered, then the failure a refusing status ended it with, nil for an
// ordinary ending.
type pullAnswer struct {
	delivered []mail
	refusal   error
	// presumed is a pull the fetch presumed gone, the broker never having
	// answered it in time; lateEmpty is the pull before it answered with
	// nothing by the time this fetch returns, after it was presumed gone.
	presumed, lateEmpty bool
}

// spunPulls is more pulls than any case here asks for: a loop that asks again
// at once never lets a bubble's clock move, so past it the case fails from
// inside the loop rather than hanging.
const spunPulls = 64

func (c *scriptedConsumer) take(_ context.Context, _, _ int, wait time.Duration) ([]mail, pullEnd, error) {
	c.fetches = append(c.fetches, time.Now())
	if len(c.fetches) > spunPulls {
		c.t.Fatalf("the broker was asked %d times and the loop never rested", len(c.fetches))
	}
	if c.clock != nil {
		c.clock.Advance(c.step)
	}
	answer := c.answers[min(len(c.fetches), len(c.answers))-1]
	end := pullUnanswered
	if answer.refusal == nil && !answer.presumed {
		end = pullAnswered
	}
	if end.answered() && len(answer.delivered) == 0 && wait <= 0 {
		// Only a read that waits for nothing is told so.
		end, c.emptied = pullNone, uint64(len(c.fetches))
	}
	if answer.lateEmpty {
		c.emptied = max(c.emptied, uint64(len(c.fetches)-1))
	}
	return append(c.late(), answer.delivered...), end, answer.refusal
}

func (c *scriptedConsumer) asked() uint64                   { return uint64(len(c.fetches)) }
func (c *scriptedConsumer) emptiedAfter(asked uint64) bool  { return c.emptied > asked }
func (*scriptedConsumer) emptySince() time.Time             { return time.Time{} }
func (*scriptedConsumer) consumer() string                  { return "" }
func (*scriptedConsumer) countFrom(*jetstream.ConsumerInfo) {}
func (*scriptedConsumer) neverArrived(context.Context, uint64) ([]returnedMail, error) {
	return nil, nil
}
func (*scriptedConsumer) accounted(uint64)   {}
func (*scriptedConsumer) lend(func(mail))    {}
func (*scriptedConsumer) release(func(mail)) {}
func (*scriptedConsumer) end(func(mail))     {}

// leave puts left in the mailbox, in place of what waited there.
func (c *scriptedConsumer) leave(left []mail) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting = left
}

func (c *scriptedConsumer) held() []mail {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.waiting)
}

func (c *scriptedConsumer) late() []mail {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.waiting
	c.waiting = nil
	return out
}

func (c *scriptedConsumer) again(seq uint64) []mail {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []mail
	c.waiting = slices.DeleteFunc(c.waiting, func(m mail) bool {
		md, err := m.Metadata()
		if err != nil || md.Sequence.Stream != seq {
			return false
		}
		out = append(out, m)
		return true
	})
	return out
}

// eventMsg is a delivered message holding an event, its metadata unreadable
// (a drain takes a message's stream sequence where it parses), and nothing
// else a drain reads of it.
type eventMsg struct{ mail }

func (eventMsg) Data() []byte { return []byte(`{"type":"test.delivered"}`) }

func (eventMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return nil, errors.New("a test message carries no metadata")
}

// refusals are the failures a standing pull reads off a status that refuses a
// pull request (jsapi.PullStatus): every status it does not read as an
// ordinary ending.
var refusals = map[string]error{
	"no responders (503)":        refusalOf("503", "No Responders"),
	"consumer deleted (409)":     refusalOf("409", "Consumer Deleted"),
	"leadership changed (409)":   refusalOf("409", "Leadership Change"),
	"server shutting down (409)": refusalOf("409", "Server Shutdown"),
	"bad request (400)":          refusalOf("400", "Bad Request"),
}

// refusalOf is the failure a standing pull reads off a status of code and text.
func refusalOf(code, text string) error {
	_, failure := jsapi.PullStatus(&nats.Msg{Header: nats.Header{
		"Status": []string{code}, "Description": []string{text}}})
	return failure
}

// A FETCH THE BROKER REFUSED IS A FAILED FETCH, after what it did deliver:
// read as an empty one, the loop would ask again at once for as long as the
// refusal lasted, and send what it owes ahead of the mail still waiting.
func TestAFetchTheBrokerRefusedIsAFailure(t *testing.T) {
	t.Parallel()
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cons := &scriptedConsumer{t: t, answers: []pullAnswer{
				{delivered: []mail{eventMsg{}}, refusal: refusal},
			}}
			a := &attachment{cons: cons, fetching: t.Context()}
			taken := 0
			end, err := a.fetch(1, 0, time.Second, func(mail) { taken++ })
			if !errors.Is(err, refusal) {
				t.Errorf("a fetch the broker refused with %v returned %v", refusal, err)
			}
			if end.answered() {
				t.Errorf("a fetch the broker refused with %v reads as answered: the loop "+
					"would send what it owes ahead of the mail still waiting", refusal)
			}
			if taken != 1 {
				t.Errorf("a refused fetch handed over %d of the 1 message delivered before the refusal", taken)
			}
		})
	}
}

// A CONSUME LOOP THE BROKER REFUSES REPORTS IT AND ASKS AGAIN A POLL LATER,
// rather than at once for as long as the refusal lasts. Held on drain run
// twice in a bubble, whose clock moves only when the loop waits: the second
// request is a poll after the first, and each refusal is logged once.
func TestALoopTheBrokerRefusesReportsItAndAsksAgainAPollLater(t *testing.T) {
	t.Parallel()
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const poll = 7 * time.Second
				var logs bytes.Buffer
				cons := &scriptedConsumer{t: t, answers: []pullAnswer{{refusal: refusal}}}
				a := &attachment{
					q:        &Queue{cfg: Config{FetchWait: poll}},
					cons:     cons,
					log:      slog.New(slog.NewJSONHandler(&logs, nil)),
					fetching: t.Context(),
				}
				for range 2 {
					if got := a.drain(t.Context(), queue.DefaultBatchOptions()); len(got) != 0 {
						t.Fatalf("a refused fetch drained %d deliveries", len(got))
					}
				}
				if len(cons.fetches) != 2 {
					t.Fatalf("two cycles asked the broker %d times", len(cons.fetches))
				}
				if gap := cons.fetches[1].Sub(cons.fetches[0]); gap != poll {
					t.Errorf("the loop asked again %v after the broker refused it, want its poll, %v", gap, poll)
				}
				if n := strings.Count(logs.String(), `"msg":"fetch_failed"`); n != 2 {
					t.Errorf("two refused fetches logged fetch_failed %d times, want 2:\n%s", n, logs.String())
				}
			})
		})
	}
}

// A REFUSAL INSIDE A DRAIN'S WINDOW ENDS IT, and the drain hands over what it
// holds: a positive linger waits out an empty fetch for arrivals, and a
// refusal read as one would ask again at once until the window closed, a
// minute at the cap.
func TestARefusalInsideADrainsWindowEndsIt(t *testing.T) {
	t.Parallel()
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cons := &scriptedConsumer{t: t, answers: []pullAnswer{
					{delivered: []mail{eventMsg{}}},
					{refusal: refusal},
				}}
				a := &attachment{
					q:        &Queue{},
					cons:     cons,
					log:      slog.New(slog.DiscardHandler),
					fetching: t.Context(),
				}
				got := a.drain(t.Context(), queue.NewBatchOptions(queue.MaxLingerSeconds, 20))
				if len(got) != 1 {
					t.Errorf("the drain handed over %d deliveries, want the 1 it held when the broker refused it", len(got))
				}
				if len(cons.fetches) != 2 {
					t.Errorf("the drain asked the broker %d times, want 2: its first fetch and the one refused", len(cons.fetches))
				}
			})
		})
	}
}

// A DRAIN'S FIRST FETCH THAT FAILS AFTER HANDING OVER A DELIVERY STILL HANDS IT
// OVER: dropped, it would sit in flight until its ack window, nobody's to
// dispatch or hand back.
//
// Mutation: return nothing from a drain whose first fetch failed, and the
// delivery the broker handed over before the refusal is lost.
func TestADrainKeepsWhatItsFailedFirstFetchHandedOver(t *testing.T) {
	t.Parallel()
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cons := &scriptedConsumer{t: t, answers: []pullAnswer{
				{delivered: []mail{eventMsg{}}, refusal: refusal},
			}}
			a := &attachment{q: &Queue{}, cons: cons, log: slog.New(slog.DiscardHandler),
				fetching: t.Context()}
			if got := a.drain(t.Context(), queue.DefaultBatchOptions()); len(got) != 1 {
				t.Errorf("the drain handed over %d deliveries, want the 1 delivered before the "+
					"broker refused the fetch", len(got))
			}
		})
	}
}
