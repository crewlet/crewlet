package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/crewlet/crewlet/internal/statelog"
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
	return &Company{Config: cfg, emailRules: (&Engine{}).emailRulesOf(t.Context(), cfg.ValidateEmail), emailModels: emailModels(cfg)}
}

// emailNode is the node called id of a fleet, holding its data and running c. It has read
// nothing yet of the stop or the company's hold.
func emailNode(fleet *coordmem.Fleet, id string, c *Company) *Engine {
	e := &Engine{backends: &Backends{Fleet: fleet, Coord: coordmem.New()}, testNode: id, boot: &config.Bootstrap{}}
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
	for _, off := range e.emailOffs() {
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

// WHOEVER ASKS HOW EMAIL STANDS IS TOLD OF A STOP THAT THE NODE HASN'T HEARD OF, since they
// may lift none on the word that none stands: the stop comes off the store, and a store that
// doesn't answer is no answer.
//
// Mutation: answer the node's own copy, or an unread stop as none.
func TestAStopTheNodeHasNotHeardOfIsAnswered(t *testing.T) {
	t.Parallel()
	fleet := &deafFleet{memoryFleet: coordmem.NewFleet()}
	e := emailNode(fleet.memoryFleet, "node-a", emailCompany(t, emailDoc))
	e.backends.Fleet = fleet
	stop, _, err := fleet.CreateEmailStop(t.Context(), coord.EmailStop{By: "jane-doe", ByKind: iam.ActorHuman,
		Reason: "a customer complained", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.EmailState(t.Context())
	if err != nil || !got.Enabled || got.Stop == nil || *got.Stop != stop || len(got.Off) == 0 || got.Off[0].Why != EmailOffStopUnread {
		t.Errorf("a node that has read nothing yet answers %+v (%v), want jane's stop beside that it hasn't read it", got, err)
	}
	fleet.away = true
	if got, err := e.EmailState(t.Context()); err == nil {
		t.Errorf("with the store away a node answers %+v, want no answer", got)
	}
}

// EMAIL IS OFF FOR SURE ONLY BY WHAT HOLDS ON EVERY NODE: a stop or a hold that the store has at
// this moment, or the switch of the revision the fleet is on. What a node has in its memory may
// be over, and everything would be erased while the other nodes take email.
//
// Mutation: answer from emailOffs, or by the settings of a node that lags behind the fleet.
func TestEmailIsOffOnlyByWhatHoldsOnEveryNode(t *testing.T) {
	t.Parallel()
	on, off := emailDoc, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1)
	const yes, no, unknown = "off", "on", "nobody can tell"
	for name, tc := range map[string]struct {
		doc    string
		behind bool // the fleet is on another revision than the node
		stands func(ctx context.Context, e *Engine, fleet *deafFleet) error
		want   string
	}{
		"with email on":  {doc: on, want: no},
		"with email off": {doc: off, want: yes},
		"with email off in settings the fleet has left": {doc: off, behind: true, want: unknown},
		"stopped, which the node hasn't heard yet": {doc: on, want: yes, stands: func(ctx context.Context, _ *Engine, fleet *deafFleet) error {
			_, _, err := fleet.CreateEmailStop(ctx, coord.EmailStop{By: "jane-doe", ByKind: iam.ActorHuman, Reason: "a complaint", At: time.Now()})
			return err
		}},
		"resumed, which the node hasn't heard yet": {doc: on, want: no, stands: func(ctx context.Context, e *Engine, _ *deafFleet) error {
			e.adoptEmailStop(ctx, &coord.EmailStop{By: "jane-doe", Version: 7})
			return nil
		}},
		"on hold, which the node hasn't heard yet": {doc: on, behind: true, want: yes, stands: func(ctx context.Context, _ *Engine, fleet *deafFleet) error {
			_, _, err := fleet.SetOperatorLimits(ctx, coord.OperatorLimits{Hold: billingHold(), SetAt: time.Now()})
			return err
		}},
		"no longer on hold, which the node hasn't heard yet": {doc: on, want: no, stands: func(ctx context.Context, e *Engine, _ *deafFleet) error {
			e.adoptCompanyHold(ctx, billingHold())
			return nil
		}},
		"with the store away": {doc: off, want: unknown, stands: func(_ context.Context, _ *Engine, fleet *deafFleet) error {
			fleet.away = true
			return nil
		}},
	} {
		fleet, c := &deafFleet{memoryFleet: coordmem.NewFleet()}, emailCompany(t, tc.doc)
		c.ActivatedAt = activate(t, &rosterFleet{memoryFleet: fleet.memoryFleet}, "r1").At
		if tc.behind {
			activate(t, &rosterFleet{memoryFleet: fleet.memoryFleet}, "r2")
		}
		e := emailNode(fleet.memoryFleet, "node-a", c)
		e.backends.Fleet = fleet
		if tc.stands != nil {
			if err := tc.stands(t.Context(), e, fleet); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		is, err := e.EmailIsOff(t.Context())
		got := map[bool]string{true: yes, false: no}[is]
		if err != nil {
			got = unknown
		}
		if got != tc.want {
			t.Errorf("%s: the answer is %q (%v), want %q", name, got, err, tc.want)
		}
	}
}

// THE STOP WINS OVER THE SWITCH ON EVERY NODE UNTIL SOMEBODY LIFTS IT: no revision that
// has email on changes that, nor a store that stops telling the nodes, which keep what
// they read and hear the lift once they can. A watch that answered and ended is begun
// again at once, however often that happened before.
//
// Mutation: let an applied revision, or a watch that ended, drop the copy of the stop, or
// wait longer after each watch that ended.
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
		for range 6 {
			deaf.fall(false)
			time.Sleep(seatPauseRewatchBase)
			synctest.Wait()
		}

		stop := stopEmailOf(t, fleet)
		offBecause(t, one, "stopped", EmailOffStopped)
		offBecause(t, two, "stopped", EmailOffStopped)
		one.epoch.current.Store(emailCompany(t, emailDoc))
		one.kickEmail()
		offBecause(t, one, "with the settings applied again", EmailOffStopped)

		deaf.fall(true)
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

// deafFleet is a fleet store whose watch of the stop can end, and that can stay away. The
// case says so while the node watches, so what it says has a lock.
type deafFleet struct {
	*memoryFleet
	mu   sync.Mutex
	away bool
	end  context.CancelFunc
}

func (f *deafFleet) WatchEmailStop(ctx context.Context) (<-chan coord.EmailStopUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.away {
		return nil, errors.New("the store is away")
	}
	ctx, f.end = context.WithCancel(ctx) //nolint:gosec // ended by fall or with the test's own context
	return f.memoryFleet.WatchEmailStop(ctx)
}

func (f *deafFleet) EmailStop(ctx context.Context) (coord.EmailStop, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.away {
		return coord.EmailStop{}, false, errors.New("the store is away")
	}
	return f.memoryFleet.EmailStop(ctx)
}

// fall ends the watch that runs, and with away refuses the next until the store rises.
func (f *deafFleet) fall(away bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.away = away
	f.end()
}

func (f *deafFleet) rise() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.away = false
}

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
	for _, off := range e.emailOffs() {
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

// ran is how often a worker was run and stopped since the case last looked, and whether it
// is at work. The worker says so while the case looks, so it has a lock.
type ran struct {
	mu          sync.Mutex
	runs, stops int
	working     bool
}

// since is what the worker did since the last call, once all there is to do now is done.
func (r *ran) since() (runs, stops int, working bool) {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	runs, stops, r.runs, r.stops = r.runs, r.stops, 0, 0
	return runs, stops, r.working
}

// noted is a worker that notes when it is run and stopped.
func noted(name string, need emailNeed) (*ran, emailWorker) {
	r := &ran{}
	note := func(runs, stops int) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.runs, r.stops, r.working = r.runs+runs, r.stops+stops, runs > 0
	}
	return r, emailWorker{name: name, need: need,
		run:  func(context.Context, context.Context) error { note(1, 0); return nil },
		stop: func(context.Context) { note(0, 1) }}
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
		lost, d := noted("lost", "nobody knows it")
		builds := &scriptedTest{answer: coord.MailYes}
		e.email.tests = []emailTest{builds.test("builds", true, true)}
		e.email.workers = append(e.emailWorkers(), a, b, c, d)
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(10 * time.Minute)
		for name, r := range map[string]*ran{"what needs email": on, "what needs an open door": open, "what needs nobody knows what": lost} {
			if runs, stops, _ := r.since(); runs+stops > 0 {
				t.Errorf("in a company without email %s ran %d times and was stopped %d", name, runs, stops)
			}
		}
		if asked := builds.since(); asked > 0 {
			t.Errorf("in a company without email a test was asked %d times", asked)
		}
		if runs, _, _ := always.since(); runs != 11 {
			t.Errorf("what needs nothing ran %d times in ten minutes, want at the start and every minute", runs)
		}
		if got := statusRecordOf(t, e).Mail; got == nil || got.Carries != emailCarries() || got.State != coord.MailOff ||
			!got.Since.IsZero() || len(got.Tests) > 0 {
			t.Errorf("the node's record says %+v of email, want that it is off and what the build carries", got)
		}
	})
}

// WHAT A WORKER DOES FOLLOWS THE COMPANY: it runs as soon as email is on, every minute and
// whenever something moved, and is stopped the moment email is off, by the settings, the
// stop or the hold, once each time.
//
// Mutation: leave the kick out of the apply, the stop's watch or the hold's, or stop a worker
// twice.
func TestAWorkerFollowsTheSwitchTheStopAndTheHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		off := emailCompany(t, strings.Replace(emailDoc, "enabled: true", "enabled: false", 1))
		on := emailCompany(t, emailDoc)
		e := readyEmailNode(t, fleet, "node-a", off)
		r, w := noted("lane", emailNeedsOn)
		e.email.workers = []emailWorker{w}
		e.startEmail(t.Context())
		defer e.stopEmail()
		apply := func(c *Company) { e.epoch.current.Store(c); e.kickEmail() }
		expect := func(when string, runs, stops int) {
			t.Helper()
			if gotRuns, gotStops, _ := r.since(); gotRuns != runs || gotStops != stops {
				t.Errorf("%s: ran %d times and stopped %d, want %d and %d", when, gotRuns, gotStops, runs, stops)
			}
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

// A RUN HEARS IN THE MIDDLE OF IT THAT ITS NEED IS OVER: from the first moment of a drain, a
// stop or a hold it begins nothing more, though it has more to do and somebody kicks it. What
// it had begun has a minute to end by itself and is cut then, or at once by the teardown,
// and none of that is a worker that failed. What started the node may end, and the worker
// goes on.
//
// Mutation: end run's ctx only once run is back, cut its work with it or never, let the
// context that started the node end either, or log what was cut as failing.
func TestARunBeginsNothingOnceItsNeedIsOver(t *testing.T) {
	logs := captureLogs(t)
	for name, tc := range map[string]struct {
		end   func(t *testing.T, e *Engine, fleet *coordmem.Fleet)
		takes time.Duration // what the run began needs, once its need is over
		has   time.Duration // and gets
	}{
		"a drain": {func(_ *testing.T, e *Engine, _ *coordmem.Fleet) { e.leaveEmail() }, 5 * time.Second, 5 * time.Second},
		"a stop":  {func(t *testing.T, _ *Engine, fleet *coordmem.Fleet) { stopEmailOf(t, fleet) }, time.Hour, emailStopTime},
		"a hold": {func(t *testing.T, e *Engine, _ *coordmem.Fleet) { e.adoptCompanyHold(t.Context(), billingHold()) },
			time.Hour, emailStopTime},
		"a teardown": {func(_ *testing.T, e *Engine, _ *coordmem.Fleet) { e.stopEmail() }, time.Hour, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				e := readyEmailNode(t, fleet, "node-a", emailCompany(t, emailDoc))
				var begun atomic.Int64
				var delivery sync.WaitGroup
				over := make(chan time.Time, 1)
				e.email.workers = []emailWorker{{name: "lane", need: emailNeedsOn,
					run: func(ctx, work context.Context) error {
						delivery.Go(func() {
							<-ctx.Done()
							select {
							case <-work.Done():
							case <-time.After(tc.takes):
							}
							over <- time.Now()
						})
						for ctx.Err() == nil {
							begun.Add(1)
							select {
							case <-ctx.Done():
							case <-time.After(time.Second):
							}
						}
						return ctx.Err()
					},
					stop: func(context.Context) { delivery.Wait() }}}
				started, gone := context.WithCancel(t.Context())
				e.startEmail(started)
				gone()
				time.Sleep(5500 * time.Millisecond)
				ended := time.Now()
				tc.end(t, e, fleet)
				e.kickEmail()
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				if got := begun.Load(); got != 6 {
					t.Errorf("in five and a half seconds and after its need was over a run began %d of the things "+
						"it begins each second, want the 6 before it", got)
				}
				select {
				case at := <-over:
					if had := at.Sub(ended); had != tc.has {
						t.Errorf("what the run had begun went on for %s, want %s", had, tc.has)
					}
				default:
					t.Error("what the run had begun goes on")
				}
				e.stopEmail()
			})
		})
	}
	for _, line := range logs.records(t) {
		if line["msg"] == "email_worker_failing" {
			t.Errorf("a run that was told to end is logged as one that failed: %v", line)
		}
	}
}

// A WORKER THAT FAILS SAYS SO ONCE, and once that it has passed: what fails a run fails the
// next, and a line every minute would bury the rest of the log.
//
// Mutation: forget what was said, or say nothing when it passes.
func TestAWorkerThatFailsSaysSoOnce(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		began := time.Now()
		e.email.workers = []emailWorker{{name: "lane", need: emailNeedsOn, run: func(context.Context, context.Context) error {
			if time.Since(began) < 5*time.Minute {
				return errors.New("the store is away")
			}
			return nil
		}}}
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(10 * time.Minute)
	})
	said := map[any]int{}
	for _, line := range logs.records(t) {
		said[line["msg"]]++
		if line["msg"] == "email_worker_failing" && line["error"] != "lane: the store is away" {
			t.Errorf("a worker that fails says %v, want its name and why", line["error"])
		}
	}
	if said["email_worker_failing"] != 1 || said["email_worker_passing"] != 1 {
		t.Errorf("a worker that failed for five minutes said so %d times, and %d times that it passed, want once each",
			said["email_worker_failing"], said["email_worker_passing"])
	}
}

// AN APPLIED REVISION TELLS WHAT RUNS BECAUSE OF EMAIL, has the rules of email asked of it, and
// has the model check email that it names, from then on.
//
// Mutation: drop the kick, the rules or the models from installEpoch, or keep the first models.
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
		config.RunEmailInTests()
		next, err := NewCompany(parseCompany(t, emailDoc))
		if err != nil {
			t.Fatal(err)
		}
		e.installEpoch(t.Context(), next)
		if runs, _, _ := r.since(); runs != 1 {
			t.Errorf("an applied revision that turns email on ran the lane %d times at once, want once", runs)
		}
		changed := strings.NewReplacer("    model: big\n", "    model: other\n", "second_model: other", "second_model: big").Replace(emailDoc)
		for _, named := range []struct{ model, doc string }{{"big", emailDoc}, {"other", changed}, {"big", emailDoc}} {
			next, err := NewCompany(parseCompany(t, named.doc))
			if err != nil {
				t.Fatal(err)
			}
			e.installEpoch(t.Context(), next)
			for range 2 {
				if asks, err := e.Company().emailModels[config.JobEmailCheck](); err != nil || asks != named.model {
					t.Errorf("under settings that name %s email is checked by %q: %v", named.model, asks, err)
				}
			}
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
			run:  func(context.Context, context.Context) error { runs++; busy(3*time.Minute + time.Second); return nil },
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
		synctest.Wait()
		e.adoptEmailStop(t.Context(), nil)
		time.Sleep(10 * time.Minute)
		<-e.leaveEmail()
		if most != 1 {
			t.Errorf("a worker was in %d calls at once, want one at a time", most)
		}
	})
}

// A STEP THAT PANICS ENDS ALONE: the worker beside it goes on, and so does the one it broke,
// a minute later; a test that breaks is "can't tell", which opens no door and begins no work.
// The log names where it broke and never what the panic said, which can be a stranger's words,
// and whoever reports defects is told that a stranger may have caused it.
//
// Mutation: drop the recover from emailStep, log the panic's value, or read a broken test
// as a yes.
func TestAStepThatPanicsEndsAlone(t *testing.T) {
	const strangers = "Dear Maya, please"
	logs := captureLogs(t)
	var mu sync.Mutex // the workers tell of theirs side by side
	var told []*panics.Panic
	defer panics.Observe(func(p *panics.Panic) {
		mu.Lock()
		defer mu.Unlock()
		if p.Scope == panics.ScopeEmail {
			told = append(told, p)
		}
	})()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		broke := 0
		beside, w := noted("beside", emailNeedsOn)
		e.email.tests = []emailTest{{name: "broken", safe: true, run: func(context.Context) coord.MailTest { panic(strangers) }}}
		e.email.workers = append(e.emailWorkers(), w, emailWorker{name: "breaks", need: emailNeedsOn,
			run: func(context.Context, context.Context) error { broke++; panic(strangers) }})
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(5*time.Minute + time.Second)
		if runs, _, _ := beside.since(); runs != 6 || broke != 6 {
			t.Errorf("in five minutes the worker beside one that breaks ran %d times, and that one %d, want 6 and 6", runs, broke)
		}
		if got := e.mailStatus(); got.State != coord.MailShut || got.Works || len(got.Tests) != 1 ||
			got.Tests[0].Answer != coord.MailCantTell || got.Tests[0].Name != "broken" {
			t.Errorf("a mail server whose only test breaks says %+v, want a shut door, no work and a test that can't tell", got)
		}
	})
	mu.Lock()
	defer mu.Unlock()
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

// scriptedTest is a test that answers what the case last told it to, and counts how often it
// was asked since the case last looked. It answers on the node's goroutines, so it has a lock.
type scriptedTest struct {
	mu     sync.Mutex
	answer coord.MailAnswer
	asked  int
}

// test is it by a name of its own. One that shuts is about whether the work is safe too, as each of a
// server's is but for its port.
func (a *scriptedTest) test(name string, always, shuts bool) emailTest {
	return emailTest{name: name, always: always, shuts: shuts, safe: shuts, run: func(context.Context) coord.MailTest {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.asked++
		return coord.MailTest{Answer: a.answer, Said: "as told"}
	}}
}

// says has the test answer so from now on.
func (a *scriptedTest) says(answer coord.MailAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answer = answer
}

// since is how often it was asked since the last call, once all there is to do now is done.
func (a *scriptedTest) since() (asked int) {
	synctest.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	asked, a.asked = a.asked, 0
	return asked
}

// THE DOOR OPENS ONCE EVERY TEST HAS SAID YES, AND SHUTS AT THE NO OF ONE THAT SHUTS. Until
// it is open every test is asked each minute, then each hour, but for one that always is.
// "Can't tell" keeps a shut door shut and an open one open, and so does the no of a test
// that only has to say yes at the opening. What needs an open door runs at once and is
// stopped at once. New settings have every test asked again, and only answers under the
// same settings open a door. The node writes its record as the door moves, since whoever
// stopped email looks there next, and for no answer that moves none.
//
// Mutation: open at the first yes, shut at any no, read "can't tell" as either, take yeses
// from two revisions together, or wake the record's writer for every answer or for no door.
func TestADoorOpensOnceEveryTestSaysYesAndShutsAtOneThatShuts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		builds, lock, dns := &scriptedTest{answer: coord.MailYes}, &scriptedTest{answer: coord.MailCantTell},
			&scriptedTest{answer: coord.MailYes}
		e.email.tests = []emailTest{builds.test("builds", true, true), lock.test("lock", false, true),
			dns.test("dns", false, false)}
		lane, w := noted("lane", emailNeedsOpen)
		e.email.workers = append(e.emailWorkers(), w)
		// The record's writer, which doesn't run here: what wakes it stays in its one place.
		e.statusRecords.writer = newStatusRecordWriter(nil, "node-a", nil, nil, time.Minute, nil)
		stood := coord.MailOff
		e.startEmail(t.Context())
		defer e.stopEmail()
		// after lets d pass, then holds the door to state, what needs it open to running or
		// not, the writer to having been woken where the door moved, and the tests to how
		// often each was asked meanwhile, where asked says: of tests that are asked in the
		// moment the door opens, which comes first is nobody's. It returns how often the
		// lane was run and stopped meanwhile.
		after := func(d time.Duration, what string, state coord.MailState, asked ...int) (runs, stops int) {
			t.Helper()
			time.Sleep(d)
			if got := []int{builds.since(), lock.since(), dns.since()}; len(asked) > 0 && !slices.Equal(got, asked) {
				t.Errorf("%s: builds, lock and dns were asked %v times, want %v", what, got, asked)
			}
			got := e.mailStatus()
			if got.State != state || e.emailDoorOpen() != (state == coord.MailOpen) || len(got.Tests) != 3 {
				t.Errorf("%s: the node says %+v, want its door %s and three tests", what, got, state)
			}
			woken := false
			select {
			case <-e.statusRecords.writer.wake:
				woken = true
			default:
			}
			if woken != (state != stood) {
				t.Errorf("%s: with a door that was %s and is %s the record's writer was woken: %t", what, stood, state, woken)
			}
			stood = state
			runs, stops, behind := lane.since()
			if behind != (state == coord.MailOpen) {
				t.Errorf("%s: what needs an open door runs: %t", what, behind)
			}
			return runs, stops
		}
		after(time.Second, "at the start", coord.MailShut, 1, 1, 1)
		after(5*time.Minute, "while one can't tell", coord.MailShut, 5, 5, 5)
		lock.says(coord.MailYes)
		after(time.Minute, "once each says yes", coord.MailOpen)
		opened := e.mailStatus().Since
		if runs, stops := after(30*time.Minute, "while the door is open", coord.MailOpen, 30, 0, 0); runs != 30 || stops != 0 {
			t.Errorf("behind an open door the lane ran %d times in half an hour and was stopped %d", runs, stops)
		}
		// WHEN EACH WAS ASKED stands beside its answer, so one that rests while the door is open says so.
		if got := e.mailStatus().Tests; time.Since(got[0].Asked) > emailEvery || !got[1].Asked.Equal(opened.Truncate(time.Second)) {
			t.Errorf("at %s, with a door open since %s, the tests say they were asked at %s and %s", time.Now().UTC(), opened, got[0].Asked,
				got[1].Asked)
		}
		lock.says(coord.MailCantTell)
		dns.says(coord.MailNo)
		after(30*time.Minute, "once one can't tell and one that shuts nothing says no", coord.MailOpen, 30, 1, 1)
		if since := e.mailStatus().Since; !since.Equal(opened) {
			t.Errorf("the door says it is open since %s, want since %s: it never moved", since, opened)
		}
		builds.says(coord.MailNo)
		if _, stops := after(time.Minute, "at the no of one that shuts", coord.MailShut, 1, 1, 1); stops != 1 {
			t.Errorf("what needs an open door was stopped %d times as it shut, want once", stops)
		}
		for _, test := range []*scriptedTest{builds, lock, dns} {
			test.says(coord.MailYes)
		}
		after(time.Minute, "with every yes back", coord.MailOpen)

		builds.says(coord.MailNo)
		after(time.Minute, "shut again", coord.MailShut, 1, 1, 1)
		builds.says(coord.MailYes)
		lock.says(coord.MailCantTell)
		e.epoch.current.Store(emailCompany(t, emailDoc))
		e.kickEmail()
		after(time.Second, "with new settings and one that can't tell of them", coord.MailShut, 1, 1, 1)
		lock.says(coord.MailYes)
		after(time.Minute, "with every yes of the new settings", coord.MailOpen)
		e.epoch.current.Store(emailCompany(t, emailDoc))
		e.kickEmail()
		after(time.Second, "with other settings and every yes", coord.MailOpen, 1, 1, 1)

		e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe", Version: 1})
		synctest.Wait()
		if got := e.mailStatus(); got.State != coord.MailOff || len(got.Tests) > 0 {
			t.Errorf("a stopped company's mail server says %+v, want its door off and no answer kept", got)
		}
		builds.says(coord.MailCantTell)
		e.adoptEmailStop(t.Context(), nil)
		after(time.Second, "on again", coord.MailShut, 1, 1, 1)
	})
}

// THE DOOR ASKS EVERY TEST THAT A MAIL SERVER HAS: one that says no, or can't tell, keeps it shut for as
// long as it does, though each of the others says yes, and with its yes the door opens. One that is about
// the way out alone holds back what agents send instead, and the door is open meanwhile. WHAT WAS TAKEN
// GOES ON all the same, unless the test is one of those that say whether that is safe, or the server's
// name leads elsewhere: then nothing leaves either, and the server says neither of itself.
//
// Mutation: open the door without one of them, shut it for one about the way out, send past that one, say
// that a server sends for its way out alone, or have the loop go by another list than this one.
func TestTheDoorAsksEveryTest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := aWorld(mailOne).asks(readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc)))
		tests, told := e.emailTests(), map[string]*scriptedTest{}
		for i, test := range tests {
			told[test.name] = &scriptedTest{answer: coord.MailYes}
			tests[i].run = told[test.name].test(test.name, test.always, test.shuts).run
		}
		e.email.tests = tests
		e.startEmail(t.Context())
		defer e.stopEmail()
		for _, test := range tests {
			for _, answer := range []coord.MailAnswer{coord.MailNo, coord.MailCantTell} {
				// OFF AND ON AGAIN, so that the door is shut and every test is asked anew.
				e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe", Version: 1})
				synctest.Wait()
				told[test.name].says(answer)
				e.adoptEmailStop(t.Context(), nil)
				time.Sleep(3 * emailEvery)
				if synctest.Wait(); e.emailDoorOpen() != test.out {
					t.Errorf("%s says %q, and that the door is open is %t", test.name, answer, !test.out)
				}
				if held := e.emailSendingHeld(); test.out && (held == nil || held.Name != test.name) {
					t.Errorf("%s says %q, and what holds back sending is %+v", test.name, answer, held)
				}
				works := !slices.Contains([]string{"builds", "settings", "boxes_25", "other_boxes_25", "lock", "memory"}, test.name) &&
					(test.name != emailAddressTest || answer != coord.MailNo)
				if is := e.mailStatus(); is.Works != works || is.Sends != (works && !test.sends) {
					t.Errorf("%s says %q, and the server says of itself that it works on emails: %t, and sends any: %t", test.name, answer,
						is.Works, is.Sends)
				}
				told[test.name].says(coord.MailYes)
				time.Sleep(3 * emailEvery)
				if synctest.Wait(); !e.emailDoorOpen() || e.emailSendingHeld() != nil || !e.mailStatus().Works || !e.mailStatus().Sends {
					t.Errorf("%s said %q and says yes now, as the others do: %+v, and %+v holds back sending", test.name, answer,
						e.mailStatus(), e.emailSendingHeld())
				}
			}
		}
	})
}

// WHAT WAS TAKEN GOES ON WHERE THE WORK IS SAFE, whatever the door does. The loop begins once each test
// that says whether it is has said yes under one company's settings, though another one keeps the door shut
// from the start. A no that is about taking email ends none of it, and neither do "can't tell" and the no
// of one that only has to say yes at the beginning. The no of any other ends it at once, and so do email
// that goes off and, behind a shut door, a name that leads to another server: after either, each is asked
// first. The node's record says it as soon as it is so.
//
// Mutation: begin with the door, end with it, or with any no; go on after a no that shuts, for a name that
// leads elsewhere, or on the answers from before email was off; or tell the record of the door alone.
func TestWhatWasTakenGoesOnWhereTheWorkIsSafe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e := readyEmailNode(t, fleet, "node-a", emailCompany(t, emailDoc))
		yes := func() *scriptedTest { return &scriptedTest{answer: coord.MailYes} }
		boxes, memory, model, port, address := yes(), yes(), &scriptedTest{answer: coord.MailNo}, yes(), yes()
		enough, opens, leads := memory.test("memory", true, false), port.test(emailPortTest, true, true), address.test(emailAddressTest, true, false)
		enough.safe, opens.safe, leads.where = true, false, emailWhereServer
		e.email.tests = []emailTest{model.test(emailModelTest, true, false), leads, boxes.test(emailBoxesTest, true, true), opens, enough}
		lane, w := noted("lane", emailNeedsSafe)
		e.email.workers = append(e.emailWorkers(), w)
		e.statusRecords.writer = newStatusRecordWriter(nil, "node-a", nil, nil, time.Minute, nil)
		e.startEmail(t.Context())
		defer e.stopEmail()
		stood := false
		// after lets a minute pass, and holds the server to working on emails or not, to its door, and to how
		// often what needs that was stopped meanwhile. Where it moved, the record is written anew.
		after := func(what string, works bool, door coord.MailState, stopped int) {
			t.Helper()
			time.Sleep(emailEvery + time.Second)
			_, stops, runs := lane.since()
			if is := e.mailStatus(); is.Works != works || runs != works || is.State != door || stops != stopped {
				t.Errorf("%s: the loop runs: %t, and was stopped %d times; the node says %+v; want %t, %d and its door %s", what, runs, stops, is,
					works, stopped, door)
			}
			woken := false
			select {
			case <-e.statusRecords.writer.wake:
				woken = true
			default:
			}
			if works != stood && !woken {
				t.Errorf("%s: the node's record isn't written", what)
			}
			stood = works
		}
		after("at the start, with a model that can't be asked", true, coord.MailShut, 0)
		model.says(coord.MailYes)
		after("once the model can be asked", true, coord.MailOpen, 0)
		port.says(coord.MailNo)
		after("once the port can't be opened", true, coord.MailShut, 0)
		boxes.says(coord.MailCantTell)
		memory.says(coord.MailNo)
		after("once one of them can't tell, and one that shuts nothing says no", true, coord.MailShut, 0)
		boxes.says(coord.MailNo)
		after("once a box can send past the checks", false, coord.MailShut, 1)
		boxes.says(coord.MailYes)
		after("with the no of another one left", false, coord.MailShut, 0)
		memory.says(coord.MailYes)
		after("with every yes back", true, coord.MailShut, 0)
		address.says(coord.MailNo)
		after("once the name leads elsewhere", false, coord.MailShut, 1)
		address.says(coord.MailYes)
		after("once it leads here again", true, coord.MailShut, 0)

		stop := stopEmailOf(t, fleet)
		boxes.says(coord.MailCantTell)
		after("while email is stopped", false, coord.MailOff, 1)
		liftEmailStop(t, fleet, stop)
		after("on again, with one that can't tell", false, coord.MailShut, 0)
		boxes.says(coord.MailYes)
		after("once each has said yes again", true, coord.MailShut, 0)
	})
}

// slowTest is a test that answers once takes has passed, or as soon as its ctx is over where
// it heeds that, and counts how often it was asked and how many of it ran at once.
type slowTest struct {
	takes  time.Duration
	deaf   bool
	answer func() coord.MailAnswer

	mu                  sync.Mutex
	asked, inside, most int
}

func (s *slowTest) run(ctx context.Context) coord.MailTest {
	s.mu.Lock()
	s.asked, s.inside = s.asked+1, s.inside+1
	s.most = max(s.most, s.inside)
	s.mu.Unlock()
	if s.deaf {
		ctx = context.WithoutCancel(ctx)
	}
	sleep(ctx, s.takes)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inside--
	return coord.MailTest{Answer: s.answer()}
}

// found is how often it was asked, how many of it run now, and how many ever did at once.
func (s *slowTest) found() (asked, inside, most int) {
	synctest.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked, s.inside, s.most
}

// A TEST THAT HANGS ENDS AT ITS TIME AND IS ASKED AGAIN, never twice at once, and one under way
// is cut the moment email is off: the door is off then, and what it answers late, though it
// be a yes, is no answer any more.
//
// Mutation: give a test no time, or take its answer after email went off.
func TestATestThatHangsEndsAtItsTimeOrWithEmail(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e := readyEmailNode(t, fleet, "node-a", emailCompany(t, emailDoc))
		ended := 0
		hangs := &slowTest{takes: time.Hour, answer: func() coord.MailAnswer {
			ended++
			if ended == 1 {
				return coord.MailCantTell
			}
			return coord.MailYes
		}}
		e.email.tests = []emailTest{{name: "dns", run: hangs.run}}
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(emailTestTime - time.Second)
		if asked, inside, _ := hangs.found(); asked != 1 || inside != 1 || len(e.mailStatus().Tests) != 0 {
			t.Errorf("a second before its time is over a test that hangs was asked %d times, %d of it run and the node says %+v",
				asked, inside, e.mailStatus())
		}
		time.Sleep(emailEvery)
		if asked, inside, most := hangs.found(); asked != 2 || inside != 1 || most != 1 {
			t.Errorf("a minute later it was asked %d times, %d of it run and %d ever did at once, want it asked again, one at a time",
				asked, inside, most)
		}
		if got := e.mailStatus(); got.State != coord.MailShut || len(got.Tests) != 1 || got.Tests[0].Answer != coord.MailCantTell {
			t.Errorf("a server whose test hung says %+v, want a shut door and that it can't tell", got)
		}
		stopEmailOf(t, fleet)
		if asked, inside, _ := hangs.found(); asked != 2 || inside != 0 {
			t.Errorf("as email is stopped %d of the test run, after %d were asked, want the one under way cut", inside, asked)
		}
		if got := e.mailStatus(); got.State != coord.MailOff || len(got.Tests) > 0 {
			t.Errorf("a stopped company's server says %+v, want its door off and no answer kept", got)
		}
	})
	for _, line := range logs.records(t) {
		if line["msg"] == "email_door_moved" && line["state"] == string(coord.MailOpen) {
			t.Errorf("the door opened on what a test said after email was stopped: %v", line)
		}
	}
}

// NO DOOR OPENS ON ANSWERS TO SETTINGS THAT ARE GONE: a test still under way as others are
// applied completes no set of yeses for them, and is asked again at once under those the
// node runs. An open door outlives the no of a test that shuts none, so one opened so would
// stay open against it.
//
// Mutation: judge a test's answer under the settings it was asked under.
func TestALateYesToFormerSettingsOpensNoDoor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		former := emailCompany(t, emailDoc)
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", former)
		dns := &slowTest{takes: time.Second, answer: func() coord.MailAnswer {
			if e.Company() == former {
				return coord.MailYes
			}
			return coord.MailNo
		}}
		lock := &slowTest{takes: 10 * time.Second, answer: func() coord.MailAnswer { return coord.MailYes }}
		e.email.tests = []emailTest{{name: "dns", run: dns.run}, {name: "lock", run: lock.run}}
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(9500 * time.Millisecond)
		e.epoch.current.Store(emailCompany(t, emailDoc))
		e.kickEmail()
		time.Sleep(time.Second)
		if asked, _, _ := lock.found(); e.emailDoorOpen() || asked != 2 {
			t.Errorf("after a late yes to former settings the server says %+v and asked that test %d times, "+
				"want its door shut and the test asked again", e.mailStatus(), asked)
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if e.emailDoorOpen() {
			t.Errorf("the door is open under settings that a test says no to: %+v", e.mailStatus())
		}
	})
}

// WHAT NEEDS AN OPEN DOOR ENDS THE MOMENT EMAIL DOES, and the door's own state with it, though a
// test under way heeds nothing.
//
// Mutations, each red: ask only the door whether it is open, or have only its tests shut it.
func TestWhatNeedsAnOpenDoorEndsWithEmail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmem.NewFleet()
		e := readyEmailNode(t, fleet, "node-a", emailCompany(t, emailDoc))
		deaf := &slowTest{takes: 10 * time.Second, deaf: true, answer: func() coord.MailAnswer { return coord.MailYes }}
		lane, w := noted("lane", emailNeedsOpen)
		e.email.tests = []emailTest{{name: "lock", always: true, run: deaf.run}}
		e.email.workers = append(e.emailWorkers(), w)
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(emailEvery + 5*time.Second) // it is asked again, and has five seconds to go
		if runs, _, behind := lane.since(); runs == 0 || !behind {
			t.Fatalf("premise: behind an open door the lane ran %d times", runs)
		}
		stopEmailOf(t, fleet)
		if _, stops, behind := lane.since(); stops != 1 || behind || e.emailDoorOpen() {
			t.Errorf("as email is stopped the lane was stopped %d times, goes on: %t, and the door is open: %t, want it stopped once and the door shut",
				stops, behind, e.emailDoorOpen())
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := e.mailStatus().State; got != coord.MailOff {
			t.Errorf("once the test under way was over the door is %s, want off", got)
		}
	})
}

// A NODE FOLLOWS THE COMPANY'S EMAIL FROM ITS START TO ITS END, as [New] and [Engine.Stop] wire
// it: with email on it asks its tests, each of which has its answer, a stop in the store ends
// that, one this build can't read too, and nothing of email goes on once the node is gone. The
// door stays shut, since neither checking model has a program here and nobody outside answers.
//
// Mutation: leave watchEmailStop or startEmail out of New, or leaveEmailStop out of the
// teardown, or raise a stop that doesn't decode.
func TestANodeFollowsTheCompanysEmailFromStartToEnd(t *testing.T) {
	t.Parallel()
	config.RunEmailInTests()
	dir := t.TempDir()
	runs := func(model string) string {
		return fmt.Sprintf("%s, state_dir: %s, overrides: {binary: %s}}", model, dir, filepath.Join(dir, "no-such-program"))
	}
	e, js := aNodeOf(t, strings.NewReplacer("model: sonnet}", runs("model: sonnet"), "model: maker/large}", runs("model: maker/large")).
		Replace(emailDoc), statelog.ModeNormal)
	off := func() bool { return e.mailStatus().State == coord.MailOff }
	shut := func() bool {
		got := e.mailStatus()
		return got.State == coord.MailShut && len(got.Tests) == len(e.emailTests()) && emailSays(e, "builds").Answer == coord.MailYes &&
			emailSays(e, "check_model").Answer == coord.MailNo && emailSays(e, "check_second_model").Answer == coord.MailNo
	}
	waitFor(t, "a node whose company has email to ask its tests", shut)
	fleet := e.backends.Fleet
	stop, stopped, err := fleet.CreateEmailStop(t.Context(), coord.EmailStop{By: "jane-doe", ByKind: iam.ActorHuman,
		Reason: "a customer complained", At: time.Now()})
	if err != nil || !stopped {
		t.Fatalf("CreateEmailStop = (%t, %v)", stopped, err)
	}
	waitFor(t, "a stop to end that", off)
	offBecause(t, e, "stopped", EmailOffStopped)
	if lifted, err := fleet.DeleteEmailStop(t.Context(), stop.Version); err != nil || !lifted {
		t.Fatalf("DeleteEmailStop = (%t, %v)", lifted, err)
	}
	waitFor(t, "the lift to begin it again", shut)
	register, err := js.KeyValue(t.Context(), "crewlet_statelog_positions")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := register.Put(t.Context(), coord.EmailStopKey(), []byte(`{"by":"omar-ali","reason":{"text":"the bill"}}`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a stop that a later build wrote to end it", off)
	offBecause(t, e, "stopped by a later build", EmailOffStopped)
	e.Stop(context.Background())
	for what, over := range map[string]<-chan struct{}{"its workers": e.email.loop.done, "its watch of the stop": e.email.stop.watch.done} {
		select {
		case <-over:
		default:
			t.Errorf("the node is gone, and still at work: %s", what)
		}
	}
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
		if asked, got := dns.since(), e.mailStatus(); asked > 0 || got.State != coord.MailOff {
			t.Errorf("a node without the company's records asked its tests %d times and says %+v", asked, got)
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
			e.email.tests = e.emailTests()[:1] // builds alone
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

// A DRAIN WAITS FOR WHAT EMAIL HAS IN HAND, AND NO LONGER THAN ITS MINUTE, which a worker that
// heeds nothing would outlast, nor once somebody says not to wait. On a node that never
// started any there is nothing to wait for.
//
// Mutation: wait without the minute, or on past the word not to.
func TestADrainWaitsForEmailAMinuteAtMost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ over, hurried, waits time.Duration }{
		"for what is over soon":    {5 * time.Second, time.Hour, 5 * time.Second},
		"for what heeds nothing":   {time.Hour, time.Hour, emailStopTime},
		"until told not to wait":   {time.Hour, 3 * time.Second, 3 * time.Second},
		"where nothing is in hand": {0, time.Hour, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				left := make(chan struct{})
				defer time.AfterFunc(tc.over, func() { close(left) }).Stop()
				ctx, cancel := context.WithTimeout(t.Context(), tc.hurried)
				defer cancel()
				began := time.Now()
				awaitEmail(ctx, left)
				if waited := time.Since(began); waited != tc.waits {
					t.Errorf("the drain waited %s, want %s", waited, tc.waits)
				}
			})
		})
	}
	never := &Engine{}
	awaitEmail(t.Context(), never.leaveEmail())
	never.stopEmail()
	never.kickEmail()
}
