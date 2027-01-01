package door

import (
	"net/netip"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/email"
)

// How much there may be at once on this server. Each is a constant, since no company has a
// reason to want another one. What a company does want to say is in its email budgets.
const (
	// MaxConnections is how many connections there may be: as many as smtptalk was
	// measured with, which hold 70 MB together at most.
	MaxConnections = 200
	// maxOfNetwork is how many of them one network may have, so that nobody keeps all other
	// strangers out from fewer than eighteen, or from nine wide ones.
	maxOfNetwork = 10
	// keptConnections is how many of them are for addresses that are known ([crowd.know]), so that
	// strangers never keep out those the company wants to hear from. The neighbours of these may have half
	// of them ([crowd.counted]), and the other half is as many as one that is known may have.
	keptConnections = 2 * maxOfNetwork
	// newOfNetwork is how many one network may open at once, and in each minute behind that.
	// Ten messages fit into each, and a company takes 200 a day where it says nothing.
	newOfNetwork = 30
	// newOfAddress is how many of those one address may.
	newOfAddress = newOfNetwork / 2
	// maxPlaces is how many messages may be read, proven and checked at once: twelve of
	// the longest ones are 300 MB on the disk. A check takes a few seconds, so that is a
	// hundred messages a minute.
	maxPlaces = 12
	// placesOfNetwork is how many of those one network may have.
	placesOfNetwork = 2
	// keptPlaces is how many of them are for addresses that are known ([crowd.know]), in the same two
	// halves. Before a message is proven nobody can tell whether a stranger wrote it, so its address
	// stands for him: strangers never have all.
	keptPlaces = 2 * placesOfNetwork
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

// bounds are how much of something one address may have, and each block around it ([email.Network]).
// Zero is no bound.
type bounds [4]int

// ONE ADDRESS HAS HALF OF WHAT ITS NETWORK MAY, and one network half of what a wide one may, since a
// neighbour at the same hoster could else keep an honest server out by himself. All that one hoster has of
// IPv6 has a bound as well, since every /48 in it can be had by one customer. It is more than such a one may
// have, or he would keep out all others there, and less than strangers may have together.
var (
	connectionsOf = bounds{maxOfNetwork / 2, maxOfNetwork, 2 * maxOfNetwork, (MaxConnections - keptConnections) / 2}
	// placesOf lets one address have both places of its network, since a mail server may well bring two
	// messages at once. What it holds them for in vain weighs twice for it instead. Of the eight places that
	// strangers may have a /48 has four, so a /32 has six.
	placesOf = bounds{placesOfNetwork, placesOfNetwork, 2 * placesOfNetwork, 3 * placesOfNetwork}
	paysBack = bounds{2 * payback, payback, payback / 2}
)

// How long a client waits for an answer.
const (
	// answerTime is the longest wait for each answer before the text. What is asked for one
	// stands in this server's memory and its database, so whatever takes longer hangs, and a
	// connection that waits for it is one of MaxConnections.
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
)

// newPace is a limit of so many in a minute for each key, which may come all at once. A key
// is a scope, on which each of those below it has so many too, and all of them together share
// times as many.
func newPace(perMinute, share float64) *costlimit.Limiter {
	rate := perMinute / time.Minute.Seconds()
	return costlimit.New(costlimit.Rates{
		PrincipalRate: rate, PrincipalBurst: perMinute, ScopeRate: share * rate, ScopeBurst: share * perMinute,
	}, nil)
}

// crowd is how many are in at the moment, all together, of each address and of each block around it.
type crowd struct {
	most    int    // how many may be
	each    bounds // how many of one address and of each block
	kept    int    // how many of those that may be are for addresses that are known
	atCheck bool   // whether they are the places at the check, and not the connections

	mu       sync.Mutex
	held     map[*place]struct{}
	strange  int // how many of them are strangers'
	networks map[netip.Prefix]int
	// known are the addresses that somebody has written from who is no stranger, and around the blocks that
	// these are in. Both grow with an email that is taken from such a one, of which the budgets let some
	// hundreds in a day.
	known, around map[netip.Prefix]bool
	owes          map[netip.Prefix]time.Time // when an address or a block has paid for what it held
	short         *shortage                  // for how long strangers have found no room at the door
	hurry         *time.Timer                // for the next one who gives way ([crowd.giveWay])
	turns         map[*place]topic           // of the places whose message has its turn ([place.turn])
}

func newCrowd(most int, each bounds, kept int) *crowd {
	return &crowd{most: most, each: each, kept: kept, networks: map[netip.Prefix]int{}, known: map[netip.Prefix]bool{},
		around: map[netip.Prefix]bool{}, owes: map[netip.Prefix]time.Time{}, turns: map[*place]topic{},
		held: map[*place]struct{}{}, short: &shortage{}}
}

// place is one that is in.
type place struct {
	crowd   *crowd
	network email.Network // as it counts here ([crowd.as])
	since   time.Time
	strange bool          // its address is not known
	last    bool          // it was the last free one when it was taken
	holders int           // how many still need it
	left    chan struct{} // closed once nobody does
	// asked is whether a model was asked about its message, which the book counts. It is the
	// talk's own.
	asked bool
	// quiet is since when its client has had the word, zero while somebody works for him, and goodbye
	// how to tell him that he has to go. A place that nobody can take back has neither.
	quiet   time.Time
	goodbye func()
}

// as is how n counts here. AN ADDRESS THAT IS KNOWN COUNTS BY ITSELF, or its neighbours, who can be anybody, would
// have what is meant for it: whoever rents a server beside a colleague's mail server could keep that out.
func (c *crowd) as(n email.Network) email.Network {
	if c.known[n[email.Host]] {
		return n.Alone()
	}
	return n
}

// countsAs is [crowd.as] for whoever counts something else by it.
func (c *crowd) countsAs(n email.Network) email.Network {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.as(n)
}

// room is whether one more from n would be let in now.
func (c *crowd) room(n email.Network) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	one, _ := c.counted(c.as(n))
	return one
}

// counted is whether one more from n may come in, which is as it counts here. If not, full is whether
// others have all that n could have, and else n has as much as it may.
func (c *crowd) counted(n email.Network) (one, full bool) {
	for i, block := range n {
		if c.each[i] > 0 && c.networks[block] >= c.each[i] || time.Until(c.owes[block]) > credit {
			return false, false
		}
	}
	// A NEIGHBOUR OF ONE THAT IS KNOWN has half of what is kept: a large mail service sends from many
	// addresses, and each is its first time. But he can be anybody too, and never has all of it.
	theirs := c.most - c.kept
	switch near := n[email.Near]; {
	case c.known[near]:
		theirs = c.most
	case c.around[near]:
		theirs += c.kept / 2
	}
	full = len(c.held) >= c.most || c.strange >= theirs
	return !full, full
}

// isShort is whether strangers find no room now. Whoever is known may still have some.
func (c *crowd) isShort() bool { return len(c.held) >= c.most || c.strange >= c.most-c.kept }

// count adds so many to all that n counts in.
func (c *crowd) count(n email.Network, more int) {
	for _, block := range n {
		if !block.IsValid() {
			continue
		}
		if c.networks[block] += more; c.networks[block] == 0 {
			delete(c.networks, block)
		}
	}
}

// enter lets one more in, until [place.leave]. Without room for it there is no place, and
// full is what [crowd.counted] has.
func (c *crowd) enter(n email.Network) (p *place, full bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n = c.as(n)
	one, full := c.counted(n)
	if !one {
		return nil, full
	}
	c.count(n, 1)
	p = &place{crowd: c, network: n, since: time.Now(), strange: !c.known[n[email.Near]], holders: 1, left: make(chan struct{})}
	c.held[p] = struct{}{}
	p.last = len(c.held) == c.most
	if p.strange {
		c.strange++
	}
	c.moved()
	return p, false
}

// know says that somebody has written from the address of n who is no stranger ([Talk.letter]). Neither is
// whoever is in from there already.
func (c *crowd) know(n email.Network) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.known[n[email.Host]] = true
	for _, block := range n[email.Near:] {
		if block.IsValid() {
			c.around[block] = true
		}
	}
	for p := range c.held {
		if p.strange && p.network == n {
			c.count(n, -1)
			p.strange, p.network = false, n.Alone()
			c.count(p.network, 1)
			c.strange--
		}
	}
	c.moved()
}

// hold has p stay for one more, who leaves it too.
func (p *place) hold() {
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	p.holders++
}

// pay has whoever held p pay for that time, but where a model was asked.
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
	for i, block := range p.network {
		if !block.IsValid() || paysBack[i] == 0 {
			continue
		}
		if c.owes[block].Before(now) {
			c.owes[block] = now
		}
		c.owes[block] = c.owes[block].Add(time.Duration(paysBack[i]) * now.Sub(p.since))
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
	close(p.left)
	delete(c.turns, p)
	delete(c.held, p)
	if p.strange {
		c.strange--
	}
	c.count(p.network, -1)
	c.moved()
}

// isLast is whether p took the last free place, and none has come free since.
func (p *place) isLast() bool {
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	return p.last && len(p.crowd.held) == p.crowd.most
}
