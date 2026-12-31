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
	return codexPackedRollout(t, filepath.Join("0.171.0", "subagent", name))
}

// codexPackedRollout is the lines of the packed rollout at name, under
// testdata/codex.
func codexPackedRollout(t *testing.T, name string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "codex", name))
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
// shells ([codexShells]), over the rollouts of [codexAdded].
func codexShellsAdded(t *testing.T, awk boxAwk, sid string, main [][]byte, children ...[][]byte) []byte {
	t.Helper()
	return codexAdded(t, awk, codexShells, sid, main, children...)
}

// codexAdded is what part of a Codex run's script adds to its stream, its
// session sid's rollout main and its sub-agents' rollouts children in its
// home, the script's awk being awk.
func codexAdded(t *testing.T, awk boxAwk, part func(Paths) string, sid string, main [][]byte, children ...[][]byte) []byte {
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
	return runSh(t, awk.with(unreadRecordShell+codexNamed+codexOwn+"sid="+sid+"\nbefore=0\nr="+r+"\n"+part(p)))
}

// codexShellFinished is rollout with its shell's end (exit -1, after the last
// turn's) moved before that turn's: a shell that ended while the thread worked.
func codexShellFinished(t *testing.T, rollout [][]byte) [][]byte {
	t.Helper()
	ended, complete := -1, -1
	for i, l := range rollout {
		switch {
		case bytes.Contains(l, []byte(`"exit_code":-1`)):
			ended = i
		case bytes.Contains(l, []byte(`"type":"task_complete"`)), bytes.Contains(l, []byte(`"type":"turn_aborted"`)):
			complete = i
		}
	}
	if ended <= complete || complete < 0 {
		t.Fatalf("the rollout's shell ends at line %d, not after its last turn's end at %d", ended, complete)
	}
	moved := slices.Delete(slices.Clone(rollout), ended, ended+1)
	return slices.Insert(moved, complete, rollout[ended])
}

// codexWithout is rollout without its lines that hold said.
func codexWithout(rollout [][]byte, said string) [][]byte {
	return slices.DeleteFunc(slices.Clone(rollout), func(l []byte) bool { return bytes.Contains(l, []byte(said)) })
}

// codexSaying is rollout with each old in its lines replaced by said.
func codexSaying(rollout [][]byte, old, said string) [][]byte {
	changed := slices.Clone(rollout)
	for i, l := range changed {
		changed[i] = bytes.ReplaceAll(l, []byte(old), []byte(said))
	}
	return changed
}

// A CODEX RUN NAMES THE SHELLS THAT ENDED WITH IT, AND MARKS NOTHING FOR THEM:
// an exec_command left in the background, still working as its thread's last
// turn ended, ended with the run, whether Codex's end recorded it (exit -1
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
	killed := codexWithout(alone, `"exit_code":-1`)
	// A SUB-AGENT'S SHELL LEFT IN THE BACKGROUND: the lone run's rollout as a
	// sub-agent's of sid's, the run's own shell finished.
	// POLLED TO ITS EXIT: `sleep 12; echo built` yielded at 1 s, then write_stdin
	// polls, each saying "Process running" of its session, the last its exit.
	polled := codexShellsFixture(t, "poll.rollout.jsonl.gz")
	// A COMMAND THAT PRINTS "Process exited with code 1", polled, still works.
	phrase := codexShellsFixture(t, "pollphrase.rollout.jsonl.gz")
	const phraseCmd = "echo 'Process exited with code 1'; sleep 2; echo 'Process exited with code 1'; sleep 900"
	exitedByPoll := codexWithout(polled, `"CommandExecution","id":"call_b394ade5e0b6"`)
	background := codexSaying(alone, aloneSid, sid)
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
			{"finished once the last turn was over", aloneSid, codexSaying(alone, `"exit_code":-1`, `"exit_code":0`), nil, nil},
			{"ended before its turn was stopped", aloneSid, codexSaying(codexShellFinished(t, alone),
				`"type":"task_complete"`, `"type":"turn_aborted"`), nil, nil},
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

// A SHELL A PROGRAM LEFT RUNNING IS NAMED AS A CALL'S IS. Most of Codex's models
// run their commands from inside programs (its code mode), so the rollout holds
// no exec_command of theirs. One still working as its thread's last turn ended,
// or was stopped at the run's turn cap, is named by its command: off Codex's
// record of its end, whatever its program printed, or, where a kill left none,
// off its result as the program printed it. One that ended while the thread
// worked never is (measured on 0.171.0 and 0.180.0, under every awk a box may
// carry).
//
// Mutation: read the model's own calls alone, name one that ended before, take
// a shell or its flag for its command, miss a printed session, or name one by
// another command of its program's, and a case goes red.
func TestACodexRunNamesTheShellsItsProgramsLeftRunning(t *testing.T) {
	t.Parallel()
	const cmd = `sleep 100000; echo "never \\ here"`
	for release, call := range map[string]string{"0.171.0": "call_000036", "0.180.0": "call_000034"} {
		rollout := func(name string) [][]byte {
			return codexPackedRollout(t, filepath.Join(release, "codemode", name+".rollout.jsonl.gz"))
		}
		left, finished, capped := rollout("left"), rollout("finished"), rollout("capped")
		killed := codexWithout(left, `"exit_code":-1`)
		overLines := codexSaying(codexSaying(killed, `seconds\":`, `seconds\": `), `,\"session_id\":`, `,\n  \"session_id\": `)
		ranTwo := codexSaying(killed, `text(await`, `await tools.exec_command({\"cmd\":\"true\"}); text(await`)
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
				for _, tc := range []struct {
					name    string
					rollout [][]byte
					want    []string
				}{
					{"ended by codex", left, []string{cmd}},
					{"ended by codex, its result unprinted", codexWithout(left, `\"session_id\":`), []string{cmd}},
					{"killed", killed, []string{cmd}},
					{"killed, its result printed over lines", overLines, []string{cmd}},
					{"killed, its program running two", ranTwo, []string{call}},
					{"finished while the thread worked", finished, nil},
					{"ended while the thread worked", codexShellFinished(t, left), nil},
					{"finished once the last turn was over", codexSaying(left, `"exit_code":-1`, `"exit_code":0`), nil},
					{"stopped at its turn cap", capped, []string{"sleep 100000; echo capped"}},
					{"ended before its turn was stopped", codexShellFinished(t, capped), nil},
				} {
					added := codexShellsAdded(t, awk, "01a2a18b-6010-72a0-9c79-6518bee8f070", tc.rollout)
					got := decodeAll(&codexEvents{}, added)
					if !slices.Equal(got.ShellsStopped, tc.want) || got.ShellsStoppedMore != 0 {
						t.Errorf("%s: the run names shells %q (and %d more) off %q; want %q", tc.name, got.ShellsStopped,
							got.ShellsStoppedMore, added, tc.want)
					}
				}
			})
		})
	}
}

// A COMMAND THE MAIN AGENT STARTED IS NONE OF ITS SUB-AGENT'S, whose rollout opens with a
// copy of the call and of its result, never of its end (v2, 0.180.0's own models): one that
// ended by itself is not named for the copy, and the one the sub-agent left is.
//
// Mutation: read the sub-agent's rollout whole, and the main agent's is named.
func TestACodexRunNamesNoShellForASubAgentsCopyOfItsCall(t *testing.T) {
	t.Parallel()
	read := func(kind string) [][]byte {
		raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.180.0", "copied", "left."+kind+".rollout.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		return bytes.SplitAfter(raw, []byte("\n"))
	}
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		added := codexShellsAdded(t, awk, "0b5e0000-0000-4000-8000-000000000001", read("main"), read("subagent"))
		if got := decodeAll(&codexEvents{}, added); !slices.Equal(got.ShellsStopped, []string{"sleep 1000"}) || got.ShellsStoppedMore != 0 {
			t.Errorf("the run names shells %q (and %d more) off %q; want the one its sub-agent left", got.ShellsStopped,
				got.ShellsStoppedMore, added)
		}
	})
}

// A SUB-AGENT'S OWN LINES ARE THOSE FROM THE ORDINAL ITS FIRST ONE STATES: what comes before
// is its caller's, copied. A rollout that states none, a v1 one's or the run's, is its own.
//
// Mutations, each red: keep its caller's; drop the first of its own; compare the ordinals as
// words; read one off a line's text.
func TestTheLinesOfASubAgentsRolloutAreItsOwn(t *testing.T) {
	t.Parallel()
	line := func(ordinal, rest string) string {
		return `{"timestamp":"2026-12-29T12:37:52.610Z","ordinal":` + ordinal + `,"type":` + rest + "}\n"
	}
	meta := func(rest string) string { return line("0", `"session_meta","payload":{"id":"kid"`+rest+`}`) }
	quoted := line("9", `"response_item","payload":{"text":"{\"timestamp\":\"t\",\"ordinal\":12,\"subagent_history_start_ordinal\":1"}`)
	for name, c := range map[string]struct{ first, copied, own string }{
		"a copy":     {meta(`,"subagent_history_start_ordinal":10`), line("2", `"a"`) + quoted, line("10", `"b"`) + line("100", `"c"`)},
		"no copy":    {meta(""), "", line("2", `"a"`) + quoted},
		"unnumbered": {meta(`,"subagent_history_start_ordinal":10`), "", "{\"torn\":1}\n" + line("11", `"b"`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(rollout, []byte(c.first+c.copied+c.own), 0o600); err != nil {
				t.Fatal(err)
			}
			forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
				if got := string(runSh(t, awk.with(codexOwn+"codexown "+shellword.Quote(rollout)))); got != c.first+c.own {
					t.Errorf("its own lines read as\n%s\nwant\n%s", got, c.first+c.own)
				}
			})
		})
	}
}

// A CODEX SHELL'S NAME IS ITS COMMAND, ESCAPES UNDONE ONCE: a call's arguments,
// and a program, are JSON inside the rollout's JSON, a shell's end its command
// alone, so one holding quotes and a heredoc is named by its first line, its
// quotes whole, wherever it is read.
//
// A cmd past 800 bytes loses the word the cut falls in, so a token's head
// never reaches the redactor half.
//
// Mutation: undo no escape, keep the heredoc's later lines, or read the cmd
// only to 800 bytes (the cut then unseen), and it reads so.
func TestACodexShellIsNamedByItsCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ cmd, want string }{
		{"cat > \"a b.md\" <<'EOF'\nline \\ one\nEOF", `cat > "a b.md" <<'EOF'`},
		{strings.Repeat("x", 790) + " ghp_" + strings.Repeat("Zz9", 12), strings.Repeat("x", 790) + "…"},
	} {
		codexShellNamed(t, tc.cmd, tc.want)
	}
}

// codexShellNamed holds the judge to naming a background shell running cmd as
// want, under every awk a box may carry: one a call started, and one a program
// did, off its end and, that lost to a kill, off the program.
func codexShellNamed(t *testing.T, cmd, want string) {
	t.Helper()
	said := func(v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	item := func(kind, field, value string) string {
		t.Helper()
		return said(map[string]any{"type": "response_item", "payload": map[string]any{"type": kind, "name": "exec_command",
			"call_id": "call_1", field: value}})
	}
	program := item("custom_tool_call", "input", "text(await tools.exec_command({cmd: "+said(cmd)+", yield_time_ms: 250}));")
	for _, shell := range []struct {
		name  string
		lines []string
	}{
		{"a call's", []string{item("function_call", "arguments", said(map[string]any{"cmd": cmd, "yield_time_ms": 250})),
			item("function_call_output", "output", "Chunk ID: 1\nProcess running with session ID 7\n")}},
		{"a program's, off its end", []string{program, `{"type":"event_msg","payload":{"type":"item_completed","item":{` +
			`"type":"CommandExecution","id":"exec-1","process_id":"7","command":["/bin/bash","-lc",` + said(cmd) + `],"exit_code":-1}}}`}},
		{"a program's, off the program", []string{program,
			item("custom_tool_call_output", "output", `{"chunk_id":"1","wall_time_seconds":0.25,"session_id":7,"output":""}`)}},
	} {
		forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
			out := runSh(t, awk.with("printf '%s\n' "+shellword.Quote(shell.lines[0])+" "+shellword.Quote(shell.lines[1])+
				" | awk -v max=5 -v event=x "+shellword.Quote(codexShellsJudge)))
			var line struct {
				Names []string `json:"names"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(out), &line); err != nil || !slices.Equal(line.Names, []string{want}) {
				t.Errorf("%s: the judge printed %q (%v); want it named %q", shell.name, out, err, want)
			}
		})
	}
}
