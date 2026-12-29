package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
)

// AGENTS' EMAIL ON ONE NODE (internal/email says what it is). Whether the company has it at
// this moment is [Engine.emailOn], which is asked again right before every step that can't
// be taken back: a yes to a sender, an email handed to an agent, one that leaves. What runs
// because of it stands in the two lists below, a line for each worker and each test, whose
// code is in a file of its own; emailloop.go runs them.

// emailPart is a node's part in the company's email.
type emailPart struct {
	stop    emailStop    // its copy of the company's stop (emailstop.go)
	loop    emailLoop    // what runs its workers (emailloop.go)
	server  emailServer  // what its tests found, and so how its door stands (emailtests.go)
	checks  emailChecks  // who waits for a checking model, and how each was tried (emailmodels.go)
	signing emailSigning // its copy of the key emails are signed with (emailkeys.go)
	judged  emailJudged  // what the DNS said of the company's entries (emailready.go)
	port    emailPort    // its way out, at port 25 or by a relay, and its containers' (emailport.go, emailrelay.go)
	// entrance is its own port, where other mail servers come in (emaildoor.go), and told what an
	// operator hears of the email that doesn't come (emailtold.go).
	entrance emailEntrance
	told     emailTold
	slow     emailSlow    // whose mail servers keep its deliveries waiting (emailsteps.go)
	backlog  emailBacklog // what waits for its loop, as it was measured last (emailwaits.go)
	unread   emailUnread  // the emails whose text its loop fails to read (emailwake.go)

	// workers, tests, book, people, road and world stand in for the lists below, for the company's
	// book ([Engine.EmailBook]) and its accounts ([Engine.emailPeople]), for the way straight to a
	// receiver ([Engine.emailRoad]) and for who is outside, for a test of the engine.
	workers []emailWorker
	tests   []emailTest
	book    allEmails
	people  emailPeople
	road    emailRoad
	world   *emailWorld
}

// emailNeed is what has to hold for a worker to run.
type emailNeed string

const (
	// emailNeedsNothing: it runs whatever the switch says.
	emailNeedsNothing emailNeed = "nothing"
	// emailNeedsOn: the company has email ([Engine.emailOn]).
	emailNeedsOn emailNeed = "on"
	// emailNeedsSafe: the company has email, and it is safe to work on it here, behind a shut door too
	// ([emailServer.works]).
	emailNeedsSafe emailNeed = "safe"
	// emailNeedsOpen: the company has email, and this node's door is open.
	emailNeedsOpen emailNeed = "open"
)

// emailWorker is one part of email that a node does by itself.
type emailWorker struct {
	name string
	need emailNeed

	// run starts what is due and comes back. It is called as soon as its need holds, at
	// every kick ([Engine.kickEmail]) and every minute, never while the call before is still
	// in it. Its error is logged, so it says nothing out of an email.
	//
	// ctx ENDS THE MOMENT THE NEED DOES or the node leaves, in the middle of a run too, and
	// nothing begins after it. What it started and can't end at any moment, as a delivery
	// whose last bytes are out, goes on under work, which ends [emailStopTime] later, or
	// with the node.
	run func(ctx, work context.Context) error

	// stop comes back once nothing is left of what run started. It is called when the need
	// is over and run has come back, with run's work, and run is not called until it has.
	// Nil for a worker that starts nothing.
	stop func(work context.Context)
}

// emailTest is one thing that has to be so before a mail server takes email, or sends any.
type emailTest struct {
	name string
	// where is which nodes ask it.
	where emailWhere
	// always is one asked every minute while the door is open too, not every hour.
	always bool
	// shuts is one whose no shuts an open door. The no of any other keeps a shut one shut, but for
	// one that is out.
	shuts bool
	// safe is one that says whether the work on emails is safe here, whichever way they came: an agent
	// runs beside others, a process opens or carries one. The loop goes by these ([emailNeedsSafe]), and
	// behind a shut door by the address too: where the name doesn't lead, hardly anything is asked
	// ([emailServer.leaveOut]). The others are about taking an email, checking one or sending one.
	safe bool
	// sends is one whose no holds back sending, also where it shuts nothing
	// ([Engine.emailSendingHeld]), and out one that is about the way out alone: it keeps no door
	// shut. A server whose address outwards has changed goes on taking email behind a load balancer,
	// and sends again once the entries fit.
	sends, out bool
	// straight is, among those that send, the one about what each try needs on the way straight to a
	// receiver's own mail server. ANYTHING BUT ITS YES HOLDS BACK SENDING there, since a try without it comes
	// to nothing. It holds back nothing that a relay takes, whose name the machine's own resolver looks up.
	straight bool
	// within ends one that hangs, [emailTestTime] where zero.
	within time.Duration
	// run asks. It answers no only where it knows, heeds ctx, and leaves the name out.
	run func(ctx context.Context) coord.MailTest
}

// emailWhere is which nodes ask a test.
type emailWhere string

const (
	// emailWhereChosen: a mail server that `email.server_name` points to, as the test
	// `address` says, or may point to. The others wait for that test alone while their door is
	// shut. Nobody meant them to take email, so nothing else about them is anybody's trouble but
	// a lock that didn't hold ([Engine.emailTriesOn]).
	emailWhereChosen emailWhere = ""
	// emailWhereServer: every node that can be a mail server.
	emailWhereServer emailWhere = "server"
	// emailWhereNode: every node of the fleet. One that can't be a mail server tells the
	// others what it found, and has no door.
	emailWhereNode emailWhere = "node"
)

// emailWorkers is every worker a node has: a line for each, beside the tests, each of which
// is asked by one of its own, so none waits for another.
func (e *Engine) emailWorkers() []emailWorker {
	if e.email.workers != nil {
		return e.email.workers
	}
	workers := []emailWorker{
		e.emailKeeper(),
		e.emailDoorWorker(),
		e.emailLoopWorker(e.emailLanes),
		e.emailIdleWorker(e.emailLanes),
		e.emailWaiter(),
	}
	for _, t := range e.emailTests() {
		workers = append(workers, e.emailAsker(t))
	}
	return workers
}

// emailTests is every test of a mail server, in the order a person reads them.
func (e *Engine) emailTests() []emailTest {
	if e.email.tests != nil {
		return e.email.tests
	}
	return []emailTest{
		{name: "builds", always: true, shuts: true, safe: true, run: e.testEmailBuilds},
		{name: "settings", always: true, shuts: true, safe: true, run: e.testEmailSettings},
		// EVERY MINUTE, as `room` too, since nobody's email comes in while one of them says no, and an operator
		// has to hear of it ([TakesEmail]). Hardly any test of a model asks the model itself.
		{name: emailModelTest, always: true, run: func(ctx context.Context) coord.MailTest { return e.testCheckModel(ctx, false) }},
		{name: emailSecondModelTest, always: true, run: func(ctx context.Context) coord.MailTest { return e.testCheckModel(ctx, true) }},
		// EVERY MINUTE for the same reason, and in front of the three that can't tell while nobody answers it.
		{name: emailNamesTest, always: true, sends: true, straight: true, run: e.testEmailNames},
		// EVERY MINUTE as well: every email goes where the name leads. It is a question or two to the DNS.
		{name: emailAddressTest, where: emailWhereServer, always: true, sends: true, run: e.testEmailAddress},
		{name: "dns", sends: true, out: true, run: e.testEmailEntries},
		{name: "reverse_name", sends: true, out: true, run: e.testEmailReverse},
		// ASKED EVERY MINUTE, and each keeps what it found for an hour by itself: so it is renewed
		// in time, and whoever changes the containers hears of it at once.
		{name: emailOutTest, always: true, sends: true, out: true, run: e.testEmailOut},
		{name: emailBoxesTest, where: emailWhereNode, always: true, shuts: true, safe: true, within: podsTestTime, run: e.testEmailBoxes},
		{name: emailOthersTest, always: true, shuts: true, safe: true, run: e.testEmailOthers},
		{name: emailPortTest, always: true, shuts: true, run: e.testEmailPort},
		{name: emailLockTest, shuts: true, safe: true, run: e.testEmailLock},
		{name: "memory", safe: true, run: e.testEmailMemory},
		{name: emailRoomTest, always: true, run: e.testEmailRoom},
	}
}

// EmailOff is one reason why the company has no email at this moment.
type EmailOff struct {
	Why EmailOffWhy `json:"why"`
	// Said is the reason in a sentence for a person, and Do what to do about it, empty
	// where the reason says so itself or nothing is to be done.
	Said string `json:"said"`
	Do   string `json:"do,omitempty"`
}

// Error is the reason as an error says it.
func (o *EmailOff) Error() string { return "agents' email is off: " + o.Said }

// EmailOffWhy names an [EmailOff].
type EmailOffWhy string

// The reasons, in the order they are looked at.
const (
	EmailOffNoCompany  EmailOffWhy = "no_company"
	EmailOffVersion    EmailOffWhy = "version"
	EmailOffSwitch     EmailOffWhy = "switch"
	EmailOffSettings   EmailOffWhy = "settings"
	EmailOffStopped    EmailOffWhy = "stopped"
	EmailOffStopUnread EmailOffWhy = "stop_unread"
	EmailOffHeld       EmailOffWhy = "held"
	EmailOffHoldUnread EmailOffWhy = "hold_unread"
)

// emailOn is nil while the company has email: the settings this node runs have it on and
// break no rule of it, nobody stopped it, and the company is not on hold. Otherwise it is
// the first reason why not, an [EmailOff].
//
// WHAT THIS NODE HASN'T READ IS A NO, never the yes of an empty answer. All of it is in
// memory, so whoever is about to do something asks at that very moment.
func (e *Engine) emailOn() error {
	if off := e.emailOffs(); len(off) > 0 {
		return &off[0]
	}
	return nil
}

// emailOffs is every reason why the company has no email at this moment, none while it has.
func (e *Engine) emailOffs() []EmailOff {
	var off []EmailOff
	c := e.Company()
	switch {
	case c == nil || c.Config == nil:
		off = append(off, EmailOff{EmailOffNoCompany, "This node runs no company yet.", "Give it a company's settings."})
	case !config.EmailRuns():
		off = append(off, EmailOff{EmailOffVersion, config.EmailDoesNotRun, ""})
	case !c.Config.Email.Enabled:
		off = append(off, EmailOff{EmailOffSwitch, "Email is off in the company's settings.",
			"An administrator turns it on there, with `email.enabled: true` or `crewlet email on`."})
	default:
		off = append(off, c.emailRules()...)
	}
	switch stop, known := e.emailStopped(); {
	case !known:
		off = append(off, EmailOff{EmailOffStopUnread, "This node hasn't read yet whether somebody stopped email.",
			"It asks again by itself. If this lasts, look at the coordination store."})
	case stop != nil:
		off = append(off, EmailOff{EmailOffStopped, "Email is stopped.",
			"An administrator lifts the stop with `crewlet email resume`."})
	}
	switch hold, known := e.companyHeld(); {
	case !known:
		off = append(off, EmailOff{EmailOffHoldUnread, "This node hasn't read yet whether the company is on hold.",
			"It asks again by itself. If this lasts, look at the coordination store."})
	case hold != nil:
		off = append(off, EmailOff{EmailOffHeld, fmt.Sprintf("The company is on hold (%s).", hold.Reason),
			"Email goes on when whatever runs the company lifts the hold."})
	}
	return off
}

// emailRulesOf is each rule of email that one epoch's settings break, as rules reports
// them, asked once and at the first question.
//
// ASKED AGAIN of the settings a node runs, since a write is refused for breaking one and an
// apply isn't. And CONTAINED for the same reason: a defect in a rule shows here first, where
// it would end every node that runs the revision, at each start again. One that breaks off
// is a no like the rest.
func (e *Engine) emailRulesOf(ctx context.Context, rules func() error) func() []EmailOff {
	return sync.OnceValue(func() (off []EmailOff) {
		if err := e.emailStep(ctx, "rules", func(context.Context) error {
			for _, p := range config.Problems(rules()) {
				off = append(off, EmailOff{EmailOffSettings, p.Message, ""})
			}
			return nil
		}); err != nil {
			off = append(off, EmailOff{EmailOffSettings, "Crewlet can't tell whether these settings keep the " +
				"rules of email, for a defect of its own that the server's log names.", ""})
		}
		return off
	})
}

// EmailState is how the company's email stands, as a node has it.
type EmailState struct {
	// Enabled is the switch in the settings the node runs.
	Enabled bool
	// Off is every reason why the company has no email at this moment, none while it has.
	Off []EmailOff
	// Stop is the stop that stands, nil for none.
	Stop *coord.EmailStop
	// Domain is the mail domain in the settings, empty while they name none. Until then no agent
	// and no system has an address.
	Domain string
	// Entries is what the company's email needs in the DNS, and how it stands there: as soon as
	// the settings name a mail domain, with email off too. None before this node has read the key.
	Entries []EmailEntry
	// Systems are the systems that the settings list, with the address of each.
	Systems []EmailSystem
	// WayIn is whether other mail servers get in, and Budgets how much of each budget is used up,
	// both off the book of all emails: nil while the settings have email off. Budgets is nil too where
	// the book doesn't say what is used up.
	WayIn   *EmailWayIn
	Budgets []EmailBudget
}

// EmailState is how the company's email stands: what this node goes by, which is in its
// memory, and the stop itself OFF THE STORE, for whoever lifts it. The node's own copy can be
// unread or a moment behind, and "none stands" has to be so.
func (e *Engine) EmailState(ctx context.Context) (EmailState, error) {
	stop, stands, err := e.backends.Fleet.EmailStop(ctx)
	if err != nil {
		return EmailState{}, fmt.Errorf("engine: read whether somebody stopped email: %w", err)
	}
	c := e.Company()
	state := EmailState{Off: e.emailOffs(), Systems: e.emailSystems(ctx, c)}
	if c != nil && c.Config != nil {
		state.Enabled, state.Domain = c.Config.Email.Enabled, string(c.Config.Email.Domain)
	}
	if stands {
		state.Stop = &stop
	}
	// THE BOOK AND THE DNS SIDE BY SIDE: each may take five seconds to say nothing, and `crewlet email
	// status` gives this node ten for all of it.
	var asked sync.WaitGroup
	if state.Enabled && c.Config.EmailOn() {
		asked.Go(func() { state.WayIn, state.Budgets = e.emailInBook(ctx) })
	}
	state.Entries, err = e.emailEntries(ctx, c)
	asked.Wait()
	if err != nil {
		return EmailState{}, fmt.Errorf("engine: read which servers the company has: %w", err)
	}
	return state, nil
}

// EmailIsOff is whether no node of the company has email at this moment, for whoever is about
// to do what is right only then and can't be taken back. An error is that nobody can tell.
//
// NOT WHAT THIS NODE GOES BY ([Engine.emailOn]), which is a no as soon as anything is unread or
// broken here: its copy of the stop can be a moment behind, the settings it runs can be old
// ones, and another build may have email where this one can't. So a yes is a stop or a hold read
// off the store now, or the switch of the revision the fleet is on.
func (e *Engine) EmailIsOff(ctx context.Context) (bool, error) {
	_, stopped, err := e.backends.Fleet.EmailStop(ctx)
	if err != nil {
		return false, fmt.Errorf("engine: read whether somebody stopped email: %w", err)
	}
	limits, _, err := e.backends.Fleet.OperatorLimits(ctx)
	if err != nil {
		return false, fmt.Errorf("engine: read whether the company is on hold: %w", err)
	}
	if stopped || limits.Held() {
		return true, nil
	}
	company, err := e.servedFleetRevision(ctx)
	if err != nil {
		return false, err
	}
	return !company.Config.Email.Enabled, nil
}

// mailServer reports whether this node can be one of the company's mail servers. It takes an
// email into the company's records itself, so it holds them: its settings refuse the role
// without `data`.
func (e *Engine) mailServer() bool { return e.profile.RunsMail() }

// EmailNoServer is said where no server that runs can be a mail server. ONLY WHAT RUNS IS SEEN, so the
// one that is missing may be there and down.
const EmailNoServer = "No server that runs now has the role `mail`. Start one that has it, or add `mail` to `node.roles` in the " +
	"own settings of one that has `data`, and restart it."

// emailCarries is what this build can do with the work an email starts
// ([coord.MailStatus.Carries]): nothing in a version that can't run email, else 1, and one more for
// each thing that a later build can do. A server leaves an address that it doesn't know to one that
// carries more ([emailWho.Target]).
func emailCarries() int {
	if config.EmailRuns() {
		return 1
	}
	return 0
}
