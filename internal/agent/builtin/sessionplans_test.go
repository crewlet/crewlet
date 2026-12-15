package builtin_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// keptTasks seals a Claude Code session holding one task file of text as seat's
// newest session of a new turn, and returns its turn.
func (k *keptSessions) keptTasks(t *testing.T, seat, text string) string {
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
	row := k.keep(t, seat, "chat:plans", "placeholder")
	put, err := k.store.Put(t.Context(), seat, row.Turn, io.NopCloser(bytes.NewReader(out.Bytes())))
	if err != nil {
		t.Fatal(err)
	}
	row.Object, row.ContentKey = put.Object, put.ContentKey
	row.Harness, row.ArchiveFormat = executor.ClaudeCodeName, executor.ClaudeCode{}.ArchiveFormat()
	k.replace(seat, row.Turn, &row)
	return row.Turn
}

// A SEAT READS ITS SESSION'S PLANS FENCED AS ITS SESSION'S WORDS: `plans` reads
// the session's task files in place of its transcript, each text redacted and
// fenced, beside the row and what the harness keeps them as; and a `plans`
// read asking for a page of the transcript too is refused.
//
// Mutations, each red: leave a plan's text unfenced; read the transcript in
// place of the plans; accept `plans` with a cursor.
func TestASeatReadsItsSessionsPlansFencedAsItsSessionsWords(t *testing.T) {
	t.Parallel()
	k := newKeptSessions(t)
	secret := "ghp_" + strings.Repeat("Qx7Rb2", 6)
	turnID := k.keptTasks(t, "agent-cto", `{"subject":"ship the cache fix","key":"`+secret+`"}`)
	turn, _ := readerTurn(t)
	read := registered(t, builtin.Deps{Sessions: k.deps()}, builtin.ReadSessionTool)
	answer := sessionAnswer(t, callFor(t, read, turn, map[string]any{"turn_id": turnID, "plans": true}))
	plans, _ := answer["plans"].(map[string]any)
	files, _ := plans["files"].([]any)
	if answer["state"] != "read" || plans["kind"] != "files" || len(files) != 1 || answer["session"] == nil {
		t.Fatalf("answered %v, want the session's one task file beside its row", answer)
	}
	file, _ := files[0].(map[string]any)
	text, _ := file["text"].(string)
	if file["path"] != "tasks/s/1.json" || !strings.Contains(text, "ship the cache fix") ||
		!strings.Contains(text, "[untrusted:") || strings.Contains(text, secret) {
		t.Errorf("the task file is %v, want its text redacted and fenced as the session's words", file)
	}
	if _, entries := answer["entries"]; entries {
		t.Errorf("a plans read handed out transcript entries: %v", answer["entries"])
	}
	refused := callFor(t, read, turn, map[string]any{"turn_id": turnID, "plans": true, "cursor": "c"})
	if !refused.Failed || !strings.Contains(refused.Output, "`plans`") {
		t.Errorf("a plans read with a cursor answered %q, want it refused naming `plans`", refused.Output)
	}
}
