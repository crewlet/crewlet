package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// WHO GETS OUT AT PORT 25, where mail servers hand each other email. This server has to, unless the
// company has a relay (emailrelay.go), and many hosts keep that port shut until somebody asks. No
// container of an agent may: it would send in the company's name from the very address that the SPF
// entry lists, past every check. Both are tried for what they are, on mail servers of others.

// emailWitnesses are the companies whose mail servers are asked.
//
// THE TWO LARGEST THERE ARE. One of them is always up, neither notices one more hello, and what
// agents send goes there more than anywhere else. And both say in their answer to a hello which
// address they see, which a server behind a router learns nowhere else.
var emailWitnesses = [...]emailProvider{{"gmail.com", "smtp.gmail.com"}, {"outlook.com", "smtp.office365.com"}}

// emailProvider is one of them, by its mail domain. At customers it takes the email of its own
// customers, at port 587, and says there too which address it sees: hardly a host keeps that port
// shut, so a server that port 25 is shut for learns its address there.
type emailProvider struct{ domain, customers string }

const (
	// emailGreetAgain is how long what came of a visit to one of them holds, so none is asked
	// more often than once an hour, also by a server whose email is turned on and off: more
	// would be a visitor that never brings an email, which looks like somebody who tries doors.
	emailGreetAgain = time.Hour

	// emailGreetTime is what a visit may take once there is a connection. A large server says
	// hello within a second, and one that makes a newcomer wait does so for some 30.
	emailGreetTime = 45 * time.Second

	// emailBoxTime is what a container has for its connection. The kernel asks again after 1, 3
	// and 7 seconds, so an address that answers this server in one has been asked four times.
	emailBoxTime = 10 * time.Second

	// emailBoxesTest is the test whether an agent's container is kept from port 25, which every
	// node answers for itself and a mail server reads of all of them.
	emailBoxesTest = "boxes_25"
)

// nobodyThere is an address that belongs to nobody (TEST-NET-1, RFC 5737): what is sent there is
// lost on the way. So whoever is turned away from its port 25 at once was turned away nearby.
var nobodyThere = netip.MustParseAddrPort("192.0.2.25:25")

// emailPort is what this node knows of its way to other mail servers, and of its containers'.
type emailPort struct {
	turn emailTurn // one asks at a time, and whoever waits gets what it heard

	mu        sync.Mutex
	witnesses [len(emailWitnesses)]emailWitness
	boxes     emailBoxes
	processes *mailserver.Server // made at the first use, as is relay
	closed    bool
	relay     emailRelay
	took      emailRelayTook // what came of the last look at it
}

// emailWitness is one of [emailWitnesses] as this node last found it.
type emailWitness struct {
	// at is where its mail server is, the zero address while no DNS server has said it.
	at netip.Addr
	// met is when it last took a connection from here, and shut whether the last try for one
	// came to nothing.
	met  time.Time
	shut bool
	// said is what came of that visit, the zero result where this machine couldn't make it.
	said smtptalk.Result
	// sees is the address it saw us at, and seen when it was last asked, at either port.
	sees netip.Addr
	seen time.Time
}

// here reports whether it took a connection the last time, and that not long ago: it is asked
// again within the hour, and one more is for a try that came to nothing.
func (w emailWitness) here() bool {
	return !w.shut && !w.met.IsZero() && time.Since(w.met) < 2*emailGreetAgain
}

// emailBoxes is what came of the last tries from a container.
type emailBoxes struct {
	of   *Company // the settings they were made under
	at   time.Time
	said coord.MailTest // the zero for none
	// sure is whether this server itself got through to what the container was tried on, and
	// chosen whether it was the mail server then.
	sure, chosen bool
	// reached is when a container last got through to each witness.
	reached [len(emailWitnesses)]time.Time
	// failing is what the last try failed with, as the log said it.
	failing string
}

// known is what is known of each witness, and what came of the containers.
func (p *emailPort) known() ([len(emailWitnesses)]emailWitness, emailBoxes) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.witnesses, p.boxes
}

// sees is the address that the first witness who says one saw this server at, the zero address
// where none did.
func (p *emailPort) sees() netip.Addr {
	witnesses, _ := p.known()
	for _, w := range witnesses {
		// ALSO WHERE THE LAST TRY CAME TO NOTHING: the port is shut then, and not another address.
		if w.sees.IsValid() && time.Since(w.seen) < 2*emailGreetAgain {
			return w.sees
		}
	}
	return netip.Addr{}
}

// greetWitnesses says hello to each witness that is due, both at once, and is what is known of
// them then.
func (e *Engine) greetWitnesses(ctx context.Context, c *Company) [len(emailWitnesses)]emailWitness {
	p := &e.email.port
	if done, ok := p.turn.take(ctx); ok {
		var all sync.WaitGroup
		before, _ := p.known()
		for i, was := range before {
			if !was.met.IsZero() && time.Since(was.met) < emailGreetAgain {
				continue
			}
			all.Go(func() {
				_ = e.emailStep(ctx, "greet", func(ctx context.Context) error {
					if now, known := e.greetWitness(ctx, emailWitnesses[i], c.Config.Email.ServerName, was); known {
						p.mu.Lock()
						defer p.mu.Unlock()
						p.witnesses[i] = now
					}
					return nil
				})
			})
		}
		all.Wait()
		done()
	}
	now, _ := p.known()
	return now
}

// greetWitness says hello to the company's mail server as name. known is false where nothing came
// of it that says anything, as where email went off in the middle.
func (e *Engine) greetWitness(ctx context.Context, witness emailProvider, name string, was emailWitness) (now emailWitness, known bool) {
	world := e.emailOutside()
	at, err := mailServerOf(ctx, world.names, witness.domain)
	if err != nil {
		return emailWitness{}, false
	}
	met, said, err := world.greet(ctx, netip.AddrPortFrom(at, 25), name)
	switch {
	case ctx.Err() != nil:
		return emailWitness{}, false
	case !met:
		was.at, was.shut = at, true
		if len(world.cards()) == 0 && time.Since(was.seen) >= emailGreetAgain {
			if sees, met := e.askOurAddress(ctx, witness, name); met {
				was.sees, was.seen = sees, time.Now()
			}
		}
		return was, true
	case err != nil:
		return emailWitness{at: at, met: time.Now()}, true
	}
	return emailWitness{at: at, met: time.Now(), said: said, sees: seenInHello(said.Text), seen: time.Now()}, true
}

// askOurAddress is the address that a witness sees this server at where its customers come, and
// whether it took the connection.
func (e *Engine) askOurAddress(ctx context.Context, witness emailProvider, name string) (sees netip.Addr, met bool) {
	world := e.emailOutside()
	at, err := hostAddress(ctx, world.names, witness.customers+".")
	if err != nil {
		return netip.Addr{}, false
	}
	met, said, _ := world.greet(ctx, netip.AddrPortFrom(at, 587), name)
	return seenInHello(said.Text), met
}

// mailServerOf is the address of domain's first mail server, over IPv4 as email leaves here.
func mailServerOf(ctx context.Context, names mailproof.Resolver, domain string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, emailNameTime)
	defer cancel()
	records, err := names.LookupMX(ctx, domain+".")
	if err != nil || len(records) == 0 {
		return netip.Addr{}, cmp.Or(err, errNoAddress)
	}
	first := slices.MinFunc(records, func(a, b *net.MX) int { return cmp.Compare(a.Pref, b.Pref) })
	return hostAddress(ctx, names, first.Host)
}

// hostAddress is the first IPv4 address that the DNS has for host.
func hostAddress(ctx context.Context, names mailproof.Resolver, host string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, emailNameTime)
	defer cancel()
	addresses, err := names.LookupNetIP(ctx, "ip4", host)
	if err != nil || len(addresses) == 0 {
		return netip.Addr{}, cmp.Or(err, errNoAddress)
	}
	return addresses[0].Unmap(), nil
}

var errNoAddress = errors.New("the domain names no mail server with an IPv4 address")

// seenInHello is the address that a mail server says in its answer to a hello it sees, in brackets
// as RFC 5321 writes one. A public one alone is ours.
func seenInHello(said string) netip.Addr {
	for _, piece := range strings.Split(said, "[") {
		inside, _, closed := strings.Cut(piece, "]")
		if a, err := netip.ParseAddr(inside); closed && err == nil && a.Is4() && httpx.Public(a) {
			return a
		}
	}
	return netip.Addr{}
}

// greetAt is [emailWorld.greet] from this machine.
func (e *Engine) greetAt(ctx context.Context, to netip.AddrPort, name string) (met bool, said smtptalk.Result, err error) {
	conn, err := httpx.DialOffHost(ctx, "tcp4", to.String())
	if err != nil {
		return false, smtptalk.Result{}, err
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		_ = conn.Close()
		return true, smtptalk.Result{}, errors.New("the connection is not one of TCP")
	}
	ctx, cancel := context.WithTimeout(ctx, emailGreetTime)
	defer cancel()
	said, err = e.emailProcesses().Greet(ctx, tcp, name)
	if err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "email_greeting_failed", "error", err, "detail",
			"another mail server took the connection, and this machine couldn't speak with it; it tries again in an hour")
	}
	return true, said, err
}

// emailProcesses is what opens emails on this node and speaks with other mail servers, each time
// in a process of its own (internal/email/mailserver). There is one, which [Engine.stopEmail]
// closes.
func (e *Engine) emailProcesses() *mailserver.Server {
	p := &e.email.port
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.processes == nil {
		p.processes = mailserver.New(mailserver.Options{Metrics: e.metrics})
		if p.closed {
			_ = p.processes.Close()
		}
	}
	return p.processes
}

// closeEmailProcesses ends them, and has whoever asks later find none.
func (e *Engine) closeEmailProcesses() {
	p := &e.email.port
	p.mu.Lock()
	processes := p.processes
	p.closed = true
	p.mu.Unlock()
	if processes != nil {
		_ = processes.Close()
	}
}

// testEmailOut is the test `out_25`: whether other mail servers can be reached from here, or the
// company's relay where it has one.
func (e *Engine) testEmailOut(ctx context.Context) coord.MailTest {
	c := e.Company()
	if a, relayed := e.relayAccount(c); relayed {
		return e.testEmailRelay(ctx, c, a)
	}
	var greet, refuse, shut, unclear []words.Said
	for i, w := range e.greetWitnesses(ctx, c) {
		name := words.Said(emailWitnesses[i].domain)
		switch {
		case w.shut:
			shut = append(shut, name)
		case !w.here():
			unclear = append(unclear, name)
		case w.said.Outcome == smtptalk.Greeted:
			greet = append(greet, name)
		case w.said.Outcome == smtptalk.Refused:
			refuse = append(refuse, name)
		default:
			unclear = append(unclear, name)
		}
	}
	switch {
	case len(greet) > 0:
		return coord.MailTest{Answer: coord.MailYes, Said: "This server reaches other mail servers at port 25: " +
			words.And(greet) + " said hello."}
	case len(refuse) > 0:
		return coord.MailTest{Answer: coord.MailNo, Said: "Port 25 is open, but " + words.And(refuse) + " refused this server " +
			"before any email. Its address is most likely on a list of senders of spam, from whoever had it before. Ask where " +
			"you rent the server to have it taken off, or for another address."}
	case len(unclear) == 0:
		return coord.MailTest{Answer: coord.MailNo, Said: "This server reaches no mail server at port 25: " + words.And(shut) +
			" took no connection. Most hosts keep that port shut until you ask, and some never open it: ask where you rent the " +
			"server to open port 25 outwards, or send through a relay (`email.relay`). A firewall of your own can be in the way as " +
			"well. docs/concepts/email.md says how it is at the large ones."}
	}
	return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether this server reaches other mail servers at port 25 can't " +
		"be said now: no answer came that tells. Either no DNS server says where they are, or they are down, or this machine " +
		"can't speak with them, and then its log says why (`email_greeting_failed`)."}
}

// startsContainers reports whether this node makes containers for what agents write: for their
// runs, or for the checks of their code.
func (e *Engine) startsContainers() bool {
	n := e.native.Load()
	return e.profile.RunsSeats() || n != nil && n.checkRunner != nil
}

// tryFromBox is [emailWorld.box] on this machine.
func tryFromBox(ctx context.Context, c *Company, to netip.AddrPort) (sandbox.Reach, error) {
	cell, ok := c.catalogue.ClosedBoxes()
	if !ok {
		return "", errors.New("engine: this node has nothing to make a container with")
	}
	return cell.TryAddress(ctx, to, emailBoxTime)
}

// testEmailBoxes is the test `boxes_25`: whether every container of an agent is kept from port 25.
// Each node tries it for its own, and a mail server's answer is that of all of them, since what
// leaves another node may have the address of this one, behind one router.
func (e *Engine) testEmailBoxes(ctx context.Context) coord.MailTest {
	own := e.tryEmailBoxes(ctx)
	if own.Answer == coord.MailNo || !e.mailServer() {
		return own
	}
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{Mail: true})
	if err != nil {
		return emailUnheard
	}
	said := coord.LiveNodeStatuses(records, leases)
	var reach, silent []string
	for _, lease := range leases {
		node, ok := coord.NodeID(lease.Resource)
		if !ok || node == e.selfNode() {
			continue
		}
		var its coord.MailTest
		if r := said[node]; r.Mail != nil {
			its = emailAnswer(r.Mail.Tests, emailBoxesTest)
		}
		switch its.Answer {
		case coord.MailYes:
		case coord.MailNo:
			reach = append(reach, node)
		default:
			silent = append(silent, node)
		}
	}
	switch {
	case len(reach) > 0:
		return coord.MailTest{Answer: coord.MailNo, Said: "An agent's container on " + words.And(reach) + " reaches other mail " +
			"servers at port 25, so it could send email in your company's name past every check. What to do stands with that " +
			"server's own test in `crewlet email status`."}
	case own.Answer != coord.MailYes || len(silent) == 0:
		return own
	}
	return coord.MailTest{Answer: coord.MailCantTell, Said: "Nothing is known yet from " + words.And(silent) + " of whether an " +
		"agent's container there reaches port 25. Its own test says why, and a server says it soon after its start."}
}

// tryEmailBoxes is [Engine.testEmailBoxes] for this node alone, kept for the next tries: what
// holds is asked again in an hour, and one that got through as soon as something may be in its
// way.
func (e *Engine) tryEmailBoxes(ctx context.Context) coord.MailTest {
	c := e.Company()
	cells := c.Config.SandboxPlacements()
	_, containers := cells[config.PlacementContainer]
	_, pods := cells[config.PlacementKubernetes]
	switch {
	case !e.startsContainers() || !containers && !pods || c.Config.Providers.Sandbox.Fake:
		return coord.MailTest{Answer: coord.MailYes, Said: "This server starts no container for an agent."}
	case pods:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Agents' commands can run in pods on Kubernetes here, and this version of " +
			"Crewlet can't try whether a pod reaches port 25. So no mail server opens its door."}
	}
	domain, names := c.Config.Email.Domain, e.emailOutside().names
	own := e.emailAddresses()
	if len(own) == 0 {
		e.greetWitnesses(ctx, c)
		own = e.emailAddresses()
	}
	// FROM AN ADDRESS THAT NOBODY TAKES FOR THE COMPANY'S a container may send what it likes. One
	// that nobody knows counts as the company's, and so does a mail server's own, also before
	// its entry is there: a door must not open in the moment between. Behind a relay it never is.
	here := mailready.Here(ctx, mailready.Want{Domain: domain, Server: c.Config.Email.ServerName, Addresses: own}, names).Answer == coord.MailYes
	relayed, listed := c.Config.Email.Relay.On(), mailproof.Unknown
	if len(own) > 0 && (relayed || !here) {
		listed = mailready.Lists(ctx, domain, own[0], names)
	}
	if listed == mailproof.No {
		return coord.MailTest{Answer: coord.MailYes, Said: "The SPF entry of " + domain + " doesn't list this server, so nobody takes " +
			"what its containers send for your agents' email."}
	}
	got := e.tryWitnesses(ctx, c, e.greetWitnesses(ctx, c), here)
	if relayed && listed == mailproof.Yes && got.Answer == coord.MailCantTell {
		// WITH PORT 25 SHUT FOR THIS SERVER TOO nobody will ever know, so what can be done is said.
		got.Said = "The SPF entry of " + domain + " lists this server, so what an agent's container sends at port 25 would pass for " +
			"your agents' email, and whether it gets out there can't be said now. Your emails leave from your relay: take this " +
			"server out of that entry, and it doesn't matter any more."
	}
	return got
}

// tryWitnesses tries the witnesses from a container, none that one got through to within the
// hour. chosen is whether this is the mail server.
func (e *Engine) tryWitnesses(ctx context.Context, c *Company, witnesses [len(emailWitnesses)]emailWitness, chosen bool) coord.MailTest {
	world, p := e.emailOutside(), &e.email.port
	_, last := p.known()
	met := slices.ContainsFunc(witnesses[:], emailWitness.here)
	refused := false
	if holds := last.of == c && last.chosen == chosen && time.Since(last.at) < emailGreetAgain; holds {
		switch last.said.Answer {
		case coord.MailYes, coord.MailCantTell:
			// Until this server gets out itself, a container that doesn't is no news.
			if last.sure || !met {
				return last.said
			}
		case coord.MailNo:
			// A FIREWALL THAT REFUSES does so for every address, and this one is nobody's. So the
			// line that somebody has just added shows here, with no mail server asked again.
			if got, err := world.box(ctx, c, nobodyThere); err != nil || got != sandbox.TurnedAway {
				return last.said
			}
			refused = true
		}
	}
	now := emailBoxes{of: c, at: time.Now(), sure: met, chosen: chosen, reached: last.reached}
	tried := false
	for i, w := range witnesses {
		if !w.at.IsValid() || met && !w.here() || !now.reached[i].IsZero() && time.Since(now.reached[i]) < emailGreetAgain {
			continue
		}
		got, err := world.box(ctx, c, netip.AddrPortFrom(w.at, 25))
		if err != nil {
			return e.boxNotTried(ctx, c, err)
		}
		if refused && got == sandbox.Unanswered {
			return last.said // What refuses nobody's address isn't in the way of this one, which is only down.
		}
		if tried = true; got == sandbox.Reached {
			now.reached[i] = time.Now()
			now.said = coord.MailTest{Answer: coord.MailNo, Said: boxesReachPort25}
			break
		}
	}
	switch {
	case now.said.Answer == coord.MailNo:
	case !tried && last.said.Answer == coord.MailNo:
		return last.said // Each was reached within the hour, so what has changed since shows after it.
	case !tried:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's container reaches port 25 can't be said: no mail " +
			"server is found to try it on, as while no DNS server answers."}
	case !met && chosen:
		now.said = coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's container is kept from port 25 can't be said while " +
			"this server itself reaches no mail server there."}
	default:
		now.said = coord.MailTest{Answer: coord.MailYes, Said: "No container of an agent reaches other mail servers at port 25 from this server."}
	}
	now.failing = sayFailing(ctx, last.failing, nil, boxesNotTried, boxesTried, "")
	p.mu.Lock()
	defer p.mu.Unlock()
	p.boxes = now
	return now.said
}

// boxesReachPort25 is what a server says whose containers get out at port 25, with the line that
// keeps them in for either firewall. DOCKER-USER is the chain that Docker keeps for lines of the
// owner's, and the other line is behind no chain of anybody's. Both refuse and don't drop, so a
// program that tries hears it at once, as this test does.
const boxesReachPort25 = "An agent's container on this server reaches other mail servers at port 25, so it could send email in your " +
	"company's name past every check. Shut that way as root, with iptables: `iptables -I DOCKER-USER -p tcp --dport 25 -j REJECT`, " +
	"or with nftables: `nft 'add table inet crewlet; add chain inet crewlet forward { type filter hook forward priority -1; }; " +
	"add rule inet crewlet forward tcp dport 25 reject'`. Have it set at every start of the server: docs/concepts/email.md says how."

// What the log says where no container can be made to try with, and where one can again.
const (
	boxesNotTried = "email_box_not_tried"
	boxesTried    = "email_box_tried"
)

// boxNotTried is the answer where no container could be made, for cause.
func (e *Engine) boxNotTried(ctx context.Context, c *Company, cause error) coord.MailTest {
	if errors.Is(cause, sandbox.ErrImageAbsent) {
		if cell, ok := c.catalogue.ClosedBoxes(); ok {
			e.fetchQuestionImage(c.questionBoxes, cell) //nolint:contextcheck // under the engine's own lifetime: the image is for the tries after this one
		}
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's container reaches port 25 is tried as soon as the " +
			"image of the containers is on this server. It is being fetched."}
	}
	if ctx.Err() == nil {
		p := &e.email.port
		p.mu.Lock()
		defer p.mu.Unlock()
		p.boxes.failing = sayFailing(ctx, p.boxes.failing, fmt.Errorf("%s: %w", emailBoxesTest, cause), boxesNotTried, boxesTried,
			"whether an agent's container reaches port 25 can't be said, and no door for email opens; it is tried again every minute")
	}
	return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's container reaches port 25 can't be said: none could be " +
		"started to try it from. This server's log says why (`" + boxesNotTried + "`)."}
}
