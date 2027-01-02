package queries_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// claudeTasks is a Claude Code session's archive holding its record and one
// task file holding text.
func claudeTasks(t *testing.T, text string) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for _, m := range [][2]string{{"projects/crewlet/s.jsonl", `{"type":"user"}` + "\n"}, {"tasks/s/1.json", text}} {
		if err := tw.WriteHeader(&tar.Header{Name: m[0], Mode: 0o600, Size: int64(len(m[1])),
			Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// A SESSION'S PLANS ARE ANSWERED WITH THEIR RESET AND WHAT THE PACK SHED: the
// task files read from the session's object, redacted; whether a person may
// reset them; the conversation's newest reset, who made it, when, whether this
// session's next launch drops them and when a reset applies; the row's shed
// note; and the bounds the read is held to.
//
// Mutations, each red: hand the reset out as none, or as not pending where it
// landed past the row's read; drop the row's shed note; read the plans
// unredacted; drop the bounds.
func TestASessionsPlansAreAnsweredWithTheirResetAndWhatThePackShed(t *testing.T) {
	t.Parallel()
	store, _ := sessionObjectStore(t)
	row := sealedSession(t, store, "ana", claudeTasks(t, `{"subject":"ship it","key":"`+plantedKey+`"}`))
	row.Harness, row.ArchiveFormat = executor.ClaudeCodeName, executor.ClaudeCode{}.ArchiveFormat()
	stream := executordomain.Domain{}.Stream().Name
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	row.ReadThrough = statelog.Position{Stream: stream, Generation: 1, Seq: 4}
	row.PlansReset = executordomain.PlanReset{Position: statelog.Position{Stream: stream, Generation: 1, Seq: 9},
		ByKind: "person", By: "ana.diaz", At: at}
	row.ShedPlans = &executorkeep.ShedPlans{Files: []executorkeep.ShedPlan{{Path: "tasks/s/9.json", Bytes: 3 << 20}}}
	s := sessionSources(t, &stubSessions{rows: []executordomain.Session{row}}, store)
	got, err := askAsSeat(t, s, "ana", "executor_session_plans", map[string]any{"turn_id": row.Turn})
	if err != nil {
		t.Fatal(err)
	}
	answer := got.(queries.SessionPlansAnswer)
	plans := answer.Plans
	if answer.State != "read" || plans.Kind != executor.PlanFiles || !plans.Resettable || len(plans.Files) != 1 {
		t.Fatalf("answer = %s %+v, want one resettable task file read", answer.State, plans)
	}
	if f := plans.Files[0]; f.Path != "tasks/s/1.json" || !strings.Contains(f.Text, "ship it") ||
		strings.Contains(f.Text, plantedKey) {
		t.Errorf("the task file = %+v, want its text, redacted", f)
	}
	want := &queries.PlansResetShown{ByKind: "person", By: "ana.diaz", At: at, Pending: true,
		Applies: executordomain.PlansResetApplies}
	if !reflect.DeepEqual(answer.Reset, want) {
		t.Errorf("reset = %+v, want %+v", answer.Reset, want)
	}
	if answer.Session.ShedNote == "" || answer.Session.ShedNote != row.Redacted().ShedNote() {
		t.Errorf("shed note = %q, want the row's", answer.Session.ShedNote)
	}
	if answer.Bounds != (queries.PlansBounds{Bytes: executorkeep.SessionPlansMaxBytes,
		Files: executor.PlansMaxFiles}) {
		t.Errorf("bounds = %+v", answer.Bounds)
	}
}

// THE PLANS READ FENCES EVERY HARNESS-WRITTEN FIELD: a plan file's path and the
// tool of a plan call are names a model chose, and its text is its words at
// length, each declared so on the type the answer hands out, as is the answer's
// reason and the reset's author.
//
// Mutation: drop or change any of the declarations, and the case goes red.
func TestThePlansReadFencesEveryHarnessWrittenField(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		typ   reflect.Type
		field string
		kind  string
	}{
		{reflect.TypeFor[executor.PlanFile](), "Path", provenance.FieldName},
		{reflect.TypeFor[executor.PlanFile](), "Tool", provenance.FieldName},
		{reflect.TypeFor[executor.PlanFile](), "Text", provenance.FieldFence},
		{reflect.TypeFor[queries.SessionPlansAnswer](), "Why", provenance.FieldFence},
		{reflect.TypeFor[queries.PlansResetShown](), "By", provenance.FieldName},
	} {
		f, ok := c.typ.FieldByName(c.field)
		if !ok {
			t.Fatalf("%s has no field %s", c.typ, c.field)
		}
		if got := f.Tag.Get(provenance.FieldTag); got != c.kind {
			t.Errorf("%s.%s is declared %q, want %q", c.typ.Name(), c.field, got, c.kind)
		}
	}
}

// THE SESSION PLANS PANEL READS WHAT THE ANSWER SENDS. `contract/sessions.ts`
// types the plans answer; every member it declares is a key some answer sends
// (a required one on every answer) and every key sent is declared. Fixtures
// cover a files session read past its bound with a pending reset, a session
// not kept of a turn whose emails this reader may not read, and the plans of a runner keeping them in its record and of one
// keeping none, with a plan call's file. The kinds are the engine's.
//
// Mutation: rename a JSON key on either side, add one, or add a kind on one
// side only, and this names it.
func TestTheSessionPlansPanelReadsWhatTheAnswerSends(t *testing.T) {
	t.Parallel()
	store, _ := sessionObjectStore(t)
	stream := executordomain.Domain{}.Stream().Name
	big := strings.Repeat("a", executorkeep.SessionPlansMaxBytes+1)
	read := sealedSession(t, store, "ana", claudeTasks(t, big))
	read.Harness, read.ArchiveFormat = executor.ClaudeCodeName, executor.ClaudeCode{}.ArchiveFormat()
	read.PlansReset = executordomain.PlanReset{Position: statelog.Position{Stream: stream, Generation: 1, Seq: 9},
		ByKind: "person", By: "ana.diaz", At: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)}
	unkept := executordomain.Session{Handle: "ana", Turn: uuid.NewString(), Harness: executor.ClaudeCodeName,
		EndedAt: read.EndedAt, Ending: read.Ending, Emails: executorkeep.EmailWritten}
	s := sessionSources(t, &stubSessions{rows: []executordomain.Session{read, unkept}}, store)
	var answers, plans, files, resets, bounds []map[string]any
	for _, turn := range []string{read.Turn, unkept.Turn} {
		// AS WHO SITS IN THE SEAT, whose trail it is and whose agent's emails aren't.
		got, err := askHolding(t, s, "ana", "executor_session_plans", map[string]any{"turn_id": turn})
		if err != nil {
			t.Fatal(err)
		}
		answer := asMap(t, got)
		answers = append(answers, answer)
		plans = append(plans, asMap(t, answer["plans"]))
		files = append(files, rowsOf(t, plans[len(plans)-1]["files"])...)
		if reset, ok := answer["reset"].(map[string]any); ok {
			resets = append(resets, reset)
		}
		bounds = append(bounds, asMap(t, answer["bounds"]))
	}
	for _, harness := range []string{executor.KimiName, executor.OpenCodeName} {
		p, _ := executor.PlanStoreOf(harness)
		plans = append(plans, asMap(t, p))
	}
	files = append(files, asMap(t, executor.PlanFile{Tool: "TodoList", At: time.Date(2026, 11, 2, 9, 0, 0, 0,
		time.UTC), Text: `{"todos":[]}`, Bytes: 12}))
	holdShape(t, "ExecutorSessionPlansAnswer", answers, false)
	holdShape(t, "SessionPlans", plans, false)
	holdShape(t, "PlanFile", files, false)
	holdShape(t, "PlansReset", resets, false)
	holdShape(t, "PlansBounds", bounds, false)
	got, err := clientsource.Union(clientsource.Tree(t), "PlanKind")
	if err != nil {
		t.Fatalf("%v — this gate cannot run without the client's declaration", err)
	}
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(stringsOf(executor.PlanKinds))); !slices.Equal(got, want) {
		t.Errorf("the dashboard's PlanKind is %v; the engine sends %v", got, want)
	}
}
