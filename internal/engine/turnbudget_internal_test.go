package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/tools"
)

// A turn's launch, held by the seat's budget: these cases drive the REAL turn
// frame, since the property is the order of its steps.

// budgetedTurn is an engine over the in-memory fleet and a node store, running
// one seat whose day is capped at dayCeiling, its model one no case reaches.
// Its executor launches on [runnerKey], where a rigged run gets one.
type budgetedTurn struct {
	e     *Engine
	pub   *pub
	fleet *coordmem.Fleet
	seat  *org.Role
	org   *org.Organization
}

func newBudgetedTurn(t *testing.T, dayCeiling int) *budgetedTurn {
	t.Helper()
	seat := &org.Role{
		Name: "SWE", DeclaredHandle: "swe",
		LLM:         org.ProviderKeys{"main"},
		TokenBudget: org.TokenCeilings{period.Day: dayCeiling},
	}
	r := &budgetedTurn{
		pub: &pub{}, fleet: coordmem.NewFleet(), seat: seat,
		org: &org.Organization{Name: "Acme", Roles: []*org.Role{seat}},
	}
	models := runnable(t, []phase.Entry{{Key: "main", Provider: refusingProvider{}}}, seat)
	db := storetest.OpenNode(t, t.TempDir()+"/n.db", store.Options{EmbeddingDim: 64})
	t.Cleanup(func() { _ = db.Close() })
	r.e = withSessions(t, &Engine{backends: &Backends{Queue: r.pub, Fleet: r.fleet, Store: db}})
	r.e.epoch.current.Store(&Company{
		Org: r.org, Models: models, Tools: tools.NewRegistry(),
		Config: &config.Company{Name: "Acme", TurnEngine: config.TurnEngine{
			MaxIterations: 1, DelegationDepthLimit: 3,
		}},
	})
	return r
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
