package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT A MAIL SERVER TELLS AN OPERATOR OF THE EMAIL THAT DOESN'T COME: that no server takes any, that
// nobody can tell who is at the door, and that an email can't be opened safely (the alarms
// `email_not_taken` and `email_lock_open`).

const (
	// emailMetCounts is how long one who came from the internet shows that this server sees who
	// comes. A port that is open to the internet is tried by somebody each day, also where
	// nobody writes an email.
	emailMetCounts = 24 * time.Hour

	// emailHiddenCounts is how long those who came from an address inside a network count after the
	// last of them. A mail server that was turned away comes again within half an hour (RFC 5321,
	// section 4.5.4.1), so an hour without one says that there is none any more.
	emailHiddenCounts = time.Hour
)

// emailTold is what this node remembers for that.
type emailTold struct {
	mu sync.Mutex
	// shut is since when this node has found no server that takes the company's email, though it
	// is on, zero while one does.
	shut time.Time
	// hidden is how many have connected from an address inside a network since the last one who
	// came from the internet, and first and last when. met is when that one came.
	hidden           int
	first, last, met time.Time
	// past is what got past the lock of a process that opens emails, by the last trial of it, ""
	// for nothing.
	past string
}

// meets notes who has connected to this server's port, by what became of that.
func (t *emailTold) meets(o door.Outcome) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	switch o {
	case door.PrivateClient:
		if t.hidden == 0 {
			t.first = now
		}
		t.hidden, t.last = t.hidden+1, now
	case door.Open, door.Busy, door.NetworkBusy:
		t.hidden, t.met = 0, now
	default: // It wasn't asked who came.
	}
}

// hides is how many came whom nobody could tell apart, and for how long, nothing where this server
// sees who comes.
func (t *emailTold) hides() (clients int, since time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hidden == 0 || time.Since(t.last) > emailHiddenCounts || !t.met.IsZero() && time.Since(t.met) < emailMetCounts {
		return 0, 0
	}
	return t.hidden, time.Since(t.first)
}

// gotPast keeps what got past the lock.
func (t *emailTold) gotPast(what string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.past = what
}

// notTaken notes whether a server takes the company's email, and is for how long none does.
func (t *emailTold) notTaken(taken bool) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case taken:
		t.shut = time.Time{}
		return 0
	case t.shut.IsZero():
		t.shut = time.Now()
	}
	return time.Since(t.shut)
}

// emailDoorReading fills an alarm reading with what keeps the company's email from coming in.
func (e *Engine) emailDoorReading(ctx context.Context, out *statelog.Reading) {
	told := &e.email.told
	if !e.mailServer() || e.emailOn() != nil || e.ShuttingDown() {
		told.notTaken(true)
		return
	}
	own := e.mailStatus()
	if own.State == coord.MailOpen {
		told.notTaken(true)
		out.EmailHidden, out.EmailHiddenFor = told.hides()
		return
	}
	if emailAnswer(own.Tests, emailLockTest).Answer == coord.MailNo {
		told.mu.Lock()
		out.EmailLockOpen = told.past
		told.mu.Unlock()
	}
	// WHERE THE OTHERS CAN'T BE READ nothing is known that wasn't, so what stood goes on.
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{Mail: true})
	taken, meant := false, false
	for node, r := range coord.LiveNodeStatuses(records, leases) {
		if r.Mail == nil || node == e.selfNode() {
			continue
		}
		taken = taken || r.Mail.State == coord.MailOpen
		meant = meant || r.Mail.State == coord.MailShut && emailAnswer(r.Mail.Tests, emailAddressTest).Answer == coord.MailYes
	}
	if err != nil {
		told.mu.Lock()
		taken = told.shut.IsZero()
		told.mu.Unlock()
	}
	since := told.notTaken(taken)
	// A SERVER THAT NOBODY MEANT TO TAKE EMAIL SAYS NOTHING while the one that is meant is there and says
	// it itself.
	if meant && emailAnswer(own.Tests, emailAddressTest).Answer == coord.MailNo {
		return
	}
	out.EmailShutFor, out.EmailShutWhy = since, emailShutWhy(own.Tests)
}

// emailShutWhy is what keeps a server's door shut by its tests: what the first that says no found, or
// where none does the first that can't tell, and how many more there are like it.
func emailShutWhy(tests []coord.MailTest) string {
	for _, answer := range []coord.MailAnswer{coord.MailNo, coord.MailCantTell} {
		var said []string
		for _, t := range tests {
			if t.Answer == answer {
				said = append(said, t.Said)
			}
		}
		switch len(said) {
		case 0:
		case 1:
			return said[0]
		default:
			return fmt.Sprintf("%s That is the first of %d tests that keep this server from it.", said[0], len(said))
		}
	}
	return "This server's tests haven't answered yet."
}
