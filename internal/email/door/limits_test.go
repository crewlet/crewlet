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

// TestANetworkIsWhatOneOwnerHas: whoever has one address of a block has the others too, so
// they count as one. Of IPv6 that is the 2^64 addresses that each customer of a hoster gets, and
// beside that the /48 that a customer with a line of his own has.
func TestANetworkIsWhatOneOwnerHas(t *testing.T) {
	t.Parallel()
	of := func(address string) network { return networkOf(netip.MustParseAddr(address)) }
	for _, same := range [][2]string{
		{"93.184.215.14", "93.184.215.255"},
		{"93.184.215.14", "::ffff:93.184.215.14"}, // as a listener for both kinds names it
		{"2606:4700::1", "2606:4700::ffff:ffff:ffff:ffff"},
	} {
		if of(same[0]) != of(same[1]) {
			t.Errorf("%s and %s are two networks", same[0], same[1])
		}
	}
	for _, other := range [][2]string{{"93.184.215.14", "93.184.214.14"}, {"2606:4700::1", "2606:4700:0:1::1"}} {
		if of(other[0]).near == of(other[1]).near {
			t.Errorf("%s and %s are one network", other[0], other[1])
		}
	}
	if of("2606:4700::1").wide != of("2606:4700:0:ffff::1").wide || of("2606:4700::1").wide == of("2606:4700:1::1").wide {
		t.Error("what one customer may have of IPv6 is not a /48")
	}
	for _, n := range []network{of("93.184.215.14"), of("2606:4700::1")} {
		if !n.near.IsValid() || !n.wide.IsValid() {
			t.Error("an address has no network, so nothing is counted for it")
		}
	}
}

// ip is the network of an address.
func ip(address string) network { return networkOf(netip.MustParseAddr(address)) }

// TestACrowdHoldsNobodyTwice: a place is one until it is given back, and then it is free
// again, for the network too.
func TestACrowdHoldsNobodyTwice(t *testing.T) {
	t.Parallel()
	c := newCrowd(3, 2, 0)
	a, b, d := ip("93.184.215.1"), ip("2606:4700::1"), ip("93.184.217.1")
	enter := func(n network, want, wantFull bool) *place {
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
	if c.in != 0 || c.strange != 0 || len(c.networks) != 0 {
		t.Errorf("all have left, and there are %d, %d of them strange, of %d networks", c.in, c.strange, len(c.networks))
	}
}

// TestAWideNetworkIsTwo: a customer who has 65,536 networks of IPv6 has no more than two of
// them would, and his neighbour on another line loses nothing by him.
func TestAWideNetworkIsTwo(t *testing.T) {
	t.Parallel()
	c := newCrowd(maxConnections, maxOfNetwork, 0)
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

// TestStrangersNeverHaveAllPlaces: before a message is proven its network stands for whoever
// wrote it. Those that nobody known has written from leave four places, however many they are,
// and one that is known has them.
func TestStrangersNeverHaveAllPlaces(t *testing.T) {
	t.Parallel()
	c := newCrowd(maxPlaces, placesOfNetwork, keptPlaces)
	for i := range 20 {
		c.enter(ip(fmt.Sprintf("94.1.%d.1", i)))
		c.enter(ip(fmt.Sprintf("94.1.%d.2", i)))
	}
	if c.in != maxPlaces-keptPlaces {
		t.Errorf("strangers have %d places", c.in)
	}
	known, strange := ip("93.184.215.14"), ip("93.184.216.14")
	c.know(known)
	if !c.room(known) || c.room(strange) {
		t.Errorf("there is room for the known one: %v, for another stranger: %v", c.room(known), c.room(strange))
	}
	p, _ := c.enter(known)
	if p.leave(); c.strange != maxPlaces-keptPlaces {
		t.Errorf("the known one has left, and %d strangers are in", c.strange)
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
		pace := newPace(newOfNetwork, wideShare)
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
