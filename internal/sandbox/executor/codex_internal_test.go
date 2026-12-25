package executor

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// codexStream is a recorded `exec --json` stream of Codex 0.171.0.
func codexStream(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex/0.171.0/" + name)
	if err != nil {
		t.Fatalf("read the recorded stream: %v", err)
	}
	return raw
}

// A CODEX RUN'S ANSWER IS ITS LAST AGENT MESSAGE, and its transcript every
// call it made, a call's start and end one numbered call: read off a recorded
// stream, an error ITEM (a model's fallback metadata) is a warning beside a
// run that succeeded, never its failure.
//
// Mutation: read an error item as the failure, take the first agent message,
// or number a call's start and end apart, and this goes red.
func TestACodexRunsAnswerIsItsLastAgentMessageAndAnErrorItemNoFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stream, answer string
		call           []string
	}{
		"an MCP call": {"stream-mcp.jsonl", "MCP-DONE",
			activityline.Call(1, "mcp__crewlet__echo", `{"text":"viahttp"}`)},
		"a shell command": {"stream-shell.jsonl", "COMMIT-DONE",
			activityline.Call(1, "shell", `/bin/bash -lc "git log -1 --format=%B"`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := Codex{}.Parse(codexStream(t, tc.stream))
			if !res.Success || res.Error != "" {
				t.Fatalf("the run reads as failed (%q), want succeeded", res.Error)
			}
			if !strings.HasPrefix(res.Text, tc.answer) {
				t.Errorf("the answer is %q, want the last agent message %q", res.Text, tc.answer)
			}
			lines := strings.Split(res.Transcript, "\n")
			at := slices.Index(lines, tc.call[0])
			if at < 0 || slices.Index(lines, activityline.OK(1, activityline.Took{})) < at {
				t.Errorf("the transcript does not hold call 1 and its result after it:\n%s", res.Transcript)
			}
			if strings.Contains(res.Transcript, "[tool 2]") {
				t.Errorf("one call is numbered twice:\n%s", res.Transcript)
			}
		})
	}
	// TWO AGENT MESSAGES: the answer is the last, the first only said.
	two := strings.Join([]string{`{"type":"thread.started","thread_id":"t-1"}`, `{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"FIRST"}}`,
		`{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"LAST"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}`, ""}, "\n")
	if res := (Codex{}).Parse([]byte(two)); !res.Success || res.Text != "LAST" {
		t.Errorf("a run of two agent messages answers %q (success %v), want the last, LAST", res.Text, res.Success)
	}
}

// A TURN THAT FAILED IS THE RUN'S FAILURE, in the words of turn.failed, not
// the retry notices before it, which the transcript keeps.
//
// Mutation: drop turn.failed's reading, or read the first error event as the
// failure, and this goes red.
func TestACodexTurnThatFailedIsTheRunsFailure(t *testing.T) {
	t.Parallel()
	res := Codex{}.Parse(codexStream(t, "stream-failed.jsonl"))
	if res.Success {
		t.Fatal("a turn that failed reads as a success")
	}
	if want := "stream disconnected before completion: fake response.failed: something broke"; res.Error != want {
		t.Errorf("the failure is %q, want turn.failed's %q", res.Error, want)
	}
	if !strings.Contains(res.Transcript, "Reconnecting... 1/5") {
		t.Errorf("the transcript drops the retry notices:\n%s", res.Transcript)
	}
	// TURN.FAILED'S OWN WORDS, where the last error event says something else.
	apart := strings.Join([]string{`{"type":"thread.started","thread_id":"t-1"}`, `{"type":"turn.started"}`,
		`{"type":"error","message":"an error event's words"}`,
		`{"type":"turn.failed","error":{"message":"the turn's own words"}}`, ""}, "\n")
	if res := (Codex{}).Parse([]byte(apart)); res.Success || res.Error != "the turn's own words" {
		t.Errorf("a turn that failed in words of its own reads %q (success %v), want turn.failed's", res.Error,
			res.Success)
	}
}

// A RUN'S SPEND, WINDOW AND LIMITS ARE ITS ROLLOUT LINES', never the stream's
// turn.completed usage, which is the thread's running total: the lines the
// script appended state the run's own turns, the window Codex held its model
// to and its plan's windows, which reach the profile as a limit report keyed
// by window length, its use a fraction.
//
// Mutation: charge turn.completed's usage, or key a window by its position,
// and this goes red.
func TestACodexRunsFiguresAreItsRolloutLines(t *testing.T) {
	t.Parallel()
	rollout := `{"timestamp":"2026-11-21T18:34:00.136Z","ordinal":17,"type":"token_usage_record","payload":{"turn_id":"t1","turn_token_usage":{"input_tokens":300,"cached_input_tokens":200,"cache_write_input_tokens":10,"output_tokens":40,"reasoning_output_tokens":4,"total_tokens":340}}}
{"timestamp":"2026-11-21T18:34:00.138Z","ordinal":18,"type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":258400},"rate_limits":{"limit_id":"codex","primary":{"used_percent":37.5,"window_minutes":300,"resets_at":1795287240},"secondary":{"used_percent":100,"window_minutes":10080,"resets_at":1795372440}}}}`
	var stream strings.Builder
	stream.Write(codexStream(t, "stream-mcp.jsonl"))
	for line := range strings.SplitSeq(rollout, "\n") {
		stream.WriteString(`{"type":"` + codexRolloutEvent + `","line":` + line + "}\n")
	}
	d := &codexEvents{}
	if res := decodeAll(d, []byte(stream.String())); !res.Success {
		t.Fatalf("the run reads as failed: %q", res.Error)
	}
	spent, stated := d.runSpend()
	if want := (runSpend{input: 90, cacheRead: 200, cacheWrite: 10, output: 40}); !stated || spent != want {
		t.Errorf("the run's own spend is %+v (stated %v), want the rollout turn's %+v", spent, stated, want)
	}
	if got := d.reportedWindow(); got != 272000 {
		t.Errorf("the reported window is %d, want the raw 272000 behind the reported 258400", got)
	}
	want := `{"item":{"type":"crewlet.codex_rate_limits","state":"reached","window":"10080",` +
		`"resets_at":1795372440,"windows":{"10080":` +
		`{"used":1,"resets_at":1795372440},"300":{"used":0.375,"resets_at":1795287240}}}}`
	if got := d.limitReport(); got != want {
		t.Errorf("the limit report is\n%s\nwant\n%s", got, want)
	}
}

// A RUN WHOSE STREAM CARRIES NO ROLLOUT LINES STATES NO SPEND, so the
// collection charges nothing it could only guess, and reports no limits.
//
// Mutation: state a zero spend, or a limit report with no windows, and this
// goes red.
func TestACodexRunWithNoRolloutLinesStatesNothing(t *testing.T) {
	t.Parallel()
	d := &codexEvents{}
	decodeAll(d, codexStream(t, "stream-mcp.jsonl"))
	if _, stated := d.runSpend(); stated {
		t.Error("a run with no rollout lines states a spend")
	}
	if got := d.limitReport(); got != "" {
		t.Errorf("a run with no rollout lines reports limits %q", got)
	}
}

// EVERY VALUE OF A CODEX RUN'S CONFIGURATION IS A TOML BASIC STRING that
// reads back as written: a quote, a backslash, a line break and a control
// character are escapes, so no value ends its string or opens a key.
//
// Mutation: drop any escape in tomlString, and this goes red.
func TestEveryCodexConfigValueIsATOMLStringThatReadsBack(t *testing.T) {
	t.Parallel()
	for _, value := range []string{`plain`, `a "quoted" word`, `C:\path\to`, "two\nlines\tand\r", "bell\x07del\x7f",
		"emoji 🛠 and CJK 修正"} {
		quoted := tomlString(value)
		// TOML's basic-string escapes are a subset of Go's, so Go reads one back.
		got, err := strconv.Unquote(quoted)
		if err != nil || got != value {
			t.Errorf("tomlString(%q) = %s, which reads back as %q (%v)", value, quoted, got, err)
		}
		if strings.ContainsAny(quoted[1:len(quoted)-1], "\n\r\x07\x7f") {
			t.Errorf("tomlString(%q) = %s holds a raw control character", value, quoted)
		}
	}
}

// ONLY THE ENGINE'S OWN TOOLS ARE REQUIRED AND ALWAYS OFFERED: a seat's other
// server failing to start leaves the run its tools, and the bridge's are the
// model's own, neither deferred behind Codex's tool search nor left to the
// programs it writes. Every server's url, headers and environment are in the
// file, and its call bound in seconds.
//
// Mutation: require every server, or none, or leave the bridge's to either,
// and this goes red.
func TestOnlyTheEnginesOwnCodexServerIsRequired(t *testing.T) {
	t.Parallel()
	got := codexConfigTOML(map[string]sandbox.MCPServer{
		"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/mcp/run-token", AlwaysLoaded: true,
			CallTimeout: 90 * time.Second},
		"docs": {Transport: sandbox.TransportHTTP, URL: "https://docs.example.com/mcp",
			Headers: map[string]string{"Authorization": "Bearer docs-token"}},
		"local": {Command: "node", Args: []string{"server.js"}, Env: map[string]string{"KEY": "v"}},
	}, "You are the seat.")
	want := `developer_instructions = "You are the seat."

[mcp_servers."crewlet"]
url = "http://127.0.0.1:7/mcp/run-token"
tool_timeout_sec = 90
required = true
startup_timeout_sec = 60
omit_tools_from = ["code_mode", "deferred"]
supports_parallel_tool_calls = true
default_tools_approval_mode = "approve"

[mcp_servers."docs"]
url = "https://docs.example.com/mcp"
http_headers = { "Authorization" = "Bearer docs-token" }
supports_parallel_tool_calls = true
default_tools_approval_mode = "approve"

[mcp_servers."local"]
command = "node"
args = ["server.js"]
env = { "KEY" = "v" }
supports_parallel_tool_calls = true
default_tools_approval_mode = "approve"
`
	if got != want {
		t.Errorf("the configuration is\n%s\nwant\n%s", got, want)
	}
}

// A RUN READS AS CAPPED ONLY WHERE THE HELPER MARKED ITS CAP AND THE ROLLOUT
// RECORDS THE TURN INTERRUPTED: an interrupt with no mark keeps its own cause,
// and a mark with no interrupt ended nothing. A run whose helper ended under it
// fails, never capped.
//
// Mutation: read the mark alone, or the interrupt alone, as the cap, or drop
// the helper-lost reading, and a case goes red.
func TestACodexRunReadsAsCappedOnlyOnTheHelpersMarkAndAnInterrupt(t *testing.T) {
	t.Parallel()
	capped := `{"type":"` + codexCappedEvent + `","rounds":3}` + "\n"
	aborted := `{"type":"` + codexRolloutEvent + `","line":{"type":"event_msg","payload":{"type":"turn_aborted",` +
		`"turn_id":"t9","reason":"interrupted"}}}` + "\n"
	lost := `{"type":"` + codexHelperLostEvent + `"}` + "\n"
	failed := string(codexStream(t, "stream-failed.jsonl"))
	for name, tc := range map[string]struct {
		stream       string
		roundCapped  bool
		errorHolding string
	}{
		"the mark and the interrupt": {failed + capped + aborted, true, "round cap of 3"},
		"an interrupt, no mark":      {failed + aborted, false, "stream disconnected"},
		"a mark, no interrupt":       {failed + capped, false, "stream disconnected"},
		"the helper lost":            {"{\"type\":\"thread.started\",\"thread_id\":\"x\"}\n" + lost + aborted, false, "note helper ended"},
	} {
		res := Codex{}.Parse([]byte(tc.stream))
		if res.Success || res.StoppedAtCap != tc.roundCapped || !strings.Contains(res.Error, tc.errorHolding) {
			t.Errorf("%s: success %v, capped %v, %q; want capped %v, an error holding %q", name, res.Success,
				res.StoppedAtCap, res.Error, tc.roundCapped, tc.errorHolding)
		}
	}
}

// A SERVER GONE WITH A HELD RUN'S WORK IS WHAT THE RUN FAILED OF, whatever
// it cut short on its way: the turn it was serving, and the note helper it
// left with no server. Each of those is in the transcript, in either order.
//
// Mutation: say the turn's failure or the lost helper ahead of the lost work.
func TestAHeldCodexRunsLostServerIsWhatItFailedOf(t *testing.T) {
	t.Parallel()
	started := `{"type":"thread.started","thread_id":"x"}` + "\n"
	note := `{"type":"` + codexNoteEvent + `"}` + "\n"
	failed := `{"type":"turn.failed","error":{"message":"stream disconnected"}}` + "\n"
	lost := `{"type":"` + codexHoldLostEvent + `"}` + "\n"
	helper := `{"type":"` + codexHelperLostEvent + `"}` + "\n"
	for name, stream := range map[string]string{
		"the turn's failure, then the loss": started + note + failed + lost,
		"the loss, then the turn's failure": started + note + lost + failed,
		"the helper left with no server":    started + note + failed + lost + helper,
		"the loss and the helper, no turn":  started + note + lost + helper,
	} {
		res := Codex{}.Parse([]byte(stream))
		if res.Success || res.Error != codexHoldLostWords {
			t.Errorf("%s: success %v, %q; want it failed of its lost work", name, res.Success, res.Error)
		}
	}
}

// A NOTE IS IN FRONT OF THE AGENT ONCE CODEX TAKES ITS TURN (turn.started),
// never as the script starts it: the run's result names the newest such note,
// which the engine reads to tell an answer the agent had from one it never saw
// (ADR-0213). A further turn names none, and a note turn Codex never took, or
// took and then failed, gave nothing.
//
// Mutations: count a note at its event; let a further turn's start count the
// note before it; keep an older number over a newer; keep a failed turn's note.
func TestACodexNoteIsGivenOnceItsTurnStarts(t *testing.T) {
	t.Parallel()
	started := `{"type":"thread.started","thread_id":"x"}` + "\n"
	note := func(n int) string { return fmt.Sprintf(`{"type":"%s","said":%d}`, codexNoteEvent, n) + "\n" }
	further := `{"type":"` + codexFurtherEvent + `"}` + "\n"
	failed := `{"type":"` + codexNoteFailedEvent + `"}` + "\n"
	turn := `{"type":"turn.started"}` + "\n"
	done := `{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}` + "\n"
	for name, c := range map[string]struct {
		stream string
		want   int
	}{
		"no note":                      {started + turn + done, 0},
		"a note whose turn started":    {started + turn + done + note(3) + turn + done, 3},
		"a note whose turn never came": {started + turn + done + note(3), 0},
		"a further turn after a note":  {started + turn + done + note(2) + turn + done + further + turn + done, 2},
		"a further turn in its place":  {started + turn + done + note(2) + further + turn + done, 0},
		"two notes":                    {started + turn + done + note(2) + turn + done + note(4) + turn + done, 4},
		"a note whose turn started, then failed": {started + turn + done + note(2) + turn + done + note(4) + turn +
			failed, 2},
	} {
		if got := (Codex{}).Parse([]byte(c.stream)).HoldSaid; got != c.want {
			t.Errorf("%s: the result names note %d as given, want %d", name, got, c.want)
		}
	}
}

// A HELD RUN'S FAILED NOTE TURN IS READ BY WHAT CODEX-ALIVE SAYS OF ITS
// SERVER, under every shell a box's image runs: a dial refused is the work the
// note was said over lost, a dial taken the turn's own failure, and one it
// cannot tell of the turn's own failure too, its error kept in the run's record
// whatever bytes it holds. A turn over no work, a delivery's, asks nothing.
//
// Mutation: read a status the helper cannot tell by as lost, or as nothing; or
// probe a turn over no work.
func TestAHeldCodexRunsFailedTurnIsReadByWhatCodexAliveSays(t *testing.T) {
	t.Parallel()
	errText := "dial unix /h/codex.sock: \"odd\" \\ path\n\tsecond line\x01"
	for _, shell := range []string{"sh", "dash", "bash", "busybox", "mksh"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			argv := []string{"/bin/sh"}
			if shell != "sh" {
				argv = []string{prereqtest.OnPath(t, shell, "a box's image may run its scripts under it",
					"install "+shell+", as ci.yml does")}
			}
			if shell == "busybox" {
				argv = append(argv, "sh")
			}
			testFailedTurnUnder(t, argv, errText)
		})
	}
}

// testFailedTurnUnder is [TestAHeldCodexRunsFailedTurnIsReadByWhatCodexAliveSays]
// under the shell argv runs.
func testFailedTurnUnder(t *testing.T, argv []string, errText string) {
	t.Helper()
	for name, c := range map[string]struct {
		held, status int
		lost         bool
		said         string
	}{
		"a dial taken":        {2, 0, false, ""},
		"a dial refused":      {2, codexHoldLost, true, ""},
		"no telling":          {2, 1, false, errText},
		"a refused flag line": {2, 2, false, errText},
		"a turn over no work": {0, codexHoldLost, false, ""},
	} {
		paths := Paths{Home: t.TempDir()}
		if err := os.MkdirAll(paths.WorkDir(), 0o750); err != nil {
			t.Fatal(err)
		}
		asked := filepath.Join(paths.Home, "asked")
		helper := fmt.Sprintf("#!/bin/sh\n: > %s\nprintf '%%s' %s >&2\nexit %d\n", shellword.Quote(asked),
			shellword.Quote(errText), c.status)
		writeHostProgram(t, paths.CodexNoteHelper(), []byte(helper), 0o700)
		script := fmt.Sprintf(`tf=%s; tk=%d; `, codexNoteFailedEvent, c.held) + codexTurnLost(paths) +
			`printf '{"type":"%s"}\n' "$tf"`
		out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).Output() //nolint:gosec // the case's own script
		if err != nil {
			t.Fatalf("%s: the script failed: %v", name, err)
		}
		if _, err := os.Stat(asked); (err == nil) != (c.held > 0) {
			t.Errorf("%s: the helper was asked %v; want it asked only over work", name, err == nil)
		}
		stream := `{"type":"thread.started","thread_id":"x"}` + "\n" +
			`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"done"}}` + "\n" +
			`{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}` + "\n" +
			`{"type":"` + codexNoteEvent + `"}` + "\n" +
			`{"type":"turn.failed","error":{"message":"stream disconnected"}}` + "\n" + string(out)
		res := Codex{}.Parse([]byte(stream))
		if c.lost != (res.Error == codexHoldLostWords) || c.lost == res.Success {
			t.Errorf("%s: success %v, %q (script said %q); want lost %v", name, res.Success, res.Error, out, c.lost)
		}
		record := strings.Join(strings.Fields(res.Transcript), " ")
		said := strings.Contains(record, strings.TrimSpace(codexServerUnknownWords))
		if said != (c.said != "") || said && !strings.Contains(record, saidAs(c.said)) {
			t.Errorf("%s: the record holds %q; want what could not be told %v, with %q", name, res.Transcript,
				c.said != "", saidAs(c.said))
		}
	}
}

// A RUN WHOSE APP-SERVER IS GONE ASKS IT NOTHING AS IT SETTLES, under every
// shell a box runs: its dials would be refused for their whole budget, so the
// run would end that much later for nothing; a server still running is asked.
//
// Mutation: settle whatever became of the server.
func TestARunWhoseServerIsGoneAsksItNothingAsItSettles(t *testing.T) {
	t.Parallel()
	for _, shell := range []string{"sh", "dash", "bash", "busybox", "mksh"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			argv := []string{"/bin/sh"}
			if shell != "sh" {
				argv = []string{prereqtest.OnPath(t, shell, "a box's image may run its scripts under it",
					"install "+shell+", as ci.yml does")}
			}
			if shell == "busybox" {
				argv = append(argv, "sh")
			}
			for name, server := range map[string]string{
				"gone":    `sh -c : & apid=$!; wait "$apid"`,
				"running": `sleep 600 & apid=$!`,
			} {
				paths := Paths{Home: t.TempDir()}
				if err := os.MkdirAll(paths.WorkDir(), 0o750); err != nil {
					t.Fatal(err)
				}
				asked := filepath.Join(paths.Home, "asked")
				helper := "#!/bin/sh\n: > " + shellword.Quote(asked) + "\n"
				writeHostProgram(t, paths.CodexNoteHelper(), []byte(helper), 0o700)
				for _, f := range []string{paths.CodexThread(), paths.CountRecord()} {
					if err := os.WriteFile(f, []byte("x\n0\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				script := server + "\n" + goneFunction + codexSettledLine(paths) + `kill "$apid" 2> /dev/null; :` + "\n"
				if out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).CombinedOutput(); err != nil { //nolint:gosec // the case's own script
					t.Fatalf("%s: the script failed: %v\n%s", name, err, out)
				}
				if _, err := os.Stat(asked); (err == nil) != (name == "running") {
					t.Errorf("with its server %s, the helper was asked %v", name, err == nil)
				}
			}
		})
	}
}

// saidAs is s as a run's record keeps it: control characters dropped, runs of
// space one.
func saidAs(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)), " ")
}

// A REFUSED KEY IS READ OFF THE TURN'S FINAL WORD, never a retry: Codex
// retries a 401 five times, each retry repeating the cause, and names no status
// field anywhere, so the failure is turn.failed's message (or the last error
// that is no retry), which the codex profile's "401 Unauthorized" auth marker
// reads (recorded on 0.171.0).
//
// Mutation: read a "Reconnecting..." line as the failure, and this goes red.
func TestACodexRunRefusedItsKeyReadsTheTurnsFinalWord(t *testing.T) {
	t.Parallel()
	full := codexStream(t, "stream-401.jsonl")
	res := Codex{}.Parse(full)
	if res.Success || !strings.HasPrefix(res.Error, "unexpected status 401 Unauthorized") {
		t.Errorf("a refused key reads success %v, %q; want turn.failed's words", res.Success, res.Error)
	}
	// CUT OFF MID-RETRY, the run states no cause off a retry line.
	lines := strings.Split(strings.TrimSpace(string(full)), "\n")
	retried := Codex{}.Parse([]byte(strings.Join(lines[:5], "\n") + "\n"))
	if strings.HasPrefix(retried.Error, codexRetryNotice) {
		t.Errorf("a run cut off mid-retry reads its failure off a retry: %q", retried.Error)
	}
}

// A CODEX RUN WHOSE SOCKET WOULD PASS A UNIX SOCKET'S PATH IS REFUSED BEFORE
// ANYTHING IS WRITTEN, naming the setting an operator shortens: a local box's
// home sits under providers.sandbox.local.state_dir. A socket at the 107-byte
// bound is not refused for it.
//
// Mutation: drop the check, hold it with ">=", or word the refusal without the
// setting, and a case goes red.
func TestACodexSocketPastAUnixPathIsRefusedNamingTheStateDir(t *testing.T) {
	t.Parallel()
	at := func(n int) Paths {
		p := Paths{Home: "/"}
		p.Home = "/" + strings.Repeat("h", n-len(p.CodexSocket()))
		if got := len(p.CodexSocket()); got != n {
			t.Fatalf("the case's socket is %d bytes, want %d", got, n)
		}
		return p
	}
	box := sandbox.NewFakeSandbox("box-1")
	_, err := Codex{}.WriteConfig(t.Context(), box, sandbox.RunRequest{Brief: "go"}, Session{}, at(maxCodexSocketPath+1))
	if err == nil || !strings.Contains(err.Error(), "providers.sandbox.local.state_dir") {
		t.Errorf("a socket of %d bytes is refused with %v, want the setting named", maxCodexSocketPath+1, err)
	}
	if _, err := (Codex{}).WriteConfig(t.Context(), box, sandbox.RunRequest{Brief: "go"}, Session{}, at(maxCodexSocketPath)); err != nil &&
		strings.Contains(err.Error(), "unix socket") {
		t.Errorf("a socket at the %d-byte bound is refused: %v", maxCodexSocketPath, err)
	}
}

// A WEB-DENIED ENTRY'S CODEX RUN HAS NO WEB TOOL: its app-server is started
// with web search, Codex's one web tool, disabled, the codex profile's own web
// denial; a run on an entry that keeps the web sets no such override.
//
// Mutation: drop the override, or set it on every run, and this goes red.
func TestAWebDeniedCodexRunHasNoWebTool(t *testing.T) {
	t.Parallel()
	off := shellword.Quote(`web_search="disabled"`)
	if denied := codexPosture(sandbox.RunRequest{WebDenied: true}); !slices.Contains(denied, off) {
		t.Errorf("a web-denied run's posture %q does not disable web search", denied)
	}
	if kept := codexPosture(sandbox.RunRequest{}); slices.ContainsFunc(kept, func(kv string) bool {
		return strings.Contains(kv, "web_search")
	}) {
		t.Errorf("a run that keeps the web sets web search: %q", kept)
	}
}

// A KEY'S SIGN-IN STAYS IN ITS SERVER'S MEMORY UNDER EVERY SHELL a box may run:
// the posture sets the store, as one argument of its own, where the environment
// holds a key, and adds nothing where it holds none or an empty one.
//
// Mutation: drop the setting, set it with no key or for an empty one, or leave
// it unquoted, and this goes red.
func TestACodexPostureKeepsAKeyInMemoryUnderEveryShell(t *testing.T) {
	t.Parallel()
	script := `set -- ` + strings.Join(codexPosture(sandbox.RunRequest{}), " ") + `; printf '%s\n' "$@"`
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			posture := func(env ...string) []string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...) //nolint:gosec // the case's own script
				cmd.Env = append(env, "PATH="+os.Getenv("PATH"))
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("the posture under %q: %v", env, err)
				}
				return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			}
			none := posture()
			if slices.Contains(none, codexMemoryStore) {
				t.Errorf("a run with no key keeps its sign-in in memory: %q", none)
			}
			if empty := posture(codexKeyEnv + "="); !slices.Equal(empty, none) {
				t.Errorf("an empty key makes the posture %q, want %q", empty, none)
			}
			want := slices.Concat(none, []string{"-c", codexMemoryStore})
			if keyed := posture(codexKeyEnv + "=a key"); !slices.Equal(keyed, want) {
				t.Errorf("a key makes the posture %q, want %q", keyed, want)
			}
		})
	}
}

// A CODEX RUN IS COUNTED ONE STEP A RESPONSE, a compaction's summary none, off
// its token_usage_records and the `compacted` lines that name a summary's, live
// and at collection alike, never off its token_count lines, which 0.171.0 writes
// twice before an inline compaction and zeroed after it. The fixture is a
// measured rollout of 10 requests, 3 of them compactions, with 16 token_counts.
// Each step but the answer calls a tool, on a line before its record, so a live
// count past the calls so far has a summary in it.
//
// Mutation: count token_count lines, a record that names no response, or a
// summary's; count a response live as it is read, or settle it at a token_count,
// and a count is not right.
func TestACodexRunIsCountedOneStepAResponse(t *testing.T) {
	t.Parallel()
	rollout := codexFixture(t, "compacted-inline.rollout.jsonl")
	live := &codexRolloutCount{}
	var stream bytes.Buffer
	lines, calls := bytes.Split(bytes.TrimSpace(rollout), []byte("\n")), 0
	for i, line := range lines {
		live.Line(line)
		if bytes.Contains(line, []byte(`"type":"response_item","payload":{"type":"function_call",`)) {
			calls++
		}
		if i < len(lines)-1 && live.requests() > calls {
			t.Fatalf("line %d: %d steps counted live after %d calls", i+1, live.requests(), calls)
		}
		if _, ends := codexCompactionOf(line, line); ends || codexKept().Match(line) {
			stream.WriteString(`{"type":"` + codexRolloutEvent + `","line":` + string(line) + "}\n")
		}
	}
	collected := &codexEvents{}
	if err := eachLine(&stream, collected, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	if live.requests() != 7 || collected.Requests() != 7 {
		t.Errorf("counted %d live and %d at collection, want the 7 steps", live.requests(), collected.Requests())
	}
	if codexResponseLine([]byte(codexUsageLine("t1", 300, 40))) {
		t.Error("a record that names no response counted as one")
	}
}

// A SUB-AGENT'S OWN COMPACTION IS NO STEP EITHER, live and at the collection
// alike: a run of 0.180.0 (testdata/codex/0.180.0/steps, its measured.txt) made
// 25 requests, two of them one sub-agent's summaries, and took 23 steps.
//
// Mutation: count a sub-agent's summary live, or at the collection, and it goes red.
func TestACodexSubAgentsCompactionIsNoStep(t *testing.T) {
	t.Parallel()
	const session = "01a2ad7b-e9ec-7a91-a6fd-a88bc45e5bdb"
	var own *codexRolloutCount
	var stream bytes.Buffer
	live := 0
	for _, c := range []struct {
		name  string
		steps int
	}{{"main", 13}, {"compacting", 7}, {"plain", 3}} {
		raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.180.0", "steps", c.name+".rollout.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		count := &codexRolloutCount{}
		if own != nil {
			count.session = []byte(`"session_id":"` + session + `"`)
		}
		for line := range bytes.SplitSeq(bytes.TrimSpace(raw), []byte("\n")) {
			count.Line(line)
			if _, ends := codexCompactionOf(line, line); ends || codexKept().Match(line) {
				stream.WriteString(`{"type":"` + codexRolloutEvent + `","line":` + string(line) + "}\n")
			}
		}
		steps := count.responses.own
		if own == nil {
			own = count
		} else {
			steps = count.responses.spawnedUnder(own.responses.turns)
		}
		if steps != c.steps {
			t.Errorf("%s: %d steps live, want %d", c.name, steps, c.steps)
		}
		live += steps
	}
	collected := &codexEvents{}
	if err := eachLine(&stream, collected, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	if collected.Requests() != 23 || live != 23 {
		t.Errorf("counted %d live and %d at collection, want the 23 steps", live, collected.Requests())
	}
}

// codexResponseRecord is a rollout's token_usage_record of one response, n,
// made in turn by thread, under root where a sub-agent's ("" for the root
// thread's own), keys in the order given.
func codexResponseRecord(n int, thread, turn, root string) string {
	rootKey := ""
	if root != "" {
		rootKey = `,"root_turn_id":"` + root + `"`
	}
	return fmt.Sprintf(`{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":%d,"type":"token_usage_record",`+
		`"payload":{"thread_id":%q,"turn_id":%q,"session_id":"SESSION"%s,"response_id":"resp_%d",`+
		`"usage":{"input_tokens":10,"output_tokens":1},"turn_token_usage":{"input_tokens":%d,"output_tokens":1}}}`,
		n, thread, turn, rootKey, n, 10*n)
}

// A CODEX RUN COUNTS A SUB-AGENT'S RESPONSES ONLY UNDER ITS OWN TURNS, as it is
// charged their spend ([codexRollout.Usage]): a sub-agent's thread an earlier
// run spawned keeps that run's records in its rollout, which the script appends
// whole once the thread writes again, so they would join this run's count, and
// so its cap's verdict, and mark it cut where the bound drops them. Whichever
// order the lines come in.
//
// Mutation: count every sub-agent record, or one whose own turn comes after it,
// and the count is not 5; mark a lost earlier one, and the run's spend is cut.
func TestACodexRunCountsASubAgentsResponsesOnlyUnderItsOwnTurns(t *testing.T) {
	t.Parallel()
	own := []string{codexResponseRecord(1, "root", "t9", ""), codexResponseRecord(2, "root", "t9", "")}
	spawned := []string{codexResponseRecord(3, "sub", "s1", "t9"), codexResponseRecord(4, "sub", "s1", "t9"),
		codexResponseRecord(5, "sub2", "s2", "t9")}
	earlier := []string{codexResponseRecord(6, "sub", "s0", "t0"), codexResponseRecord(7, "sub", "s0", "t0")}
	for name, lines := range map[string][]string{
		"own lines first":         slices.Concat(own, earlier, spawned),
		"sub-agents' lines first": slices.Concat(spawned, earlier, own),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var stream bytes.Buffer
			for _, l := range lines {
				stream.WriteString(`{"type":"` + codexRolloutEvent + `","line":` + l + "}\n")
			}
			collected := &codexEvents{}
			if err := eachLine(&stream, collected, maxLineBytes); err != nil {
				t.Fatal(err)
			}
			if got := collected.Requests(); got != 5 {
				t.Errorf("counted %d requests, want the run's 2 and its sub-agents' 3 under its turn", got)
			}
		})
	}
	t.Run("an earlier run's line past the bound", func(t *testing.T) {
		t.Parallel()
		var stream bytes.Buffer
		for _, l := range slices.Concat(own, earlier) {
			stream.WriteString(`{"type":"` + codexRolloutEvent + `","line":` + l + "}\n")
		}
		collected := &codexEvents{readBound: len(own[0]) + len(own[1]) + 2}
		if err := eachLine(&stream, collected, maxLineBytes); err != nil {
			t.Fatal(err)
		}
		if gap, why := collected.spendGap(); gap != "" {
			t.Errorf("the run's spend is %s (%s) for an earlier run's lines the bound dropped", gap, why)
		}
	})
}

// A CODEX RUN KILLED BEFORE ITS SUB-AGENTS' COUNT IS UNKNOWN: a kill (the job's,
// its box's) ends the script before it adds the count of the run's sub-agents
// ([codexSubagentsEvent]), and Codex's own stream says nothing of a spawned
// thread, so a run that started one reads as one whose sub-agents' ends
// nobody read (measured on 0.171.0: killed with its child mid-request, no
// count line). With the count, it reads as that says.
//
// Mutation: read no count as none spawned, and the killed run is unmarked.
func TestACodexRunKilledBeforeItsSubAgentsCountIsUnknown(t *testing.T) {
	t.Parallel()
	stream := codexStream(t, "stream-mcp.jsonl")
	if res := decodeAll(&codexEvents{}, stream); res.SubagentGap != types.SubagentUnknown {
		t.Errorf("a run with a thread and no sub-agent count is marked %q, want unknown", res.SubagentGap)
	}
	counted := slices.Concat(stream, []byte(`{"type":"`+codexSubagentsEvent+`","spawned":1,"active":0,"undelivered":0}`+"\n"))
	if res := decodeAll(&codexEvents{}, counted); res.SubagentGap != "" {
		t.Errorf("a run whose count read its sub-agent delivered is marked %q, want none", res.SubagentGap)
	}
}

// A CODEX DELIVERY TURN THAT FAILED IS NAMED BEFORE A SUB-AGENT CUT AT WORK, which a
// stopped run expects: the failed turn's lost request raises either way.
//
// Mutation: name the cut first.
func TestACodexRunsFailedDeliveryIsNotHiddenByACut(t *testing.T) {
	t.Parallel()
	run := codexEvents{subagentsWorking: 1, furtherFailed: true}
	_, why := run.spendGap()
	signs := lostSignsOf(&run, recordMarks{unanswered: true})
	if cut := lostOn(CodexName, chargedOn(lostReleases[CodexName][0]), true, signs); cut != types.SpendWhySubagentCut {
		t.Fatalf("a sub-agent cut as it asked is named %q, want %q", cut, types.SpendWhySubagentCut)
	}
	res := chargedOn("")
	res.SpendGap, res.SpendGapWhy = types.SpendCut, why
	if got := lostShort(res, types.SpendWhySubagentCut).SpendGapWhy; got != types.SpendWhyDeliveryFailed {
		t.Errorf("with the delivery failed too, the run is marked %q, want %q", got, types.SpendWhyDeliveryFailed)
	}
}
