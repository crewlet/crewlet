package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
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

// THE HARNESS FILE VIEW FITS ITS PATHS' BOUNDS, at a file at the view's bound
// whose every byte JSON escapes most (`<`), its row at its caps:
//
//   - A PERSON'S READ: the view's bound is the transcript page's, and that text
//     escaped six times fits the reply every transport carries
//     (queue.MaxPayloadBytes); the route's whole answer does.
//   - THE ASSISTANT'S READ, asked and shaped as its generic read does: the
//     text it asked for whole, `cut` and the file's size, inside what the
//     model reads (cards.ModelBytes), with no cut of the model's own.
//
// Mutation: raise the view's bound past the transcript's, or the assistant's
// text_bytes past what its model reads, and a check goes red.
func TestTheHarnessFileViewFitsItsPathsBounds(t *testing.T) {
	t.Parallel()
	if queries.SeatHarnessFileViewMaxBytes > executor.TranscriptMaxBytes ||
		6*queries.SeatHarnessFileViewMaxBytes >= queue.MaxPayloadBytes {
		t.Fatalf("the view's bound is %d bytes: past the transcript page's %d, or past the %d-byte reply "+
			"once escaped", queries.SeatHarnessFileViewMaxBytes, executor.TranscriptMaxBytes,
			queue.MaxPayloadBytes)
	}
	c, err := config.ParseCompany([]byte(rosterCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	turn := uuid.NewString()
	var authors []executorkeep.EntryAuthor
	for range executorkeep.TurnAuthorsMax {
		authors = append(authors, executorkeep.EntryAuthor{Kind: iam.ActorAgent,
			Seat: strings.Repeat("s", 32)})
	}
	read := &executorkeep.TurnProvenance{Turn: turn, Authors: authors, MoreAuthors: 99, Outside: true, Web: true}
	text := strings.Repeat("<", queries.SeatHarnessFileViewMaxBytes)
	seat := &oneHarnessFile{file: executordomain.HarnessFile{Handle: "cto", Harness: "claude-code",
		Path: strings.Repeat("<", executorkeep.HarnessPathMaxBytes), Kind: executorkeep.FileMemory,
		Format: executorkeep.WholeFile.Name(), Size: int64(len(text)), Inline: true, Content: text,
		WrittenBy: strings.Repeat("<", executorkeep.ActorMaxBytes), WrittenAt: time.Now().UTC(),
		Entries: []executordomain.HarnessEntry{{Turn: turn, Provenance: read}}}}
	a := newApp(t, api.Options{Runtime: &fakeRuntime{}, Sources: queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, c), HarnessMemory: seat}})
	ask := func(req exec.Request) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, authed(httptest.NewRequest(http.MethodGet, req.Path+"?"+req.Query.Encode(), nil)))
		body, _ := io.ReadAll(rec.Result().Body)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", req.Path, rec.Code, body)
		}
		return body
	}
	path := "/agents/cto/memory/harness/claude-code/file"
	whole := ask(exec.Request{Path: path, Query: url.Values{"path": {seat.file.Path}}})
	if len(whole) > queue.MaxPayloadBytes {
		t.Errorf("a person's read of the file answers %d bytes, past the %d-byte reply", len(whole),
			queue.MaxPayloadBytes)
	}

	table, err := catalog.NewRouteTable(a.AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	var reader catalog.Tool
	for _, tool := range catalog.GenericTools(table, iam.Principal{Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}}, nil) {
		if tool.Name == catalog.ReadAPITool {
			reader = tool
		}
	}
	args := map[string]any{"route": "GET /agents/{id}/memory/harness/{harness}/file",
		"path": map[string]any{"id": "cto", "harness": "claude-code"}, "query": map[string]any{"path": seat.file.Path}}
	req, err := reader.Request(args)
	if err != nil {
		t.Fatal(err)
	}
	asked, err := strconv.Atoi(req.Query.Get("text_bytes"))
	if err != nil || asked <= 0 {
		t.Fatalf("the assistant's read asks for text_bytes %q, want a bound", req.Query.Get("text_bytes"))
	}
	body := ask(req)
	shaped, err := catalog.Shape(reader, args, exec.Response{Status: http.StatusOK, Body: body},
		provenance.NewBoundary(), time.Now(), cards.Options{})
	if err != nil {
		t.Fatal(err)
	}
	size := strconv.Itoa(queries.SeatHarnessFileViewMaxBytes)
	if len(shaped.Model) > cards.ModelBytes || strings.Contains(shaped.Model, "[cut here") ||
		!strings.Contains(shaped.Model, `\"cut\":true`) || !strings.Contains(shaped.Model, `\"size\":`+size) ||
		strings.Count(shaped.Model, `u003c`) < asked+executorkeep.HarnessPathMaxBytes+executorkeep.ActorMaxBytes {
		t.Errorf("the model reads %d of %d bytes, cut by its own bound %v, with cut=%v and size=%v and %d "+
			"escaped bytes of the %d asked for: want the asked-for text whole, cut and its size",
			len(shaped.Model), cards.ModelBytes, strings.Contains(shaped.Model, "[cut here"),
			strings.Contains(shaped.Model, `\"cut\":true`), strings.Contains(shaped.Model, `\"size\":`+size),
			strings.Count(shaped.Model, `u003c`), asked)
	}
}
