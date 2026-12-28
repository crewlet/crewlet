package call

import (
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// clockLeeway is how far two clocks may stand apart and count as agreeing: as far as a
// token's time of issue is set back, and less than any vendor allows.
const clockLeeway = backdate

// clockTaken is how long a vendor that took what this server signs is known to take it with the
// clocks as far apart: an hour, so that one that turns to refusing it is told of within that.
const clockTaken = time.Hour

// Clock is this server's clock beside a vendor's, as they stood at the last answer that
// said something of them.
type Clock struct {
	// Ahead is how far this server's is in front of the vendor's: below zero, behind it.
	Ahead time.Duration

	// Refused says that the vendor took nothing that this server signs with its time,
	// while the two did not agree, and Since is when that began.
	Refused bool
	Since   time.Time

	// At is when they were compared.
	At time.Time
}

// Agrees reports whether the two stood as one.
func (k Clock) Agrees() bool { return !k.At.IsZero() && k.Ahead.Abs() <= clockLeeway }

// takes reports whether the vendor took what was signed with the clocks as far apart as now, a
// while ago: it then refuses for something else, such as a permission that is missing.
func (k Clock) takes(now Clock) bool {
	return !k.At.IsZero() && !k.Refused && now.At.Sub(k.At) < clockTaken && (now.Ahead-k.Ahead).Abs() <= clockLeeway
}

// Clock is how this server's clock stands beside the vendor's, the zero value where no
// answer told yet.
func (c *Caller) Clock() Clock {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clock
}

// compare reads the time off an answer that came in at came, and what became of a request
// that was signed with this server's.
//
// WHERE THE CLOCKS DISAGREE, ONLY SUCH A REQUEST SAYS WHETHER THAT MATTERS: one signed with
// a key alone is answered the same at any time. An answer from a cache has the time at
// which that filled up. The vendor writes whole seconds, so this server's are cut to them.
func (c *Caller) compare(p *prepared, h http.Header, came time.Time, outcome module.Outcome) {
	said, err := http.ParseTime(h.Get("Date"))
	if err != nil || h.Get("Age") != "" {
		return
	}
	now := Clock{Ahead: came.Truncate(time.Second).Sub(said), At: came}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case now.Agrees(), p.timed && outcome == module.Yes:
		c.clock = now
	case p.timed && !c.clock.takes(now) &&
		(outcome == module.Refused || outcome == module.Forbidden || outcome == module.Wrong):
		now.Refused, now.Since = true, came
		if c.clock.Refused {
			now.Since = c.clock.Since
		}
		c.clock = now
	}
}
