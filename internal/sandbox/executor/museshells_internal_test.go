package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// museSpelling is a way a release writes what a tool says in its session's record.
type museSpelling struct {
	name    string
	compact bool
}

// museSpellings is both: with a blank past each colon, as 1.4.25 does and the runs recorded on
// it have, and with none, as 1.5.5 does.
var museSpellings = []museSpelling{{name: "spaced"}, {name: "compact", compact: true}}

// museSaid matches what a tool says in a session's record.
var museSaid = regexp.MustCompile(`"chunk":"(?:[^"\\]|\\.)*"`)

// of is records, a release's, in the spelling s.
func (s museSpelling) of(t *testing.T, records []byte) []byte {
	t.Helper()
	if !s.compact {
		return records
	}
	return museSaid.ReplaceAllFunc(records, func(field []byte) []byte {
		var said string
		if err := json.Unmarshal(bytes.TrimPrefix(field, []byte(`"chunk":`)), &said); err != nil {
			t.Fatal(err)
		}
		var b, out bytes.Buffer
		if json.Compact(&b, []byte(said)) != nil {
			return field // no JSON, but a tool's words alone
		}
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(b.String()); err != nil {
			t.Fatal(err)
		}
		return slices.Concat([]byte(`"chunk":`), bytes.TrimSpace(out.Bytes()))
	})
}

// museShellsAdded is what run name's script adds to its stream for its shells
// (testdata/muse/1.4.25/subagent), its main thread's records cut to their
// first k lines (all where k is 0) and in spelling, the script's awk being awk.
func museShellsAdded(t *testing.T, awk boxAwk, spelling museSpelling, name string, k int) []byte {
	t.Helper()
	main := spelling.of(t, museSubagentFixture(t, name+".session.jsonl.gz"))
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
// (measured on 1.4.25, under every awk a box may carry, in either spelling of
// a tool's words).
//
// Mutation: name a finished shell, miss the end's cancel, name a shell by its
// task's id where it has a command, leave the main thread's shells out of the
// script, or read one spelling alone, and a case goes red.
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
				for _, spelling := range museSpellings {
					added := museShellsAdded(t, awk, spelling, run.name, at.k)
					stream := museMeasuredRun(t, run.name, 100, run.children...)
					dec := museDecoded(t, slices.Concat(stream, added))
					res := dec.Result()
					if !slices.Equal(res.ShellsStopped, at.names) || res.ShellsStoppedMore != 0 {
						t.Errorf("%s, %s, at its main thread's first %d lines names shells %q (and %d more); want %q",
							run.name, spelling.name, at.k, res.ShellsStopped, res.ShellsStoppedMore, at.names)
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
		}
	})
}

// A RELEASE THAT WRITES A TOOL'S WORDS WITH NO BLANKS IS READ AS ONE THAT HAS THEM, on what
// 1.5.5 itself recorded: a main agent and its sub-agent each left a command running, and the
// run's end stopped both. Each is named by its command, in its own agent's records alone,
// though the sub-agent's result, kept in the main one's, quotes its command. The main thread is
// held open by its own alone, whatever a batch of results written past its end quotes of it,
// but not while its sub-agent, over since its last request, has yet to be heard. And what
// [museSpelling] makes of another release's records is what 1.5.5 writes.
//
// Mutations, each red: read a blank past each colon alone, and none is named, nor the run held;
// take a command a record quotes for its agent's own, or for one that runs.
func TestAMuseReleaseThatWritesNoBlanksIsReadAlike(t *testing.T) {
	t.Parallel()
	run := museRunOf(t, museSpellings[0], "1.5.5/left", 1)
	records := append([][]byte{run.main}, run.children...)
	for _, recorded := range records {
		if !bytes.Equal(museSpellings[1].of(t, recorded), recorded) {
			t.Error("1.5.5's own records are changed by the spelling the other cases take for its own")
		}
	}
	lines := bytes.SplitAfter(run.main, []byte("\n"))
	first := func(kind string) int {
		return slices.IndexFunc(lines, func(l []byte) bool { return bytes.Contains(l, []byte(`"kind":"`+kind+`"`)) })
	}
	ended, quotes := 1+first("terminal"), string(lines[first("tool_result_batch_committed")])
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for i, recorded := range records {
			var line struct {
				Stopped int      `json:"stopped"`
				Names   []string `json:"names"`
			}
			out := runSh(t, awk.with("printf '%s' "+shellword.Quote(string(recorded))+" | "+museShellsOut()))
			if err := json.Unmarshal(bytes.TrimSpace(out), &line); err != nil {
				t.Fatalf("the script's line %q: %v", out, err)
			}
			if line.Stopped != 1 || len(line.Names) != 1 || !strings.HasPrefix(line.Names[0], "echo $$ > '/tmp/") {
				t.Errorf("record %d of 1.5.5's names %q of %d shells; want the one command left", i, line.Names, line.Stopped)
			}
		}
		for _, at := range []struct {
			k     int
			extra string
			held  bool
		}{{ended, "", true}, {ended + 1, "", false}, {len(lines) - 1, quotes, false}} {
			if held := museHeldAt(t, awk, museRun{main: run.main}, at.k, at.extra); held != at.held {
				t.Errorf("1.5.5's run at its first %d lines is held open by its command: %v, want it so to that one's end alone", at.k, held)
			}
		}
		if museHeldAt(t, awk, run, ended, "") {
			t.Error("1.5.5's run is taken for held open by its command alone, its sub-agent's end yet to be heard")
		}
	})
}

// A COMMAND A MUSE AGENT LOOKS AT, STOPS OR WAITS FOR IS THAT ONE COMMAND: each such call
// answers under a task of its own with the command's next chunk, and a task taken for a command
// is one more that never ends. Recorded on both releases: of three commands left the agent
// looked at the first, stopped the second and waited for the third, and the run's end stopped
// the first. That one alone is named, and the others' ends are passed on, each once and under
// the call that left it.
//
// Mutation: take each task for a command.
func TestAMuseCommandItsAgentLooksAtIsThatOneCommand(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"1.4.25", "1.5.5"} {
		recorded, err := os.ReadFile(filepath.Join("..", "..", "notehelper", "testdata", "muse", release, "notices-looked.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		type record struct {
			Payload struct {
				Event struct {
					Task    string          `json:"task_id"`
					Command json.RawMessage `json:"display"`
				} `json:"event"`
			} `json:"payload"`
		}
		var left []string // the task of each command, in the order they started
		for _, line := range bytes.Split(bytes.TrimSpace(recorded), []byte("\n")) {
			var r record
			if err := json.Unmarshal(line, &r); err != nil {
				t.Fatal(err)
			}
			if r.Payload.Event.Command != nil {
				left = append(left, r.Payload.Event.Task)
			}
		}
		if len(left) != 3 {
			t.Fatalf("%s's record has %d commands left, want 3", release, len(left))
		}
		forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
			var ends, names []string
			for _, line := range bytes.Split(bytes.TrimSpace(runSh(t, awk.with("printf '%s' "+shellword.Quote(string(recorded))+" | "+museShellsOut()))), []byte("\n")) {
				var said struct {
					Names []string `json:"names"`
					Ended *record  `json:"line"`
				}
				if err := json.Unmarshal(line, &said); err != nil {
					t.Fatalf("the script's line %q: %v", line, err)
				}
				if names = append(names, said.Names...); said.Ended != nil {
					ends = append(ends, said.Ended.Payload.Event.Task)
				}
			}
			if len(names) != 1 || !strings.HasPrefix(names[0], "sh -c 'echo $PPID' > ") {
				t.Errorf("%s's run is said to have stopped %q, want the one command that ran", release, names)
			}
			if !slices.Equal(ends, left[1:]) {
				t.Errorf("%s's run passes on the ends of %q, want the second's and the third's of %q, once each", release, ends, left)
			}
		})
	}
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
// match an end a command printed; read one spelling of a tool's words alone.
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
		for _, spelling := range museSpellings {
			out := runSh(t, awk.with("printf '%s' "+shellword.Quote(string(spelling.of(t, []byte(records))))+" | "+museShellsOut()))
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
			if want := strings.Split(string(spelling.of(t, []byte(failed+"\n"+stopped))), "\n"); !slices.Equal(got, want) {
				t.Errorf("%s, the script passes on %d ends, want the failed command's and the stopped one's, whole:\n%.300q",
					spelling.name, len(got), got)
			}
		}
	})
}
