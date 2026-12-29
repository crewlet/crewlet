package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A MAIL SERVER TELLS AN OPERATOR OF THE EMAIL THAT DOESN'T COME: that no server takes any, or has
// room for a stranger's, that nobody can tell who is at the door, and that an email can't be opened
// safely (the alarms `email_not_taken` and `email_lock_open`).

const (
	// emailMetCounts is how long one who came from the internet shows that this server sees who
	// comes. A port that is open to the internet is tried by somebody each day, also where
	// nobody writes an email.
	emailMetCounts = 24 * time.Hour

	// emailHiddenCounts is how long those whom nobody could tell apart count after the last of them.
	// A mail server that was turned away comes again within half an hour (RFC 5321, section 4.5.4.1),
	// so an hour without one says that there is none any more.
	emailHiddenCounts = time.Hour

	// emailFullCounts is for how long strangers have to find no room before this server says that it
	// takes no email. Some that come together have every place at the check for some seconds, and whoever
	// is told to come again then gets in at the next try.
	emailFullCounts = time.Minute

	// namedNetworks is how many of the networks that fill a server are named. Those with the most come
	// first, and make the most room once they are shut out. Five of IPv6 with their numbers fit into what
	// a test may say ([coord.MaxMailSaidBytes]).
	namedNetworks = 5
)

// emailTold is what this node remembers for that.
type emailTold struct {
	mu sync.Mutex
	// shut is since when this node has found no server that takes the company's email, though it
	// is on, zero while one does.
	shut time.Time
	// meant is the other live servers that the name of email led to when they could be read last.
	meant []string
	// hidden are those of whom nobody could tell who they are, by what became of them, and met is when
	// the last one came from the internet who began to bring an email.
	hidden map[door.Outcome]emailHidden
	met    time.Time
	// past is what got past the lock of a process that opens emails, "" once a trial has shown
	// that it holds.
	past string
}

// emailHidden is how many came of whom nobody could tell who they are, since the last one of whom somebody
// could, when the first and the last of them did, and what hides them.
type emailHidden struct {
	clients     int
	first, last time.Time
	why         string
}

// hidesEmail is what hides them, by what became of them, and how many it takes to say so. ONE FROM INSIDE A
// NETWORK IS ENOUGH, since nobody on the internet has such an address. A connection without its line may be
// a load balancer's look that stays, and a line that nobody asked for a stranger's try, so that is
// said from the third on.
var hidesEmail = []struct {
	what  door.Outcome
	least int
	why   string
}{
	{door.NoProxyLine, 3, "A load balancer of `mail.trusted_proxies` brought them and didn't say whose connection each is: turn the PROXY " +
		"protocol on there."},
	{door.UnlistedProxy, 3, "Each said in a PROXY line whose it is, from an address that isn't in `mail.trusted_proxies`, so that this doesn't " +
		"count: if they came by a load balancer of yours, add its address there, and nobody else's."},
	{door.PrivateClient, 1, "They came from an address inside a network: a load balancer or a router in front of this server hides who comes, " +
		"and keeps every email out."},
}

// meets notes who has connected to this server's port, by what became of that. ONE THAT SAID NOTHING
// ([door.Silent]) IS NOBODY: load balancers look every few seconds, from wherever they are. Whoever
// found no place wasn't seen either, since that is said before anybody brings an email.
func (t *emailTold) meets(o door.Outcome) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	switch o {
	case door.PrivateClient, door.UnlistedProxy, door.NoProxyLine:
		h := t.hidden[o]
		if h.clients == 0 {
			h.first = now
		}
		h.clients, h.last = h.clients+1, now
		if t.hidden == nil {
			t.hidden = map[door.Outcome]emailHidden{}
		}
		t.hidden[o] = h
	case door.Open:
		t.met = now
		delete(t.hidden, door.PrivateClient)
		delete(t.hidden, door.UnlistedProxy)
	default: // It wasn't asked who came.
	}
}

// named notes that a load balancer of the settings said whom it brings. NOTHING ELSE SHOWS THAT IT DOES:
// somebody from the internet may have come another way.
func (t *emailTold) named() {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.hidden, door.NoProxyLine)
}

// hides are those whom nobody could tell apart, the most of one kind: none where this server sees who comes.
func (t *emailTold) hides() (most emailHidden) {
	t.mu.Lock()
	defer t.mu.Unlock()
	seen := !t.met.IsZero() && time.Since(t.met) < emailMetCounts
	for _, by := range hidesEmail {
		h := t.hidden[by.what]
		if h.clients < by.least || h.clients <= most.clients || time.Since(h.last) > emailHiddenCounts || seen && by.what != door.NoProxyLine {
			continue
		}
		most = h
		most.why = by.why
	}
	return most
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
	own, full := e.mailTested(), e.emailFull()
	if own.State == coord.MailOpen {
		if hidden := told.hides(); hidden.clients > 0 {
			out.EmailHidden, out.EmailHiddenFor, out.EmailHiddenWhy = hidden.clients, time.Since(hidden.first), hidden.why
		}
	}
	if TakesEmail(own) && full == nil {
		told.notTaken(true)
		return
	}
	// A SERVER THAT THE NAME DOESN'T LEAD TO opens no email and is asked nothing of its lock, so no trial
	// would ever end what stood there.
	if emailAnswer(own.Tests, emailAddressTest).Answer == coord.MailNo {
		told.gotPast("")
	}
	told.mu.Lock()
	out.EmailLockOpen = told.past
	told.mu.Unlock()
	since, theirs := e.emailNotTaken(ctx, own)
	switch {
	case !e.mailServer():
		out.EmailShutFor, out.EmailShutWhy = since, "No server that runs now has the role `mail`. Start one that has it, or add `mail` "+
			"to `node.roles` in the own settings of one that has `data`, and restart it."
	case len(theirs) > 0: // Nobody meant this one to take email.
	case TakesEmail(own): // Who has the room keeps email out, and only the time counts in which strangers found none.
		out.EmailShutFor, out.EmailShutWhy = min(since, full.For), filledBy(full)
	default:
		out.EmailShutFor, out.EmailShutWhy = since, emailShutWhy(emailKeptOutBy(own))
	}
}

// emailNotTaken is for how long this node has found no server that takes the company's email, and which other
// ones are to say why, where that is not for this one, which stands as own says ([mailPeers.sayFor]).
func (e *Engine) emailNotTaken(ctx context.Context, own *coord.MailStatus) (since time.Duration, theirs []string) {
	told := &e.email.told
	others, err := e.mailPeers(ctx)
	taken := others.take
	if !e.mailServer() { // Whatever keeps the mail servers from it they say themselves.
		taken = others.there
	}
	told.mu.Lock()
	if err != nil { // NOTHING IS KNOWN THAT WASN'T, so what stood goes on and nothing begins.
		others.meant, taken = told.meant, told.shut.IsZero()
	}
	told.meant = others.meant
	told.mu.Unlock()
	return told.notTaken(taken), others.sayFor(own)
}

// mailPeers is how the company's email stands on the other live nodes: whether one of them can be a mail
// server, whether one takes email, whether one works on what was taken, and which ones the name leads to.
type mailPeers struct {
	there, take, work bool
	meant             []string
}

// sayFor is which of them are to say what keeps the company's email, and not this server, which stands as
// own says: those that the name leads to while it doesn't lead here. ALL THAT THIS ONE COULD SAY IS TO CHANGE
// THE DNS BACK, whichever of its tests says no: the SPF entry too is right without its address.
func (p mailPeers) sayFor(own *coord.MailStatus) []string {
	if emailAnswer(own.Tests, emailAddressTest).Answer != coord.MailNo {
		return nil
	}
	return p.meant
}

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
		is.take, is.work = is.take || TakesEmail(r.Mail), is.work || r.Mail.Works
		if r.Mail.State != coord.MailOff && emailAnswer(r.Mail.Tests, emailAddressTest).Answer == coord.MailYes {
			is.meant = append(is.meant, node)
		}
	}
	slices.Sort(is.meant)
	return is, nil
}

// TakesEmail reports whether a mail server that stands so takes email at this moment: its door is open, the
// name leads to it, and it doesn't tell everybody to come again, nor every stranger.
func TakesEmail(m *coord.MailStatus) bool {
	return m.State == coord.MailOpen && len(emailKeptOutBy(m)) == 0
}

// EmailLeaves reports whether what agents write leaves at this moment, by how the company's mail servers
// stand. IT TAKES TWO STEPS, and any server at work does either for all of them, also behind a shut door:
// the first model reads an email, and then it is sent.
func EmailLeaves(servers []*coord.MailStatus) bool {
	return slices.ContainsFunc(servers, func(m *coord.MailStatus) bool { return m.Sends }) &&
		slices.ContainsFunc(servers, func(m *coord.MailStatus) bool {
			return m.Works && emailAnswer(m.Tests, emailModelTest).Answer != coord.MailNo
		})
}

// emailKeptOutBy is the tests of m that can keep email from coming in while the door is shut, which is every
// one, and those that do behind an open one: THAT STAYS OPEN for what was checked already, and without both
// models ([emailChecker.Ready]) or without a place no email that comes gets a yes, and no stranger's where
// others have all that strangers may have ([filledBy]). NONE COMES TO A SERVER THAT THE NAME HAS LEFT, so it
// takes none for the one that the name leads to now. WHERE NO DNS SERVER ANSWERS none does from the first
// question on, so that counts before it is a no: of two servers that ask the same ones neither may believe
// for five minutes that the other takes email.
func emailKeptOutBy(m *coord.MailStatus) []coord.MailTest {
	if m.State != coord.MailOpen {
		return m.Tests
	}
	return slices.DeleteFunc(slices.Clone(m.Tests), func(t coord.MailTest) bool {
		switch t.Name {
		case emailModelTest, emailSecondModelTest, emailRoomTest, emailAddressTest:
			return t.Answer != coord.MailNo
		case emailNamesTest:
			return t.Answer == coord.MailYes
		}
		return true
	})
}

// emailIdledBy is the tests of m, this server, that keep its loop from running: those that say whether it is
// safe, and the address where the name doesn't lead here, since hardly anything else is asked then.
func (e *Engine) emailIdledBy(m *coord.MailStatus) []coord.MailTest {
	return slices.DeleteFunc(slices.Clone(m.Tests), func(t coord.MailTest) bool {
		if t.Name == emailAddressTest {
			return t.Answer != coord.MailNo
		}
		return !slices.ContainsFunc(e.emailTests(), func(is emailTest) bool { return is.safe && is.name == t.Name })
	})
}

// filledBy is what a server says at which strangers find no room: who has it, and what to do. THE NETWORKS
// ARE NAMED HERE, since nothing else may show them to an operator: behind a load balancer all connections of
// this server come from that.
func filledBy(full *door.Full) string {
	where, what := "strangers find no room at this server's port", "connections"
	if full.AtCheck {
		where, what = "strangers' emails find no place at this server's check", "places"
	}
	const known = "networks from which one of your people, or a system or a site that you listed, has written since its door opened"
	since := fmt.Sprintf("Since %s UTC %s: ", full.Since.UTC().Format("15:04 on 2 January"), where)
	if full.Held+full.Kept < full.Most {
		return fmt.Sprintf("%s%d of its %d %s are taken by %s. That is more email at once than it can take, and nobody is to be shut "+
			"out: wait, or give another server the role `mail`.", since, full.Most-full.Held, full.Most, what, known)
	}
	from := make([]words.Said, len(full.From))
	for i, n := range full.From {
		from[i] = words.Said(fmt.Sprintf("%s (%d)", n.Network, n.Held))
	}
	return fmt.Sprintf("%s%s %d of its %d %s. These are %s. Shut out those that you expect no email from, in a firewall or at the load "+
		"balancer that they come by, or wait until they are gone. The other %d are kept for %s.", since,
		words.Count(len(from), "network that it doesn't know has", "networks that it doesn't know have"), full.Held, full.Most, what,
		words.AndMore(from, namedNetworks), full.Most-full.Held, known)
}

// emailShutWhy is what keeps a server from it by its tests, from taking email or from working on it: what the
// first that says no found, or where none does the first that can't tell, and how many more there are like it.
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
