package engine

import (
	"cmp"
	"context"
	"crypto"
	"errors"
	"maps"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/gitlet/checkrun"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// emailAnswers is the names of the tests that a node's record has an answer of.
func emailAnswers(e *Engine) []string {
	var names []string
	for _, t := range e.mailStatus().Tests {
		names = append(names, t.Name)
	}
	return names
}

// A SERVER THAT NOBODY MADE A MAIL SERVER IS LEFT ALONE. While the name doesn't lead to it only
// what decides that is asked, and what every server has to answer; the rest is asked at the
// moment it does. A door that is open stays open when the name goes: nothing is asked less, and
// sending waits. Once the door is shut, what was found there before counts no more.
//
// A node that can't be a mail server answers what every node is asked, and has no door.
//
// Mutation: ask every test at once, take "can't tell" for a no, shut the door over the address,
// let old answers open it, or ask nothing of a node without the company's records.
func TestOnlyTheServerThatTheNameLeadsToIsAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tests := func() (builds, address, dns, boxes *scriptedTest, all []emailTest) {
			yes := func() *scriptedTest { return &scriptedTest{answer: coord.MailYes} }
			builds, address, dns, boxes = yes(), yes(), yes(), yes()
			all = []emailTest{builds.test("builds", true, true), address.test(emailAddressTest, false, false),
				dns.test("dns", false, false), boxes.test("boxes_25", true, true)}
			all[1].where, all[3].where = emailWhereServer, emailWhereNode
			all[1].sends, all[2].sends = true, true
			return builds, address, dns, boxes, all
		}
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		builds, address, dns, boxes, all := tests()
		e.email.tests = all
		address.says(coord.MailNo)
		e.startEmail(t.Context())
		defer e.stopEmail()
		// after lets d pass and holds the node to its door, to what its record answers, and to how
		// often builds, dns and boxes were asked meanwhile, unless asked is nil: in the moment the
		// door moves, which test comes first is nobody's.
		after := func(d time.Duration, what string, state coord.MailState, asked []int, on ...string) {
			t.Helper()
			time.Sleep(d)
			if got := []int{builds.since(), dns.since(), boxes.since()}; asked != nil && !slices.Equal(got, asked) {
				t.Errorf("%s: builds, dns and boxes were asked %v times, want %v", what, got, asked)
			}
			if got := e.mailStatus().State; got != state || !slices.Equal(emailAnswers(e), on) {
				t.Errorf("%s: the door is %s with answers of %q, want %s and %q", what, got, emailAnswers(e), state, on)
			}
		}
		after(time.Second, "at the start", coord.MailShut, []int{0, 0, 1}, "address", "boxes_25")
		after(5*time.Minute, "while the name leads elsewhere", coord.MailShut, []int{0, 0, 5}, "address", "boxes_25")
		address.says(coord.MailCantTell)
		after(time.Minute, "once nobody can tell where it leads", coord.MailShut, []int{1, 1, 1}, "builds", "address", "dns", "boxes_25")
		address.says(coord.MailYes)
		after(time.Minute, "once it leads here", coord.MailOpen, nil, "builds", "address", "dns", "boxes_25")
		if held := e.emailSendingHeld(); held != nil {
			t.Errorf("with every yes sending is held back by %+v", held)
		}

		address.says(coord.MailNo)
		after(time.Hour, "once the name leads away again", coord.MailOpen, []int{60, 1, 60}, "builds", "address", "dns", "boxes_25")
		if held := e.emailSendingHeld(); held == nil || held.Name != emailAddressTest || held.Said == "" {
			t.Errorf("with a name that leads elsewhere sending is held back by %+v", held)
		}
		boxes.says(coord.MailNo)
		time.Sleep(time.Minute)
		for _, asked := range []*scriptedTest{builds, dns, boxes} {
			asked.since() // as the door shuts, whoever comes first
		}
		after(5*time.Minute, "once the door is shut as well", coord.MailShut, []int{0, 0, 5}, "address", "boxes_25")
		boxes.says(coord.MailYes)
		dns.says(coord.MailCantTell)
		address.says(coord.MailYes)
		after(2*time.Minute, "back, with one that can't tell any more", coord.MailShut, []int{2, 2, 2}, "builds", "address", "dns", "boxes_25")

		other := readyEmailNode(t, coordmem.NewFleet(), "node-b", emailCompany(t, emailDoc))
		other.profile = placement.NodeProfile{Roles: placement.RoleSet{placement.RoleSeats: {}, placement.RoleWorkers: {}}}
		builds, address, dns, boxes, all = tests()
		other.email.tests = all
		other.startEmail(t.Context())
		defer other.stopEmail()
		time.Sleep(5*time.Minute + time.Second)
		if got := []int{builds.since(), address.since(), dns.since(), boxes.since()}; !slices.Equal(got, []int{0, 0, 0, 6}) {
			t.Errorf("a node without the company's records was asked %v times, want only for what every node is asked", got)
		}
		if got := other.mailStatus(); got.State != coord.MailOff || !slices.Equal(emailAnswers(other), []string{"boxes_25"}) {
			t.Errorf("a node without the company's records says %+v, want no door and its one answer", got)
		}
	})
}

// mailWorld is who a case has outside the node: a DNS, two mail servers, and containers. It is asked
// on the node's goroutines while the case changes it, so it has a lock.
type mailWorld struct {
	mu sync.Mutex
	// has is what the DNS has, by type and name, and answers how long it takes to say so. silent
	// is that no DNS server answers, cut that one does and has its cache alone, as where the line
	// behind it is down, and drops the type of a question that it says nothing to until whoever
	// asks gives up ([namesGiveUp]).
	has         map[string][]string
	answers     time.Duration
	silent, cut bool
	drops       string
	// cards is what the machine's network cards have, and from the address that others see.
	cards []netip.Addr
	from  netip.Addr
	// out is whether port 25 of others is open to this server, greets what comes of a visit and
	// takes how long it takes, and unable why this machine can't speak there.
	out    bool
	greets smtptalk.Result
	takes  time.Duration
	unable error
	// boxes is how far a container comes with a mail server, and quiet with an address that is
	// nobody's; six is boxes over IPv6, and empty for a container that has none. down is one that
	// answers no container, and broken why none can be made.
	boxes, quiet, six sandbox.Reach
	down              netip.Addr
	broken            error
	// met and boxed are when each address was visited, by the server and by a container, and
	// tried when a container was made to try one.
	met, boxed map[netip.Addr][]time.Time
	tried      []time.Time
	// cluster is where agents' pods are, where they have any. noSix is that this server has no IPv6,
	// noSixMail that no mail server takes a connection of its over it, shut that none does at any port,
	// and heard the name that each heard it say.
	cluster                aCluster
	noSix, noSixMail, shut bool
	heard                  []string
}

// The addresses of two mail servers of the company, of somebody else's, of the witnesses', and of
// those at which these take the email of their own customers.
var (
	mailOne   = netip.MustParseAddr("93.184.215.14")
	mailTwo   = netip.MustParseAddr("93.184.215.15")
	elsewhere = netip.MustParseAddr("93.184.220.7")
	witnessed = []netip.Addr{netip.MustParseAddr("93.184.216.1"), netip.MustParseAddr("93.184.216.2")}
	customers = []netip.Addr{netip.MustParseAddr("93.184.217.1"), netip.MustParseAddr("93.184.217.2")}
)

// aWorld is one in which a server at address is ready: port 25 open for it and shut for its
// containers, and nothing entered in the DNS yet.
func aWorld(address netip.Addr) *mailWorld {
	return &mailWorld{cards: []netip.Addr{address}, from: address, out: true, boxes: sandbox.TurnedAway, quiet: sandbox.TurnedAway,
		greets: smtptalk.Result{Outcome: smtptalk.Greeted, Step: smtptalk.StepHello, Code: 250},
		has: map[string][]string{
			"MX gmail.com": {"10 spare.example.net.", "5 mx.example.net."}, "A mx.example.net": {witnessed[0].String()},
			"MX outlook.com": {"10 mx.example.org."}, "A mx.example.org": {witnessed[1].String()},
			"A smtp.gmail.com": {customers[0].String()}, "A smtp.office365.com": {customers[1].String()},
		},
		met: map[netip.Addr][]time.Time{}, boxed: map[netip.Addr][]time.Time{}, cluster: aCluster{visits: map[netip.Addr]int{}}}
}

// is has the case change the world.
func (o *mailWorld) is(change func(*mailWorld)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	change(o)
}

// enter has somebody make every one of entries.
func (o *mailWorld) enter(entries ...EmailEntry) {
	o.is(func(o *mailWorld) {
		for _, e := range entries {
			if e.Value != "" { // else only somebody else knows it
				o.has[e.Type+" "+e.Name] = append(o.has[e.Type+" "+e.Name], e.Value)
			}
		}
	})
}

// asks has e ask this world.
func (o *mailWorld) asks(e *Engine) *Engine {
	e.email.world = &emailWorld{names: o, greet: o.greet, box: o.box, pod: o.pod, pods: o.pods, connects: o.connects, listen: noPort, client: clientOf, locks: canLock,
		cards: func() []netip.Addr { o.mu.Lock(); defer o.mu.Unlock(); return slices.Clone(o.cards) }}
	return e
}

func (o *mailWorld) greet(ctx context.Context, to netip.AddrPort, name string) (met bool, said smtptalk.Result, err error) {
	var takes time.Duration
	o.is(func(o *mailWorld) {
		if met = (o.out || to.Port() != 25) && !o.shut && ctx.Err() == nil; !met {
			err = errors.New("nothing took the connection")
			return
		}
		o.heard = append(o.heard, name)
		o.met[to.Addr()] = append(o.met[to.Addr()], time.Now())
		if takes, said, err = o.takes, o.greets, o.unable; err != nil {
			said = smtptalk.Result{}
		} else {
			said.Text = "at your service, [" + o.from.String() + "] SIZE 157286400"
		}
	})
	select {
	case <-ctx.Done():
		return met, smtptalk.Result{}, ctx.Err()
	case <-time.After(takes): //fixedwait:simulated a mail server that takes its time over a hello, on the case's bubble clock
		return met, said, err
	}
}

func (o *mailWorld) box(_ context.Context, _ *Company, to netip.AddrPort) (sandbox.Reach, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	boxes, quiet := o.boxes, o.quiet
	if to.Addr().Is6() {
		boxes, quiet = cmp.Or(o.six, sandbox.Unanswered), sandbox.Unanswered
		if boxes == sandbox.TurnedAway {
			quiet = boxes // by the same line
		}
	}
	switch {
	case o.broken != nil:
		return "", o.broken
	case slices.Contains(nobodyThere[:], to.Addr()):
		return quiet, nil
	case to.Addr() == o.down && boxes == sandbox.Reached:
		return sandbox.Unanswered, nil
	case boxes == sandbox.Reached:
		o.boxed[to.Addr()] = append(o.boxed[to.Addr()], time.Now())
	}
	o.tried = append(o.tried, time.Now())
	return boxes, nil
}

// namesGiveUp is when a question to the DNS ends by itself, as with who asks for the engine
// ([mailserver.Asker]).
const namesGiveUp = 5 * time.Second

func (o *mailWorld) ask(ctx context.Context, kind, name string) ([]string, error) {
	ctx, over := context.WithTimeout(ctx, namesGiveUp)
	defer over()
	var comes <-chan time.Time
	o.is(func(o *mailWorld) {
		if o.drops != kind {
			comes = time.After(o.answers) //fixedwait:simulated a DNS server that takes its time to answer, on the case's bubble clock
		}
	})
	select {
	case <-ctx.Done():
	case <-comes:
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	switch found := o.has[kind+" "+strings.ToLower(strings.TrimSuffix(name, "."))]; {
	case o.silent || o.cut && len(found) == 0 || ctx.Err() != nil:
		return nil, errSilentDNS
	case len(found) == 0:
		return nil, &net.DNSError{Err: "there is none", IsNotFound: true}
	default:
		return found, nil
	}
}

func (o *mailWorld) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return o.ask(ctx, "TXT", name)
}

func (o *mailWorld) LookupAddr(ctx context.Context, address string) ([]string, error) {
	return o.ask(ctx, "PTR", address)
}

func (o *mailWorld) LookupNetIP(ctx context.Context, network, name string) (out []netip.Addr, err error) {
	found, err := o.ask(ctx, map[string]string{"ip4": "A", "ip6": "AAAA"}[network], name)
	for _, a := range found {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, err
}

func (o *mailWorld) LookupMX(ctx context.Context, name string) (out []*net.MX, err error) {
	found, err := o.ask(ctx, "MX", name)
	for _, r := range found {
		pref, host, _ := strings.Cut(r, " ")
		n, err := strconv.ParseUint(pref, 10, 16)
		if err != nil {
			panic(err)
		}
		out = append(out, &net.MX{Host: host, Pref: uint16(n)})
	}
	return out, err
}

func (o *mailWorld) HasCAA(ctx context.Context, name string) (bool, error) {
	found, err := o.ask(ctx, "CAA", name)
	if len(found) == 0 && !errors.Is(err, errSilentDNS) {
		err = nil
	}
	return len(found) > 0, err
}

// testKey is a key of the company's email, made once for all cases.
var testKey = sync.OnceValue(func() crypto.Signer {
	text, err := mailout.NewKey()
	if err != nil {
		panic(err)
	}
	key, err := mailout.ParseKey(text)
	if err != nil {
		panic(err)
	}
	return key
})

// entriesOf is the entries that e prints.
func entriesOf(t *testing.T, e *Engine) []EmailEntry {
	t.Helper()
	state, err := e.EmailState(t.Context())
	if err != nil {
		t.Fatalf("EmailState: %v", err)
	}
	return state.Entries
}

// ofTheMachine are the tests that go by what the machine under a mail server has.
var ofTheMachine = []string{emailPortTest, emailLockTest, "memory", "room"}

// aMailServer is a node called id that is ready to be a mail server but for its door: with the
// company's key, in a world of its own in which somebody made every entry that it prints, a
// minute ago, so that no answer from before is about them. It runs no model and has no machine of
// its own, so the tests of these are left out.
//
//fixedwait:bubble
func aMailServer(t *testing.T, fleet *coordmem.Fleet, id string) (*Engine, *mailWorld) {
	t.Helper()
	return aMailServerOf(t, fleet, id, emailDoc)
}

// aMailServerOf is [aMailServer] of the company that doc writes.
//
//fixedwait:bubble
func aMailServerOf(t *testing.T, fleet *coordmem.Fleet, id, doc string) (*Engine, *mailWorld) {
	t.Helper()
	o := aWorld(mailOne)
	e := o.asks(readyEmailNode(t, fleet, id, emailCompany(t, doc)))
	e.email.signing.key = testKey()
	e.email.tests = slices.DeleteFunc(e.emailTests(), func(t emailTest) bool {
		return strings.HasPrefix(t.name, "check_") || slices.Contains(ofTheMachine, t.name)
	})
	o.enter(entriesOf(t, e)...)
	time.Sleep(emailShownFor)
	return e, o
}

// WHERE THE NAME LEADS ELSEWHERE THAT STANDS WHILE NO DNS SERVER ANSWERS, for as long as that takes, and where it led is
// known as well. Only what one says ends it, also where nobody can judge that, and other settings or email that was off do:
// it was said of another name, or nobody asked meanwhile. Before the first answer, and after a yes, nobody can tell.
//
// Mutations, each red: let a silence end a no; let a no stand against an answer, for another name, or once email went off;
// have a yes stand too; forget where the name led.
func TestWhereTheNameLeadsElsewhereStandsWhileNobodyAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		answers := func(when string, silent bool, at netip.Addr, want coord.MailAnswer, led netip.Addr, says string) {
			t.Helper()
			o.is(func(o *mailWorld) { o.silent, o.has["A mx.agents.example.com"] = silent, []string{at.String()} })
			got, to := e.testEmailAddress(t.Context()), e.email.server.ledTo(e.emailSettings().ServerName)
			if got.Answer != want || !strings.Contains(got.Said, says) || led.IsValid() != (len(to) > 0) || led.IsValid() && !slices.Equal(to, []netip.Addr{led}) {
				t.Errorf("%s the test says %+v, and the name led to %v; want %s with %q, and %v", when, got, to, want, says, led)
			}
		}
		none, inside := netip.Addr{}, netip.MustParseAddr("10.0.0.5")
		nobody, goes := "No DNS server answered", "goes there and not here"
		const no, yes, cantTell = coord.MailNo, coord.MailYes, coord.MailCantTell
		answers("before anybody has answered", true, mailOne, cantTell, none, nobody)
		answers("once it leads here", false, mailOne, yes, mailOne, "points to this server")
		answers("and nobody answers", true, mailTwo, cantTell, mailOne, nobody)
		answers("once it leads elsewhere", false, mailTwo, no, mailTwo, goes)
		for range 2 {
			answers("and nobody answers", true, mailOne, no, mailTwo, goes)
			time.Sleep(24 * time.Hour)
		}
		answers("once it leads into a network", false, inside, cantTell, inside, "inside a network")
		answers("and nobody answers", true, mailOne, cantTell, inside, nobody)

		answers("once it leads elsewhere again", false, mailTwo, no, mailTwo, goes)
		hasEmail(e, func(m *config.Email) { m.ServerName = "mail.agents.example.com" })
		answers("of another name", true, mailOne, cantTell, none, nobody)
		hasEmail(e, func(m *config.Email) { m.ServerName = "mx.agents.example.com" })
		answers("of the first one again", true, mailOne, no, mailTwo, goes)
		e.forgetEmailTests(t.Context())
		answers("once email was off", true, mailOne, cantTell, none, nobody)
	})
}

// otherBoxes is the settings of [emailDoc] with containers on another network.
var otherBoxes = strings.Replace(emailDoc, "{image: ghcr.io/example/box:1}", "{image: ghcr.io/example/box:1, network: agents}", 1)

// emailSays is what e's own test called name answered last.
func emailSays(e *Engine, name string) coord.MailTest { return emailAnswer(e.mailStatus().Tests, name) }

// A SERVER THAT IS READY OPENS ITS DOOR, AND "CAN'T TELL" NEITHER OPENS NOR SHUTS IT, of each test
// that looks outside: with the DNS away, the other mail servers down and no container to be had, an
// open door stays open, and nothing but the silence of the DNS itself holds back sending. A minute after
// that is over each test that asked it knows again, and sending goes on. Once the door is shut the same
// answers open none.
//
// Mutations, each red: read a silence as a no, or as a yes, in any of the tests; ask one that couldn't tell
// again after an hour; hold back sending for one that can't.
func TestCantTellNeitherOpensNorShuts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e, o := aMailServer(t, fleet, "node-a")
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(time.Second)
		synctest.Wait()
		if got := e.mailStatus(); got.State != coord.MailOpen || got.Address != mailOne.String() {
			t.Fatalf("a server that is ready says %+v", got)
		}
		o.is(func(o *mailWorld) { o.silent, o.broken = true, errors.New("the runtime is down") })
		time.Sleep(3 * time.Hour)
		synctest.Wait()
		for _, name := range []string{emailAddressTest, "dns", "reverse_name", "out_25", emailBoxesTest} {
			if got := emailSays(e, name); got.Answer != coord.MailCantTell || got.Said == "" {
				t.Errorf("with nobody outside, %s is %+v", name, got)
			}
		}
		if held, beside := e.emailSendingHeld(), e.emailSendingHeld(emailNamesTest); !e.emailDoorOpen() ||
			held == nil || held.Name != emailNamesTest || beside != nil {
			t.Errorf("with nobody outside the door is %s, and sending is held back by %+v, and beside that by %+v",
				e.mailStatus().State, held, beside)
		}
		o.is(func(o *mailWorld) { o.silent = false })
		time.Sleep(time.Minute)
		synctest.Wait()
		for _, name := range []string{emailNamesTest, emailAddressTest, "dns", "reverse_name"} {
			if got := emailSays(e, name); got.Answer != coord.MailYes {
				t.Errorf("a minute after the DNS is back %s is %+v", name, got)
			}
		}
		if held := e.emailSendingHeld(); held != nil {
			t.Errorf("a minute after the DNS is back sending is held back by %+v", held)
		}
		o.is(func(o *mailWorld) { o.silent = true })
		stop := stopEmailOf(t, fleet)
		liftEmailStop(t, fleet, stop)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if e.emailDoorOpen() {
			t.Errorf("a door opened while nobody can tell: %+v", e.mailStatus())
		}
		o.is(func(o *mailWorld) { o.silent, o.broken = false, nil })
		time.Sleep(time.Minute)
		synctest.Wait()
		if !e.emailDoorOpen() {
			t.Errorf("with everybody back the door stays shut: %+v", e.mailStatus())
		}
	})
}

// A SERVER WHOSE ADDRESS OUTWARDS HAS CHANGED GOES ON TAKING EMAIL, as a pod that comes up on another
// machine of the cluster: nobody who writes to an agent goes by that address. Its door opens after a
// start too, though nothing fits the new address, and what agents send waits, with what to enter.
// Once that stands it leaves within a minute.
//
// Mutations, each red: have the door wait for a test of the way out; send while one says no, or
// before all have answered; ask for the reverse name of the name that email comes in at.
func TestAMovedServerGoesOnReceiving(t *testing.T) {
	t.Parallel()
	const out = "out.agents.example.com"
	doc := strings.Replace(emailDoc, "  server_name: mx.agents.example.com\n", "  server_name: mx.agents.example.com\n  outgoing_name: "+out+"\n", 1)
	synctest.Test(t, func(t *testing.T) {
		stands := func(e *Engine, what string, held string, says ...string) {
			t.Helper()
			synctest.Wait()
			got := e.emailSendingHeld()
			if !e.emailDoorOpen() || (got != nil) != (held != "") || got != nil && got.Name != held {
				t.Fatalf("%s: the door is %+v, and sending is held back by %+v, want %q", what, e.mailStatus(), got, held)
			}
			for _, want := range says {
				if !strings.Contains(got.Said, want) {
					t.Errorf("%s: it doesn't say %q: %s", what, want, got.Said)
				}
			}
			var tells statelog.Reading
			if e.emailReading(t.Context(), &tells); (tells.EmailHeldBack != "") != (got != nil && got.Answer == coord.MailNo) {
				t.Errorf("%s: an operator hears %q", what, tells.EmailHeldBack)
			}
		}
		e, o := aMailServerOf(t, coordmem.NewFleet(), "node-a", doc)
		o.enter(EmailEntry{Entry: mailready.Entry{Type: "A", Name: "mx.agents.example.com", Value: elsewhere.String()}}) // the load balancer's
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(time.Second)
		stands(e, "as everything was entered", "")
		if got := entriesOf(t, e); !slices.ContainsFunc(got, func(e EmailEntry) bool {
			return e.Test == mailready.TestReverse && e.Value == out+"." && e.Answer == coord.MailYes
		}) {
			t.Errorf("the reverse name is asked for as %+v", got)
		}

		// The pod is gone, and the next one is on a machine with another address.
		e.stopEmail()
		o.is(func(o *mailWorld) { o.cards, o.from, o.answers = nil, mailTwo, 100*time.Millisecond })
		next := o.asks(readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, doc)))
		next.email.signing.key = testKey()
		next.email.tests = slices.DeleteFunc(next.emailTests(), func(t emailTest) bool {
			return strings.HasPrefix(t.name, "check_") || slices.Contains(ofTheMachine, t.name)
		})
		next.startEmail(t.Context())
		defer next.stopEmail()
		time.Sleep(2*emailEvery + time.Second)
		stands(next, "on another machine", "dns", mailTwo.String(), "`A "+out+" "+mailTwo.String()+"`")
		fit := entriesOf(t, next)
		o.is(func(o *mailWorld) {
			for _, e := range fit {
				if e.Value != "" {
					o.has[e.Type+" "+e.Name] = []string{e.Value} // in the place of the old one
				}
			}
		})
		time.Sleep(emailEvery + time.Second)
		stands(next, "once the entries fit", "")
	})
}

// UNTIL THE WAY OUT HAS BEEN FOUND IN ORDER ONCE NOTHING LEAVES, and from then on nobody waits for a test
// that can't tell. The door asks none of these, and an operator hears at once only of a no. IT IS PROVEN ANEW
// once email was off, or the name led to another server, and for each other way out, for which an answer
// from before says nothing. The same names written in capitals are no other way out.
//
// Mutations, each red: let what hasn't answered hold nothing back; hold back for "can't tell" for good; keep
// the proof when email goes off, when the name leads elsewhere, or over another domain, name or relay; have
// config.DomainName keep the capitals.
func TestNothingLeavesBeforeTheWayOutIsProven(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e := readyEmailNode(t, fleet, "node-a", emailCompany(t, emailDoc))
		builds, dns, address := &scriptedTest{answer: coord.MailYes}, &scriptedTest{answer: coord.MailCantTell}, &scriptedTest{answer: coord.MailYes}
		e.email.tests = []emailTest{builds.test("builds", true, true), dns.test("dns", false, false), address.test(emailAddressTest, true, false)}
		e.email.tests[1].sends, e.email.tests[1].out, e.email.tests[2].where = true, true, emailWhereServer
		if held := e.emailSendingHeld(); held == nil || held.Name != "dns" || !strings.Contains(held.Said, "hasn't answered yet") {
			t.Errorf("before any test has answered sending is held back by %+v", held)
		}
		e.startEmail(t.Context())
		defer e.stopEmail()
		for _, is := range []struct {
			answer coord.MailAnswer
			holds  bool
			tells  bool
		}{{coord.MailCantTell, true, false}, {coord.MailYes, false, false}, {coord.MailNo, true, true}, {coord.MailYes, false, false}} {
			dns.says(is.answer)
			time.Sleep(time.Hour + time.Minute)
			synctest.Wait()
			var tells statelog.Reading
			e.emailReading(t.Context(), &tells)
			if held := e.emailSendingHeld(); !e.emailDoorOpen() || (held != nil) != is.holds || (tells.EmailHeldBack != "") != is.tells {
				t.Errorf("with %q the door is %s, sending is held back by %+v, and an operator hears %q", is.answer, e.mailStatus().State, held, tells.EmailHeldBack)
			}
		}
		dns.says(coord.MailCantTell)
		time.Sleep(time.Hour + time.Minute)
		synctest.Wait()
		// anew holds e to waiting for its proof once more after change, and then has it proven.
		anew := func(what string, waits bool, change func()) {
			t.Helper()
			dns.says(coord.MailCantTell)
			time.Sleep(time.Hour + time.Minute)
			if held := e.emailSendingHeld(); held != nil {
				t.Errorf("once it was proven a test that can't tell holds back sending: %+v", held)
			}
			change()
			for range 2 {
				if held := e.emailSendingHeld(); (held != nil) != waits {
					t.Errorf("%s sending is held back by %+v", what, held)
				}
				time.Sleep(5 * time.Minute)
				synctest.Wait()
			}
			dns.says(coord.MailYes)
			time.Sleep(emailEvery + time.Second)
			synctest.Wait()
			if held := e.emailSendingHeld(); held != nil || !e.emailDoorOpen() {
				t.Errorf("%s, and proven anew, the door is %s, and sending is held back by %+v", what, e.mailStatus().State, held)
			}
		}
		anew("with email on again", true, func() {
			stop := stopEmailOf(t, fleet)
			time.Sleep(emailEvery)
			liftEmailStop(t, fleet, stop)
		})
		anew("with the name back", true, func() {
			builds.says(coord.MailNo) // which shuts the door, and so nobody asks here for a name that leads elsewhere
			address.says(coord.MailNo)
			time.Sleep(2*emailEvery + time.Second)
			builds.says(coord.MailYes)
			address.says(coord.MailYes)
			time.Sleep(2*emailEvery + time.Second)
		})
		for what, change := range map[string]func(*config.Email){
			"for another domain":        func(m *config.Email) { m.Domain = "agents.example.org" },
			"for another name":          func(m *config.Email) { m.ServerName = "mx2.agents.example.com" },
			"for another outgoing name": func(m *config.Email) { m.OutgoingName = "out.agents.example.com" },
			"through a relay":           func(m *config.Email) { m.Relay = theRelay },
		} {
			anew(what, true, func() { hasEmail(e, change) })
		}
		anew("with another contact", false, func() { hasEmail(e, func(m *config.Email) { m.Contact = "https://example.com/other" }) })
		anew("with every name in capitals", false, func() {
			hasEmail(e, func(m *config.Email) {
				for _, name := range []*config.DomainName{&m.Domain, &m.ServerName, &m.OutgoingName, &m.Relay.Host} {
					if err := name.UnmarshalText([]byte(strings.ToUpper(string(*name)))); err != nil {
						t.Error(err)
					}
				}
			})
		})
	})
}

// EVERYBODY WHO LOOKS UP WHERE A CONNECTION COMES FROM HEARS THE OUTGOING NAME: a mail server that is greeted,
// the relay, and the receiver of an email. And the entries to make are its own at once, though those of the
// other name were worked out a moment ago.
//
// Mutations, each red: say `server_name` to any of the three; keep the entries for the other name.
func TestEverybodyHearsTheOutgoingName(t *testing.T) {
	t.Parallel()
	const out = "out.agents.example.com"
	named := func(m *config.Email) { m.OutgoingName = out }
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		reverse := func() bool {
			return slices.ContainsFunc(entriesOf(t, e), func(e EmailEntry) bool { return e.Type == "PTR" && e.Value == out+"." })
		}
		if reverse() {
			t.Fatal("premise: the entries name it already")
		}
		hasEmail(e, named)
		if !reverse() {
			t.Error("no reverse entry is asked for under the outgoing name")
		}
		e.testEmailOut(t.Context())
		if want := []string{out, out}; !slices.Equal(o.heard, want) {
			t.Errorf("the mail servers that are greeted hear %q, want %q", o.heard, want)
		}
		r := throughARelay(e)
		if e.testEmailOut(t.Context()); len(r.checks) != 1 || r.checks[0].name != out {
			t.Errorf("the relay hears %+v, want %s", r.checks, out)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t)
		w.starts("node-a", func(e *Engine) { hasEmail(e, named) })
		w.toDana("client.example")
		w.sleeps(time.Second)
		if got := w.outside.envelopes; len(got) != 1 || got[0].Name != out {
			t.Errorf("the receiver hears %+v, want %s", got, out)
		}
	})
}

// visitedHourly holds times to what is asked of somebody else's server: never twice within an hour.
//
//fixedwait:bubble
func visitedHourly(t *testing.T, what string, times map[netip.Addr][]time.Time) {
	t.Helper()
	for address, at := range times {
		for i := 1; i < len(at); i++ {
			if since := at[i].Sub(at[i-1]); since < time.Hour {
				t.Errorf("%s asked %s again after %v", what, address, since)
			}
		}
	}
}

// AN AGENT'S CONTAINER THAT GETS OUT AT PORT 25 SHUTS THE DOOR, and the server says how to shut
// that way, with the line for either firewall. As long as it gets out no mail server is tried
// more than once an hour from a container; but a line that refuses is noticed within a minute,
// since it refuses every address, and one that drops within the hour. A network that refuses the
// address that is nobody's, line or no line, costs nobody a visit more, and beside it a mail
// server that is down is no line either.
//
// Mutation: take a container that gets out for one that doesn't, keep the door open, try the
// witnesses every minute, wait out the hour behind a line that refuses, or take a mail server
// that is down for one.
func TestABoxThatReachesPort25IsFound(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		nobody, line sandbox.Reach // what becomes of what is sent to nobody without the line, and of all else with it
		down         bool          // whether the second mail server answers no container
		within       time.Duration
	}{
		"a line that refuses":                               {sandbox.Unanswered, sandbox.TurnedAway, false, time.Minute},
		"a line that drops":                                 {sandbox.Unanswered, sandbox.Unanswered, false, time.Hour + time.Minute},
		"a line that refuses, as the network did":           {sandbox.TurnedAway, sandbox.TurnedAway, false, time.Hour + time.Minute},
		"a line that refuses, beside a server that is down": {sandbox.TurnedAway, sandbox.TurnedAway, true, time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
				open := func(o *mailWorld) {
					o.boxes, o.quiet = sandbox.Reached, c.nobody
					if c.down {
						o.down = witnessed[1]
					}
				}
				o.is(open)
				e.startEmail(t.Context())
				defer e.stopEmail()
				for range 3*60 + 10 {
					time.Sleep(time.Minute)
					synctest.Wait()
					if got := emailSays(e, emailBoxesTest); e.mailStatus().State != coord.MailShut || got.Answer != coord.MailNo {
						t.Fatalf("with containers that get out the door is %s, and the test says %+v", e.mailStatus().State, got)
					}
				}
				got := emailSays(e, emailBoxesTest)
				for _, line := range []string{"iptables -I DOCKER-USER -p tcp --dport 25 -j REJECT",
					"add chain inet crewlet forward { type filter hook forward priority -1; }", "tcp dport 25 reject", "as root"} {
					if !strings.Contains(got.Said, line) || len(got.Said) > coord.MaxMailSaidBytes {
						t.Errorf("it doesn't say %q in %d bytes: %s", line, coord.MaxMailSaidBytes, got.Said)
					}
				}
				o.is(func(o *mailWorld) {
					visitedHourly(t, "a container", o.boxed)
					if len(o.boxed) == 0 {
						t.Error("no container got out")
					}
					o.boxes, o.quiet = c.line, c.line
				})
				time.Sleep(c.within + time.Second)
				synctest.Wait()
				if !e.emailDoorOpen() {
					t.Errorf("%v after the line was set the server says %+v", c.within, e.mailStatus())
				}
				o.is(open)
				time.Sleep(time.Hour + time.Minute)
				synctest.Wait()
				if e.emailDoorOpen() || emailSays(e, emailBoxesTest).Answer != coord.MailNo {
					t.Errorf("an hour after the line went the server says %+v", e.mailStatus())
				}
			})
		})
	}
}

// WHAT A CONTAINER GOT THROUGH TO IS NOT FORGOTTEN WITH THE SETTINGS, or one of the two mail servers
// that is silent then would make a yes. That a line was added is noticed as quickly as without the
// change. And once none gets out, one that is made in another way is tried within the minute.
//
// Mutation: forget who was reached with the settings, take one that isn't asked again for one that
// a container can't reach, or keep a yes over the change.
func TestAChangeOfTheContainersIsNoWayRoundTheTest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		open := func(o *mailWorld) { o.boxes, o.quiet = sandbox.Reached, sandbox.Unanswered }
		o.is(open)
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(5 * time.Minute)
		o.is(func(o *mailWorld) { o.down = witnessed[1] })
		e.epoch.current.Store(emailCompany(t, otherBoxes))
		for range 5 {
			time.Sleep(time.Minute)
			synctest.Wait()
			if got := emailSays(e, emailBoxesTest); got.Answer != coord.MailNo {
				t.Fatalf("beside a mail server that is down, containers that get out are %+v", got)
			}
		}
		o.is(func(o *mailWorld) { o.boxes, o.quiet = sandbox.TurnedAway, sandbox.TurnedAway })
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		if !e.emailDoorOpen() {
			t.Errorf("a minute after the line was set the server says %+v", e.mailStatus())
		}
		o.is(open)
		e.epoch.current.Store(emailCompany(t, emailDoc))
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		if e.emailDoorOpen() || emailSays(e, emailBoxesTest).Answer != coord.MailNo {
			t.Errorf("a minute after the containers were made otherwise the server says %+v", e.mailStatus())
		}
		time.Sleep(3 * time.Hour)
		o.is(func(o *mailWorld) { visitedHourly(t, "a container", o.boxed) })
	})
}

// THE LINE OF ONE PROTOCOL HOLDS NOTHING OF THE OTHER, so a container that has IPv6 is tried over both,
// and the server says the line for each.
//
// Mutation: try IPv4 alone, or stop at the first protocol that is held.
func TestAContainerIsTriedOverBothProtocols(t *testing.T) {
	t.Parallel()
	for name, both := range map[string]bool{"both lines at once": true, "one after the other": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
				o.is(func(o *mailWorld) {
					o.has["AAAA mx.example.net"] = []string{"2606:2800:21f::25"}
					o.boxes, o.quiet, o.six = sandbox.Reached, sandbox.Unanswered, sandbox.Reached
				})
				e.startEmail(t.Context())
				defer e.stopEmail()
				time.Sleep(time.Second) // A whole minute would have the next try fall between the two lines.
				within := time.Minute
				o.is(func(o *mailWorld) { o.boxes, o.quiet = sandbox.TurnedAway, sandbox.TurnedAway })
				if !both {
					time.Sleep(5 * time.Minute)
					synctest.Wait()
					if got := emailSays(e, emailBoxesTest); e.emailDoorOpen() || got.Answer != coord.MailNo || !strings.Contains(got.Said, "`ip6tables`") {
						t.Fatalf("with containers that get out over IPv6 it is %+v", got)
					}
					within += time.Hour // The one mail server with IPv6 was reached, and isn't again before.
				}
				o.is(func(o *mailWorld) { o.six = sandbox.TurnedAway })
				time.Sleep(within + time.Second)
				synctest.Wait()
				if !e.emailDoorOpen() {
					t.Errorf("with both lines the server says %+v", e.mailStatus())
				}
				o.is(func(o *mailWorld) { visitedHourly(t, "a container", o.boxed) })
			})
		})
	}
}

// NOTHING IS SAID OF CONTAINERS THAT COULDN'T BE TRIED, and an image that is missing is fetched for the
// next try. Nor is what was found while this server itself got nowhere believed once it is the
// mail server.
//
// Mutation: take a missing image for a yes, or a visit that this machine couldn't make for a hello, or
// keep what was found when the name leads here.
func TestWhatWasNotTriedIsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		o.is(func(o *mailWorld) { o.broken = sandbox.ErrImageAbsent })
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailCantTell || !strings.Contains(got.Said, "being fetched") {
			t.Errorf("without its image it is %+v", got)
		}
		o.is(func(o *mailWorld) {
			o.broken, o.out, o.has["A mx.agents.example.com"] = nil, false, []string{mailTwo.String()}
		})
		time.Sleep(2 * time.Hour)
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailYes {
			t.Errorf("on a server that is no mail server and gets nowhere itself it is %+v", got)
		}
		o.is(func(o *mailWorld) { o.has["A mx.agents.example.com"] = []string{mailOne.String()} })
		if got := e.testEmailBoxes(t.Context()); got.Answer != coord.MailCantTell {
			t.Errorf("once that server is the mail server it is %+v", got)
		}
		o.is(func(o *mailWorld) { o.out, o.unable = true, errors.New("no process can be started") })
		if got := e.testEmailOut(t.Context()); got.Answer != coord.MailCantTell {
			t.Errorf("on a machine that can't speak with other mail servers it is %+v", got)
		}
	})
}

// A CONTAINER COUNTS WHERE WHAT IT SENDS PASSES FOR THE COMPANY'S: on a server that the SPF entry
// lists with any of its addresses, on one whose address no mail server outside has said, on each
// where the DMARC entry takes another domain's word, and on the mail server also before the
// entry is there. Behind a relay that one is a server like the others, since no email leaves
// from it. Anywhere else, and where no container runs, there is nothing to say no to.
//
// Mutation: leave out any of the conditions, or read a DNS that says nothing as "not listed".
func TestAContainerCountsWhereItCouldSendForTheCompany(t *testing.T) {
	t.Parallel()
	double := strings.Replace(emailDoc, "    default_run_in: container\n    local: {image: ghcr.io/example/box:1}\n", "    fake: true\n", 1)
	none := placement.NodeProfile{Roles: placement.RoleSet{placement.RoleData: {}, placement.RoleMail: {}}}
	checks := placement.NodeProfile{Roles: placement.RoleSet{placement.RoleData: {}, placement.RoleGitlet: {}}}
	const spf = "TXT agents.example.com"
	for name, c := range map[string]struct {
		doc     string
		profile placement.NodeProfile
		change  func(*mailWorld)
		want    coord.MailAnswer
	}{
		"on the mail server":             {emailDoc, placement.NodeProfile{}, nil, coord.MailNo},
		"where the code's checks run":    {emailDoc, checks, nil, coord.MailNo},
		"on it before there is an entry": {emailDoc, placement.NodeProfile{}, func(o *mailWorld) { delete(o.has, spf) }, coord.MailNo},
		"on another one that is listed":  {emailDoc, placement.NodeProfile{}, func(o *mailWorld) { o.has["A mx.agents.example.com"] = []string{mailTwo.String()} }, coord.MailNo},
		"on another one that isn't": {emailDoc, placement.NodeProfile{}, func(o *mailWorld) {
			o.has["A mx.agents.example.com"], o.has[spf] = []string{mailTwo.String()}, []string{"v=spf1 ip4:" + mailTwo.String() + " -all"}
		}, coord.MailYes},
		"on one whose second address is": {emailDoc, placement.NodeProfile{}, func(o *mailWorld) {
			o.has["A mx.agents.example.com"] = []string{mailTwo.String()}
			o.cards, o.from = []netip.Addr{elsewhere, mailOne}, elsewhere
		}, coord.MailNo},
		"on one that another domain may list": {emailDoc, placement.NodeProfile{}, func(o *mailWorld) {
			o.has["A mx.agents.example.com"], o.has[spf] = []string{mailTwo.String()}, []string{"v=spf1 ip4:" + mailTwo.String() + " -all"}
			o.has["TXT _dmarc.agents.example.com"] = []string{"v=DMARC1; p=reject"}
		}, coord.MailNo},
		"on one whose address nobody said": {emailDoc, placement.NodeProfile{}, func(o *mailWorld) {
			o.has["A mx.agents.example.com"], o.has[spf] = []string{mailTwo.String()}, []string{"v=spf1 ip4:" + mailTwo.String() + " -all"}
			o.from = netip.Addr{}
		}, coord.MailNo},
		"behind a relay that is listed alone": {relayedDoc, placement.NodeProfile{}, func(o *mailWorld) { o.has[spf] = []string{relaysSPF} }, coord.MailYes},
		"behind a relay, and listed":          {relayedDoc, placement.NodeProfile{}, nil, coord.MailNo},
		"behind a relay, and a shut port": {relayedDoc, placement.NodeProfile{}, func(o *mailWorld) {
			o.out, o.boxes, o.quiet = false, sandbox.Unanswered, sandbox.Unanswered
		}, coord.MailYes},
		"where no DNS server answers": {emailDoc, placement.NodeProfile{}, func(o *mailWorld) { o.silent = true }, coord.MailCantTell},
		"where none runs":             {emailDoc, none, nil, coord.MailYes},
		"on the double":               {double, placement.NodeProfile{}, nil, coord.MailYes},
		"in a pod":                    {podDoc, placement.NodeProfile{}, nil, coord.MailNo},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
				e.epoch.current.Store(emailCompany(t, c.doc))
				if e.profile = c.profile; name == "where the code's checks run" {
					e.native.Store(&native{checkRunner: &checkrun.Runner{}})
				}
				o.is(func(o *mailWorld) {
					o.boxes = sandbox.Reached
					if c.change != nil {
						c.change(o)
					}
				})
				if got := e.testEmailBoxes(t.Context()); got.Answer != c.want || got.Said == "" {
					t.Errorf("it is %+v, want %s", got, c.want)
				}
			})
		})
	}
}

// ONE SERVER WHOSE CONTAINERS GET OUT SHUTS THE DOOR OF ANOTHER, since behind one router both have
// one address. One that has said nothing yet, or can't tell, is no answer.
//
// Mutation: read nobody's record, or take a silent node for a good one.
func TestTheContainersOfEveryServerCount(t *testing.T) {
	t.Parallel()
	says := func(answer coord.MailAnswer) *coord.NodeStatusRecord {
		m := &coord.MailStatus{Carries: 1, State: coord.MailOff}
		if answer != "" {
			m.Tests = []coord.MailTest{{Name: emailBoxesTest, Answer: answer, Said: "as told"}}
		}
		return &coord.NodeStatusRecord{Mail: m}
	}
	for name, c := range map[string]struct {
		fleet map[string]*coord.NodeStatusRecord
		want  coord.MailAnswer
		says  string
	}{
		"alone":                      {nil, coord.MailYes, ""},
		"beside good ones":           {map[string]*coord.NodeStatusRecord{"node-b": says(coord.MailYes)}, coord.MailYes, ""},
		"beside one that gets out":   {map[string]*coord.NodeStatusRecord{"node-b": says(coord.MailNo), "node-c": says("")}, coord.MailNo, "node-b"},
		"beside one that can't tell": {map[string]*coord.NodeStatusRecord{"node-b": says(coord.MailCantTell)}, coord.MailCantTell, "node-b"},
		"beside one not asked yet":   {map[string]*coord.NodeStatusRecord{"node-b": says("")}, coord.MailCantTell, "node-b"},
		"beside one that is silent":  {map[string]*coord.NodeStatusRecord{"node-b": nil, "node-c": {}}, coord.MailCantTell, "node-c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, _ := aMailServer(t, coordmem.NewFleet(), "node-a")
				fleetOf(t, e, c.fleet)
				got := e.testEmailOthers(t.Context())
				if got.Answer != c.want || !strings.Contains(got.Said, c.says) {
					t.Errorf("it is %+v, want %s that names %q", got, c.want, c.says)
				}
			})
		})
	}
}

// TWO MAIL SERVERS NEVER WAIT FOR EACH OTHER: each says what its own containers do, and hears that of
// the other. So both open, a container of one that gets out shuts both, and both open again once
// somebody has set the line there.
//
// Mutation: say of the others' containers and one's own in one answer.
func TestTwoMailServersHearOfEachOthersContainers(t *testing.T) {
	t.Parallel()
	for name, address := range map[string]netip.Addr{"behind one router": mailOne, "with an address each": mailTwo} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet, store := coordmem.NewFleet(), coordmem.New()
				one, first := aMailServer(t, fleet, "node-a")
				two, second := aMailServer(t, fleet, "node-b")
				one.backends.Coord, two.backends.Coord = store, store
				second.is(func(o *mailWorld) { o.cards, o.from = []netip.Addr{address}, address })
				for _, o := range []*mailWorld{first, second} {
					o.is(func(o *mailWorld) {
						o.has["A mx.agents.example.com"] = []string{mailOne.String(), mailTwo.String()}
						o.has["TXT agents.example.com"] = []string{"v=spf1 ip4:" + mailOne.String() + " ip4:" + mailTwo.String() + " -all"}
						o.has["PTR "+mailTwo.String()] = []string{"mx.agents.example.com."}
					})
				}
				for _, e := range []*Engine{one, two} {
					e.startEmail(t.Context())
					defer e.stopEmail()
				}
				// pass lets d go by, in which each node says every twenty seconds what it found.
				pass := func(d time.Duration, what string, state coord.MailState) {
					t.Helper()
					for range int(d / (20 * time.Second)) {
						fleetOf(t, one, map[string]*coord.NodeStatusRecord{"node-a": {Mail: one.mailStatus()}, "node-b": {Mail: two.mailStatus()}})
						time.Sleep(20 * time.Second)
						synctest.Wait()
					}
					for _, e := range []*Engine{one, two} {
						if got := e.mailStatus(); got.State != state {
							t.Errorf("%s %s says %+v, want its door %s", what, e.selfNode(), got, state)
						}
					}
				}
				pass(5*time.Minute, "five minutes after the start", coord.MailOpen)
				first.is(func(o *mailWorld) { o.boxes, o.quiet = sandbox.Reached, sandbox.Unanswered })
				pass(time.Hour+5*time.Minute, "once a container on node-a gets out", coord.MailShut)
				first.is(func(o *mailWorld) { o.boxes, o.quiet = sandbox.TurnedAway, sandbox.TurnedAway })
				pass(5*time.Minute, "once there is a line on node-a", coord.MailOpen)
			})
		})
	}
}

// EVERY FAILED TEST SAYS WHAT TO DO, with the entry or the command in it and within the room of a
// node's record, and it holds back sending alone, until a minute after somebody has mended it. One
// thing that is wrong makes no other test fail, but for a name that leads elsewhere, which is one
// of the entries too.
//
// Mutation: leave the entry out of an answer, count the certificate authority's entry, let a no of
// these shut the door, or ask it again after an hour.
func TestEveryFailedTestSaysWhatToDo(t *testing.T) {
	t.Parallel()
	const mx, server = "MX agents.example.com", "mx.agents.example.com"
	for name, c := range map[string]struct {
		change func(*mailWorld)
		tests  []string      // the ones that fail
		says   []string      // of the first of them
		within time.Duration // when it is noticed that all is well again, zero for a minute
	}{
		"a name that leads elsewhere": {func(o *mailWorld) { o.has["A "+server] = []string{elsewhere.String()} }, []string{emailAddressTest, "dns"},
			[]string{elsewhere.String(), "`A " + server + " " + mailOne.String() + "`"}, 0},
		"no MX entry": {func(o *mailWorld) { delete(o.has, mx) }, []string{"dns"}, []string{"has no MX entry", "`MX agents.example.com 10 " + server + ".`", "crewlet email status"}, 0},
		"several that are wrong": {func(o *mailWorld) {
			delete(o.has, mx)
			delete(o.has, "TXT agents.example.com")
			delete(o.has, "TXT _dmarc.agents.example.com")
		}, []string{"dns"}, []string{"has no MX entry", "The SPF and DMARC entries need a look", "crewlet email status"}, 0},
		"a reverse name of the host's": {func(o *mailWorld) { o.has["PTR "+mailOne.String()] = []string{"static.14.example.net."} }, []string{"reverse_name"},
			[]string{"static.14.example.net", "Set it to " + server}, 0},
		"port 25 shut": {func(o *mailWorld) { o.out = false }, []string{"out_25"}, []string{"gmail.com and outlook.com took no connection", "open port 25 outwards"}, 0},
		"an address with a bad name": {func(o *mailWorld) { o.greets.Outcome, o.greets.Code = smtptalk.Refused, 554 }, []string{"out_25"},
			[]string{"gmail.com and outlook.com refused this server", "another address"}, time.Hour},
		"one that says come again": {func(o *mailWorld) { o.greets.Outcome, o.greets.Code = smtptalk.Later, 421 }, nil, nil, 0},
		"no CAA entry":             {func(o *mailWorld) { delete(o.has, "CAA agents.example.com") }, nil, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
				e.startEmail(t.Context())
				defer e.stopEmail()
				time.Sleep(time.Second)
				synctest.Wait()
				if !e.emailDoorOpen() {
					t.Fatalf("premise: the door is %+v", e.mailStatus())
				}
				var was mailWorld
				o.is(func(o *mailWorld) {
					was.has, was.out, was.greets = maps.Clone(o.has), o.out, o.greets
					c.change(o)
				})
				time.Sleep(time.Hour + 2*time.Minute)
				synctest.Wait()
				for _, got := range e.mailStatus().Tests {
					if (got.Answer == coord.MailNo) != slices.Contains(c.tests, got.Name) || got.Said == "" || len(got.Said) > coord.MaxMailSaidBytes {
						t.Errorf("%s is %s in %d bytes: %s", got.Name, got.Answer, len(got.Said), got.Said)
					}
				}
				held := e.emailSendingHeld()
				if !e.emailDoorOpen() || (held != nil) != (len(c.tests) > 0) || held != nil && held.Name != c.tests[0] {
					t.Fatalf("the door is %s, and sending is held back by %+v", e.mailStatus().State, held)
				}
				for _, words := range c.says {
					if !strings.Contains(held.Said, words) {
						t.Errorf("%s doesn't say %q: %s", held.Name, words, held.Said)
					}
				}
				o.is(func(o *mailWorld) { o.has, o.out, o.greets = was.has, was.out, was.greets })
				time.Sleep(cmp.Or(c.within, time.Minute) + time.Second)
				synctest.Wait()
				if held = e.emailSendingHeld(); !e.emailDoorOpen() || held != nil {
					t.Errorf("once all is well again the door is %s, and sending is held back by %+v", e.mailStatus().State, held)
				}
			})
		})
	}
}

// WHAT ANOTHER SERVER LACKS IS NO FAULT OF THIS ONE. As long as the SPF entry and the reverse names
// leave the second of two mail servers out, the first has its door open and sends. Whoever enters
// them is told of both.
//
// Mutation: judge every server's address in the tests of one, or one alone for the entries.
func TestWhatAnotherServerLacksHoldsNothingBackHere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": {Mail: &coord.MailStatus{Carries: 1, State: coord.MailShut,
			Address: mailTwo.String(), Tests: []coord.MailTest{{Name: emailBoxesTest, Answer: coord.MailYes, Said: "as told"}}}}})
		o.enter(EmailEntry{Entry: mailready.Entry{Type: "A", Name: "mx.agents.example.com", Value: mailTwo.String()}})
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(time.Second)
		synctest.Wait()
		if held := e.emailSendingHeld(); !e.emailDoorOpen() || held != nil {
			t.Errorf("the first of two servers says %+v, and sending is held back by %+v", e.mailStatus(), held)
		}
		for _, entry := range entriesOf(t, e) {
			lacks := entry.Test == mailready.TestSPF || entry.Test == mailready.TestReverse
			if (entry.Answer == coord.MailNo) != lacks || lacks && !strings.Contains(entry.Said, mailTwo.String()) {
				t.Errorf("%s %s is %s: %s", entry.Type, entry.Name, entry.Answer, entry.Said)
			}
		}
	})
}

// NO OTHER MAIL SERVER IS VISITED MORE THAN ONCE AN HOUR, however often email goes off and on, by
// however many tests: a visitor who never brings an email looks like one who tries doors. A
// port that is shut disturbs nobody, so it is tried every minute and found open within one; but
// no container is made each time, since what one can't reach either says nothing then.
//
// Mutation: forget the visits with the tests, let each test make its own, wait an hour after a
// try that came to nothing, or take a container behind a shut port for one that a line holds.
func TestNoOtherMailServerIsVisitedMoreThanOnceAnHour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e, o := aMailServer(t, fleet, "node-a")
		o.is(func(o *mailWorld) { o.out = false })
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(30*time.Minute + time.Second)
		synctest.Wait()
		if e.emailDoorOpen() || emailSays(e, "out_25").Answer != coord.MailNo || emailSays(e, emailBoxesTest).Answer != coord.MailCantTell {
			t.Errorf("behind a shut port the server says %+v", e.mailStatus())
		}
		o.is(func(o *mailWorld) {
			if n := len(o.tried); n != len(witnessed) {
				t.Errorf("in half an hour behind a shut port %d containers were made, want one for each mail server", n)
			}
			o.out = true
		})
		time.Sleep(time.Minute)
		synctest.Wait()
		if !e.emailDoorOpen() {
			t.Errorf("a minute after port 25 was opened the server says %+v", e.mailStatus())
		}
		for range 40 {
			stop := stopEmailOf(t, fleet)
			time.Sleep(5 * time.Minute)
			liftEmailStop(t, fleet, stop)
			time.Sleep(time.Minute)
		}
		synctest.Wait()
		o.is(func(o *mailWorld) {
			visitedHourly(t, "the server", o.met)
			for _, address := range witnessed {
				if n := len(o.met[address]); n < 4 || n > 5 {
					t.Errorf("in four hours %s was visited %d times, want about once an hour", address, n)
				}
			}
		})
	})
}

// A VISIT THAT IS CUT SHORT WAS ONE, however often email goes off in the middle of it.
//
// Mutation: forget it with whoever waited for it.
func TestAVisitThatIsCutShortCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e, o := aMailServer(t, fleet, "node-a")
		o.is(func(o *mailWorld) { o.takes = time.Second })
		e.startEmail(t.Context())
		defer e.stopEmail()
		for range 10 {
			time.Sleep(time.Second / 2)
			stop := stopEmailOf(t, fleet)
			liftEmailStop(t, fleet, stop)
		}
		time.Sleep(time.Hour + 2*time.Minute)
		synctest.Wait()
		o.is(func(o *mailWorld) { visitedHourly(t, "the server", o.met) })
		if !e.emailDoorOpen() {
			t.Errorf("an hour after the last visit that was cut short the server says %+v", e.mailStatus())
		}
	})
}

// WHAT HOLDS IS TRIED EVERY HOUR while the door is open: the way out of the server, also where no
// container is, whose test asks the same mail servers, and that of its containers.
//
// Mutation: ask `out_25` or `boxes_25` every hour only, which then finds an answer that is a second too
// young and lets it stand for another hour.
func TestWhatHoldsIsTriedEveryHour(t *testing.T) {
	t.Parallel()
	for name, boxes := range map[string]bool{"with containers": true, "without": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
				if !boxes {
					e.profile = placement.NodeProfile{Roles: placement.RoleSet{placement.RoleData: {}, placement.RoleMail: {}}}
				}
				o.is(func(o *mailWorld) { o.takes = time.Second })
				began := time.Now()
				e.startEmail(t.Context())
				defer e.stopEmail()
				time.Sleep(5 * time.Hour)
				synctest.Wait()
				o.is(func(o *mailWorld) {
					visitedHourly(t, "the server", o.met)
					tries := map[string][]time.Time{"this server's way to one": o.met[witnessed[0]], "its way to the other": o.met[witnessed[1]]}
					if boxes {
						tries["the way of its containers"] = o.tried
					} else if len(o.tried) > 0 {
						t.Errorf("a server without containers made %d", len(o.tried))
					}
					for way, times := range tries {
						last := began
						for _, at := range append(slices.Clone(times), time.Now()) {
							if gap := at.Sub(last); gap > time.Hour+2*emailEvery { // which the ticks may add
								t.Errorf("%s was not tried for %v", way, gap)
							}
							last = at
						}
					}
				})
			})
		})
	}
}

// A SERVER BEHIND A ROUTER LEARNS ITS ADDRESS FROM OTHERS, says it on its record, and has it in the
// entries. Until it knows it nobody can say whether the name leads to it. What they saw comes
// before its network cards, and is believed for as long as it is asked for.
//
// Mutation: go by the network cards alone or first, take a private address out of a greeting, or
// believe for ever what one said once.
func TestAServerBehindARouterLearnsItsAddress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		o.is(func(o *mailWorld) { o.cards, o.from = nil, netip.MustParseAddr("10.0.0.7") })
		if got := entriesOf(t, e); len(got) == 0 || slices.ContainsFunc(got, func(e EmailEntry) bool { return e.Type == "PTR" || e.Type == "A" && e.Value != "" }) {
			t.Errorf("a server that doesn't know its address prints %+v", got)
		}
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(time.Second)
		synctest.Wait()
		if got := e.mailStatus(); got.Address != "" || emailSays(e, emailAddressTest).Answer != coord.MailCantTell {
			t.Errorf("told a private address, it says %+v", got)
		}
		o.is(func(o *mailWorld) { o.from = mailOne })
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		if got := e.mailStatus(); got.Address != mailOne.String() || got.State != coord.MailOpen {
			t.Errorf("told its address, it says %+v", got)
		}
		if got := entriesOf(t, e); !slices.ContainsFunc(got, func(e EmailEntry) bool { return e.Type == "PTR" && e.Name == mailOne.String() }) {
			t.Errorf("told its address, it prints %+v", got)
		}
		o.is(func(o *mailWorld) { o.cards = []netip.Addr{mailTwo} })
		if got := e.mailStatus().Address; got != mailOne.String() {
			t.Errorf("seen at %s, it says that it sends from %s, which its network card has", mailOne, got)
		}
		o.is(func(o *mailWorld) { o.out = false })
		time.Sleep(3 * time.Hour)
		if got := e.mailStatus().Address; got != mailOne.String() {
			t.Errorf("with port 25 shut it is seen at %s where the customers of others come, and says %q", mailOne, got)
		}
		o.is(func(o *mailWorld) { delete(o.has, "A smtp.gmail.com"); delete(o.has, "A smtp.office365.com") })
		time.Sleep(3 * time.Hour)
		if got := e.mailStatus().Address; got != mailTwo.String() {
			t.Errorf("three hours after somebody saw it at %s, it says that it sends from %q", mailOne, got)
		}
	})
}

// A VISIT THAT SAYS NO ADDRESS TAKES NONE AWAY, at port 25 as where the customers of others come: a
// server that is busy says less, and this machine may fail in the middle of one. What was said
// before holds until the next visit.
//
// Mutation: forget the address with a visit that says none, or before the one behind it.
func TestAVisitThatSaysNoAddressTakesNoneAway(t *testing.T) {
	t.Parallel()
	for where, open := range map[string]bool{"at port 25": true, "where customers come": false} {
		for why, silent := range map[string]func(*mailWorld){
			"it says none":        func(o *mailWorld) { o.from = netip.MustParseAddr("10.0.0.7") },
			"this machine failed": func(o *mailWorld) { o.unable = errors.New("no memory") },
		} {
			t.Run(where+", "+why, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
					o.is(func(o *mailWorld) { o.cards, o.out, o.takes = nil, open, time.Second })
					e.startEmail(t.Context())
					defer e.stopEmail()
					for minute := range 5 * 60 { // in which there is a visit at 0, 61, 122, 183 and 244
						o.is(func(o *mailWorld) {
							if o.from, o.unable = mailOne, nil; minute/60%2 == 1 {
								silent(o)
							}
						})
						time.Sleep(time.Minute)
						synctest.Wait()
						if got := e.mailStatus().Address; got != mailOne.String() {
							t.Fatalf("in minute %d the server says that it sends from %q", minute, got)
						}
					}
					o.is(func(o *mailWorld) {
						if n := len(o.met[witnessed[0]]) + len(o.met[customers[0]]); n != 5 {
							t.Errorf("premise: there were %d visits, want five, two of them silent", n)
						}
					})
				})
			})
		}
	}
}

// NO ADDRESS THAT NOBODY OUTSIDE FINDS COUNTS, and every machine has one of those.
//
// Mutation: take every address of the cards.
func TestOnlyPublicAddressesOfTheCardsCount(t *testing.T) {
	t.Parallel()
	for _, a := range publicCards() {
		if !a.Is4() || !httpx.Public(a) {
			t.Errorf("this machine counts %s", a)
		}
	}
}

// THE ENTRIES ARE THERE BEFORE EMAIL IS ON, as soon as the settings name a mail domain and the key
// has been read, the same from every node and for every server that can take email, one that has
// just come too. With no name for the mail server they propose one.
//
// Mutation: print them only with email on, for this node alone, in the order of its own fleet, for
// a node that can't be a mail server, or for what is no address on the internet.
func TestTheEntriesAreThereBeforeEmailIsOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		off := strings.Replace(strings.Replace(emailDoc, "enabled: true", "enabled: false", 1), "  server_name: mx.agents.example.com\n", "", 1)
		fleet, store := coordmem.NewFleet(), coordmem.New()
		node := func(id string, address netip.Addr, doc string) *Engine {
			e := aWorld(address).asks(readyEmailNode(t, fleet, id, emailCompany(t, doc)))
			e.backends.Coord = store
			return e
		}
		one, two := node("node-a", mailOne, off), node("node-b", mailTwo, off)
		if got := entriesOf(t, one); len(got) > 0 {
			t.Errorf("without a key there are entries: %+v", got)
		}
		one.email.signing.key, two.email.signing.key = testKey(), testKey()
		fleetOf(t, one, map[string]*coord.NodeStatusRecord{"node-a": {Mail: one.mailStatus()}, "node-b": {Mail: two.mailStatus()}})
		at := entriesOf(t, one)
		if other := entriesOf(t, two); !reflect.DeepEqual(at, other) {
			t.Errorf("one node prints %+v, another %+v", at, other)
		}
		values := map[string][]string{}
		for _, e := range at {
			values[e.Type] = append(values[e.Type], e.Value)
			if e.Answer != coord.MailNo || e.Said == "" || strings.Contains(e.Name+e.Value, "mx.") != slices.Contains([]string{"MX", "A", "PTR"}, e.Type) {
				t.Errorf("with nothing entered an entry is %+v", e)
			}
		}
		if len(values["A"]) != 2 || len(values["PTR"]) != 2 || !slices.Contains(values["TXT"], "v=spf1 ip4:93.184.215.14 ip4:93.184.215.15 -all") {
			t.Errorf("for two servers the entries are %q", values)
		}
		seats, third := node("node-d", elsewhere, off), node("node-e", elsewhere, off)
		seats.profile = placement.NodeProfile{Roles: placement.RoleSet{placement.RoleSeats: {}}}
		joins := func(address string) *coord.NodeStatusRecord {
			return &coord.NodeStatusRecord{Mail: &coord.MailStatus{Carries: 1, State: coord.MailOff, Address: address}}
		}
		fleetOf(t, one, map[string]*coord.NodeStatusRecord{"node-d": {Mail: seats.mailStatus()}, "node-f": joins("10.0.0.5"),
			"node-g": joins("2606:2800:21f::5"), "node-h": joins("nonsense")})
		if got := entriesOf(t, one); !reflect.DeepEqual(at, got) {
			t.Errorf("beside nodes that take no email it prints %+v, want %+v", got, at)
		}
		fleetOf(t, one, map[string]*coord.NodeStatusRecord{"node-e": {Mail: third.mailStatus()}})
		if got := entriesOf(t, one); !slices.ContainsFunc(got, func(e EmailEntry) bool { return e.Type == "PTR" && e.Name == elsewhere.String() }) {
			t.Errorf("once a third server has come it prints %+v", got)
		}
		if got := entriesOf(t, node("node-c", mailOne, "name: Acme\nroles: [{name: Maya}]\n")); len(got) > 0 {
			t.Errorf("a company without a mail domain has entries: %+v", got)
		}
	})
}

// slowNames is a DNS that says nothing until whoever asks gives up, and counts what it is asked.
type slowNames struct {
	silentDNS
	asked atomic.Int64
}

func (s *slowNames) wait(ctx context.Context) error {
	s.asked.Add(1)
	ctx, over := context.WithTimeout(ctx, namesGiveUp)
	defer over()
	<-ctx.Done()
	return errSilentDNS
}
func (s *slowNames) LookupTXT(ctx context.Context, _ string) ([]string, error) {
	return nil, s.wait(ctx)
}
func (s *slowNames) LookupMX(ctx context.Context, _ string) ([]*net.MX, error) {
	return nil, s.wait(ctx)
}
func (s *slowNames) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	return nil, s.wait(ctx)
}

// NOBODY WHO ASKS HOW EMAIL STANDS WAITS FOR A DNS SERVER THAT SAYS NOTHING, not for one that a test
// is waiting for either: they are given the entries, and that nobody can tell. Nor do they wait first
// for a book that says nothing and then for the DNS: `crewlet email status` gives a node ten seconds in
// all. Who asks again within a minute costs the DNS nothing.
//
// Mutation: ask without a time, wait for the test that asks, ask the two one after the other, or keep
// what somebody got who never had the turn.
func TestNobodyWaitsLongForTheStatus(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		slow := &slowNames{}
		e.email.world.names, e.email.book = slow, silentBook{}
		time.Sleep(time.Hour)
		go e.testEmailEntries(t.Context())
		synctest.Wait()
		began := time.Now()
		got := entriesOf(t, e)
		if took := time.Since(began); took > emailShownIn || len(got) == 0 ||
			slices.ContainsFunc(got, func(e EmailEntry) bool { return e.Answer != coord.MailCantTell || e.Value == "" }) {
			t.Errorf("behind a DNS that says nothing it took %v to answer %+v", took, got)
		}
		time.Sleep(5 * time.Minute)
		e.email.world.names = o
		if got := entriesOf(t, e); slices.ContainsFunc(got, func(e EmailEntry) bool { return e.Answer != coord.MailYes }) {
			t.Errorf("once the DNS is back the entries are %+v", got)
		}
		e.email.world.names = slow
		asked := slow.asked.Load()
		if got := entriesOf(t, e); slow.asked.Load() != asked || got[0].Answer != coord.MailYes {
			t.Errorf("asked again at once, the DNS was asked %d times more", slow.asked.Load()-asked)
		}
	})
}

// countedNames is a DNS that counts how often it is asked for a text, which three of a company's entries are.
type countedNames struct {
	mailready.DNS
	asked atomic.Int64
}

func (c *countedNames) LookupTXT(ctx context.Context, name string) ([]string, error) {
	c.asked.Add(1)
	return c.DNS.LookupTXT(ctx, name)
}

// SEVERAL WHO LOOK AT ONCE COST THE DNS WHAT ONE DOES: one of them asks, and the others wait for what it heard.
//
// Mutation: ask without the turn, or once more after it.
func TestWhoeverLooksAtOnceGetsOneAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		o.is(func(o *mailWorld) { o.answers = 10 * time.Millisecond })
		names := &countedNames{DNS: o}
		e.email.world.names = names
		look := func(many int) int64 {
			time.Sleep(emailShownFor) // The answer from before is too old to be shown then.
			before := names.asked.Load()
			var all sync.WaitGroup
			for range many {
				all.Go(func() {
					state, err := e.EmailState(t.Context())
					if err != nil || len(state.Entries) == 0 ||
						slices.ContainsFunc(state.Entries, func(e EmailEntry) bool { return e.Answer != coord.MailYes }) {
						t.Errorf("one of %d who look at once is told %+v, %v", many, state.Entries, err)
					}
				})
			}
			all.Wait()
			return names.asked.Load() - before
		}
		if one, five := look(1), look(5); one == 0 || five != one {
			t.Errorf("one who looks has the DNS asked %d times, five at once %d times", one, five)
		}
	})
}

// ONE QUESTION THAT A DNS SERVER DROPS COSTS A PERSON THE WAIT ONCE, and nothing but its own answer. What
// somebody got who left before the end is nobody's answer.
//
// Mutation: keep nothing that was cut short, or keep what the caller cut.
func TestADroppedQuestionIsWaitedForOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
		o.is(func(o *mailWorld) { o.drops, o.answers = "TXT", 10*time.Millisecond })
		ctx, leave := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, leave)
		if _, err := e.EmailState(ctx); err != nil {
			t.Fatal(err)
		}
		o.is(func(o *mailWorld) { o.drops = "CAA" })
		for _, longest := range []time.Duration{emailShownIn, 0} {
			began := time.Now()
			for _, entry := range entriesOf(t, e) {
				if (entry.Answer == coord.MailYes) == (entry.Test == mailready.TestCAA) {
					t.Errorf("where the question about a CAA entry is dropped, %s is %s: %s", entry.Test, entry.Answer, entry.Said)
				}
			}
			if took := time.Since(began); took > longest {
				t.Errorf("whoever looks waits %v, want %v at most", took, longest)
			}
		}
	})
}

// WHERE TO FIND A MAIL SERVER AND WHAT IT SAYS IT SEES is read as mail servers write it.
//
// Mutation: take the last mail server of a domain, or an address without its brackets.
func TestWhatAnotherMailServerSaysOfUs(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]string{
		"mx.google.com at your service, [93.184.215.14] SIZE 157286400": "93.184.215.14",
		"AB1.example.net Hello [93.184.215.14]":                         "93.184.215.14",
		"hello [10.0.0.7], known as [93.184.215.14]":                    "93.184.215.14",
		"hello 93.184.215.14":                                           "",
		"hello [2606:2800:220:1::1]":                                    "",
		"hello [":                                                       "",
		"":                                                              "",
	} {
		if got := seenInHello(said); got.IsValid() != (want != "") || want != "" && got.String() != want {
			t.Errorf("%q says that it sees %s, want %q", said, got, want)
		}
	}
	o := aWorld(mailOne)
	o.has["MX spread.example"] = []string{"20 b.example.", "10 a.example."}
	o.has["A a.example"], o.has["A b.example"] = []string{mailOne.String()}, []string{mailTwo.String()}
	o.has["MX lost.example"] = []string{"10 gone.example."}
	six := netip.MustParseAddr("2606:2800:21f::25")
	o.has["AAAA a.example"] = []string{six.String()}
	for domain, want := range map[string][2]netip.Addr{"spread.example": {mailOne, six}, "gmail.com": {witnessed[0]}, "lost.example": {}, "nowhere.example": {}} {
		if got, unsaid, err := mailServerOf(t.Context(), o, domain); got != want || unsaid || (err == nil) != want[0].IsValid() {
			t.Errorf("the mail server of %s is at %s, %v, want %s", domain, got, err, want)
		}
	}
}

// WHAT OPENS EMAILS ENDS WITH THE NODE, and nobody has another made after that.
//
// Mutation: leave the end out of stopEmail, or make a new one for whoever comes later.
func TestWhatOpensEmailsEndsWithTheNode(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]bool{"one that was used": true, "one that never was": false} {
		e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		if before {
			if one := e.emailProcesses(); one != e.emailProcesses() {
				t.Errorf("%s: a node has two", name)
			}
		}
		e.stopEmail()
		if _, err := e.emailProcesses().Greet(t.Context(), &net.TCPConn{}, "mx.example.com"); !errors.Is(err, mailserver.ErrClosed) {
			t.Errorf("%s: after the node's end it is %v", name, err)
		}
	}
}
