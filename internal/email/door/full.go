package door

import (
	"cmp"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email"
)

// WHEN STRANGERS FIND NO ROOM. Who fills this server is the operator's to find out and to shut out,
// so the door knows for how long it has been full and which networks have it ([Door.Full]). By itself
// it ends the cheapest way to fill it, which is to connect and wait.

const (
	// quietTime is how long a stranger may ask the door nothing, or send nothing of a text, while others
	// find no room. NOOP is nothing either, or it would be the way around this. Between the greeting and
	// an email an honest server makes six round trips, EHLO and STARTTLS among them, which are two seconds
	// around the world: Postfix adds less than a millisecond of its own, measured. Ten are what it gives a
	// client for each word once it has no process left (smtpd_timeout). By that some email comes later, and
	// none is lost AS LONG AS IT IS FOR A TIME ONLY (STRESS_README), as it is here: while there is no room,
	// of which an operator is told after five minutes.
	quietTime = 10 * time.Second
	// makesUp is the most time with room that it takes to end a shortage, however long that was: half of the
	// five minutes after which an operator is told. So whoever means to keep it from him has to leave
	// strangers room for a third of the time. The price is that he hears of its end up to that much later.
	makesUp = 150 * time.Second
)

// shortage is since when strangers have found no room at a door. IT IS ONE FOR THE PORT AND THE CHECK: an
// email has to get through both, so whoever fills the one as the other comes free begins nothing new.
//
// A PLACE THAT COMES FREE DOES NOT END IT, since it can be gone again a moment later, and neither does
// somebody who gets in and begins an email: that can be one of those who fill the server. What ends
// it is as much time with room as there was without, or makesUp.
type shortage struct {
	mu          sync.Mutex
	port, check *Full         // who has the room there, nil while strangers find some
	last        *Full         // who had it where they found none last
	since       time.Time     // zero while there is none
	without     time.Duration // how much of the time since then there was no room
	lasts       time.Duration // the same, less the time in which there was some, and makesUp at most
	at          time.Time     // when this was brought up to date
}

// pass brings s up to date. Its caller holds s.mu.
func (s *shortage) pass() {
	now := time.Now()
	passed := now.Sub(s.at)
	s.at = now
	if s.port != nil || s.check != nil {
		s.without += passed
		s.lasts = min(s.lasts+passed, makesUp)
	} else if s.lasts -= passed; s.lasts <= 0 {
		s.since, s.without, s.lasts = time.Time{}, 0, 0
	}
}

// note says who has the room at the port or at the check from now on, nil where strangers find some there.
func (s *shortage) note(atCheck bool, who *Full) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pass()
	if atCheck {
		s.check = who
	} else {
		s.port = who
	}
	if now := cmp.Or(s.port, s.check); now != nil {
		s.last = now
		if s.since.IsZero() {
			s.since = s.at
		}
	}
}

// full is [Door.Full].
func (s *shortage) full() *Full {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pass(); s.since.IsZero() {
		return nil
	}
	full := *s.last
	full.Since, full.For = s.since, s.without
	return &full
}

// moved is called by whoever let somebody in or out, or got to know him, and holds c.mu.
func (c *crowd) moved() {
	c.short.note(c.atCheck, c.who())
	c.giveWay()
}

// who is who has the room, nil while strangers find some.
func (c *crowd) who() *Full {
	if !c.isShort() {
		return nil
	}
	held, far := map[netip.Prefix]int{}, map[netip.Prefix]int{}
	for p := range c.held {
		if p.strange {
			far[p.network[email.Far]]++
		}
	}
	for p := range c.held {
		if p.strange {
			held[c.theirs(p.network, far)]++
		}
	}
	full := &Full{AtCheck: c.atCheck, Most: c.most, Kept: c.kept, Held: c.strange}
	for network, many := range held {
		full.From = append(full.From, Holder{network, many})
	}
	slices.SortFunc(full.From, func(a, b Holder) int { return cmp.Or(b.Held-a.Held, a.Network.Compare(b.Network)) })
	return full
}

// theirs is what a stranger is named by: the widest block around him that one customer can have whole and that
// nobody is in who is known, since an operator shuts out what he is told. That can be his address alone.
// WHOEVER HAS ALL OF A HOSTER'S IPV6 comes from another /48 each time, and nobody shuts out thousands of them one
// by one: he is named by it once those in it have more than one customer could. far is how many each has.
func (c *crowd) theirs(n email.Network, far map[netip.Prefix]int) netip.Prefix {
	blocks := []netip.Prefix{n[email.Wide], n[email.Near]}
	if far[n[email.Far]] > c.each[email.Wide] {
		blocks = append([]netip.Prefix{n[email.Far]}, blocks...)
	}
	for _, block := range blocks {
		if block.IsValid() && !c.around[block] {
			return block
		}
	}
	return n[email.Host]
}

// giveWay has everybody told goodbye who has said nothing for quietTime, as long as strangers find no
// room, and looks again when the next one has. Its caller holds c.mu. NOBODY IS HURRIED WHO IS KNOWN,
// or whom this server keeps waiting itself.
func (c *crowd) giveWay() {
	if c.hurry != nil {
		c.hurry.Stop()
		c.hurry = nil
	}
	if !c.isShort() {
		return
	}
	next := quietTime + 1 // which is nobody
	for p := range c.held {
		if p.quiet.IsZero() || !p.strange {
			continue
		}
		if left := quietTime - time.Since(p.quiet); left > 0 {
			next = min(next, left)
			continue
		}
		p.quiet = time.Time{} // once is enough
		p.goodbye()
	}
	if next <= quietTime {
		c.hurry = time.AfterFunc(next, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.giveWay()
		})
	}
}

// waits says that p's client has the word from now on. goodbye ends his talk and waits for nobody. It
// is nil where nobody can end it, and then he is never hurried, nor is anybody without a place.
func (p *place) waits(goodbye func()) {
	if p == nil || goodbye == nil {
		return
	}
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	p.quiet, p.goodbye = time.Now(), goodbye
	if p.crowd.hurry == nil { // which looks after whoever has been silent for longer, and then after him
		p.crowd.giveWay()
	}
}

// speaks says that he has said something, and waits for this server.
func (p *place) speaks() {
	if p == nil {
		return
	}
	p.crowd.mu.Lock()
	defer p.crowd.mu.Unlock()
	p.quiet = time.Time{}
}

// Full is that strangers find no room at this server, and who has it.
type Full struct {
	// Since is when that began, and For how long there was none since then. That is less than the time that has
	// passed where a place was free meanwhile, and more than half of it.
	Since time.Time
	For   time.Duration
	// AtCheck is whether it was at the check that they found none last, and not at the port.
	AtCheck bool
	// Most is how many can be in there, Kept how many of them are for addresses that are known, and Held how
	// many strangers had. WHERE HELD AND KEPT ARE LESS THAN MOST, those that are known had the rest: that
	// is more at once than this server takes, and nobody is to be shut out.
	Most, Kept, Held int
	// From are the strangers' networks, that which had the most first. A /48 of IPv6 is one, since one customer
	// can have it whole, and so is a /32 whose /48 had more together than one may. NOBODY WHO IS KNOWN IS IN ONE:
	// beside such a one it is a stranger's address alone.
	From []Holder
}

// Holder is a network, and how much of the room it had.
type Holder struct {
	Network netip.Prefix
	Held    int
}

// Full is since when strangers have found no room here, at the port or at the check, and nil while they
// find some.
func (d *Door) Full() *Full { return d.connections.short.full() }
