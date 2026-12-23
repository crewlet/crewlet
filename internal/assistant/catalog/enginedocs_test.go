package catalog_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/reference"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// shippedDocs is the documentation as a node's wiring hands it over, its index shared by
// every test here.
var shippedDocs = catalog.NewEngineDocs(reference.Expand)

// everyTool is every tool a person may be offered whatever the API's routes: the
// curated ones, and the docs tools beside them.
func everyTool() []catalog.Tool { return append(catalog.Tools(), shippedDocs.Tools()...) }

// docsTool is the docs tool named name.
func docsTool(t *testing.T, name string) catalog.Tool {
	t.Helper()
	tools := shippedDocs.Tools()
	i := slices.IndexFunc(tools, func(tool catalog.Tool) bool { return tool.Name == name })
	if i < 0 {
		t.Fatalf("the documentation has no tool %s", name)
	}
	return tools[i]
}

// The docs tools are offered with no app; a search answers sections by path, a
// read answers one within a docs answer's bound, its title told apart for a run
// that keeps what it read, and a missing page is refused.
// A catalogue handed no documentation offers neither, rather than a tool that
// cannot answer.
func TestCrewletsOwnDocumentationIsEverybodysToRead(t *testing.T) {
	t.Parallel()
	nobody := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Stage: iam.StageActive}
	offered := (&catalog.API{Docs: shippedDocs}).Offered(nobody, nil)
	without := (&catalog.API{}).Offered(nobody, nil)
	for _, name := range []string{catalog.SearchEngineDocsTool, catalog.ReadEngineDocTool} {
		named := func(t catalog.Tool) bool { return t.Name == name }
		if !slices.ContainsFunc(offered, named) {
			t.Errorf("%s is not offered to a person holding no app", name)
		}
		if slices.ContainsFunc(without, named) {
			t.Errorf("%s is offered by a catalogue that was handed no documentation", name)
		}
	}
	search := docsTool(t, catalog.SearchEngineDocsTool)
	found, err := search.Docs(catalog.Args{"query": "request_access grant hours"})
	if err != nil {
		t.Fatal(err)
	}
	first := ""
	for _, line := range strings.Split(found, "\n") {
		if strings.HasPrefix(line, "1. ") {
			first = strings.TrimPrefix(line, "1. ")
		}
	}
	if !strings.HasPrefix(first, "docs/") && !strings.HasPrefix(first, "adr/") {
		t.Fatalf("the search answered no section by its path:\n%s", found)
	}
	read := docsTool(t, catalog.ReadEngineDocTool)
	text, err := read.Docs(catalog.Args{"path": first})
	if err != nil || !strings.HasPrefix(text, first) || len(text) > 15<<10 {
		t.Errorf("reading %s answered %d bytes beginning %.120q, %v", first, len(text), text, err)
	}
	if title, same, err := shippedDocs.Read(first, ""); err != nil || same != text || title == "" ||
		!strings.HasPrefix(text, first+"\n"+title+"\n") {
		t.Errorf("read for a run, %s is titled %q (%v), want the title its text begins with and the same text", first,
			title, err)
	}
	if _, err := read.Docs(catalog.Args{"path": "docs/nothing-here.md"}); !errors.Is(err,
		catalog.ErrInvalidArguments) || !strings.Contains(err.Error(), "search") {
		t.Errorf("a page the tree lacks answered %v, want a refusal saying to search", err)
	}
	whole, err := read.Docs(catalog.Args{"path": "docs/reference/api-endpoints.md"})
	if err != nil || len(whole) > 15<<10 || !strings.Contains(whole, "Sections of this page") {
		t.Errorf("the reference's top reads %d bytes (%v), want its top and its sections "+
			"within what a docs answer holds", len(whole), err)
	}
}

// THE GENERATED PAGES ARE SEARCHED WHOLE: a metric's name and an alarm's kind
// each find a section of the page that explains it which that page, as committed,
// holds only a marker for.
//
// Mutation: index the pages as committed, and both go red.
func TestAMetricAndAnAlarmAreFoundInTheDocumentation(t *testing.T) {
	t.Parallel()
	search := docsTool(t, catalog.SearchEngineDocsTool)
	for query, page := range map[string]string{
		metrics.AlarmTransitionsDropped:         "docs/reference/metrics.md#counters",
		string(statelog.KindMCPApprovalWaiting): "docs/reference/alarms.md#alarms-about-a-log-a-model-or-a-server",
	} {
		found, err := search.Docs(catalog.Args{"query": query})
		if err != nil || !strings.Contains(found, ". "+page+"\n") {
			t.Errorf("searching %q does not find %s (%v):\n%s", query, page, err, found)
		}
	}
}
