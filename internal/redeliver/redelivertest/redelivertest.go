// Package redelivertest holds every vendor that keeps what was not taken to what a
// [redeliver.Target] is: a delivery that is still owed is sent again by its newest try and
// no other is, and a limit is waited for where any other no is not. How a vendor is asked
// is its target's own to test.
package redelivertest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// Answer is what the vendor says to a request.
type Answer string

const (
	// Served is whatever the case has.
	Served Answer = ""

	// Limited is that it was asked too often, and may be asked again after [Wait].
	Limited Answer = "limited"

	// Refused is any other no.
	Refused Answer = "refused"
)

// Wait is what a vendor asks for that was asked too often: more than one request waits.
const Wait = time.Hour

// Try is one time that the vendor sent a delivery here.
type Try struct {
	Delivery string

	// ID is the try's own, in digits, which is what every vendor here has.
	ID string
	At time.Time

	// Status is what it was answered, 0 for no answer, and Again that it was asked for.
	Status int
	Again  bool
}

// At is what stands at a made-up vendor for the webhook that is caught up on.
type At struct {
	// Tries is its log, which it shows the newest first.
	Tries []Try

	// Look is what it says to who reads the log, and Send to who has one sent again.
	Look, Send Answer

	// Failing is that the engine still does not take what is sent again.
	Failing bool

	mu    sync.Mutex
	asked []string
	take  func(delivery string)
}

// Resend is the vendor sending the delivery of a try again, and what the engine answered,
// which is nothing where the vendor's own answer is a no.
func (a *At) Resend(try string) (Answer, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, try)
	if a.Send != Served {
		return a.Send, 0
	}
	i := slices.IndexFunc(a.Tries, func(t Try) bool { return t.ID == try })
	switch {
	case i < 0:
		return Refused, 0
	case a.Failing:
		return Served, 503
	}
	a.take(a.Tries[i].Delivery)
	return Served, 202
}

// sent are the tries whose deliveries were asked for again, in order.
func (a *At) sent() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.asked)
}

// Vendor is a target at a made-up vendor.
type Vendor struct {
	redeliver.Target

	// Source and Agent are under which the engine remembers its deliveries
	// ([redeliver.DeliveryKey]).
	Source, Agent string

	// Tells is that it says whether the engine took what was sent again.
	Tells bool
}

// Open is a target at a vendor where at stands.
type Open func(t *testing.T, at *At) Vendor

// Run holds what open answers to the contract.
func Run(t *testing.T, open Open) {
	t.Run("what is owed is sent again", func(t *testing.T) { owed(t, open) })
	t.Run("a limit is waited for", func(t *testing.T) { limits(t, open) })
	t.Run("another no is not", func(t *testing.T) { refusals(t, open) })
	t.Run("a webhook that still fails is let be", func(t *testing.T) { failing(t, open) })
}

// bench is a target, the fleet it is caught up on for, and the vendor behind it.
type bench struct {
	Vendor
	at *At
	c  redeliver.CatchUp
}

func (o Open) bench(t *testing.T, at *At) *bench {
	t.Helper()
	slices.SortFunc(at.Tries, func(a, b Try) int { return b.At.Compare(a.At) }) //fixedwait:stated the instants that a case gives its tries
	fleet := coordmemory.NewFleet()
	b := &bench{at: at, c: redeliver.CatchUp{Memory: fleet, Claims: fleet, Edge: fleet}}
	at.take = func(delivery string) {
		if err := fleet.RememberDelivery(context.WithoutCancel(t.Context()), redeliver.DeliveryKey(b.Source, b.Agent, delivery)); err != nil {
			t.Error(err)
		}
	}
	b.Vendor = o(t, at)
	return b
}

// ago is a try from so long ago.
func ago(long time.Duration, t Try) Try {
	t.At = time.Now().Add(-long).UTC().Truncate(time.Second)
	return t
}

// owed holds which deliveries are asked for: those that no try of the vendor's got through
// and that the fleet does not remember, as long as it can know that.
func owed(t *testing.T, open Open) {
	at := &At{Tries: []Try{
		ago(3*time.Hour, Try{Delivery: "late", ID: "11", Status: 503}),
		ago(time.Hour, Try{Delivery: "late", ID: "12", Again: true}),
		ago(3*time.Hour, Try{Delivery: "taken", ID: "13", Status: 202}),
		ago(3*time.Hour, Try{Delivery: "turned-away", ID: "14", Status: 401}),
		ago(3*time.Hour, Try{Delivery: "remembered", ID: "15", Status: 503}),
		ago(9*time.Hour, Try{Delivery: "hopeless", ID: "16", Status: 503}),
		ago(8*time.Hour, Try{Delivery: "hopeless", ID: "17", Status: 503, Again: true}),
		ago(7*time.Hour, Try{Delivery: "hopeless", ID: "18", Status: 503, Again: true}),
		ago(6*time.Hour, Try{Delivery: "hopeless", ID: "19", Status: 503, Again: true}),
		ago(30*time.Hour, Try{Delivery: "unremembered", ID: "20", Status: 503}),
		ago(8*24*time.Hour, Try{Delivery: "gone", ID: "21", Status: 503}),
	}}
	b := open.bench(t, at)
	at.take("remembered")
	outs := b.c.Drain(t.Context(), time.Now().Add(-24*time.Hour), b.Target)
	if got := at.sent(); !slices.Equal(got, []string{"12"}) {
		t.Errorf("the vendor was asked for %v, and the newest try of the one delivery owed is 12", got)
	}
	if len(outs) != 1 || outs[0].Asked != 1 || outs[0].Older != 1 || outs[0].Stopped != nil {
		t.Errorf("it came to %+v, and one is from before the memory began", outs)
	}
	// ONE THAT THE VENDOR KEEPS NO MORE is never asked for, however long the memory is.
	if b.c.Drain(t.Context(), time.Time{}, b.Target); !slices.Equal(at.sent(), []string{"12", "20"}) {
		t.Errorf("with an older memory it was asked for %v, and 20 is the only other one it can send", at.sent())
	}
}

// failed is a log of two deliveries that nobody took.
func failed() []Try {
	return []Try{ago(time.Hour, Try{Delivery: "a", ID: "31", Status: 503}), ago(2*time.Hour, Try{Delivery: "b", ID: "32", Status: 503})}
}

// limits holds that a vendor asked too often is asked nothing more, through no other
// webhook of its credential either, and says how long it is let be.
func limits(t *testing.T, open Open) {
	for name, c := range map[string]struct {
		at   *At
		sent int
	}{"at its log": {&At{Look: Limited}, 0}, "at sending again": {&At{Send: Limited}, 1}} {
		c.at.Tries = failed()
		b := open.bench(t, c.at)
		outs := b.c.Drain(t.Context(), time.Time{}, b.Target, b.Target)
		if len(outs) != 1 || len(c.at.sent()) != c.sent {
			t.Errorf("%s: after the limit it was asked on: %+v, %v", name, outs, c.at.sent())
			continue
		}
		limited, ok := errors.AsType[*redeliver.RateLimited](outs[0].Stopped)
		if !ok || limited.After > Wait || limited.After < Wait-time.Minute {
			t.Errorf("%s: it is %v, and the vendor asked for %v", name, outs[0].Stopped, Wait)
		}
	}
}

// refusals holds that any other no ends the webhook's round, and rests nothing.
func refusals(t *testing.T, open Open) {
	for name, at := range map[string]*At{"at its log": {Look: Refused}, "at sending again": {Send: Refused}} {
		at.Tries = failed()
		b := open.bench(t, at)
		outs := b.c.Drain(t.Context(), time.Time{}, b.Target)
		if len(outs) != 1 || outs[0].Stopped == nil || errors.As(outs[0].Stopped, new(*redeliver.RateLimited)) || len(at.sent()) > 1 {
			t.Errorf("%s: it came to %+v, having asked for %v", name, outs, at.sent())
		}
	}
}

// failing holds that a webhook whose deliveries fail again is asked for no more of them, by
// a vendor that says so: many switch one off that fails too often.
func failing(t *testing.T, open Open) {
	at := &At{Tries: failed(), Failing: true}
	b := open.bench(t, at)
	if !b.Tells {
		return
	}
	outs := b.c.Drain(t.Context(), time.Time{}, b.Target)
	if len(outs) != 1 || !errors.Is(outs[0].Stopped, redeliver.ErrStillFailing) || !slices.Equal(at.sent(), []string{"31"}) {
		t.Errorf("it came to %+v, having asked for %v", outs, at.sent())
	}
}
