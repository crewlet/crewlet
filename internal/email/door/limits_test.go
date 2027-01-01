package door

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// ip is the network of an address.
func ip(address string) email.Network { return email.NetworkOf(netip.MustParseAddr(address)) }

// TestThePageHasTheBounds: an operator goes by what it says of how much one address may have at once, and each block
// around it.
func TestThePageHasTheBounds(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "concepts", "email.md"))
	if err != nil {
		t.Fatal(err)
	}
	c, p := connectionsOf, placesOf
	for _, want := range []string{
		fmt.Sprintf("One mail server takes %d connections at once and checks %d emails at once.", MaxConnections, maxPlaces),
		fmt.Sprintf("| One address | %d | %d, then one every four seconds | %d |\n"+
			"| Its network: 256 addresses of IPv4, a /64 of IPv6 | %d | %d, then one every two seconds | %d |\n"+
			"| A /48 of IPv6, which one customer can have whole | %d | %d, then one a second | %d |\n"+
			"| A /32 of IPv6, the least that a hoster gets | %d | | %d |\n",
			c[email.Host], newOfAddress, p[email.Host], c[email.Near], newOfNetwork, p[email.Near],
			c[email.Wide], 2*newOfNetwork, p[email.Wide], c[email.Far], p[email.Far]),
		fmt.Sprintf("So %d connections and four places are kept for addresses", keptConnections),
	} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the page doesn't say\n%s", want)
		}
	}
	if time.Minute/newOfAddress != 4*time.Second || time.Minute/newOfNetwork != 2*time.Second || keptPlaces != 4 {
		t.Error("what the page says in words is another number here")
	}
}

// TestACrowdHoldsNobodyTwice: a place is one until it is given back, and then it is free
// again, for the network too.
func TestACrowdHoldsNobodyTwice(t *testing.T) {
	t.Parallel()
	c := newCrowd(3, bounds{2, 2}, 0)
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

// TestAHosterLeavesRoomForOthers: whoever has all of a hoster's IPv6 comes from another /48 each time, of which
// that has 65,536. All in it together leave something of what strangers may have to everybody else, and one
// customer with a /48 leaves something of the hoster's to the others there.
func TestAHosterLeavesRoomForOthers(t *testing.T) {
	t.Parallel()
	d := newWorld(t).door()
	for what, c := range map[string]struct {
		*crowd
		customers, hosters int
	}{
		"connections":         {d.connections, 20, 90},
		"places at the check": {d.places, 4, 6},
	} {
		in := 0
		fill := func(from string) {
			t.Helper()
			for i := range 500 {
				if p, full := c.enter(ip(fmt.Sprintf(from, i))); p != nil {
					in++
				} else if full {
					t.Fatalf("those from %s have %d %s, and hear that others have the rest", from, in, what)
				}
			}
		}
		if fill("2606:4700:1:%x::1"); in != c.customers {
			t.Errorf("a customer with a /48 has %d %s, want %d", in, what, c.customers)
		}
		if !c.room(ip("2606:4700:2::1")) {
			t.Errorf("beside him another customer of his hoster finds no room among the %s", what)
		}
		if fill("2606:4700:%x::1"); in != c.hosters {
			t.Errorf("all that one hoster has of IPv6 has %d %s, want %d", in, what, c.hosters)
		}
		if !c.room(ip("2606:4701::1")) || !c.room(ip("94.1.1.1")) {
			t.Errorf("beside them others find no room among the %s", what)
		}
	}
}

// TestOneAddressNeverHasAllOfItsNetwork: a neighbour at the same hoster can be anybody. By himself he has half of the
// connections that their network may have, however fast he comes back, so an honest server beside him gets in.
func TestOneAddressNeverHasAllOfItsNetwork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, eve, honest := newWorld(t).door(), ip("94.1.1.1"), ip("94.1.1.2")
		opened := func(n email.Network) (many int) {
			for d.mayConnect(n) {
				many++
			}
			return many
		}
		for range 3 {
			if his, theirs := opened(eve), opened(honest); his != newOfAddress || theirs != newOfNetwork-newOfAddress {
				t.Errorf("one address opens %d connections at once, and the one beside it %d after that, want %d of %d", his, theirs, newOfAddress, newOfNetwork)
			}
			time.Sleep(time.Minute)
		}
		for range maxOfNetwork {
			_, _ = d.connections.enter(eve)
		}
		if held := len(d.connections.held); held != maxOfNetwork/2 || !d.connections.room(honest) {
			t.Errorf("one address has %d connections of the %d of its network, and the one beside it finds room: %v",
				held, maxOfNetwork, d.connections.room(honest))
		}
	})
}

// TestAKnownAddressCountsByItself: from the moment on in which one of the company's own has written from an address,
// nothing that its neighbours do takes from what it may have, and what it had before is no longer theirs either.
// THEY CAN BE ANYBODY, so knowing it makes none of them known: they have half of what is kept, as a large mail
// service sends from the next address each time, and never the other half.
func TestAKnownAddressCountsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for of, neighbours := range map[string]string{"94.3.9.1": "94.3.9.%d", "2606:4700:0:9::1": "2606:4700:0:9::%x"} {
			d, known := newWorld(t).door(), ip(of)
			for _, c := range []*crowd{d.connections, d.places} {
				early, _ := c.enter(known)
				c.know(known)
				for i := range 100 { // and of its network they have all that this may
					_, _ = c.enter(ip(fmt.Sprintf(neighbours, 2+i)))
				}
				if held := len(c.held) - 1; held != c.each[email.Near] {
					t.Errorf("the neighbours of %s have %d of the %d that a network may have, beside its own", of, held, c.each[email.Near])
				}
				its := []*place{early}
				for range c.each[email.Near] {
					if p, _ := c.enter(known); p != nil {
						its = append(its, p)
					}
				}
				if len(its) != c.each[email.Near] {
					t.Errorf("beside its neighbours %s has %d, want the %d that a network may have", of, len(its), c.each[email.Near])
				}
				for i := range 250 { // strangers have all that they can
					_, _ = c.enter(ip(fmt.Sprintf("95.1.%d.%d", i%25, i/25)))
				}
				if c.room(ip("95.2.1.1")) {
					t.Fatal("premise: strangers find no room")
				}
				theirs := 0
				for i := range 100 {
					if p, _ := c.enter(ip(fmt.Sprintf(neighbours, 102+i))); p != nil {
						theirs++
					}
				}
				if theirs != 0 {
					t.Errorf("neighbours of %s who had all of their network's have %d more", of, theirs)
				}
				for _, p := range its {
					p.leave()
				}
				if len(c.held) >= c.most-c.kept/2 || !c.room(known) {
					t.Errorf("with %d of %d taken, %s finds room: %v", len(c.held), c.most, of, c.room(known))
				}
			}
			if !d.mayConnect(known) {
				t.Fatal("premise: it has opened nothing yet")
			}
			for i := range 100 {
				d.mayConnect(ip(fmt.Sprintf(neighbours, 2+i%5)))
			}
			opened := 1
			for d.mayConnect(known) {
				opened++
			}
			if opened != newOfNetwork {
				t.Errorf("%s opens %d connections at once beside its neighbours, want the %d of a network", of, opened, newOfNetwork)
			}
		}
	})
}

// TestTheTextOfAKnownAddressCountsByItself: an email's text lies on the disk before its check, and how much of it may
// goes by address and by block too. One from an address that is known counts for that alone, or its neighbours could
// take what it may have.
//
// Mutation, red: count each for the whole network.
func TestTheTextOfAKnownAddressCountsByItself(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"94.3.9.1", "2606:4700:0:9::1"} {
		w := newWorld(t)
		d, letter := w.door(), letterTo("maya")
		letter.client = netip.MustParseAddr(from)
		w.hears(brings(d, letter), Accepted)
		d.know(ip(from))
		letter.text = strings.NewReader(question)
		w.hears(brings(d, letter), Again)
		if want := []email.Network{ip(from), ip(from).Alone()}; !slices.Equal(w.texts, want) {
			t.Errorf("two texts from %s, which is known from the second on, count as %v, want %v", from, w.texts, want)
		}
	}
}

// TestTheNeighbourOfAKnownOneHasHalfOfWhatIsKept once strangers have all of theirs, whichever addresses near a known
// one they come from.
func TestTheNeighbourOfAKnownOneHasHalfOfWhatIsKept(t *testing.T) {
	t.Parallel()
	d := newWorld(t).door()
	for _, c := range []*crowd{d.connections, d.places} {
		for i := range 10 {
			c.know(ip(fmt.Sprintf("94.3.%d.1", i)))
		}
		for i := range 500 {
			_, _ = c.enter(ip(fmt.Sprintf("95.1.%d.%d", i%50, i/50)))
		}
		if len(c.held) != c.most-c.kept {
			t.Fatalf("premise: strangers have %d of %d", len(c.held), c.most)
		}
		theirs := 0
		for i := range 100 {
			if p, _ := c.enter(ip(fmt.Sprintf("94.3.%d.%d", i%10, 2+i/10))); p != nil {
				theirs++
			}
		}
		if theirs != c.kept/2 {
			t.Errorf("neighbours of known ones have %d of the %d that are kept, want half", theirs, c.kept)
		}
		if !c.room(ip("94.3.1.1")) {
			t.Error("and a known one finds no room any more")
		}
	}
}

// TestOnlyTheNetworkOfAKnownOneIsNear: over IPv6 that is its /64. The next one in the same /48 can be another
// customer's, and has nothing of what is kept for the addresses beside a known one.
//
// Mutation, red: take whoever is in its /48 for a neighbour too.
func TestOnlyTheNetworkOfAKnownOneIsNear(t *testing.T) {
	t.Parallel()
	d := newWorld(t).door()
	for what, c := range map[string]*crowd{"connections": d.connections, "places at the check": d.places} {
		c.know(ip("2606:4700:0:1::1"))
		for i := range 500 { // strangers have all that they can
			_, _ = c.enter(ip(fmt.Sprintf("95.1.%d.%d", i%50, i/50)))
		}
		for from, want := range map[string]bool{
			"2606:4700:0:1::2": true,  // in its /64
			"2606:4700:0:2::1": false, // in its /48
			"2606:4700:1::1":   false, // in its /32
			"94.1.1.1":         false,
		} {
			if c.room(ip(from)) != want {
				t.Errorf("once strangers have their whole part of the %s, %s finds room beside the known one: %v", what, from, !want)
			}
		}
	}
}

// TestStrangersNeverHaveAll: before a message is proven its address stands for whoever wrote it. Those
// that nobody known has written from leave a part of the connections and of the places at the check,
// however many they are, and hear that others have the rest and not that they have too much themselves.
// Two addresses that are known have that part, with as much as one network may have.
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
			for n := range 12 {
				if p, _ := c.enter(ip(fmt.Sprintf("94.1.%d.%d", i, 1+n%2))); p != nil {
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
			for range c.each[email.Near] {
				if !c.room(n) {
					t.Fatalf("an address that is known has no room among the %s", what)
				}
				_, _ = c.enter(n)
			}
			if c.room(n) {
				t.Errorf("an address that is known has more %s than a network may have", what)
			}
		}
		if some.leave(); len(c.held) != c.most-1 || c.strange != c.theirs-1 {
			t.Errorf("one of %d %s was given back, and %d are taken, %d of them by strangers", c.most, what, len(c.held), c.strange)
		}
	}
}

// TestWhoeverHoldsPlacesForNothingPays: two messages at once whose DNS server is silent are let
// pass. Behind them their network has a place for ten seconds in a minute, whichever way it
// divides them, one address by itself for half of that, and a customer with a /48 for twice as
// long. One that a model was asked about costs nothing.
func TestWhoeverHoldsPlacesForNothingPays(t *testing.T) {
	for _, c := range []struct {
		from string // the number of the message goes in for the %
		long time.Duration
		want time.Duration
	}{
		{"94.1.2.%d", 500 * time.Millisecond, 10 * time.Minute},
		{"94.1.2.%d", 5 * time.Second, 10 * time.Minute},
		{"94.1.2.%d", 10 * time.Second, 10 * time.Minute},
		{"94.1.2.3", time.Second, 5 * time.Minute},
		{"94.1.2.3", 10 * time.Second, 5 * time.Minute},
		{"2606:4700:0:%x::1", time.Second, 20 * time.Minute},
		{"2606:4700:0:%x::1", 10 * time.Second, 20 * time.Minute},
	} {
		synctest.Test(t, func(t *testing.T) {
			places := newCrowd(maxPlaces, placesOf, keptPlaces)
			var held time.Duration
			for start, i := time.Now(), 0; time.Since(start) < time.Hour; i++ {
				from := c.from
				if strings.Contains(from, "%") {
					from = fmt.Sprintf(from, i%200)
				}
				p, _ := places.enter(ip(from))
				if p == nil {
					time.Sleep(time.Second)
					continue
				}
				time.Sleep(c.long)
				held += c.long
				p.pay()
				p.leave()
			}
			if held < c.want*9/10 || held > c.want*11/10 {
				t.Errorf("messages of %v each from %s held a place for %v of an hour, want %v", c.long, c.from, held, c.want)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		c, n := newCrowd(maxPlaces, placesOf, keptPlaces), ip("93.184.215.14")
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

// TestHowLongANeighbourIsKeptOut: a hoster gives each customer a /64, and many of those are in one /48, or one
// address out of 256. WITH ONE MESSAGE AT A TIME, whose proof has twenty seconds, nobody keeps the one beside him out:
// he uses up no more than half of what the two have. Two at once from one address have both places of its network,
// which pays for both. So the address beside it finds none for some of the time, and for more of it where each takes
// longer. In the next network one is free all the while.
func TestHowLongANeighbourIsKeptOut(t *testing.T) {
	for _, c := range []struct {
		from, beside string
		atOnce       int
		each         time.Duration
		without      int // percent of an hour
	}{
		{"94.1.1.1", "94.1.1.2", 1, 20 * time.Second, 0},
		{"2606:4700:0:1::1", "2606:4700:0:2::1", 1, 20 * time.Second, 0},
		{"94.1.1.1", "94.1.1.2", 2, 10 * time.Second, 4},
		{"94.1.1.1", "94.1.1.2", 2, 20 * time.Second, 31},
		{"94.1.1.1", "94.1.2.1", 2, 20 * time.Second, 0},
		{"2606:4700:0:1::1", "2606:4700:0:2::1", 2, 20 * time.Second, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			places, from, beside := newCrowd(maxPlaces, placesOf, keptPlaces), ip(c.from), ip(c.beside)
			var all sync.WaitGroup
			defer all.Wait()
			start := time.Now()
			for range c.atOnce {
				all.Go(func() {
					for time.Since(start) < time.Hour {
						if p, _ := places.enter(from); p != nil {
							time.Sleep(c.each)
							p.pay()
							p.leave()
						}
						time.Sleep(time.Second)
					}
				})
			}
			without := 0
			time.Sleep(time.Second / 2) // between two seconds, when nobody comes or goes
			for range 3600 {
				if !places.room(beside) {
					without++
				}
				time.Sleep(time.Second)
			}
			if got := without * 100 / 3600; got != c.without {
				t.Errorf("beside %d messages at once of %v each from %s there is no place for %s for %d percent of an hour, want %d",
					c.atOnce, c.each, c.from, c.beside, got, c.without)
			}
		})
	}
}

// TestTheLastPlaceIsTheLast: a new writer never has the last free place, and one that comes
// free while the email is read makes it none any more.
func TestTheLastPlaceIsTheLast(t *testing.T) {
	t.Parallel()
	c := newCrowd(2, bounds{2, 2}, 0)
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
		pace := newPace(newOfNetwork, 2)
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
