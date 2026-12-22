package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// grokTerminal is the file Grok keeps a command's output in, as 2.0.15 writes
// one: its header, what it printed, and once it is over how it ended.
func grokTerminal(status, printed, footer string) string {
	return fmt.Sprintf("---\npid: 2637\ncwd: /home/workspace\ncommand: \"make test\"\ntitle: run it\nstatus: %s   \n"+
		"started_at: 2026-12-22T05:44:00.000Z\nrunning_for_ms: 1012\n---\n%s%s", status, printed, footer)
}

// A GROK RUN SAYS HOW EACH COMMAND IT LEFT RUNNING ENDED, off the command's own
// file: with its code, below its output, where it ended by itself; that it was
// stopped; or that it still runs. A command Grok moved to the background itself
// names no file at its start, and is found by its number. What a command printed
// is never taken for how it ended.
//
// Mutations, each red: read the file its start names alone; read the status or
// the code off the output; say none for one that has no code.
func TestAGrokRunSaysHowEachCommandItLeftRunningEnded(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: t.TempDir()}
	terminals := filepath.Join(paths.GrokProjects(), "home-workspace", "terminals")
	if err := os.MkdirAll(terminals, 0o700); err != nil {
		t.Fatal(err)
	}
	footer := func(code int) string {
		return fmt.Sprintf("\n\n---\nexit_code: %d\nelapsed_ms: 1012\nended_at: 2026-12-22T05:44:01.012Z\n---\n", code)
	}
	const says = "status: succeeded\nexit_code: 0\n"
	var stream strings.Builder
	for n, file := range []string{
		grokTerminal("failed", "one\n"+says, footer(127)), grokTerminal("succeeded", "status: failed\nexit_code: 9\n", footer(0)),
		grokTerminal("failed", "late\n", footer(4)), grokTerminal("running", says, ""), grokTerminal("aborted", "", ""),
	} {
		task := 171219 + n
		path := filepath.Join(terminals, fmt.Sprintf("%d.txt", task))
		if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		named, summary := path, fmt.Sprintf("Background task %d started", task)
		if n == 2 {
			named, summary = "", fmt.Sprintf(`Command \"a task 9 of mine\" is still running after 1s (block_until_ms) and has been moved to the background as task %d.`, task)
		}
		fmt.Fprintf(&stream, `{"type":"tool_call_update","toolCallId":"call_%[1]d","status":"completed","rawOutput":{"type":"BackgroundTaskStarted","task_id":"call_%[1]d","task_type":"bash","output_file":"%[2]s","status":"running","command":"make test","summary":"%[3]s","retrieval_hint":"To stop it, use kill_command_or_subagent with task_id=\"call_%[1]d\"."}}`+"\n",
			n, named, summary)
	}
	out := Grok{}.Output(paths).Stdout
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte(stream.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"type":"crewlet.shell","task_id":"call_0","status":"failed","exit_code":127}`,
		`{"type":"crewlet.shell","task_id":"call_1","status":"succeeded","exit_code":0}`,
		`{"type":"crewlet.shell","task_id":"call_2","status":"failed","exit_code":4}`,
		`{"type":"crewlet.shell","task_id":"call_3","status":"running","exit_code":null}`,
		`{"type":"crewlet.shell","task_id":"call_4","status":"aborted","exit_code":null}`,
	}
	if got := strings.Split(strings.TrimSpace(string(runSh(t, grokShells(paths)))), "\n"); !slices.Equal(got, want) {
		t.Errorf("the script says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
