package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT A MAIL SERVER TELLS AN OPERATOR OF THE EMAIL THAT DOESN'T COME: that no server takes any, that
// nobody can tell who is at the door, and that an email can't be opened safely (the alarms
// `email_not_taken` and `email_lock_open`).

const (
	// emailMetCounts is how long one who came from the internet shows that this server sees who
	// comes. A port that is open to the internet is tried by somebody each day, also where
	// nobody writes an email. It says nothing for a load balancer of the settings that has stopped
	// saying whom it brings: each of those may be a mail server, and all of them are turned away.
	emailMetCounts = 24 * time.Hour

	// emailHiddenCounts is how long those whom nobody could tell apart count after the last of them.
	// A mail server that was turned away comes again within half an hour (RFC 5321, section 4.5.4.1),
	// so an hour without one says that there is none any more.
	emailHiddenCounts = time.Hour
)

// emailTold is what this node remembers for that.
type emailTold struct {
	mu sync.Mutex
	// shut is since when this node has found no server that takes the company's email, though it
	// is on, zero while one does.
	shut time.Time
	// hidden is how many came of whom nobody could tell who they are since the last one who was seen
	// to come from the internet, and first and last when. met is when that one came. unnamed is
	// whether the first of them was brought by a load balancer of the settings that didn't say who
	// it is. Such a one has the count begin anew.
	hidden           int
	first, last, met time.Time
	unnamed          bool
	// past is what got past the lock of a process that opens emails, "" once a trial has shown
	// that it holds.
	past string
}

// meets notes who has connected to this server's port, by what became of that. ONE THAT SAID NOTHING
// ([door.Silent]) IS NOBODY: load balancers look every few seconds, from wherever they are.
func (t *emailTold) meets(o door.Outcome) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	switch o {
	case door.PrivateClient, door.NoProxyLine:
		if unnamed := o == door.NoProxyLine; t.hidden == 0 || unnamed && !t.unnamed {
			t.hidden, t.first, t.unnamed = 0, now, unnamed
		}
		t.hidden, t.last = t.hidden+1, now
	case door.Open, door.Busy, door.NetworkBusy:
		t.hidden, t.met = 0, now
	default: // It wasn't asked who came.
	}
}

// hides is how many came whom nobody could tell apart, for how long, and whether by a load balancer
// that has to say it: nothing where this server sees who comes.
func (t *emailTold) hides() (clients int, since time.Duration, unnamed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	seen := !t.unnamed && !t.met.IsZero() && time.Since(t.met) < emailMetCounts
	if t.hidden == 0 || time.Since(t.last) > emailHiddenCounts || seen {
		return 0, 0, false
	}
	return t.hidden, time.Since(t.first), t.unnamed
}

// gotPast keeps what got past the lock, "" for nothing.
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

// emailDoorReading fills an alarm reading with what keeps the company's email from coming in, on every
// data node: where there is no mail server at all, nobody else can say it.
func (e *Engine) emailDoorReading(ctx context.Context, out *statelog.Reading) {
	told := &e.email.told
	if e.emailOn() != nil || e.ShuttingDown() {
		told.notTaken(true)
		return
	}
	own := e.mailStatus()
	if own.State == coord.MailOpen {
		told.notTaken(true)
		out.EmailHidden, out.EmailHiddenFor, out.EmailUnnamed = told.hides()
		return
	}
	// A SERVER THAT THE NAME DOESN'T LEAD TO opens no email and is asked nothing of its lock, so no trial
	// would ever end what stood there.
	elsewhere := emailAnswer(own.Tests, emailAddressTest).Answer == coord.MailNo
	if elsewhere {
		told.gotPast("")
	}
	told.mu.Lock()
	out.EmailLockOpen = told.past
	told.mu.Unlock()
	others, err := e.mailPeers(ctx)
	taken := others.take
	switch {
	case err != nil: // Nothing is known that wasn't, so what stood goes on.
		told.mu.Lock()
		taken = told.shut.IsZero()
		told.mu.Unlock()
	case !e.mailServer(): // Whatever keeps the mail servers from it they say themselves.
		taken = others.there
	}
	since := told.notTaken(taken)
	switch {
	case !e.mailServer():
		out.EmailShutFor, out.EmailShutWhy = since, "No server that runs now has the role `mail`. Start one that has it, or add `mail` "+
			"to `node.roles` in the own settings of one that has `data`, and restart it."
	case elsewhere && others.meant: // It says it itself, and nobody meant this one to take email.
	default:
		out.EmailShutFor, out.EmailShutWhy = since, emailShutWhy(own.Tests)
	}
}

// mailPeers is how the company's email stands on the other live nodes: whether one of them can be a mail
// server, whether one takes email, and whether one that the name leads to doesn't.
type mailPeers struct{ there, take, meant bool }

func (e *Engine) mailPeers(ctx context.Context) (is mailPeers, err error) {
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{Mail: true})
	if err != nil {
		return mailPeers{}, err
	}
	for _, lease := range leases {
		n, ok := placement.FromLease(lease)
		is.there = is.there || ok && n.RunsMail()
	}
	for node, r := range coord.LiveNodeStatuses(records, leases) {
		if r.Mail == nil || node == e.selfNode() {
			continue
		}
		is.take = is.take || r.Mail.State == coord.MailOpen
		is.meant = is.meant || r.Mail.State == coord.MailShut && emailAnswer(r.Mail.Tests, emailAddressTest).Answer == coord.MailYes
	}
	return is, nil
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
