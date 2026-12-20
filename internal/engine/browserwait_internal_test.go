package engine

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/toolname/toolnametest"
	"github.com/crewlet/crewlet/internal/tools"
)

// browserWaitCompany is two seats on one model: web, whose role the case
// gives a browser, and dev, whose role has none.
const browserWaitCompany = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: Web
    handle: web
    llm: zulu
  - name: Dev
    handle: dev
    llm: zulu
`

// browserWaitEpoch is [browserWaitCompany] as an engine's running epoch, its
// builtins built, on an engine with no tracker of its own.
func browserWaitEpoch(t *testing.T) (*Engine, *Company) {
	t.Helper()
	c, err := NewCompany(parseCompany(t, browserWaitCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	// THE BROWSER ON THE ROLE ALONE: the seat's box is never launched, so no
	// cell need run one.
	c.Org.AgentSeatByHandle("web").Sandbox = &org.RoleSandbox{Browser: true}
	e := &Engine{backends: &Backends{}}
	e.epoch.current.Store(c)
	if err := e.equip(t.Context(), c); err != nil {
		t.Fatalf("equip: %v", err)
	}
	return e, c
}

// WAIT_FOR_BROWSER IS OFFERED ONLY ON A BROWSER SEAT'S EXECUTOR SURFACE: the
// epoch's builtins build it (equip) outside every seat's registry, and
// RunnerFor hands it to the executor run of a seat whose role has a browser
// and to no other seat's, whose box has no browser a person can take. Read
// off what each seat's executor run is handed, as the bridge serves it.
//
// Mutations, each red: hand it to every seat's run; build it nowhere;
// register it with the builtins.
func TestWaitForBrowserIsOfferedOnlyOnABrowserSeatsExecutorSurface(t *testing.T) {
	t.Parallel()
	_, c := browserWaitEpoch(t)
	if _, registered := c.Tools.Lookup(builtin.WaitForBrowserTool); registered {
		t.Errorf("every seat's registry holds %s", builtin.WaitForBrowserTool)
	}
	for handle, browses := range map[string]bool{"web": true, "dev": false} {
		shown := shownTools(t, c, handle, c.Tools)
		if !slices.Contains(shown, builtin.LookupColleagueTool) {
			t.Fatalf("%s's run was handed %v: the recorder saw no surface at all", handle, shown)
		}
		if slices.Contains(shown, builtin.WaitForBrowserTool) != browses {
			t.Errorf("%s (a browser: %v) was handed %s: %v", handle, browses, builtin.WaitForBrowserTool,
				slices.Contains(shown, builtin.WaitForBrowserTool))
		}
	}
}

// foundersCompany puts a founder above the launched seat through an agent that
// manages it, the shape of a company a person runs through agents.
func foundersCompany(e *Engine) {
	o := e.Company().Org
	o.Roles = append(o.Roles,
		&org.Role{Name: "CTO", DeclaredHandle: "agent-cto", Manages: []string{"swe"}},
		&org.Role{Name: "Founder", DeclaredHandle: "jane-founder", Kind: org.KindHuman,
			Manages: []string{"agent-cto"}})
}

// browserParagraph is what a launched run's standing instructions say of its
// ready browser.
func browserParagraph(t *testing.T, job screenedLaunch) string {
	t.Helper()
	_, told, found := strings.Cut(job.run.System, "**Your browser.**")
	if !found {
		t.Fatalf("the run is told nothing of its browser:\n%s", job.run.System)
	}
	told, _, _ = strings.Cut(told, "\n")
	return told
}

// A RUN IS TOLD WHICH PEOPLE LEAD IT, AND NEVER AN AGENT THAT DOES: a founder
// who runs the company through an agent may take the browser of a seat that
// agent manages, and the agent may not, though the rest of the run's
// instructions names the agent alone. A run that no person leads is told that
// only an administrator can take it, and of no people who lead it.
//
// Mutations, each red: hand the launch nobody who leads the seat; name the
// agents that lead it too; tell a run no person leads that the people who lead
// it can take its browser, or to ask them for an approval.
func TestARunIsToldWhichPeopleMayTakeItsBrowser(t *testing.T) {
	t.Parallel()
	ready := ensureReady(browser.ExpectedChromiumVersion, "expected")
	led := launchScreened(t, true, ready, foundersCompany)
	told := browserParagraph(t, led)
	if !strings.Contains(told, "ask the people who lead you (jane-founder) with ") ||
		!strings.Contains(told, "The people who lead you can take control of your browser from the dashboard.") {
		t.Errorf("a run a founder leads through an agent is not told that she may take its browser:\n%s", told)
	}
	if strings.Contains(told, "agent-cto") {
		t.Errorf("the run is told to ask the agent that manages it, which can never take a browser:\n%s", told)
	}
	if !strings.Contains(led.run.System, "Your manager: agent-cto.") {
		t.Fatalf("the premise: the rest of the run's instructions does not name the agent that manages it:\n%s",
			led.run.System)
	}
	told = browserParagraph(t, launchScreened(t, true, ready, nil))
	if !strings.Contains(told, "Only an administrator can take control of your browser, from the dashboard.") ||
		strings.Contains(strings.ToLower(told), "people who lead you") {
		t.Errorf("a run no person leads is not told that only an administrator can take its browser, or is told "+
			"of people who lead it:\n%s", told)
	}
}

// A RUN IS TOLD OF ITS BROWSER WITH NO TOOL IT LACKS, whatever tracker its
// company runs: every tool the browser paragraph of a launched run's standing
// instructions names is one its bridge lists it. A seat is offered the comment
// tool only where its company runs Worklet (builtin.Register), so only there
// does the paragraph name it, and withdraw_ask beside it to close its ask,
// which equip builds on the same tracker; the wait and ask_and_wait, which it
// names everywhere, are on every browser seat's surface (RunnerFor). The
// surface is the one the seat's runner hands its launcher.
//
// Mutations, each red: name the comment tool to every run; offer a browser
// seat's run no wait; have the bridge's server name none of the tools it lists.
func TestARunIsToldOfItsBrowserWithNoToolItLacks(t *testing.T) {
	t.Parallel()
	e, c := browserWaitEpoch(t)
	onWorklet := tools.NewRegistry()
	if _, err := builtin.Register(onWorklet, builtin.Deps{
		Authorize:  builtin.Decide(orgchart.Of(c.Org), fleettime.New(nil, nil)),
		Requesters: turnRequesters{engine: e},
		Work: builtin.WorkDeps{Reader: struct{ builtin.WorkReader }{},
			Writer: func(builtin.Actor) builtin.WorkWriter { return nil }},
		Withdraw: builtin.WithdrawDeps{Resolver: func(builtin.Actor) builtin.AskResolver { return nil }},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	for tracker, company := range map[string]struct {
		reg      *tools.Registry
		comments bool
	}{
		"Worklet":         {onWorklet, true},
		"another tracker": {c.Tools, false},
	} {
		surface := handedExecutor(t, c, "web", company.reg).offered()
		job := launchScreenedOffering(t, true, ensureReady(browser.ExpectedChromiumVersion, "expected"),
			foundersCompany, surface)
		told := browserParagraph(t, job)
		words := strings.FieldsFunc(told, func(r rune) bool {
			return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		listed := job.run.MCPServers[config.ToolServerName].Tools
		for _, tool := range toolnametest.Names(t) {
			// A NAME WITH NO UNDERSCORE is an English word too, which the
			// paragraph may hold as one.
			if strings.Contains(tool, "_") && slices.Contains(words, tool) && !slices.Contains(listed, tool) {
				t.Errorf("a run of a company on %s is told of %s, which its bridge lists no such run: %v\n%s",
					tracker, tool, listed, told)
			}
		}
		for _, tool := range []string{builtin.CommentOnWorkTool, builtin.WithdrawAskTool} {
			if slices.Contains(words, tool) != company.comments {
				t.Errorf("a run of a company on %s is told of %s: %v, want %v:\n%s", tracker, tool,
					!company.comments, company.comments, told)
			}
		}
	}
}

// A RUN'S WAIT IS ANSWERED BY THE CONTROL OF THE JOB THAT CALLS: on the node
// whose bridge serves the job, the desk `wait_for_browser` waits at finds the
// job's control by the run's seat, its run and its job, as the input server
// finds it, so a person's live take of that job's browser is what a wait at
// its bound answers, naming them. A job the bridge does not serve, another
// job's or another seat's, is one whose browser Crewlet cannot tell of: never
// one nobody took, which the model would read as nothing to wait for. A turn
// naming no agent seat is a fault, never an answer.
//
// Mutations, each red: find the control by another seat; answer a job the
// bridge does not serve as one nobody can take; answer a seatless turn.
func TestARunsWaitIsAnsweredByTheControlOfTheJobThatCalls(t *testing.T) {
	t.Parallel()
	// ARMED BEFORE IT LAUNCHES THE JOB, as New arms a node, so the job's hub
	// is opened with its control.
	var leases *coordmemory.Backend
	job := launchScreened(t, true, ensureReady(browser.ExpectedChromiumVersion, "expected"),
		func(e *Engine) { leases = armScreenedNode(t, e) })
	e := job.engine
	row := holdScreenedSeat(t, job, leases)
	seat, launch := uuid.MustParse(row.AgentID), uuid.MustParse(job.launch)
	swe, other := &org.Role{Name: "SWE"}, &org.Role{Name: "QA"}
	acme := &org.Organization{Name: "Acme", Roles: []*org.Role{swe, other}}
	turn := &turnctx.Turn{RunID: job.turn, Seat: swe, Org: acme}
	if turn.AgentID() != row.AgentID {
		t.Fatalf("the premise: the case's turn is seat %s's, not the job's %s", turn.AgentID(), row.AgentID)
	}
	owner := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
		Take: uuid.New()}
	taken, _, err := leases.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: launch,
		Turn: uuid.New(), Seat: seat, Owner: owner, Holder: coord.BrowserControlHolder{Seat: "jane"}},
		coord.BrowserControlTTL)
	if err != nil || taken.Current == nil {
		t.Fatalf("take the job's browser: %v", err)
	}
	opened, _ := e.bridge.ScreenOf(seat, job.turn, job.launch)
	if opened == nil {
		t.Fatal("the node's bridge holds no browser of the job")
	}
	heldAt(t, opened, taken.Current.Epoch)

	desk := runBrowserWaits{engine: e}
	got, err := desk.Wait(t.Context(), turn, job.launch, 0)
	if err != nil || got.Outcome != control.OutcomeStillHeld || len(got.Ends) != 0 ||
		!strings.HasPrefix(got.Next, "jane has had your browser since ") {
		t.Errorf("the job's own wait answered %+v (%v), want jane still holding its browser", got, err)
	}
	for name, asked := range map[string]struct {
		turn   *turnctx.Turn
		launch string
	}{
		"another job of the run": {turn, uuid.NewString()},
		"another seat's run":     {&turnctx.Turn{RunID: job.turn, Seat: other, Org: acme}, job.launch},
	} {
		got, err := desk.Wait(t.Context(), asked.turn, asked.launch, 0)
		if err != nil || got.Outcome != control.OutcomeUnavailable {
			t.Errorf("a wait from %s answered %+v (%v), want %s", name, got, err, control.OutcomeUnavailable)
		}
	}
	if got, err := desk.Wait(t.Context(), &turnctx.Turn{RunID: job.turn}, job.launch, 0); !errors.Is(err,
		mcpbridge.ErrSeatless) {
		t.Errorf("a wait from a turn naming no agent seat answered %+v (%v), want %v", got, err,
			mcpbridge.ErrSeatless)
	}
}

// A RUN'S WAIT SAYS NOBODY CAN TAKE ITS BROWSER ONLY WHERE NOBODY IS OFFERED
// IT, AND AT ONCE: a browser seat's job whose ensure answered withheld, or
// ready below the floor, has a hub that never serves, so nothing relays; a
// node whose store offers no control class serves its hub no control. Each
// wait, even past its bound, says nobody can take the browser, never that
// nobody took it, and the node's one reader offers none to a reader whose take
// is admitted, though the last one's box checked in holding. A box that holds,
// on a node following control, is offered, its wait never saying so.
//
// Mutations, each red: drop the serving check; answer a served job with no
// control as unknown; answer every wait as one nobody can take; offer a ready
// browser that tells no control.
func TestARunsWaitSaysNobodyCanTakeItsBrowserOnlyWhereNobodyIsOfferedIt(t *testing.T) {
	t.Parallel()
	withheld := "crewlet-browser-ensure/1 withheld reason=chromium_missing cause=not_found"
	below := ensureReady(fmt.Sprintf("%d.0.7000.10", browser.MinChromiumMajor-1), "untested")
	ready := ensureReady(browser.ExpectedChromiumVersion, "expected")
	for name, c := range map[string]struct {
		ensure   string
		controls bool
		offered  bool
	}{
		"withheld":                    {withheld, true, false},
		"ready below the floor":       {below, true, false},
		"a node following no control": {ready, false, false},
		"a box that holds":            {ready, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leases := coordmemory.New()
			job := launchScreened(t, true, c.ensure, func(e *Engine) {
				// A STORE OFFERING NO CONTROL CLASS hides the memory store's.
				var store coord.Backend = struct{ coord.Backend }{leases}
				if c.controls {
					store = leases
				}
				armScreenedNodeOn(t, e, store)
			})
			row := holdScreenedSeat(t, job, leases)
			swe := &org.Role{Name: "SWE"}
			turn := &turnctx.Turn{RunID: job.turn, Seat: swe, Org: &org.Organization{Name: "Acme",
				Roles: []*org.Role{swe}}}
			if turn.AgentID() != row.AgentID {
				t.Fatalf("the premise: the case's turn is seat %s's, not the job's %s", turn.AgentID(), row.AgentID)
			}
			if c.ensure == ready {
				checkInHolding(t, job)
			}
			st, err := job.engine.BrowserReader().View(t.Context(), screen.ViewQuery{Run: row, Found: true,
				TurnID: row.TurnID, LaunchID: uuid.MustParse(job.launch), Viewer: uuid.New(), TakeAdmitted: true})
			if err != nil || st.MayControl != c.offered {
				t.Errorf("the node's reader told %s, offering the browser %v (%v), want offering it %v", st.Outcome,
					st.MayControl, err, c.offered)
			}
			got, err := runBrowserWaits{engine: job.engine}.Wait(t.Context(), turn, job.launch, 0)
			want := control.Untakable()
			untakable := err == nil && got.Outcome == want.Outcome && got.Next == want.Next && got.Ends != nil &&
				len(got.Ends) == 0
			if untakable == c.offered {
				t.Errorf("a wait answered %+v (%v), saying nobody can take the browser %v, want %v", got, err,
					untakable, !c.offered)
			}
		})
	}
}

// checkInHolding has job's box check in through its own browser routes as one
// this build launches does once its relay posted its state ([checkinScreen]):
// its supervisor answering, the hold named among what it plays.
func checkInHolding(t *testing.T, job screenedLaunch) {
	t.Helper()
	if status, code := postScreenState(t, job.client, job.endpoint); status != http.StatusNoContent {
		t.Fatalf("the relay's state was answered %d %q", status, code)
	}
	checkinScreen(t, job.client, job.endpoint, job.launch)
}
