package door

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

// TestANetworkIsWhatOneOwnerHas: whoever has one address of a block has the others too, so
// they count as one. Of IPv6 that is the 2^64 addresses each customer gets.
func TestANetworkIsWhatOneOwnerHas(t *testing.T) {
	t.Parallel()
	of := func(address string) netip.Prefix { return networkOf(netip.MustParseAddr(address)) }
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
		if of(other[0]) == of(other[1]) {
			t.Errorf("%s and %s are one network", other[0], other[1])
		}
	}
	if !of("93.184.215.14").IsValid() || !of("2606:4700::1").IsValid() {
		t.Error("an address has no network, so nothing is counted for it")
	}
}

// TestACrowdHoldsNobodyTwice: a place is one until it is given back, and then it is free
// again, for the network too.
func TestACrowdHoldsNobodyTwice(t *testing.T) {
	t.Parallel()
	c := newCrowd(3, 2)
	a, b, d := netip.MustParsePrefix("93.184.215.0/24"), netip.MustParsePrefix("93.184.216.0/24"), netip.MustParsePrefix("93.184.217.0/24")
	enter := func(network netip.Prefix, want, wantFull bool) *place {
		t.Helper()
		if one, full := c.room(network); one != want || full != wantFull {
			t.Errorf("room says %v, %v; want %v, %v", one, full, want, wantFull)
		}
		p, full := c.enter(network)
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
	if c.in != 0 || len(c.networks) != 0 {
		t.Errorf("all have left, and there are %d of %d networks", c.in, len(c.networks))
	}
}

// TestTheLastPlaceIsTheLast: a new writer never has the last free place, and one that comes
// free while the email is read makes it none any more.
func TestTheLastPlaceIsTheLast(t *testing.T) {
	t.Parallel()
	c := newCrowd(2, 2)
	network := netip.MustParsePrefix("93.184.215.0/24")
	first, _ := c.enter(network)
	last, _ := c.enter(network)
	if first.isLast() || !last.isLast() {
		t.Errorf("the last free place was taken by the first: %v, by the second: %v", first.isLast(), last.isLast())
	}
	first.leave()
	if last.isLast() {
		t.Error("a place has come free, and the one before it is still the last")
	}
	if again, _ := c.enter(network); !again.isLast() {
		t.Error("the last free place was taken again, and nobody knows")
	}
}

// TestAPaceComesBack: thirty at once and no more, and then one for each two seconds.
func TestAPaceComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pace := newPace(newPerMinute)
		for i := range newPerMinute {
			if pace.Take("a", "", 1) != nil {
				t.Fatalf("connection %d of %d was refused", i+1, newPerMinute)
			}
		}
		if pace.Take("a", "", 1) == nil {
			t.Error("there was no end to them")
		}
		if pace.Take("b", "", 1) != nil {
			t.Error("another network pays for the first one's")
		}
		time.Sleep(2 * time.Second)
		if pace.Take("a", "", 1) != nil || pace.Take("a", "", 1) == nil {
			t.Error("two seconds later it is not one more")
		}
	})
}
