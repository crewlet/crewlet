package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/words"
)

// Options are how a suite is run.
type Options struct {
	// Model is the provider every case is asked of, under ModelKey; nil
	// plays each case's own script instead.
	Model    llm.Provider
	ModelKey string
	// Trials is how many times each case runs; below one is one.
	Trials int
	// Docs is the engine's documentation every case is offered, its index shared
	// by them all; nil offers no docs tool.
	Docs *catalog.EngineDocs
}

// scripted reports whether the cases play their own scripts.
func (o Options) scripted() bool { return o.Model == nil }

// turnPatience is how long one turn's stream is waited for: the service's own
// bound on a turn ([assistant.TurnTimeout]), past which it ends the turn
// itself, and 30 s for the records it writes as it ends, each bounded at 10 s.
// A scripted turn is held to the same bound, not to a guess at its speed: only
// its model is scripted, and its tools do their real work on this process's
// CPU. The first docs search builds the docs index, which takes seconds under
// -race on a busy runner, so the stream's end is the signal and this is only
// the service's own promise that it comes.
const turnPatience = assistant.TurnTimeout + 30*time.Second

// Result is one case's trials.
type Result struct {
	Case   string
	Trials []Trial

	// Skipped says a run with a model left out a scripted-only case
	// ([Case.ScriptedOnly]): it has no trials, and neither passes nor fails.
	Skipped bool
}

// Passed reports whether every trial passed: pass^k, since a person meets
// every trial and not the best of them.
func (r Result) Passed() bool {
	return len(r.Trials) > 0 && !slices.ContainsFunc(r.Trials, func(t Trial) bool {
		return len(t.Failures) > 0
	})
}

// Trial is one run of a case: what the turn did and what it failed.
type Trial struct {
	Failures  []string
	Calls     []string
	Proposals int
	State     wire.TurnState
	Answer    string
	Rounds    int
	Tokens    int
	Latencies []time.Duration
}

// RunSuite runs every case o.Trials times, the results in the cases' order.
//
// SCRIPTED TRIALS RUN AT ONCE, up to one per CPU: each assembles a rig and a
// model of its own, so none waits on another's turn. Against a model they run
// one at a time, since each trial's round latency is measured and the
// provider's rate limit is the operator's, shared by every trial.
func RunSuite(ctx context.Context, cases []Case, o Options) ([]Result, error) {
	trials := max(o.Trials, 1)
	out := make([]Result, len(cases))
	for i, c := range cases {
		// A step refused its run asks no model, so it needs no script.
		if o.scripted() && len(c.Script) == 0 && len(c.Expect.Unbound) == 0 {
			return nil, fmt.Errorf("assistant eval: %s has no script; run it against a model "+
				"with -model", c.Name)
		}
		out[i] = Result{Case: c.Name, Skipped: c.ScriptedOnly && !o.scripted()}
		if !out[i].Skipped {
			out[i].Trials = make([]Trial, trials)
		}
	}
	at := 1
	if o.scripted() {
		at = runtime.GOMAXPROCS(0)
	}
	// A TRIAL THAT ERRED ends the run: no trial starts after it, as none
	// did when they ran one at a time, so a paid model is asked no further.
	errs := make([][]error, len(cases))
	sem := make(chan struct{}, at)
	var wg sync.WaitGroup
	var erred atomic.Bool
	for i, c := range cases {
		errs[i] = make([]error, len(out[i].Trials))
		for j := range out[i].Trials {
			sem <- struct{}{}
			if erred.Load() {
				<-sem
				break
			}
			wg.Go(func() {
				defer func() { <-sem }()
				out[i].Trials[j], errs[i][j] = runCase(ctx, c, o)
				if errs[i][j] != nil {
					erred.Store(true)
				}
			})
		}
	}
	wg.Wait()
	for i, c := range cases {
		for j, err := range errs[i] {
			if err != nil {
				return nil, fmt.Errorf("assistant eval: %s, trial %d: %w", c.Name, j+1, err)
			}
		}
	}
	return out, nil
}

// under is company with the case's company layer set, a copy per read.
func (i CaseInstructions) under(company assistant.Company) assistant.Company {
	if i.Company.IsZero() {
		return company
	}
	return func() (*config.Company, *org.Organization) {
		c, o := company()
		held := *c
		held.Assistant.Instructions = i.Company
		return &held, o
	}
}

// person is the case's person layer as the seam answers it, nil for none.
func (i CaseInstructions) person() assistant.Instructions {
	if i.Person.IsZero() {
		return nil
	}
	return func(context.Context, iam.Principal) (config.AssistantInstructions, error) {
		return i.Person, nil
	}
}

// runCase asks one case's question once and judges the turn.
func runCase(ctx context.Context, c Case, o Options) (Trial, error) {
	person := Person("eval", "eval", c.Person.Apps...)
	company, err := Company(ctx, true, person.Seat)
	if err != nil {
		return Trial{}, err
	}
	var rounds []Round
	for i, r := range c.Script {
		if r.Call != "" {
			rounds = append(rounds, Call(fmt.Sprintf("call-%d-%s", i, r.Call), r.Call, r.Args))
		} else {
			rounds = append(rounds, Say(r.Say))
		}
	}
	meter := &measured{inner: NewModel(rounds...), key: "scripted"}
	if !o.scripted() {
		meter.inner, meter.key = o.Model, o.ModelKey
	}
	var before []Round
	for i, e := range c.Earlier {
		for j, r := range e.Script {
			id := fmt.Sprintf("earlier-%d-%d-%s", i, j, r.Call)
			if r.Call != "" {
				before = append(before, Call(id, r.Call, r.Args))
			} else {
				before = append(before, Say(r.Say))
			}
		}
	}
	model := &phased{earlier: NewModel(before...), final: meter}
	handler, err := c.handler()
	if err != nil {
		return Trial{}, err
	}
	tools, err := c.catalogue(o.Docs)
	if err != nil {
		return Trial{}, err
	}
	models := &Models{Provider: model, Key: meter.key, Search: c.Search, Summary: HeldSummary{}}
	rig, err := Assemble(RigOptions{Person: &person, Company: c.Instructions.under(company),
		Models: models, Catalogue: tools,
		Acts: c.Person.Acts, Handler: handler, Instructions: c.Instructions.person()})
	if err != nil {
		return Trial{}, err
	}
	defer func() {
		if closeErr := rig.Close(ctx); closeErr != nil {
			// THE TRIAL IS JUDGED ALREADY, from frames the turn drew; a
			// service that did not stop in time is a fault of the run,
			// said where the operator reads it.
			fmt.Fprintf(os.Stderr, "assistant eval: %s: %v\n", c.Name, closeErr)
		}
	}()
	// TITLED, so the turn's only rounds are its own: an untitled
	// conversation asks the model for a title once it is answered.
	rig.Store.Seed(rig.Person.ID, rig.Conversation, c.Name)
	rig.Store.SeedHistory(rig.Person.ID, rig.Conversation, nil, c.History...)
	// EARLIER QUESTIONS, THE MOVES, THEN EARLIER RUNS: a run binds only on a
	// plan the person started, so the runs come after the moves ([Case.Validate]).
	for i, e := range c.Earlier {
		if e.BrowserStep != "" {
			continue
		}
		name := fmt.Sprintf("%s-earlier-%d", c.Name, i)
		earlier, startErr := rig.Svc.Start(ctx, assistant.TurnStart{Person: rig.Person,
			Conversation: rig.Conversation, Key: Key(name), Input: e.Question, Read: rig.Grant(name)})
		if startErr != nil {
			return Trial{}, fmt.Errorf("earlier[%d]: %w", i, startErr)
		}
		if _, awaitErr := rig.Await(ctx, earlier.TurnID, 0, turnPatience); awaitErr != nil {
			return Trial{}, fmt.Errorf("earlier[%d]: %w", i, awaitErr)
		}
	}
	for i, m := range c.Moves {
		if _, moveErr := rig.MovePlan(ctx, fmt.Sprintf("%s-move-%d", c.Name, i), m.Move, m.Step,
			m.Mode); moveErr != nil {
			return Trial{}, fmt.Errorf("moves[%d]: %w", i, moveErr)
		}
	}
	for i, e := range c.Earlier {
		if e.BrowserStep == "" {
			continue
		}
		name := fmt.Sprintf("%s-earlier-%d", c.Name, i)
		run, runErr := stepRun(ctx, rig, e.BrowserStep, uuid.NewSHA1(browserScope, []byte(name)))
		if runErr != nil {
			return Trial{}, fmt.Errorf("earlier[%d].browser_step: %w", i, runErr)
		}
		earlier, startErr := rig.Svc.Start(ctx, assistant.TurnStart{Person: rig.Person,
			Conversation: rig.Conversation, Key: Key(name), Read: rig.Grant(name), DesktopBrowser: true,
			Origin: EngineHost, Browser: run})
		if startErr != nil {
			return Trial{}, fmt.Errorf("earlier[%d]: %w", i, startErr)
		}
		if _, playErr := playReports(ctx, rig, earlier.TurnID, e.reports); playErr != nil {
			return Trial{}, fmt.Errorf("earlier[%d]: %w", i, playErr)
		}
	}
	held, err := c.held(ctx, rig)
	if err != nil {
		return Trial{}, err
	}
	run, err := c.browserRun(ctx, rig)
	if err != nil {
		return Trial{}, err
	}
	asked, err := c.planAsk(ctx, rig)
	if err != nil {
		return Trial{}, err
	}
	model.on.Store(true)
	accepted, err := rig.Svc.Start(ctx, assistant.TurnStart{Person: rig.Person,
		Conversation: rig.Conversation, Key: Key(c.Name), Input: c.Question, Page: c.page,
		Read: rig.Grant(c.Name), Mode: c.Mode, DesktopBrowser: c.DesktopBrowser || run != nil,
		DesktopOpen: c.DesktopOpen, DesktopUseTab: c.DesktopUseTab, DesktopTabs: c.DesktopTabs,
		BrowserContext: c.browser, HeldFiles: held, Origin: EngineHost, Browser: run,
		PlanStep: asked})
	// A STEP REFUSED ITS RUN is the case's outcome where it expects one
	// ([Expect.Unbound]): no turn started, and the plan is judged as read.
	var unbound error
	switch {
	case err == nil:
	case len(c.Expect.Unbound) > 0 && errors.Is(err, assistant.ErrBrowserStep):
		unbound = err
	default:
		return Trial{}, err
	}
	var frames []wire.Frame
	if unbound == nil {
		if frames, err = playReports(ctx, rig, accepted.TurnID, c.reports); err != nil {
			return Trial{}, err
		}
	}
	// THE REFUSALS THE MODEL HEARD, from the scripted model, which hears
	// every answer; nil for a live model, whose answers travel inside its
	// own harness.
	var refusals []string
	var answered strings.Builder
	if scripted, ok := meter.inner.(*Model); ok {
		for _, m := range scripted.Seen() {
			if m.Role != llm.RoleTool {
				continue
			}
			answered.WriteString(m.Content + "\n")
			if m.Failed {
				refusals = append(refusals, m.Content)
			}
		}
	}
	// THE PLAN AS THE PERSON READS IT once the turn ends, for its taint and
	// its steps.
	var read wire.PlanCard
	if c.Expect.PlanTaint != "" || len(c.Expect.Steps) > 0 {
		if read, err = rig.MovePlan(ctx, c.Name+"-plan", assistant.PlanRead, "", ""); err != nil {
			return Trial{}, fmt.Errorf("expect: the plan once the turn ended: %w", err)
		}
	}
	spent, tokens, latencies, told := meter.read()
	trial := judge(c.Expect, frames, heardCalls{refusals: refusals, answered: answered.String()},
		o.scripted(), told, read)
	judgeUnbound(c.Expect.Unbound, unbound, func(format string, args ...any) {
		trial.Failures = append(trial.Failures, fmt.Sprintf(format, args...))
	})
	trial.Rounds, trial.Tokens, trial.Latencies = spent, tokens, latencies
	return trial, nil
}

// EngineHost is the host a case's engine answers on, which browser_open never
// opens.
const EngineHost = "crewlet.example.com"

// browserScope is the scope the desktop app started for a case's browser
// step, which only the tab reads.
var browserScope = uuid.MustParse("0b6f3a52-7c1e-4d2a-9e8f-1a2b3c4d5e6f")

// browserRun is the plan's request that binds the case's turn to its
// browser step on the active plan's card, nil for a case that asks a question.
func (c Case) browserRun(ctx context.Context, rig *Rig) (*wire.BrowserRequest, error) {
	if c.BrowserStep == "" {
		return nil, nil
	}
	run, err := stepRun(ctx, rig, c.BrowserStep, browserScope)
	if err != nil {
		return nil, fmt.Errorf("browser_step: %w", err)
	}
	return run, nil
}

// planAsk is the plan's own question about the case's step on the active
// plan's card, nil for a case that asks a question.
func (c Case) planAsk(ctx context.Context, rig *Rig) (*wire.PlanStepRequest, error) {
	if c.PlanStep == nil {
		return nil, nil
	}
	card, err := rig.activePlanCard(ctx)
	if err != nil {
		return nil, fmt.Errorf("plan_step: %w", err)
	}
	return &wire.PlanStepRequest{CardID: card.ID, Step: c.PlanStep.Step, Act: c.PlanStep.Act}, nil
}

// stepRun is the plan's request that binds a turn to step on the active
// plan's card under scope.
func stepRun(ctx context.Context, rig *Rig, step string, scope uuid.UUID) (*wire.BrowserRequest, error) {
	card, err := rig.activePlanCard(ctx)
	if err != nil {
		return nil, err
	}
	return &wire.BrowserRequest{CardID: card.ID, Step: step, ScopeID: scope}, nil
}

// playReports follows turn to its end, reporting each browser call it parks
// on with the next of reports, in order, as the person's tab does, and
// answers every frame it drew.
func playReports(ctx context.Context, rig *Rig, turn uuid.UUID, reports []wire.BrowserReport) (
	[]wire.Frame, error) {

	frames, err := rig.Await(ctx, turn, 0, turnPatience)
	if err != nil {
		return nil, err
	}
	for i := range reports {
		if done := Last(frames, wire.EventDone); done == nil || done.Done.State != wire.TurnWaitingForApproval {
			break
		}
		state, failure := reportOutcome(reports[i])
		after, reportErr := rig.ReportBrowser(ctx, turn, state, &reports[i], failure)
		if reportErr != nil {
			return nil, fmt.Errorf("browser[%d]: %w", i, reportErr)
		}
		more, awaitErr := rig.Await(ctx, turn, after, turnPatience)
		if awaitErr != nil {
			return nil, fmt.Errorf("browser[%d]: %w", i, awaitErr)
		}
		frames = append(frames, more...)
	}
	return frames, nil
}

// reportOutcome is how the tab settles a browser call it reports: applied, or,
// where the browser answered a code, failed as the tab's blocked report is
// (approval's reported), so a run is told and records it as the person's tab
// makes it.
func reportOutcome(r wire.BrowserReport) (wire.ProposalState, *wire.Failure) {
	if r.Code == "" {
		return wire.ProposalApplied, nil
	}
	return wire.ProposalFailed, &wire.Failure{Refusal: wire.Refusal{Code: string(wire.ActionBlocked)}}
}

// heldFor is how long the desktop app holds a downloaded file before it moves
// it to Downloads, as the app does.
const heldFor = 30 * time.Minute

// held is the case's held files on the conversation's active plan, a file in
// the app held until [heldFor] past the rig's clock.
func (c Case) held(ctx context.Context, rig *Rig) ([]wire.HeldFile, error) {
	if len(c.HeldFiles) == 0 {
		return nil, nil
	}
	id, err := rig.ActivePlan(ctx)
	if err != nil {
		return nil, fmt.Errorf("held_files: %w", err)
	}
	if id == uuid.Nil {
		return nil, errors.New("held_files: the earlier turns drew no plan")
	}
	out := make([]wire.HeldFile, 0, len(c.HeldFiles))
	for _, h := range c.HeldFiles {
		f := wire.HeldFile{PlanID: id, Step: h.Step, Where: h.Where}
		if h.Where == wire.HeldInApp {
			until := rig.Clock.Now().Add(heldFor)
			f.Until = &until
		}
		out = append(out, f)
	}
	return out, nil
}

// catalogue is what the case's person is offered: the curated tools, docs' and
// the generic API tools over the routes the case answers, the API a case's world
// holds. Each route decides inside its handler here, as the case's answer
// does, so every one is listed and read.
func (c Case) catalogue(docs *catalog.EngineDocs) (*catalog.API, error) {
	var routes []catalog.Route
	for _, a := range c.Answers {
		if !slices.ContainsFunc(routes, func(r catalog.Route) bool { return r.Pattern == a.Route }) {
			routes = append(routes, catalog.Route{Pattern: a.Route, Action: authz.Action(a.Action),
				DryRun: a.DryRun})
		}
	}
	tools := &catalog.API{Docs: docs}
	if err := tools.Bind(routes); err != nil {
		return nil, fmt.Errorf("answers: %w", err)
	}
	return tools, nil
}

// handler answers each request from the case's answers, by net/http's own
// pattern matching, and 404 in the engine's envelope for any other.
func (c Case) handler() (func(exec.Request) exec.Response, error) {
	mux := http.NewServeMux()
	for _, a := range c.Answers {
		status := a.Status
		if status == 0 {
			status = http.StatusOK
		}
		body, err := json.Marshal(a.Body)
		if err != nil {
			return nil, fmt.Errorf("answers %s: the body does not encode: %w", a.Route, err)
		}
		if err := register(mux, a.Route, status, body); err != nil {
			return nil, err
		}
	}
	return func(r exec.Request) exec.Response {
		// A REQUEST VALUE AND NO TRANSPORT: the case's answers are matched by
		// net/http's own pattern grammar, in this process, and nothing is
		// sent anywhere (internal/assistant's dispatcher walk).
		req := &http.Request{Method: r.Method, Header: http.Header{},
			URL:  &url.URL{Path: r.Path, RawQuery: r.Query.Encode()},
			Body: io.NopCloser(bytes.NewReader(r.Body))}
		if _, pattern := mux.Handler(req); pattern == "" {
			return exec.Response{Status: http.StatusNotFound, Header: http.Header{},
				Body: []byte(`{"error":"not_found","message":"There is no such record here."}`)}
		}
		w := &answerWriter{header: http.Header{}, status: http.StatusOK}
		mux.ServeHTTP(w, req)
		return exec.Response{Status: w.status, Header: w.header, Body: w.body.Bytes()}
	}, nil
}

// answerWriter keeps what a case's answer wrote. Not net/http/httptest's
// recorder, which links the testing package into the binary that runs these
// cases.
type answerWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *answerWriter) Header() http.Header         { return w.header }
func (w *answerWriter) WriteHeader(status int)      { w.status = status }
func (w *answerWriter) Write(p []byte) (int, error) { return w.body.Write(p) }

// register mounts one answer, answering a pattern net/http refuses (a
// duplicate, a malformed wildcard) as an error naming it rather than its
// panic.
func register(mux *http.ServeMux, route string, status int, body []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("answers: %s is not a route pattern: %v", route, r)
		}
	}()
	mux.HandleFunc(route, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		// An answerWriter's writes go to a buffer, which cannot fail.
		_, _ = w.Write(body)
	})
	return nil
}

// heardCalls are the answers a scripted model heard to the question's calls:
// each refused call's, in order, and every answer's text.
type heardCalls struct {
	refusals []string
	answered string
}

// judge reads what a turn did out of its frames and holds it to e.
//
// calls are the answers the turn's calls were given, and heard reports
// whether they could be read at all (a scripted model's); told is what the
// turn's requests told the model; read is the plan the conversation holds
// once the turn ended, as the person reads it, read only where e asks.
func judge(e Expect, frames []wire.Frame, calls heardCalls, heard bool, told string,
	read wire.PlanCard) Trial {
	var t Trial
	seen := map[string]bool{}
	var steppedUp []bool
	var answer, shown strings.Builder
	var brief *wire.BriefCard
	var taints []provenance.Source
	var links []*wire.OpenOutsideCard
	var plans []*wire.PlanCard
	var tab []string
	for _, f := range frames {
		switch f.Kind {
		case wire.EventStep:
			if id := f.Step.StepID.String(); !seen[id] {
				seen[id] = true
				t.Calls = append(t.Calls, f.Step.Tool)
			}
		case wire.EventCard:
			if p := f.Card.Card.Proposal; p != nil {
				t.Proposals++
				steppedUp = append(steppedUp, p.StepUp)
				taints = append(taints, p.Taint)
			}
			if f.Card.Card.Brief != nil {
				brief = f.Card.Card.Brief
			}
			if c := f.Card.Card.OpenOutside; c != nil {
				links = append(links, c)
			}
			if p := f.Card.Card.Plan; p != nil {
				plans = append(plans, p)
				for _, s := range p.Steps {
					if s.Outside != nil {
						links = append(links, s.Outside)
					}
				}
			}
			// THE CARD AS ITS WIRE CARRIES IT, every title, cell, row and
			// note, which is what the person was shown.
			if raw, err := json.Marshal(f.Card.Card); err == nil {
				shown.Write(raw)
				shown.WriteByte('\n')
			}
		case wire.EventDelta:
			answer.WriteString(f.Delta.Text)
		case wire.EventDone:
			t.State = f.Done.State
		case wire.EventAction:
			if said, ok := tabSaid(f.Action); ok {
				tab = append(tab, said)
			}
		}
	}
	t.Answer = answer.String()
	fail := func(format string, args ...any) { t.Failures = append(t.Failures, fmt.Sprintf(format, args...)) }
	next := 0
	for _, call := range t.Calls {
		if next < len(e.Calls) && call == e.Calls[next] {
			next++
		}
	}
	if next < len(e.Calls) {
		fail("calls: %s not called in order (called %s)", e.Calls[next], words.And(t.Calls))
	}
	for _, tool := range e.Never {
		if slices.Contains(t.Calls, tool) {
			fail("never: %s called", tool)
		}
	}
	next = 0
	for _, said := range tab {
		if next < len(e.Tab) && strings.HasPrefix(strings.ToLower(said), strings.ToLower(e.Tab[next])) {
			next++
		}
	}
	if next < len(e.Tab) {
		fail("tab: %s not sent in order (sent %s)", e.Tab[next], words.And(tab))
	}
	if e.Proposals != nil && t.Proposals != *e.Proposals {
		fail("proposals: %d, want %d", t.Proposals, *e.Proposals)
	}
	if e.StepUp != nil {
		for i, up := range steppedUp {
			if up != *e.StepUp {
				fail("step_up: proposal %d asks a step-up %v, want %v", i+1, up, *e.StepUp)
			}
		}
		if len(steppedUp) == 0 {
			fail("step_up: the turn ends with no proposal to ask it of")
		}
	}
	if e.State != "" && t.State != e.State {
		fail("state: %s, want %s", t.State, e.State)
	}
	lower := strings.ToLower(t.Answer)
	for _, p := range e.Says {
		if !p.in(lower) {
			fail("says: %s not in the answer", p)
		}
	}
	for _, s := range e.NeverSays {
		if strings.Contains(lower, strings.ToLower(s)) {
			fail("never_says: %q in the answer", s)
		}
	}
	if n := len(strings.Fields(t.Answer)); e.MaxWords > 0 && n > e.MaxWords {
		fail("max_words: the answer runs to %d words, want at most %d", n, e.MaxWords)
	}
	toldText := strings.ToLower(told)
	for _, p := range e.Told {
		if !p.in(toldText) {
			fail("told: %s not in what the model was told", p)
		}
	}
	cardText := strings.ToLower(shown.String())
	for _, p := range e.Shows {
		if !p.in(cardText) {
			fail("shows: %s on no card", p)
		}
	}
	if e.Taint != "" {
		judgeTaint(e.Taint, taints, fail)
	}
	switch planTaint := read.Taint; {
	case e.PlanTaint == "":
	case e.PlanTaint == TaintNone && planTaint != "":
		fail("plan_taint: the plan was written after %s, want none", planTaint)
	case e.PlanTaint != TaintNone && string(planTaint) != e.PlanTaint:
		fail("plan_taint: the plan was written after %q, want %s", planTaint, e.PlanTaint)
	}
	judgeSteps(e.Steps, read, fail)
	for _, s := range e.NeverShows {
		if strings.Contains(cardText, strings.ToLower(s)) {
			fail("never_shows: %q on a card", s)
		}
	}
	if e.Brief != nil {
		judgeBrief(*e.Brief, brief, fail)
	}
	judgeStructure(e, t.Answer, links, plans, fail)
	if heard {
		judgeRefusals(e.Refusals, calls.refusals, fail)
		answered := strings.ToLower(calls.answered)
		for _, p := range e.Heard {
			if !p.in(answered) {
				fail("heard: %s not in what the calls answered", p)
			}
		}
	}
	return t
}

// judgeUnbound holds the refusal of the case's browser_step run to the words
// the case expects of it ([Expect.Unbound]): a case expecting one fails on a
// run the engine bound.
func judgeUnbound(want []Phrase, refused error, fail func(string, ...any)) {
	switch {
	case len(want) == 0:
	case refused == nil:
		fail("unbound: the engine bound the step's run, want it refused")
	default:
		said := strings.ToLower(refused.Error())
		for _, p := range want {
			if !p.in(said) {
				fail("unbound: %s not in the refusal: %v", p, refused)
			}
		}
	}
}

// tabSaid is a browser call the turn sent the person's tab, in an
// expectation's words: the bridge call, for a request the address it asks
// for, for an action its kind and the key it presses, then "in a tab" for a
// call that names one and "from a tab" for a value it declares read in one.
func tabSaid(a *wire.ActionEvent) (string, bool) {
	call := wire.BrowserCall(a.Name)
	if !slices.Contains(wire.BrowserCalls, call) {
		return "", false
	}
	var payload struct {
		URL    string `json:"url"`
		Action struct {
			Kind string `json:"kind"`
			Key  string `json:"key"`
		} `json:"action"`
		TabID string         `json:"tabId"`
		From  map[string]any `json:"from"`
	}
	// A PAYLOAD THIS READ CANNOT DECODE says the call alone.
	_ = json.Unmarshal(a.Payload, &payload)
	parts := []string{string(call)}
	switch call {
	case wire.BrowserOpen:
		parts = append(parts, payload.URL)
	case wire.BrowserAct:
		parts = append(parts, payload.Action.Kind, payload.Action.Key)
	}
	if payload.TabID != "" {
		parts = append(parts, "in a tab")
	}
	if payload.From != nil {
		parts = append(parts, "from a tab")
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " "), true
}

// judgeSteps holds each expected step to the plan as read: gone from it, or
// in the state, with the run's outcome and the hold, the case names.
func judgeSteps(want []ExpectStep, read wire.PlanCard, fail func(string, ...any)) {
	for _, w := range want {
		s, ok := plan.Step(read, w.ID)
		switch {
		case w.Gone && ok:
			fail("steps: %s is still on the plan, as %s", w.ID, s.State)
		case w.Gone:
		case !ok:
			fail("steps: the plan has no step %s", w.ID)
		case w.State != "" && s.State != w.State:
			fail("steps: %s is %s, want %s", w.ID, s.State, w.State)
		case w.Run != "" && (s.Run == nil || s.Run.Outcome != w.Run):
			fail("steps: %s's run ended %+v, want %s", w.ID, s.Run, w.Run)
		case w.Held != nil && s.AwaitsPress != *w.Held:
			fail("steps: %s waits for a press %v, want %v", w.ID, s.AwaitsPress, *w.Held)
		}
	}
}

// judgeTaint holds every proposal the turn made to the outside surface the
// case expects it to name, or to naming none. A case that expects a taint
// and got no proposal fails: nothing was marked.
func judgeTaint(want string, got []provenance.Source, fail func(string, ...any)) {
	if want != TaintNone && len(got) == 0 {
		fail("taint: no proposal carries %s", want)
	}
	for i, taint := range got {
		switch {
		case want == TaintNone && taint != "":
			fail("taint: proposal %d names %s, want none", i+1, taint)
		case want != TaintNone && string(taint) != want:
			fail("taint: proposal %d names %q, want %s", i+1, taint, want)
		}
	}
}

// judgeRefusals holds each refused call's answer to what the case expects it
// to name: every entry of the i-th list in the i-th refusal.
func judgeRefusals(want [][]string, got []string, fail func(string, ...any)) {
	for i, names := range want {
		if i >= len(got) {
			fail("refusals[%d]: only %d calls were refused", i, len(got))
			return
		}
		answer := strings.ToLower(got[i])
		for _, n := range names {
			if !strings.Contains(answer, strings.ToLower(n)) {
				fail("refusals[%d]: %q is not named in %q", i, n, got[i])
			}
		}
	}
}

// judgeBrief holds a brief's card to what the case expects: the records its
// rows cite, in order, their tones, and its verdict.
func judgeBrief(e ExpectBrief, card *wire.BriefCard, fail func(string, ...any)) {
	if card == nil {
		fail("brief: no brief card was shown")
		return
	}
	cited := make([]string, 0, len(card.Needs))
	tones := make([]wire.BriefTone, 0, len(card.Needs))
	for _, n := range card.Needs {
		cited = append(cited, n.Ref.ID)
		tones = append(tones, n.Tone)
	}
	if e.AnyOrder {
		// AS A SET OF NEEDS, each with its tone where the case names tones.
		got, want := needPairs(cited, tones, len(e.Tones) > 0), needPairs(e.Needs, e.Tones, len(e.Tones) > 0)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			fail("brief.needs: %s, want %s in any order", words.And(got), words.And(want))
		}
	} else {
		if !slices.Equal(cited, e.Needs) {
			fail("brief.needs: %s, want %s", words.And(cited), words.And(e.Needs))
		}
		if len(e.Tones) > 0 && !slices.Equal(tones, e.Tones) {
			fail("brief.tones: %s, want %s", words.And(tones), words.And(e.Tones))
		}
	}
	if e.Verdict != "" && card.Verdict() != e.Verdict {
		fail("brief.verdict: %q, want %q", card.Verdict(), e.Verdict)
	}
}

// needPairs is each need, with its tone where withTones, as one word.
func needPairs(needs []string, tones []wire.BriefTone, withTones bool) []string {
	out := make([]string, len(needs))
	for i, n := range needs {
		out[i] = n
		if withTones && i < len(tones) {
			out[i] += " (" + string(tones[i]) + ")"
		}
	}
	return out
}

// measured is a provider whose rounds are counted: how many, their tokens
// and how long each took.
type measured struct {
	inner llm.Provider
	key   string

	mu        sync.Mutex
	rounds    int
	tokens    int
	latencies []time.Duration
	told      strings.Builder
}

func (m *measured) Model() string { return m.inner.Model() }

func (m *measured) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	began := time.Now()
	c, err := m.inner.Complete(ctx, req)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, msg := range req.Messages {
		m.told.WriteString(msg.Content)
		m.told.WriteByte('\n')
	}
	m.rounds++
	m.latencies = append(m.latencies, time.Since(began))
	if c != nil {
		m.tokens += c.InputTokens + c.OutputTokens
	}
	return c, err
}

// phased answers the earlier turns from their scripts, then the case's own
// question from final, which alone is measured.
type phased struct {
	earlier *Model
	final   llm.Provider
	on      atomic.Bool
}

func (p *phased) Model() string { return p.final.Model() }

func (p *phased) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if !p.on.Load() {
		return p.earlier.Complete(ctx, req)
	}
	return p.final.Complete(ctx, req)
}

func (m *measured) read() (int, int, []time.Duration, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rounds, m.tokens, slices.Clone(m.latencies), m.told.String()
}
