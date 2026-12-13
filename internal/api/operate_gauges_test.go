package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// statedDocument is the active revision a case states, or the error its read
// answers.
type statedDocument struct {
	company *config.Company
	err     error
}

func (d statedDocument) DocumentOf(context.Context) (*config.Company, store.Revision, error) {
	return d.company, store.Revision{ID: "rev-1", CreatedAt: clock}, d.err
}

// unreadableRuns is a run record this node cannot reach.
type unreadableRuns struct{}

func (unreadableRuns) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	return nil, coord.ErrUnavailable
}

// gaugesAnswer decodes a 200 body, holding it to the contract's shape: every
// member present and observed_at in UTC.
func gaugesAnswer(t *testing.T, got operateCall) api.OperateGauges {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("gauges answered %d: %s", got.status, got.body)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(got.body), &members); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, name := range []string{"observed_at", "running_turns", "agent_seats", "people"} {
		if _, ok := members[name]; !ok {
			t.Errorf("the answer has no %q: %s", name, got.body)
		}
	}
	var raw struct {
		ObservedAt string `json:"observed_at"`
	}
	_ = json.Unmarshal([]byte(got.body), &raw)
	if at, err := time.Parse(time.RFC3339Nano, raw.ObservedAt); err != nil || at.Location() != time.UTC {
		t.Errorf("observed_at %q is not RFC 3339 in UTC (%v)", raw.ObservedAt, err)
	}
	var out api.OperateGauges
	if err := json.Unmarshal([]byte(got.body), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

// A TURN RUNNING ON ANOTHER NODE IS COUNTED, and every node answers the same:
// the turns come from the fleet's run record, never the answering node's own
// turn slots. A run launching, running in its box, answered and owed its
// resume, or resumed counts; one waiting on a person's answer does not.
//
// Mutation: count only runs this node launched, or count every unfinished
// run, and the totals below move.
func TestTheGaugesCountTurnsRunningOnEveryNode(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	launched := sandbox.NewCoordStore(fleet, unmeasuredFleet)
	elsewhere := sandbox.Fence{Owner: "another-node", Epoch: 1}
	for i, status := range []string{sandbox.StatusLaunching, sandbox.StatusRunning, sandbox.StatusAnswered,
		sandbox.StatusResumed, sandbox.StatusAwaiting, sandbox.StatusReseed} {
		turn := fmt.Sprintf("turn-%d", i)
		if _, err := launched.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: turn, AgentHandle: "engineer",
			Role: "Engineer", CreatedAt: clock.Add(time.Duration(i) * time.Minute)}, elsewhere); err != nil {
			t.Fatalf("launch %s: %v", turn, err)
		}
		if status == sandbox.StatusLaunching {
			continue
		}
		if err := launched.SetStatus(t.Context(), turn, status, elsewhere); err != nil {
			t.Fatalf("move %s to %s: %v", turn, status, err)
		}
	}
	for _, node := range []string{"this node", "a third node"} {
		opts := api.Options{}
		opts.Operate.Runs = sandbox.NewCoordStore(fleet, unmeasuredFleet)
		w := newOperateWorld(t, opts)
		got := gaugesAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/gauges", operateCredential))
		if got.RunningTurns != 4 {
			t.Errorf("%s counts %d turns running, want the 4 the fleet's record holds that wait on "+
				"nobody", node, got.RunningTurns)
		}
	}
}

// statedRuns is a run record listing the runs a case states.
type statedRuns []sandbox.PendingRun

func (r statedRuns) ListActive(context.Context) ([]sandbox.PendingRun, error) { return r, nil }

// A TURN WAITING ON ITS OWN CALLS IS STILL RUNNING; one waiting on another run
// is not, since that run counts itself; and a run whose ending is decided is
// over, whatever its status still says.
//
// Mutation: count by status alone, and the call park drops out while the
// ended run and the wait on a run come in.
func TestTheGaugesCountAParkOnItsOwnCallsAndNoEndedRun(t *testing.T) {
	t.Parallel()
	opts := api.Options{}
	opts.Operate.Runs = statedRuns{
		{TurnID: "own-calls", Status: sandbox.StatusAwaiting,
			ParkedCalls: []sandbox.CallWait{{Tool: "deploy", Seq: 1, Ask: true}}},
		{TurnID: "waits-on-a-run", Status: sandbox.StatusAwaiting, WaitsFor: &sandbox.RunWait{Turn: "awaited"}},
		{TurnID: "awaited", Status: sandbox.StatusRunning},
		{TurnID: "ended", Status: sandbox.StatusRunning, Ending: &sandbox.RecordedEnding{ID: "end-1"}},
		{TurnID: "asks-a-person", Status: sandbox.StatusAwaiting},
	}
	w := newOperateWorld(t, opts)
	got := gaugesAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/gauges", operateCredential))
	if got.RunningTurns != 2 {
		t.Errorf("%d turns running, want 2: the park on its own calls and the run it is "+
			"not waiting on", got.RunningTurns)
	}
}

// THE AGENT SEATS ARE THE ACTIVE REVISION'S, counted as the agent seat limit
// counts them: every agent seat in `roles:` and in every unit, never a human
// seat, and none before the first revision. The people are the directory's
// count, as it answers it.
//
// Mutation: count every seat, or answer 503 before the first revision.
func TestTheGaugesCountTheRevisionsAgentSeatsAndTheDirectorysPeople(t *testing.T) {
	t.Parallel()
	company := &config.Company{Name: "Acme",
		Roles: []config.Role{{Name: "Chief", Handle: "chief"}, {Name: "Engineer", Handle: "engineer"}},
		Units: []config.Unit{{Name: "Support", Roles: []config.Role{
			{Name: "Agent", Handle: "support-agent"},
			{Name: "Lead", Handle: "support-lead", Kind: org.KindHuman}}}}}
	for name, c := range map[string]struct {
		document statedDocument
		seats    int
	}{
		"an active revision":    {statedDocument{company: company}, 3},
		"before the first save": {statedDocument{err: configapi.ErrNoActiveRevision}, 0},
	} {
		opts := api.Options{}
		opts.Operate.Document = c.document
		w := newOperateWorld(t, opts)
		w.people.count = 7
		got := gaugesAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/gauges", operateCredential))
		if got.AgentSeats != c.seats || got.People != 7 || got.RunningTurns != 0 {
			t.Errorf("%s: gauges = %+v, want %d agent seats, 7 people and no turn running",
				name, got, c.seats)
		}
	}
}

// A NODE THAT CANNOT READ A GAUGE ANSWERS 503 unavailable, never a partial
// body: an unreachable run record, an active revision this node cannot open,
// and a directory copy behind the identity log or absent each refuse the
// whole answer.
//
// Mutation: answer the gauges this node could read and zero for the rest.
func TestGaugesANodeCannotReadAreUnavailable(t *testing.T) {
	t.Parallel()
	notCurrent := fmt.Errorf("%w: %w", statelog.ErrUnavailable, iamdomain.ErrNotCurrent)
	for name, c := range map[string]struct {
		runs     bool
		document error
		people   error
	}{
		"an unreachable run record":   {runs: true},
		"an unreadable revision":      {document: coord.ErrUnavailable},
		"a directory behind its log":  {people: notCurrent},
		"a node holding no directory": {people: store.ErrNoEstate},
		"an unreadable directory":     {people: errors.New("disk I/O error")},
	} {
		opts := api.Options{}
		if c.runs {
			opts.Operate.Runs = unreadableRuns{}
		}
		if c.document != nil {
			opts.Operate.Document = statedDocument{err: c.document}
		}
		w := newOperateWorld(t, opts)
		w.people.countErr = c.people
		got := do(t, w.app, http.MethodGet, "/operate/v1/gauges", operateCredential)
		var body map[string]any
		_ = json.Unmarshal([]byte(got.body), &body)
		if got.status != http.StatusServiceUnavailable || body["error"] != "unavailable" {
			t.Errorf("%s: gauges answered %d %s, want 503 unavailable", name, got.status, got.body)
		}
		for _, member := range []string{"observed_at", "running_turns", "agent_seats", "people"} {
			if _, ok := body[member]; ok {
				t.Errorf("%s: the refusal carries %q: %s", name, member, got.body)
			}
		}
	}
}
