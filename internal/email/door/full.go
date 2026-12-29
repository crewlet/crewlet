package door

import (
	"net/netip"
	"time"
)

// WHEN STRANGERS FIND NO ROOM. Who fills this server is the operator's to find out and to shut out,
// so a [crowd] knows for how long it has been full and from how many networks ([Door.Full]). By
// itself it ends the cheapest way to fill it, which is to connect and wait.

const (
	// quietTime is how long a stranger may ask the door nothing, or send nothing of a text, while others
	// find no room. NOOP is nothing either, or it would be the way around this. Between the greeting and
	// an email an honest server makes six round trips, EHLO and STARTTLS among them, which are two seconds
	// around the world: Postfix adds less than a millisecond of its own, measured. Ten are what it gives a
	// client for each word once it has no process left (smtpd_timeout). By that some email comes later, and
	// none is lost AS LONG AS IT IS FOR A TIME ONLY (STRESS_README), as it is here: while there is no room,
	// of which an operator is told after five minutes.
	quietTime = 10 * time.Second
	// makesUp is how much room makes up for any time without. Whoever fills a server opens a
	// connection that he has lost again within seconds.
	makesUp = 30 * time.Second
)

// shortage is since when strangers have found no room. A PLACE THAT COMES FREE DOES NOT END IT, since
// it can be gone again a moment later, and neither does somebody who gets in and begins an email: that
// can be one of those who fill the server. What ends it is as much time with room as there was
// without, or makesUp.
type shortage struct {
	since time.Time     // zero while there is none
	is    bool          // whether there has been no room since at
	at    time.Time     // when that was looked at last
	lasts time.Duration // how long there was none, less how long there was some, and makesUp at most
	// held and networks are [Full.Held] and [Full.Networks].
	held, networks int
}

// note says whether there is no room from now on.
func (s *shortage) note(is bool) {
	now := time.Now()
	passed := now.Sub(s.at)
	if s.is {
		s.lasts = min(s.lasts+passed, makesUp)
	} else if s.lasts -= passed; s.lasts <= 0 {
		s.since, s.lasts = time.Time{}, 0
	}
	if s.is, s.at = is, now; is && s.since.IsZero() {
		s.since = now
	}
}

// moved is called by whoever let somebody in or out, and holds c.mu.
func (c *crowd) moved() {
	c.short.note(c.isShort())
	if c.short.is {
		c.short.held, c.short.networks = c.strangers()
	}
	c.giveWay()
}

// strangers is how many are in from networks that are not known, and from how many of those. A /48 of
// IPv6 is one, since one customer can have it whole.
func (c *crowd) strangers() (in, networks int) {
	from := map[netip.Prefix]bool{}
	for p := range c.held {
		if !c.known[p.network.Near] {
			in++
			from[p.network.Wide] = true
		}
	}
	return in, len(from)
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
		if p.quiet.IsZero() || c.known[p.network.Near] {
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
	// AtCheck is whether it is at the check that they find none, and not at the port.
	AtCheck bool
	// Since is when that began. For more than half of the time since then there was none.
	Since time.Time
	// Held is how many of all Most strangers had when there was none last, and Networks from how
	// many networks they came.
	Held, Most, Networks int
}

// Full is since when strangers have found no room here, at the port or else at the check, and nil
// while they find some.
func (d *Door) Full() *Full {
	if f := d.connections.shortFor(); f != nil {
		return f
	}
	f := d.places.shortFor()
	if f != nil {
		f.AtCheck = true
	}
	return f
}

// shortFor is [Door.Full] of one crowd.
func (c *crowd) shortFor() *Full {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.short.note(c.isShort())
	if c.short.since.IsZero() {
		return nil
	}
	return &Full{Since: c.short.since, Held: c.short.held, Most: c.most, Networks: c.short.networks}
}
