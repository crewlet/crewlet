package executorread_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/executorread"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// claudeArchive is a Claude Code session's archive holding members.
func claudeArchive(t *testing.T, members map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for _, name := range []string{"projects/crewlet/s.jsonl", "tasks/s/1.json"} {
		body, ok := members[name]
		if !ok {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)),
			Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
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

// readPlans reads turn's plans through rows and objects, at a person's level.
func readPlans(t *testing.T, rows executorread.Rows, objects executorread.Objects,
	turn string) (executorread.Page, error) {
	t.Helper()
	return executorread.Read(t.Context(),
		executorread.Ask{Handle: "ana", Turn: turn, Fresh: statelog.Freshness{Level: statelog.ReadStale},
			By: executor.ReadByPerson, Plans: true},
		executorread.Source{Rows: rows, Objects: objects})
}

// A READ OF A SESSION'S PLANS SAYS WHAT ITS HARNESS KEEPS BEFORE IT OPENS
// ANYTHING: a session whose harness keeps none is answered with why, its object
// never opened, so a store not answering does not fail it, and so is one of
// that harness whose object is not kept, which holds no plans either way; a
// files session whose object is not kept says why beside the kind it would
// show; a kept one reads its plan files; and a plans read takes no cursor.
//
// Mutations, each red: decide the kind only after the object (the reader's
// none case gone); drop the kind from a page whose object is not kept; read
// the transcript in place of the plans.
func TestAPlansReadSaysWhatItsHarnessKeepsBeforeOpeningAnything(t *testing.T) {
	t.Parallel()
	store, _ := sessionStore(t)
	when := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	none := sealedSession(t, store, "ana", gzipText(t, openCodeExport("fix the flake")))
	kept := sealedSession(t, store, "ana", claudeArchive(t, map[string]string{
		"projects/crewlet/s.jsonl": `{"type":"user"}` + "\n", "tasks/s/1.json": `{"subject":"ship it"}`}))
	kept.Harness, kept.ArchiveFormat = executor.ClaudeCodeName, executor.ClaudeCode{}.ArchiveFormat()
	unkept := executordomain.Session{Handle: "ana", Turn: uuid.NewString(), Harness: executor.ClaudeCodeName,
		EndedAt: when, Ending: &executorkeep.Ending{Outcome: executorkeep.OutcomeFailed}}
	noneUnkept := unkept
	noneUnkept.Turn, noneUnkept.Harness = uuid.NewString(), executor.OpenCodeName
	rows := &stubRows{rows: []executordomain.Session{none, kept, unkept, noneUnkept}}

	page, err := readPlans(t, rows, silentObjects{}, none.Turn)
	if err != nil {
		t.Fatalf("a harness keeping no plans, its store silent, answered %v", err)
	}
	if page.State != executorread.TranscriptRead || page.Plans.Kind != executor.PlanNone ||
		page.Plans.Why == "" {
		t.Errorf("a harness keeping no plans = %s %+v, want read, none, said why", page.State, page.Plans)
	}
	page, err = readPlans(t, rows, store, noneUnkept.Turn)
	if err != nil {
		t.Fatal(err)
	}
	if page.State != executorread.TranscriptRead || page.Plans.Kind != executor.PlanNone || page.Why != "" {
		t.Errorf("a harness keeping no plans, its session not kept = %s %q %+v, want read and none, "+
			"not why it was not kept", page.State, page.Why, page.Plans)
	}

	page, err = readPlans(t, rows, store, unkept.Turn)
	if err != nil {
		t.Fatal(err)
	}
	if page.State != executorread.TranscriptNone || page.Why != unkept.NotKept() ||
		page.Plans.Kind != executor.PlanFiles || len(page.Plans.Files) != 0 {
		t.Errorf("a session not kept = %s %q %+v, want none, why, the files kind and no file", page.State,
			page.Why, page.Plans)
	}

	page, err = readPlans(t, rows, store, kept.Turn)
	if err != nil {
		t.Fatal(err)
	}
	if page.State != executorread.TranscriptRead || len(page.Plans.Files) != 1 ||
		page.Plans.Files[0].Path != "tasks/s/1.json" || !strings.Contains(page.Plans.Files[0].Text, "ship it") ||
		len(page.Transcript.Entries) != 0 {
		t.Errorf("a kept session's plans = %s %+v, %d entries, want its one task file and no entry",
			page.State, page.Plans, len(page.Transcript.Entries))
	}

	if _, err := executorread.Read(t.Context(), executorread.Ask{Handle: "ana", Turn: kept.Turn,
		Cursor: "c", By: executor.ReadByPerson, Plans: true},
		executorread.Source{Rows: rows, Objects: store}); err == nil {
		t.Error("a plans read with a cursor was answered")
	}
}
