package jetstream

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// A PULL PRESUMED GONE IS NO ANSWER (#2480): a stalled member had not yet
// served it, so the mail waiting for it was not in hand, and taken for an
// answer it sent a return the broker then served ahead of that mail. Its empty
// answer arriving late is one, but only of the mail waiting when it was sent:
// for a return owed after it, it says nothing. In a bubble, the broker
// scripted at the puller's sending end.
//
// Mutation: report a pull presumed gone as answered, and the first fetch is
// answered; drop a late answer, count it against a return owed after its pull was
// sent, or take one that ran out for it, and emptiedAfter misreads it.
func TestAPullPresumedGoneIsNoAnswerUntilTheBrokerSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p, sent := scriptedPuller()
		const wait = time.Second
		got, end, err := p.ask(t.Context(), 1, 0, wait, time.Hour)
		if len(got) != 0 || end.answered() || err != nil {
			t.Fatalf("a pull the broker never answered returned %d record(s), answered %v, %v; "+
				"want it unanswered", len(got), end.answered(), err)
		}
		first := <-sent
		owedAt := p.asked()
		empty := nats.Header{"Status": []string{"404"}, "Description": []string{"No Messages"}}
		p.deliver(&nats.Msg{Subject: first, Header: nats.Header{"Status": []string{"408"},
			"Description": []string{"Request Timeout"}}})
		if p.emptiedAfter(owedAt - 1) {
			t.Fatal("a pull that ran out counted as the broker's word that nothing waited")
		}
		p.deliver(&nats.Msg{Subject: first, Header: empty})
		if p.emptiedAfter(owedAt) {
			t.Fatal("the late answer of a pull sent before the return was owed counted for it")
		}
		if !p.emptiedAfter(owedAt - 1) {
			t.Fatal("the late empty answer of a pull presumed gone was dropped")
		}

		if _, end, _ := p.ask(t.Context(), 1, 0, wait, time.Hour); end.answered() {
			t.Fatal("a second pull the broker never answered was answered")
		}
		p.deliver(&nats.Msg{Subject: <-sent, Header: empty})
		if !p.emptiedAfter(owedAt) {
			t.Error("the late empty answer of a pull sent after the return was owed did not count")
		}
	})
}

// A SPACED RETURN STAYS OWED WHILE ITS PULL IS PRESUMED GONE, on either path,
// and goes once the answer of a pull sent after it was owed arrives late saying
// nothing waited; one owed after that pull was sent stays owed (#2480). Each
// cycle's pull is presumed gone, the second's fetch meeting the first pull's
// late empty answer.
//
// Mutation: send what is owed after a fetch presumed gone, and owed_first sends
// at its first cycle; ignore late answers, and it never sends; keep the first
// return's mark for one owed after it, and owed_again sends.
func TestASpacedReturnStaysOwedWhileItsPullIsPresumedGone(t *testing.T) {
	t.Parallel()
	pass := spacedOutcomes["pass"]
	paths := map[string]func(t *testing.T, a *attachment){
		"subscribe": func(t *testing.T, a *attachment) {
			a.takeOne(t.Context(), func(context.Context, *events.Event) queue.Result { return pass })
		},
		"drain": func(t *testing.T, a *attachment) {
			a.drain(t.Context(), queue.DefaultBatchOptions())
		},
	}
	for path, cycle := range paths {
		for name, sends := range map[string]int{"owed_first": 1, "owed_again": 0} {
			t.Run(path+"/"+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					first, again := deliveredEvent("test.first", 7), deliveredEvent("test.again", 8)
					a := spacingAttachment(t, &scriptedConsumer{t: t,
						answers: []pullAnswer{{presumed: true}, {presumed: true, lateEmpty: true}}})
					a.returnMsg(t.Context(), first, nil, time.Second, queue.OutcomePass, "test", false)

					cycle(t, a)
					if len(first.delays) != 0 {
						t.Fatalf("a return was sent %d times after a fetch presumed gone, want none: "+
							"the mail it goes back behind may still wait", len(first.delays))
					}
					if name == "owed_again" {
						a.returnMsg(t.Context(), again, nil, time.Second, queue.OutcomePass, "test", false)
					}
					cycle(t, a)
					if len(first.delays) != sends {
						t.Errorf("the returns were sent %d times once the first pull's empty answer "+
							"came late, want %d", len(first.delays), sends)
					}
				})
			})
		}
	}
}

// A RETURN WHOSE PULL IS LOST OUTRIGHT GOES WITH THE NEXT PULL'S ANSWER: a
// request a dropped connection or a restarted member took with it never gets
// a status, and the loop's next fetch sends a pull after the return was owed,
// whose answer (the waiting mail, or nothing waits) releases it, on either
// path. No answer at all releases nothing, and none is needed: the return is
// kept in progress, and redelivered once its process stops renewing it.
//
// Mutation: drop the send on a fetch answered empty, on either path, and
// answered_empty keeps it owed; drop it when the loop takes mail, and
// answered_with_mail does.
func TestAReturnWhosePullIsLostOutrightGoesWithTheNextPullsAnswer(t *testing.T) {
	t.Parallel()
	pass := spacedOutcomes["pass"]
	paths := map[string]func(t *testing.T, a *attachment){
		"subscribe": func(t *testing.T, a *attachment) {
			a.takeOne(t.Context(), func(context.Context, *events.Event) queue.Result { return pass })
		},
		"drain": func(t *testing.T, a *attachment) {
			a.drain(t.Context(), queue.DefaultBatchOptions())
		},
	}
	for path, cycle := range paths {
		for name, next := range map[string]pullAnswer{
			"answered_with_mail": {delivered: []mail{deliveredEvent("test.waiting", 8)}},
			"answered_empty":     {},
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					returned := deliveredEvent("test.returned", 7)
					a := spacingAttachment(t, &scriptedConsumer{t: t,
						answers: []pullAnswer{{presumed: true}, next}})
					a.returnMsg(t.Context(), returned, nil, time.Second, queue.OutcomePass, "test", false)

					cycle(t, a)
					if len(returned.delays) != 0 {
						t.Fatalf("a return was sent %d times after its pull was lost, want none",
							len(returned.delays))
					}
					cycle(t, a)
					if len(returned.delays) != 1 {
						t.Errorf("a return whose pull was lost outright was sent %d times once the next "+
							"pull was answered, want once", len(returned.delays))
					}
				})
			})
		}
	}
}
