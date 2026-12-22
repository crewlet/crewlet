package executor

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/shellword"
)

// codexShellsFixture is a Codex 0.171.0 rollout measured with a shell left in
// the background (testdata/codex/0.171.0/subagent), its lines.
func codexShellsFixture(t *testing.T, name string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.171.0", "subagent", name))
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	whole, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(whole, []byte("\n"))
	return lines[:len(lines)-1] // the empty piece after the last line break
}

// codexShellsAdded is what a Codex run's script adds to its stream for its
// shells ([codexShells]), its session sid's rollout main and its sub-agents'
// rollouts children in its home, the script's awk being awk.
func codexShellsAdded(t *testing.T, awk boxAwk, sid string, main [][]byte, children ...[][]byte) []byte {
	t.Helper()
	dir := "/.codex/sessions/2026/12/16/"
	files := map[string]string{dir + "rollout-2026-12-16T22-19-32-" + sid + ".jsonl": string(bytes.Join(main, nil))}
	for i, child := range children {
		files[dir+"rollout-2026-12-16T22-19-33-child"+string(rune('a'+i))+".jsonl"] = string(bytes.Join(child, nil))
	}
	p := museScriptHome(t, files)
	// THE RUN'S RECORD, written before any sub-agent's rollout.
	if err := os.WriteFile(p.SessionRecord(), []byte(sid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Unix(1, 0)
	if err := os.Chtimes(p.SessionRecord(), past, past); err != nil {
		t.Fatal(err)
	}
	r := p.Home + dir + "rollout-2026-12-16T22-19-32-" + sid + ".jsonl"
	return runSh(t, awk.with(unreadRecordShell+codexNamed+"sid="+sid+"\nbefore=0\nr="+r+"\n"+codexShells(p)))
}

// codexShellFinished is rollout with its shell's end (exit -1, after the last
// task_complete) moved before that task_complete: a shell that finished while
// the thread worked.
func codexShellFinished(t *testing.T, rollout [][]byte) [][]byte {
	t.Helper()
	ended, complete := -1, -1
	for i, l := range rollout {
		switch {
		case bytes.Contains(l, []byte(`"exit_code":-1`)):
			ended = i
		case bytes.Contains(l, []byte(`"type":"task_complete"`)):
			complete = i
		}
	}
	if ended <= complete || complete < 0 {
		t.Fatalf("the rollout's shell ends at line %d, not after its last task_complete at %d", ended, complete)
	}
	moved := slices.Delete(slices.Clone(rollout), ended, ended+1)
	return slices.Insert(moved, complete, rollout[ended])
}

// A CODEX RUN NAMES THE SHELLS THAT ENDED WITH IT, AND MARKS NOTHING FOR THEM:
// an exec_command left in the background, still working at its thread's last
// task_complete, ended with the run, whether Codex's end recorded it (exit -1
// after that) or a kill nothing, a sub-agent's as the run's own, and is named
// by its call's cmd; one that finished before then, `echo m`, foreground
// shells and one polled to its exit (write_stdin's output says "Process
// running" of its session too) never are (measured on 0.171.0, under every
// awk a box may carry), and the run's marks are as they were without them.
//
// Mutation: name a finished shell, miss an unfinished one (its output saying
// an exit), name it by its call's id, count a poll as a shell or miss the exit
// it saw, or leave a rollout out, and a case goes red.
func TestACodexRunNamesTheShellsThatEndedWithItUnmarked(t *testing.T) {
	t.Parallel()
	const sid, aloneSid = "01a280f0-75bc-7861-923f-507045b15e9e", "01a280f0-6660-7a52-a95a-ee551a624445"
	const pollSid, phraseSid = "01a28153-4f24-7b10-a8b3-699e1a2c06e6", "01a281b8-1da5-7451-a253-2672604bf53c"
	alone := codexShellsFixture(t, "shalone.rollout.jsonl.gz")
	main := codexShellsFixture(t, "shchild.rollout.jsonl.gz")
	child := codexShellsFixture(t, "shchild.child1.rollout.jsonl.gz")
	killed := slices.DeleteFunc(slices.Clone(alone), func(l []byte) bool { return bytes.Contains(l, []byte(`"exit_code":-1`)) })
	// A SUB-AGENT'S SHELL LEFT IN THE BACKGROUND: the lone run's rollout as a
	// sub-agent's of sid's, the run's own shell finished.
	// POLLED TO ITS EXIT: `sleep 12; echo built` yielded at 1 s, then write_stdin
	// polls, each saying "Process running" of its session, the last its exit.
	polled := codexShellsFixture(t, "poll.rollout.jsonl.gz")
	// A COMMAND THAT PRINTS "Process exited with code 1", polled, still works.
	phrase := codexShellsFixture(t, "pollphrase.rollout.jsonl.gz")
	const phraseCmd = "echo 'Process exited with code 1'; sleep 2; echo 'Process exited with code 1'; sleep 900"
	exitedByPoll := slices.DeleteFunc(slices.Clone(polled), func(l []byte) bool {
		return bytes.Contains(l, []byte(`"CommandExecution","id":"call_b394ade5e0b6"`))
	})
	background := slices.Clone(alone)
	for i, l := range background {
		background[i] = bytes.ReplaceAll(l, []byte(aloneSid), []byte(sid))
	}
	// THE RUN'S FINISH ADDS THEM, on its own end and a teardown's alike.
	if p := (Paths{Home: "/home/user"}); !strings.Contains(codexFinish(p), codexShells(p)) {
		t.Error("a Codex run's finish adds no shells to its stream")
	}
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for _, tc := range []struct {
			name     string
			sid      string
			main     [][]byte
			children [][][]byte
			want     []string
		}{
			{"ended by codex", aloneSid, alone, nil, []string{"sleep 100000"}},
			{"polled to its exit", pollSid, polled, nil, nil},
			{"its exit seen by a poll alone", pollSid, exitedByPoll, nil, nil},
			{"its output saying an exit", phraseSid, phrase, nil, []string{phraseCmd}},
			{"killed", aloneSid, killed, nil, []string{"sleep 100000"}},
			{"finished before the last task_complete", aloneSid, codexShellFinished(t, alone), nil, nil},
			{"beside a sub-agent", sid, main, [][][]byte{child}, []string{"sleep 100000"}},
			{"a sub-agent's", sid, codexShellFinished(t, main), [][][]byte{child, background}, []string{"sleep 100000"}},
		} {
			added := codexShellsAdded(t, awk, tc.sid, tc.main, tc.children...)
			stream := codexStream(t, "stream-mcp.jsonl")
			with := decodeAll(&codexEvents{}, slices.Concat(stream, added))
			without := decodeAll(&codexEvents{}, stream)
			if !slices.Equal(with.ShellsStopped, tc.want) || with.ShellsStoppedMore != 0 {
				t.Errorf("%s: the run names shells %q (and %d more) off %q; want %q", tc.name, with.ShellsStopped,
					with.ShellsStoppedMore, added, tc.want)
			}
			if with.SubagentGap != without.SubagentGap || with.SpendGap != without.SpendGap {
				t.Errorf("%s: its shells mark it %q, spend %q; without them %q, %q", tc.name, with.SubagentGap,
					with.SpendGap, without.SubagentGap, without.SpendGap)
			}
		}
	})
}

// A CODEX SHELL'S NAME IS ITS CALL'S CMD, ESCAPES UNDONE ONCE: the call's
// arguments are JSON inside the rollout's JSON, so a cmd holding quotes and a
// heredoc is named by its first line, its quotes whole.
//
// A cmd past 800 bytes loses the word the cut falls in, so a token's head
// never reaches the redactor half.
//
// Mutation: undo no escape, keep the heredoc's later lines, or read the cmd
// only to 800 bytes (the cut then unseen), and it reads so.
func TestACodexShellIsNamedByItsCallsCmd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ cmd, want string }{
		{"cat > \"a b.md\" <<'EOF'\nline \\ one\nEOF", `cat > "a b.md" <<'EOF'`},
		{strings.Repeat("x", 790) + " ghp_" + strings.Repeat("Zz9", 12), strings.Repeat("x", 790) + "…"},
	} {
		codexShellNamed(t, tc.cmd, tc.want)
	}
}

// codexShellNamed holds the judge to naming a background shell whose call's
// cmd is cmd as want, under every awk a box may carry.
func codexShellNamed(t *testing.T, cmd, want string) {
	t.Helper()
	args, err := json.Marshal(map[string]any{"cmd": cmd, "yield_time_ms": 250})
	if err != nil {
		t.Fatal(err)
	}
	call, err := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call",
		"name": "exec_command", "arguments": string(args), "call_id": "call_1"}})
	if err != nil {
		t.Fatal(err)
	}
	output := `{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_1",` +
		`"output":"Chunk ID: 1\nProcess running with session ID 7\n"}}`
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		out := runSh(t, awk.with("printf '%s\\n%s\\n' "+shellword.Quote(string(call))+" "+shellword.Quote(output)+
			" | awk -v max=5 -v event=x "+shellword.Quote(codexShellsJudge)))
		var line struct {
			Names []string `json:"names"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(out), &line); err != nil || !slices.Equal(line.Names, []string{want}) {
			t.Errorf("the judge printed %q (%v); want it named %q", out, err, want)
		}
	})
}
