package engine

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/walled"
)

// The addresses of a third and a fourth mail server of the company, beside [mailOne] and [mailTwo].
var (
	mailThree = netip.MustParseAddr("93.184.215.16")
	mailFour  = netip.MustParseAddr("93.184.215.17")
)

// movedName is a company with two mail servers, node-a and node-b, over one book, one fleet and one DNS, whose
// mail server's name can be moved from one to the other. What they ask the DNS is real, and so is how often
// they ask each of their tests; all else that a server needs it has, unless its script says no.
type movedName struct {
	*wayOut
	presence *flakyLeases // by which each server finds the others, and can't while it fails
	dns      *mailWorld
	hears    map[string]*hearing                 // what each server hears of it
	script   map[string]map[string]*scriptedTest // by server and test
	gone     map[string]bool                     // the servers that don't run now

	// began is since when an operator is listened to, first how long after that each alarm was first up, by
	// server and kind, times how often it came up, and up what those say that are up now.
	began time.Time
	first map[string]time.Duration
	times map[string]int
	up    map[string]string
}

// hearing is the DNS as one server hears it, which asks a DNS server of its own: where the mail server's name leads that
// says nothing while it is lost, and an old address for as long as it keeps one.
type hearing struct {
	*mailWorld
	lost atomic.Bool
	kept atomic.Pointer[netip.Addr]
}

func (h *hearing) LookupNetIP(ctx context.Context, network, name string) ([]netip.Addr, error) {
	if name == "mx.agents.example.com." {
		if h.lost.Load() {
			return nil, errSilentDNS
		}
		if kept := h.kept.Load(); kept != nil {
			return []netip.Addr{*kept}, nil
		}
	}
	return h.mailWorld.LookupNetIP(ctx, network, name)
}

// aMovedName is that company while the name leads to node-a, which has run for half a minute more than node-b: each
// hears in a minute of its own what the DNS says, and node-a first.
//
//fixedwait:bubble
func aMovedName(t *testing.T) *movedName {
	t.Helper()
	m := &movedName{wayOut: wayOutOf(t), presence: &flakyLeases{Backend: coordmem.New()}, dns: aWorld(mailOne),
		hears: map[string]*hearing{}, script: map[string]map[string]*scriptedTest{}, gone: map[string]bool{}}
	m.startsAt("node-a", mailOne)
	time.Sleep(emailEvery / 2)
	m.startsAt("node-b", mailTwo)
	m.begins()
	return m
}

// startsAt starts the server called node at an address, which hears as it is told. The first one has every entry made
// that it prints, a minute before it starts, so that no answer from before is about them.
//
//fixedwait:bubble
func (m *movedName) startsAt(node string, at netip.Addr, told ...func(*hearing)) {
	m.Helper()
	m.starts(node, func(e *Engine) {
		m.dns.asks(e)
		m.hears[node] = &hearing{mailWorld: m.dns}
		for _, tells := range told {
			tells(m.hears[node])
		}
		e.email.world.names = m.hears[node]
		e.email.world.cards = func() []netip.Addr { return []netip.Addr{at} }
		e.backends.Coord = m.presence
		if len(m.servers) == 0 {
			m.dns.enter(entriesOf(m.T, e)...)
			m.leadsTo(at)
			time.Sleep(emailShownFor)
		}
		e.email.tests = nil
		tests := e.emailTests()
		m.script[node] = map[string]*scriptedTest{}
		e.email.workers = []emailWorker{e.emailLoopWorker(e.emailLanes), e.emailIdleWorker(e.emailLanes)}
		for i := range tests {
			if of := &tests[i]; !slices.Contains([]string{emailNamesTest, emailAddressTest, "dns", "reverse_name"}, of.name) {
				script := &scriptedTest{answer: coord.MailYes}
				run := script.test(of.name, false, false).run
				m.script[node][of.name], of.run = script, run
				if of.name == emailLockTest { // whose yes says that the lock holds
					of.run = func(ctx context.Context) coord.MailTest {
						if got := run(ctx); got.Answer != coord.MailYes {
							return got
						}
						return e.emailLockSays(nil)
					}
				}
			}
			e.email.workers = append(e.email.workers, e.emailAsker(tests[i]))
		}
		e.email.tests = tests
	})
}

// leadsTo has somebody point the name to the servers at these addresses, with the entries that go with it.
func (m *movedName) leadsTo(at ...netip.Addr) {
	m.dns.is(func(o *mailWorld) {
		o.has["A mx.agents.example.com"] = nil
		spf := "v=spf1"
		for _, a := range at {
			o.has["A mx.agents.example.com"] = append(o.has["A mx.agents.example.com"], a.String())
			o.has["PTR "+a.String()] = []string{"mx.agents.example.com."}
			spf += " ip4:" + a.String()
		}
		o.has["TXT agents.example.com"] = []string{spf + " -all"}
	})
}

// losesQuestion has a server hear no answer for the minute in which it asks where the name leads, whichever of them.
//
//fixedwait:bubble
func (m *movedName) losesQuestion(node string) {
	m.Helper()
	m.hears[node].lost.Store(true)
	m.fleetPasses(emailEvery)
	m.hears[node].lost.Store(false)
}

// shutsDoor has the door of the server called node shut, for a test that then says yes again. Where the name leads to
// another one it stays shut, since nothing opens it.
//
//fixedwait:bubble
func (m *movedName) shutsDoor(node string) {
	m.Helper()
	m.script[node]["builds"].says(coord.MailNo)
	m.fleetPasses(2 * emailEvery)
	m.script[node]["builds"].says(coord.MailYes)
}

// begins has the operator's ear begin anew.
func (m *movedName) begins() {
	m.began, m.first, m.times, m.up = time.Now(), map[string]time.Duration{}, map[string]int{}, map[string]string{}
}

// operatorHears is what an operator hears of e now, by server and kind, ctx being that of the look at the alarms.
func operatorHears(ctx context.Context, e *Engine) map[string]string {
	var read statelog.Reading
	e.emailDoorReading(ctx, &read)
	e.emailReading(ctx, &read)
	said := map[string]string{}
	for _, a := range statelog.Evaluate(read) {
		said[e.selfNode()+": "+string(a.Kind)] = a.Detail
	}
	return said
}

// fleetPasses lets d pass as a fleet does: each server that runs files how it stands every twenty seconds, and
// looks at its alarms every ten ([statelog.AlarmInterval]). WHAT EACH SAYS STANDS where it can't read the others.
//
//fixedwait:bubble
func (m *movedName) fleetPasses(d time.Duration) {
	m.Helper()
	unread, cancel := context.WithCancel(m.Context())
	cancel()
	runs := slices.DeleteFunc(slices.Clone(m.servers), func(s *mailLoop) bool { return m.gone[s.e.selfNode()] })
	for passed := time.Duration(0); passed < d; passed += statelog.AlarmInterval {
		if passed%(2*statelog.AlarmInterval) == 0 {
			records := map[string]*coord.NodeStatusRecord{}
			for _, s := range runs {
				records[s.e.selfNode()] = &coord.NodeStatusRecord{Mail: s.e.mailStatus()}
			}
			fleetOf(m.T, m.servers[0].e, records)
		}
		m.sleeps(statelog.AlarmInterval)
		before := m.up
		m.up = map[string]string{}
		for _, s := range runs {
			said := operatorHears(m.Context(), s.e)
			if still := operatorHears(unread, s.e); !maps.Equal(still, said) {
				m.Fatalf("where the others can't be read an operator hears %q, and %q where they can", still, said)
			}
			for by, detail := range said {
				if _, was := m.first[by]; !was {
					m.first[by] = time.Since(m.began)
				}
				if _, was := before[by]; !was {
					m.times[by]++
				}
				m.up[by] = detail
			}
		}
	}
}

// silence holds the servers to having told an operator nothing since the ear began.
func (m *movedName) silence(when string) {
	m.Helper()
	if len(m.first) > 0 {
		m.Errorf("%s an operator was told %v, and is told %q", when, m.first, m.up)
	}
}

// WHEN THE NAME MOVES, THE SERVER THAT IT LEADS TO SPEAKS. The name moves from the first of two servers to the second.
// Whatever keeps that one from taking email it says itself after five minutes, since the open door of the other one is
// nobody's way in any more. The one that the name has left says nothing of what it lacks, nor of who still comes there,
// unless no server is left that the name leads to. Then it says after five minutes that nobody takes email, and at once with
// that what it lacks, or behind a shut door once an email has waited for half an hour. Where all is well neither says a word,
// though they hear of the move one after the other, the second one is started anew, and emails wait at a slow receiver. An
// email that an agent writes then leaves once, from the second one, or the first one says that it waits, and where to look.
//
// Mutations, each red: count an open door that the name has left; ask where it leads once an hour; tell at once that a server
// sends nothing since the name left it, tell it beside the one that the name leads to, or leave out its address there; count
// what is to be sent beside a server that sends it, keep since when it waits there, or count it nowhere; name the old address;
// forget how the others stood where they can't be read; tell of those whom nobody can tell apart wherever they come.
func TestTheServerThatTheNameLeadsToSpeaks(t *testing.T) {
	t.Parallel()
	const notTaken, notSent = "node-b: email_not_taken", "node-a: email_not_sent"
	type raised struct {
		after, before time.Duration
		says, never   string
	}
	soon := func(says string) raised {
		return raised{after: statelog.EmailNotTakenAlarm, before: statelog.EmailNotTakenAlarm + 3*time.Minute, says: says}
	}
	left := "points to " + mailTwo.String() + ", and this server is " + mailOne.String()
	goes := func(m *movedName) { m.gone["node-b"] = true; m.servers[1].e.stopEmail() }
	late := func(says string) raised {
		return raised{after: statelog.EmailLateAlarm, before: statelog.EmailLateAlarm + 5*time.Minute, says: says}
	}
	for name, is := range map[string]struct {
		lacks  string             // the test of the second one that says no from its first day on
		later  func(m *movedName) // what comes three hours after the move, where it lacks nothing
		blind  time.Duration      // for how long after that no server can read how the others stand
		anew   time.Duration      // how long the second one is gone after that, until it is started anew
		alarms map[string]raised  // what an operator hears then, or without that after the move
		waits  bool               // whether the email waits that an agent writes then
		shut   bool               // whether the door of the first one is, before any of that comes
		mended func(m *movedName) // what lets it leave
	}{
		"and all is well": {anew: 3 * time.Minute},
		"and a receiver is slow": {blind: 45 * time.Minute, anew: 3 * time.Minute, later: func(m *movedName) {
			m.outside.hangs(m.outside.before, "slow.example")
			for range 5 { // The last of them is tried an hour after the first one.
				m.toDana("slow.example")
			}
		}},
		"and nobody can tell who still comes to the first": {later: func(m *movedName) { m.servers[0].e.countEmailAtDoor(door.PrivateClient) }},
		"whose port is taken from the first day":           {lacks: emailPortTest, alarms: map[string]raised{notTaken: soon("as told")}},
		"that can't lock in what opens an email": {lacks: emailLockTest, waits: true, alarms: map[string]raised{notTaken: soon("as told"),
			notSent: {after: statelog.EmailLateAlarm, before: statelog.EmailLateAlarm + 5*time.Minute,
				says: `The mail server's name leads to "node-b", and not here`, never: mailOne.String()}}},
		"whose port is taken later": {later: func(m *movedName) { m.script["node-b"][emailPortTest].says(coord.MailNo) },
			alarms: map[string]raised{notTaken: soon("as told")}},
		"that is gone later": {later: goes, waits: true, alarms: map[string]raised{"node-a: email_not_taken": soon(left), notSent: soon(left)},
			mended: func(m *movedName) { m.leadsTo(mailOne) }},
		"that is gone after the door of the first has shut": {shut: true, later: goes, waits: true,
			alarms: map[string]raised{"node-a: email_not_taken": soon(left), notSent: late(left)},
			mended: func(m *movedName) { m.leadsTo(mailOne) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := aMovedName(t)
				a, b := m.servers[0].e, m.servers[1].e
				if is.lacks != "" {
					m.script["node-b"][is.lacks].says(coord.MailNo)
				}
				m.fleetPasses(10 * time.Minute)
				if m.silence("before the move"); !TakesEmail(a.mailStatus()) || TakesEmail(b.mailStatus()) {
					t.Fatalf("premise: before the move node-a stands %+v and node-b %+v", a.mailStatus(), b.mailStatus())
				}

				m.leadsTo(mailTwo)
				if m.begins(); is.lacks == "" {
					m.fleetPasses(3 * time.Hour)
					m.silence("within three hours after the move")
					if is.shut {
						m.shutsDoor("node-a")
					}
					if m.begins(); is.later != nil {
						is.later(m)
					}
					m.presence.fail.Store(is.blind > 0)
					m.fleetPasses(is.blind)
					m.presence.fail.Store(false)
					if is.anew > 0 {
						m.gone["node-b"] = true
						m.fleetPasses(is.anew)
						m.gone["node-b"] = false
					}
				}
				m.fleetPasses(2 * emailEvery) // until each has heard of the move
				_, words := m.toDana("client-1.example")
				m.fleetPasses(time.Hour)
				for by, after := range m.first {
					if want, known := is.alarms[by]; !known || after < want.after || after > want.before {
						t.Errorf("%s was up after %s, and says %q", by, after, m.up[by])
					}
				}
				for by, want := range is.alarms {
					if got := m.up[by]; !strings.Contains(got, want.says) || want.never != "" && strings.Contains(got, want.never) {
						t.Errorf("%s says %q an hour later, want %q in it, and never %q", by, got, want.says, want.never)
					}
				}
				if well := len(is.alarms) == 0; a.emailDoorOpen() == is.shut || TakesEmail(a.mailStatus()) || TakesEmail(b.mailStatus()) != well {
					t.Errorf("an hour later node-a stands %+v and node-b %+v", a.mailStatus(), b.mailStatus())
				}
				if n := m.outside.has(words); (n == 0) != is.waits || n > 1 {
					t.Errorf("the email that an agent wrote after the move arrived %d times, and is to wait: %t", n, is.waits)
				}
				if n, counts := m.servers[0].waiting()[emailDeliveries]; counts != is.waits {
					t.Errorf("node-a counts what is to be sent: %t (%v), want that only while node-b sends none", counts, n)
				}
				if logged := m.servers[0].failing(); !is.shut && !strings.Contains(logged, left) {
					t.Errorf("the log says of node-a %q, want why it sends nothing", logged)
				}

				if is.lacks != "" {
					m.script["node-b"][is.lacks].says(coord.MailYes)
				}
				if is.mended != nil {
					is.mended(m)
				}
				if is.waits {
					m.fleetPasses(5 * time.Minute)
					if n := m.outside.has(words); n != 1 || len(m.up) > 0 {
						t.Errorf("once all is mended the email arrived %d times, and an operator is told %q", n, m.up)
					}
				}
				m.holds()
			})
		})
	}
}

// A QUESTION TO THE DNS THAT NOBODY ANSWERS CHANGES NOTHING. Each server asks every minute where the mail server's name
// leads, and one that has heard that it leads elsewhere stays aside until a DNS server says otherwise: it is asked no more
// than before, works on nothing, sends nothing and counts as taking no email, and an operator hears nothing of it. Nor
// does he of one that starts as its first question gets lost. What the server says that the name leads to stands,
// whichever of the two loses a question, or every one from then on.
//
// Mutations, each red: have a no of the address end with a question that nobody answered; count a server as meant by what
// it hears itself alone; tell at once what a server lacks for which nobody can tell whether the name leads to it.
func TestAQuestionThatGetsLostChangesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := aMovedName(t)
		a, b := m.servers[0].e, m.servers[1].e
		m.fleetPasses(10 * time.Minute)

		m.losesQuestion("node-b")
		if got := emailAnswers(b); !slices.Equal(got, []string{emailAddressTest, emailBoxesTest}) || b.emailWorks() {
			t.Errorf("after a lost question the server that nobody chose has answers of %q, and works: %t", got, b.emailWorks())
		}
		m.startsAt("node-c", mailThree, func(h *hearing) { h.lost.Store(true) })
		m.losesQuestion("node-c")
		m.fleetPasses(10 * time.Minute)
		m.silence("as servers that nobody chose lose a question")
		m.gone["node-c"] = true
		m.servers[2].e.stopEmail()

		m.leadsTo(mailTwo)
		m.fleetPasses(5 * time.Minute)
		if m.silence("within five minutes after the move"); !TakesEmail(b.mailStatus()) || !a.emailDoorOpen() || a.mailStatus().Sends {
			t.Fatalf("premise: five minutes after the move node-a stands %+v and node-b %+v", a.mailStatus(), b.mailStatus())
		}
		m.script["node-b"][emailOutTest].says(coord.MailNo)
		m.fleetPasses(2 * emailEvery)
		_, words := m.toDana("client-1.example")
		m.losesQuestion("node-a")
		if n := m.outside.has(words); n != 0 || a.mailStatus().Sends || TakesEmail(a.mailStatus()) {
			t.Errorf("after a lost question the server that the name has left takes email: %t, sends: %t, and sent %d",
				TakesEmail(a.mailStatus()), a.mailStatus().Sends, n)
		}
		m.script["node-b"][emailOutTest].says(coord.MailYes)
		m.fleetPasses(2 * emailEvery)
		if n := m.outside.has(words); n != 1 {
			t.Errorf("once the way out is mended where the name leads the email arrived %d times", n)
		}

		m.begins()
		m.fleetPasses(3 * time.Hour) // The server that the name has left has seen by now that its other entries went with that.
		m.losesQuestion("node-a")
		m.losesQuestion("node-b")
		m.silence("hours after the move, as each loses a question")

		const notTaken = "node-b: email_not_taken"
		m.script["node-b"][emailPortTest].says(coord.MailNo)
		m.begins()
		for range 8 {
			m.losesQuestion("node-a")
			m.losesQuestion("node-b")
			m.fleetPasses(3 * time.Minute)
		}
		if after := m.first[notTaken]; after < statelog.EmailNotTakenAlarm || after > statelog.EmailNotTakenAlarm+3*time.Minute {
			t.Errorf("as each loses a question every five minutes nobody takes email, which is said after %s", after)
		}
		m.hears["node-a"].lost.Store(true)
		m.hears["node-b"].lost.Store(true)
		m.fleetPasses(2 * time.Hour)
		if m.times[notTaken] != 1 || len(m.first) != 1 || !strings.Contains(m.up[notTaken], "as told") {
			t.Errorf("as nobody hears any more where the name leads an operator was told %v, %v times, and is told %q", m.first, m.times, m.up)
		}
	})
}

// WHILE THE SERVERS HEAR DIFFERENT THINGS NOBODY IS TOLD TO CHANGE THE DNS. Each asks a DNS server of its own, and as the
// name comes back to the first server the one that this asks goes on saying the second one's address. For an hour neither
// says that no email comes in, since that comes right by itself. Then both say what is so. Of an email that has waited for
// half an hour each says the same that works on emails, or where none does each of the two. All of it is over once the
// first one hears where the name leads.
//
// Mutations, each red: count a server as meant by what it hears itself alone; keep silent for as long as they hear
// different things, or say it at once; have each leave what waits to the other, at work or not; name an entry to make.
func TestServersThatHearDifferentThingsAskForNoEntry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const takenA, takenB, sentA, sentB = "node-a: email_not_taken", "node-b: email_not_taken", "node-a: email_not_sent", "node-b: email_not_sent"
		m := aMovedName(t)
		a, b := m.servers[0].e, m.servers[1].e
		// says holds an operator to hearing these alone, each of the other server and with nothing to enter.
		says := func(when string, alarms ...string) {
			t.Helper()
			for _, by := range alarms {
				leads := `leads to "node-b" by what`
				if strings.HasPrefix(by, "node-b") {
					leads = `leads to "node-a" by what`
				}
				if got := m.up[by]; !strings.Contains(got, leads) || !strings.Contains(got, "leave the entries as they are") || strings.Contains(got, "`A ") {
					t.Errorf("%s %s says %q", when, by, got)
				}
			}
			if len(m.up) != len(alarms) {
				t.Errorf("%s an operator is told %q, want %q alone", when, m.up, alarms)
			}
		}
		m.leadsTo(mailTwo)
		m.fleetPasses(10 * time.Minute)
		m.hears["node-a"].kept.Store(&mailTwo)
		m.leadsTo(mailOne)
		m.begins()
		m.fleetPasses(2 * emailEvery)
		_, words := m.toDana("client-1.example")
		m.fleetPasses(statelog.EmailLateAlarm - 2*emailEvery)
		if m.silence("in the half hour after a move that one of the servers hasn't heard of"); !a.emailWorks() || !b.emailWorks() ||
			TakesEmail(a.mailStatus()) || TakesEmail(b.mailStatus()) {
			t.Fatalf("premise: node-a stands %+v and node-b %+v", a.mailStatus(), b.mailStatus())
		}
		m.fleetPasses(5 * time.Minute)
		says("once an email has waited for half an hour", sentA, sentB)
		m.fleetPasses(statelog.EmailMovingAlarm - statelog.EmailLateAlarm - 6*time.Minute)
		says("before an hour is over", sentA, sentB)
		m.fleetPasses(5 * time.Minute)
		says("after an hour", takenA, takenB, sentA, sentB)
		m.shutsDoor("node-a")
		m.fleetPasses(emailEvery)
		says("where only the second one works", takenA, takenB, sentB)
		m.shutsDoor("node-b")
		m.fleetPasses(statelog.EmailLateAlarm + 5*time.Minute)
		says("where neither works any more", takenA, takenB, sentA, sentB)

		m.hears["node-a"].kept.Store(nil)
		m.fleetPasses(5 * time.Minute)
		if n := m.outside.has(words); n != 1 || len(m.up) > 0 || !TakesEmail(a.mailStatus()) {
			t.Errorf("once both hear the same the email arrived %d times, and an operator is told %q", n, m.up)
		}
	})
}

// EMAILS THAT WAIT ARE SAID BESIDE EVERY OTHER OLD SERVER. The name led to a third one before it moved on to the second,
// which can't work on emails. Those before it do, and send nothing, so each of them says that an email waits, and names
// where the name leads by now, in an order that stays.
//
// Mutations, each red: leave it to any other server that works; name them as they come.
func TestTwoOldServersDoNotLeaveWhatWaitsToEachOther(t *testing.T) {
	t.Parallel()
	for says, to := range map[string][]netip.Addr{
		`leads to "node-b", and not here`:              {mailTwo},
		`leads to "node-b" and "node-d", and not here`: {mailFour, mailTwo},
	} {
		t.Run(says, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m := aMovedName(t)
				m.startsAt("node-c", mailThree)
				m.startsAt("node-d", mailFour)
				for _, node := range []string{"node-b", "node-d"} {
					m.script[node][emailLockTest].says(coord.MailNo)
				}
				m.fleetPasses(5 * time.Minute)
				m.leadsTo(mailThree)
				m.fleetPasses(5 * time.Minute)
				if a, c := m.servers[0].e, m.servers[2].e; !a.emailWorks() || !TakesEmail(c.mailStatus()) {
					t.Fatalf("premise: node-a stands %+v and node-c %+v", a.mailStatus(), c.mailStatus())
				}
				m.leadsTo(to...)
				m.begins()
				m.fleetPasses(2 * emailEvery)
				m.toDana("client-1.example")
				m.fleetPasses(statelog.EmailLateAlarm + 5*time.Minute)
				for _, by := range []string{"node-a: email_not_sent", "node-c: email_not_sent"} {
					if after := m.first[by]; after < statelog.EmailLateAlarm || !strings.Contains(m.up[by], says) {
						t.Errorf("%s was up after %s, and says %q", by, after, m.up[by])
					}
				}
			})
		})
	}
}

// WHAT GOT PAST THE LOCK IS SAID UNTIL A TRIAL SHOWS THAT IT HOLDS, wherever the name leads. The server that it is about
// shuts its door, and goes on trying the lock each minute, which its status says as well. Once that holds it is asked
// no more than any other one that the name doesn't lead to.
//
// Mutations, each red: forget it where the name leads elsewhere; stop trying there, or drop what the trial says.
func TestALockThatDidNotHoldIsTriedUntilItDoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const open = "node-a: email_lock_open"
		m := aMovedName(t)
		a, lock := m.servers[0].e, m.script["node-a"][emailLockTest]
		m.leadsTo(mailTwo)
		m.fleetPasses(10 * time.Minute)
		if m.silence("after the move"); !a.emailDoorOpen() {
			t.Fatal("premise: the door of the server that the name has left is shut")
		}
		lock.since()
		lock.says(coord.MailNo)
		a.emailNotHeld(fmt.Errorf("mailserver: %w: it could read a file (Linux 6.1.0)", walled.ErrNotHeld))
		m.begins()
		m.fleetPasses(40 * time.Minute)
		if after, up := m.first[open], m.times[open]; after > statelog.AlarmInterval || up != 1 || len(m.first) != 1 ||
			!strings.Contains(m.up[open], "it could read a file (Linux 6.1.0)") {
			t.Errorf("an operator was told %v, %v times, and is told %q", m.first, m.times, m.up)
		}
		if got, asked := emailAnswers(a), lock.since(); a.emailDoorOpen() || asked < 38 || asked > 42 ||
			!slices.Equal(got, []string{emailAddressTest, emailBoxesTest, emailLockTest}) {
			t.Errorf("in forty minutes the lock was tried %d times, and the status has answers of %q", asked, got)
		}
		lock.says(coord.MailYes)
		m.fleetPasses(2 * emailEvery)
		lock.since()
		m.fleetPasses(5 * emailEvery)
		if got, asked := emailAnswers(a), lock.since(); len(m.up) > 0 || asked != 0 || !slices.Equal(got, []string{emailAddressTest, emailBoxesTest}) {
			t.Errorf("once the lock holds an operator is told %q, it is tried %d times more, and the status has answers of %q", m.up, asked, got)
		}
	})
}
