package email

import (
	"net/netip"
	"testing"
)

// A NETWORK IS WHAT ONE OWNER CAN HAVE: whoever has one address of a block can have the others too. Of IPv6
// that is the 2^64 addresses that each customer of a hoster gets, beside that the /48 of a customer with a
// line of his own, and the /32 of a hoster. An address by itself is a network with nobody else in it.
func TestANetworkIsWhatOneOwnerCanHave(t *testing.T) {
	of := func(address string) Network { return NetworkOf(netip.MustParseAddr(address)) }
	is := func(blocks ...string) (n Network) {
		for i, block := range blocks {
			if block != "" {
				n[i] = netip.MustParsePrefix(block)
			}
		}
		return n
	}
	for address, want := range map[string]struct{ in, alone Network }{
		"93.184.215.14":        {is("93.184.215.14/32", "93.184.215.0/24"), is("", "93.184.215.14/32")},
		"::ffff:93.184.215.14": {is("93.184.215.14/32", "93.184.215.0/24"), is("", "93.184.215.14/32")}, // as a listener for both kinds names it
		"2606:4700:1:2::3": {is("2606:4700:1:2::3/128", "2606:4700:1:2::/64", "2606:4700:1::/48", "2606:4700::/32"),
			is("", "2606:4700:1:2::3/128")},
	} {
		got := of(address)
		if got != want.in || got.Alone() != want.alone {
			t.Errorf("%s is in %v, and by itself %v; want %v and %v", address, got, got.Alone(), want.in, want.alone)
		}
		if again := got.Alone().Alone(); again != want.alone {
			t.Errorf("%s by itself is another network once it is one: %v", address, again)
		}
	}
}
