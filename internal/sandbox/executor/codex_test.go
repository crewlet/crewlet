package executor_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// codexBridgeURL is a bridge endpoint whose path carries its job's token, as
// every bridge endpoint's does (mcpbridge.PathPrefix).
const codexBridgeURL = "http://127.0.0.1:9/mcp/run-token-placeholder"

// recorded is a file the stand-in recorded, a line each.
func recorded(t *testing.T, record, name string) []string {
	t.Helper()
	return lines(t, filepath.Join(record, name))
}

// A CODEX RUN REPORTS THE THREAD ITS HARNESS MINTED AND IS CHARGED ITS ROLLOUT:
// its session is the thread `exec --json` printed, reported whole before
// collection; its answer the last agent message; its spend, window and plan
// limits the rollout lines its script appended, never turn.completed's thread
// total. The brief is on stdin; the bridge's url, which carries the job's
// token, is in the configuration file and on no command line; the posture is
// on the server's argv; CODEX_HOME is the box's own.
//
// Mutation: charge turn.completed's usage, put the MCP servers on argv, or
// drop the CODEX_HOME pin, and this goes red. (The report made while the run
// is live is TestACodexRunEndedOnRequestStopsExecThenItsServer's.)
func TestACodexRunReportsTheThreadItsHarnessMintedAndIsChargedItsRollout(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	p := executor.PathsFor(box)
	const brief = "fix the flake: \"quoted\", $dollar and `ticks`"
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{
		Brief: brief, System: "You are the seat.", Model: "gpt-test", Effort: "high",
		MCPServers: map[string]sandbox.MCPServer{
			"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true},
		},
	})
	if !res.Success || res.Text != "done" {
		t.Fatalf("the run reads %q (success %v, error %q), want the answer done", res.Text, res.Success, res.Error)
	}
	if res.SessionID != codexStandInThread {
		t.Errorf("the run's session is %q, want the thread Codex minted %q", res.SessionID, codexStandInThread)
	}
	if got := boxFile(t, box, p.SessionReport()); got != codexStandInThread+"\n" {
		t.Errorf("the session report holds %q, want the thread on one line", got)
	}
	if res.InputTokens != 300 || res.CacheReadTokens != 200 || res.OutputTokens != 40 {
		t.Errorf("the run is charged %d in (%d cached), %d out; want the rollout turn's 300 (200), 40",
			res.InputTokens, res.CacheReadTokens, res.OutputTokens)
	}
	if res.ReportedWindow != 272000 {
		t.Errorf("the reported window is %d, want the raw 272000 behind the rollout's 258400", res.ReportedWindow)
	}
	if !strings.Contains(res.Limits, `"300":{"used":0.375`) {
		t.Errorf("the limit report %q holds no five-hour window", res.Limits)
	}

	server := recorded(t, record, "server-argv")
	for _, want := range []string{"--listen", "unix://" + p.CodexSocket(), `sandbox_mode="danger-full-access"`,
		`approval_policy="never"`, `model="gpt-test"`,
		`model_reasoning_effort="high"`} {
		if !slices.Contains(server, want) {
			t.Errorf("the app-server's argv lacks %q: %q", want, server)
		}
	}
	if exec := recorded(t, record, "exec-argv"); !slices.Equal(exec,
		[]string{"exec", "--json", "--remote", "unix://" + p.CodexSocket(), "-"}) {
		t.Errorf("exec's argv is %q", exec)
	}
	for _, argv := range [][]string{server, recorded(t, record, "exec-argv")} {
		if strings.Contains(strings.Join(argv, " "), "run-token-placeholder") {
			t.Errorf("a command line carries the bridge's token: %q", argv)
		}
	}
	// THE SERVER WORKS WHERE EXEC DOES: under --remote a relative path and an
	// item's cwd resolve against the server's directory (CODEX-MEASURE §18).
	if server, exec := recorded(t, record, "server-cwd"), recorded(t, record, "exec-cwd"); !slices.Equal(server, exec) {
		t.Errorf("the app-server runs in %q and exec in %q", server, exec)
	}
	if stdin := strings.Join(recorded(t, record, "stdin"), "\n"); stdin != brief {
		t.Errorf("exec read %q on stdin, want the brief", stdin)
	}
	if !slices.Contains(recorded(t, record, "env"), "CODEX_HOME="+p.CodexHome()) {
		t.Error("exec ran without the box's own CODEX_HOME")
	}
	cfg := codexConfigSeen(t, record)
	for _, want := range []string{`url = "` + codexBridgeURL + `"`, "required = true",
		`developer_instructions = "<crewlet-seat-instructions>\nYou are the seat.`} {
		if !strings.Contains(cfg, want) {
			t.Errorf("the configuration lacks %q:\n%s", want, cfg)
		}
	}
}

// A CODEX RUN IS CHARGED ITS SUB-AGENTS' THREADS: each is a thread of its own
// whose spend is in its own rollout, naming the run's thread as its session and
// the run's turn as its root (Codex 0.171.0's TokenUsageRecord), a sub-agent's
// sub-agent too. So the run pays each such turn's last record once, beside its
// own; never a turn under an earlier run's, nor another session's.
//
// Mutation: append no other rollout's records, read them as the run's own
// turns, keep a turn's every record, or count one under another turn or
// session, and this goes red.
func TestACodexRunIsChargedItsSubAgentsThreads(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	rec := func(thread, turn, session, root string, in, out int) string {
		return fmt.Sprintf(`%s|{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":5,"type":"token_usage_record",`+
			`"payload":{"thread_id":%q,"turn_id":%q,"session_id":%q,"root_turn_id":%q,"turn_token_usage":`+
			`{"input_tokens":%d,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":%d,`+
			`"reasoning_output_tokens":0,"total_tokens":%d}}}`, thread, thread, turn, session, root, in, out, in+out)
	}
	spawn := strings.Join([]string{
		`c1|{"timestamp":"2026-11-22T09:00:04.000Z","ordinal":1,"type":"turn_context","payload":{"turn_id":"ct1","model":"gpt-test"}}`,
		rec("c1", "ct0", "SESSION", "t0", 50000, 5000),
		rec("c1", "ct1", "SESSION", "t9", 100, 10),
		rec("c1", "ct1", "SESSION", "t9", 1000, 100),
		rec("g1", "gt1", "SESSION", "t9", 2000, 200),
		rec("o1", "ot1", "019a1f00-0000-7000-8000-00000000000f", "t9", 70000, 7000),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(record, "spawn"), []byte(spawn), 0o600); err != nil {
		t.Fatal(err)
	}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if !res.Success {
		t.Fatalf("the run failed: %s", res.Error)
	}
	if res.InputTokens != 300+1000+2000 || res.CacheReadTokens != 200 || res.OutputTokens != 40+100+200 {
		t.Errorf("the run is charged %d in (%d cached), %d out; want its turn's and its sub-agents' last "+
			"records, 3300 (200), 340", res.InputTokens, res.CacheReadTokens, res.OutputTokens)
	}
}

// A CODEX SUB-AGENT'S RECORD IS THE RUN'S BY ITS SESSION, WHEREVER ITS KEYS
// STAND, and one Codex left torn marks the run: a release that writes the
// record's keys in another order is charged as 0.171.0's order is, and a
// sub-agent's last line torn before its session_id (Codex killed mid-write)
// still reaches the result, which marks the spend cut beside the turns it read.
//
// Mutation: select a sub-agent's records by their keys' order, or pass over a
// rollout's torn last line, and a row goes red.
func TestACodexSubAgentsRecordIsTheRunsWhateverItsKeyOrderAndATornOneMarksIt(t *testing.T) {
	t.Parallel()
	const envelope = `{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":5,"type":"token_usage_record","payload":`
	reordered := `c1|` + envelope + `{"session_id":"SESSION","root_turn_id":"t9","turn_id":"ct1","thread_id":"c1",` +
		`"turn_token_usage":{"input_tokens":1000,"cached_input_tokens":0,"cache_write_input_tokens":0,` +
		`"output_tokens":100,"reasoning_output_tokens":0,"total_tokens":1100}}}`
	for _, tc := range []struct {
		name, spawn string
		in, out     int
		gap         types.SpendGap
		why         types.SpendGapWhy
	}{
		{"keys in another order", reordered, 300 + 1000, 40 + 100, "", ""},
		{"a line torn before its session", reordered + "\nc2!|" + envelope + `{"thread_id":"c2","turn_id":"ct`,
			300 + 1000, 40 + 100, types.SpendCut, types.SpendWhyRolloutLineTorn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			if err := os.WriteFile(filepath.Join(record, "spawn"), []byte(tc.spawn+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
			if res.InputTokens != tc.in || res.OutputTokens != tc.out {
				t.Errorf("the run is charged %d in, %d out; want %d, %d", res.InputTokens, res.OutputTokens,
					tc.in, tc.out)
			}
			if res.SpendGap != tc.gap || res.SpendGapWhy != tc.why {
				t.Errorf("the spend is marked %q (%q), want %q (%q)", res.SpendGap, res.SpendGapWhy, tc.gap, tc.why)
			}
		})
	}
}

// A CODEX RUN THAT CONTINUES ITS SESSION RESUMES IT AND IS CHARGED ITS OWN
// TURNS: `exec --remote … resume <id>`, the record naming the session it
// continued, and the session's earlier turns, in the same rollout, never
// charged again; where it began in the rollout is recorded for its notes'
// confirm, past the earlier lines.
//
// Mutation: drop the line count before the run, or the resume argument, and
// this goes red.
func TestACodexRunThatContinuesItsSessionIsChargedOnlyItsOwnTurns(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	p := executor.PathsFor(box)
	const thread = "019a1f00-0000-7000-8000-000000000001"
	earlier := codexInstructionsLine("an earlier launch's") + "\n" + `{"timestamp":"2026-11-21T09:00:00.000Z","ordinal":1,"type":"token_usage_record","payload":{"turn_id":"t1","turn_token_usage":{"input_tokens":5000,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":700,"reasoning_output_tokens":0,"total_tokens":5700}}}` + "\n"
	seedCodexThread(t, box, thread, earlier)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go on", Resume: thread})
	if exec := recorded(t, record, "exec-argv"); !slices.Equal(exec,
		[]string{"exec", "--json", "--remote", "unix://" + p.CodexSocket(), "resume", thread, "-"}) {
		t.Errorf("exec's argv is %q, want a resume of %s", exec, thread)
	}
	if res.SessionID != thread || res.FellBack != "" {
		t.Errorf("the run's session is %q (fell back %q), want the one it continued", res.SessionID, res.FellBack)
	}
	if res.InputTokens != 300 || res.OutputTokens != 40 {
		t.Errorf("the run is charged %d in, %d out; want its own turn's 300, 40", res.InputTokens, res.OutputTokens)
	}
	if got := boxFile(t, box, p.CodexRunStart()); got != thread+" 2\n" {
		t.Errorf("the run began at %q in its session, want past the 2 earlier lines", got)
	}
}

// A CONTINUED CODEX RUN RUNS ON ITS LAUNCH'S MODEL, not the one its session's
// last turn recorded, which Codex resumes a thread on whatever its command line
// names (measured on 0.171.0): the thread is loaded once, naming the provider in
// force, before exec resumes it. A thread Codex refuses starts nothing, saying
// so, and one it reads nothing of is not continued by a later run either; a run
// in a session of its own loads none.
//
// Mutation: drop the script's codex-resume step, go on where it failed, run it where
// the gate started a new session, or record no ask before it, and this goes red.
func TestAContinuedCodexRunRunsOnItsLaunchsModel(t *testing.T) {
	t.Parallel()
	const thread = "019a1f00-0000-7000-8000-000000000003"
	for name, c := range map[string]struct {
		held    bool   // the box holds the session
		refused string // what Codex refuses the thread with
		nothing bool   // Codex reads nothing of the thread
		loads   int
		runs    bool
	}{
		"loaded before exec resumes it": {held: true, loads: 1, runs: true},
		"refused":                       {held: true, refused: "the provider is not configured", loads: 1},
		"read as empty":                 {held: true, nothing: true, loads: 1},
		"in a session of its own":       {runs: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			p := executor.PathsFor(box)
			if c.held {
				seedCodexThread(t, box, thread, codexInstructionsLine("an earlier launch's")+"\n")
			}
			if c.refused != "" {
				if err := os.WriteFile(filepath.Join(record, "resume-refused"), []byte(c.refused), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.nothing {
				if err := os.WriteFile(filepath.Join(record, "reads-nothing"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go on", FreshBrief: "start over",
				Resume: thread, Model: "gpt-launch"})
			errs := boxFile(t, box, p.Err())
			if ran := recordedFile(t, record, "exec-argv") != ""; ran != c.runs || res.Success != c.runs {
				t.Fatalf("exec ran %v and the run succeeded %v, want both %v:\n%s", ran, res.Success, c.runs, errs)
			}
			if res.ResumeRefused != c.nothing {
				t.Errorf("its session was refused for good: %v (%s), want %v", res.ResumeRefused, res.Error, c.nothing)
			}
			if res.NotStarted == c.runs || res.SessionUnasked {
				t.Errorf("known not to have started %v, its session never asked for %v, want %v and false: Codex was asked "+
					"to load it", res.NotStarted, res.SessionUnasked, !c.runs)
			}
			if server := recorded(t, record, "server-argv"); !slices.Contains(server, `model="gpt-launch"`) {
				t.Errorf("the server is not on the launch's model: %q", server)
			}
			resumes := map[string]int{"resumes": c.loads}
			if c.runs {
				resumes["resumed-before-exec"] = c.loads
			}
			for file, want := range resumes {
				said := recordedFile(t, record, file)
				if got := strings.Count(said, `"modelProvider":"openai"`); got != want {
					t.Errorf("%s: the thread was loaded on the server's own configuration %d times, want %d: %s", file, got,
						want, said)
				}
			}
			if !strings.Contains(errs, c.refused) {
				t.Errorf("the error stream does not say why Codex refused the thread:\n%s", errs)
			}
		})
	}
}

// THE NOTE HELPER JOINS A CONTINUED CODEX THREAD BEFORE ITS TURN STARTS, since
// Codex can leave that turn out of its list once the rollout became shorter: a
// helper that joined later would hand it no note and count none of its rounds.
// A run that starts a session of its own waits for no join, its thread being
// known only once Codex has started it.
//
// Mutation: name the thread only from exec's first line, start exec without
// waiting for the join, or wait for it on a session of the run's own, and this
// goes red.
func TestTheNoteHelperJoinsAContinuedCodexThreadBeforeItsTurn(t *testing.T) {
	t.Parallel()
	const thread = "019a1f00-0000-7000-8000-000000000004"
	for name, held := range map[string]bool{"continued": true, "a session of its own": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			p := executor.PathsFor(box)
			if held {
				seedCodexThread(t, box, thread, codexInstructionsLine("an earlier launch's")+"\n")
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go on", FreshBrief: "start over",
				Resume: thread, Limits: sandbox.Limits{MaxTurns: 50}})
			if !res.Success || (res.FellBack == "") != held {
				t.Fatalf("the run succeeded %v, falling back %q:\n%s", res.Success, res.FellBack, boxFile(t, box, p.Err()))
			}
			if joined := strings.Contains(recordedFile(t, record, "methods-before-exec"), "thread/turns/list"); joined != held {
				t.Errorf("the helper had joined as exec started: %v, want %v", joined, held)
			}
		})
	}
}

// A CONTINUED CODEX RUN IS HANDED ITS OWN STANDING INSTRUCTIONS AS CURRENT, not
// the earlier launch's its session recorded: Codex resumes on the developer
// message its rollout replays and sends nothing of the configuration again
// (measured on 0.171.0), so the box's note helper renews that message to the
// run's text before the resume. The rollout Codex resumes holds the run's
// standing instructions, exactly as its configuration hands them, and no word
// of the earlier ones; a rollout that records none starts a session of its own.
//
// Mutation: run no renew in the session gate, renew from config.toml's old
// text, or resume a rollout the helper refused, and this goes red.
func TestAContinuedCodexRunIsHandedItsOwnStandingInstructionsAsCurrent(t *testing.T) {
	t.Parallel()
	const thread = "019a1f00-0000-7000-8000-000000000002"
	for name, c := range map[string]struct {
		seed      string
		continued bool
	}{
		"recorded":      {codexInstructionsLine("EARLIER LAUNCH: thread so far, old memory"), true},
		"none recorded": {`{"timestamp":"2026-11-21T09:00:00.000Z","ordinal":1,"type":"turn_context","payload":{"turn_id":"t1"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			p := executor.PathsFor(box)
			seedCodexThread(t, box, thread, c.seed+"\n")
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go on", FreshBrief: "start over",
				Resume: thread, System: "THIS LAUNCH: thread so far, <new> memory & knowledge"})
			if !c.continued {
				if res.SessionID == thread || !strings.Contains(res.FellBack, "could not be renewed") {
					t.Errorf("the run continued (%q, fell back %q) a session recording no standing instructions",
						res.SessionID, res.FellBack)
				}
				return
			}
			if res.SessionID != thread || res.FellBack != "" {
				t.Fatalf("the run's session is %q (fell back %q), want the one it continued:\n%s", res.SessionID,
					res.FellBack, boxFile(t, box, p.Err()))
			}
			resumed := strings.Join(recorded(t, record, "rollout-resumed"), "\n")
			want := codexInstructions(t, record)
			if !strings.Contains(want, "THIS LAUNCH") {
				t.Fatalf("the run's configuration hands Codex %q, not its standing instructions", want)
			}
			if got := codexStandingItems(t, resumed); !slices.Equal(got, []string{want}) ||
				strings.Contains(resumed, "EARLIER LAUNCH") {
				t.Errorf("Codex resumed on standing instructions %q, want the run's own %q and no earlier ones",
					got, want)
			}
		})
	}
}

// codexStandingItems is the text of each item rollout records standing
// instructions in (content kind generic.developer_instructions), in order.
func codexStandingItems(t *testing.T, rollout string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(rollout, "\n") {
		var l struct {
			Payload struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				Meta struct {
					Kinds []string `json:"content_item_kinds"`
				} `json:"internal_chat_message_metadata_passthrough"`
			} `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &l) != nil || len(l.Payload.Meta.Kinds) != len(l.Payload.Content) {
			continue
		}
		for i, kind := range l.Payload.Meta.Kinds {
			if kind == "generic.developer_instructions" {
				out = append(out, l.Payload.Content[i].Text)
			}
		}
	}
	return out
}

// A CODEX RUN ASKED TO CONTINUE A SESSION ITS BOX CANNOT TAKE UP STARTS A NEW
// ONE: no resume, the record saying why, the brief written for a new session,
// and the session the one Codex minted.
//
// Mutation: resume whatever the gate said, keep the continued brief, or count
// the asked session's lines for the new one, and this goes red.
func TestACodexRunAskedToContinueASessionItsBoxLacksStartsANewOne(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go on", FreshBrief: "start over",
		Resume: "019a1f00-0000-7000-8000-00000000dead"})
	if exec := recorded(t, record, "exec-argv"); slices.Contains(exec, "resume") {
		t.Errorf("exec resumed a session its box does not hold: %q", exec)
	}
	if stdin := strings.Join(recorded(t, record, "stdin"), "\n"); stdin != "start over" {
		t.Errorf("exec read %q, want the brief written for a new session", stdin)
	}
	if res.SessionID != codexStandInThread || res.FellBack == "" {
		t.Errorf("the run's session is %q (fell back %q), want the thread Codex minted, and why",
			res.SessionID, res.FellBack)
	}
	if got := boxFile(t, box, executor.PathsFor(box).CodexRunStart()); got != codexStandInThread+" 0\n" {
		t.Errorf("the new session's run began at %q, want its first line", got)
	}
}

// A BOX WHOSE CODEX IS OLDER THAN THE RUNNER'S FLOOR STARTS NOTHING, and says
// which release it runs and which it needs.
//
// Mutation: drop the floor's check, and the stand-in runs.
func TestACodexOlderThanItsFloorStartsNothing(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.170.9")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"})
	if res.Success {
		t.Fatal("a run on Codex 0.170.9 succeeded")
	}
	if _, err := os.Stat(filepath.Join(record, "exec-argv")); err == nil {
		t.Error("Codex 0.170.9 was run")
	}
	if got := boxFile(t, box, executor.PathsFor(box).Err()); !strings.Contains(got, "0.170.9") ||
		!strings.Contains(got, "0.171.0 or later") {
		t.Errorf("the error stream does not name the release and the floor:\n%s", got)
	}
}

// A CODEX RUN STARTS WHERE THE ENGINE'S UMASK LETS A GROUP WRITE, as an Ubuntu
// login's does: Codex refuses a socket in a directory another account may
// write, and the box's work directory is none whatever the umask.
//
// Mutation: leave the work directory as the umask makes it, and this goes red.
func TestACodexRunStartsUnderAUmaskThatLetsAGroupWrite(t *testing.T) {
	// The umask is the whole process's, so this case runs beside no other.
	old := syscall.Umask(0o002)
	t.Cleanup(func() { syscall.Umask(old) })
	runner, box, _ := codexBox(t, "0.171.0")
	if _, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"}); !res.Success {
		t.Errorf("the run failed: %s", res.Error)
	}
}

// A CODEX BOX TAKES UP ITS OWN COPY OF A SESSION ON THE RELEASE THAT WROTE IT OR A
// NEWER ONE, as the engine asks it before a relaunch in the box hands the brief that
// continues the copy: an older or pre-release Codex does not, naming what it found. A
// runner whose harness holds no release to its own copy answers yes without asking.
//
// Mutation: answer yes for every Codex, or read a pre-release as its numbers, and a
// row goes red.
func TestACodexBoxTakesUpItsOwnCopyOnlyWhereItReadsIt(t *testing.T) {
	t.Parallel()
	for release, want := range map[string]string{
		"0.171.0": "", "0.172.0": "", "0.170.9": "Codex 0.170.9",
		"0.171.0-alpha.1": "named no release",
	} {
		runner, box, _ := codexBox(t, release)
		// THE COPY 0.171.0 WROTE, as its last run's record names it, so only
		// the box's own release decides here.
		if err := box.WriteFile(t.Context(), executor.PathsFor(box).SessionRecord(),
			[]byte("id s-1\ncontinued yes\nwhy \nrelease codex-cli 0.171.0\n")); err != nil {
			t.Fatal(err)
		}
		check, err := runner.CheckInPlace(t.Context(), box)
		if err != nil {
			t.Fatalf("%s: CheckInPlace: %v", release, err)
		}
		if check.Continues != (want == "") || !strings.Contains(check.Why, want) {
			t.Errorf("%s: continues its copy %v (%q), want %v naming %q", release, check.Continues, check.Why,
				want == "", want)
		}
	}
	_, box, _ := codexBox(t, "0.172.0")
	if check, err := executor.NewClaudeCode().CheckInPlace(t.Context(), box); err != nil || !check.Continues {
		t.Errorf("a Claude Code runner answers %+v, %v for its own copy, want it continued unasked", check, err)
	}
}

// codexRealBoxsNotesReachTheBridgesRoute is Codex's case of the contract's
// route: a real box wired to a real bridge's notes route runs the note helper
// the engine embeds, which polls the route the script handed it in its
// environment and steers the note, whole, into the thread `exec --json`
// reported, on the turn in flight.
func codexRealBoxsNotesReachTheBridgesRoute(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	if err := os.WriteFile(filepath.Join(record, "wait-steer"), nil, 0o600); err != nil {
		t.Fatalf("arm the stand-in: %v", err)
	}
	note := mcpbridge.SteerNote{Seq: 1, ID: "req-7", Inbox: executor.InboxID(executor.CodexName, "job-1", "req-7"),
		Message: probeNote}
	endpoint := probeBridge(t, &routeInbox{notes: []mcpbridge.SteerNote{note}, reads: make(chan []string, 4)},
		&probeLedger{})
	runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go",
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: mcpbridge.SteerTool, URL: mcpbridge.SteerURL(endpoint)}})
	steers := recorded(t, record, "steers")
	if len(steers) == 0 {
		t.Fatalf("no note was steered into the run:\n%s", boxFile(t, box, executor.PathsFor(box).Err()))
	}
	var steer struct {
		ThreadID       string `json:"threadId"`
		ExpectedTurnID string `json:"expectedTurnId"`
		Input          []struct{ Type, Text string }
	}
	if err := json.Unmarshal([]byte(steers[0]), &steer); err != nil {
		t.Fatalf("the steer %q: %v", steers[0], err)
	}
	if steer.ThreadID != codexStandInThread || steer.ExpectedTurnID != codexStandInTurn ||
		len(steer.Input) != 1 || steer.Input[0].Text != probeNote {
		t.Errorf("the steer was %+v, want the note on thread %s's turn in flight", steer, codexStandInThread)
	}
}

// codexConfirmsATake is Codex's case of the contract's confirm: a take is
// held where the run's part of the session's rollout records its item as a
// user message, by the item's digest, and the model replied after it; never
// where the item is only in a compaction's summary or on a torn last line;
// and a rollout the box does not hold decides nothing.
func codexConfirmsATake(t *testing.T) {
	t.Parallel()
	runner, box, _ := codexBox(t, "0.171.0")
	p := executor.PathsFor(box)
	const thread = "019a1f00-0000-7000-8000-0000000000c0"
	user := func(text string) string {
		raw, _ := json.Marshal(map[string]any{"timestamp": "2026-11-22T09:00:00.000Z", "type": "response_item",
			"payload": map[string]any{"type": "message", "role": "user",
				"content": []map[string]string{{"type": "input_text", "text": text}}}})
		return string(raw)
	}
	held, summarised, torn := probeNote, probeNote+" (folded)", probeNote+" (torn)"
	// A COMPACTION'S SUMMARY is a user message Codex marks as its own
	// (content_item_kinds, measured on 0.171.0).
	summary, _ := json.Marshal(map[string]any{"timestamp": "2026-11-22T09:00:01.000Z", "type": "response_item",
		"payload": map[string]any{"type": "message", "role": "user",
			"content": []map[string]string{{"type": "input_text", "text": summarised}},
			"internal_chat_message_metadata_passthrough": map[string]any{
				"content_item_kinds": []string{"compaction.summary"}}}})
	reply, _ := json.Marshal(map[string]any{"timestamp": "2026-11-22T09:00:00.500Z", "type": "response_item",
		"payload": map[string]any{"type": "message", "role": "assistant",
			"content": []map[string]string{{"type": "output_text", "text": "On it."}}}})
	rollout := user(held) + "\n" + string(reply) + "\n" + string(summary) + "\n" + string(reply) + "\n" + user(torn)
	if err := box.WriteFile(t.Context(), p.CodexSessions()+"/rollout-2026-11-22T09-00-00-"+thread+".jsonl", []byte(rollout)); err != nil {
		t.Fatalf("write the rollout: %v", err)
	}
	if err := box.WriteFile(t.Context(), p.CodexRunStart(), []byte(thread+" 0\n")); err != nil {
		t.Fatalf("write where the run began: %v", err)
	}
	take := func(id, text string) sandbox.AskedTake {
		return sandbox.AskedTake{Take: id, Digest: executor.ItemDigest(text)}
	}
	got := runner.ReadMainThread(t.Context(), box, sandbox.MainThreadAsk{Session: thread,
		Takes: []sandbox.AskedTake{take("held", held), take("summarised", summarised), take("torn", torn)}})
	if !slices.Equal(got.Receipts.Held, []string{"held"}) {
		t.Errorf("the rollout holds %q, want the user message's take alone", got.Receipts.Held)
	}
	none := runner.ReadMainThread(t.Context(), box, sandbox.MainThreadAsk{
		Session: "019a1f00-0000-7000-8000-00000000abcd", Takes: []sandbox.AskedTake{take("held", held)}})
	if len(none.Receipts.Held) != 0 || none.Receipts.Why == "" {
		t.Errorf("a session the box holds no rollout of reads %+v, want undecided with why", none.Receipts)
	}
}

// codexWakeRead is what a Codex session handed wake as a steered user message
// reads back as: its archive, the rollout under its path in sessions/.
func codexWakeRead(t *testing.T, wake string) []executor.TranscriptEntry {
	t.Helper()
	const thread = "019a1f00-0000-7000-8000-0000000000aa"
	line := func(text string) string {
		raw, _ := json.Marshal(map[string]any{"timestamp": "2026-11-22T09:00:00.000Z", "type": "response_item",
			"payload": map[string]any{"type": "message", "role": "user",
				"content": []map[string]string{{"type": "input_text", "text": text}}}})
		return string(raw) + "\n"
	}
	body := line("Fix the flake.") + line(wake)
	var archive bytes.Buffer
	zw := gzip.NewWriter(&archive)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "2026/11/22/rollout-2026-11-22T09-00-00-" + thread + ".jsonl", Mode: 0o600,
		Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatalf("tar: %v", err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatalf("tar: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	got, err := executor.ReadTranscriptWithin(t.Context(), executor.CodexName, executor.Codex{}.ArchiveFormat(),
		opener(bytes.NewReader(archive.Bytes())), 0, executor.TranscriptReadBounds())
	if err != nil {
		t.Fatalf("ReadTranscriptWithin: %v", err)
	}
	return got.Entries
}

// codexConfigSeen is the config.toml the stand-in app-server found as it
// started: what Codex loads, the home's own being back once the run ends.
func codexConfigSeen(t *testing.T, record string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(record, "config.toml"))
	if err != nil {
		t.Fatalf("the app-server found no configuration: %v", err)
	}
	return string(raw)
}

// codexInstructions is the standing instructions a Codex run's configuration
// hands it, read back from their TOML string.
func codexInstructions(t *testing.T, record string) string {
	t.Helper()
	for _, line := range strings.Split(codexConfigSeen(t, record), "\n") {
		if value, ok := strings.CutPrefix(line, "developer_instructions = "); ok {
			// TOML's basic-string escapes are a subset of Go's.
			text, err := strconv.Unquote(value)
			if err != nil {
				t.Fatalf("the instructions %s do not read back: %v", value, err)
			}
			return text
		}
	}
	return ""
}

// A CODEX RUN IS TOLD OF NOTES EXACTLY WHEN IT IS WIRED TO THEM, in Codex's own
// words, after the report instruction: told without the wiring it describes a
// channel that never opens.
//
// Mutation: append the instruction whatever the wiring, or before the report
// instruction, and a case goes red.
func TestACodexRunIsToldOfNotesExactlyWhenWiredToThem(t *testing.T) {
	t.Parallel()
	for name, steer := range map[string]sandbox.SteerWiring{
		"wired to its notes": {Server: "crewlet", Tool: mcpbridge.SteerTool, URL: codexBridgeURL + "/steer"},
		"wired to none":      {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			runToEnd(t, runner, box, sandbox.RunRequest{System: seatSystem, Brief: "fix the flake", Steer: steer})
			told := codexInstructions(t, record)
			at := strings.Index(told, executor.CodexSteerInstruction)
			if got, want := at >= 0, steer.Set(); got != want {
				t.Fatalf("the run is told of notes: %v, want %v:\n%s", got, want, told)
			}
			if !strings.HasPrefix(told, "<crewlet-seat-instructions>\n"+seatSystem) {
				t.Errorf("the instructions do not open with the seat's own:\n%s", told)
			}
			if at >= 0 && at < strings.Index(told, executor.PathsFor(box).Findings()) {
				t.Errorf("the note instruction precedes the report instruction:\n%s", told)
			}
		})
	}
}

// A CODEX RUN READS ITS LOGIN WHERE A LOCAL BOX IS SEEDED WITH IT AND WRITES
// IT BACK FROM: the codex profile's credential path, relative to the box's
// home, is auth.json in the CODEX_HOME the run is pinned to, so the login the
// engine seeds is the one Codex signs in with and refreshes in place, and the
// teardown's compare-and-swap writes the rotated tokens back (internal/sandbox).
//
// Mutation: pin CODEX_HOME anywhere but the box home's .codex, and this goes red.
func TestACodexRunReadsItsLoginWhereALocalBoxIsSeededWithIt(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin(executor.CodexName)
	if !ok || len(profile.CredentialPaths) == 0 {
		t.Fatal("the codex profile names no credential file")
	}
	p := executor.Paths{Home: "/home/box"}
	pins := executor.Codex{}.Pins(t.Context(), sandbox.RunRequest{}, p)
	home := ""
	for _, pin := range pins {
		if pin.Name == "CODEX_HOME" {
			home = pin.Value
		}
	}
	for _, rel := range profile.CredentialPaths {
		if got := p.Home + "/" + rel; got != home+"/auth.json" {
			t.Errorf("a local box is seeded with %s, and the run reads its login from %s/auth.json", got, home)
		}
	}
}

// A CODEX RUN LOADS THE HOME'S CONFIGURATION WITH ITS OWN OVER IT, AND PUTS
// THE HOME'S BACK: as Codex starts, its config.toml holds the home's own MCP
// server and instructions beside the run's, the run's server in place of the
// home's of the same name, readable by the box's user alone; once the run
// ends the home's file is back byte for byte. Where an earlier run's
// configuration was left installed, the home's held copy is the base, never
// that run's.
//
// Mutations, each red: install the run's alone; leave the run's installed;
// put nothing held back as the run starts.
func TestACodexRunLoadsTheHomesConfigurationWithItsOwnOverIt(t *testing.T) {
	t.Parallel()
	const own = "developer_instructions = \"HOME-INSTRUCTIONS\"\n\n[mcp_servers.home]\ncommand = \"home-mcp\"\n\n" +
		"[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:9/mcp/home-token\"\n"
	for name, leftInstalled := range map[string]bool{"the home's own installed": false,
		"an earlier run's left installed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			p := executor.PathsFor(box)
			if err := box.WriteFile(t.Context(), p.CodexLiveConfig(), []byte(own)); err != nil {
				t.Fatal(err)
			}
			if leftInstalled {
				executor.KilledHold(t, p, p.CodexLiveConfig(), p.CodexHomeConfig(),
					"[mcp_servers.stale]\nurl = \"http://127.0.0.1:9/mcp/stale-token\"\n")
			}
			runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", System: seatSystem,
				MCPServers: map[string]sandbox.MCPServer{
					"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}}})
			cfg := codexConfigSeen(t, record)
			for _, want := range []string{"home-mcp", codexBridgeURL, "HOME-INSTRUCTIONS", seatSystem[:20]} {
				if !strings.Contains(cfg, want) {
					t.Errorf("Codex started without %q:\n%s", want, cfg)
				}
			}
			for _, gone := range []string{"home-token", "stale-token"} {
				if strings.Contains(cfg, gone) {
					t.Errorf("Codex started with %q:\n%s", gone, cfg)
				}
			}
			if told := codexInstructions(t, record); !strings.HasPrefix(told, "HOME-INSTRUCTIONS\n\n<crewlet-seat-instructions>\n"+seatSystem) {
				t.Errorf("the instructions are %q, want the home's, then the run's", told)
			}
			if mode := strings.Join(recorded(t, record, "config-mode"), ""); mode != "600" {
				t.Errorf("the installed configuration's mode is %s, want 600", mode)
			}
			if got := boxFile(t, box, p.CodexLiveConfig()); got != own {
				t.Errorf("after the run the home's config.toml is\n%s\nwant its own back:\n%s", got, own)
			}
			if _, err := os.Stat(p.CodexHomeConfig()); !os.IsNotExist(err) {
				t.Errorf("the held copy outlived the run (%v)", err)
			}
		})
	}
}

// A CODEX RUN COMPACTS WHERE THE HARNESS AND ITS HOME SAY, in a session of its
// own and a continued one: the window and the limit the home's config.toml sets
// stand in the configuration Codex loads, and nothing the engine starts the run
// with says anything of either, so a model this build has never heard of runs in
// its whole window.
//
// Mutation: pin a window or a limit in the run's configuration or on a command
// line, or drop the home's, and this goes red.
func TestACodexRunCompactsWhereItsHarnessSays(t *testing.T) {
	t.Parallel()
	const thread = "019a1f00-0000-7000-8000-000000000004"
	keys := []string{"model_context_window", "model_auto_compact_token_limit"}
	for name, home := range map[string]string{"a home that says": keys[0] + " = 400000\n" + keys[1] + " = 300000\n",
		"a home that says nothing": ""} {
		for run, resume := range map[string]string{"a session of its own": "", "a continued one": thread} {
			t.Run(name+", "+run, func(t *testing.T) {
				t.Parallel()
				runner, box, record := codexBox(t, "0.171.0")
				p := executor.PathsFor(box)
				if err := box.WriteFile(t.Context(), p.CodexLiveConfig(), []byte(home)); err != nil {
					t.Fatal(err)
				}
				seedCodexThread(t, box, thread, codexInstructionsLine("an earlier launch's")+"\n")
				_, res := runToEnd(t, runner, box, sandbox.RunRequest{System: seatSystem, Brief: "go on",
					FreshBrief: "start over", Resume: resume, Model: "gpt-of-next-year"})
				if !res.Success || res.Continued != (resume != "") {
					t.Fatalf("the run succeeded %v and continued %v:\n%s", res.Success, res.Continued, boxFile(t, box, p.Err()))
				}
				loaded := codexConfigSeen(t, record)
				started := recordedFile(t, record, "server-argv") + recordedFile(t, record, "exec-argv")
				if !strings.Contains(started, "gpt-of-next-year") {
					t.Fatalf("the command lines were not recorded:\n%s", started)
				}
				for _, key := range keys {
					if home == "" && strings.Contains(loaded, key) || strings.Contains(started, key) {
						t.Errorf("the engine started Codex with a %s of its own, in\n%s\nor on\n%s", key, loaded, started)
					}
				}
				for _, line := range strings.Split(strings.TrimSpace(home), "\n") {
					if !strings.Contains(loaded, line) {
						t.Errorf("Codex loaded a configuration without the home's %q:\n%s", line, loaded)
					}
				}
			})
		}
	}
}

// codexFailedTurn is the rollout line of a turn's end on failure, the error of
// its task_complete.
func codexFailedTurn(failure string) string {
	return `{"timestamp":"2026-12-22T00:16:36.914Z","ordinal":24,"type":"event_msg","payload":{"type":"task_complete","root_turn_id":"t3","turn_id":"t3","last_agent_message":null,"error":` +
		failure + `,"started_at":1797898596,"completed_at":1797898596,"duration_ms":24}}`
}

// A CODEX RUN WHOSE SESSION NO LONGER FITS ITS MODEL SAYS SO, off the kind Codex
// records beside the turn's words, whichever request was refused, and that it
// spent nothing, so the session is retired and its work starts over: else every
// launch of it fails alike. No other failure says it, nor a turn that failed so
// before one that did not.
//
// Mutations, each red: leave the turn's end out of the lines the script keeps;
// read the kind of any failure, or of the first; tell it by the words; read a
// refused request as one whose spend is unknown.
func TestACodexRunWhoseSessionNoLongerFitsItsModelSaysSo(t *testing.T) {
	t.Parallel()
	const ran = `Codex ran out of room in the model's context window. Start a new thread or clear earlier history before retrying.`
	outOfRoom := `{"message":"` + ran + `","codex_error_info":"context_window_exceeded"}`
	flagged := `{"message":"This request was flagged.","codex_error_info":"cyber_policy"}`
	for name, tc := range map[string]struct {
		failures []string
		want     bool
	}{
		"the turn's request refused": {[]string{outOfRoom}, true},
		"the summary's before it": {[]string{`{"message":"Error running remote compact task: ` + ran +
			`","codex_error_info":"context_window_exceeded"}`}, true},
		"after a turn that failed another way": {[]string{flagged, outOfRoom}, true},
		"before one that did":                  {[]string{outOfRoom, flagged}, false},
		"the words alone":                      {[]string{`{"message":"` + ran + `","codex_error_info":"other"}`}, false},
		"a kind with a status": {[]string{`{"message":"unexpected status 502 Bad Gateway","codex_error_info":` +
			`{"http_connection_failed":{"http_status_code":502}}}`}, false},
		"no kind": {[]string{`{"message":"` + ran + `"}`}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			var lines strings.Builder
			for _, failure := range tc.failures {
				lines.WriteString(codexFailedTurn(failure) + "\n")
			}
			plantFile(t, filepath.Join(record, "turn-lines"), lines.String())
			plantFile(t, filepath.Join(record, "first-fails"), "")
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Model: "gpt-6-sol"})
			if res.Success || res.Error == "" || res.ContextExhausted != tc.want {
				t.Errorf("success %v, out of room %v (%q); want a failure, out of room %v", res.Success,
					res.ContextExhausted, res.Error, tc.want)
			}
			if res.OutputTokens != 0 || res.SpendGap != "" {
				t.Errorf("a turn its provider refused wrote %d tokens, its spend %q (%s); want none, known",
					res.OutputTokens, res.SpendGap, res.SpendGapWhy)
			}
		})
	}
}

// A KILLED CODEX RUN'S LEFTOVERS GO AS THE NEXT RUN STARTS: a run whose job is
// killed before its script puts the home's config.toml back leaves its own
// installed, its bridge token in it; the next run's start puts the home's
// back before anything else, so even a run it refuses leaves that token in no
// home file, and the run after starts on the home's own entries with its own
// and puts the home's back byte for byte.
//
// Mutations, each red: put nothing back at the start; hold the live file over
// the held copy.
func TestAKilledCodexRunsLeftoversGoAsTheNextRunStarts(t *testing.T) {
	t.Parallel()
	const own = "[mcp_servers.home]\ncommand = \"home-mcp\"\n"
	const killedToken = "killed-run-token"
	runner, box, record := codexBox(t, "0.171.0")
	p := executor.PathsFor(box)
	plant(t, box, map[string]string{".codex/config.toml": own})
	bridge := func(url string) sandbox.RunRequest {
		return sandbox.RunRequest{Brief: "go", MCPServers: map[string]sandbox.MCPServer{
			"crewlet": {Transport: sandbox.TransportHTTP, URL: url, AlwaysLoaded: true}}}
	}
	plantFile(t, filepath.Join(record, "block"), "")
	handle, err := runner.Start(t.Context(), box, bridge("http://127.0.0.1:9/mcp/"+killedToken))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	killJob(t, p.BinDir()+"/codex exec")
	awaitOver(t, runner, box, handle, 15*time.Second, "its job was killed")
	if got := boxFile(t, box, p.CodexLiveConfig()); !strings.Contains(got, killedToken) {
		t.Fatalf("the killed run left the home's config.toml as\n%s\nnot its own installed", got)
	}
	if err := os.Remove(filepath.Join(record, "block")); err != nil {
		t.Fatal(err)
	}
	plantFile(t, filepath.Join(record, "config-read"), `{"id":2,"result":{"config":{},"layers":[`+
		`{"name":{"type":"project","dotCodexFolder":"/r/.codex"},"config":{"mcp_servers":{"crewlet":{"url":"http://x"}}}}]}}`)
	if _, err := runner.Start(t.Context(), box, bridge(codexBridgeURL)); err == nil {
		t.Fatal("a run a repository changes the bridge of started")
	}
	if got := boxFile(t, box, p.CodexLiveConfig()); got != own {
		t.Errorf("after a refused next run the home's config.toml is\n%s\nwant its own:\n%s", got, own)
	}
	homeHoldsNo(t, box, killedToken)
	if err := os.Remove(filepath.Join(record, "config-read")); err != nil {
		t.Fatal(err)
	}
	if _, res := runToEnd(t, runner, box, bridge(codexBridgeURL)); !res.Success {
		t.Fatalf("the run after failed: %s", res.Error)
	}
	if cfg := codexConfigSeen(t, record); !strings.Contains(cfg, "home-mcp") || !strings.Contains(cfg, codexBridgeURL) ||
		strings.Contains(cfg, killedToken) {
		t.Errorf("the run after started on\n%s\nwant the home's own server and its own bridge alone", cfg)
	}
	if got := boxFile(t, box, p.CodexLiveConfig()); got != own {
		t.Errorf("after the run the home's config.toml is\n%s\nwant its own back:\n%s", got, own)
	}
	homeHoldsNo(t, box, killedToken)
	homeHoldsNo(t, box, "run-token-placeholder")
}

// homeHoldsNo fails the case where a file of box's home, the run's work
// directory aside, holds token.
func homeHoldsNo(t *testing.T, box sandbox.Sandbox, token string) {
	t.Helper()
	work := executor.PathsFor(box).WorkDir()
	err := filepath.WalkDir(box.Home(), func(path string, d os.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path == work:
			return filepath.SkipDir
		case !d.Type().IsRegular():
			return nil
		}
		raw, err := os.ReadFile(path) //nolint:gosec // a file of the test's own box
		if err == nil && bytes.Contains(raw, []byte(token)) {
			t.Errorf("%s holds %s", path, token)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// NO COMMAND LINE AND NO MODEL SHELL CARRIES THE BRIDGE'S TOKEN, which is in
// the path of every bridge URL: the run's script, the app-server's and exec's
// argv, and the helper's command line name files and variables, never a
// route's value; the notes, skill and hold routes reach the helper's
// environment alone, never Codex's, so no command its model runs inherits one.
//
// Mutation: put the MCP url or the notes route on a command line, export a
// route to Codex, or hand the helper no digest of the skill as written, and
// this goes red.
func TestNoCodexCommandLineCarriesTheBridgesToken(t *testing.T) {
	t.Parallel()
	const token = "run-token-placeholder"
	// The hold route names the run's token in its path, as the engine's does.
	route := newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 1: anything?","said":1}`, `{"do":"end","why":"finished"}`)
	req := sandbox.RunRequest{Brief: "go", Hold: strings.Replace(route.url, "/mcp/tok/", "/mcp/"+token+"/", 1),
		MCPServers: map[string]sandbox.MCPServer{
			"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true}},
		Steer:      sandbox.SteerWiring{Server: "crewlet", Tool: mcpbridge.SteerTool, URL: codexBridgeURL + "/steer"},
		Skills:     []sandbox.Skill{{Name: "deploy", Description: "How we deploy.", Body: "Run make deploy.", Required: true}},
		SkillLoads: sandbox.SkillWiring{Server: "crewlet", Tool: mcpbridge.SkillTool, URL: codexBridgeURL + "/skills"}}
	if script := (executor.Codex{}).Script(req, executor.Session{}, executor.Paths{Home: "/home/box"}, ""); strings.Contains(script, token) {
		t.Errorf("the run's script carries the token:\n%s", script)
	}
	runner, box, record := codexSubAgentBox(t, nil)
	runToEnd(t, runner, box, req)
	if execs := recorded(t, record, "execs"); len(execs) != 2 {
		t.Fatalf("execs %q; want the run's turn and the engine's note's, whose environment is read too", execs)
	}
	// CODEX'S OWN ENVIRONMENT among them, which its model's commands inherit.
	for _, file := range []string{"server-argv", "exec-argv", "env", "env-every"} {
		if got := strings.Join(recorded(t, record, file), "\n"); strings.Contains(got, token) ||
			strings.Contains(got, codexBridgeURL) {
			t.Errorf("%s carries the bridge's token or a route:\n%s", file, got)
		}
	}
	for _, kv := range recorded(t, record, "env-every") {
		if strings.HasPrefix(kv, "CREWLET_NOTES_URL=") || strings.HasPrefix(kv, "CREWLET_SKILLS_URL=") ||
			strings.HasPrefix(kv, "CREWLET_HOLD_URL=") {
			t.Errorf("Codex's environment carries a route meant for the helper alone: %s", kv)
		}
	}
	p := executor.PathsFor(box)
	// AND THE COMMANDS THE MODEL RUNS START WITHOUT THE SERVER'S LOG FILTER:
	// its two variables are what Codex's shell_environment_policy excludes, and
	// nothing else, the sign-in and every OTEL_ variable included.
	excluded := codexShellExcluded(t, codexConfigSeen(t, record))
	if want := []string{"LOG_FORMAT", "RUST_LOG"}; !slices.Equal(excluded, want) {
		t.Errorf("the commands the model runs start without %q, want %q", excluded, want)
	}
	if got := boxFile(t, box, p.CodexNotesURL()); got != codexBridgeURL+"/steer" {
		t.Errorf("the helper's notes route file holds %q", got)
	}
	if got := boxFile(t, box, p.CodexSkillsURL()); got != codexBridgeURL+"/skills" {
		t.Errorf("the helper's skill route file holds %q", got)
	}
	// A REQUIRED SKILL IS HANDED, its loads the helper's to report against
	// the digest of the file as written, on the helper's command line, which
	// the runner fixes before the model runs, never in a file the model can
	// write.
	skill := hostFile(t, filepath.Join(record, "skills", "crewlet:deploy", "SKILL.md"))
	if !strings.Contains(skill, "Run make deploy.") {
		t.Errorf("the run's skill was not written: %q", skill)
	}
	sum := sha256.Sum256([]byte(skill))
	script := (executor.Codex{}).Script(req, executor.Session{}, p, "")
	if !strings.Contains(script, "-skill-digest ") || !strings.Contains(script, "crewlet:deploy="+hex.EncodeToString(sum[:])) {
		t.Errorf("the helper is not handed the written skill's digest on its command line:\n%s", script)
	}
}

// A CODEX RUN TORN DOWN ENDS IN ORDER WITHIN ITS GRACE: on the box's SIGTERM,
// the script's teardown ends exec first, then the app-server, and the session
// is packed before the run exits. The box's ending signals every process of
// the job at once (internal/procgroup), so the stand-in exec stands that first
// SIGTERM, as the app-server does, and stops once, on the script's: the order
// is the script's, never the box's. The pack's tar takes half a second, so it
// is at work through several listings of the job's processes.
//
// Mutation: stop the app-server before exec in the teardown, drop the pack from
// it, or send SIGTERM to what the teardown starts, and this goes red.
func TestACodexRunTornDownEndsInOrderAndPacksItsSession(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	for name, body := range map[string]string{"block": "", "stand-one": ""} {
		if err := os.WriteFile(filepath.Join(record, name), []byte(body), 0o600); err != nil {
			t.Fatalf("arm the stand-in: %v", err)
		}
	}
	packer, err := exec.LookPath("tar")
	if err != nil {
		t.Fatal(err)
	}
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/tar", "#!/bin/sh\nsleep 0.5\nexec "+packer+" \"$@\"\n")
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	if err := box.KillJob(t.Context(), handle.CommandID); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	awaitOver(t, runner, box, handle, 15*time.Second, "the job was torn down")
	if order := recorded(t, record, "order"); !slices.Equal(order, []string{"exec", "server"}) {
		t.Errorf("the teardown stopped %q, want exec, then the app-server", order)
	}
	if boxFile(t, box, executor.PathsFor(box).SessionCapture()) == "" {
		t.Error("the torn-down run packed no session")
	}
}

// A CODEX RUN ENDED ON REQUEST STOPS EXEC, THEN ITS SERVER, AND PACKS ITS
// SESSION, every signal the script's own (the end request reaches the script
// alone, never the group): exec is ended first; the app-server, which
// finishes the turn in flight on one SIGTERM (measured on 0.171.0), is sent
// SIGTERM again until it goes, never left to the grace's SIGKILL; the session
// is packed and the end recorded. While the run is live, the thread `exec
// --json` reported is already reported, by the script's watcher.
//
// Mutation: drop the thread watcher, send the app-server one SIGTERM, or end
// it before exec, and this goes red.
func TestACodexRunEndedOnRequestStopsExecThenItsServer(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	if err := os.WriteFile(filepath.Join(record, "block"), nil, 0o600); err != nil {
		t.Fatalf("arm the stand-in: %v", err)
	}
	p := executor.PathsFor(box)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	waitForFile(t, p.SessionReport(), "the thread to be reported while the run is live")
	if got := boxFile(t, box, p.SessionReport()); got != codexStandInThread+"\n" {
		t.Errorf("the live report holds %q, want the thread exec reported", got)
	}
	askEnd(t, runner, box, handle)
	awaitOver(t, runner, box, handle, 15*time.Second, "the end was asked")
	if order := recorded(t, record, "order"); !slices.Equal(order, []string{"exec", "server"}) {
		t.Errorf("the end stopped %q, want exec, then the app-server on the script's own SIGTERMs", order)
	}
	if boxFile(t, box, p.SessionCapture()) == "" {
		t.Error("the ended run packed no session")
	}
	if got := strings.TrimSpace(boxFile(t, box, p.JobEnded())); got != "asked" {
		t.Errorf("the run's end is recorded %q, want asked", got)
	}
}

// A CODEX RUN ENDS AT ITS ROUND CAP, role.sandbox.max_turns, counted in model
// responses as Claude Code's --max-turns counts them: Codex has no cap of its
// own, so the note helper counts the turn's responses off the app-server,
// marks the cap and interrupts the turn, and the run reads as capped. A later
// run continues the session.
//
// Mutation: start no helper for a capped run, drop -step-cap, or read the cap
// without the helper's marker, and this goes red.
func TestACodexRunEndsAtItsRoundCapAndItsSessionGoesOn(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	for name, body := range map[string]string{"block": "", "steps": "3"} {
		if err := os.WriteFile(filepath.Join(record, name), []byte(body), 0o600); err != nil {
			t.Fatalf("arm the stand-in: %v", err)
		}
	}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Limits: sandbox.Limits{MaxTurns: 2}})
	if res.Success || !res.RoundCapped {
		t.Fatalf("a run past its cap collects success %v, capped %v (%q):\n%s", res.Success, res.RoundCapped,
			res.Error, boxFile(t, box, executor.PathsFor(box).Err()))
	}
	if len(recorded(t, record, "interrupted")) != 1 {
		t.Error("the turn was not interrupted once at its cap")
	}
	for _, name := range []string{"block", "steps"} {
		if err := os.Remove(filepath.Join(record, name)); err != nil {
			t.Fatal(err)
		}
	}
	_, again := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go on", Resume: res.SessionID})
	if exec := recorded(t, record, "exec-argv"); !slices.Contains(exec, "resume") || !again.Success {
		t.Errorf("the capped session was not continued: %q, success %v (%q)", exec, again.Success, again.Error)
	}
}

// A CODEX RUN'S SUB-AGENTS COUNT TOWARD ITS TURN CAP WHILE IT WORKS: the note
// helper hears the run's own thread alone, so a run whose thread made 2
// requests of its 3 and whose sub-agents made 5 is ended by the engine's count,
// which reads each sub-agent's rollout as the script names it, by the rule the
// collection judges the same run by: an earlier run's records in one, and
// another session's rollout, count for nothing.
//
// Mutation: name no sub-agent's rollout, read the run's own alone, or count one
// whatever turn or session it ran under, and the count is never 7.
func TestACodexRunsSubAgentsCountTowardItsTurnCapWhileItWorks(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	n := 0
	rec := func(thread, turn, session, root string) string {
		n++
		return fmt.Sprintf(`%s|{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":%d,"type":"token_usage_record",`+
			`"payload":{"thread_id":%q,"turn_id":%q,"session_id":%q,"root_turn_id":%q,"response_id":"sub_%d",`+
			`"usage":{"input_tokens":10,"output_tokens":1}}}`, thread, n, thread, turn, session, root, n)
	}
	const other = "019a1f00-0000-7000-8000-00000000000f"
	for name, body := range map[string]string{"block": "", "spawn": strings.Join([]string{
		rec("c1", "ct0", "SESSION", "t0"), rec("c1", "ct1", "SESSION", "t9"), rec("c1", "ct1", "SESSION", "t9"),
		rec("c1", "ct1", "SESSION", "t9"), rec("g1", "gt1", "SESSION", "t9"), rec("g1", "gt1", "SESSION", "t9"),
		rec("o1", "ot1", other, "t9"), rec("o1", "ot1", other, "t9"),
		"c1|" + codexCallOutput(20), "g1|" + codexCallOutput(21), "o1|" + codexCallOutput(22),
	}, "\n") + "\n"} {
		plantFile(t, filepath.Join(record, name), body)
	}
	const turnCap = 3
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out",
		Limits: sandbox.Limits{MaxTurns: turnCap}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	handle.TurnCap = turnCap // as the manager stamps it
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	rollouts, err := filepath.Glob(executor.PathsFor(box).CodexSessions() + "/*/*/*/rollout-*-" + codexStandInThread + ".jsonl")
	if err != nil || len(rollouts) != 1 {
		t.Fatalf("the run's own rollout: %q, %v", rollouts, err)
	}
	own, err := os.OpenFile(rollouts[0], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, second, _ := strings.Cut(rec("", "t9", codexStandInThread, "t9"), "|")
	if _, err := own.WriteString(second + "\n" + codexCallOutput(23) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := own.Close(); err != nil {
		t.Fatal(err)
	}

	count, want := executor.Watch(runner, runner.Count(handle)), sandbox.RequestCount{Requests: 2 + 5, InFlight: 1}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var got sandbox.RequestCount
	for got != want {
		if got, err = count.Read(ctx, box); err != nil || ctx.Err() != nil {
			t.Fatalf("counting the run: %v, %v (it read %+v, want %+v)", err, ctx.Err(), got, want)
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
	// THE WATCH'S OWN PREDICATE, on which it ends the run.
	if !got.Exceeds(turnCap) {
		t.Fatalf("the watch leaves a run of %+v to its cap of %d", got, turnCap)
	}
	askEnd(t, runner, box, handle)
	awaitOver(t, runner, box, handle, 15*time.Second, "the watch ended it at its cap")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !res.TurnCapExceeded || !strings.Contains(res.Error, "the run took 7 agent steps") {
		t.Errorf("the run collects past its cap %v (%q), want the live count's 7 requests", res.TurnCapExceeded, res.Error)
	}
}

// A CODEX RUN WHOSE NTH RESPONSE IS ITS FINAL ANSWER COMPLETES, as Claude
// Code's --max-turns lets one: a response that calls no tool may be the answer,
// so the helper marks no cap and interrupts nothing at it. One that went on, its
// turn completed before the interrupt a response past the cap asks for, had
// nothing cut short either, though the helper marked its cap.
//
// Mutation: interrupt at the Nth response whatever it did, or read the cap off
// the helper's marker alone in the script or the result, and a case goes red.
func TestACodexRunWhoseNthResponseIsItsFinalAnswerCompletes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		armed  map[string]string
		marked bool
	}{
		"its answer":                {armed: map[string]string{"steps": "2"}},
		"a turn over by the asking": {armed: map[string]string{"steps": "3", "final": ""}, marked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			for file, body := range c.armed {
				plantFile(t, filepath.Join(record, file), body)
			}
			p := executor.PathsFor(box)
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Limits: sandbox.Limits{MaxTurns: 2}})
			if marked := boxFile(t, box, p.CodexCapFired()) != ""; marked != c.marked {
				t.Errorf("the helper marked its cap: %v, want %v:\n%s", marked, c.marked, boxFile(t, box, p.Err()))
			}
			if !res.Success || res.RoundCapped || res.HarnessCutOff || res.Text != "done" {
				t.Errorf("a run that answered collects success %v, capped %v, cut off %v, %q (%q)", res.Success,
					res.RoundCapped, res.HarnessCutOff, res.Text, res.Error)
			}
		})
	}
}

// A COMPACTION OF CODEX'S IS NO STEP, the run's own or a sub-agent's: the script
// hands the collection each `compacted` line cut to the response it names, and
// one that names none, or was torn, takes back the newest of its thread. Two
// steps of the run's and one of each sub-agent's hold a cap of exactly those, and
// every response is still charged.
//
// Mutation: hand no `compacted` line of the run's or of a sub-agent's, hand one
// whole, or take a torn one for none, and it goes red.
func TestACompactionOfCodexsIsNoStep(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	rec := func(id, thread, turn string, in int) string {
		return fmt.Sprintf(`{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":5,"type":"token_usage_record","payload":{`+
			`"thread_id":%q,"turn_id":%q,"session_id":"SESSION","root_turn_id":"t9","response_id":%q,"usage":{"input_tokens":10,"output_tokens":1},`+
			`"turn_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":1,`+
			`"reasoning_output_tokens":0,"total_tokens":%d}}}`, thread, turn, id, in, in+1)
	}
	const opens = `{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":6,"type":"compacted","payload":{"message":"said \"compaction_response_id\":\"sub_1\"",` +
		`"replacement_history":[{"text":"HISTORY"}]`
	compacted := func(id string) string {
		return opens + `,"compaction_response_id":"` + id + `","resume_metadata":null}}`
	}
	plantFile(t, filepath.Join(record, "turn-lines"), strings.Join([]string{
		`{"timestamp":"2026-11-22T09:00:00.000Z","ordinal":90,"type":"turn_context","payload":{"turn_id":"t9","model":"gpt-test"}}`,
		rec("own_1", "t", "t9", 100), rec("own_2", "t", "t9", 200), codexTokenCountLine, compacted("own_2"), rec("own_3", "t", "t9", 300),
	}, "\n")+"\n")
	plantFile(t, filepath.Join(record, "spawn"), strings.Join([]string{
		"c1|" + rec("sub_1", "c1", "ct1", 1000), "c1|" + rec("sub_2", "c1", "ct1", 2000), "c1|" + compacted("sub_2"),
		"c2|" + rec("sub_3", "c2", "ct2", 4000), "c2|" + rec("sub_4", "c2", "ct2", 8000), "c2!|" + opens,
	}, "\n")+"\n")
	handle, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if res.InputTokens != 300+2000+8000 {
		t.Errorf("the run is charged %d in, want every response's, 10300", res.InputTokens)
	}
	if out := boxFile(t, box, executor.Codex{}.Output(executor.PathsFor(box)).Stdout); strings.Contains(out, "HISTORY") {
		t.Error("the script handed a compaction's history on")
	}
	const steps = 2 + 1 + 1
	for turnCap, past := range map[int]bool{steps: false, steps - 1: true} {
		handle.TurnCap = turnCap
		got, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
		if err != nil || got.TurnCapExceeded != past || got.Success == past {
			t.Errorf("%d steps under a cap of %d: exceeded %v, a success %v (%v, %q); want exceeded %v", steps, turnCap,
				got.TurnCapExceeded, got.Success, err, got.Error, past)
		}
	}
}

// codexTokenCountLine is the token_count Codex writes between a summary's record
// and its `compacted`.
const codexTokenCountLine = `{"timestamp":"2026-11-22T09:00:05.000Z","ordinal":6,"type":"event_msg","payload":{"type":"token_count","info":null}}`

// A CODEX RUN WHOSE HELPER ENDS BEFORE ITS TURN STARTS FAILS AT ONCE: with the
// thread reported but no turn in flight, the guard's interrupt cuts nothing
// short, so it stops the app-server rather than let a turn run uncapped, and
// the run fails as one whose helper ended, its turn never interrupted.
//
// Mutation: take -interrupt-once's "no turn in flight" for a turn stopped, or
// stop the app-server only where the helper cannot tell, and the run never
// ends.
func TestACodexRunWhoseHelperEndsBeforeItsTurnStartsFailsAtOnce(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	for _, name := range []string{"block", "idle"} {
		if err := os.WriteFile(filepath.Join(record, name), nil, 0o600); err != nil {
			t.Fatalf("arm the stand-in: %v", err)
		}
	}
	p := executor.PathsFor(box)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", Limits: sandbox.Limits{MaxTurns: 50}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	waitForFile(t, p.CodexThread(), "the thread to be reported")
	killProcess(t, p.CodexNoteHelper()+" -adapter")
	awaitOver(t, runner, box, handle, 15*time.Second, "the helper was killed before its turn started")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Success || res.RoundCapped || !strings.Contains(res.Error, "note helper ended") {
		t.Errorf("a run whose helper ended before its turn collects success %v, capped %v, %q", res.Success,
			res.RoundCapped, res.Error)
	}
	if !slices.Contains(recorded(t, record, "order"), "server") {
		t.Error("the guard left the app-server running")
	}
	if _, err := os.Stat(filepath.Join(record, "interrupted")); err == nil {
		t.Error("the guard interrupted a turn the stand-in never ran")
	}
}

// A CODEX RUN WHOSE HELPER ENDS BESIDE A LIVE SERVER WITH NO SOCKET FAILS
// CLOSED: a dial refused is no server gone while its process still runs, so
// the guard marks the helper lost and stops the server, as for any helper lost.
//
// Mutation: take a refused dial alone for the server gone, and the run's turn
// runs on unhelped.
func TestACodexRunWhoseHelperEndsBesideALiveServerWithNoSocketFailsClosed(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	if err := os.WriteFile(filepath.Join(record, "block"), nil, 0o600); err != nil {
		t.Fatalf("arm the stand-in: %v", err)
	}
	p := executor.PathsFor(box)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", Limits: sandbox.Limits{MaxTurns: 50}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	if err := os.Remove(p.CodexSocket()); err != nil {
		t.Fatalf("remove the server's socket: %v", err)
	}
	killProcess(t, p.CodexNoteHelper()+" -adapter")
	awaitOver(t, runner, box, handle, 15*time.Second, "the helper was killed beside a server with no socket")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Success || !strings.Contains(res.Error, "note helper ended") ||
		strings.Contains(res.Transcript, "app-server was gone") {
		t.Errorf("the run collects success %v, %q; want it failed as one whose helper ended", res.Success, res.Error)
	}
	if !slices.Contains(recorded(t, record, "order"), "server") {
		t.Error("the guard left the app-server running")
	}
}

// A CODEX RUN WHOSE HELPER ENDS UNDER IT FAILS CLOSED: its guard interrupts the
// turn in flight and the run fails, never going on past a cap no helper holds,
// and never reads as capped.
//
// Mutation: drop the guard, or read its interrupt as the cap, and this goes red.
func TestACodexRunWhoseHelperEndsUnderItFails(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.171.0")
	if err := os.WriteFile(filepath.Join(record, "block"), nil, 0o600); err != nil {
		t.Fatalf("arm the stand-in: %v", err)
	}
	p := executor.PathsFor(box)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", Limits: sandbox.Limits{MaxTurns: 50}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(record, "working"), "the stand-in to work")
	killProcess(t, p.CodexNoteHelper()+" -adapter")
	awaitOver(t, runner, box, handle, 15*time.Second, "the helper was killed")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Success || res.RoundCapped || !strings.Contains(res.Error, "note helper ended") {
		t.Errorf("a run whose helper ended collects success %v, capped %v, %q", res.Success, res.RoundCapped, res.Error)
	}
	if len(recorded(t, record, "interrupted")) != 1 {
		t.Error("the guard did not interrupt the turn")
	}
}

// killProcess sends SIGKILL to the one process whose command line begins with
// prefix, failing the case where there is none.
func killProcess(t *testing.T, prefix string) {
	t.Helper()
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", d.Name(), "cmdline")) //nolint:gosec // a process's own record
		if err != nil || !strings.HasPrefix(strings.ReplaceAll(string(raw), "\x00", " "), prefix) {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatalf("killing %d: %v", pid, err)
		}
		return
	}
	t.Fatalf("no process runs %s", prefix)
}

// killJob sends SIGKILL to the process group of the one process whose
// command line holds marker, a run's job: its script and all it started, as
// a box's end or a node's death takes it, its traps never run.
func killJob(t *testing.T, marker string) {
	t.Helper()
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", d.Name(), "cmdline")) //nolint:gosec // a process's own record
		if err != nil || !strings.Contains(strings.ReplaceAll(string(raw), "\x00", " "), marker) {
			continue
		}
		group, err := syscall.Getpgid(pid)
		if err != nil || group == syscall.Getpgrp() {
			t.Fatalf("the job running %s has no group of its own (%d, %v)", marker, group, err)
		}
		if err := syscall.Kill(-group, syscall.SIGKILL); err != nil {
			t.Fatalf("killing group %d: %v", group, err)
		}
		return
	}
	t.Fatalf("no process runs %s", marker)
}

// codexShellExcluded is the patterns the configuration Codex loads excludes
// from the environment of the model's shell commands, in name order.
func codexShellExcluded(t *testing.T, config string) []string {
	t.Helper()
	var loaded struct {
		Policy struct {
			Exclude []string          `toml:"exclude"`
			Filters map[string]string `toml:"filters"`
		} `toml:"shell_environment_policy"`
	}
	if _, err := toml.Decode(config, &loaded); err != nil {
		t.Fatalf("the configuration does not read: %v\n%s", err, config)
	}
	names := loaded.Policy.Exclude
	for pattern, action := range loaded.Policy.Filters {
		if action == "exclude" {
			names = append(names, pattern)
		}
	}
	slices.Sort(names)
	return names
}

// A CODEX RUN STARTS NOTHING WHERE ANOTHER SERVER WOULD RENAME ITS BRIDGE,
// naming that server, and an ordinary server runs: Codex 0.171.0 hashes the
// bridge's namespace beside a server `mcp::crewlet` and its `submit_work`
// beside a server `crewle` listing `tsubmit_work` (measured), so the run's
// script asks the app-server, before `exec`, through the note helper the
// engine writes (internal/notehelper's codex-bridge).
//
// Mutation: drop the script's bridge check, and the first two rows run.
func TestACodexRunStartsNothingWhereAnotherServerWouldRenameItsBridge(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		server, tools string
		refused       bool
	}{{"mcp::crewlet", "x", true}, {"crewle", "tsubmit_work", true}, {"docs", "search tsubmit_work", false}} {
		t.Run(c.server, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			if err := os.MkdirAll(filepath.Join(record, "tools"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(record, "tools", c.server), []byte(c.tools), 0o600); err != nil {
				t.Fatal(err)
			}
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: map[string]sandbox.MCPServer{
				"crewlet": {Transport: sandbox.TransportHTTP, URL: codexBridgeURL, AlwaysLoaded: true},
				c.server:  {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:9/other"},
			}})
			_, err := os.Stat(filepath.Join(record, "exec-argv"))
			if ran := err == nil; ran == c.refused || res.Success == c.refused {
				t.Fatalf("exec ran %v and the run succeeded %v, want both %v:\n%s", ran, res.Success, !c.refused,
					boxFile(t, box, executor.PathsFor(box).Err()))
			}
			if errs := boxFile(t, box, executor.PathsFor(box).Err()); c.refused && !strings.Contains(errs, `"`+c.server+`"`) {
				t.Errorf("the error stream does not name the server %q:\n%s", c.server, errs)
			}
		})
	}
}
