package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
)

// keptMachine is a log that keeps the history of data-1's machine: two volumes, and every
// figure a machine has at a server's size, in as many steps as a read asks points for.
type keptMachine struct{}

var keptUntil = time.Date(2031, 5, 6, 7, 30, 0, 0, time.UTC)

func (keptMachine) MachineHistories(context.Context, statelog.Freshness) ([]advisordomain.MachineKept, int, error) {
	return []advisordomain.MachineKept{{Node: "data-1", From: keptUntil.AddDate(0, 0, -30), Until: keptUntil}}, 1, nil
}

func (k keptMachine) MachineHistory(ctx context.Context, q advisordomain.MachineQuery,
	fresh statelog.Freshness) (advisordomain.MachineHistory, bool, error) {

	kept, _, _ := k.MachineHistories(ctx, fresh)
	if q.Node != kept[0].Node {
		return advisordomain.MachineHistory{}, false, nil
	}
	out := advisordomain.MachineHistory{Kept: kept[0], From: keptUntil.Add(-q.Window.Length()), Until: keptUntil,
		Step: q.Window.Length() / time.Duration(q.Points)}
	for i := range q.Points {
		of := func(v int64) machine.Figure {
			v += v * int64(i) / 97
			return machine.Figure{240, 240*v + 131, 2 * v}
		}
		use := func(cores, memory int64) machine.ShareSummary {
			return machine.ShareSummary{Cores: of(cores), Memory: of(memory)}
		}
		volume := func(mount string, holds machine.Holding) machine.VolumeSummary {
			return machine.VolumeSummary{Mount: mount, Holds: []machine.Holding{holds}, Room: 953_674, Used: of(212_331),
				Read: of(22_114_331), Written: of(41_223_412)}
		}
		out.Steps = append(out.Steps, machine.Step{At: out.From.Add(time.Duration(i) * out.Step), Did: machine.Summary{
			Readings: 240, Cores: 16_000, CPU: of(3421), IOWait: of(37), Steal: of(12), Load: of(4210),
			MemoryRoom: 64_211, Memory: of(21_873), SwapRoom: 8191, Swap: of(512), In: of(18_342_112), Out: of(4_211_984),
			CPUWaited: of(83), MemoryWaited: of(4), IOWaited: of(121),
			Engine: use(312, 1431), Runs: machine.TogetherSummary{Count: of(3), ShareSummary: use(2211, 9120)},
			Checks:  machine.TogetherSummary{Count: of(2), ShareSummary: use(1120, 5033)},
			Volumes: []machine.VolumeSummary{volume("/var/lib/crewlet", machine.Holdings[0]), volume("/var/lib/stream", machine.Holdings[1])},
		}})
	}
	return out, true, nil
}

// machineApp is an app that reaches that log.
func machineApp(t *testing.T) *api.App {
	t.Helper()
	return newApp(t, api.Options{Runtime: &fakeRuntime{}, Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
		Machines: keptMachine{}}})
}

// WHAT A MACHINE DID IS READ OVER ITS OWN ROUTES: which nodes have a history, one's by the
// window it is asked for, and a node nothing is kept of says so.
//
// Mutation: drop a route, or its {node}, and it answers something else.
func TestTheRoutesOfAMachinesHistory(t *testing.T) {
	t.Parallel()
	a := machineApp(t)
	if status, body := get(t, a, "/fleet/history"); status != http.StatusOK || body["total"] != 1.0 {
		t.Errorf("GET /fleet/history = %d %v, want the one node", status, body)
	}
	if status, body := get(t, a, "/fleet/history/data-1?window=hour&points=60"); status != http.StatusOK ||
		body["node"] != "data-1" || body["step_seconds"] != 60.0 || len(body["at"].([]any)) != 60 {
		t.Errorf("GET /fleet/history/data-1 = %d of %v in steps of %v, want its hour by the minute", status, body["node"], body["step_seconds"])
	}
	if status, body := get(t, a, "/fleet/history/data-9"); status != http.StatusNotFound || body["reason"] != "machine_history" ||
		!strings.Contains(body["detail"].(string), `"data-9"`) {
		t.Errorf("GET /fleet/history/data-9 = %d %v, want that nothing is kept of it", status, body)
	}
}

// THE REFERENCE'S EXAMPLE OF A MACHINE'S HISTORY CARRIES EVERY FIELD THE ANSWER DOES, and
// none it does not: it is the only place a script's author sees one whole.
//
// Mutation: drop a figure's column from the answer or from the page.
func TestTheHistorysReferenceExampleCarriesEveryFieldTheAnswerDoes(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "reference", "api-endpoints.md"))
	if err != nil {
		t.Fatal(err)
	}
	var rendered map[string]any
	if err := json.Unmarshal(askHarness(t, machineApp(t), exec.Request{Path: "/fleet/history/data-1"}), &rendered); err != nil {
		t.Fatal(err)
	}
	holdEveryField(t, "a machine's history", exampleUnder(t, string(page), "### What each node's machine did"), rendered)
}

// THE DASHBOARD OFFERS EVERY WINDOW A MACHINE'S HISTORY IS READ IN, and none it is not.
//
// Mutation: rename a window on either side.
func TestTheDashboardAsksForEveryWindowOfAHistory(t *testing.T) {
	t.Parallel()
	var windows []string
	for _, w := range advisordomain.MachineWindows {
		windows = append(windows, string(w))
	}
	holdStrings(t, clientsource.Tree(t), "MACHINE_WINDOWS", windows, "window of a machine's history")
}

// ASK CREWLET READS A MACHINE'S HISTORY WHOLE IN ONE STEP, as its generic read asks for it
// where the model names no points: every figure of a server of two volumes, to the last
// step of the last of them.
//
// Mutation: drop the read's points, and the route's own default is cut before the model.
func TestAskCrewletReadsAMachinesHistoryInOneStep(t *testing.T) {
	t.Parallel()
	a := machineApp(t)
	table, err := catalog.NewRouteTable(a.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	var reader catalog.Tool
	for _, tool := range catalog.GenericTools(table, iam.Principal{Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}, nil) {
		if tool.Name == catalog.ReadAPITool {
			reader = tool
		}
	}
	for _, window := range []string{"", "hour", "month"} {
		args := map[string]any{"route": "GET /fleet/history/{node}", "path": map[string]any{"node": "data-1"}}
		if window != "" {
			args["query"] = map[string]any{"window": window}
		}
		req, err := reader.Request(args)
		if err != nil {
			t.Fatal(err)
		}
		shaped, err := catalog.Shape(reader, args, exec.Response{Status: http.StatusOK, Body: askHarness(t, a, req)},
			provenance.NewBoundary(), time.Now(), cards.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("a history %s is %d bytes of the %d a step reads", req.Query.Encode(), len(shaped.Model), cards.ModelBytes)
		if len(shaped.Model) > cards.ModelBytes || strings.Contains(shaped.Model, "[cut here") ||
			!strings.Contains(shaped.Model, "/var/lib/stream") {
			t.Errorf("asked %s, the model reads %d bytes of a history, cut %v: want the whole of it", req.Query.Encode(),
				len(shaped.Model), strings.Contains(shaped.Model, "[cut here"))
		}
	}
}
