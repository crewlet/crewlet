package email

import "net/netip"

// Network is where a mail server is: its address, and the blocks of addresses around it, by the four
// below. WHOEVER HAS ONE ADDRESS OF A BLOCK CAN HAVE OTHERS IN IT, so what a stranger may take at once is
// counted by each of them. One that says nothing about an address is not valid.
type Network [4]netip.Prefix

// The blocks of a [Network], each inside the next one.
const (
	// Host is the address itself. Others in the same block can be other people's, so one alone may
	// never have all that the block may.
	Host = iota
	// Near is what a hoster gives one customer. IPv4 he hands out in blocks of 256 addresses, and of
	// IPv6 a /64 to each.
	Near
	// Wide is what one customer may have of IPv6: whoever has a line of his own has a /48 (RIPE-690,
	// section 4.2.1), which is 65,536 of the others.
	Wide
	// Far is the least of IPv6 that a hoster gets (RIPE-738, section 4.3), which is 65,536 of those
	// again. Whoever has one whole has them all.
	Far
)

// NetworkOf is where client is.
func NetworkOf(client netip.Addr) Network {
	client = client.Unmap()
	of := func(bits int) netip.Prefix {
		p, _ := client.Prefix(bits) // no error: an address has as many bits
		return p
	}
	if client.Is6() {
		return Network{of(128), of(64), of(48), of(32)}
	}
	return Network{Host: of(32), Near: of(24)}
}

// Alone is a network that has only this address in it: what one counts as whose neighbours are to
// have no part in what it may.
func (n Network) Alone() Network {
	if !n[Host].IsValid() {
		return n
	}
	return Network{Near: n[Host]}
}
