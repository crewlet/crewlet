package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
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
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/testbinary"
	"github.com/crewlet/crewlet/internal/walled"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A MAIL SERVER NEEDS IN THE DNS, which somebody enters by hand (internal/email/mailready
// says what and why). The entries are there to read as soon as the settings name a mail domain,
// with email off too, and three tests of a mail server ask whether they stand. What it needs of
// port 25 at others is in emailport.go, and what of its own machine in emailmachine.go.

const (
	// emailJudgedFor is how old an answer about the entries may be for a test. Two of them ask
	// at one moment, and share it; the next minute asks anew.
	emailJudgedFor = 30 * time.Second

	// emailShownFor is how old one may be for a person, who may look every few seconds: as long
	// as a test waits before it asks again.
	emailShownFor = emailEvery

	// emailShownIn is how long a person waits for what a DNS server says, which answers within
	// a fraction of a second or, mostly, never. What isn't known by then is "can't tell".
	emailShownIn = 5 * time.Second

	// emailNameTime is the time for one question to the DNS, in which two servers can be asked
	// one after the other, as in internal/email/mailready.
	emailNameTime = 5 * time.Second

	// emailNamesTest is the test whether a DNS server answers this machine at all.
	emailNamesTest = "dns_answers"

	// emailSilentCounts is for how long none has to answer until that test says no, which an operator hears of
	// at once: the time after which it is an alarm that nobody can reach the agents, since nobody can while no
	// DNS server answers. One that starts anew is back sooner, and what came or waited by then goes on by itself.
	emailSilentCounts = statelog.EmailNotTakenAlarm
)

// emailWorld is what a mail server and its tests meet outside this process.
type emailWorld struct {
	// names answers questions to the DNS ([mailserver.Names]).
	names mailready.DNS
	// cards is the public IPv4 addresses on this machine's network cards.
	cards func() []netip.Addr
	// greet says hello as name to the mail server at an address and a port, and leaves. met is
	// whether anything there took the connection; an error after that is about this machine.
	greet func(ctx context.Context, to netip.AddrPort, name string) (met bool, said smtptalk.Result, err error)
	// dial connects to another mail server ([mailout.Road.Dial]), and relay to the company's relay, by
	// its name and port ([mailout.Relay.Dial]). Nil is this machine's own way.
	dial, relay func(ctx context.Context, address string) (net.Conn, error)
	// box is how far a container comes with an address that is made as one of c's agents has it.
	box func(ctx context.Context, c *Company, to netip.AddrPort) (sandbox.Reach, error)
	// pod has look see how far a pod comes that is made as one of c's agents has it, on the machine of
	// the cluster called on, or on any where that is "" ([sandbox.KubeBoxes.TryFromPod]). pods are those of
	// this node that agents are in, and connects whether this server itself gets a connection there.
	pod      func(ctx context.Context, c *Company, on string, look sandbox.Admit) error
	pods     func(ctx context.Context, c *Company) ([]sandbox.Inside, error)
	connects func(ctx context.Context, to netip.AddrPort) bool
	// listen opens this server's own port for email, and client is who has connected to it.
	listen func(ctx context.Context, address string) (*net.TCPListener, error)
	client func(conn *net.TCPConn) netip.Addr
	// locks is nil where this machine can lock in a process that opens emails ([walled.CanLock]).
	locks func() error
	// machine is the node of the Kubernetes cluster that this server's pod is on, "" where nobody said one.
	machine string
}

// kubernetesNodeVar is where a pod says that, by the downward API's `spec.nodeName`: nothing inside it knows.
const kubernetesNodeVar = "CREWLET_KUBERNETES_NODE"

// emailOutside is the world as this node asks it. IN A TEST BINARY NOBODY ANSWERS unless a case
// put somebody there, so that no test of the engine asks the internet.
func (e *Engine) emailOutside() emailWorld {
	switch {
	case e.email.world != nil:
		return *e.email.world
	case testbinary.Running():
		return emailWorld{names: silentDNS{}, cards: func() []netip.Addr { return nil },
			relay:  func(context.Context, string) (net.Conn, error) { return nil, errSilentDNS },
			listen: noPort, client: clientOf, locks: canLock}
	}
	return emailWorld{names: mailserver.Names(), cards: publicCards, greet: e.greetAt, box: tryFromBox, pod: tryFromPod,
		pods: openPods, connects: connectsTo, listen: listenAt, client: clientOf, locks: walled.CanLock, machine: os.Getenv(kubernetesNodeVar)}
}

// MailWorld is an internet for the email of a test's node ([Options.Mail]). Whatever the node does there
// it does as with the real one: its tests of a mail server, its rules, and processes behind their walls.
type MailWorld struct {
	// Names is the DNS.
	Names mailready.DNS
	// Dial connects to a mail server: another one at its address, the company's relay by its name.
	// Listen opens this node's own port, each time that the node opens it.
	Dial   func(ctx context.Context, address string) (net.Conn, error)
	Listen func(ctx context.Context) (*net.TCPListener, error)
	// Address is this node's, as the mail servers outside see it, and Client that of whoever
	// connects to its port.
	Address, Client netip.Addr
}

// asked is w as e asks it.
func (w *MailWorld) asked(e *Engine) *emailWorld {
	return &emailWorld{names: w.Names, dial: w.Dial, relay: w.Dial, greet: e.greetAt, box: tryFromBox, pod: tryFromPod,
		pods: openPods, locks: walled.CanLock,
		cards: func() []netip.Addr { return []netip.Addr{w.Address} },
		connects: func(ctx context.Context, to netip.AddrPort) bool {
			conn, err := w.Dial(ctx, to.String())
			if err != nil {
				return false
			}
			_ = conn.Close()
			return true
		},
		listen: func(ctx context.Context, _ string) (*net.TCPListener, error) { return w.Listen(ctx) },
		client: func(*net.TCPConn) netip.Addr { return w.Client }}
}

// noPort is [emailWorld.listen] in a test binary, which opens no port for email but one that a case
// gave it.
func noPort(context.Context, string) (*net.TCPListener, error) {
	return nil, errors.New("a test has no port")
}

// canLock is [emailWorld.locks] in a test binary, whatever machine that is on.
func canLock() error { return nil }

// silentDNS is a DNS in which nobody answers.
type silentDNS struct{}

var errSilentDNS error = &net.DNSError{Err: "nobody answers in a test", IsTemporary: true}

func (silentDNS) LookupTXT(context.Context, string) ([]string, error)  { return nil, errSilentDNS }
func (silentDNS) LookupMX(context.Context, string) ([]*net.MX, error)  { return nil, errSilentDNS }
func (silentDNS) LookupAddr(context.Context, string) ([]string, error) { return nil, errSilentDNS }
func (silentDNS) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, errSilentDNS
}
func (silentDNS) HasCAA(context.Context, string) (bool, error) { return false, errSilentDNS }

// publicCards is the public IPv4 addresses on this machine's network cards, in their order.
func publicCards() (out []netip.Addr) {
	found, err := net.InterfaceAddrs()
	if err != nil {
		return nil // Then a mail server outside says it.
	}
	for _, on := range found {
		if network, ok := on.(*net.IPNet); ok {
			if a, ok := netip.AddrFromSlice(network.IP); ok && a.Unmap().Is4() && httpx.Public(a.Unmap()) {
				out = append(out, a.Unmap())
			}
		}
	}
	return out
}

// emailAddresses is this server's public IPv4 addresses as far as it knows them, the one that
// email leaves from first: what a mail server outside saw, which is all there is for a server
// behind a router, and then what its network cards have.
func (e *Engine) emailAddresses() []netip.Addr {
	var out []netip.Addr
	if sees := e.email.port.sees(); sees.IsValid() {
		out = append(out, sees)
	}
	for _, a := range e.emailOutside().cards() {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// emailSendsFrom is this node's own address, which email leaves from unless there is a relay, ""
// where it is no mail server of a company with a mail domain, or doesn't know.
func (e *Engine) emailSendsFrom() string {
	c := e.Company()
	if c == nil || c.Config == nil || c.Config.Email.Domain == "" || !e.mailServer() {
		return ""
	}
	if own := e.emailAddresses(); len(own) > 0 {
		return own[0].String()
	}
	return ""
}

// emailWant is what the entries of c are made of. EVERY LIVE SERVER THAT CAN BE A MAIL SERVER is
// in it with its address, since any node may be asked for the entries, and all of them have to
// say the same.
func (e *Engine) emailWant(ctx context.Context, c *Company) (mailready.Want, error) {
	s := c.Config.Email
	want := mailready.Want{Domain: string(s.Domain), Server: string(s.ServerName), Outgoing: string(s.OutgoingName),
		Relay: string(s.Relay.Host), Key: e.emailKey()}
	if want.Domain == "" || want.Key == nil {
		return want, nil
	}
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{Mail: true})
	if err != nil {
		return want, err
	}
	said := coord.LiveNodeStatuses(records, leases)
	addresses := map[netip.Addr]bool{}
	for node, r := range said {
		if node == e.selfNode() || r.Mail == nil {
			continue
		}
		if a, err := netip.ParseAddr(r.Mail.Address); err == nil && a.Is4() && httpx.Public(a) {
			addresses[a] = true
		}
	}
	if own, err := netip.ParseAddr(e.emailSendsFrom()); err == nil {
		addresses[own] = true
	}
	want.Addresses = slices.SortedFunc(maps.Keys(addresses), netip.Addr.Compare)
	return want, nil
}

// emailJudged is the last answer of the DNS about the company's entries.
type emailJudged struct {
	turn emailTurn // one asks at a time, and whoever waits gets what it heard

	mu      sync.Mutex
	at      time.Time
	of      mailready.Want // what the answer is about
	entries []mailready.Entry
	answers []coord.MailTest
}

// about reports whether the last answer is about want and no older than fresh.
func (j *emailJudged) about(want mailready.Want, fresh time.Duration) ([]mailready.Entry, []coord.MailTest, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	same := j.of.Domain == want.Domain && j.of.Server == want.Server && j.of.Outgoing == want.Outgoing && j.of.Relay == want.Relay &&
		j.of.Key == want.Key && j.of.Own == want.Own && slices.Equal(j.of.Addresses, want.Addresses)
	return j.entries, j.answers, same && !j.at.IsZero() && time.Since(j.at) < fresh
}

// judgeEmail is every entry that c's email needs and what the DNS says of each kind, no older than
// fresh: for the server at own alone, or for all of them where that is the zero address. Both are
// empty without a mail domain or a key. An error is that nobody can say which servers the company
// has.
func (e *Engine) judgeEmail(ctx context.Context, c *Company, own netip.Addr, fresh time.Duration) ([]mailready.Entry, []coord.MailTest, error) {
	want, err := e.emailWant(ctx, c)
	if err != nil || want.Domain == "" || want.Key == nil {
		return nil, nil, err
	}
	want.Own = own
	j, names := &e.email.judged, e.emailOutside().names
	done, asks := j.turn.take(ctx)
	if asks {
		defer done()
	}
	if entries, answers, is := j.about(want, fresh); is {
		return entries, answers, nil
	}
	chosen := mailready.Named(ctx, want, names)
	entries, answers := mailready.Entries(chosen), mailready.Judge(ctx, chosen, names)
	// WHAT CAME IN THE TIME THERE WAS IS KEPT, or a DNS server that drops one question would have
	// everybody wait who looks. Where the caller left it says nothing of the DNS.
	if !asks || errors.Is(ctx.Err(), context.Canceled) {
		return entries, answers, nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.at, j.of, j.entries, j.answers = time.Now(), want, entries, answers
	return entries, answers, nil
}

// emailTurn lets one through at a time.
type emailTurn struct {
	once sync.Once
	free chan struct{}
}

// take waits for the turn as long as ctx lasts, and done ends it.
func (t *emailTurn) take(ctx context.Context) (done func(), ok bool) {
	t.once.Do(func() { t.free = make(chan struct{}, 1) })
	select {
	case t.free <- struct{}{}:
		return func() { <-t.free }, true
	case <-ctx.Done():
		return nil, false
	}
}

// EmailEntry is one entry that the company's email needs in the DNS, and whether it stands.
type EmailEntry struct {
	mailready.Entry
	// Answer is what the DNS says of it, and Said why, with what to do about a no.
	Answer coord.MailAnswer `json:"answer"`
	Said   string           `json:"said"`
}

// emailEntries is every entry that c's email needs, for a person who enters them.
func (e *Engine) emailEntries(ctx context.Context, c *Company) ([]EmailEntry, error) {
	if c == nil || c.Config == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, emailShownIn)
	defer cancel()
	entries, answers, err := e.judgeEmail(ctx, c, netip.Addr{}, emailShownFor)
	if err != nil {
		return nil, err
	}
	out := make([]EmailEntry, 0, len(entries))
	for _, entry := range entries {
		said := emailAnswer(answers, entry.Test)
		out = append(out, EmailEntry{Entry: entry, Answer: said.Answer, Said: said.Said})
	}
	return out, nil
}

// emailAnswer is the answer of one name among several, "can't tell" where there is none.
func emailAnswer(answers []coord.MailTest, name string) coord.MailTest {
	if i := slices.IndexFunc(answers, func(t coord.MailTest) bool { return t.Name == name }); i >= 0 {
		return answers[i]
	}
	return coord.MailTest{Name: name, Answer: coord.MailCantTell}
}

// testEmailNames is the test `dns_answers`: whether a DNS server of this machine can find a name, asked as the door
// and a delivery ask it ([mailserver.Names]). ANY ANSWER IS ONE, also that there is no such name.
//
// A NEW NAME EACH TIME, below the domain of one of the witnesses. A DNS server goes on saying what it has in its
// cache, or is itself in charge of, while the line behind it is down and it finds nobody else, and the company's own
// domain is the first of these. Below the other's as well, since the DNS servers of one can be out of reach alone, or
// be taken for dead for a while after an outage.
func (e *Engine) testEmailNames(ctx context.Context) coord.MailTest {
	names, asked := e.emailOutside().names, time.Time{}
	answered := slices.ContainsFunc(emailWitnesses[:], func(w emailProvider) bool {
		asked = time.Now()
		asking, done := context.WithTimeout(ctx, emailNameTime)
		defer done()
		// What it begins with tells whoever reads a DNS server's log which test asks.
		_, err := names.LookupMX(asking, "dns-answers-"+strings.ToLower(rand.Text())+"."+w.domain+".")
		return err == nil || mailproof.IsNone(err)
	})
	if !answered && ctx.Err() != nil { // Nobody waited for them to answer.
		return *emailUnanswered(emailNamesTest)
	}
	since := e.email.server.heard(asked, answered)
	if since.IsZero() {
		return coord.MailTest{Answer: coord.MailYes, Said: "This machine's DNS servers answer."}
	}
	leaves := ", and nothing that your agents write leaves"
	if e.emailSettings().Relay.On() {
		leaves = ""
	}
	said := "No DNS server has answered this server since " + since.UTC().Format("15:04 on 2 January") + " UTC: each is silent, refuses " +
		"or fails. Without one it can't tell whom an email is from, so it takes none for now" + leaves + ". See whether those in " +
		"/etc/resolv.conf, or in /run/systemd/resolve/resolv.conf where that names systemd-resolved alone, answer this machine at " +
		"port 53 when it asks for a new name, such as try-1.gmail.com. That there is none is an answer. Other programs here may ask " +
		"elsewhere, or for names that a DNS server has in its cache."
	// LESS HALF A MINUTE, since it is asked once a minute but never exactly.
	if asked.Sub(since) < emailSilentCounts-emailEvery/2 {
		return coord.MailTest{Answer: coord.MailCantTell, Said: said}
	}
	return coord.MailTest{Answer: coord.MailNo, Said: said}
}

// heard notes whether a DNS server answered what was asked at asked, and is since when none has, zero while one
// does. SEVERAL ASK AT ONCE, and a question that nobody answers ends long after one that somebody does: a silence
// from before the last answer is over.
func (s *emailServer) heard(asked time.Time, answered bool) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case answered:
		s.answered, s.silent = time.Now(), time.Time{}
	case s.silent.IsZero() && !asked.Before(s.answered):
		s.silent = asked
	}
	return s.silent
}

// emailNamesAsked asks that test once more, right before an email is claimed that is to leave straight for its
// receiver, and keeps what it says now. A SILENCE BEGINS BETWEEN TWO TIMES THAT IT IS ASKED, and each try in it
// would use up one of the few that an email has. Its error is that there was no time for an answer.
func (e *Engine) emailNamesAsked(ctx context.Context) error {
	if e.emailSettings().Relay.On() {
		return nil
	}
	got := e.testEmailNames(ctx)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("there was no time to ask whether a DNS server answers: %w", err)
	}
	e.foundEmailTest(ctx, emailNamesTest, got)
	return nil
}

// testEmailAddress is the test `address`: whether `email.server_name` points to this server.
//
// A SERVER THAT DOESN'T KNOW ITS OWN ADDRESS asks for it, by the hello to other mail servers that
// `out_25` says too: behind a router nothing on the machine tells it.
func (e *Engine) testEmailAddress(ctx context.Context) coord.MailTest {
	c := e.Company()
	own := e.emailAddresses()
	if len(own) == 0 {
		e.greetWitnesses(ctx, c)
		own = e.emailAddresses()
	}
	return e.email.server.leads(c.Config.Email.ServerName, mailready.Here(ctx, emailHere(c, own), e.emailOutside().names))
}

// emailLed is where the mail server's name leads, as a DNS server answered this node last, and which name that is.
type emailLed struct {
	mailready.Led
	name config.DomainName
}

// leads keeps what was heard now of where name leads, and is what the test `address` says then. WHERE NO DNS SERVER
// ANSWERED A NO STANDS until one says otherwise. It is asked every minute, and a question that gets lost must not have
// a server that the name has left send agents' emails again, count as one that takes email, or be asked what only the
// mail server is. After a yes nobody can tell, which ends nothing.
func (s *emailServer) leads(name config.DomainName, now mailready.Led) coord.MailTest {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !now.Unheard:
		s.led = emailLed{now, name}
	case s.led.name == name && s.led.Answer == coord.MailNo:
		return s.led.MailTest
	}
	return now.MailTest
}

// ledTo is where name leads as a DNS server answered this node last, nothing where none has yet.
func (s *emailServer) ledTo(name config.DomainName) []netip.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.led.name != name {
		return nil
	}
	return s.led.At
}

// emailHere is what [mailready.Here] is asked with for a server of c's whose addresses are own.
func emailHere(c *Company, own []netip.Addr) mailready.Want {
	s := c.Config.Email
	return mailready.Want{Domain: string(s.Domain), Server: string(s.ServerName), Outgoing: string(s.OutgoingName), Addresses: own}
}

// emailUnheard is the answer of a test that can't know which servers the company has.
var emailUnheard = coord.MailTest{Answer: coord.MailCantTell,
	Said: "The coordination store doesn't answer, so nobody can say which other servers there are and what they found."}

// emailKeyless is the answer of a test that needs the key of the company's email.
var emailKeyless = coord.MailTest{Answer: coord.MailCantTell,
	Said: "This server hasn't read the key yet that agents' emails are signed with. It asks again by itself, and its log says what fails."}

// emailNowhere is the answer of a test that needs the address of this server.
var emailNowhere = coord.MailTest{Answer: coord.MailCantTell,
	Said: "This server doesn't know its own address yet, so nobody can say whether the entries fit it. The test `address` says why."}

// judgeOwnEmail is what the DNS says of each kind of entry for an email from this server. WHAT
// ANOTHER SERVER LACKS IS NO FAULT OF ITS, and must not hold back what is sent from here. There are
// no answers where nobody can say, and instead is what a test says then.
func (e *Engine) judgeOwnEmail(ctx context.Context) (answers []coord.MailTest, instead coord.MailTest) {
	own := e.emailAddresses()
	if len(own) == 0 {
		return nil, emailNowhere
	}
	entries, answers, err := e.judgeEmail(ctx, e.Company(), own[0], emailJudgedFor)
	switch {
	case err != nil:
		return nil, emailUnheard
	case len(entries) == 0:
		return nil, emailKeyless
	}
	return answers, coord.MailTest{}
}

// testEmailEntries is the test `dns`: whether the entries stand that email comes in by and is
// proven with. A certificate authority's is advice, and the reverse name has a test of its own.
func (e *Engine) testEmailEntries(ctx context.Context) coord.MailTest {
	answers, instead := e.judgeOwnEmail(ctx)
	if len(answers) == 0 {
		return instead
	}
	var wrong, unsaid []coord.MailTest
	for _, kind := range []string{mailready.TestMX, mailready.TestA, mailready.TestSPF, mailready.TestDKIM, mailready.TestDMARC} {
		switch got := emailAnswer(answers, kind); got.Answer {
		case coord.MailYes:
		case coord.MailNo:
			wrong = append(wrong, got)
		default:
			unsaid = append(unsaid, got)
		}
	}
	switch {
	case len(wrong) > 0:
		return coord.MailTest{Answer: coord.MailNo, Said: saidOfEntries(wrong)}
	case len(unsaid) > 0:
		return coord.MailTest{Answer: coord.MailCantTell, Said: saidOfEntries(unsaid)}
	}
	return coord.MailTest{Answer: coord.MailYes, Said: "Every entry stands that your agents' email comes in by and is proven with."}
}

// saidOfEntries is the first of some answers whole, and which others there are: a node's record
// has no room for all of them, and they are printed with the entries.
func saidOfEntries(tests []coord.MailTest) string {
	var others []words.Said
	for _, t := range tests[1:] {
		others = append(others, words.Said(strings.ToUpper(t.Name)))
	}
	const all = " `crewlet email status` prints every entry."
	switch len(others) {
	case 0:
		return tests[0].Said + all
	case 1:
		return tests[0].Said + " The " + words.And(others) + " entry needs a look as well." + all
	}
	return tests[0].Said + " The " + words.And(others) + " entries need a look as well." + all
}

// testEmailReverse is the test `reverse_name`: whether the address that email leaves from has the
// mail server's name, which is set where the server is rented.
func (e *Engine) testEmailReverse(ctx context.Context) coord.MailTest {
	answers, instead := e.judgeOwnEmail(ctx)
	if len(answers) == 0 {
		return instead
	}
	return emailAnswer(answers, mailready.TestReverse)
}
