package companyexport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

type fakeChat struct {
	rooms    []chatlet.Channel
	messages map[string][]chatlet.ExportedMessage
	// unreadable is what each page says a newer build wrote.
	unreadable int
}

func (f fakeChat) SharedRooms(_ context.Context, after string, _ statelog.Freshness) (chatlet.SharedRoomsPage, error) {
	for i, r := range f.rooms {
		if r.ID > after {
			return chatlet.SharedRoomsPage{Rooms: f.rooms[i : i+1], Next: r.ID, Unreadable: f.unreadable}, nil
		}
	}
	return chatlet.SharedRoomsPage{}, nil
}

// SharedRoomMessages answers one message a page, so a section reading only
// the first page misses messages.
func (f fakeChat) SharedRoomMessages(_ context.Context, room string, after int64,
	_ statelog.Freshness) (chatlet.SharedMessagesPage, error) {
	for _, m := range f.messages[room] {
		if m.Seq > after {
			return chatlet.SharedMessagesPage{Messages: []chatlet.ExportedMessage{m}, Next: m.Seq,
				Unreadable: f.unreadable}, nil
		}
	}
	return chatlet.SharedMessagesPage{}, nil
}

// EVERY SHARED ROOM IS EXPORTED WITH EVERY MESSAGE, page after page, oldest
// first.
func TestEverySharedRoomIsExportedWithItsMessages(t *testing.T) {
	t.Parallel()
	msg := func(seq int64, body string) chatlet.ExportedMessage {
		return chatlet.ExportedMessage{Message: chatlet.Message{ID: body, Body: body}, Seq: seq}
	}
	got := entries(t, ChatSection(fakeChat{
		rooms:    []chatlet.Channel{{ID: "room-a", Kind: chatlet.KindPublic}, {ID: "room-b", Kind: chatlet.KindUnit}},
		messages: map[string][]chatlet.ExportedMessage{"room-a": {msg(1, "first"), msg(2, "second")}},
	}))
	if len(got) != 4 || got["room-b/messages.jsonl"] != "" {
		t.Fatalf("the chat exported is %v", keys(got))
	}
	lines := strings.Split(strings.TrimSpace(got["room-a/messages.jsonl"]), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"first"`) || !strings.Contains(lines[1], `"second"`) {
		t.Errorf("room-a's messages = %q", got["room-a/messages.jsonl"])
	}
}

// WHAT A NEWER BUILD WROTE IS COUNTED IN THE MANIFEST: the chat section is
// short of it, and an archive that does not say so reads as whole.
func TestChatANewerBuildWroteIsCountedInTheManifest(t *testing.T) {
	t.Parallel()
	chat := fakeChat{rooms: []chatlet.Channel{{ID: "room-a", Kind: chatlet.KindPublic}},
		messages: map[string][]chatlet.ExportedMessage{"room-a": {{Seq: 1}}}, unreadable: 1}
	var buf bytes.Buffer
	m, err := Write(t.Context(), &buf, "Acme", "test", time.Now(), []Section{ChatSection(chat)})
	if err != nil {
		t.Fatal(err)
	}
	// The room page and the message page holding a row each count one.
	if !slices.Contains(m.LeftOut, LeftOut{What: "2 chat rooms or messages",
		Why: "A newer build of the engine wrote them, and the node that built the archive cannot read them."}) {
		t.Errorf("the rows a newer build wrote are not counted: %+v", m.LeftOut)
	}
	chat.unreadable = 0
	if m, _ := Write(t.Context(), &buf, "Acme", "test", time.Now(), []Section{ChatSection(chat)}); len(m.LeftOut) != len(leftOut) {
		t.Errorf("a whole chat section is said to have a gap: %+v", m.LeftOut)
	}
}

// fakeWork answers every read a page at a time, smaller than the item's own
// rows, so a section reading only the first page misses some.
type fakeWork struct {
	items    map[string]worklet.TaskDetail
	comments map[string][]worklet.Comment        // in written order
	history  map[string][]worklet.ActivityRecord // newest first
	flow     map[string][]worklet.FlowEntry      // newest first
}

func (f fakeWork) EveryTaskID(_ context.Context, after string, _ statelog.Freshness) ([]string, string, error) {
	for _, id := range []string{"t-1", "t-2"} {
		if id > after {
			return []string{id}, id, nil
		}
	}
	return nil, "", nil
}

// Task answers a thread page of two, newest page first, each in written
// order, as the tracker does; its cursor is how many it has answered.
func (f fakeWork) Task(_ context.Context, id string, want worklet.DetailWants, _ statelog.Freshness) (worklet.TaskDetail, error) {
	d := f.items[id]
	if !want.Comments {
		return d, nil
	}
	thread := f.comments[id]
	read, _ := strconv.Atoi(want.CommentCursor)
	end := len(thread) - read
	d.Comments = thread[max(end-2, 0):end]
	if end-2 > 0 {
		d.CommentsCursor = strconv.Itoa(read + 2)
	}
	return d, nil
}

func (f fakeWork) Activity(_ context.Context, q worklet.ActivityQuery, _ time.Time) (worklet.ActivityAnswer, error) {
	at, rows := page(q.Cursor, f.history[q.Task])
	return worklet.ActivityAnswer{Records: rows, NextCursor: at}, nil
}

func (f fakeWork) FlowHistory(_ context.Context, id, cursor string, _ statelog.Freshness) ([]worklet.FlowEntry, string, error) {
	at, rows := page(cursor, f.flow[id])
	return rows, at, nil
}

// page is one row of all after the cursor, an index, and the next one.
func page[T any](cursor string, all []T) (string, []T) {
	i, _ := strconv.Atoi(cursor)
	if i >= len(all) {
		return "", nil
	}
	if i+1 == len(all) {
		return "", all[i:]
	}
	return strconv.Itoa(i + 1), all[i : i+1]
}

// EVERY WORK ITEM IS EXPORTED WITH ALL OF ITS COMMENTS, HISTORY AND FLOW,
// page after page, each newest first, under its project; an item whose key
// another claimed first under its id.
//
// Mutations, each red: read one page of any of the three and its file is
// short; drop the thread page's reversal and the comments are out of order.
func TestEveryWorkItemIsExportedWithAllItsComments(t *testing.T) {
	t.Parallel()
	comments := []worklet.Comment{{ID: "c-1"}, {ID: "c-2"}, {ID: "c-3"}, {ID: "c-4"}, {ID: "c-5"}}
	got := entries(t, WorkSection(fakeWork{
		items: map[string]worklet.TaskDetail{
			"t-1": {Task: worklet.Task{ID: "t-1", Key: "ENG-1", Project: "ENG", Title: "Ship"}},
			"t-2": {Task: worklet.Task{ID: "t-2", Key: "ENG-1", Project: "ENG", Title: "Plan"}, KeyCollision: true},
		},
		comments: map[string][]worklet.Comment{"t-1": comments},
		history:  map[string][]worklet.ActivityRecord{"t-1": {{ID: "h-3"}, {ID: "h-2"}, {ID: "h-1"}}},
		flow:     map[string][]worklet.FlowEntry{"t-1": {{FlowRecord: worklet.FlowRecord{ID: "f-2"}}, {FlowRecord: worklet.FlowRecord{ID: "f-1"}}}},
	}))
	if len(got) != 8 || !strings.Contains(got["ENG/ENG-1/item.json"], `"Ship"`) ||
		!strings.Contains(got["ENG/t-2/item.json"], `"Plan"`) || got["ENG/t-2/comments.jsonl"] != "" {
		t.Fatalf("the work exported is %v", keys(got))
	}
	for file, want := range map[string][]string{
		"comments.jsonl": {"c-5", "c-4", "c-3", "c-2", "c-1"},
		"history.jsonl":  {"h-3", "h-2", "h-1"},
		"flow.jsonl":     {"f-2", "f-1"},
	} {
		var ids []string
		for _, line := range strings.Split(strings.TrimSpace(got["ENG/ENG-1/"+file]), "\n") {
			var row struct{ ID string }
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			ids = append(ids, row.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("ENG-1's %s holds %v, want %v", file, ids, want)
		}
	}
}

type fakeHistory struct {
	rows     map[string][]store.EventRecord
	complete bool
}

// SeatPhases answers one record a page, newest first.
func (f fakeHistory) SeatPhases(_ context.Context, agentID string, before *store.Cursor) (eventfan.Listing, eventfan.Coverage, error) {
	rows := f.rows[agentID]
	i := 0
	if before != nil {
		for i < len(rows) && rows[i].ID != before.ID {
			i++
		}
		i++
	}
	if i >= len(rows) {
		return eventfan.Listing{}, eventfan.Coverage{Complete: f.complete}, nil
	}
	return eventfan.Listing{Rows: rows[i : i+1], More: i+1 < len(rows)}, eventfan.Coverage{Complete: f.complete}, nil
}

// EACH AGENT SEAT'S TURNS ARE EXPORTED, every page, a person's seat never;
// and a history some node did not answer for is named in the manifest.
func TestEachAgentsHistoryIsExportedAndAGapIsSaid(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	release, _ := org.DeriveAgentID("Acme", "release")
	turn := func(id string) store.EventRecord {
		return store.EventRecord{ID: id, Type: "agent_phase_completed", Time: time.Unix(0, 0)}
	}
	h := fakeHistory{rows: map[string][]store.EventRecord{release.String(): {turn("e-2"), turn("e-1")}}}
	got := entries(t, HistorySection(h, r.doc))
	if lines := strings.Split(strings.TrimSpace(got["release/turns.jsonl"]), "\n"); len(lines) != 2 {
		t.Errorf("release's turns = %q", got["release/turns.jsonl"])
	}
	if _, ok := got["founder/turns.jsonl"]; ok {
		t.Error("a person's seat was exported as an agent's history")
	}
	var buf bytes.Buffer
	m, err := Write(t.Context(), &buf, "Acme", "test", time.Now(), []Section{HistorySection(h, r.doc)})
	if err != nil {
		t.Fatal(err)
	}
	said, _ := json.Marshal(m.LeftOut)
	if !strings.Contains(string(said), "part of release's history") {
		t.Errorf("a history some node did not answer for is not said: %s", said)
	}
	h.complete = true
	if m, _ := Write(t.Context(), &buf, "Acme", "test", time.Now(), []Section{HistorySection(h, r.doc)}); len(m.LeftOut) != len(leftOut) {
		t.Errorf("a whole history is said to have a gap: %+v", m.LeftOut)
	}
}

type fakeArtifacts struct {
	heads    []artifactsdomain.LiveHead
	versions map[string]artifactsdomain.Version
	assets   map[string][]artifactsdomain.Asset
}

func (f fakeArtifacts) LiveHeads(_ context.Context, after string, _ statelog.Freshness) ([]artifactsdomain.LiveHead, string, error) {
	if after != "" {
		return nil, "", nil
	}
	return f.heads, f.heads[len(f.heads)-1].ID.String(), nil
}

func (f fakeArtifacts) Version(_ context.Context, id artifacts.ID, _ int) (artifactsdomain.Version, error) {
	return f.versions[id.String()], nil
}

func (f fakeArtifacts) Assets(_ context.Context, id artifacts.ID) ([]artifactsdomain.Asset, error) {
	return f.assets[id.String()], nil
}

// fakeData is one artifact's datastore: a shared collection one row a page,
// and a private one no export may read.
type fakeData struct {
	t    *testing.T
	rows []artifactdata.Doc
}

func (fakeData) Schema(context.Context, artifacts.ID) ([]artifacts.Collection, error) {
	return []artifacts.Collection{{Name: "notes", Read: artifacts.ReadAll},
		{Name: "mine", Read: artifacts.ReadPrivate}}, nil
}

func (f fakeData) Docs(_ context.Context, _ artifacts.ID, rd artifactdata.Reading, collection string,
	_ int64, cursor string, _ int) (artifactdata.DocPage, error) {
	if collection != "notes" || !artifactdata.Readable(artifacts.ReadEditors, rd, "") {
		f.t.Errorf("the export read collection %q as %+v", collection, rd)
		return artifactdata.DocPage{}, artifactdata.ErrNotFound
	}
	after, rows := page(cursor, f.rows)
	return artifactdata.DocPage{Docs: rows, After: after}, nil
}

// EVERY LIVE ARTIFACT'S HEAD VERSION IS EXPORTED, its files and assets read
// from the store, and each datastore collection but a private one, every page
// of it: a sheet's content is its datastore.
//
// Mutations, each red: leave the assets out, or the collections, and their
// files are missing; export a private collection and the fake refuses it.
func TestEveryLiveArtifactIsExported(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	put := func(content string) objstore.Object {
		o, err := r.store.Put(t.Context(), strings.NewReader(content), 1<<20, objstore.PutMeta{})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	id, logo := artifacts.ID(uuid.New()), uuid.New()
	var v artifactsdomain.Version
	v.Manifest.Files = []artifacts.Entry{{Path: "index.html", Object: put("<p>hi</p>")}}
	note := func(id, title string) artifactdata.Doc {
		return artifactdata.Doc{Collection: "notes", ID: id, Fields: json.RawMessage(`{"title":"` + title + `"}`)}
	}
	got := entries(t, ArtifactsSection(fakeArtifacts{
		heads:    []artifactsdomain.LiveHead{{ID: id, Title: "Home", Head: 3}},
		versions: map[string]artifactsdomain.Version{id.String(): v},
		assets: map[string][]artifactsdomain.Asset{id.String(): {{ID: logo, Name: "logo.png",
			ContentType: "image/png", Object: put("png bytes")}}},
	}, fakeData{t: t, rows: []artifactdata.Doc{note("d-1", "Ship it"), note("d-2", "Plan it")}}, nil, r.store))
	dir := id.String() + "/"
	if got[dir+"files/index.html"] != "<p>hi</p>" || !strings.Contains(got[dir+"artifact.json"], `"Home"`) ||
		!strings.Contains(got[dir+"artifact.json"], `"logo.png"`) || got[dir+"assets/"+logo.String()] != "png bytes" {
		t.Errorf("the artifacts exported are %v", got)
	}
	if csv := got[dir+"data/notes.csv"]; !strings.Contains(csv, "Ship it") || !strings.Contains(csv, "Plan it") {
		t.Errorf("the shared collection exported is %q", csv)
	}
	if _, ok := got[dir+"data/mine.csv"]; ok || len(got) != 4 {
		t.Errorf("the artifact's files are %v; want no private collection", keys(got))
	}
}

// unzipped is every file of an archive, read whole.
func unzipped(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name] = string(b)
	}
	return out
}

// AN AGENT'S TURNS ARE EXPORTED WHOLE, a turn a direct conversation woke and a
// tool's answer carrying a private room's message among them, as an
// administrator reads them in the company's trail; and the manifest says so,
// rather than claim no private conversation reaches an archive.
//
// Mutations, each red: write a phase without its payload and the words are
// gone; put back the manifest's old claim and it no longer says what turns hold.
func TestAnAgentsTurnsAreWholeAndTheManifestSaysWhatTheyHold(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	release, _ := org.DeriveAgentID("Acme", "release")
	phase, err := json.Marshal(types.AgentPhaseCompleted{
		Trigger: types.Trigger{Type: "chat_message", Summary: "ada, in a direct conversation: the offer is 40k",
			Origin: types.TriggerOrigin{Kind: types.OriginChatMessage, ID: "msg-dm", Reason: string(chatlet.ReasonDM)}},
		ToolExecutions: []types.ToolExecution{{"tool": "chat_read", "result": "in #board (private): we close the office"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := fakeHistory{complete: true, rows: map[string][]store.EventRecord{release.String(): {
		{ID: "e-1", Type: "agent_phase_completed", Time: time.Unix(0, 0), Payload: phase}}}}
	var buf bytes.Buffer
	m, err := Write(t.Context(), &buf, "Acme", "test", time.Now(), []Section{HistorySection(h, r.doc)})
	if err != nil {
		t.Fatal(err)
	}
	turns := unzipped(t, buf.Bytes())["history/release/turns.jsonl"]
	for _, words := range []string{"the offer is 40k", "we close the office"} {
		if !strings.Contains(turns, words) {
			t.Errorf("the exported turn lost %q: %s", words, turns)
		}
	}
	i := slices.IndexFunc(m.LeftOut, func(l LeftOut) bool { return l.What == "private conversations" })
	if i < 0 || !strings.Contains(m.LeftOut[i].Why, "turns (history/) hold what it read and wrote, in the "+
		"private rooms, groups and direct conversations it took part in too") {
		t.Errorf("the manifest does not say what an agent's turns hold: %+v", m.LeftOut)
	}
}

// HOW FAR BACK TURNS GO IS THE EVENT LOGS' OWN WINDOW ([store.EventHistory]),
// in the manifest and in the operate guide's history row, so neither drifts
// from the logs.
//
// Mutation: write another figure in the guide's row, and this fails.
func TestHowFarBackTurnsGoIsTheEventLogsWindow(t *testing.T) {
	t.Parallel()
	days := fmt.Sprintf("%d days", store.EventHistory/(24*time.Hour))
	i := slices.IndexFunc(leftOut, func(l LeftOut) bool { return l.What == "older turns" })
	if i < 0 || !strings.Contains(leftOut[i].Why, ", "+days+",") {
		t.Errorf("the manifest's older turns entry does not say %s: %+v", days, leftOut)
	}
	page, err := os.ReadFile("../../docs/guides/operate.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(page), "\n") {
		if strings.HasPrefix(line, "| `history/<handle>/turns.jsonl` |") {
			if !strings.Contains(line, "("+days+")") {
				t.Errorf("the operate guide's history row does not say %s: %s", days, line)
			}
			return
		}
	}
	t.Error("the operate guide has no history row")
}
