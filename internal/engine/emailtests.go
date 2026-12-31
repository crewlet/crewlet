package engine

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/words"
)

// THE TESTS OF A MAIL SERVER, AND SO ITS DOOR. Each test is asked every minute until all of them say
// yes, which opens the door, and then every hour; one marked so is asked every minute all the same, and so
// is one whose no holds back sending, until it says yes. A no shuts an open door only from a test that says
// so, and "can't tell" neither opens nor shuts. The answers go onto the node's status record, for the other
// nodes and for whoever asks why email isn't taken.
//
// THE TESTS OF THE WAY OUT HAVE NO SAY IN THE DOOR. They let agents' emails leave as the others let
// emails in: once all of them have said yes, until one says no. Whether a DNS server answers counts
// at each moment, and only its yes lets them leave, but through a relay ([emailTest.straight]).
//
// A SERVER THAT NOBODY MADE A MAIL SERVER is asked for its address and hardly anything else
// ([emailWhere]): each with the role `mail` could be one, and a node that lists no roles has it.

const (
	// emailAgain is how often a test is asked again while the door is open, but for one that
	// always is: what it looks at changes with somebody's work on it, not by itself.
	emailAgain = time.Hour

	// emailTestTime ends a test that hangs, so that it is asked again: half a minute past
	// what a model has for an answer ([decisionTimeout]), the slowest thing a test can ask.
	emailTestTime = decisionTimeout + 30*time.Second

	// emailAddressTest is the test whether `email.server_name` points to this server, which
	// decides whether the tests of [emailWhereChosen] are asked here.
	emailAddressTest = "address"
)

// emailServer is what this node's tests found, and so how its door stands.
type emailServer struct {
	mu sync.Mutex
	// found is each test's last answer, by its name.
	found map[string]emailFound
	// state is how the door stands, empty for one that never was anything but off, and
	// since since when.
	state coord.MailState
	since time.Time
	// works is whether this server works on the emails that were taken: once each test that says whether
	// that is safe has said yes under the settings of that moment, until one that shuts says no. THE OTHERS
	// KEEP NEW EMAIL OUT, as a port that won't open does, and are no reason to let an agent sleep or an
	// answer lie.
	works bool
	// proven is the way out for which every test that can hold back sending has said yes at one time,
	// since email went on or the name led here again. The zero one is none.
	proven emailLeavesBy
	// silent is since when no DNS server has answered this one, zero while one does, and answered when one did
	// last ([emailServer.heard]). led is where the mail server's name leads by the last one that said so
	// ([emailServer.leads]).
	silent, answered time.Time
	led              emailLed
}

// emailLeavesBy is what emails leave by: with another of these they need another entry, or reach
// somebody else, and what was proven says nothing any more.
type emailLeavesBy struct {
	domain, server config.DomainName
	sendsAs        string
	relay          config.EmailRelay
}

// leavesBy is by what the emails of c leave.
func leavesBy(c *Company) emailLeavesBy {
	e := c.Config.Email
	return emailLeavesBy{domain: e.Domain, server: e.ServerName, sendsAs: e.SendsAs(), relay: e.Relay}
}

// emailFound is what a test answered.
type emailFound struct {
	coord.MailTest
	// of is the settings it was asked under, since they are what most tests look at, and
	// asked when.
	of    *Company
	asked time.Time
}

// emailAsker is the worker that asks t, one for each test, so that none waits for another.
func (e *Engine) emailAsker(t emailTest) emailWorker {
	return emailWorker{name: "test " + t.name, need: emailNeedsOn,
		run: func(ctx, _ context.Context) error {
			if e.emailTestDue(t) {
				e.askEmailTest(ctx, t)
			}
			return nil
		},
		stop: e.forgetEmailTests}
}

// emailTestDue reports whether t is to be asked now: never asked under the settings this
// node runs, or not for as long as it may rest.
func (e *Engine) emailTestDue(t emailTest) bool {
	if t.where != emailWhereNode && !e.mailServer() {
		return false
	}
	s := &e.email.server
	s.mu.Lock()
	defer s.mu.Unlock()
	// WHERE NO PROCESS CAN BE LOCKED IN there is no email, whatever else is so: only that is said there.
	if t.where == emailWhereChosen && !e.emailTriesOn(t) &&
		(!s.chosen(e.emailTests(), e.Company()) || t.name != emailLockTest && e.emailOutside().locks() != nil) {
		return false
	}
	last, every := s.found[t.name], emailEvery
	// SENDING GOES ON within the minute after what held it back is seen to be mended, and what nobody could
	// tell for want of a DNS server is known in the minute in which one answers again.
	if s.state == coord.MailOpen && !t.always && (!t.sends || last.Answer == coord.MailYes) {
		every = emailAgain
	}
	// LESS HALF A MINUTE, since the ticks that ask come a minute apart but never exactly.
	return last.of != e.Company() || time.Since(last.asked) > every-emailEvery/2
}

// emailTriesOn is whether t is the lock's while something got past that, which stands until a trial shows that it
// holds. So it is tried wherever the name leads.
func (e *Engine) emailTriesOn(t emailTest) bool {
	return t.name == emailLockTest && e.email.told.pastLock() != ""
}

// askEmailTest asks t and has the door follow its answer.
func (e *Engine) askEmailTest(ctx context.Context, t emailTest) {
	c, now := e.Company(), time.Now()
	asking, done := context.WithTimeout(ctx, cmp.Or(t.within, emailTestTime))
	defer done()
	got := coord.MailTest{Said: "The test itself broke off; the server's log says where."}
	_ = e.emailStep(asking, "test "+t.name, func(ctx context.Context) error { got = t.run(ctx); return nil })
	got.Name, got.Asked = t.name, emailAskedAt(now)
	if !got.Answer.Valid() {
		got.Answer = coord.MailCantTell
	}
	if ctx.Err() != nil {
		return // Email went off meanwhile, and nobody asks any more.
	}
	var was emailFound
	e.judgeEmailDoor(ctx, func(s *emailServer) coord.MailState {
		was = s.found[t.name]
		return e.noteEmailTest(ctx, s, t, emailFound{MailTest: got, of: c, asked: now})
	})
	if (t.name == emailAddressTest || t.name == emailNamesTest) && (was.of != c || was.Answer != got.Answer) {
		e.kickEmail() // for the tests and the emails that waited for it
	}
}

// emailAskedAt is at as a test's answer carries it ([coord.MailTest.Asked]).
func emailAskedAt(at time.Time) time.Time { return at.UTC().Truncate(time.Second) }

// foundEmailTest puts what came up at work in the place of the last answer of the test called name,
// and has the door follow it at once. The test is asked again in its time. ONE THAT HAS NO ANSWER GETS
// NONE: nobody asks it here any more, or it is just being asked.
func (e *Engine) foundEmailTest(ctx context.Context, name string, got coord.MailTest) {
	got.Name, got.Asked = name, emailAskedAt(time.Now())
	tests := e.emailTests()
	at := slices.IndexFunc(tests, func(t emailTest) bool { return t.name == name })
	e.judgeEmailDoor(ctx, func(s *emailServer) coord.MailState {
		last, answered := s.found[name]
		if at < 0 || !answered {
			return s.state
		}
		last.MailTest = got
		return e.noteEmailTest(ctx, s, tests[at], last)
	})
}

// noteEmailTest keeps what t found, and is how the door stands with it.
func (e *Engine) noteEmailTest(ctx context.Context, s *emailServer, t emailTest, got emailFound) coord.MailState {
	if was := s.found[t.name].Answer; was != got.Answer {
		log.InfoContext(ctx, "email_test_answered", "test", t.name, "answer", string(got.Answer), "was", string(was))
	}
	s.found[t.name] = got
	// UNDER THE SETTINGS THE NODE RUNS NOW, which can be others than t was asked under.
	tests, c := e.emailTests(), e.Company()
	s.leaveOut(tests, c, e.emailTriesOn)
	if way := leavesBy(c); s.allYes(tests, c, func(t emailTest) bool { return t.holds(way) }) {
		s.proven = way
	}
	if !e.mailServer() {
		return coord.MailOff
	}
	// goes is what goes on, or begins: with a yes of each test that counts, until one of them that
	// shuts says no.
	goes := func(on bool, counts func(emailTest) bool) bool {
		ends := counts(t) && t.shuts && got.Answer == coord.MailNo
		return s.allYes(tests, c, counts) || on && !ends
	}
	s.works = goes(s.works, func(t emailTest) bool { return t.safe })
	if goes(s.state == coord.MailOpen, func(t emailTest) bool { return !t.out }) {
		return coord.MailOpen
	}
	return coord.MailShut
}

// chosen reports whether the tests of [emailWhereChosen] are asked here under the settings of
// c: once the test of the address has answered and not with a no, or where the door is open,
// since a name that led here may come back.
func (s *emailServer) chosen(tests []emailTest, c *Company) bool {
	if s.state == coord.MailOpen || !slices.ContainsFunc(tests, func(t emailTest) bool { return t.name == emailAddressTest }) {
		return true
	}
	address, asked := s.found[emailAddressTest]
	return asked && address.of == c && address.Answer != coord.MailNo
}

// leaveOut drops the answers to tests that are asked here no more, and what went by them, but for those that go
// on. Nobody keeps them true, and they would count again once the name leads here.
func (s *emailServer) leaveOut(tests []emailTest, c *Company, on func(emailTest) bool) {
	if s.found[emailAddressTest].Answer != coord.MailNo || s.chosen(tests, c) {
		return
	}
	s.proven, s.works, s.silent = emailLeavesBy{}, false, time.Time{}
	for _, t := range tests {
		if t.where == emailWhereChosen && !on(t) {
			delete(s.found, t.name)
		}
	}
}

// allYes reports whether each of tests that counts said yes under the settings of c.
func (s *emailServer) allYes(tests []emailTest, c *Company, counts func(emailTest) bool) bool {
	return !slices.ContainsFunc(tests, func(t emailTest) bool {
		f, asked := s.found[t.name]
		return counts(t) && (!asked || f.of != c || f.Answer != coord.MailYes)
	})
}

// forgetEmailTests drops what every test found, once email is off: the door is shut from then on,
// and email that is on again asks every test first. WHOEVER HEARS OF IT FIRST DROPS THEM ALL, since
// each worker hears of it in its own time: email that is on again by then would open the port on what
// a test found before, shut it as that test's worker hears, and open it once more.
func (e *Engine) forgetEmailTests(ctx context.Context) {
	e.judgeEmailDoor(ctx, func(s *emailServer) coord.MailState {
		clear(s.found)
		s.proven, s.works, s.silent, s.led = emailLeavesBy{}, false, time.Time{}, emailLed{}
		return coord.MailOff
	})
	e.kickEmail() // for a test that was asked already since email is on again
}

// judgeEmailDoor has judge take note of what was found and say how the door stands. Whoever
// has to know that it moved, or that the loop is to begin or end, is told at once: the log, this
// node's status record, which whoever stopped email looks at next, and the workers that go by it.
func (e *Engine) judgeEmailDoor(ctx context.Context, judge func(s *emailServer) coord.MailState) {
	s := &e.email.server
	s.mu.Lock()
	if s.found == nil {
		s.found = map[string]emailFound{}
	}
	was, worked := s.state, s.works
	state := judge(s)
	works := s.works
	moved := was != state && (was != "" || state != coord.MailOff)
	if moved {
		s.state, s.since = state, e.now().UTC()
		e.gaugeEmailDoor(state)
	}
	s.mu.Unlock()
	if moved {
		log.InfoContext(ctx, "email_door_moved", "state", string(state), "was", string(was))
	}
	if works != worked {
		log.InfoContext(ctx, "email_work_moved", "works", works)
	}
	if moved || works != worked {
		e.statusRowsMoved()
	}
	if works != worked || moved && (was == coord.MailOpen || state == coord.MailOpen) {
		e.kickEmail()
	}
}

// gaugeEmailDoor has the metrics say how the door stands, and nothing of a node that has none.
func (e *Engine) gaugeEmailDoor(state coord.MailState) {
	switch state {
	case coord.MailOpen:
		e.metrics.Set(metrics.EmailDoorOpen, 1, nil)
	case coord.MailShut:
		e.metrics.Set(metrics.EmailDoorOpen, 0, nil)
	case coord.MailOff:
		e.metrics.Unset(metrics.EmailDoorOpen, nil)
	}
}

// emailDoorOpen reports whether this node's door is open. Whether it takes email there is [TakesEmail]'s.
func (e *Engine) emailDoorOpen() bool {
	e.email.server.mu.Lock()
	defer e.email.server.mu.Unlock()
	return e.email.server.state == coord.MailOpen
}

// emailWaitsOnModels reports whether nothing but the tests of the two models could keep this node's door shut: a
// server that has just started, whose first question to one of them came to nothing, turns every email away until
// it has asked again.
func (e *Engine) emailWaitsOnModels() bool {
	s := &e.email.server
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == coord.MailOpen || s.allYes(e.emailTests(), e.Company(), func(t emailTest) bool {
		return !t.out && t.name != emailModelTest && t.name != emailSecondModelTest
	})
}

// emailWorks reports whether this node works on the emails that were taken, behind a shut door too.
func (e *Engine) emailWorks() bool {
	e.email.server.mu.Lock()
	defer e.email.server.mu.Unlock()
	return e.email.server.works
}

// emailModelHeld is the test of the first model as long as it lets no email of ours be checked: while it says
// no, and until it has answered under the settings of now. Nil while it does neither. AN EMAIL THAT A MODEL
// WORKS ON AND SAYS NOTHING ABOUT GOES NO FURTHER after three checks, so a model that nobody knows to answer
// would end every one that waits.
func (e *Engine) emailModelHeld() *coord.MailTest {
	s := &e.email.server
	s.mu.Lock()
	defer s.mu.Unlock()
	switch last, asked := s.found[emailModelTest]; {
	case !slices.ContainsFunc(e.emailTests(), func(t emailTest) bool { return t.name == emailModelTest }):
	case !asked || last.of != e.Company():
		return emailUnanswered(emailModelTest)
	case last.Answer == coord.MailNo:
		return &last.MailTest
	}
	return nil
}

// emailUnanswered is what stands for a test that has no answer yet.
func emailUnanswered(name string) *coord.MailTest {
	return &coord.MailTest{Name: name, Answer: coord.MailCantTell, Said: "This server's test `" + name + "` hasn't answered yet."}
}

// emailSendingHeld is the first test but these that holds back what agents send from this node, nil while
// none does.
func (e *Engine) emailSendingHeld(but ...string) *coord.MailTest {
	tests := slices.DeleteFunc(slices.Clone(e.emailTests()), func(t emailTest) bool { return slices.Contains(but, t.name) })
	s := &e.email.server
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.holding(tests, leavesBy(e.Company()))
}

// holds is whether t can hold back what leaves by way.
func (t emailTest) holds(way emailLeavesBy) bool { return t.sends && (!t.straight || !way.relay.On()) }

// holding is the first of tests that holds back what leaves by way, as it was last asked: one that says
// no, and until all of them have once said yes also one that can't tell or hasn't answered. After that
// "can't tell" holds nothing back, but for what each try asks itself ([emailTest.straight]). WHAT WAS SAID
// OF ANOTHER WAY OUT counts for nothing.
func (s *emailServer) holding(tests []emailTest, way emailLeavesBy) *coord.MailTest {
	var unsaid *coord.MailTest
	for _, t := range tests {
		last, asked := s.found[t.name]
		if asked && leavesBy(last.of) != way {
			last, asked = emailFound{}, false
		}
		switch {
		case !t.holds(way) || last.Answer == coord.MailYes:
		case last.Answer == coord.MailNo:
			return &last.MailTest
		case s.proven == way && !t.straight || unsaid != nil:
		case asked:
			unsaid = &last.MailTest
		default:
			unsaid = emailUnanswered(t.name)
		}
	}
	return unsaid
}

// mailStatus is this node's part in email as its status record carries it, which every
// node says, also of a company without email ([coord.MailStatus]).
//
// WHO FILLS THIS SERVER STANDS WHERE `room` DOES, and as it is now: what a test found stands until it is
// asked again, and nobody is turned away any more by those who left meanwhile.
func (e *Engine) mailStatus() *coord.MailStatus {
	out := e.mailTested()
	if full := e.emailFull(); full != nil && full.For >= emailFullCounts {
		for i, t := range out.Tests {
			if t.Name == emailRoomTest && t.Answer != coord.MailNo {
				out.Tests[i].Answer, out.Tests[i].Said = coord.MailNo, filledBy(full)
			}
		}
	}
	return out
}

// mailTested is the same by what this server's tests found, whoever is at its door.
func (e *Engine) mailTested() *coord.MailStatus {
	out := &coord.MailStatus{Carries: emailCarries(), State: coord.MailOff, Address: e.emailSendsFrom()}
	s := &e.email.server
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != "" {
		out.State, out.Since = s.state, s.since
	}
	// THE LOOP COMES FIRST: only while it runs does a step of an email run here ([emailNeedsSafe]).
	out.Works = s.works
	out.Sends = s.works && s.holding(e.emailTests(), leavesBy(e.Company())) == nil
	for _, t := range e.emailTests() {
		if f, asked := s.found[t.name]; asked {
			out.Tests = append(out.Tests, f.MailTest)
		}
	}
	return out
}

// testEmailBuilds is the test `builds`: whether every live node runs a Crewlet that can take
// on the work an email starts, which may reach any of them ([coord.MailStatus.Carries]).
//
// THREE KINDS OF NODE, not two. One whose record has no part in email, or carries nothing,
// is too old, and that is a no. One that is live and whose record isn't there says nothing
// yet, as each does for a moment at its start: that is no answer, or every restart of a
// node would shut every door.
func (e *Engine) testEmailBuilds(ctx context.Context) coord.MailTest {
	leases, said, err := e.liveStatuses(ctx, coord.NodeStatusRead{Mail: true})
	if err != nil {
		return coord.MailTest{Answer: coord.MailCantTell,
			Said: "The coordination store doesn't answer, so nobody can say what the other servers run."}
	}
	var old, silent []string
	for _, lease := range leases {
		node, ok := coord.NodeID(lease.Resource)
		if !ok || node == e.selfNode() {
			continue
		}
		switch r, there := said[node]; {
		case !there:
			silent = append(silent, node)
		case r.Mail == nil || r.Mail.Carries < 1:
			old = append(old, node)
		}
	}
	switch {
	case len(old) > 0:
		return coord.MailTest{Answer: coord.MailNo, Said: "The Crewlet on " + words.And(old) + " can't take on the " +
			"work an email starts, which may reach any server: upgrade Crewlet there."}
	case len(silent) > 0:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Nothing is heard yet from " + words.And(silent) +
			" about which Crewlet runs there. A server says it soon after its start."}
	}
	return coord.MailTest{Answer: coord.MailYes,
		Said: "Every server runs a Crewlet that can take on the work an email starts."}
}

// testEmailSettings is the test `settings`: whether this server takes on work ([Engine.admits]). One that
// couldn't take on the newest settings, while another one runs them, leaves its work to the others, and an
// email that comes or goes by settings which the company has replaced can't be taken back.
func (e *Engine) testEmailSettings(context.Context) coord.MailTest {
	if !e.admits() {
		return refuses("This server couldn't take on the company's newest settings, which another one runs, so it takes on no work. " +
			"The dashboard says what kept it from them, under Settings, Nodes. Email goes on here once it runs them.")
	}
	return coord.MailTest{Answer: coord.MailYes, Said: "No other server runs newer settings that this one couldn't take on."}
}
