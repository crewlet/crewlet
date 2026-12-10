package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// OperateGauges is GET /operate/v1/gauges: what the company holds and does
// now, the whole fleet's whichever node answers. Counts only: it names no
// turn, seat or person.
type OperateGauges struct {
	ObservedAt   time.Time `json:"observed_at"`
	RunningTurns int       `json:"running_turns"`
	AgentSeats   int       `json:"agent_seats"`
	People       int       `json:"people"`
}

// operateRuns is the fleet's record of its executors' runs.
type operateRuns interface {
	ListActive(ctx context.Context) ([]sandbox.PendingRun, error)
}

// runningTurns is how many of the fleet's unfinished runs are turns running
// now: every live one but a run waiting on a person, or on another run, which
// counts itself. A run whose ending is decided is over. The package doc says
// why the run record and not each node's turn slots.
func runningTurns(runs []sandbox.PendingRun) int {
	running := 0
	for _, run := range runs {
		waitsOnRun := slices.Contains(sandbox.Awaiting, run.Status) && run.WaitsFor != nil
		if run.Ending == nil && !run.WaitsOnPerson() && !waitsOnRun {
			running++
		}
	}
	return running
}

// agentSeats is how many agent seats the active revision declares, counted as
// the agent seat limit counts them; none before the first revision.
func (a *App) agentSeats(ctx context.Context) (int, error) {
	company, _, err := a.operate.Document.DocumentOf(ctx)
	switch {
	case errors.Is(err, configapi.ErrNoActiveRevision):
		return 0, nil
	case err != nil:
		return 0, err
	}
	return company.AgentSeats(), nil
}

// serveOperateGauges answers the three gauges, or 503 while it can read any
// of them not at all: never a partial body.
func (a *App) serveOperateGauges(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	unavailable := func(what string, err error) {
		writeQueryError(w, r, "operate gauges", fmt.Errorf("%w: %s: %w", queries.ErrUnavailable, what, err))
	}
	runs, err := a.operate.Runs.ListActive(ctx)
	if err != nil {
		unavailable("the executors' run record", err)
		return
	}
	seats, err := a.agentSeats(ctx)
	if err != nil {
		unavailable("the active revision", err)
		return
	}
	people, err := a.operate.People.PeopleCount(ctx)
	if err != nil {
		unavailable("the identity directory", err)
		return
	}
	writeJSON(w, http.StatusOK, OperateGauges{ObservedAt: a.now().UTC(), RunningTurns: runningTurns(runs),
		AgentSeats: seats, People: people})
}
