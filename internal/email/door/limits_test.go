package door

import (
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
)

// ip is the network of an address.
func ip(address string) email.Network { return email.NetworkOf(netip.MustParseAddr(address)) }

// TestACrowdHoldsNobodyTwice: a place is one until it is given back, and then it is free
// again, for the network too.
func TestACrowdHoldsNobodyTwice(t *testing.T) {
	t.Parallel()
	c := newCrowd(3, 2, 0)
	a, b, d := ip("93.184.215.1"), ip("2606:4700::1"), ip("93.184.217.1")
	enter := func(n email.Network, want, wantFull bool) *place {
		t.Helper()
		if c.room(n) != want {
			t.Errorf("there is room: %v, want %v", !want, want)
		}
		p, full := c.enter(n)
		if (p != nil) != want || full != wantFull {
			t.Errorf("one more got in: %v, full: %v; want %v, %v", p != nil, full, want, wantFull)
		}
		return p
	}
	first := enter(a, true, false)
	second := enter(a, true, false)
	enter(a, false, false) // its network has two
	third := enter(b, true, false)
	enter(d, false, true) // and there are three

	first.hold()
	first.leave()
	enter(d, false, true) // somebody still needs it
	first.leave()
	enter(d, true, false).leave()
	second.leave()
	third.leave()
	if len(c.held) != 0 || c.strange != 0 || len(c.networks) != 0 {
		t.Errorf("all have left, and there are %d, %d of them strangers, of %d networks", len(c.held), c.strange, len(c.networks))
	}
}

// TestAWideNetworkIsTwo: a customer who has 65,536 networks of IPv6 has no more than two of
// them would, and his neighbour on another line loses nothing by him.
func TestAWideNetworkIsTwo(t *testing.T) {
	t.Parallel()
	c := newWorld(t).door().connections
	in := 0
	for i := range 100 {
		if p, _ := c.enter(ip(fmt.Sprintf("2606:4700:0:%x::1", i))); p != nil {
			in++
		}
	}
	if in != 2*maxOfNetwork {
		t.Errorf("one customer has %d connections", in)
	}
	if !c.room(ip("2606:4700:1::1")) {
		t.Error("his neighbour has no room")
	}
}

// TestStrangersNeverHaveAll: before a message is proven its network stands for whoever wrote it. Those
// that nobody known has written from leave a part of the connections and of the places at the check,
// however many they are, and hear that others have the rest and not that they have too much themselves.
// Two networks that are known have that part, with as much as one may have.
func TestStrangersNeverHaveAll(t *testing.T) {
	t.Parallel()
	d := newWorld(t).door()
	known := []email.Network{ip("93.184.215.14"), ip("2606:4700::1")}
	for _, n := range known {
		d.know(n)
	}
	for what, c := range map[string]struct {
		*crowd
		theirs int
	}{
		"connections":         {d.connections, 180},
		"places at the check": {d.places, 8},
	} {
		var some *place
		for i := range 30 {
			for range 12 {
				if p, _ := c.enter(ip(fmt.Sprintf("94.1.%d.1", i))); p != nil {
					some = p
				}
			}
		}
		if len(c.held) != c.theirs {
			t.Errorf("strangers have %d %s, want %d", len(c.held), what, c.theirs)
		}
		if p, full := c.enter(ip("93.184.216.14")); p != nil || !full || c.room(ip("93.184.216.14")) {
			t.Errorf("one more stranger finds no room among the %s: %v, and others have it: %v", what, p == nil, full)
		}
		if p, full := c.enter(ip("94.1.0.1")); p != nil || full {
			t.Errorf("one from a network that has all it may finds no room among the %s: %v, and others have it: %v", what, p == nil, full)
		}
		for _, n := range known {
			for range c.each {
				if !c.room(n) {
					t.Fatalf("a network that is known has no room among the %s", what)
				}
				_, _ = c.enter(n)
			}
			if c.room(n) {
				t.Errorf("a network that is known has more %s than one may have", what)
			}
		}
		if some.leave(); len(c.held) != c.most-1 || c.strange != c.theirs-1 {
			t.Errorf("one of %d %s was given back, and %d are taken, %d of them by strangers", c.most, what, len(c.held), c.strange)
		}
	}
}

// TestWhoeverHoldsPlacesForNothingPays: two messages at once whose DNS server is silent are let
// pass. Behind them their network has a place for ten seconds in a minute, whichever way it
// divides them, and a customer with a /48 as much as two have. One that a model was asked about
// costs nothing.
func TestWhoeverHoldsPlacesForNothingPays(t *testing.T) {
	for _, c := range []struct {
		from  string // with the number of the message in it
		long  time.Duration
		share int
	}{
		{"94.1.2.%d", 500 * time.Millisecond, 1},
		{"94.1.2.%d", 5 * time.Second, 1},
		{"94.1.2.%d", 10 * time.Second, 1},
		{"2606:4700:0:%x::1", time.Second, 2},
		{"2606:4700:0:%x::1", 10 * time.Second, 2},
	} {
		synctest.Test(t, func(t *testing.T) {
			places := newCrowd(maxPlaces, placesOfNetwork, keptPlaces)
			var held time.Duration
			for start, i := time.Now(), 0; time.Since(start) < time.Hour; i++ {
				p, _ := places.enter(ip(fmt.Sprintf(c.from, i%200)))
				if p == nil {
					time.Sleep(time.Second)
					continue
				}
				time.Sleep(c.long)
				held += c.long
				p.pay()
				p.leave()
			}
			if share := time.Duration(c.share); held < share*9*time.Minute || held > share*11*time.Minute {
				t.Errorf("messages of %v each from %s held a place for %v of an hour", c.long, c.from, held)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		c, n := newCrowd(maxPlaces, placesOfNetwork, keptPlaces), ip("93.184.215.14")
		for range 2 {
			a, _ := c.enter(n)
			b, _ := c.enter(n)
			if a == nil || b == nil {
				t.Fatal("the first messages of a network have no place")
			}
			a.asked, b.asked = true, true
			time.Sleep(time.Minute)
			a.pay()
			b.pay()
			a.leave()
			b.leave()
		}
		if !c.room(n) || len(c.owes) != 0 {
			t.Errorf("a network pays for what a model was asked about: %v", c.owes)
		}
	})
}

// TestNobodyPaysForHisNeighbour: a hoster gives each customer a /64, and many of those are in one
// /48. One customer who holds places for nothing uses up no more than half of what that has.
func TestNobodyPaysForHisNeighbour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, eve, honest := newCrowd(maxPlaces, placesOfNetwork, keptPlaces), ip("2606:4700:0:1::1"), ip("2606:4700:0:2::1")
		for range 100 {
			if p, _ := c.enter(eve); p != nil {
				time.Sleep(10 * time.Second)
				p.pay()
				p.leave()
			}
			if !c.room(honest) {
				t.Fatal("a customer pays for his neighbour's messages")
			}
			time.Sleep(time.Second)
		}
	})
}

// TestTheLastPlaceIsTheLast: a new writer never has the last free place, and one that comes
// free while the email is read makes it none any more.
func TestTheLastPlaceIsTheLast(t *testing.T) {
	t.Parallel()
	c := newCrowd(2, 2, 0)
	n := ip("93.184.215.1")
	first, _ := c.enter(n)
	last, _ := c.enter(n)
	if first.isLast() || !last.isLast() {
		t.Errorf("the last free place was taken by the first: %v, by the second: %v", first.isLast(), last.isLast())
	}
	first.leave()
	if last.isLast() {
		t.Error("a place has come free, and the one before it is still the last")
	}
	if again, _ := c.enter(n); !again.isLast() {
		t.Error("the last free place was taken again, and nobody knows")
	}
}

// TestAPaceComesBack: thirty at once and no more, and then one for each two seconds. A wide
// network has as many as two others.
func TestAPaceComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pace := newPace(newOfNetwork, email.WideShare)
		for i := range newOfNetwork {
			if pace.Take("a", "a", 1) != nil {
				t.Fatalf("connection %d of %d was refused", i+1, newOfNetwork)
			}
		}
		if pace.Take("a", "a", 1) == nil {
			t.Error("there was no end to them")
		}
		if pace.Take("b", "b", 1) != nil {
			t.Error("another network pays for the first one's")
		}
		time.Sleep(2 * time.Second)
		if pace.Take("a", "a", 1) != nil || pace.Take("a", "a", 1) == nil {
			t.Error("two seconds later it is not one more")
		}

		opened := 0
		for i := range 1000 {
			if pace.Take("wide", fmt.Sprint(i%100), 1) == nil {
				opened++
			}
		}
		if opened != 2*newOfNetwork {
			t.Errorf("a wide network opened %d at once", opened)
		}
	})
}

// TestTheBookIsAskedOnceForAnAgent: whoever names an agent again hears what was said a moment
// ago, on whichever connection, and those who name him at one moment wait for one answer. Each
// agent has an answer of his own, and a failure is one too.
func TestTheBookIsAskedOnceForAnAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var r rooms
		asked := 0
		ask := func(o Outcome) func() verdict {
			return func() verdict {
				time.Sleep(time.Second)
				asked++
				return verdict{Outcome: o}
			}
		}
		maya, ben := email.Target{Agent: "maya"}, email.Target{Agent: "ben"}
		start := time.Now()
		var all sync.WaitGroup
		for range 50 {
			all.Go(func() {
				if v := r.of(maya, ask(LaterBook)); v.Outcome != LaterBook {
					t.Errorf("one of fifty hears %q", v.Outcome)
				}
			})
		}
		all.Wait()
		if took := time.Since(start); asked != 1 || took != time.Second {
			t.Errorf("fifty at once asked %d times and waited %v", asked, took)
		}
		if v := r.of(ben, ask("")); v.stands() || asked != 2 {
			t.Errorf("ben has the answer about maya: %+v", v)
		}
		if r.of(email.Target{Agent: "maya", Postmaster: true}, ask("")); asked != 3 {
			t.Error("postmaster has the answer about the agent who reads it")
		}
		time.Sleep(roomTime)
		if v := r.of(maya, ask("")); v.stands() || asked != 4 {
			t.Errorf("ten seconds later the answer is still %+v", v)
		}
		for i := range 3 * maxRooms {
			r.of(email.Target{Agent: fmt.Sprint(i)}, func() verdict { return verdict{} })
		}
		if len(r.kept) > maxRooms {
			t.Errorf("%d answers are kept", len(r.kept))
		}
	})
}
