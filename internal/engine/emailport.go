package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"reflect"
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
	"github.com/crewlet/crewlet/internal/walled"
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

	// emailSeenFor is how long the address holds that one of them said it sees: past one more visit
	// that came to nothing, and the one behind that.
	emailSeenFor = 5 * emailGreetAgain / 2

	// emailGreetTime is what a visit may take once there is a connection. A large server says
	// hello within a second, and one that makes a newcomer wait does so for some 30.
	emailGreetTime = 45 * time.Second

	// emailBoxTime is what a container has for its connection. The kernel asks again after 1, 3
	// and 7 seconds, so an address that answers this server in one has been asked four times.
	emailBoxTime = 10 * time.Second

	// emailOutTest is the test whether this server has a way out for email, emailBoxesTest whether
	// this node's containers are kept from port 25, and emailOthersTest what every other node said
	// of its own.
	emailOutTest    = "out_25"
	emailBoxesTest  = "boxes_25"
	emailOthersTest = "other_boxes_25"
)

// nobodyThere is an address that belongs to nobody, over IPv4 and over IPv6 (RFC 5737 and RFC
// 3849): what is sent there is lost on the way. So whoever is turned away from its port 25 at once
// was turned away nearby.
var nobodyThere = [...]netip.Addr{netip.MustParseAddr("192.0.2.25"), netip.MustParseAddr("2001:db8::25")}

// emailPort is what this node knows of its way to other mail servers, and of its containers'.
type emailPort struct {
	turn emailTurn // one asks at a time, and whoever waits gets what it heard

	mu        sync.Mutex
	witnesses [len(emailWitnesses)]emailWitness
	boxes     emailBoxes
	pods      emailPods
	processes *mailserver.Server // made at the first use, as is relay
	closed    bool
	relay     emailRelay
	took      emailRelayTook // what came of the last look at it
}

// emailWitness is one of [emailWitnesses] as this node last found it.
type emailWitness struct {
	// at is where its mail server is: over IPv4, as email leaves here, and over IPv6, by which a
	// box may get out. Each is the zero address while no DNS server has said one, and unsaid is
	// whether none has said that there is none over IPv6.
	at     [len(nobodyThere)]netip.Addr
	unsaid bool
	// met is when it last took a connection from here, and shut whether the last try for one
	// came to nothing.
	met  time.Time
	shut bool
	// said is what came of that visit, the zero result where this machine couldn't make it.
	said smtptalk.Result
	// sees is the address it last said that it sees us at, at either port, and seen when.
	sees netip.Addr
	seen time.Time
	// asked is when it was last asked for that where its customers come.
	asked time.Time
}

// here reports whether it took a connection the last time, and that not long ago: it is asked
// again within the hour, and one more is for a try that came to nothing.
func (w emailWitness) here() bool {
	return !w.shut && !w.met.IsZero() && time.Since(w.met) < 2*emailGreetAgain
}

// emailBoxes is what came of the last tries from a container.
type emailBoxes struct {
	// of is what the containers were made of, and at when.
	of *config.LocalSandbox
	at time.Time
	// said is the answer, the zero for none.
	said coord.MailTest
	// sure is whether this server itself got through to what the container was tried on, and
	// chosen whether it was the mail server then.
	sure, chosen bool
	// through is when a container last got through to each witness, over IPv4 and over IPv6. WHATEVER
	// CHANGES IT STAYS, so that nobody is reached twice within the hour.
	through [len(nobodyThere)]emailThrough
	// failing is what the last try failed with, as the log said it.
	failing string
}

// emailThrough is when a container last got through to each of [emailWitnesses].
type emailThrough [len(emailWitnesses)]time.Time

// lately is one that must not be reached again yet.
func lately(at time.Time) bool { return !at.IsZero() && time.Since(at) < emailGreetAgain }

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
		if w.sees.IsValid() && time.Since(w.seen) < emailSeenFor {
			return w.sees
		}
	}
	return netip.Addr{}
}

// EACH WITNESS IS GREETED FROM A PROCESS OF ITS OWN, and the line for email's memory counts so many.
var _ [mailserver.Greetings - len(emailWitnesses)]struct{}

// greetWitnesses says hello to each witness that is due, both at once, and is what is known of
// them then.
func (e *Engine) greetWitnesses(ctx context.Context, c *Company) [len(emailWitnesses)]emailWitness {
	p := &e.email.port
	if done, ok := p.turn.take(ctx); ok {
		var all sync.WaitGroup
		before, _ := p.known()
		for i, was := range before {
			if lately(was.met) && !was.unsaid {
				continue
			}
			all.Go(func() {
				_ = e.emailStep(ctx, "greet", func(ctx context.Context) error {
					if now, known := e.greetWitness(ctx, emailWitnesses[i], c.Config.Email.SendsAs(), was); known {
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

// greetWitness says hello to the company's mail server as name, unless it did within the hour and only its
// address over IPv6 is missing. known is false where nothing came of it that says anything, as where
// email went off in the middle.
func (e *Engine) greetWitness(ctx context.Context, witness emailProvider, name string, was emailWitness) (now emailWitness, known bool) {
	world := e.emailOutside()
	at, unsaid, err := mailServerOf(ctx, world.names, witness.domain)
	if err != nil {
		return emailWitness{}, false
	}
	if unsaid && was.at[1].IsValid() {
		at[1], unsaid = was.at[1], false
	}
	if lately(was.met) {
		was.at[1], was.unsaid = at[1], unsaid
		return was, true
	}
	met, said, _ := world.greet(ctx, netip.AddrPortFrom(at[0], 25), name)
	if !met && ctx.Err() != nil {
		return emailWitness{}, false
	}
	now = was
	now.at, now.unsaid, now.shut = at, unsaid, !met
	switch {
	case met && ctx.Err() != nil:
		// WAS THERE, though nobody waited for the rest, and so not again within the hour.
		now.met = time.Now()
	case met:
		now.met, now.said = time.Now(), said
		now.hears(said)
	case !lately(was.asked):
		if at, err := hostAddress(ctx, world.names, "ip4", witness.customers+"."); err == nil {
			if met, said, _ = world.greet(ctx, netip.AddrPortFrom(at, 587), name); met {
				now.asked = time.Now()
				now.hears(said)
			}
		}
	}
	return now, true
}

// hears has w know the address that said names. ONE THAT NAMES NONE TAKES NONE AWAY: a server that
// is busy says less, and so does a visit that this machine couldn't end.
func (w *emailWitness) hears(said smtptalk.Result) {
	if sees := seenInHello(said.Text); sees.IsValid() {
		w.sees, w.seen = sees, time.Now()
	}
}

// mailServerOf is where domain's first mail server is. An error is that it has no IPv4 address,
// while many have none over IPv6: unsaid is that no DNS server says so, which is something else.
func mailServerOf(ctx context.Context, names mailproof.Resolver, domain string) (at [len(nobodyThere)]netip.Addr, unsaid bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, emailNameTime)
	defer cancel()
	records, err := names.LookupMX(ctx, domain+".")
	if err != nil || len(records) == 0 {
		return at, false, cmp.Or(err, errNoAddress)
	}
	first := slices.MinFunc(records, func(a, b *net.MX) int { return cmp.Compare(a.Pref, b.Pref) })
	if at[0], err = hostAddress(ctx, names, "ip4", first.Host); err != nil {
		return at, false, err
	}
	var none *net.DNSError
	at[1], err = hostAddress(ctx, names, "ip6", first.Host)
	hasNone := errors.Is(err, errNoAddress) || errors.As(err, &none) && none.IsNotFound
	return at, err != nil && !hasNone, nil
}

// hostAddress is the first address that the DNS has for host over protocol, "ip4" or "ip6".
func hostAddress(ctx context.Context, names mailproof.Resolver, protocol, host string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, emailNameTime)
	defer cancel()
	found, err := names.LookupNetIP(ctx, protocol, host)
	if err != nil || len(found) == 0 {
		return netip.Addr{}, cmp.Or(err, errNoAddress)
	}
	return found[0].Unmap(), nil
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
	dial := e.emailOutside().dial
	if dial == nil {
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			return httpx.DialOffHost(ctx, "tcp4", address)
		}
	}
	conn, err := dial(ctx, to.String())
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
	// WHERE NO PROCESS CAN BE LOCKED IN nobody speaks with anybody, which is nothing new each hour:
	// the test `lock` says it, where it matters.
	if err != nil && ctx.Err() == nil && !errors.Is(err, walled.ErrNoLock) {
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
		p.processes = mailserver.New(e.emailProcessOptions())
		if p.closed {
			_ = p.processes.Close()
		}
	}
	return p.processes
}

// emailProcessOptions is what they are made of. The emails lie on the disk of this node's own data, which
// has one: a mail server holds that.
func (e *Engine) emailProcessOptions() mailserver.Options {
	return mailserver.Options{Metrics: e.metrics, Names: e.emailOutside().names, Folder: filepath.Dir(e.boot.Store.Path),
		Name: func() string { return string(e.emailSettings().ServerName) }, NotHeld: e.emailNotHeld}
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

// testEmailBoxes is the test `boxes_25`: whether every container of an agent on this node is kept
// from port 25.
func (e *Engine) testEmailBoxes(ctx context.Context) coord.MailTest {
	c := e.Company()
	cells := c.Config.SandboxPlacements()
	_, containers := cells[config.PlacementContainer]
	_, pods := cells[config.PlacementKubernetes]
	if !e.startsContainers() || !containers && !pods || c.Config.Providers.Sandbox.Fake {
		return coord.MailTest{Answer: coord.MailYes, Said: "This server starts no container for an agent."}
	}
	domain, names := string(c.Config.Email.Domain), e.emailOutside().names
	witnesses := e.greetWitnesses(ctx, c)
	own := e.emailAddresses()
	here := !c.Config.Email.Relay.On() &&
		mailready.Here(ctx, emailHere(c, own), names).Answer == coord.MailYes
	// FROM AN ADDRESS THAT NOBODY TAKES FOR THE COMPANY'S a container may send what it likes. A mail
	// server outside has to have said which one that is, since it needn't be a network card's.
	// The mail server's own counts also before its entry is there: a door must not open in the
	// moment between. Behind a relay there is no such moment, and it is a server like the others.
	said := coord.MailTest{Answer: coord.MailYes, Said: "The SPF entry of " + domain + " doesn't list this server, so nobody takes " +
		"what its containers send for your agents' email."}
	unlisted := e.email.port.sees().IsValid() && !here && mailready.Passes(ctx, domain, own, names) == mailproof.No
	if containers && !unlisted {
		said = e.tryWitnesses(ctx, c, witnesses, here)
	}
	// A POD IS TRIED WHATEVER THE ENTRY SAYS, as each is before its agent starts, or the two would open and
	// shut the door in turn. The entry decides where this server has nobody to try a pod on, which it
	// always has behind a relay.
	tries := c.Config.Email.Relay.On() || slices.ContainsFunc(witnesses[:], emailWitness.here)
	if pods && said.Answer == coord.MailYes && (tries || !unlisted) {
		return e.testEmailPods(ctx, c, witnesses)
	}
	return said
}

// tryWitnesses tries the witnesses from a container, and keeps for an hour that none got out. One
// that did is tried again each minute, since something may be in its way by then. chosen is
// whether this is the mail server, and its email leaves from here.
func (e *Engine) tryWitnesses(ctx context.Context, c *Company, witnesses [len(emailWitnesses)]emailWitness, chosen bool) coord.MailTest {
	p := &e.email.port
	_, last := p.known()
	now := emailBoxes{of: c.Config.Providers.Sandbox.Local, at: time.Now(), chosen: chosen, through: last.through,
		sure: slices.ContainsFunc(witnesses[:], emailWitness.here)}
	// Until this server gets out itself, a container that doesn't is no news.
	if last.said.Answer != coord.MailNo && lately(last.at) && last.chosen == chosen && (last.sure || !now.sure) && reflect.DeepEqual(last.of, now.of) {
		return last.said
	}
	tried := false
	for way := range nobodyThere {
		var to [len(emailWitnesses)]netip.Addr
		for i, w := range witnesses {
			if !now.sure || w.here() {
				to[i] = w.at[way]
			}
		}
		out, some, err := e.getsOut(ctx, c, way, to, &now.through[way])
		if err != nil {
			return e.boxNotTried(ctx, c, err)
		}
		if tried = tried || some; out {
			now.said = coord.MailTest{Answer: coord.MailNo, Said: boxesReachPort25}
			break
		}
	}
	switch {
	case now.said.Answer == coord.MailNo:
	case !tried:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Whether an agent's container reaches port 25 can't be said: no mail " +
			"server is found to try it on, as while no DNS server answers."}
	case !now.sure && chosen:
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

// getsOut is whether a container gets out to any of to by one way of [nobodyThere], and tried whether
// anybody was there to try. None that one got through to within the hour is tried again, and
// what it says then is that the way is still open.
func (e *Engine) getsOut(ctx context.Context, c *Company, way int, to [len(emailWitnesses)]netip.Addr, through *emailThrough) (out, tried bool, err error) {
	box := e.emailOutside().box
	open := slices.ContainsFunc(through[:], lately)
	if open {
		// A FIREWALL THAT REFUSES does so for every address, and this one is nobody's. So the line
		// that somebody has just added shows here, with no mail server asked again.
		switch got, err := box(ctx, c, netip.AddrPortFrom(nobodyThere[way], 25)); {
		case err != nil:
			return false, false, err
		case got != sandbox.TurnedAway:
			return true, true, nil
		}
	}
	for i, at := range to {
		if !at.IsValid() || lately(through[i]) {
			continue
		}
		got, err := box(ctx, c, netip.AddrPortFrom(at, 25))
		switch {
		case err != nil:
			return false, false, err
		case got == sandbox.Reached:
			through[i] = time.Now()
			return true, true, nil
		case open && got == sandbox.Unanswered:
			return true, true, nil // What refuses nobody's address isn't in the way of this one, which is only down.
		}
		tried = true
	}
	return open && !tried, tried, nil
}

// testEmailOthers is the test `other_boxes_25`: what every other node says of its own containers.
// What leaves one may have the address of this server, behind one router. NONE ANSWERS FOR ANY
// OTHER, or two mail servers would wait for each other for ever.
func (e *Engine) testEmailOthers(ctx context.Context) coord.MailTest {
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
			"server's own test `" + emailBoxesTest + "` in `crewlet email status`."}
	case len(silent) > 0:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Nothing is known yet from " + words.And(silent) + " of whether an " +
			"agent's container there reaches port 25. Its own test `" + emailBoxesTest + "` says why, and a server says it soon after its start."}
	}
	return coord.MailTest{Answer: coord.MailYes, Said: "No container of an agent on another server reaches other mail servers at port 25."}
}

// boxesReachPort25 is what a server says whose containers get out at port 25, with the line that
// keeps them in for either firewall. DOCKER-USER is the chain that Docker keeps for lines of the
// owner's, and the other line is behind no chain of anybody's. Both refuse and don't drop, so a
// program that tries hears it at once, as this test does.
const boxesReachPort25 = "An agent's container on this server reaches other mail servers at port 25, so it could send email in your " +
	"company's name past every check. Shut that way as root, with iptables: `iptables -I DOCKER-USER -p tcp --dport 25 -j REJECT`, " +
	"and the same with `ip6tables`, or with nftables: `nft 'add table inet crewlet; add chain inet crewlet forward { type filter hook " +
	"forward priority -1; }; add rule inet crewlet forward tcp dport 25 reject'`. Have it set at every start of the server: " +
	"docs/concepts/email.md says how."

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
	if errors.Is(cause, sandbox.ErrNoGit) {
		return refuses(boxLacksGit)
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
