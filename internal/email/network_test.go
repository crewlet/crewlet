package email

import (
	"maps"
	"net/netip"
	"testing"
)

// A NETWORK IS WHAT ONE OWNER HAS: whoever has one address of a block has the others too, so
// they count as one. Of IPv6 that is the 2^64 addresses that each customer of a hoster gets, and
// beside that the /48 that a customer with a line of his own has.
func TestANetworkIsWhatOneOwnerHas(t *testing.T) {
	of := func(address string) Network { return NetworkOf(netip.MustParseAddr(address)) }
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
		if of(other[0]).Near == of(other[1]).Near {
			t.Errorf("%s and %s are one network", other[0], other[1])
		}
	}
	if of("2606:4700::1").Wide != of("2606:4700:0:ffff::1").Wide || of("2606:4700::1").Wide == of("2606:4700:1::1").Wide {
		t.Error("what one customer may have of IPv6 is not a /48")
	}
	for address, want := range map[string]map[netip.Prefix]int{
		"93.184.215.14": {netip.MustParsePrefix("93.184.215.0/24"): 1},
		"2606:4700::1":  {netip.MustParsePrefix("2606:4700::/64"): 1, netip.MustParsePrefix("2606:4700::/48"): 2},
	} {
		if got := of(address).Parts(); !maps.Equal(got, want) {
			t.Errorf("%s counts in %v, want %v", address, got, want)
		}
	}
}
