package queries_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/errorcount"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// errorSources is a node that reads the fleet's status records off backend.
func errorSources(backend coord.Backend) queries.Sources {
	return queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeStatuses: recordsOf(backend)}
}

// THE FLEET'S ERRORS ARE EACH LIVE NODE'S OWN COUNT, ADDED UP BY NAME, with each node's
// words kept apart: one failing disk and one failing vendor can write the same name. A
// name keeps coming back once one node says so of its own, whatever is left of it this
// hour, or once the nodes logged it often enough between them, and those are first. A live
// node that has not said yet is named, never counted as one that logged nothing, and one
// that is gone or started again takes its old count with it.
//
// Mutations: count a node's record from before it started again; take a silent node for a
// quiet one; judge a name by one node's lines alone, or by this hour's lines alone; put the
// loudest first whatever it is.
func TestTheEnginesErrorsAreEachLiveNodesOwnCount(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	last := began.Add(40 * time.Minute)
	logged := func(name, component string, lines int, recurring bool, said string) coord.NodeError {
		return coord.NodeError{Name: name, Component: component, Lines: lines, Since: began, Last: last,
			Recurring: recurring, Said: said}
	}
	backend := coordmemory.New()
	says := func(node string, errs ...coord.NodeError) {
		t.Helper()
		presentNodeAsWritten(t, backend, node, &coord.NodeStatusRecord{Errors: errs})
	}
	says("node-a", logged("code_repos_not_applied", "gitlet", 1, true, "no space left"),
		logged("schedule_claim_failed", "schedule", errorcount.Often-2, false, "timeout"),
		logged("http_error", "api", errorcount.Often-1, false, ""))
	says("node-b", logged("schedule_claim_failed", "schedule", 2, false, "no responders"))
	says("node-c", logged("feed_unread", "atlas", 90, true, "it was said before node-c started again"))
	reclaimPresence(t, backend, "node-c")

	at := func(node string, lines int, said string) queries.EngineErrorNode {
		return queries.EngineErrorNode{Node: node, Lines: lines, Since: began, Last: last, Said: said}
	}
	want := queries.EngineErrorsAnswer{Silent: []string{"node-c"}, Errors: []queries.EngineErrorRow{
		{Name: "schedule_claim_failed", Component: "schedule", Lines: errorcount.Often, Recurring: true,
			Nodes: []queries.EngineErrorNode{at("node-a", errorcount.Often-2, "timeout"), at("node-b", 2, "no responders")}},
		{Name: "code_repos_not_applied", Component: "gitlet", Lines: 1, Recurring: true,
			Nodes: []queries.EngineErrorNode{at("node-a", 1, "no space left")}},
		{Name: "http_error", Component: "api", Lines: errorcount.Often - 1,
			Nodes: []queries.EngineErrorNode{at("node-a", errorcount.Often-1, "")}},
	}}
	if got := answer(t, errorSources(backend), "engine_errors", nil); !reflect.DeepEqual(got, want) {
		t.Errorf("the fleet's errors read\n%+v, want\n%+v", got, want)
	}
	quiet := queries.EngineErrorsAnswer{Errors: []queries.EngineErrorRow{}, Silent: []string{}}
	if got := answer(t, errorSources(coordmemory.New()), "engine_errors", nil); !reflect.DeepEqual(got, quiet) {
		t.Errorf("a fleet that logged none reads %+v, want lists with nothing in them", got)
	}
}

// A FINDING'S PAGE READS WHAT THIS ANSWER SENDS, every shape held both ways, and each list
// as a list where there is nothing in it, since the page goes through them unasked.
//
// Mutation: leave a list of a quiet fleet's answer unset.
func TestAFindingsPageReadsWhatTheErrorsAnswerSends(t *testing.T) {
	t.Parallel()
	backend := coordmemory.New()
	presentNodeAsWritten(t, backend, "node-a", &coord.NodeStatusRecord{Errors: []coord.NodeError{
		{Name: "code_repos_not_applied", Component: "gitlet", Lines: 1}}})
	body := asMap(t, answer(t, errorSources(backend), "engine_errors", nil))
	holdShape(t, "EngineErrorsAnswer", []map[string]any{body}, false)
	rows := rowsOf(t, body["errors"])
	holdShape(t, "EngineErrorRow", rows, false)
	holdShape(t, "EngineErrorNode", rowsOf(t, rows[0]["nodes"]), false)

	quiet := asMap(t, answer(t, errorSources(coordmemory.New()), "engine_errors", nil))
	members, err := clientsource.Interface(clientsource.Tree(t), "EngineErrorsAnswer")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if quiet[m.Name] == nil && !m.Nullable {
			t.Errorf("a fleet that logged nothing sends no %s, which the page reads as a list", m.Name)
		}
	}
}

// ERRORS THAT CANNOT BE READ ARE NOT NONE, and they are the engine's own running, so an
// administrator's: their words name hosts, paths and whoever answered.
//
// Mutations: answer a failed listing with what there was; let every member ask.
func TestTheEnginesErrorsAreAnAdministratorsToRead(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, errorSources(coordmemory.New()))
	requiresExactly(t, r, "engine_errors", iam.GrantAdmin)
	for name, spoil := range map[string]func(*queries.Sources){
		"who is live":        func(s *queries.Sources) { s.Coord = unreadableLeases{coordmemory.New()} },
		"the status records": func(s *queries.Sources) { s.NodeStatuses = unreadableRecords{} },
	} {
		s := errorSources(coordmemory.New())
		spoil(&s)
		r := queries.NewRegistry()
		queries.Register(r, s)
		if got, err := r.Answer(everyGrant(t), "engine_errors", nil); err == nil {
			t.Errorf("%s could not be read, and the errors read %+v", name, got)
		}
	}
	bare := queries.NewRegistry()
	queries.Register(bare, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: coordmemory.New()})
	if slices.Contains(bare.Names(), "engine_errors") {
		t.Error("a node with no status records answers for the fleet's errors")
	}
}
