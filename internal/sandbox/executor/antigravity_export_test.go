package executor

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// AgyArchiveFormat is the layout an Antigravity CLI run packs its
// conversation in.
const AgyArchiveFormat = agyArchiveFormat

// agyNotesTake is the take the notes record's first system message answers
// with, once [agyNotesRecord] adds its token.
const agyNotesTake = "11111111-0000-4000-8000-00000000a6a1"

// AgyTake is [agyNotesTake], and AgyTakeToken the token a note of it ends with.
const (
	AgyTake      = agyNotesTake
	AgyTakeToken = claudeTakePrefix + agyNotesTake + "]"
)

// agyNotesRecord is the notes fixture's record (a run whose PreInvocation
// hook injected MARK-NOTE-ONE, measured on 1.5.30), its message ending with
// the token of take, as the run's hook answers end with one.
func agyNotesRecord(t *testing.T, take string) []byte {
	t.Helper()
	record := agyFixture(t, "notes.transcript.jsonl")
	marked := bytes.Replace(record, []byte(`MARK-NOTE-ONE\n</SYSTEM_MESSAGE>`),
		[]byte(`MARK-NOTE-ONE\n\n`+claudeTakeToken(take)+`\n</SYSTEM_MESSAGE>`), 1)
	if bytes.Equal(marked, record) {
		t.Fatal("the notes record holds no injected message to mark")
	}
	return marked
}

// agyRecordLine is a SYSTEM_MESSAGE row as 1.5.30 records a PreInvocation
// hook's message, text inside its frame.
func agyRecordLine(t *testing.T, at int, text string) []byte {
	t.Helper()
	line, err := json.Marshal(map[string]any{"step_index": at, "source": "SYSTEM_SDK", "type": agyStepSystem,
		"status": "DONE", "content": "The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is " +
			"provided by the system as important information to pay attention to.\n\n" + agyHookFrame + agyInjectHead +
			text + "\n</SYSTEM_MESSAGE>"})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

// agyTranscriptOf is record, a conversation's record, packed as a run packs
// it and read as its transcript.
func agyTranscriptOf(t *testing.T, record []byte) []TranscriptEntry {
	t.Helper()
	archive := agyArchive(t, record)
	got, err := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{}).decode(t.Context(),
		AntigravityCLI{}, bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	return got.Entries
}

// agyArchive is an archive in [agyArchiveFormat]'s layout holding record as
// a conversation's record, beside a store the reader passes unread.
func agyArchive(t *testing.T, record []byte) []byte {
	t.Helper()
	const id = "9e00acde-c8fc-4c63-80bf-c0047322a82d"
	return museArchive(t, map[string][]byte{"conversations/" + id + ".db": []byte("SQLite format 3\x00"),
		"brain/" + id + "/.system_generated/logs/transcript.jsonl": record})
}

// AgyWakeRead is an Antigravity CLI conversation handed wake by its
// PreInvocation hook, read back as its transcript.
func AgyWakeRead(t *testing.T, wake string) []TranscriptEntry {
	t.Helper()
	record := agyFixture(t, "plain.transcript.jsonl")
	lines := bytes.SplitAfter(record, []byte("\n"))
	marked := append(append([]byte(nil), bytes.Join(lines[:2], nil)...),
		agyRecordLine(t, 2, wake+"\n\n"+claudeTakeToken("0f0e0d0c-0000-4000-8000-0000000000aa"))...)
	return agyTranscriptOf(t, append(marked, bytes.Join(lines[2:], nil)...))
}

// AgyConfirmsATake is Antigravity CLI's case of the note contract's confirm
// path (TestANoteServedIsConfirmedOffItsJobsOwnRecord): the runner's
// main-thread read answers a take asked off the conversation's own record,
// its traits stating the receipts it settles.
//
// Mutation: drop readMainThread or the receipts trait, and nothing is held.
func AgyConfirmsATake(t *testing.T) {
	if !confirms(AntigravityCLI{}) || !(AntigravityCLI{}).threadTraits().Receipts {
		t.Fatal("Antigravity CLI confirms no take")
	}
	const session = "9e00acde-c8fc-4c63-80bf-c0047322a82d"
	box := sandbox.NewFakeSandbox("b")
	box.Put(PathsFor(box).AgyBrain()+"/"+session+"/.system_generated/logs/transcript.jsonl",
		string(agyNotesRecord(t, agyNotesTake)))
	reading := (AntigravityCLI{}).readMainThread(t.Context(), box, PathsFor(box), sandbox.MainThreadAsk{
		Session: session, Takes: []sandbox.AskedTake{{Take: agyNotesTake}}})
	if len(reading.Receipts.Held) != 1 {
		t.Fatalf("receipts = %+v, want the take held", reading.Receipts)
	}
}

// AgyTrailingNoteHeld is whether a note 1.5.30's record holds last, no
// response after it, is held.
func AgyTrailingNoteHeld(t *testing.T) bool {
	record := agyNotesRecord(t, agyNotesTake)
	lines := bytes.SplitAfter(record, []byte("\n"))
	at := -1
	for i, l := range lines {
		if strings.Contains(string(l), claudeTakeToken(agyNotesTake)) {
			at = i
		}
	}
	if at < 0 {
		t.Fatal("the notes record holds no marked message to cut after")
	}
	held, err := agyHeld(t.Context(), bytes.NewReader(bytes.Join(lines[:at+1], nil)))
	if err != nil {
		t.Fatal(err)
	}
	return held[claudeTakeToken(agyNotesTake)]
}
