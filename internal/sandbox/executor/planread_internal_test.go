package executor

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// openArchive is an open of archive, as the object store's would be.
func openArchive(archive []byte) func(context.Context) (io.ReadCloser, error) {
	return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(archive)), nil }
}

// planSession is the session id the plan cases' archives are packed for.
const planSession = "5f0c2a8e-7d1b-4e8a-9c3d-2b6f1e0a9d47"

// A FILES SESSION'S PLANS ARE ITS PLAN MEMBERS, REDACTED: each member under the
// runner's plan paths is read, a plain file, its text through the redaction;
// the record beside them and a member that is no plain file are not; and the
// session may be reset.
//
// Mutations, each red: hand a member's text out unredacted; name every member a
// plan; read a member that is no plain file; say a files session is not resettable.
func TestAFilesSessionsPlansAreItsPlanMembersRedacted(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("c", 36)
	archive := kimiArchive(t, map[string][]byte{
		"projects/" + claudeProjectDir + "/" + planSession + ".jsonl": []byte(`{"type":"user"}` + "\n"),
		"tasks/" + planSession + "/1.json":                            []byte(`{"subject":"ship it","token":"` + secret + `"}`),
		"tasks/" + planSession + "/2.json":                            []byte(`{"subject":"then rest"}`),
	})
	plans, err := ReadPlans(t.Context(), ReadByPerson, ClaudeCodeName, claudeArchiveFormat, openArchive(archive))
	if err != nil {
		t.Fatal(err)
	}
	if plans.Kind != PlanFiles || !plans.Resettable || plans.NotResettable != "" || plans.Cut != "" {
		t.Fatalf("plans = %+v, want a whole, resettable files read", plans)
	}
	var paths []string
	for _, f := range plans.Files {
		paths = append(paths, f.Path)
		if strings.Contains(f.Text, secret) {
			t.Errorf("%s hands out the credential it holds: %q", f.Path, f.Text)
		}
	}
	want := []string{"tasks/" + planSession + "/1.json", "tasks/" + planSession + "/2.json"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
	if !strings.Contains(plans.Files[0].Text, "ship it") || plans.Files[1].Text != `{"subject":"then rest"}` {
		t.Errorf("texts = %q, %q, want each file's own", plans.Files[0].Text, plans.Files[1].Text)
	}
}

// A PLAN MEMBER IS ONLY A CLEAN LOCAL PATH: a member whose name is absolute,
// or climbs out of a directory and back in, is no plan file, though cleaned it
// would name one; a name tar wrote with a leading "./" is the file it names.
//
// Mutations, each red: read a member's name cleaned; take every name as it is.
func TestOnlyAPlanMembersCleanLocalPathIsRead(t *testing.T) {
	t.Parallel()
	archive := kimiArchive(t, map[string][]byte{
		"tasks/" + planSession + "/../../etc/x.json": []byte(`{"subject":"climbs out"}`),
		"tasks/other/../" + planSession + "/2.json":  []byte(`{"subject":"climbs back in"}`),
		"/tasks/" + planSession + "/3.json":          []byte(`{"subject":"absolute"}`),
		"tasks/" + planSession + "//4.json":          []byte(`{"subject":"an empty segment"}`),
		"./tasks/" + planSession + "/1.json":         []byte(`{"subject":"ship it"}`),
	})
	plans, err := ReadPlans(t.Context(), ReadByPerson, ClaudeCodeName, claudeArchiveFormat, openArchive(archive))
	if err != nil {
		t.Fatal(err)
	}
	if len(plans.Files) != 1 || plans.Files[0].Path != "tasks/"+planSession+"/1.json" ||
		plans.Files[0].Text != `{"subject":"ship it"}` {
		t.Fatalf("files = %+v, want the one member whose name is a clean local path", plans.Files)
	}
}

// A READ PAST ITS TEXT BOUND CUTS AND SAYS SO: a person's read hands out at most
// executorkeep.SessionPlansMaxBytes of plan text, a seat's SeatTranscriptMaxBytes;
// the file it reaches the bound in is cut and marked with its whole size, a file
// past it is named with no text, and the read says it was cut by its bytes.
//
// Mutations, each red: never cut a file; cut without saying so on the read;
// hold a seat's read to a person's bound.
func TestAPlansReadPastItsBoundCutsAndSaysSo(t *testing.T) {
	t.Parallel()
	for _, by := range Readers {
		bound := by.plansBytes()
		archive := kimiArchive(t, map[string][]byte{
			"tasks/" + planSession + "/1.json": bytes.Repeat([]byte("a"), bound-10),
			"tasks/" + planSession + "/2.json": bytes.Repeat([]byte("b"), 100),
			"tasks/" + planSession + "/3.json": []byte("c"),
		})
		plans, err := ReadPlans(t.Context(), by, ClaudeCodeName, claudeArchiveFormat, openArchive(archive))
		if err != nil {
			t.Fatal(err)
		}
		if plans.Cut != CutBytes || len(plans.Files) != 3 {
			t.Fatalf("%s: cut %q with %d files, want %q with 3", by, plans.Cut, len(plans.Files), CutBytes)
		}
		first, second, third := plans.Files[0], plans.Files[1], plans.Files[2]
		if first.Cut || len(first.Text) != bound-10 {
			t.Errorf("%s: the first file is cut %v at %d bytes, want whole", by, first.Cut, len(first.Text))
		}
		if !second.Cut || second.Bytes != 100 || len(second.Text) > 10 {
			t.Errorf("%s: the second file = cut %v, %d of %d bytes, want cut to what was left of the "+
				"bound, its whole size said", by, second.Cut, len(second.Text), second.Bytes)
		}
		if !third.Cut || third.Text != "" || third.Bytes != 1 {
			t.Errorf("%s: the file past the bound = %+v, want named, cut, with no text", by, third)
		}
	}
	if ReadBySeat.plansBytes() != SeatTranscriptMaxBytes ||
		ReadByPerson.plansBytes() != executorkeep.SessionPlansMaxBytes {
		t.Errorf("bounds = seat %d, person %d", ReadBySeat.plansBytes(), ReadByPerson.plansBytes())
	}
}

// AN IN-RECORD SESSION'S PLAN IS ITS NEWEST PLAN CALL, READ-ONLY: the record is
// walked whole and the newest call of a tool its runner's row names is the plan,
// whatever came after it; the read says why it is no file, and offers no reset.
//
// Mutations, each red: keep the first plan call rather than the newest; keep
// the newest call of any tool; offer a reset of a PlanInRecord session.
func TestAnInRecordSessionsPlanIsItsNewestPlanCallReadOnly(t *testing.T) {
	t.Parallel()
	call := func(id, tool, args string) string {
		return `{"type":"context.append_loop_event","agentId":"main","event":{"type":"tool.call",` +
			`"turnId":"1","step":1,"toolCallId":"` + id + `","name":"` + tool + `","args":` + args +
			`},"time":1795332378694}` + "\n"
	}
	wire := string(kimiFixture(t, "2.7.2", "carried.wire.jsonl")) +
		call("p1", "TodoList", `{"todos":[{"title":"OLDER-PLAN"}]}`) +
		call("p2", "TodoList", `{"todos":[{"title":"NEWER-PLAN"}]}`) +
		call("b1", "Bash", `{"command":"ls"}`)
	archive := kimiArchive(t, map[string][]byte{kimiMainMember: []byte(wire)})
	plans, err := ReadPlans(t.Context(), ReadByPerson, KimiName, kimiArchiveFormat, openArchive(archive))
	if err != nil {
		t.Fatal(err)
	}
	if plans.Kind != PlanInRecord || plans.Why != PlanInRecordWhy {
		t.Fatalf("plans = %+v, want an in_record read saying why", plans)
	}
	if plans.Resettable || plans.NotResettable == "" {
		t.Errorf("an in_record session offers a reset (%v, %q)", plans.Resettable, plans.NotResettable)
	}
	if len(plans.Files) != 1 || plans.Files[0].Tool != "TodoList" ||
		!strings.Contains(plans.Files[0].Text, "NEWER-PLAN") {
		t.Fatalf("files = %+v, want the newest TodoList call alone", plans.Files)
	}
}

// A SESSION WHOSE HARNESS KEEPS NO PLANS IS ANSWERED WITHOUT ITS ARCHIVE: the
// read says why it holds none, offers no reset, and opens nothing.
//
// Mutation: read the archive of a PlanNone runner, and the case goes red.
func TestANoPlansSessionIsAnsweredWithoutItsArchive(t *testing.T) {
	t.Parallel()
	open := func(context.Context) (io.ReadCloser, error) {
		t.Error("a PlanNone session's archive was opened")
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	plans, err := ReadPlans(t.Context(), ReadByPerson, OpenCodeName, openCodeArchiveFormat, open)
	if err != nil {
		t.Fatal(err)
	}
	if plans.Kind != PlanNone || plans.Why == "" || plans.Resettable || plans.Files == nil ||
		len(plans.Files) != 0 {
		t.Fatalf("plans = %+v, want none, said why, no reset, an empty list", plans)
	}
}
