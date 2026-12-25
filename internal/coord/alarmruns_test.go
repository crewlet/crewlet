package coord_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A NODE SAYS WHICH MODELS AND TOOL SERVERS SOMETHING IS WRONG WITH, each by name and since
// when, and says as much where nothing is: a node that has judged none writes no row, and is
// not one that found nothing. The list and its names are bounded on the wire, the first kept
// and those that stand among the rest counted. A row this build cannot read is a node not
// saying, and a run that names nothing is dropped.
//
// Mutations, each red: write no row where nothing is wrong; cut without counting, or count
// one that cleared; keep the last; carry a name past its bound; keep a run with no kind, no
// entry or no instant.
func TestAStatusRecordCarriesWhatItsNodeFindsOfTheCompany(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	for name, alarms := range map[string]*coord.AlarmRuns{
		"two wrong": {Runs: []coord.AlarmRun{
			{Kind: "mcp_server_failing", Entry: "linear", Since: at, Stands: true, Settled: true},
			{Kind: "llm_sign_in_refused", Entry: "claude", Since: at.Add(-time.Hour), Settled: true}}, More: 3},
		"nothing wrong": {},
		"none judged":   nil,
	} {
		want := coord.NodeStatusRecord{Node: "n1", Epoch: 2, At: at, Alarms: alarms}
		if got := recorded(t, want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: read back %+v, want %+v", name, got.Alarms, alarms)
		}
		if _, sent := wireOf(t, want)["alarms"]; sent != (alarms != nil) {
			t.Errorf("%s: a row of them written: %t", name, sent)
		}
	}

	long := strings.Repeat("x", 4*coord.MaxAlarmNameBytes)
	many := coord.AlarmRuns{More: 2}
	for i := range coord.MaxAlarmRuns + 5 {
		many.Runs = append(many.Runs, coord.AlarmRun{Kind: long, Entry: fmt.Sprintf("s%d", i) + long, Since: at,
			Stands: i < coord.MaxAlarmRuns+3})
	}
	got := recorded(t, coord.NodeStatusRecord{Node: "n1", Epoch: 2, Alarms: &many}).Alarms
	if len(got.Runs) != coord.MaxAlarmRuns || got.More != 5 {
		t.Fatalf("%d runs, all but two of them up, beside 2 more that are crossed as %d and %d more, want %d and 5",
			len(many.Runs), len(got.Runs), got.More, coord.MaxAlarmRuns)
	}
	first, last := got.Runs[0], got.Runs[len(got.Runs)-1]
	if !strings.HasPrefix(first.Entry, "s0x") || !strings.HasPrefix(last.Entry, fmt.Sprintf("s%dx", coord.MaxAlarmRuns-1)) {
		t.Errorf("the runs that crossed go from %q to %q, want the first %d", first.Entry, last.Entry, coord.MaxAlarmRuns)
	}
	if len(first.Kind) != coord.MaxAlarmNameBytes || len(first.Entry) != coord.MaxAlarmNameBytes {
		t.Errorf("names of %d bytes crossed as %d and %d, want %d", len(long), len(first.Kind), len(first.Entry),
			coord.MaxAlarmNameBytes)
	}
	if len(many.Runs) != coord.MaxAlarmRuns+5 || many.Runs[0].Kind != long || many.More != 2 {
		t.Error("writing the row changed the list it was given")
	}

	since := at.Format(time.RFC3339)
	kept := map[string]any{"kind": "mcp_server_failing", "entry": "linear", "since": since, "a_newer_build_says": true}
	mixed := decoded(t, map[string]any{"epoch": 2, "alarms": map[string]any{"runs": []any{
		map[string]any{"entry": "linear", "since": since}, map[string]any{"kind": "mcp_server_failing", "since": since},
		map[string]any{"kind": "mcp_server_failing", "entry": "github"}, kept}}})
	if want := []coord.AlarmRun{{Kind: "mcp_server_failing", Entry: "linear", Since: at}}; mixed.Alarms == nil ||
		!reflect.DeepEqual(mixed.Alarms.Runs, want) {
		t.Errorf("runs that name nothing beside one that does read as %+v, want %+v", mixed.Alarms, want)
	}
	for name, row := range map[string]any{"a list": []any{kept}, "words": "none", "nothing": nil,
		"a count that is none": map[string]any{"more": "many"}} {
		if got := decoded(t, map[string]any{"epoch": 2, "alarms": row}); got.Alarms != nil {
			t.Errorf("a row holding %s read as %+v, want a node not saying", name, got.Alarms)
		}
	}
}

// EVERY NODE TELLS ONE ACCOUNT OF AN ALARM ABOUT A MODEL OR A TOOL SERVER: one run however
// many nodes say it, up and staying where any of them says so, and since the earliest. The
// node that is asked goes by its own table, never by its record, which is as old as its last
// write. Nobody having judged is never none, and what stands and a cut list left out is
// still counted.
//
// Mutations, each red: say one once for each node; date it from the newest; take it for
// cleared, or for one that may not stay, where one node says so; read this node's record
// beside its table; answer none for nobody; drop what was left out, count it once a node, or
// take one that cleared for one of them.
func TestEveryNodeTellsOneAccountOfAnAlarm(t *testing.T) {
	t.Parallel()
	const down, waits = "mcp_server_failing", "llm_limit_waiting"
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	run := func(kind, entry string, minutes int, stands, settled bool) coord.AlarmRun {
		return coord.AlarmRun{Kind: kind, Entry: entry, Since: at.Add(time.Duration(minutes) * time.Minute),
			Stands: stands, Settled: settled}
	}
	says := func(more int, runs ...coord.AlarmRun) *coord.AlarmRuns {
		return &coord.AlarmRuns{Runs: runs, More: more}
	}
	record := func(alarms *coord.AlarmRuns) coord.NodeStatusRecord { return coord.NodeStatusRecord{Alarms: alarms} }
	a := says(0, run(down, "linear", 2, true, false), run(waits, "claude", 5, true, false),
		run(down, "slack", -1, false, true), run(down, "github", 0, false, true))
	b := says(0, run(down, "github", 0, true, false), run(down, "linear", 1, true, true))
	old := record(says(9, run(down, "an_old_one", 0, true, true)))
	both := says(0, run(down, "github", 0, true, true), run(down, "linear", 1, true, true),
		run(waits, "claude", 5, true, false), run(down, "slack", -1, false, true))
	for name, c := range map[string]struct {
		self    string
		own     *coord.AlarmRuns
		records map[string]coord.NodeStatusRecord
		want    *coord.AlarmRuns
	}{
		"asked of one":                {"a", a, map[string]coord.NodeStatusRecord{"a": old, "b": record(b), "c": {}}, both},
		"asked of the other":          {"b", b, map[string]coord.NodeStatusRecord{"a": record(a), "b": old, "c": {}}, both},
		"asked of one that has none":  {"c", nil, map[string]coord.NodeStatusRecord{"a": record(a), "b": record(b), "c": {}}, both},
		"asked of the records alone":  {"", nil, map[string]coord.NodeStatusRecord{"a": record(a), "b": record(b)}, both},
		"one that cannot read a peer": {"a", says(0, b.Runs...), nil, says(0, b.Runs...)},
		"nobody has judged":           {"c", nil, map[string]coord.NodeStatusRecord{"a": {}, "c": old}, nil},
		"nothing is wrong":            {"c", nil, map[string]coord.NodeStatusRecord{"a": record(says(0)), "b": {}}, says(0)},
		"two lists that were cut": {"c", nil, map[string]coord.NodeStatusRecord{"a": record(says(3, a.Runs[0])),
			"b": record(says(1, b.Runs...))}, says(2, b.Runs...)},
		"a cut list beside a whole one": {"a", a, map[string]coord.NodeStatusRecord{"b": record(says(2, b.Runs...))},
			says(1, both.Runs...)},
		"a cut list whose rest another names": {"a", a, map[string]coord.NodeStatusRecord{"b": record(says(1, b.Runs...))},
			both},
	} {
		if got := coord.CompanyAlarmRuns(c.self, c.own, c.records); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
