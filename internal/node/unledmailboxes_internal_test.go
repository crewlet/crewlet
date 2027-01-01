package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	qmem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// errNoLeader is a broker saying that the group a request needs has no leader.
var errNoLeader = fmt.Errorf("%w: %w", queue.ErrUnavailable,
	&jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"})

// errHangs is a create that is answered only by the end of its context.
var errHangs = errors.New("no answer")

// unledQueue is a fleet's broker whose answers a case takes away: silent is what the
// question for the missing mailboxes ends in, refused what ensuring a seat's does.
type unledQueue struct {
	*qmem.Queue
	silent  error
	refused map[string]error
	ensured []string
}

func (q *unledQueue) Clustered() jsprovision.Clustered { return true }

func (q *unledQueue) MissingSubscriptions(ctx context.Context, pairs []queue.Subscription) ([]queue.Subscription, error) {
	if q.silent != nil {
		time.Sleep(30 * time.Second) //fixedwait:simulated a broker that is asked again until the read gives up
		return nil, q.silent
	}
	return q.Queue.MissingSubscriptions(ctx, pairs)
}

func (q *unledQueue) EnsureSubscription(ctx context.Context, topic, group string) (bool, error) {
	for _, s := range testSeats("ceo", "swe", "pm") {
		if topic == topics.AgentInbox(s.ID) {
			q.ensured = append(q.ensured, s.Handle)
			if err := q.refused[s.Handle]; errors.Is(err, errHangs) {
				<-ctx.Done()
				return false, ctx.Err()
			} else if err != nil {
				time.Sleep(30 * time.Second) //fixedwait:simulated a create that is waited out
				return false, err
			}
		}
	}
	return q.Queue.EnsureSubscription(ctx, topic, group)
}

// unledNode is a node of a company of three agents over a broker that holds the mailbox
// of each of made, and what it logs at info and above.
func unledNode(t *testing.T, made ...string) (*Node, *unledQueue, *bytes.Buffer) {
	t.Helper()
	q := &unledQueue{Queue: qmem.New(), refused: map[string]error{}}
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("queue.Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	for _, s := range testSeats(made...) {
		if _, err := q.Queue.EnsureSubscription(t.Context(), topics.AgentInbox(s.ID), topics.AgentInboxGroup(s.ID)); err != nil {
			t.Fatalf("%s's mailbox: %v", s.Handle, err)
		}
	}
	n, err := New(Config{Queue: q, Coord: &coordmem.Backend{}, NodeID: "node-a", Owner: "node-a:1", LeaseTTL: time.Minute,
		Seats: func() []placement.Seat { return testSeats("ceo", "swe", "pm") },
		Turn:  func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() }})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	logged := &bytes.Buffer{}
	n.log = slog.New(slog.NewTextHandler(logged, nil))
	return n, q, logged
}

// A MAILBOX THAT EXISTS IS ASKED FOR NO MORE, whether anybody leads it now or not. Every
// mailbox is a group of its own: with its stream's majority away none is led, and a
// start that looked each up waited out an election for every agent of the company. The
// one that is really missing is still made among them.
//
// Mutation: ensure every seat this node has not been told of.
func TestOnlyAMissingMailboxIsAskedForWhileNoneIsLed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, q, logged := unledNode(t, "ceo", "pm")
		q.refused = map[string]error{"ceo": errNoLeader, "pm": errNoLeader}
		began := time.Now()
		n.EnsureMailboxes(t.Context())
		if !slices.Equal(q.ensured, []string{"swe"}) || time.Since(began) != 0 {
			t.Errorf("ensured %v in %v, want swe's alone and no wait", q.ensured, time.Since(began))
		}
		if !strings.Contains(logged.String(), "seat_mailboxes_ready") || strings.Contains(logged.String(), "WARN") {
			t.Errorf("logged %s, want the mailbox made and no warning", logged)
		}
	})
}

// NOT SAID IS NOT MISSING. While nobody answers which mailboxes exist, no agent is
// looked up or called one without a mailbox: each pass ends there, and once the silence
// has outlasted a seat lease it is said ONCE for the whole company, and again only a
// lease later. An answer ends it.
//
// Mutation: count every agent as missing, say it at the first silence or at each, or
// keep the clock over an answer.
func TestABrokerThatSaysNothingLeavesNoAgentWithoutAMailbox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, q, logged := unledNode(t, "ceo", "swe", "pm")
		lines := func() int { return strings.Count(logged.String(), "\n") }
		said := func(step string, want int) {
			t.Helper()
			n.EnsureMailboxes(t.Context())
			if lines() != want || strings.Count(logged.String(), "seat_mailboxes_unlisted") != want {
				t.Fatalf("%s: logged %s, want %d lines, each that the broker has not said", step, logged, want)
			}
		}
		q.silent = errNoLeader
		said("after 30s", 0)
		said("after 60s", 0)
		said("after 90s", 1)
		said("after 120s", 1)
		said("after 150s", 2)
		if line := logged.String(); !strings.Contains(line, "outstanding=1m30s") || !strings.Contains(line, "seats=3 unknown=3") {
			t.Errorf("logged %s, want for how long and for how many agents", line)
		}
		q.silent = nil
		said("answered", 2)
		if len(q.ensured) != 0 {
			t.Errorf("ensured %v, want none: every mailbox exists", q.ensured)
		}
		time.Sleep(2 * time.Minute)
		q.silent = errNoLeader
		said("silent again", 2)

		// A PASS CUT BY ITS OWN DEADLINE heard nothing either.
		time.Sleep(time.Minute)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		n.EnsureMailboxes(ctx)
		if lines() != 3 || strings.Contains(logged.String(), "interrupted") {
			t.Errorf("logged %s, want the silence said again", logged)
		}
	})
}

// A QUEUE THAT IS NOT LIVE AND A NODE THAT STOPS ARE NO SILENCE OF THE BROKER'S: neither
// starts its clock, so a broker silent for the first time a lease later is not said yet.
//
// Mutation: take either for an unanswered question.
func TestAPassThatCouldNotAskStartsNoClock(t *testing.T) {
	for name, stop := range map[string]bool{"the queue is not live": false, "the node stops": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n, q, logged := unledNode(t, "ceo", "swe", "pm")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				q.silent = queue.ErrNotLive
				if stop {
					q.silent = errNoLeader
					time.AfterFunc(time.Second, cancel)
				}
				n.EnsureMailboxes(ctx)
				time.Sleep(time.Minute)
				q.silent = errNoLeader
				n.EnsureMailboxes(t.Context())
				if logged.Len() != 0 {
					t.Errorf("logged %s, want nothing: the broker has been silent for 30s", logged)
				}
			})
		})
	}
}

// A CREATE THAT FAILS FOR ALL ENDS THE PASS; ONE THAT CAN BE A MAILBOX'S OWN DOES NOT. Too
// few servers is the next agent's answer too, and each is waited out. The broker said that
// those left are missing, so each counts as one without a mailbox. No leader and no answer
// can be one mailbox's alone, and the agents after it are made.
//
// Mutation: end the pass at every failure or at none, or leave the rest uncounted.
func TestACreateThatFailsForAllEndsThePass(t *testing.T) {
	tooFew := func(code jetstream.ErrorCode) error { return &jetstream.APIError{Code: 400, ErrorCode: code} }
	for name, tc := range map[string]struct {
		refused error
		ensured []string
		unmade  []string
	}{
		"no leader":                    {errNoLeader, []string{"ceo", "swe", "pm"}, []string{"ceo"}},
		"too few servers for a stream": {tooFew(10005), []string{"ceo"}, []string{"ceo", "swe", "pm"}},
		"too few for a mailbox":        {tooFew(10023), []string{"ceo"}, []string{"ceo", "swe", "pm"}},
		"no answer in time":            {queue.ErrUnavailable, []string{"ceo", "swe", "pm"}, []string{"ceo"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n, q, logged := unledNode(t)
				q.refused["ceo"] = tc.refused
				n.EnsureMailboxes(t.Context())
				if !slices.Equal(q.ensured, tc.ensured) {
					t.Errorf("ensured %v, want %v", q.ensured, tc.ensured)
				}
				time.Sleep(time.Minute)
				n.EnsureMailboxes(t.Context())
				var unmade []string
				for _, s := range testSeats("ceo", "swe", "pm") {
					if strings.Contains(logged.String(), "msg=seat_mailbox_unavailable handle="+s.Handle+" ") {
						unmade = append(unmade, s.Handle)
					}
				}
				if !slices.Equal(unmade, tc.unmade) {
					t.Errorf("a lease later %v are said to have no mailbox, want %v:\n%s", unmade, tc.unmade, logged)
				}
				if got, want := strings.Count(logged.String(), "the pass ended at ceo's mailbox"), len(tc.unmade)-1; got != want {
					t.Errorf("%d lines name the mailbox the pass ended at, want %d:\n%s", got, want, logged)
				}
			})
		})
	}
}

// A CREATE THAT DID NOT COME THROUGH IS MADE AGAIN, HOWEVER IT ENDED, though the broker names
// its mailbox by then; one that was never begun is settled by the name. The alarm's clock is
// another question: only an agent known to have no mailbox has one, which a pass that was
// cut off says of nobody.
//
// Mutation: note a create only where it was refused, or an agent no create was begun for.
func TestOnlyASuccessSettlesACreateThatWasBegun(t *testing.T) {
	refused := func(code jetstream.ErrorCode) error { return &jetstream.APIError{Code: 400, ErrorCode: code} }
	for name, tc := range map[string]struct {
		ends   error
		within time.Duration // the caller's deadline, if it has one
		stops  bool
		again  []string
		clocks []string
	}{
		"it is made":                       {},
		"refused":                          {ends: refused(10012), again: []string{"ceo"}, clocks: []string{"ceo"}},
		"no leader":                        {ends: errNoLeader, again: []string{"ceo"}, clocks: []string{"ceo"}},
		"no answer in time":                {ends: queue.ErrUnavailable, again: []string{"ceo"}, clocks: []string{"ceo"}},
		"too few servers":                  {ends: refused(10023), again: []string{"ceo"}, clocks: []string{"ceo", "swe", "pm"}},
		"cut off by the caller's deadline": {ends: errHangs, within: time.Second, again: []string{"ceo"}},
		"cut off by the pass's ceiling":    {ends: errHangs, again: []string{"ceo"}},
		"cut off as the node stops":        {ends: errHangs, stops: true, again: []string{"ceo"}},
		"the queue stopped meanwhile":      {ends: queue.ErrNotLive, again: []string{"ceo"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n, q, logged := unledNode(t)
				clocks := func() (out []string) {
					for _, s := range testSeats("ceo", "swe", "pm") {
						if n.mail.unmade[s.ID] != nil {
							out = append(out, s.Handle)
						}
					}
					return out
				}
				if tc.ends != nil {
					q.refused["ceo"] = tc.ends
				}
				ctx, cancel := context.WithCancel(t.Context())
				if tc.within != 0 {
					ctx, cancel = context.WithTimeout(t.Context(), tc.within)
				}
				defer cancel()
				if tc.stops {
					time.AfterFunc(time.Second, cancel)
				}
				n.EnsureMailboxes(ctx)
				if got := clocks(); !slices.Equal(got, tc.clocks) {
					t.Errorf("the alarm's clock runs for %v, want %v", got, tc.clocks)
				}

				// EVERY MAILBOX IS NAMED by the next pass, the one that never opened too.
				for _, s := range testSeats("ceo", "swe", "pm") {
					if _, err := q.Queue.EnsureSubscription(t.Context(), topics.AgentInbox(s.ID), topics.AgentInboxGroup(s.ID)); err != nil {
						t.Fatalf("name %s's mailbox: %v", s.Handle, err)
					}
				}
				delete(q.refused, "ceo")
				for pass, want := range [][]string{tc.again, nil} {
					q.ensured = nil
					time.Sleep(2 * time.Minute)
					n.EnsureMailboxes(t.Context())
					if !slices.Equal(q.ensured, want) || clocks() != nil {
						t.Errorf("pass %d after it ensured %v with clocks for %v, want %v and none:\n%s",
							pass+1, q.ensured, clocks(), want, logged)
					}
				}
			})
		})
	}
}

// A NAME DOES NOT SETTLE A CREATE THAT FAILED. The broker goes on naming a consumer that none
// of its servers could open, so an agent whose mailbox this node failed to make is ensured at
// each pass until that succeeds, and is spoken of until then.
//
// Mutation: end the alarm's clock once the broker names its mailbox.
func TestAFailedCreateIsTriedAgainThoughItsMailboxIsNamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, q, logged := unledNode(t, "swe", "pm")
		q.refused["ceo"] = errors.New("the servers can't open it")
		n.EnsureMailboxes(t.Context())
		ceo := testSeat("ceo")
		if _, err := q.Queue.EnsureSubscription(t.Context(), topics.AgentInbox(ceo.ID), topics.AgentInboxGroup(ceo.ID)); err != nil {
			t.Fatalf("leave the name behind: %v", err)
		}
		time.Sleep(time.Minute)
		n.EnsureMailboxes(t.Context())
		if !strings.Contains(logged.String(), "msg=seat_mailbox_unavailable handle=ceo ") {
			t.Errorf("a lease later logged %s, want ceo's mailbox still spoken of", logged)
		}
		delete(q.refused, "ceo")
		n.EnsureMailboxes(t.Context())
		n.EnsureMailboxes(t.Context())
		if want := []string{"ceo", "ceo", "ceo"}; !slices.Equal(q.ensured, want) {
			t.Errorf("ensured %v, want %v: at each pass until it succeeds, and no more then", q.ensured, want)
		}
	})
}
