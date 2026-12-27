package email

import "net/netip"

// Network is where a mail server is, as far as one owner has it. Whoever has one address of a
// block has them all, so what a stranger may take at once is counted by this, and never by
// his address.
type Network struct {
	// Near is what a hoster gives one customer. IPv4 he hands out in blocks of 256 addresses,
	// and of IPv6 a /64 to each.
	Near netip.Prefix
	// Wide is what one customer may have of IPv6: whoever has a line of his own has a /48
	// (RIPE-690, section 4.2.1), which is 65,536 of the others. Of IPv4 it is Near.
	Wide netip.Prefix
}

// WideShare is how many networks a wide one counts as. With no more than one, a neighbour at a
// hoster could keep an honest server out.
const WideShare = 2

// NetworkOf is where client is.
func NetworkOf(client netip.Addr) Network {
	client = client.Unmap()
	of := func(bits int) netip.Prefix {
		p, _ := client.Prefix(bits) // no error: an address has as many bits
		return p
	}
	if client.Is6() {
		return Network{Near: of(64), Wide: of(48)}
	}
	return Network{Near: of(24), Wide: of(24)}
}

// Parts are the networks that a client counts in, each with how many times it may have what
// one network may.
func (n Network) Parts() map[netip.Prefix]int {
	if n.Near == n.Wide {
		return map[netip.Prefix]int{n.Near: 1}
	}
	return map[netip.Prefix]int{n.Near: 1, n.Wide: WideShare}
}
