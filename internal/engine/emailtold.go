package engine

import (
	"context"
	"fmt"
	"net/netip"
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
	// others is how the other servers stood when they could be read last.
	others mailPeers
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

// pastLock is what got past the lock and no trial has shown since that it holds, "" for nothing.
func (t *emailTold) pastLock() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.past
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
	var since time.Duration
	var others mailPeers
	takes := TakesEmail(own) && full == nil
	if takes {
		told.notTaken(true)
	} else {
		since, others = e.emailNotTaken(ctx)
	}
	// WHO CAN'T BE TOLD APART AT A SERVER THAT NOBODY MEANS keeps no email out: that comes to the one that is meant.
	if own.State == coord.MailOpen && !others.sayFor(own) {
		if hidden := told.hides(); hidden.clients > 0 {
			out.EmailHidden, out.EmailHiddenFor, out.EmailHiddenWhy = hidden.clients, time.Since(hidden.first), hidden.why
		}
	}
	if takes {
		return
	}
	out.EmailLockOpen = told.pastLock()
	switch {
	case !e.mailServer():
		out.EmailShutFor, out.EmailShutWhy = since, "No server that runs now has the role `mail`. Start one that has it, or add `mail` "+
			"to `node.roles` in the own settings of one that has `data`, and restart it."
	case others.sayFor(own): // Nobody meant this one to take email. Of two that hear different things each says so in the end.
		if others.split && since > statelog.EmailMovingAlarm {
			out.EmailShutFor, out.EmailShutWhy = since, others.hearOtherwise()
		}
	case TakesEmail(own): // Who has the room keeps email out, and only the time counts in which strangers found none.
		out.EmailShutFor, out.EmailShutWhy = min(since, full.For), filledBy(full)
	default:
		out.EmailShutFor, out.EmailShutWhy = since, emailShutWhy(emailKeptOutBy(own))
	}
}

// emailNotTaken is for how long this node has found no server that takes the company's email, and how the others
// stand, or did when they could be read last.
func (e *Engine) emailNotTaken(ctx context.Context) (since time.Duration, others mailPeers) {
	told := &e.email.told
	others, err := e.mailPeers(ctx)
	taken := others.take
	if !e.mailServer() { // Whatever keeps the mail servers from it they say themselves.
		taken = others.there
	}
	told.mu.Lock()
	if err != nil { // NOTHING IS KNOWN THAT WASN'T, so what stood goes on and nothing begins.
		others, taken = told.others, told.shut.IsZero()
	}
	told.others = others
	told.mu.Unlock()
	return told.notTaken(taken), others
}

// mailPeers is how the company's email stands on the other live nodes: whether one of them can be a mail
// server, whether one takes email, whether one works on what was taken, which ones the name leads to, and
// whether one of these works on it.
type mailPeers struct {
	there, take, work bool
	// meant are those that hear so themselves, and those whose address the name leads to by what this node
	// hears. EACH ASKS A DNS SERVER OF ITS OWN, and one that says the old entry on for an hour, or loses a
	// question, says nothing of where email goes. split is that each of them hears itself that it leads elsewhere.
	meant             []string
	meantWorks, split bool
}

// sayFor is whether what keeps the company's email is theirs to say, and not that of this server, which
// stands as own says: the name leads to one of them and not here. ALL THAT THIS ONE COULD SAY IS TO CHANGE THE
// DNS BACK, whichever of its tests says no: the SPF entry too is right without its address.
func (p mailPeers) sayFor(own *coord.MailStatus) bool {
	return len(p.meant) > 0 && emailAnswer(own.Tests, emailAddressTest).Answer == coord.MailNo
}

// hearOtherwise is what a server says that waits for them while they hear themselves that the name leads elsewhere.
// NOBODY IS TOLD TO CHANGE THE DNS: that is what somebody has just done.
func (p mailPeers) hearOtherwise() string {
	they := words.And(p.meant)
	return fmt.Sprintf("The mail server's name leads to %s by what the DNS says to this server, and elsewhere by what it says to %s. A DNS "+
		"server goes on saying an entry that was changed for as long as that allowed, an hour as a rule and seldom more than a day, so "+
		"leave the entries as they are. If it lasts longer, see which DNS servers /etc/resolv.conf names on each of these servers.", they, they)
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
	leads, sure := e.email.server.ledTo(e.emailSettings().ServerName), false
	for node, r := range coord.LiveNodeStatuses(records, leases) {
		if r.Mail == nil || node == e.selfNode() {
			continue
		}
		is.take, is.work = is.take || TakesEmail(r.Mail), is.work || r.Mail.Works
		hears := emailAnswer(r.Mail.Tests, emailAddressTest).Answer
		its, unknown := netip.ParseAddr(r.Mail.Address)
		if r.Mail.State != coord.MailOff && (hears == coord.MailYes || unknown == nil && slices.Contains(leads, its)) {
			is.meant, is.meantWorks, sure = append(is.meant, node), is.meantWorks || r.Mail.Works, sure || hears != coord.MailNo
		}
	}
	is.split = len(is.meant) > 0 && !sure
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
// others have all that strangers may have ([filledBy]). NONE COMES TO A SERVER THAT THE NAME HAS LEFT, so its
// open door is nobody's way in. WHERE NO DNS SERVER ANSWERS none does from the first question on, so that
// counts before it is a no: of two servers that ask the same ones neither may believe for five minutes that
// the other takes email.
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
