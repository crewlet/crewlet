package executor

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// GrokRouting is every variable measured to move or sign a Grok run's requests.
var GrokRouting = routeNames(grokRouting)

// GrokArchiveFormat is the layout a Grok Build run packs its session in.
const GrokArchiveFormat = grokArchiveFormat

// grokFixture is testdata/grok/2.0.15/<name>: a real Grok Build 2.0.15 run's
// stream, record, usage.json or archive, captured against a stand-in model
// and MCP server (no real key): each record is the session's store exported
// by grok_helper.mjs, each archive packed in [grokArchiveFormat]'s layout,
// notes.* a run whose hooks answered with take tokens, subagent-* runs whose
// main agent spawned a subagent (in the foreground and the background).
func grokFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "grok", "2.0.15", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// grokNotesTake is the take the notes fixture's PostToolUse hook answered with.
const grokNotesTake = "11111111-0000-4000-8000-00000000c0a1"

// GrokConfirmsATake is Grok Build's case of the note contract's confirm path
// (TestANoteServedIsConfirmedOffItsJobsOwnRecord): the runner's main-thread
// read answers a take asked off the session's own record, its traits stating
// the receipts it settles.
//
// Mutation: drop readMainThread or the receipts trait, and nothing is held.
func GrokConfirmsATake(t *testing.T) {
	if !confirms(Grok{}) || !NewGrok().ThreadTraits().Receipts {
		t.Fatal("Grok Build confirms no take")
	}
	const session = "11111111-2222-4333-8444-00000000a003"
	box := sandbox.NewFakeSandbox("b")
	box.Put(PathsFor(box).GrokRecord()+".read", string(grokFixture(t, "notes.record.jsonl")))
	reading := NewGrok().ReadMainThread(t.Context(), box, sandbox.MainThreadAsk{Session: session,
		Takes: []sandbox.AskedTake{{Take: grokNotesTake}}})
	if len(reading.Receipts.Held) != 1 {
		t.Fatalf("receipts = %+v, want the take held", reading.Receipts)
	}
}

// GrokWakeRead is a Grok Build session handed wake by a hook of its settings,
// as the helper exports a hook's answer, read back as its transcript.
func GrokWakeRead(t *testing.T, wake string) []TranscriptEntry {
	t.Helper()
	line, err := json.Marshal(map[string]any{"hook": "PostToolUse",
		"take": claudeTakeToken("0f0e0d0c-0000-4000-8000-0000000000aa"),
		"user": map[string]any{"content": []map[string]any{{"text": map[string]string{"text": wake}}}}})
	if err != nil {
		t.Fatal(err)
	}
	record := append(append([]byte(nil), grokFixture(t, "plain.record.jsonl")...), append(line, '\n')...)
	return grokTranscriptOf(t, museArchive(t, map[string][]byte{"s.jsonl": record}))
}

// grokTranscriptOf is archive read as a Grok Build session's transcript.
func grokTranscriptOf(t *testing.T, archive []byte) []TranscriptEntry {
	t.Helper()
	got, err := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{}).decode(t.Context(), Grok{},
		bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	return got.Entries
}
