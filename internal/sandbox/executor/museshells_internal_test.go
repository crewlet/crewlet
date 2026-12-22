package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// museShellsAdded is what run name's script adds to its stream for its shells
// (testdata/muse/1.4.25/subagent), its main thread's records cut to their
// first k lines (all where k is 0), the script's awk being awk.
func museShellsAdded(t *testing.T, awk boxAwk, name string, k int) []byte {
	t.Helper()
	main := museSubagentFixture(t, name+".session.jsonl.gz")
	if k > 0 {
		main = bytes.Join(bytes.SplitAfter(main, []byte("\n"))[:k], nil)
	}
	home := museScriptHome(t, map[string]string{"/.local/share/muse/sessions/2026/12/16/" + museSubagentSession +
		"/session.jsonl": string(main)})
	_, after := museTraces(home)
	var added []byte
	for _, line := range bytes.SplitAfter(runSh(t, awk.with("s="+museSubagentSession+"\nmb=0\n"+after)), []byte("\n")) {
		if bytes.Contains(line, []byte(`"payload_type":"`+museShellsEvent+`"`)) {
			added = append(added, line...)
		}
	}
	return added
}

// A MUSE RUN NAMES THE SHELLS THAT ENDED WITH IT, AND MARKS NOTHING FOR THEM:
// a shell the model ran in the background, still working when its main thread
// was done, ended with the run (Muse's own end records it "cancelled by runtime
// client"; a kill records nothing past background_running) and is named by its
// command, while one that finished (`echo m`) or a subagent's foreground
// shells never are; and the run's marks are what they were without it
// (measured on 1.4.25, under every awk a box may carry).
//
// Mutation: name a finished shell, miss the end's cancel, name a shell by its
// task's id where it has a command, or leave the main thread's shells out of
// the script, and a case goes red.
func TestAMuseRunNamesTheShellsThatEndedWithItUnmarked(t *testing.T) {
	t.Parallel()
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for _, run := range []struct {
			name     string
			children []string
		}{{"shalone", nil}, {"shchild", []string{"shchild.child1.jsonl.gz"}}} {
			main := bytes.SplitAfter(museSubagentFixture(t, run.name+".session.jsonl.gz"), []byte("\n"))
			lines := len(main) - 1 // the empty piece after the last line break
			background := slices.IndexFunc(main, func(l []byte) bool { return bytes.Contains(l, []byte("background_running")) })
			// ENDED BY MUSE (its last line the shell's cancel), KILLED (that line
			// never written), and before the shell went to the background.
			for _, at := range []struct {
				k     int
				names []string
			}{{0, []string{"sleep 100000"}}, {lines - 1, []string{"sleep 100000"}}, {background, nil}} {
				added := museShellsAdded(t, awk, run.name, at.k)
				stream := museMeasuredRun(t, run.name, 100, run.children...)
				dec := museDecoded(t, slices.Concat(stream, added))
				res := dec.Result()
				if !slices.Equal(res.ShellsStopped, at.names) || res.ShellsStoppedMore != 0 {
					t.Errorf("%s at its main thread's first %d lines names shells %q (and %d more); want %q",
						run.name, at.k, res.ShellsStopped, res.ShellsStoppedMore, at.names)
				}
				without := museDecoded(t, stream)
				spend, why := dec.spendGap()
				wantSpend, wantWhy := without.spendGap()
				if res.SubagentGap != without.Result().SubagentGap || spend != wantSpend || why != wantWhy {
					t.Errorf("%s's shells mark it %q, spend %q (%q); without them %q, %q (%q)", run.name,
						res.SubagentGap, spend, why, without.Result().SubagentGap, wantSpend, wantWhy)
				}
			}
		}
	})
}

// museShellLines is a session's records of a background shell per command,
// task ids t1, t2…, each still working.
func museShellLines(t *testing.T, commands ...string) string {
	t.Helper()
	var b strings.Builder
	for i, command := range commands {
		id := fmt.Sprintf("t%d", i+1)
		linked, err := json.Marshal(map[string]any{"payload_type": "runtime.session", "payload": map[string]any{
			"event": map[string]any{"display": map[string]any{"prompt_preview": command},
				"execution_mode": "background", "kind": "task_stream_linked", "task_id": id}}})
		if err != nil {
			t.Fatal(err)
		}
		chunk, err := json.MarshalIndent(map[string]any{"chunk_id": fmt.Sprintf("exec-%d-1", i+1), "command": command,
			"execution_state": "background_running"}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		output, err := json.Marshal(map[string]any{"payload_type": "runtime.session", "payload": map[string]any{
			"event": map[string]any{"chunk": string(chunk), "kind": "output", "task_id": id}, "task_id": id}})
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(string(linked) + "\n" + string(output) + "\n")
	}
	return b.String()
}

// A SHELL'S NAME IS ITS COMMAND'S FIRST LINE, WITHIN A BOUND, ESCAPES INTACT:
// the script names a session's first five, counting all, each its command's
// first line, ending no escape midway, past 800 bytes cut with the word the
// cut fell in (a token's head), and the run keeps five across its sessions,
// each to [sandbox.MaxShellNameRunes].
//
// Mutation: keep a command's later lines, cut through an escape or a word,
// or name past five, and the script's line or the run's names read so.
func TestAMuseShellIsNamedByItsCommandsFirstLineWithinABound(t *testing.T) {
	t.Parallel()
	heredoc := "cat > \"notes.md\" <<'EOF'\n" + strings.Repeat("a line\n", 100) + "EOF"
	// PAST 800 BYTES, the word the cut falls in goes: a token's head here.
	cutAt := strings.Repeat("x", 700) + " " + strings.Repeat("y", 90) + " ghp_" + strings.Repeat("Zz9", 12)
	// A LITERAL BACKSLASH BEFORE AN n, which the first-line rule cuts at, never
	// ends the name mid-escape.
	escaped := `echo a\nb`
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		out := runSh(t, awk.with("printf '%s' "+shellword.Quote(museShellLines(t, heredoc, cutAt, escaped, "d", "e", "f"))+
			" | "+museShellsOut()))
		var line struct {
			Stopped int      `json:"stopped"`
			Names   []string `json:"names"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(out), &line); err != nil {
			t.Fatalf("the script's line %q: %v", out, err)
		}
		want := []string{`cat > "notes.md" <<'EOF'`, strings.Repeat("x", 700) + " " + strings.Repeat("y", 90) + "…",
			"echo a", "d", "e"}
		if line.Stopped != 6 || !slices.Equal(line.Names, want) {
			t.Errorf("the script's line names %q of %d; want %q of 6", line.Names, line.Stopped, want)
		}
		var s shellsSeen
		s.line(out)
		s.line(out)
		res := s.on(sandbox.Result{})
		if len(s.names) != sandbox.MaxShellsNamed || len(res.ShellsStopped) != sandbox.MaxShellsNamed ||
			res.ShellsStoppedMore != 7 || len([]rune(res.ShellsStopped[1])) != sandbox.MaxShellNameRunes {
			t.Errorf("two sessions' lines keep %d names, name %q and %d more; want 5, the long one cut to %d, and 7",
				len(s.names), res.ShellsStopped, res.ShellsStoppedMore, sandbox.MaxShellNameRunes)
		}
	})
}

// HOW A SHELL LEFT RUNNING ENDED IS PASSED ON AS ITS RECORD SAYS IT, whole and
// once: one that failed or that the model stopped, never one that ended within
// its call, whose result the stream has, nor one Muse stopped with the run. The
// record's text may itself say that a shell ended.
//
// Mutations, each red: pass on every end; pass on the run's own; cut the record;
// match an end a command printed.
func TestAMuseShellsEndIsPassedOnOnce(t *testing.T) {
	t.Parallel()
	record := func(task string, fields map[string]any) string {
		chunk, err := json.MarshalIndent(fields, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		line, err := json.Marshal(map[string]any{"payload_type": "runtime.session", "payload": map[string]any{
			"event": map[string]any{"chunk": string(chunk), "kind": "output", "task_id": task}, "task_id": task}})
		if err != nil {
			t.Fatal(err)
		}
		return string(line)
	}
	running := func(n int, task string) string {
		return record(task, map[string]any{"chunk_id": fmt.Sprintf("exec-%d-1", n), "command": "make test",
			"execution_state": "background_running"})
	}
	ended := func(n int, task, status, reason, output string) string {
		return record(task, map[string]any{"chunk_id": fmt.Sprintf("exec-%d-2", n), "command": "make test",
			"terminal_status": status, "terminal_reason": reason, "output": output})
	}
	long := strings.Repeat("a \"quoted\" line\n", 4000)
	failed := ended(1, "t1", "failed", "process exited with status 3", long)
	stopped := ended(2, "t2", "cancelled", "terminated by bash_input", "")
	records := strings.Join([]string{running(1, "t1"), running(2, "t2"),
		ended(3, "t3", "completed", "", `"terminal_status": "failed"`), running(4, "t4"), running(5, "t5"),
		record("t5", map[string]any{"chunk_id": "exec-5-2", "command": "tail -f log", "execution_state": "background_running",
			"output": `"terminal_status": "failed"`}),
		failed, stopped, ended(4, "t4", "cancelled", "cancelled by runtime client", "")}, "\n") + "\n"
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		out := runSh(t, awk.with("printf '%s' "+shellword.Quote(records)+" | "+museShellsOut()))
		var got []string
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			var passed struct {
				Type string          `json:"payload_type"`
				Line json.RawMessage `json:"line"`
			}
			if err := json.Unmarshal([]byte(line), &passed); err != nil {
				t.Fatalf("the script's line %q: %v", line, err)
			}
			if passed.Type == museShellEndedEvent {
				got = append(got, string(passed.Line))
			}
		}
		if !slices.Equal(got, []string{failed, stopped}) {
			t.Errorf("the script passes on %d ends, want the failed command's and the stopped one's, whole:\n%.300q", len(got), got)
		}
	})
}
