package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/extension"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// A turn's own auxiliary spend, held by the turn's own meter: its auxiliary
// calls (the round-cap judge's) reach the counters by a post-charge that
// refuses nothing, so a window one of them filled must hold the next call
// rather than send it to be billed and refused. These cases drive the REAL
// turn frame, since the property is the order of its steps.

// countedProvider counts its calls and answers each the same way.
type countedProvider struct {
	mu    sync.Mutex
	calls int
	// answer is what a call returns; nil fails it, as a model a case
	// expects never to reach.
	answer *llm.Completion
}

func (p *countedProvider) Model() string { return "counted" }

func (p *countedProvider) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.answer == nil {
		return nil, &llm.Error{Kind: llm.KindFatal, Provider: "test", Model: "counted"}
	}
	answer := *p.answer
	return &answer, nil
}

func (p *countedProvider) called() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// budgetedTurn is an engine over the in-memory fleet, running one seat whose
// day is capped at dayCeiling, its text phases and auxiliary model on two
// counted providers, and one memory in its diary, which context assembly
// reads without asking a model. Its executor launches on [runnerKey], where a
// rigged run gets one.
type budgetedTurn struct {
	e         *Engine
	pub       *pub
	fleet     *coordmem.Fleet
	seat      *org.Role
	org       *org.Organization
	executor  *countedProvider
	auxiliary *countedProvider
}

func newBudgetedTurn(t *testing.T, dayCeiling int) *budgetedTurn {
	t.Helper()
	seat := &org.Role{
		Name: "SWE", DeclaredHandle: "swe",
		LLM: org.ProviderKeys{"main"}, LLMAuxiliary: org.ProviderKeys{"cheap"},
		TokenBudget: org.TokenCeilings{period.Day: dayCeiling},
	}
	r := &budgetedTurn{
		pub: &pub{}, fleet: coordmem.NewFleet(), seat: seat,
		org:      &org.Organization{Name: "Acme", Roles: []*org.Role{seat}},
		executor: &countedProvider{},
		// No answer: a turn's start asks the auxiliary model nothing, and a
		// call here fails as a model no case expects to reach.
		auxiliary: &countedProvider{},
	}
	models := runnable(t, []phase.Entry{
		{Key: "main", Provider: r.executor}, {Key: "cheap", Provider: r.auxiliary},
	}, seat)
	id, ok := r.org.AgentIDFor(seat)
	if !ok {
		t.Fatal("the seat has no agent id")
	}
	db, _ := diaryFixture(t, map[string][]string{
		id.String(): {"Ana wants the deploy status in one line."},
	})
	r.e = withSessions(t, &Engine{backends: &Backends{Queue: r.pub, Fleet: r.fleet, Store: db}})
	// NO ONBOARDING PASS: a seat with no onboarding marker in this store
	// would run it on its main model before launching, which these cases
	// do not count.
	noOnboarding := 0
	r.e.epoch.current.Store(&Company{
		Org: r.org, Models: models, Tools: tools.NewRegistry(),
		Config: &config.Company{Name: "Acme", TurnEngine: config.TurnEngine{
			MaxIterations: 1, DelegationDepthLimit: 3,
			OnboardingMaxToolRounds: &noOnboarding,
		}},
	})
	return r
}

func (r *budgetedTurn) run(t *testing.T) error {
	t.Helper()
	_, err := r.e.runTurn(t.Context(), Request{
		RunID: newRunID(), Handle: "swe", WorkKey: "wk-1",
		Events: []*events.Event{events.New(types.TaskAssigned{
			TaskID: "t-1", RoleName: "SWE", Description: "answer Ana", Schedule: "s",
		}, events.TraceContext{})},
	})
	return err
}

// THE TURN'S JUDGE ASKS THE TURN'S METER, the one its attribution carries, so
// a window the judge's own evidence rewrite filled stops the judge's call
// rather than letting it be billed and refused.
func TestATurnsJudgeAsksTheTurnsMeter(t *testing.T) {
	t.Parallel()
	r := newBudgetedTurn(t, 1000)
	use := auxspend.Use{Stage: types.AuxStageTurn, TurnID: "run-1", Budget: &turnBudget{
		held: &toolloop.BudgetError{Scope: "agent", Used: 1600, Limit: 1000, Period: period.Day},
	}}
	judge := r.e.judgeFor(r.e.Company(), "swe", use)
	if judge == nil {
		t.Fatal("no judge for a seat with a model")
	}
	_, err := judge.Decide(t.Context(), extension.Request{Phase: phase.Execute, Task: "answer Ana"})
	if !errors.Is(err, extension.ErrHeld) || !errors.Is(err, toolloop.ErrBudgetExhausted) {
		t.Fatalf("Decide = %v, want the judge held on the turn's refusal", err)
	}
	if n := r.executor.called(); n != 0 {
		t.Errorf("the judge's model was called %d times on a refusal the turn held", n)
	}
}

// A TURN'S START ASKS THE AUXILIARY MODEL NOTHING: its context is read and
// ranked in code (the diary's notes included), so the first spend a turn
// makes is its executor's launch, and a seat's day pays no model before the
// work begins.
//
// Mutation: have context assembly put the seat's notes to its auxiliary model
// again, and this goes red on the auxiliary model's calls.
func TestATurnsStartAsksTheAuxiliaryModelNothing(t *testing.T) {
	t.Parallel()
	r := newBudgetedTurn(t, 100_000)
	rig := rigRuns(t, r.e, nil)

	_ = r.run(t)
	if n := r.auxiliary.called(); n != 0 {
		t.Errorf("the auxiliary model was called %d times before the executor's launch, want none", n)
	}
	if n := len(rig.started()); n != 1 {
		t.Errorf("the turn launched %d executor runs on a day with room left, want one", n)
	}
}

// A DISPATCHED TURN'S LAUNCH READS ITS OWN DELIVERY'S WAIT, end to end: the
// frame hands its launcher the ids of the events it was dispatched for, under
// which a park recorded the window a launch was refused below its floor in. In
// a day leaving the static floor but not the brief beside it, the delivery
// that waited a turnover goes out held at the static floor, and another
// delivery of the seat, which never waited, is refused at its floor.
//
// Mutation: build the turn's launcher without the events it was dispatched
// for, and the delivery that waited is refused at its floor.
func TestADispatchedTurnsLaunchReadsItsOwnDeliverysWait(t *testing.T) {
	t.Parallel()
	const ceiling = 100_000
	for name, waited := range map[string]bool{
		"the delivery its seat's park recorded": true,
		"another delivery of the seat":          false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBudgetedTurn(t, ceiling)
			rig := rigRuns(t, r.e, nil)
			// HALF THE DAY SPENT: the launch is left half the ceiling, a
			// token above the static floor, so a launch held at it goes out
			// and one with its brief beside it is refused.
			id, ok := r.org.AgentIDFor(r.seat)
			if !ok {
				t.Fatal("the seat has no agent id")
			}
			if _, err := r.fleet.PostCharge(t.Context(), coord.AgentScope(id.String()), ceiling/2,
				windowsAt(time.Now(), time.UTC)); err != nil {
				t.Fatalf("PostCharge: %v", err)
			}
			static := ceiling/2 - 1
			r.e.Company().Config.TurnEngine.ExecutorMinBudgetTokens = &static
			trigger := events.New(types.TaskAssigned{
				TaskID: "t-1", RoleName: "SWE", Description: "answer Ana", Schedule: "s",
			}, events.TraceContext{})
			// THE PARK'S RECORD of a launch refused below its floor the day
			// before: the trigger's own, or another delivery's.
			recorded := trigger.ID
			if !waited {
				recorded = uuid.New()
			}
			day := r.e.meterFor(r.e.Company(), "swe").windows()[0]
			r.e.floorWaits.parked(id, []uuid.UUID{recorded},
				sandbox.BudgetWindow{Period: day.Period, Label: day.Shift(-1).Label})
			res, err := r.e.runTurn(t.Context(), Request{
				RunID: newRunID(), Handle: "swe", WorkKey: "wk-1", Events: []*events.Event{trigger},
			})
			if waited {
				if err != nil || !res.Suspended || len(rig.started()) != 1 {
					t.Fatalf("the delivery that waited: runTurn = %+v, %v, %d runs started; want its launch out, "+
						"held at the static floor %d", res, err, len(rig.started()), static)
				}
				return
			}
			var refused *floorRefusal
			if !errors.As(err, &refused) || refused.floor.held() || len(rig.started()) != 0 {
				t.Fatalf("another delivery's turn = %v, %d runs started; want its launch refused at its own "+
					"floor, held at nothing", err, len(rig.started()))
			}
		})
	}
}
