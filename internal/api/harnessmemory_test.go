package api_test

import (
	"context"
	"encoding/json"
	"fmt"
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

func (o *oneHarnessFile) HarnessUnmerged(_ context.Context, _, _, path, digest string,
	_ statelog.Freshness) (executordomain.HarnessUnmerged, error) {
	return executordomain.HarnessUnmerged{Path: path, Digest: digest}, nil
}

func (o *oneHarnessFile) OpenHarnessFile(_ context.Context, f executordomain.HarnessFile) (string, error) {
	return f.Content, nil
}

func (o *oneHarnessFile) VendorKept(string) []string { return nil }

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

// chunkFormat splits a file into HarnessSetMaxEntries equal entries, as a
// format of many entries does at its cap.
type chunkFormat struct{}

func (chunkFormat) Name() string { return "chunks" }

func (chunkFormat) Split(content string) ([]executorkeep.Entry, error) {
	n := executorkeep.HarnessSetMaxEntries
	entries := make([]executorkeep.Entry, 0, n)
	for i := range n {
		entries = append(entries, executorkeep.Entry{Key: fmt.Sprintf("e%03d", i),
			Text: content[i*len(content)/n : (i+1)*len(content)/n]})
	}
	return entries, nil
}

func (chunkFormat) Join(entries []executorkeep.Entry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Text)
	}
	return b.String()
}

// cappedFiles is a seat whose files are each at every cap at once: the
// largest file, every byte of it `fill`, split into a set's every entry, each
// naming a turn that read TurnAuthorsMax authors of the longest handle, its
// path and writer at their caps of the byte JSON escapes most.
func newCappedFile(fill string) *oneHarnessFile {
	turn := uuid.NewString()
	var authors []executorkeep.EntryAuthor
	for range executorkeep.TurnAuthorsMax {
		authors = append(authors, executorkeep.EntryAuthor{Kind: iam.ActorOperator,
			Seat: strings.Repeat("s", iam.MaxLogin)})
	}
	read := &executorkeep.TurnProvenance{Turn: turn, Authors: authors, MoreAuthors: 1 << 20, Outside: true,
		Web: true}
	content := strings.Repeat(fill, executorkeep.HarnessFileMaxBytes/len(fill))
	f := executordomain.HarnessFile{Handle: "cto", Harness: "claude-code",
		Path: strings.Repeat("<", executorkeep.HarnessPathMaxBytes), Kind: executorkeep.FileMemory,
		Format: chunkFormat{}.Name(), Size: int64(len(content)), Inline: true, Content: content,
		WrittenBy: strings.Repeat("<", executorkeep.ActorMaxBytes), WrittenAt: time.Now().UTC()}
	parts, _ := chunkFormat{}.Split(content)
	for _, p := range parts {
		f.Entries = append(f.Entries, executordomain.HarnessEntry{Key: p.Key, Turn: turn, Provenance: read})
	}
	return &oneHarnessFile{file: f}
}

// cappedApp serves seat, splitting by chunkFormat.
func cappedApp(t *testing.T, seat queries.SeatHarnessMemory) *api.App {
	t.Helper()
	c, err := config.ParseCompany([]byte(rosterCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	formats := executorkeep.BuiltinFormats()
	formats[chunkFormat{}.Name()] = chunkFormat{}
	return newApp(t, api.Options{Runtime: &fakeRuntime{}, Sources: queries.Sources{
		FleetTime: fleettime.New(nil, nil), Company: companySource(t, c), HarnessMemory: seat,
		HarnessFormats: formats}})
}

// askHarness GETs req of a as the fixture's credential, its body.
func askHarness(t *testing.T, a *api.App, req exec.Request) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, authed(httptest.NewRequest(http.MethodGet, req.Path+"?"+req.Query.Encode(), nil)))
	body, _ := io.ReadAll(rec.Result().Body)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %.300s", req.Path, rec.Code, body)
	}
	return body
}

const cappedFilePath = "/agents/cto/memory/harness/claude-code/file"

// A HARNESS FILE AT ITS CAPS IS SENT WHOLE TO A PERSON, within the reply
// every transport carries: the largest file, every byte escaped six times
// (`<`), split into its set's every entry, each naming its turn's authors at
// their caps. Its parts' bound counts what the answer sends of them, so no
// count of entries takes the answer past it.
//
// Mutation: lower the view's bound under what such a file sends, or raise it
// past the reply, and a check goes red.
func TestAHarnessFileAtItsCapsIsSentWhole(t *testing.T) {
	t.Parallel()
	if queries.SeatHarnessFileViewMaxBytes >= queue.MaxPayloadBytes {
		t.Fatalf("the view's bound is %d bytes, no room under the %d-byte reply for the file's row",
			queries.SeatHarnessFileViewMaxBytes, queue.MaxPayloadBytes)
	}
	seat := newCappedFile("<")
	body := askHarness(t, cappedApp(t, seat), exec.Request{Path: cappedFilePath,
		Query: url.Values{"path": {seat.file.Path}}})
	var got queries.HarnessFileAnswer
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Cut || got.PartsOmitted != 0 || len(got.Parts) != executorkeep.HarnessSetMaxEntries ||
		len(body) > queue.MaxPayloadBytes {
		t.Errorf("a file at its caps answers %d bytes, cut=%v, %d parts and %d omitted; want all %d parts "+
			"within the %d-byte reply", len(body), got.Cut, len(got.Parts), got.PartsOmitted,
			executorkeep.HarnessSetMaxEntries, queue.MaxPayloadBytes)
	}
}

// THE ASSISTANT'S READ OF A HARNESS FILE ARRIVES WHOLE IN WHAT ITS MODEL
// READS, as its generic read asks for it and shapes it: for a file at every
// cap at once, of the bytes the model's own encoding doubles (`"`) and of
// those the answer's escapes most (`<`), the model reads `cut`, the file's
// size and how many entries were left out, inside cards.ModelBytes, with no
// cut of the model's own (fitAnswer's note), however many entries the file
// holds.
//
// Mutation: raise the assistant's parts_bytes past what its model reads, or
// measure a part by its text alone, and a check goes red.
func TestTheHarnessFileViewFitsItsPathsBounds(t *testing.T) {
	t.Parallel()
	for _, fill := range []string{`"`, "<"} {
		seat := newCappedFile(fill)
		a := cappedApp(t, seat)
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
		args := map[string]any{"route": "GET /agents/{id}/memory/harness/{harness}/file",
			"path":  map[string]any{"id": "cto", "harness": "claude-code"},
			"query": map[string]any{"path": seat.file.Path}}
		req, err := reader.Request(args)
		if err != nil {
			t.Fatal(err)
		}
		if req.Query.Get("parts_bytes") == "" {
			t.Fatalf("the assistant's read asks for %v, want its parts_bytes", req.Query)
		}
		body := askHarness(t, a, req)
		var sent queries.HarnessFileAnswer
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Fatal(err)
		}
		shaped, err := catalog.Shape(reader, args, exec.Response{Status: http.StatusOK, Body: body},
			provenance.NewBoundary(), time.Now(), cards.Options{})
		if err != nil {
			t.Fatal(err)
		}
		size := strconv.Itoa(executorkeep.HarnessFileMaxBytes)
		omitted := `\"parts_omitted\":` + strconv.Itoa(sent.PartsOmitted)
		if len(shaped.Model) > cards.ModelBytes || strings.Contains(shaped.Model, "[cut here") ||
			!sent.Cut || sent.PartsOmitted == 0 || len(sent.Parts) == 0 ||
			!strings.Contains(shaped.Model, `\"cut\":true`) || !strings.Contains(shaped.Model, `\"size\":`+size) ||
			!strings.Contains(shaped.Model, omitted) {
			t.Errorf("of %q: the model reads %d of %d bytes, cut by its own bound %v, of an answer of %d "+
				"parts and %d omitted: want them whole, with cut, the size and the count left out",
				fill, len(shaped.Model), cards.ModelBytes, strings.Contains(shaped.Model, "[cut here"),
				len(sent.Parts), sent.PartsOmitted)
		}
	}
}
