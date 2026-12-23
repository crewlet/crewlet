package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/statelog"
)

// machineLog keeps the history of one node, and what it was asked last.
type machineLog struct {
	kept  advisordomain.MachineHistory
	err   error
	asked advisordomain.MachineQuery
}

func (l *machineLog) MachineHistories(context.Context, statelog.Freshness) ([]advisordomain.MachineKept, int, error) {
	return []advisordomain.MachineKept{l.kept.Kept}, 1207, l.err
}
func (l *machineLog) MachineHistory(_ context.Context, q advisordomain.MachineQuery,
	_ statelog.Freshness) (advisordomain.MachineHistory, bool, error) {
	l.asked = q
	return l.kept, q.Node == l.kept.Kept.Node, l.err
}

// newMachineLog keeps an hour of data-1: two minutes read, the second with a run's box.
func newMachineLog() *machineLog {
	from := time.Date(2031, 5, 6, 7, 0, 0, 0, time.UTC)
	return &machineLog{kept: advisordomain.MachineHistory{
		Kept: advisordomain.MachineKept{Node: "data-1", From: from.Add(-time.Hour), Until: from.Add(time.Hour)},
		From: from, Until: from.Add(time.Hour), Step: time.Minute, Steps: []machine.Step{
			{At: from.Add(3 * time.Minute), Did: machine.Summary{Readings: 4, Cores: 8000, CPU: machine.Figure{4, 6000, 2500}}},
			{At: from.Add(9 * time.Minute), Did: machine.Summary{Readings: 3, Cores: 8000,
				Runs: machine.TogetherSummary{Count: machine.Figure{3, 1, 1}}}},
		}}}
}

func machineRegistry(l *machineLog) *queries.Registry {
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Machines: l})
	return r
}

// A MACHINE'S HISTORY IS ASKED FOR AS ITS PARAMETERS SAY, a day in a chart's points where
// they say nothing, and one that names what no history has is refused.
//
// Mutations: read a window or a number that is no such thing as the default, or drop the
// end asked for, and another stretch is answered as the one asked.
func TestAMachinesHistoryIsAskedForAsItsParametersSay(t *testing.T) {
	t.Parallel()
	l := newMachineLog()
	r := machineRegistry(l)
	until := time.Date(2031, 5, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		params map[string]any
		want   advisordomain.MachineQuery // none: refused
	}{
		{map[string]any{"node": "data-1"}, advisordomain.MachineQuery{Node: "data-1", Window: "day", Points: 180}},
		{map[string]any{"node": "data-1", "window": "week", "until": "2031-05-01T02:00:00+02:00", "points": "60"},
			advisordomain.MachineQuery{Node: "data-1", Window: "week", Until: until, Points: 60}},
		{map[string]any{"node": "data-1", "points": 400.0}, advisordomain.MachineQuery{Node: "data-1", Window: "day", Points: 400}},
		{map[string]any{}, advisordomain.MachineQuery{}},
		{map[string]any{"node": "data-1", "window": "year"}, advisordomain.MachineQuery{}},
		{map[string]any{"node": "data-1", "until": "yesterday"}, advisordomain.MachineQuery{}},
		{map[string]any{"node": "data-1", "points": "29"}, advisordomain.MachineQuery{}},
		{map[string]any{"node": "data-1", "points": "401"}, advisordomain.MachineQuery{}},
		{map[string]any{"node": "data-1", "points": "many"}, advisordomain.MachineQuery{}},
		{map[string]any{"node": "data-1", "points": 60.5}, advisordomain.MachineQuery{}},
	} {
		l.asked = advisordomain.MachineQuery{}
		_, err := r.Answer(everyGrant(t), "machine_history", c.params)
		if refused := c.want == (advisordomain.MachineQuery{}); errors.Is(err, queries.ErrBadParams) != refused || !refused && err != nil {
			t.Errorf("%v: %v, want it refused %v", c.params, err, refused)
		}
		if l.asked != c.want {
			t.Errorf("%v asks the log for %+v, want %+v", c.params, l.asked, c.want)
		}
	}
}

// A MACHINE'S HISTORY IS ITS STRETCH AND ITS FIGURES IN COLUMNS, with all that is kept of
// it; a node nothing is kept of is no machine that did nothing, and a log that can't be
// read is this node's condition.
//
// Mutation: answer a node nothing is kept of with no steps, or the log's failure as no
// history, and it reads as a machine nobody measured.
func TestAMachinesHistoryIsAnsweredInColumns(t *testing.T) {
	t.Parallel()
	l := newMachineLog()
	r := machineRegistry(l)
	for _, c := range []struct{ kind, want string }{
		{"machine_histories", `{"nodes":[{"node":"data-1","from":"2031-05-06T06:00:00Z","until":"2031-05-06T08:00:00Z"}],"total":1207}`},
		{"machine_history", `{"node":"data-1","from":"2031-05-06T07:00:00Z","until":"2031-05-06T08:00:00Z","step_seconds":60,` +
			`"kept":{"from":"2031-05-06T06:00:00Z","until":"2031-05-06T08:00:00Z"},` +
			`"at":["2031-05-06T07:03:00Z","2031-05-06T07:09:00Z"],"readings":[4,3],` +
			`"cpu":{"cores":[8,8],"used":{"average":[1.5,null],"highest":[2.5,null]}},` +
			`"crewlet":{"runs":{"count":{"average":[null,0.333],"highest":[null,1]}}}}`},
	} {
		got, err := r.Answer(everyGrant(t), c.kind, map[string]any{"node": "data-1"})
		if err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		if raw, err := json.Marshal(got); err != nil || string(raw) != c.want {
			t.Errorf("%s answers\n\t%s (%v)\nwant\n\t%s", c.kind, raw, err, c.want)
		}
	}
	var none *queries.NotFound
	if _, err := r.Answer(everyGrant(t), "machine_history", map[string]any{"node": "data-9"}); !errors.As(err, &none) ||
		none.Reason != "machine_history" {
		t.Errorf("a node nothing is kept of: %v, want its absence", err)
	}
	l.err = errors.New("no copy answers")
	for _, kind := range []string{"machine_histories", "machine_history"} {
		if _, err := r.Answer(everyGrant(t), kind, map[string]any{"node": "data-1"}); !errors.Is(err, queries.ErrUnavailable) {
			t.Errorf("%s of a log that can't be read: %v, want ErrUnavailable", kind, err)
		}
	}
	l.err = advisordomain.ErrInvalid
	if _, err := r.Answer(everyGrant(t), "machine_history", map[string]any{"node": "data-1"}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("a question the log refuses: %v, want ErrBadParams", err)
	}
}
