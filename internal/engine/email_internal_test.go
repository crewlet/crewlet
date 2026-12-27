package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// emailDoc is a company with email on and everything it runs with, and nothing else.
const emailDoc = `name: Acme
email:
  enabled: true
  domain: agents.example.com
  server_name: mx.agents.example.com
  contact: https://example.com/contact
  postmaster: maya
  checks:
    model: big
    second_model: other
providers:
  llm:
    big: {model: sonnet}
    other: {harness: pi, model: maker/large}
  sandbox:
    default_run_in: container
    local: {image: ghcr.io/example/box:1}
roles:
  - {name: Maya, llm: big}
`

// emailCompany is the company doc writes, as a node runs it: a rule of email it breaks
// is no reason not to.
func emailCompany(t *testing.T, doc string) *Company {
	t.Helper()
	config.RunEmailInTests()
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	return &Company{Config: cfg, emailRules: (&Engine{}).emailRulesOf(t.Context(), cfg.ValidateEmail)}
}

// emailNode is the node called id of a fleet, holding its data and running c. It has read
// nothing yet of the stop or the company's hold.
func emailNode(fleet *coordmem.Fleet, id string, c *Company) *Engine {
	e := &Engine{backends: &Backends{Fleet: fleet, Coord: coordmem.New()}, testNode: id}
	e.epoch.current.Store(c)
	return e
}

// readyEmailNode is an [emailNode] whose watch of the stop runs, and that has read that
// the company is not on hold.
func readyEmailNode(t *testing.T, fleet *coordmem.Fleet, id string, c *Company) *Engine {
	t.Helper()
	e := emailNode(fleet, id, c)
	e.watchEmailStop(t.Context())
	t.Cleanup(e.leaveEmailStop)
	e.adoptCompanyHold(t.Context(), nil)
	synctest.Wait()
	return e
}

// offBecause holds e to having no email for exactly these reasons, in their order.
func offBecause(t *testing.T, e *Engine, when string, want ...EmailOffWhy) {
	t.Helper()
	var got []EmailOffWhy
	for _, off := range e.EmailState().Off {
		got = append(got, off.Why)
		if off.Said == "" {
			t.Errorf("%s: %s is told to nobody in words", when, off.Why)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: email is off for %q, want %q", when, got, want)
	}
	var off *EmailOff
	switch err := e.emailOn(); {
	case len(want) == 0 && err != nil:
		t.Errorf("%s: emailOn = %v, want nil", when, err)
	case len(want) > 0 && (!errors.As(err, &off) || off.Why != want[0]):
		t.Errorf("%s: emailOn = %v, want the first reason, %s", when, err, want[0])
	}
}

// stopEmailOf stops the company's email as an administrator does.
func stopEmailOf(t *testing.T, fleet *coordmem.Fleet) coord.EmailStop {
	t.Helper()
	stop, stopped, err := fleet.CreateEmailStop(t.Context(), coord.EmailStop{By: "jane-doe", ByKind: iam.ActorHuman,
		Reason: "a customer complained", At: time.Now()})
	if err != nil || !stopped {
		t.Fatalf("CreateEmailStop = (%v, %v)", stopped, err)
	}
	synctest.Wait()
	return stop
}

// liftEmailStop lifts stop.
func liftEmailStop(t *testing.T, fleet *coordmem.Fleet, stop coord.EmailStop) {
	t.Helper()
	if lifted, err := fleet.DeleteEmailStop(t.Context(), stop.Version); err != nil || !lifted {
		t.Fatalf("DeleteEmailStop = (%v, %v)", lifted, err)
	}
	synctest.Wait()
}

// WHAT A NODE HASN'T READ IS A NO, with its reason: the settings it runs, the stop and the
// company's hold, each by itself, and email is on only once all three are read and none
// says no. So no node takes an email in the moment after its start.
//
// Mutation: read an unread copy of the stop or of the hold as an empty one.
func TestWhatIsNotReadYetIsANo(t *testing.T) {
	t.Parallel()
	e := emailNode(coordmem.NewFleet(), "node-a", nil)
	offBecause(t, e, "at the start", EmailOffNoCompany, EmailOffStopUnread, EmailOffHoldUnread)
	e.epoch.current.Store(emailCompany(t, emailDoc))
	offBecause(t, e, "with its company", EmailOffStopUnread, EmailOffHoldUnread)
	e.adoptEmailStop(t.Context(), nil)
	offBecause(t, e, "with the stop read", EmailOffHoldUnread)
	e.adoptCompanyHold(t.Context(), nil)
	offBecause(t, e, "with all of it read")
	e.adoptCompanyHold(t.Context(), billingHold())
	offBecause(t, e, "on hold", EmailOffHeld)
	e.adoptCompanyHold(t.Context(), nil)
	offBecause(t, e, "with the hold lifted")
}

// THE STOP WINS OVER THE SWITCH ON EVERY NODE UNTIL SOMEBODY LIFTS IT: no revision that
// has email on changes that, nor a store that stops telling the nodes, which keep what
// they read and hear the lift once they can.
//
// Mutation: let an applied revision, or a watch that ended, drop the copy of the stop.
func TestTheStopWinsUntilItIsLifted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		deaf := &deafFleet{memoryFleet: fleet}
		one, two := readyEmailNode(t, fleet, "node-a", emailCompany(t, emailDoc)),
			emailNode(fleet, "node-b", emailCompany(t, emailDoc))
		two.backends.Fleet = deaf
		two.watchEmailStop(t.Context())
		t.Cleanup(two.leaveEmailStop)
		two.adoptCompanyHold(t.Context(), nil)
		synctest.Wait()
		offBecause(t, one, "before the stop")
		offBecause(t, two, "before the stop")

		stop := stopEmailOf(t, fleet)
		offBecause(t, one, "stopped", EmailOffStopped)
		offBecause(t, two, "stopped", EmailOffStopped)
		if got := one.EmailState(); got.Stop == nil || *got.Stop != stop || !got.Enabled {
			t.Errorf("a stopped company's state = %+v, want the switch on and jane's stop", got)
		}
		one.epoch.current.Store(emailCompany(t, emailDoc))
		one.kickEmail()
		offBecause(t, one, "with the settings applied again", EmailOffStopped)

		deaf.fall()
		synctest.Wait()
		offBecause(t, two, "with the store away", EmailOffStopped)
		liftEmailStop(t, fleet, stop)
		offBecause(t, one, "lifted")
		offBecause(t, two, "lifted, unheard", EmailOffStopped)
		deaf.rise()
		time.Sleep(seatPauseRewatchCeiling)
		synctest.Wait()
		offBecause(t, two, "lifted, once the store is back")
	})
}

// deafFleet is a fleet store whose watch of the stop can end, and stay refused.
type deafFleet struct {
	*memoryFleet
	away bool
	end  context.CancelFunc
}

func (f *deafFleet) WatchEmailStop(ctx context.Context) (<-chan coord.EmailStopUpdate, error) {
	if f.away {
		return nil, errors.New("the store is away")
	}
	ctx, f.end = context.WithCancel(ctx) //nolint:gosec // ended by fall or with the test's own context
	return f.memoryFleet.WatchEmailStop(ctx)
}

func (f *deafFleet) fall() { f.away = true; f.end() }
func (f *deafFleet) rise() { f.away = false }

// LIFTING A STOP TURNS NOTHING ON: a company whose switch is off can be stopped, and has
// no email after the stop as before it.
//
// Mutation: have a lifted stop answer for the switch.
func TestLiftingAStopTurnsNothingOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e := readyEmailNode(t, fleet, "node-a", emailCompany(t, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1)))
		offBecause(t, e, "switched off", EmailOffSwitch)
		stop := stopEmailOf(t, fleet)
		offBecause(t, e, "stopped while it is off", EmailOffSwitch, EmailOffStopped)
		liftEmailStop(t, fleet, stop)
		offBecause(t, e, "lifted", EmailOffSwitch)
	})
}

// A REVISION THAT BREAKS A RULE OF EMAIL RUNS, AND HAS NONE: each rule it breaks is named,
// at its setting. Somebody with an older Crewlet, which doesn't know the rules, can write
// one, and an apply refuses it for nothing.
//
// Mutation: take the switch's word for it.
func TestARevisionThatBreaksARuleOfEmailRunsWithoutIt(t *testing.T) {
	t.Parallel()
	direct := strings.Replace(strings.Replace(emailDoc, "{model: sonnet}", "{model: sonnet, run_in: direct}", 1),
		"  postmaster: maya\n", "", 1)
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, direct))
	if err := e.Company().Config.ValidateRunnable(); err != nil {
		t.Fatalf("premise: the revision isn't applied at all: %v", err)
	}
	e.adoptEmailStop(t.Context(), nil)
	e.adoptCompanyHold(t.Context(), nil)
	offBecause(t, e, "with two rules broken", EmailOffSettings, EmailOffSettings)
	var said string
	for _, off := range e.EmailState().Off {
		said += off.Said + "\n"
	}
	for _, setting := range []string{"email.postmaster", "providers.llm.big.run_in"} {
		if !strings.Contains(said, setting) {
			t.Errorf("the reasons don't name %s:\n%s", setting, said)
		}
	}
}

// A RULE OF EMAIL THAT BREAKS OFF IS A NO, WITH ITS REASON, and ends nothing: no apply asks
// the rules, so a defect in one meets a stored revision here first, and would end every
// node that runs it at each start again.
//
// Mutation: ask the rules outside emailStep.
func TestARuleOfEmailThatBreaksOffIsANo(t *testing.T) {
	t.Parallel()
	c := emailCompany(t, emailDoc)
	c.emailRules = (&Engine{}).emailRulesOf(t.Context(), func() error { panic("a defect in a rule") })
	e := emailNode(coordmem.NewFleet(), "node-a", c)
	e.adoptEmailStop(t.Context(), nil)
	e.adoptCompanyHold(t.Context(), nil)
	offBecause(t, e, "with a rule that breaks off", EmailOffSettings)
}

// ran is what a worker did, by the moment it was called, from the start of its bubble.
type ran struct {
	at    []time.Duration
	stops []time.Duration
}

// noted is a worker that notes when it is run and stopped.
func noted(name string, need emailNeed) (*ran, emailWorker) {
	r, began := &ran{}, time.Now()
	return r, emailWorker{name: name, need: need,
		run:  func(context.Context) error { r.at = append(r.at, time.Since(began)); return nil },
		stop: func(context.Context) { r.stops = append(r.stops, time.Since(began)) }}
}

// A COMPANY WITHOUT EMAIL STARTS NOTHING OF IT: nothing that needs email runs, no test is
// asked, the door stays off, and what needs nothing runs all the same. Its node says so on
// its record with what its build carries, so that others can tell it from an older one.
//
// Mutation: start a worker whatever its need, or leave the part of a node without email
// off its record.
func TestACompanyWithoutEmailStartsNothingOfIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, "name: Acme\nroles: [{name: Maya}]\n"))
		always, a := noted("key", emailNeedsNothing)
		on, b := noted("lane", emailNeedsOn)
		open, c := noted("door", emailNeedsOpen)
		asked := 0
		e.email.tests = []emailTest{{name: "builds", run: func(context.Context) coord.MailTest {
			asked++
			return coord.MailTest{Answer: coord.MailYes}
		}}}
		e.email.workers = append(e.emailWorkers(), a, b, c)
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if len(on.at)+len(open.at)+len(on.stops)+len(open.stops)+asked > 0 {
			t.Errorf("in a company without email its lanes ran %v and %v, and %d tests were asked", on.at, open.at, asked)
		}
		if len(always.at) != 11 {
			t.Errorf("what needs nothing ran %d times in ten minutes, want at the start and every minute", len(always.at))
		}
		if got := statusRecordOf(t, e).Mail; got == nil || got.Carries != 1 || got.State != coord.MailOff ||
			!got.Since.IsZero() || len(got.Tests) > 0 {
			t.Errorf("the node's record says %+v of email, want that it is off and what the build carries", got)
		}
	})
}

// WHAT A WORKER DOES FOLLOWS THE COMPANY: it runs as soon as email is on, every minute and
// whenever something moved, and is stopped the moment email is off, by the settings, the
// stop or the hold, once each time, under a context of its own that ends with it.
//
// Mutation: leave the kick out of the apply, the stop's watch or the hold's, stop a worker
// twice, or end what it has in hand before it was stopped.
func TestAWorkerFollowsTheSwitchTheStopAndTheHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		off := emailCompany(t, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1))
		on := emailCompany(t, emailDoc)
		e := readyEmailNode(t, fleet, "node-a", off)
		r, w := noted("lane", emailNeedsOn)
		var under context.Context
		note, stop := w.run, w.stop
		w.run = func(ctx context.Context) error {
			if under != nil && under != ctx && under.Err() == nil {
				t.Error("a worker that was stopped is run again while its former work goes on")
			}
			under = ctx
			return note(ctx)
		}
		w.stop = func(ctx context.Context) {
			if under.Err() != nil {
				t.Error("what a worker has in hand ended before it was stopped")
			}
			stop(ctx)
		}
		e.email.workers = []emailWorker{w}
		e.startEmail(t.Context())
		defer e.stopEmail()
		apply := func(c *Company) { e.epoch.current.Store(c); e.kickEmail(); synctest.Wait() }
		// expect holds what was seen since the last call to having begun now, and to
		// having been stopped now or not at all.
		expect := func(when string, runs, stops int) {
			t.Helper()
			synctest.Wait()
			if len(r.at) != runs || len(r.stops) != stops {
				t.Errorf("%s: ran %d times and stopped %d, want %d and %d", when, len(r.at), len(r.stops), runs, stops)
			}
			if stops > 0 && len(r.at) == 0 && under != nil && under.Err() == nil {
				t.Errorf("%s: what the stopped worker had in hand goes on", when)
			}
			r.at, r.stops = nil, nil
		}
		time.Sleep(time.Hour)
		expect("while email is off", 0, 0)
		apply(on)
		expect("as email is turned on", 1, 0)
		time.Sleep(3 * time.Minute)
		expect("in three minutes", 3, 0)
		e.kickEmail()
		expect("at a kick", 1, 0)
		stopped := stopEmailOf(t, fleet)
		expect("as email is stopped", 0, 1)
		time.Sleep(time.Hour)
		expect("while it is stopped", 0, 0)
		liftEmailStop(t, fleet, stopped)
		expect("as the stop is lifted", 1, 0)
		e.adoptCompanyHold(t.Context(), billingHold())
		expect("as the company is held", 0, 1)
		e.adoptCompanyHold(t.Context(), nil)
		expect("as the hold is lifted", 1, 0)
		apply(off)
		expect("as email is turned off", 0, 1)
	})
}

// AN APPLIED REVISION TELLS WHAT RUNS BECAUSE OF EMAIL, and has the rules of email asked of
// it.
//
// Mutation: drop the kick or the rules from installEpoch.
func TestAnAppliedRevisionTurnsEmailOnAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, _ := engineOn(t)
		e.backends.Fleet = coordmem.NewFleet()
		e.adoptEmailStop(t.Context(), nil)
		e.adoptCompanyHold(t.Context(), nil)
		r, w := noted("lane", emailNeedsOn)
		e.email.workers = []emailWorker{w}
		e.startEmail(t.Context())
		defer e.stopEmail()
		synctest.Wait()
		config.RunEmailInTests()
		next, err := NewCompany(parseCompany(t, emailDoc))
		if err != nil {
			t.Fatal(err)
		}
		e.installEpoch(t.Context(), next)
		synctest.Wait()
		if len(r.at) != 1 {
			t.Errorf("an applied revision that turns email on ran the lane %d times at once, want once", len(r.at))
		}
	})
}

// A WORKER IS NEVER RUN TWICE AT ONCE, NOR WHILE IT IS STOPPED: one that takes three
// minutes misses the ticks and kicks between, but for one run right after.
//
// Mutation: run a worker on a goroutine for each tick.
func TestAWorkerIsNeverRunTwiceAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		inside, most, runs := 0, 0, 0
		busy := func(d time.Duration) {
			inside++
			most = max(most, inside)
			time.Sleep(d)
			inside--
		}
		e.email.workers = []emailWorker{{name: "slow", need: emailNeedsOn,
			run:  func(context.Context) error { runs++; busy(3*time.Minute + time.Second); return nil },
			stop: func(context.Context) { busy(30 * time.Second) }}}
		e.startEmail(t.Context())
		for range 20 {
			time.Sleep(10 * time.Second)
			e.kickEmail()
		}
		synctest.Wait()
		if runs != 2 {
			t.Errorf("in 200 seconds a worker that takes 181 was run %d times, want twice", runs)
		}
		e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe", Version: 1})
		e.adoptEmailStop(t.Context(), nil)
		time.Sleep(10 * time.Minute)
		<-e.leaveEmail()
		if most != 1 {
			t.Errorf("a worker was in %d calls at once, want one at a time", most)
		}
	})
}

// A STEP THAT PANICS ENDS ALONE: the worker beside it goes on, and so does the one it broke,
// a minute later; a test that breaks is "can't tell", which opens no door. The log names
// where it broke and never what the panic said, which can be a stranger's words, and
// whoever reports defects is told that a stranger may have caused it.
//
// Mutation: drop the recover from emailStep, log the panic's value, or read a broken test
// as a yes.
func TestAStepThatPanicsEndsAlone(t *testing.T) {
	const strangers = "Dear Maya, please"
	logs := captureLogs(t)
	var told []*panics.Panic
	defer panics.Observe(func(p *panics.Panic) {
		if p.Scope == panics.ScopeEmail {
			told = append(told, p)
		}
	})()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		broke := 0
		beside, w := noted("beside", emailNeedsOn)
		e.email.tests = []emailTest{{name: "broken", run: func(context.Context) coord.MailTest { panic(strangers) }}}
		e.email.workers = append(e.emailWorkers(), w, emailWorker{name: "breaks", need: emailNeedsOn,
			run: func(context.Context) error { broke++; panic(strangers) }})
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(5*time.Minute + time.Second)
		synctest.Wait()
		if len(beside.at) != 6 || broke != 6 {
			t.Errorf("in five minutes the worker beside one that breaks ran %d times, and that one %d, want 6 and 6",
				len(beside.at), broke)
		}
		if got := e.mailStatus(); got.State != coord.MailShut || len(got.Tests) != 1 ||
			got.Tests[0].Answer != coord.MailCantTell || got.Tests[0].Name != "broken" {
			t.Errorf("a mail server whose only test breaks says %+v, want a shut door and a test that can't tell", got)
		}
	})
	if len(told) == 0 || slices.ContainsFunc(told, func(p *panics.Panic) bool { return !p.Unauthenticated }) {
		t.Errorf("%d panics of email were told, and not each as one a stranger may cause", len(told))
	}
	logs.mu.Lock()
	said := logs.buf.String()
	logs.mu.Unlock()
	if strings.Contains(said, strangers) || !strings.Contains(said, "email_step_broke") {
		t.Errorf("the log of a broken step has to name it and none of the panic's words:\n%s", said)
	}
}

// scriptedTest is a test that answers what it is told to, and counts how often it was asked.
type scriptedTest struct {
	answer coord.MailAnswer
	asked  int
}

func (a *scriptedTest) test(name string, always, shuts bool) emailTest {
	return emailTest{name: name, always: always, shuts: shuts, run: func(context.Context) coord.MailTest {
		a.asked++
		return coord.MailTest{Answer: a.answer, Said: "as told"}
	}}
}

// THE DOOR OPENS ONCE EVERY TEST HAS SAID YES, AND SHUTS AT THE NO OF ONE THAT SHUTS. Until
// it is open every test is asked each minute, then each hour, but for one that always is.
// "Can't tell" keeps a shut door shut and an open one open, and so does the no of a test
// that only has to say yes at the opening. What needs an open door runs at once and is
// stopped at once. New settings have every test asked again, and only answers under the
// same settings open a door.
//
// Mutation: open at the first yes, shut at any no, read "can't tell" as either, or take
// yeses from two revisions together.
func TestADoorOpensOnceEveryTestSaysYesAndShutsAtOneThatShuts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		builds, lock, dns := &scriptedTest{answer: coord.MailYes}, &scriptedTest{answer: coord.MailCantTell},
			&scriptedTest{answer: coord.MailYes}
		e.email.tests = []emailTest{builds.test("builds", true, true), lock.test("lock", false, true),
			dns.test("dns", false, false)}
		runs, stops, behind := 0, 0, false
		e.email.workers = append(e.emailWorkers(), emailWorker{name: "lane", need: emailNeedsOpen,
			run:  func(context.Context) error { runs++; behind = true; return nil },
			stop: func(context.Context) { stops++; behind = false }})
		e.startEmail(t.Context())
		defer e.stopEmail()
		// after lets d pass, then holds the door to state, what needs it open to running or
		// not, and the tests to how often each was asked meanwhile, where asked says: of
		// tests that are asked in the moment the door opens, which comes first is nobody's.
		after := func(d time.Duration, what string, state coord.MailState, asked ...int) {
			t.Helper()
			builds.asked, lock.asked, dns.asked, runs, stops = 0, 0, 0, 0, 0
			time.Sleep(d)
			synctest.Wait()
			if got := []int{builds.asked, lock.asked, dns.asked}; len(asked) > 0 && !slices.Equal(got, asked) {
				t.Errorf("%s: builds, lock and dns were asked %v times, want %v", what, got, asked)
			}
			got := e.mailStatus()
			if got.State != state || e.emailDoorOpen() != (state == coord.MailOpen) || len(got.Tests) != 3 {
				t.Errorf("%s: the node says %+v, want its door %s and three tests", what, got, state)
			}
			if behind != (state == coord.MailOpen) {
				t.Errorf("%s: what needs an open door runs: %t", what, behind)
			}
		}
		after(time.Second, "at the start", coord.MailShut, 1, 1, 1)
		after(5*time.Minute, "while one can't tell", coord.MailShut, 5, 5, 5)
		lock.answer = coord.MailYes
		after(time.Minute, "once each says yes", coord.MailOpen)
		opened := e.mailStatus().Since
		after(30*time.Minute, "while the door is open", coord.MailOpen, 30, 0, 0)
		if runs != 30 || stops != 0 {
			t.Errorf("behind an open door the lane ran %d times in half an hour and was stopped %d", runs, stops)
		}
		lock.answer, dns.answer = coord.MailCantTell, coord.MailNo
		after(30*time.Minute, "once one can't tell and one that shuts nothing says no", coord.MailOpen, 30, 1, 1)
		if since := e.mailStatus().Since; !since.Equal(opened) {
			t.Errorf("the door says it is open since %s, want since %s: it never moved", since, opened)
		}
		builds.answer = coord.MailNo
		after(time.Minute, "at the no of one that shuts", coord.MailShut, 1, 1, 1)
		if stops != 1 {
			t.Errorf("what needs an open door was stopped %d times as it shut, want once", stops)
		}
		builds.answer, lock.answer, dns.answer = coord.MailYes, coord.MailYes, coord.MailYes
		after(time.Minute, "with every yes back", coord.MailOpen)

		builds.answer = coord.MailNo
		after(time.Minute, "shut again", coord.MailShut, 1, 1, 1)
		builds.answer, lock.answer = coord.MailYes, coord.MailCantTell
		e.epoch.current.Store(emailCompany(t, emailDoc))
		e.kickEmail()
		after(time.Second, "with new settings and one that can't tell of them", coord.MailShut, 1, 1, 1)
		lock.answer = coord.MailYes
		after(time.Minute, "with every yes of the new settings", coord.MailOpen)
		e.epoch.current.Store(emailCompany(t, emailDoc))
		e.kickEmail()
		after(time.Second, "with other settings and every yes", coord.MailOpen, 1, 1, 1)

		e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe", Version: 1})
		synctest.Wait()
		if got := e.mailStatus(); got.State != coord.MailOff || len(got.Tests) > 0 {
			t.Errorf("a stopped company's mail server says %+v, want its door off and no answer kept", got)
		}
		builds.answer = coord.MailCantTell
		e.adoptEmailStop(t.Context(), nil)
		after(time.Second, "on again", coord.MailShut, 1, 1, 1)
	})
}

// NO TEST OF A NODE THAT CAN'T BE A MAIL SERVER IS ASKED: one that holds none of the
// company's records takes no email into them.
//
// Mutation: ask the tests on every node.
func TestANodeWithoutTheCompanysRecordsIsNoMailServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		e.profile = placement.NodeProfile{Roles: placement.RoleSet{placement.RoleSeats: {}, placement.RoleWorkers: {}}}
		dns := &scriptedTest{answer: coord.MailYes}
		e.email.tests = []emailTest{dns.test("dns", false, false)}
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if got := e.mailStatus(); dns.asked > 0 || got.State != coord.MailOff {
			t.Errorf("a node without the company's records asked its tests %d times and says %+v", dns.asked, got)
		}
	})
}

// fleetOf claims a presence for each node and files its record, as each does by itself, and
// returns what lists both.
func fleetOf(t *testing.T, e *Engine, records map[string]*coord.NodeStatusRecord) {
	t.Helper()
	for node, r := range records {
		lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Minute})
		if err != nil || lease == nil {
			t.Fatalf("claim the presence of %s: %v", node, err)
		}
		if r == nil {
			continue
		}
		r.Node, r.Epoch = node, lease.Epoch
		if err := coordtest.PutNodeStatus(t.Context(), e.backends.Fleet, *r); err != nil {
			t.Fatal(err)
		}
	}
}

// AN OLDER NODE KEEPS THE DOOR SHUT, AND ONE THAT JOINS LATER SHUTS AN OPEN ONE, since the
// work an email starts may reach any live node, and one that knows nothing of email would
// let it join somebody else's. A node is older whose record has no part in email or
// carries nothing of it. One that is live and has said nothing yet, as every node for a
// moment, is no answer, or each restart would shut every door; nor is a store that can't
// be read.
//
// Mutation: count only nodes whose record says something of email, or read one that says
// nothing yet as older.
func TestAnOlderNodeKeepsTheDoorShut(t *testing.T) {
	t.Parallel()
	carries := func(n int) *coord.NodeStatusRecord {
		return &coord.NodeStatusRecord{Mail: &coord.MailStatus{Carries: n, State: coord.MailOff}}
	}
	for name, tc := range map[string]struct {
		fleet  map[string]*coord.NodeStatusRecord
		answer coord.MailAnswer
		says   string
	}{
		"alone":           {map[string]*coord.NodeStatusRecord{"node-a": nil}, coord.MailYes, "Every server"},
		"beside its like": {map[string]*coord.NodeStatusRecord{"node-b": carries(1), "node-c": carries(2)}, coord.MailYes, ""},
		"beside one that knows no email": {map[string]*coord.NodeStatusRecord{"node-b": {}, "node-c": carries(1)},
			coord.MailNo, `The Crewlet on "node-b" can't`},
		"beside ones that carry nothing": {map[string]*coord.NodeStatusRecord{"node-b": carries(0), "node-c": {}},
			coord.MailNo, `"node-b" and "node-c"`},
		"beside one that says nothing yet": {map[string]*coord.NodeStatusRecord{"node-b": nil, "node-c": carries(1)},
			coord.MailCantTell, "node-b"},
		"beside one of each": {map[string]*coord.NodeStatusRecord{"node-b": nil, "node-c": {}}, coord.MailNo, "node-c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
			fleetOf(t, e, tc.fleet)
			if got := e.testEmailBuilds(t.Context()); got.Answer != tc.answer || !strings.Contains(got.Said, tc.says) {
				t.Errorf("builds = %+v, want %s saying %q", got, tc.answer, tc.says)
			}
		})
	}
	t.Run("the store can't be read", func(t *testing.T) {
		t.Parallel()
		e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got := e.testEmailBuilds(ctx); got.Answer != coord.MailCantTell {
			t.Errorf("builds = %+v off a store that can't be read, want that nobody can tell", got)
		}
	})
	t.Run("one that joins", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
			e.startEmail(t.Context())
			defer e.stopEmail()
			synctest.Wait()
			if !e.emailDoorOpen() {
				t.Fatalf("premise: the door of the only server is %+v", e.mailStatus())
			}
			time.Sleep(emailEvery - time.Second)
			fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": {}})
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if got := e.mailStatus(); got.State != coord.MailShut || len(got.Tests) != 1 || got.Tests[0].Name != "builds" {
				t.Errorf("a minute after an older node joined the server says %+v, want its door shut at builds", got)
			}
			// It goes, and its presence with it: nobody is left who can't carry the work.
			time.Sleep(3 * time.Minute)
			synctest.Wait()
			if !e.emailDoorOpen() {
				t.Errorf("the door stays shut after the older node left: %+v", e.mailStatus())
			}
		})
	})
}

// A NODE THAT DRAINS TAKES NO NEW STEP OF EMAIL FROM THE FIRST MOMENT, and gives one in hand
// its minute, which the drain waits for and no longer: not for a worker that heeds
// nothing, nor once somebody says not to wait. The teardown cuts what is left at once.
//
// Mutation: run a worker once more after leaveEmail, end what is in hand with it, or have
// the teardown give a worker its minute.
func TestADrainLetsAStepInHandEndAndStartsNoOther(t *testing.T) {
	t.Parallel()
	// in is a node whose one worker has a step in hand that ends takes after it is
	// stopped, or when its time is up, unless it is deaf to that.
	type in struct {
		e     *Engine
		runs  int
		ended time.Duration
	}
	node := func(t *testing.T, takes time.Duration, deaf bool) *in {
		t.Helper()
		n := &in{e: readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc)), ended: -1}
		n.e.email.workers = []emailWorker{{name: "delivery", need: emailNeedsOn,
			run: func(context.Context) error { n.runs++; return nil },
			stop: func(ctx context.Context) {
				began, step := time.Now(), time.NewTimer(takes)
				if deaf {
					ctx = context.WithoutCancel(ctx)
				}
				select {
				case <-step.C:
				case <-ctx.Done():
				}
				n.ended = time.Since(began)
			}}}
		n.e.startEmail(t.Context())
		synctest.Wait()
		return n
	}
	for name, tc := range map[string]struct {
		takes time.Duration
		deaf  bool
		waits time.Duration
	}{
		"one that is over soon":         {5 * time.Second, false, 5 * time.Second},
		"one that takes all its time":   {time.Hour, false, emailStopTime},
		"one that heeds nothing at all": {time.Hour, true, emailStopTime},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				n, began := node(t, tc.takes, tc.deaf), time.Now()
				left := n.e.leaveEmail()
				n.e.kickEmail()
				awaitEmail(t.Context(), left)
				if waited := time.Since(began); waited != tc.waits || n.runs != 1 {
					t.Errorf("the drain waited %s with %d runs, want %s and the one before it", waited, n.runs, tc.waits)
				}
				n.e.stopEmail()
			})
		})
	}
	t.Run("somebody says not to wait", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			n, began := node(t, time.Hour, false), time.Now()
			hurried, hurry := context.WithTimeout(t.Context(), 3*time.Second)
			defer hurry()
			awaitEmail(hurried, n.e.leaveEmail())
			if waited := time.Since(began); waited != 3*time.Second {
				t.Errorf("a drain told not to wait after three seconds waited %s", waited)
			}
			n.e.stopEmail()
			if gone := time.Since(began); gone != 3*time.Second || n.ended != 3*time.Second {
				t.Errorf("the teardown took until %s, and the step in hand ended after %s, want both at once", gone, n.ended)
			}
		})
	})
	t.Run("a node that never started", func(t *testing.T) {
		t.Parallel()
		e := &Engine{}
		awaitEmail(t.Context(), e.leaveEmail())
		e.stopEmail()
		e.kickEmail()
	})
}
