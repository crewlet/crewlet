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
	// measured with, which hold 24 MB together at most.
	maxConnections = 200
	// maxOfNetwork is how many of them one network may have, so that nobody keeps everybody
	// else out from fewer than twenty, or from ten wide ones.
	maxOfNetwork = 10
	// newOfNetwork is how many one network may open at once, and in each minute behind that.
	// Ten messages fit into each, and a company takes 200 a day where it says nothing.
	newOfNetwork = 30
	// maxPlaces is how many messages may be read, proven and checked at once: twelve of
	// the longest ones are 300 MB on the disk. A check takes a few seconds, so that is a
	// hundred messages a minute.
	maxPlaces = 12
	// placesOfNetwork is how many of those one network may have.
	placesOfNetwork = 2
	// keptPlaces is how many of them are for networks that are known ([crowd.know]). Before a
	// message is proven nobody can tell whether a stranger wrote it, so its network stands for
	// him: strangers never have all, and four are two known networks beside each other.
	keptPlaces = 4
	// wideShare is how many networks a wide one counts as ([network.wide]). With no more than
	// one, a neighbour at a hoster could keep an honest server out.
	wideShare = 2
	// maxWrong is how many addresses that aren't there a client may name. Stalwart hangs up
	// after as many, and whoever tries names one by one needs a connection for each five.
	maxWrong = 5
)

// What a network pays for the places that its messages held and for which no model was asked,
// as where the DNS server that a stranger chose is slow or silent. The book counts none of them,
// so somebody who sends many would hold all places that he can have, for as long as he likes.
const (
	// payback is how much longer than that the network goes without: it has a place for ten
	// seconds of each minute, which is one message whose DNS server is silent.
	payback = 6
	// credit is how far it may be behind: with twenty seconds, two such messages at once.
	credit = payback * 20 * time.Second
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

// network is where a client is, as far as one owner has it.
type network struct {
	// near is what a hoster gives one customer. IPv4 he hands out in blocks of 256 addresses,
	// and of IPv6 a /64 to each.
	near netip.Prefix
	// wide is what one customer may have of IPv6: whoever has a line of his own has a /48
	// (RIPE-690, section 4.2.1), which is 65,536 of the others. Of IPv4 it is near.
	wide netip.Prefix
}

func networkOf(client netip.Addr) network {
	client = client.Unmap()
	of := func(bits int) netip.Prefix {
		p, _ := client.Prefix(bits) // no error: an address has as many bits
		return p
	}
	if client.Is6() {
		return network{near: of(64), wide: of(48)}
	}
	return network{near: of(24), wide: of(24)}
}

// parts are the networks that a client counts in, each with how many he may be there of those
// that one network may have.
func (n network) parts() map[netip.Prefix]int {
	if n.near == n.wide {
		return map[netip.Prefix]int{n.near: 1}
	}
	return map[netip.Prefix]int{n.near: 1, n.wide: wideShare}
}

// newPace is a limit of so many in a minute for each key, which may come all at once. A key
// is a scope, on which each of those below it has so many too, and all of them together share
// times as many.
func newPace(perMinute, share float64) *costlimit.Limiter {
	rate := perMinute / time.Minute.Seconds()
	return costlimit.New(costlimit.Rates{
		PrincipalRate: rate, PrincipalBurst: perMinute, ScopeRate: share * rate, ScopeBurst: share * perMinute,
	}, nil)
}

// crowd is how many are in at the moment, all together and of each network.
type crowd struct {
	most, each int // how many may be
	kept       int // how many of those are for networks that are known

	mu       sync.Mutex
	in       int
	strange  int // how many came from a network that was not known
	networks map[netip.Prefix]int
	// known grows by one with an email that is taken from somebody who is no stranger, of which
	// the budgets let some hundreds in a day.
	known map[netip.Prefix]bool
	owes  map[netip.Prefix]time.Time // when a network has paid for what it held
}

func newCrowd(most, each, kept int) *crowd {
	return &crowd{most: most, each: each, kept: kept, networks: map[netip.Prefix]int{}, known: map[netip.Prefix]bool{},
		owes: map[netip.Prefix]time.Time{}}
}

// place is one that is in.
type place struct {
	crowd   *crowd
	network network
	since   time.Time
	strange bool // its network was not known when it was taken
	last    bool // it was the last free one when it was taken
	holders int  // how many still need it
	// asked is whether a model was asked about its message, which the book counts. It is the
	// talk's own.
	asked bool
}

// room is whether one more from n would be let in now.
func (c *crowd) room(n network) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	one, _ := c.counted(n)
	return one
}

// counted is whether one more from n may come in, and full whether nobody may.
func (c *crowd) counted(n network) (one, full bool) {
	if c.in >= c.most {
		return false, true
	}
	if !c.known[n.near] && c.strange >= c.most-c.kept {
		return false, false
	}
	for part, share := range n.parts() {
		if c.networks[part] >= share*c.each || time.Until(c.owes[part]) > credit {
			return false, false
		}
	}
	return true, false
}

// enter lets one more in, until [place.leave]. Without room for it there is no place, and
// full is whether that is so for everybody.
func (c *crowd) enter(n network) (p *place, full bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	one, full := c.counted(n)
	if !one {
		return nil, full
	}
	c.in++
	for part := range n.parts() {
		c.networks[part]++
	}
	p = &place{crowd: c, network: n, since: time.Now(), strange: !c.known[n.near], last: c.in == c.most, holders: 1}
	if p.strange {
		c.strange++
	}
	return p, false
}

// know says that somebody writes from n who is no stranger: one of the company's own, or
// whom an agent has answered.
func (c *crowd) know(n network) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.known[n.near] = true
}

// hold has p stay for one more, who leaves it too.
func (p *place) hold() {
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	p.holders++
}

// pay has the network of p pay for the time in which it held p, but where a model was asked.
func (p *place) pay() {
	if p.asked {
		return
	}
	c := p.crowd
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for n, until := range c.owes {
		if !until.After(now) {
			delete(c.owes, n)
		}
	}
	for part, share := range p.network.parts() {
		if c.owes[part].Before(now) {
			c.owes[part] = now
		}
		c.owes[part] = c.owes[part].Add(payback * now.Sub(p.since) / time.Duration(share))
	}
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
	if p.strange {
		c.strange--
	}
	for part := range p.network.parts() {
		if c.networks[part]--; c.networks[part] == 0 {
			delete(c.networks, part)
		}
	}
}

// isLast is whether p took the last free place, and none has come free since.
func (p *place) isLast() bool {
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	return p.last && p.crowd.in == p.crowd.most
}
