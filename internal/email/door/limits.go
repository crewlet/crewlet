package door

import (
	"net/netip"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/costlimit"
)

// How much there may be at once on this server. Each is a constant, since no company has a
// reason to want another one. What a company does want to say is in its email budgets.
const (
	// maxConnections is how many connections there may be: as many as smtptalk was
	// measured with, which hold 14 MB together.
	maxConnections = 200
	// maxOfNetwork is how many of them one network may have, so that nobody keeps everybody
	// else out from fewer than twenty.
	maxOfNetwork = 10
	// newPerMinute is how many one network may open in a minute, and all of them at once.
	// Ten messages fit into each, and a company takes 200 a day where it says nothing.
	newPerMinute = 30
	// maxPlaces is how many messages may be proven, read and checked at once: twelve of
	// the longest ones are 300 MB on the disk. A check takes a few seconds, so that is a
	// hundred messages a minute.
	maxPlaces = 12
	// placesOfNetwork is how many of those one network may have.
	placesOfNetwork = 2
	// maxWrong is how many addresses that aren't there a client may name. Stalwart hangs up
	// after as many, and whoever tries names one by one needs a connection for each five.
	maxWrong = 5
)

// How long a client waits for an answer.
const (
	// answerTime is the longest wait for each answer before the text. What is asked for one
	// stands in this server's memory and its database, so whatever takes longer hangs, and a
	// connection that waits for it is one of maxConnections.
	answerTime = 5 * time.Second
	// clockTime is the time for a message, from its last byte to its answer. RFC 5321 has the
	// other server wait ten minutes (section 4.5.3.2.6), but Postal and mox hang up after 30
	// seconds.
	clockTime = 25 * time.Second
	// saveTime is the end of the clock, in which nothing is asked any more and the message is
	// saved. The broker gives a record up after five seconds.
	saveTime = 5 * time.Second
	// wordTime is how long the door waits for the check. Two models, one after the other,
	// need three to six seconds: measured on 27 December 2026.
	wordTime = 15 * time.Second
	// checkTime is how long a check may take, whether the door still waits for it or not:
	// what one closed question to a model has everywhere in the engine.
	checkTime = 90 * time.Second
)

// networkOf is the network that an address belongs to, as far as one owner has it: hosters
// hand out IPv4 in blocks of 256 and give each customer 2^64 addresses of IPv6.
func networkOf(client netip.Addr) netip.Prefix {
	bits := 24
	if client = client.Unmap(); client.Is6() {
		bits = 64
	}
	network, _ := client.Prefix(bits) // no error: an address has as many bits
	return network
}

// newPace is a limit of so many in a minute for each key, which may come all at once. A key
// is a scope of its own there, with nobody else on it.
func newPace(perMinute float64) *costlimit.Limiter {
	rate := perMinute / time.Minute.Seconds()
	return costlimit.New(costlimit.Rates{
		PrincipalRate: rate, PrincipalBurst: perMinute, ScopeRate: rate, ScopeBurst: perMinute,
	}, nil)
}

// crowd is how many are in at the moment, all together and of each network.
type crowd struct {
	most, each int // how many may be

	mu       sync.Mutex
	in       int
	networks map[netip.Prefix]int
}

func newCrowd(most, each int) *crowd {
	return &crowd{most: most, each: each, networks: map[netip.Prefix]int{}}
}

// place is one that is in.
type place struct {
	crowd   *crowd
	network netip.Prefix
	last    bool // it was the last free one when it was taken
	holders int  // how many still need it
}

// room is whether one more from network would be let in now.
func (c *crowd) room(network netip.Prefix) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	one, _ := c.counted(network)
	return one
}

// counted is whether one more from network may come in, and full whether nobody may.
func (c *crowd) counted(network netip.Prefix) (one, full bool) {
	full = c.in >= c.most
	return !full && c.networks[network] < c.each, full
}

// enter lets one more in, until [place.leave]. Without room for it there is no place, and
// full is whether that is so for everybody.
func (c *crowd) enter(network netip.Prefix) (p *place, full bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	one, full := c.counted(network)
	if !one {
		return nil, full
	}
	c.in++
	c.networks[network]++
	return &place{crowd: c, network: network, last: c.in == c.most, holders: 1}, false
}

// hold has p stay for one more, who leaves it too.
func (p *place) hold() {
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	p.holders++
}

// leave gives p back, once everybody who holds it has.
func (p *place) leave() {
	c := p.crowd
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.holders--; p.holders > 0 {
		return
	}
	c.in--
	if c.networks[p.network]--; c.networks[p.network] == 0 {
		delete(c.networks, p.network)
	}
}

// isLast is whether p took the last free place, and none has come free since.
func (p *place) isLast() bool {
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	return p.last && p.crowd.in == p.crowd.most
}
