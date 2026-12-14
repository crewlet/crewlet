package api_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

// oneHarnessFile is a seat whose one harness keeps one file inline, recording
// what each read was asked.
type oneHarnessFile struct {
	file executordomain.HarnessFile

	setsOf, fileOf, harness, path string
}

func (o *oneHarnessFile) HarnessSets(_ context.Context, handle, _ string,
	_ statelog.Freshness) (executordomain.HarnessPage, error) {
	o.setsOf = handle
	return executordomain.HarnessPage{Sets: []executordomain.HarnessSet{{Handle: handle,
		Harness: o.file.Harness, Files: []executordomain.HarnessFile{o.file}}}}, nil
}

func (o *oneHarnessFile) HarnessFile(_ context.Context, handle, harness, path string,
	_ statelog.Freshness) (executordomain.HarnessFile, error) {
	o.fileOf, o.harness, o.path = handle, harness, path
	return o.file, nil
}

func (o *oneHarnessFile) OpenHarnessFile(_ context.Context, f executordomain.HarnessFile) (string, error) {
	return f.Content, nil
}

// THE HARNESS MEMORY ROUTES ASK THEIR QUESTIONS: the listing under the seat's
// memory, and one file by its harness's segment and its path in `?path=`,
// slashes and all, since no segment may hold them.
//
// Mutation: map a wildcard onto another parameter, or drop either route from
// the table, and a check goes red.
func TestTheHarnessMemoryRoutesAskTheirQuestions(t *testing.T) {
	t.Parallel()
	c, err := config.ParseCompany([]byte(rosterCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	seat := &oneHarnessFile{file: executordomain.HarnessFile{Handle: "cto", Harness: "claude-code",
		Path: "memory/release notes.md", Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
		Size: 7, Inline: true, Content: "kept it"}}
	a := newApp(t, api.Options{Runtime: &fakeRuntime{}, Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, c), HarnessMemory: seat}})

	code, body := get(t, a, "/agents/cto/memory/harness")
	harnesses, _ := body["harnesses"].([]any)
	if code != http.StatusOK || seat.setsOf != "cto" || len(harnesses) != 1 {
		t.Errorf("GET /agents/cto/memory/harness = %d %v (read %q), want cto's one harness", code, body,
			seat.setsOf)
	}
	code, body = get(t, a, "/agents/cto/memory/harness/claude-code/file?path="+
		url.QueryEscape("memory/release notes.md"))
	parts, _ := body["parts"].([]any)
	if code != http.StatusOK || seat.fileOf != "cto" || seat.harness != "claude-code" ||
		seat.path != "memory/release notes.md" || len(parts) != 1 {
		t.Errorf("GET the file = %d %v (read %q's %q file %q), want cto's claude-code file by its path", code,
			body, seat.fileOf, seat.harness, seat.path)
	}
}
