package engine

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/statelog"
)

// movedName is a company with two mail servers, node-a and node-b, over one book, one fleet and one DNS, whose
// mail server's name can be moved from one to the other. What they ask the DNS is real, and so is how often
// they ask each of their tests; all else that a server needs it has, unless its script says no.
type movedName struct {
	*wayOut
	presence *flakyLeases // by which each server finds the others, and can't while it fails
	dns      *mailWorld
	script   map[string]map[string]*scriptedTest // by server and test
	gone     map[string]bool                     // the servers that don't run now

	// began is since when an operator is listened to, first how long after that each alarm was first up, by
	// server and kind, and up what those say that are up now.
	began time.Time
	first map[string]time.Duration
	up    map[string]string
}

// aMovedName is that company while the name leads to node-a, which has run for half a minute more than node-b: each
// hears in a minute of its own what the DNS says, and node-a first.
//
//fixedwait:bubble
func aMovedName(t *testing.T) *movedName {
	t.Helper()
	m := &movedName{wayOut: wayOutOf(t), presence: &flakyLeases{Backend: coordmem.New()}, dns: aWorld(mailOne),
		script: map[string]map[string]*scriptedTest{}, gone: map[string]bool{}}
	m.startsAt("node-a", mailOne)
	time.Sleep(emailEvery / 2)
	m.startsAt("node-b", mailTwo)
	m.begins()
	return m
}

// startsAt starts the server called node at an address. The first one has every entry made that it prints, a
// minute before it starts, so that no answer from before is about them.
//
//fixedwait:bubble
func (m *movedName) startsAt(node string, at netip.Addr) {
	m.Helper()
	m.starts(node, func(e *Engine) {
		m.dns.asks(e)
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
				m.script[node][of.name], of.run = script, script.test(of.name, false, false).run
			}
			e.email.workers = append(e.email.workers, e.emailAsker(tests[i]))
		}
		e.email.tests = tests
	})
}

// leadsTo has somebody point the name to the server at that address, with the entries that go with it.
func (m *movedName) leadsTo(at netip.Addr) {
	m.dns.is(func(o *mailWorld) {
		o.has["A mx.agents.example.com"] = []string{at.String()}
		o.has["TXT agents.example.com"] = []string{"v=spf1 ip4:" + at.String() + " -all"}
		o.has["PTR "+at.String()] = []string{"mx.agents.example.com."}
	})
}

// begins has the operator's ear begin anew.
func (m *movedName) begins() { m.began, m.first = time.Now(), map[string]time.Duration{} }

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

// WHEN THE NAME MOVES, THE SERVER THAT IT LEADS TO SPEAKS. Two servers work on one company's email and the name
// moves from the first to the second. Whatever keeps that one from taking email it says itself after five
// minutes, on the first day or later: the open door of the other one is nobody's way in any more. The one that
// the name has left says nothing of what it lacks, which is only its old place in the DNS, unless no server is
// left that the name leads to. Where all is well neither says a word, though they hear of the move one after the
// other, the second one is started anew later, and emails wait there for each other at a slow receiver. An email
// that an agent writes then leaves once, from the second one. Where that one works on none the first one says that
// it waits, and where to look. Its log says all the time why it sends nothing.
//
// Mutations, each red: count an open door that the name has left; ask where it leads once an hour; tell at once
// that a server sends nothing since the name left it; tell it beside the one that the name leads to, or leave out
// only its address there; count what is to be sent beside a server that sends it, keep since when it waits there,
// or count it nowhere; name the old address in what is said of it; forget how the others stood as soon as they
// can't be read; keep silent in the log as well.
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
	for name, is := range map[string]struct {
		lacks  string             // the test of the second one that says no from its first day on
		later  func(m *movedName) // what comes three hours after the move
		back   time.Duration      // when the second one runs again after that, zero for never
		alarms map[string]raised  // what an operator hears then, or without that after the move
		waits  bool               // whether the email waits that an agent writes then
		mended func(m *movedName) // what lets it leave
	}{
		"and all is well": {later: func(m *movedName) { m.gone["node-b"] = true }, back: 3 * time.Minute},
		"and a receiver is slow": {back: 3 * time.Minute, later: func(m *movedName) {
			m.outside.hangs(m.outside.before, "slow.example")
			for range 5 { // The last of them is tried an hour after the first one.
				m.toDana("slow.example")
			}
			m.presence.fail.Store(true)
			m.fleetPasses(45 * time.Minute)
			m.presence.fail.Store(false)
			m.gone["node-b"] = true
		}},
		"whose port is taken from the first day": {lacks: emailPortTest, alarms: map[string]raised{notTaken: soon("as told")}},
		"that can't lock in what opens an email": {lacks: emailLockTest, waits: true, alarms: map[string]raised{notTaken: soon("as told"),
			notSent: {after: statelog.EmailLateAlarm, before: statelog.EmailLateAlarm + 5*time.Minute,
				says: `The mail server's name leads to "node-b", and not here`, never: mailOne.String()}}},
		"whose port is taken later": {later: func(m *movedName) { m.script["node-b"][emailPortTest].says(coord.MailNo) },
			alarms: map[string]raised{notTaken: soon("as told")}},
		"that is gone later": {later: func(m *movedName) { m.gone["node-b"] = true; m.servers[1].e.stopEmail() }, waits: true,
			alarms: map[string]raised{"node-a: email_not_taken": soon(left), notSent: soon(left)},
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
				if m.begins(); is.later != nil {
					m.fleetPasses(3 * time.Hour)
					m.silence("within three hours after the move")
					m.begins()
					is.later(m)
					if is.back > 0 { // It is started anew.
						m.fleetPasses(is.back)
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
				if well := len(is.alarms) == 0; !a.emailDoorOpen() || TakesEmail(a.mailStatus()) || TakesEmail(b.mailStatus()) != well {
					t.Errorf("an hour later node-a stands %+v and node-b %+v", a.mailStatus(), b.mailStatus())
				}
				if n := m.outside.has(words); (n == 0) != is.waits || n > 1 {
					t.Errorf("the email that an agent wrote after the move arrived %d times, and is to wait: %t", n, is.waits)
				}
				if n, counts := m.servers[0].waiting()[emailDeliveries]; counts != is.waits {
					t.Errorf("node-a counts what is to be sent: %t (%v), want that only while node-b sends none", counts, n)
				}
				if logged := m.servers[0].failing(); !strings.Contains(logged, left) {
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
