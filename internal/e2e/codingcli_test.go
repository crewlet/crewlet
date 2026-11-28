package e2e

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE EXECUTOR'S HARNESS: this test binary again, standing in for Claude Code
// inside a real box.
//
// The golden company's executor is a REAL claude-code entry in a REAL `direct`
// box under the REAL runner: argv, wrapper, done marker, stream and result file
// are the engine's. Only the `claude` on the box's PATH stands in ([codingShim]).
// It does what Claude Code does with that argv and nothing a test could get
// right while the engine was wrong: answers `--version` ([codingRelease]),
// dials the seat's bridge over a REAL MCP session and loops, each round asked
// of the scripted model as the host's harness asks ([modelRequest]), so one
// model serves both halves ([scriptedModel.callOnExecute]). It files its
// session ([codingSessionThread]) and plays hooks ([codingHooks]).

// harnessEnv makes a re-execution of this binary the stand-in harness
// rather than the suite, and its value is the address of the model that
// answers it — one variable for both, as [scriptedHarnessEnv] is.
//
// It reaches the child through the shim's own `env`, which bakes it in: the
// box hands its harness an environment of its own making, never the engine's.
const harnessEnv = "CREWLET_E2E_CODING_CLI"

// codingVersionFileEnv names a file, outside the box, whose content the
// stand-in answers `claude --version` with where the file exists: read each
// time it is asked, so a case can move the
// release between one box of a seat and the next, which role.sandbox.env, the
// same in every box, cannot. The file is [codingVersionFile], beside the
// shim, which bakes this variable in as it does [harnessEnv]: a launch asks a
// box's harness its release outside the run too (its check that the box
// continues a session it carries), in an environment role.sandbox.env never
// reaches.
const codingVersionFileEnv = "FAKE_AGENT_VERSION_FILE"

// What a case may vary about a run, read off the run's own environment —
// which is role.sandbox.env, the ONLY route an external value has into a box,
// so a run that honours one is also proof that block resolved and arrived.
const (
	// codingModeEnv picks what the run does: [codingModeWork] (the default),
	// [codingModeAsk] or [codingModeHeld].
	codingModeEnv = "FAKE_AGENT_MODE"
	// codingArgvEnv names a file, outside the box, the run records its
	// invocation in — its argv and the brief it read on stdin
	// ([codingInvocation]) — outside because the box is reclaimed when the
	// turn ends.
	codingArgvEnv = "FAKE_AGENT_ARGV"
	// codingReleaseEnv names a file a [codingModeHeld] or [codingModeBrowse]
	// run waits for.
	codingReleaseEnv = "FAKE_AGENT_RELEASE"
	// codingCancelEnv, set, has a released [codingModeHeld] run give its
	// batch's hook call up as Claude Code does past the hook's timeout
	// ([codingCancelTake]), so the note comes back at its finish.
	codingCancelEnv = "FAKE_AGENT_CANCEL_TAKE"
	// codingTokenEnv names a file, outside the box, a [codingModePush] run
	// keeps its git credential in, for the case to present once the run has
	// ended.
	codingTokenEnv = "FAKE_AGENT_TOKEN"
	// codingPushLogEnv names a file, outside the box, a [codingModePush] run
	// writes what its commands said and why its push failed to, for the case
	// to print beside a push it does not find: the run's own standard error
	// stays in its box, which is reclaimed when the turn ends.
	codingPushLogEnv = "FAKE_AGENT_PUSH_LOG"
)

// codingVersion is the release the stand-in reports by default: 2.1.310, the
// Claude Code the runner's fixtures were measured on, at or past the oldest a
// run wired to its notes starts on (executor's claudeNotesFloor).
const codingVersion = "2.1.310 (Claude Code)"

// The modes a run can be in.
const (
	// codingModeWork does the scripted work: the rounds the model answers.
	codingModeWork = "work"
	// codingModeAsk parks the run on a structured question through
	// `ask_and_wait` over the seat's bridge, is refused the submission it
	// tries after it, and ends without submitting:
	// its Stop hook still asks for notes, as Claude Code's does at the end of
	// every turn.
	codingModeAsk = "ask"
	// codingModeHeld runs until [codingReleaseEnv] exists, then submits its
	// work over the seat's bridge and ends reporting it finished — so a case
	// can hold a run open across what it is testing, a restart, without a
	// sleep that a loaded machine outlasts. Its one call is made AFTER the
	// release, on a session it opens then, because that is the call a real
	// harness makes after its engine restarted: the run outlives the process
	// that opened its bridge session, and its submission has to reach the
	// one that rebuilt it. It asks no model.
	codingModeHeld = "held"
	// codingModePush is [codingModeWork] that changes what it checks out:
	// once a `code_checkout` the model made is answered, it runs the
	// commands the answer gives, commits one file in the clone and pushes
	// its branch, by git alone, with the credential, the remote and the
	// identity its launch environment carries. It then waits for
	// [codingReleaseEnv], so a case reads the run's row while the run still
	// holds it, and carries on to the submission the model scripts.
	codingModePush = "push"
	// codingModeApproval calls a tool at Needs approval over the seat's
	// bridge ([heldToolName], the e2e binary's own stdio MCP server), is
	// told the call was held, is refused the submission it tries after it,
	// and ends without submitting, as a harness told to end its turn does.
	// The run carrying it on, told the call's answer, does the work.
	codingModeApproval = "approval"
	// codingModeBrowse drives the box's own browser through the server its
	// MCP config names, holds until [codingReleaseEnv] exists and asks the
	// seat's manager; the run carrying it on opens another page, holds again
	// and submits (codingbrowse_test.go). It asks no model.
	codingModeBrowse = "browse"
	// codingModeCutAsk is a run cut off after it asked
	// ([codingCutAsk]): it makes [codingCutCalls] calls over the seat's
	// bridge and files only the first [codingCutKept] of them, each its call
	// and its result, in its session, as a harness killed before it wrote the
	// rest never wrote them; asks a person as [codingModeAsk] does, without
	// filing that call either; submits nothing, plays no hook, and exits with
	// status 1. The collection parks the job on its question whatever its
	// exit, and the exit marks the session it keeps cut off, so the answer's
	// relaunch continues that session told only what it lacks, where a
	// reading of it says what it holds. The run carrying it on does the work.
	codingModeCutAsk = "cutask"
)

// codingCutCalls is how many calls a [codingModeCutAsk] run makes before it
// asks, and codingCutKept how many of them, from the first, its session holds.
const (
	codingCutCalls = 4
	codingCutKept  = 2
)

// codingCutQuery is what a [codingModeCutAsk] run's call i (from 1) asks
// `list_sessions` for: its own words, so a brief that tells a call names it
// and one that leaves it out does not, and no two calls read alike.
func codingCutQuery(i int) string {
	return fmt.Sprintf("the cut-off job's call %d of %d", i, codingCutCalls)
}

// codingQuestion is what a [codingModeAsk] run asks, and codingOptions the
// options it gives, the first recommended: a person answers it with a press.
const codingQuestion = "Which branch should I target?"

var codingOptions = []map[string]any{
	{"id": "main", "label": "Target main", "detail": "Release with the next tag."},
	{"id": "next", "label": "Target next", "detail": "Hold for the next minor."},
}

// codingHeldReport is what a [codingModeHeld] run reports once released, and
// codingHeldOutcome the outcome it submits.
const (
	codingHeldReport  = "Finished after the restart."
	codingHeldOutcome = "blocked"
)

// codingModel is the model the coder entry names ([codingEntry]), which a run
// is handed on its argv.
const codingModel = "claude-golden"

// codingTranscript is where a stand-in run keeps its session's transcript, as
// Claude Code keeps it: `<CLAUDE_CONFIG_DIR>/projects/<CLAUDE_CODE_PROJECT_DIR_NAME>/<session>.jsonl`,
// both of which the run's wrapper pins in every box — so a run started without
// them is one the engine started wrong, and says so.
func codingTranscript(session string) (string, error) {
	config, project := os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("CLAUDE_CODE_PROJECT_DIR_NAME")
	if config == "" || project == "" {
		return "", fmt.Errorf("the run was started without CLAUDE_CONFIG_DIR (%q) and "+
			"CLAUDE_CODE_PROJECT_DIR_NAME (%q), which its wrapper pins", config, project)
	}
	return filepath.Join(config, "projects", project, session+".jsonl"), nil
}

// codingMaxRounds bounds a run that names no --max-turns: a model that never
// stops calling tools is a fixture bug, and an unbounded loop would hold a box
// until the case times out with nothing said.
const codingMaxRounds = 16

// codingShim is the `claude` a setup step installs on a box's PATH: a script
// re-executing this binary as the stand-in, answering from the model at
// endpoint.
//
// THE SAME FORK-BOMB GUARD as [scriptedEntry]'s: a child that somehow lost
// [harnessEnv] falls through to the suite with a filter matching nothing.
// And GORACE, for the reason that entry sets it; and the file a case moves the
// release in ([codingVersionFileEnv]), versionFile.
func codingShim(endpoint, versionFile string) string {
	return fmt.Sprintf("#!/bin/sh\n"+
		"# The executor's harness: the e2e test binary, standing in for Claude\n"+
		"# Code. See internal/e2e/codingcli_test.go.\n"+
		"exec env %s=%s %s=%s %s=%s %s '-test.run=^$' \"$@\"\n",
		harnessEnv, shellword.Quote(endpoint), codingVersionFileEnv, shellword.Quote(versionFile),
		procgrouptest.GORACE, shellword.Quote(procgrouptest.StandInRaceOptions()),
		shellword.Quote(scriptedHarnessBinary))
}

// writeCodingShim writes [codingShim] for endpoint under dir and returns its
// path.
func writeCodingShim(dir, endpoint string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "claude")
	return path, os.WriteFile(path, []byte(codingShim(endpoint, codingVersionFile(path))), 0o755)
}

// codingVersionFile is the file the shim at shim answers `claude --version`
// from where it exists ([codingVersionFileEnv]): beside the shim, outside
// every box, and none until a case writes it.
func codingVersionFile(shim string) string {
	return filepath.Join(filepath.Dir(shim), "version")
}

// codingSandbox is the providers.sandbox block every company here runs its
// executors under: a `direct` box under boxes, whose one setup step installs
// the shim at shim as the box's `claude` — indented to sit under `providers:`.
//
// `direct` BECAUSE THE POINT IS THE ENGINE'S PROTOCOL: a container would make
// the suite need Docker, and the container argv and the path escape guards
// have their own tests in internal/sandbox.
//
// THE BOX'S BIN DIRECTORY IS ON THE RUN'S PATH: the wrapper prepends
// `$HOME/.crewlet/bin` to the login shell's PATH, so a harness a setup step copies
// there is the `claude` the run's command line names.
func codingSandbox(boxes, shim string) string {
	return fmt.Sprintf(`  sandbox:
    default_run_in: direct
    local:
      state_dir: %q
    setup:
      - name: coding-cli
        commands:
          - %q
        brief: The stand-in harness is installed.
`, boxes, `mkdir -p "$HOME/.crewlet/bin" && cp `+shellword.Quote(shim)+
		` "$HOME/.crewlet/bin/claude" && chmod +x "$HOME/.crewlet/bin/claude"`)
}

// codingEntry is the providers.llm entry, under key, every agent seat's
// executor launches on: Claude Code on [codingModel], keeping its homes under
// stateDir — indented to sit under `providers: llm:`.
//
// A VENDOR'S ENTRY WITH NOTHING OVERRIDDEN, because nothing of it runs on this
// host: a seat's chain names it after the scripted entry, so every phase on the host
// takes the scripted harness at the chain's head, and the executor's launch skips
// that member (its harness has no in-box runner) to take this one. What the entry
// decides is what the runner is handed — its harness, its model, its cell.
func codingEntry(key, stateDir string) string {
	return codingEntryOn(key, stateDir, codingModel)
}

// codingEntryOn is [codingEntry] on model.
func codingEntryOn(key, stateDir, model string) string {
	return fmt.Sprintf(`    %s:
      harness: claude-code
      model: %s
      state_dir: %q
`, key, model, stateDir)
}

// codingArgs is what the stand-in reads off the argv the runner wrote, and the
// brief it read on stdin.
type codingArgs struct {
	brief, systemFile, mcpConfig, settings string
	// plugins are the directories `--plugin-dir` names: the run's own
	// skills, as Claude Code is handed them ([codingSkills]).
	plugins []string
	// resume is the session `--resume` names: the asking run's own, which
	// a run carrying it on with the answer continues; session the one
	// `--session-id` names, which a run that starts one is started under.
	resume, session string
	// model is the model `--model` names, which the replies its session
	// files name ([codingSessionThread.use]).
	model    string
	maxTurns int
}

// codingInvocation is what a run records of how it was started
// ([codingArgvEnv]): its argv, and the brief it read on stdin.
type codingInvocation struct {
	Argv  []string `json:"argv"`
	Stdin string   `json:"stdin"`
}

// recordWhole writes raw to path so that the path names no file or the whole
// record, never a part of it: to a file of its own in the same directory
// first, renamed over the path once it is written and closed.
//
// A CASE WAITS FOR THE RECORD BY ITS PATH ([codingArgvEnv]: "the harness to
// start" polls for it to exist) and then decodes it ([codingNode.invocation]).
// os.WriteFile creates the path before it writes a byte, so a case that saw
// the path in between decoded an empty or a cut record, "unexpected end of
// JSON input", and failed a healthy run (crewlet/crewlet#681). A rename within
// one directory replaces the path in one step, so the existence the case waits
// on now means the record is complete. Kept readable by others, as the record
// always was.
func recordWhole(path string, raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// parseCodingArgs reads the flags Claude Code's runner passes, skipping every
// one this stand-in has no use for. `-p` takes no value: the prompt is read on
// stdin, which is where the runner puts the brief.
func parseCodingArgs(args []string) (codingArgs, error) {
	var out codingArgs
	value := func(i int) (string, error) {
		if i+1 >= len(args) {
			return "", fmt.Errorf("%s names no value", args[i])
		}
		return args[i+1], nil
	}
	for i := 0; i < len(args); i++ {
		var err error
		switch args[i] {
		case "--settings":
			out.settings, err = value(i)
		case "--append-system-prompt-file":
			out.systemFile, err = value(i)
		case "--mcp-config":
			out.mcpConfig, err = value(i)
		case "--plugin-dir":
			var dir string
			if dir, err = value(i); err == nil {
				out.plugins = append(out.plugins, dir)
			}
		case "--resume":
			out.resume, err = value(i)
		case "--session-id":
			out.session, err = value(i)
		case "--model":
			out.model, err = value(i)
		case "--max-turns":
			var raw string
			if raw, err = value(i); err == nil {
				out.maxTurns, err = strconv.Atoi(raw)
			}
		default:
			continue
		}
		if err != nil {
			return codingArgs{}, err
		}
		i++
	}
	return out, nil
}

// codingStream is the stream-json the stand-in prints: Claude Code's message
// shapes, one object a line, each naming the session the run works in.
type codingStream struct {
	out     io.Writer
	session string
}

func (s codingStream) line(v any) {
	raw, _ := json.Marshal(v)
	_, _ = fmt.Fprintf(s.out, "%s\n", raw)
}

func (s codingStream) init(tools []string) {
	s.line(map[string]any{"type": "system", "subtype": "init", "session_id": s.session,
		"tools": tools})
}

// toolUse is one call of the bridge's tool as Claude Code streams it: under
// the name it gives an MCP server's tool, `mcp__<server>__<tool>`.
func (s codingStream) toolUse(id, name string, input map[string]any) {
	s.toolUseOn(config.ToolServerName, id, name, input)
}

// toolUseOn is [codingStream.toolUse] for a tool of server, the box's own
// browser's among them.
func (s codingStream) toolUseOn(server, id, name string, input map[string]any) {
	s.line(map[string]any{"type": "assistant", "session_id": s.session,
		"message": map[string]any{"content": []map[string]any{{
			"type": "tool_use", "id": id,
			"name": "mcp__" + server + "__" + name, "input": input,
		}}}})
}

func (s codingStream) toolResult(id, text string, failed bool) {
	s.line(map[string]any{"type": "user", "session_id": s.session,
		"message": map[string]any{"content": []map[string]any{{
			"type": "tool_result", "tool_use_id": id, "content": text, "is_error": failed,
		}}}})
}

func (s codingStream) text(text string) {
	s.line(map[string]any{"type": "assistant", "session_id": s.session,
		"message": map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}})
}

// result is the stream's last line: how the run ended, its final text, how
// many turns its loop took and what every round billed.
func (s codingStream) result(subtype, text string, turns int, spent replyUsage) {
	s.line(map[string]any{
		"type": "result", "subtype": subtype, "is_error": false, "result": text,
		"session_id": s.session, "num_turns": turns,
		"usage": spent.claudeUsage(),
	})
}

// runHarness is the stand-in harness: it does what its mode says, prints
// its stream, and returns its exit status.
//
// A FAILURE IS THE HARNESS'S OWN, on stderr with a non-zero exit, which the runner
// reports as the run failing with that account — so the reason reaches the
// turn's record rather than a case timing out with nothing said.
func runHarness(endpoint string) int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, "harness: "+format+"\n", args...)
		return 1
	}
	args := os.Args[1:]
	// A VERSION PROBE IS ANSWERED AS CLAUDE CODE ANSWERS IT, and nothing else
	// happens: no brief read, no invocation recorded, no mode run. A run wired
	// to its notes asks `claude --version` before it starts the harness, to decide
	// its hooks and its system text (executor's claudeNotesGate); a
	// stand-in that ran the probe as a run held a held case's wait in the
	// probe rather than in the harness, answered nothing, and left the gate to its
	// fallback, so no case ran the branch a real release takes.
	if slices.Equal(slices.DeleteFunc(slices.Clone(args), func(arg string) bool {
		// The shim's own filter for the test framework ([codingShim]),
		// ahead of what the run's script passed.
		return strings.HasPrefix(arg, "-test.")
	}), []string{"--version"}) {
		fmt.Println(codingRelease())
		return 0
	}
	// THE PROMPT IS STDIN'S, as `-p` with no prompt reads it: the runner
	// points it at the brief's file, which ends.
	brief, err := io.ReadAll(os.Stdin)
	if err != nil {
		return fail("reading the brief on stdin: %v", err)
	}
	if path := os.Getenv(codingArgvEnv); path != "" {
		raw, _ := json.Marshal(codingInvocation{Argv: args, Stdin: string(brief)})
		if err := recordWhole(path, raw); err != nil {
			return fail("recording the invocation: %v", err)
		}
	}
	parsed, err := parseCodingArgs(args)
	if err != nil {
		return fail("reading the argv: %v", err)
	}
	parsed.brief = string(brief)
	hooks, err := readCodingHooks(parsed.settings)
	if err != nil {
		return fail("%v", err)
	}
	// THE SESSION THE RUN WORKS IN, as Claude Code takes it: the one it
	// resumes, or the one it was started under — and the runner names one
	// on every run, so a run started with neither is one it started wrong.
	session := cmp.Or(parsed.resume, parsed.session)
	if session == "" {
		return fail("the run was started with neither --resume nor --session-id")
	}
	transcript, err := codingTranscript(session)
	if err != nil {
		return fail("%v", err)
	}
	stream := codingStream{out: os.Stdout, session: session}
	thread := &codingSessionThread{path: transcript, session: session, release: codingRecordRelease(),
		at: time.Now().UTC()}
	// A RUN CARRYING ON AN ASKING RUN, its session resumed with the answer
	// as its prompt: whatever the mode, it does the work now, as Claude Code
	// resuming a conversation answers its next prompt. Asking again would be
	// a run that never reads the answer it asked for. The session it names
	// must be one whose transcript the box holds, as Claude Code's must: the
	// asking run's own, which it wrote where every run in a box files it.
	if parsed.resume != "" {
		if _, err := os.Stat(transcript); err != nil {
			return fail("No conversation found with session ID: %s (%v)", parsed.resume, err)
		}
		if err := thread.carryOn(); err != nil {
			return fail("carrying the session's transcript on: %v", err)
		}
		if os.Getenv(codingModeEnv) == codingModeBrowse {
			if err := browseCarryOn(context.Background(), parsed, hooks, thread, stream); err != nil {
				return fail("%v", err)
			}
			return 0
		}
		if err := codingWork(context.Background(), endpoint, parsed, hooks, thread, stream); err != nil {
			return fail("%v", err)
		}
		return 0
	}
	// A RUN THAT STARTS ITS SESSION FILES ITS TRANSCRIPT, as Claude Code does
	// from its first message: where a run carrying it on in this box looks
	// for it, and where the run's script packs it from once the run exits.
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		return fail("filing the session's transcript: %v", err)
	}
	if err := thread.brief(parsed.brief); err != nil {
		return fail("filing the session's transcript: %v", err)
	}
	switch mode := cmp.Or(os.Getenv(codingModeEnv), codingModeWork); mode {
	case codingModeWork, codingModePush:
	case codingModeHeld:
		// RUNS UNTIL THE TEST SAYS SO, rather than for a fixed time — see
		// [codingModeHeld]. The ceiling is a backstop against a case that
		// dies without releasing, not a timing assumption.
		release := os.Getenv(codingReleaseEnv)
		for deadline := time.Now().Add(2 * time.Minute); ; {
			if _, err := os.Stat(release); err == nil || release == "" {
				break
			}
			if time.Now().After(deadline) {
				return fail("held run never released (%s)", release)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := codingHeldSubmit(context.Background(), parsed, hooks, thread, stream); err != nil {
			return fail("%v", err)
		}
		stream.result("success", codingHeldReport, 1, replyUsage{})
		return 0
	case codingModeApproval:
		// A RUN CARRYING ON A HELD CALL is told what became of it, in its own
		// session or as a fresh run, and does the work.
		if strings.Contains(parsed.brief, heldAnswered) || strings.Contains(parsed.brief, heldReseeded) {
			if err := codingWork(context.Background(), endpoint, parsed, hooks, thread, stream); err != nil {
				return fail("%v", err)
			}
			return 0
		}
		if err := codingCallHeld(context.Background(), parsed, hooks, thread, stream); err != nil {
			return fail("%v", err)
		}
		stream.result("success", "waiting on a person's approval", 1, replyUsage{})
		return 0
	case codingModeBrowse:
		// A FRESH RUN CARRYING ON ONE THAT ASKED is told the question and the
		// answer in its brief, and carries on as a resumed one does.
		if strings.Contains(parsed.brief, codingQuestion) {
			if err := browseCarryOn(context.Background(), parsed, hooks, thread, stream); err != nil {
				return fail("%v", err)
			}
			return 0
		}
		if told, err := toldHowToAsk(parsed); err != nil || !told {
			return fail("the run was to ask a person, and its standing instructions "+
				"never say how (%s): %v", builtin.AskAndWaitTool, err)
		}
		if err := browseAsk(context.Background(), parsed, hooks, thread, stream); err != nil {
			return fail("%v", err)
		}
		stream.result("success", "blocked on a question", 1, replyUsage{})
		return 0
	case codingModeAsk:
		// A FRESH RUN CARRYING ON ONE THAT ASKED is told the question and
		// the answer in its brief, and does not ask again: it does the work,
		// as a real harness told what it was about to ask would.
		if strings.Contains(parsed.brief, codingQuestion) {
			if err := codingWork(context.Background(), endpoint, parsed, hooks, thread, stream); err != nil {
				return fail("%v", err)
			}
			return 0
		}
		// ONLY AS THE RUN WAS TOLD TO. A real harness parks on a question only
		// because its standing instructions say how, so a stand-in that
		// asked whatever it was told would pass a launch that never told it.
		if told, err := toldHowToAsk(parsed); err != nil || !told {
			return fail("the run was to ask a person, and its standing instructions "+
				"never say how (%s): %v", builtin.AskAndWaitTool, err)
		}
		// THE SEAT'S OWN TOOL, over the run's bridge: what it records on the
		// run's row is what the collection parks on, so a question asked any
		// other way would test a protocol the engine does not speak.
		if err := codingAsk(context.Background(), parsed, hooks, thread, stream); err != nil {
			return fail("%v", err)
		}
		stream.result("success", "blocked on a question", 1, replyUsage{})
		return 0
	case codingModeCutAsk:
		// A FRESH RUN CARRYING ON ONE THAT ASKED does the work, as
		// [codingModeAsk]'s does; a case expecting the cut-off session
		// continued says so of the argv.
		if strings.Contains(parsed.brief, codingQuestion) {
			if err := codingWork(context.Background(), endpoint, parsed, hooks, thread, stream); err != nil {
				return fail("%v", err)
			}
			return 0
		}
		if told, err := toldHowToAsk(parsed); err != nil || !told {
			return fail("the run was to ask a person, and its standing instructions "+
				"never say how (%s): %v", builtin.AskAndWaitTool, err)
		}
		if err := codingCutAsk(context.Background(), parsed, hooks, thread, stream); err != nil {
			return fail("%v", err)
		}
		// NO RESULT LINE AND A FAILING EXIT, as a harness killed mid-stream
		// leaves its run.
		return fail("cut off after asking, its session holding %d of the %d calls it made before",
			codingCutKept, codingCutCalls)
	default:
		// A MODE THIS STAND-IN DOES NOT KNOW SAYS SO. Falling through would
		// run the default and pass a case for the wrong reason.
		return fail("unknown %s %q", codingModeEnv, mode)
	}
	if err := codingWork(context.Background(), endpoint, parsed, hooks, thread, stream); err != nil {
		return fail("%v", err)
	}
	return 0
}

// listBridge lists the bridge's tools as a real harness does at its startup,
// before anything else: the word a run's collection reads that its harness
// connected its bridge, without which the run is no success.
func listBridge(ctx context.Context, session *mcp.ClientSession) error {
	if _, err := session.ListTools(ctx, nil); err != nil {
		return fmt.Errorf("listing the bridge's tools: %w", err)
	}
	return nil
}

// codingWork is a [codingModeWork] run: the rounds the scripted model answers,
// each call made over the seat's bridge, and the run's hooks played at its
// boundaries — a note one hands back after a batch rides the model's next
// request, and one handed back at the finish continues the turn with it.
func codingWork(ctx context.Context, endpoint string, args codingArgs, hooks codingHooks,
	thread *codingSessionThread, stream codingStream) error {
	system := ""
	if args.systemFile != "" {
		raw, err := os.ReadFile(args.systemFile)
		if err != nil {
			return fmt.Errorf("reading the system prompt: %w", err)
		}
		system = string(raw)
	}
	bridge, err := bridgeURL(args.mcpConfig)
	if err != nil {
		return err
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: bridge, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return fmt.Errorf("connecting to the bridge at %s: %w", bridge, err)
	}
	defer func() { _ = session.Close() }()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		return fmt.Errorf("listing the bridge's tools: %w", err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	stream.init(names)

	rounds := args.maxTurns
	if rounds <= 0 {
		rounds = codingMaxRounds
	}
	// THE REQUEST THE SCRIPTED HARNESS ON THE HOST POSTS, so the one script
	// answers both: the brief as the prompt, the bridge's tools by the
	// server's own names, and every earlier round of this run.
	skills, err := codingSkills(args.plugins)
	if err != nil {
		return err
	}
	req := modelRequest{System: system, Channel: channelAppend, Prompt: args.brief, Tools: names,
		Skills: skills}
	var spent replyUsage
	// finish plays the run's Stop hooks with its last word said: a note one
	// hands back continues the turn, as Claude Code continues it, and
	// nothing ends it on that word.
	finish := func(round int, last string) (bool, error) {
		note, err := hooks.play(ctx, session, codingEventFinish, thread, stream)
		if err != nil || note == "" {
			if err == nil {
				stream.result("success", last, round+1, spent)
			}
			return true, err
		}
		req.Run = append(req.Run, exchange{Reply: modelReply{Text: last}, Notes: []string{note}})
		return false, nil
	}
	for round := range rounds {
		reply, err := askModel(endpoint, req)
		if err != nil {
			return err
		}
		spent = spent.plus(reply.Usage)
		if len(reply.Calls) == 0 {
			stream.text(reply.Text)
			if done, err := finish(round, reply.Text); done || err != nil {
				return err
			}
			continue
		}
		ex := exchange{Reply: reply}
		report := ""
		for _, call := range reply.Calls {
			id := claudeID("toolu_")
			input := orEmptyArgs(call.Args)
			stream.toolUse(id, call.Name, input)
			out, failed, err := callOverBridge(ctx, hooks, thread, session, config.ToolServerName, id,
				call.Name, input)
			if err != nil {
				return err
			}
			stream.toolResult(id, out, failed)
			ex.Results = append(ex.Results, callResult{Name: call.Name, Content: out, Failed: failed})
			if call.Name == builtin.CodeCheckoutTool && os.Getenv(codingModeEnv) == codingModePush {
				if err := pushThroughCheckout(ctx, out, failed); err != nil {
					return err
				}
			}
			if call.Name == runner.SubmitWorkTool && !failed {
				// THE RUN'S LAST WORD is what it submitted, as a harness
				// that finished by reporting ends on its report.
				report, _ = input["summary"].(string)
				report = cmp.Or(report, "Submitted the work.")
			}
		}
		// THE BATCH HAS ITS RESULTS: a note handed back now rides the
		// model's next request, after them.
		note, err := hooks.play(ctx, session, codingEventToolBatch, thread, stream)
		if err != nil {
			return err
		}
		if note != "" {
			ex.Notes = append(ex.Notes, note)
		}
		req.Run = append(req.Run, ex)
		if report != "" {
			stream.text(report)
			if done, err := finish(round, report); done || err != nil {
				return err
			}
		}
	}
	stream.result("error_max_turns", "", rounds, spent)
	return nil
}

// pushThroughCheckout is a [codingModePush] run acting on a checkout's answer
// as an agent does: the commands it gives, run in the run's working
// directory, then one commit in the clone they made and a push of the branch
// it is on. The credential is kept outside the box first ([codingTokenEnv]).
// Every command's output goes to stderr, and to [codingPushLogEnv]'s file
// with the failure itself: stdout is the run's stream. A refused checkout
// (refused) is only said there: the run carries on to what the model does
// next, as a harness handed a refusal does.
func pushThroughCheckout(ctx context.Context, answer string, refused bool) error {
	stderr := io.Writer(os.Stderr)
	if path := os.Getenv(codingPushLogEnv); path != "" {
		kept, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return fmt.Errorf("opening the push's log: %w", err)
		}
		defer kept.Close()
		stderr = io.MultiWriter(os.Stderr, kept)
	}
	if refused {
		fmt.Fprintf(stderr, "harness: code_checkout was refused, so nothing was pushed:\n%s\n", answer)
		return nil
	}
	err := pushThrough(ctx, answer, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "harness: the push failed: %v\n", err)
	}
	return err
}

// pushThrough is [pushThroughCheckout]'s work, every command's output to
// stderr.
func pushThrough(ctx context.Context, answer string, stderr io.Writer) error {
	_, fenced, ok := strings.Cut(answer, "```sh\n")
	script, _, closed := strings.Cut(fenced, "```")
	if !ok || !closed {
		return fmt.Errorf("the checkout's answer gives no commands to run:\n%s", answer)
	}
	if path := os.Getenv(codingTokenEnv); path != "" {
		token, err := os.ReadFile(os.Getenv(sandbox.GitAccessFileVar))
		if err != nil || len(token) == 0 {
			return fmt.Errorf("reading the run's git token from the file its environment names: %q, %w", token, err)
		}
		// THE TOKEN IS IN NO VARIABLE of the run: its file alone holds it.
		for _, kv := range os.Environ() {
			if name, value, _ := strings.Cut(kv, "="); strings.Contains(value, string(token)) {
				return fmt.Errorf("the run's variable %s holds its git token, which only its file holds", name)
			}
		}
		if err := os.WriteFile(path, token, 0o600); err != nil {
			return fmt.Errorf("keeping the run's git token: %w", err)
		}
	}
	run := func(dir, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = dir, stderr, stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %s in %s: %w", name, strings.Join(args, " "), cmp.Or(dir, "."), err)
		}
		return nil
	}
	if err := run("", "sh", "-e", "-c", script); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join("web", "FIX.md"), []byte("the fix\n"), 0o644); err != nil {
		return fmt.Errorf("changing the checkout of web: %w", err)
	}
	for _, step := range [][]string{{"add", "FIX.md"}, {"commit", "-q", "-m", "Fix the failing test"},
		{"push", "-q", "origin", "HEAD"}} {
		if err := run("web", "git", step...); err != nil {
			return err
		}
	}
	// SAID, so a case that finds no push tells a push git accepted from one
	// never made.
	fmt.Fprintln(stderr, "harness: git pushed web")
	// HELD UNTIL THE CASE HAS READ THE ROW: the run's grants leave with it.
	release := os.Getenv(codingReleaseEnv)
	for deadline := time.Now().Add(2 * time.Minute); release != ""; {
		if _, err := os.Stat(release); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pushed run never released (%s)", release)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// The hook events the stand-in plays, as Claude Code names them.
const (
	codingEventToolCall  = "PreToolUse"
	codingEventToolBatch = "PostToolBatch"
	codingEventFinish    = "Stop"
)

// codingHooks is a run's own hooks, by event, read off the settings file its
// `--settings` names — none for a file that holds none.
type codingHooks map[string][]codingHook

// codingHook is one hook of the settings file: a call of a bridge tool, or,
// before a call ([codingEventToolCall]), a command (the bridge's guard).
type codingHook struct {
	Type    string            `json:"type"`
	Server  string            `json:"server"`
	Tool    string            `json:"tool"`
	Input   map[string]string `json:"input"`
	Command string            `json:"command"`
	Timeout int               `json:"timeout"`
	// matcher is its entry's, which picks the calls a command hook runs on.
	matcher string
}

// readCodingHooks reads the hooks of the settings file at path, refusing a run
// started with none or with one that leaves its box's retention sweep on —
// every Claude Code run is handed the settings that hold it off, since the
// sweep would delete what the engine carries — and a file holding hooks that
// does not switch them on or holds one this stand-in cannot play, so a run
// handed one fails saying so rather than playing nothing. A file with no hooks
// plays none: the settings every run has, which a run wired to no notes, or on
// a release that cannot read them, is started with.
func readCodingHooks(path string) (codingHooks, error) {
	if path == "" {
		return nil, errors.New("the run was started without --settings, so its box's harness " +
			"would sweep the session it carries")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the settings file: %w", err)
	}
	var doc struct {
		CleanupPeriodDays *int  `json:"cleanupPeriodDays"`
		DisableAllHooks   *bool `json:"disableAllHooks"`
		Hooks             map[string][]struct {
			Matcher string       `json:"matcher"`
			Hooks   []codingHook `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("reading the settings file: %w", err)
	}
	if doc.CleanupPeriodDays == nil {
		return nil, fmt.Errorf("the settings file sets no cleanupPeriodDays, so the box's harness "+
			"would sweep the session it carries at its default of thirty days: %s", raw)
	}
	if len(doc.Hooks) == 0 {
		return nil, nil
	}
	if doc.DisableAllHooks != nil {
		return nil, fmt.Errorf("the settings file sets disableAllHooks, which overrules the home's and the "+
			"repository's own: %s", raw)
	}
	out := codingHooks{}
	for event, matchers := range doc.Hooks {
		for _, matcher := range matchers {
			for _, hook := range matcher.Hooks {
				if event == codingEventToolCall {
					if hook.Type != "command" || hook.Command == "" || hook.Timeout <= 0 {
						return nil, fmt.Errorf("a %s hook of type %s, and the stand-in plays only "+
							"a command with a timeout there: %s", event, hook.Type, raw)
					}
					if _, err := regexp.Compile(matcher.Matcher); err != nil {
						return nil, fmt.Errorf("a %s matcher that is no expression: %w", event, err)
					}
					hook.matcher = matcher.Matcher
				} else if hook.Type != "mcp_tool" || hook.Server != config.ToolServerName {
					return nil, fmt.Errorf("a %s hook calls %s on server %q, and the run's only "+
						"server is the bridge, %q", event, hook.Type, hook.Server, config.ToolServerName)
				}
				out[event] = append(out[event], hook)
			}
		}
	}
	return out, nil
}

// codingToolCallInput is a [codingEventToolCall] hook's input as Claude Code
// 2.1.330 writes it (executor's guardHookInput, measured): compact, these
// keys in this order, `mcp_server` last, on the main thread. The newest
// release's alone: the stand-in plays no older one's.
type codingToolCallInput struct {
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path"`
	Cwd            string          `json:"cwd"`
	PermissionMode string          `json:"permission_mode"`
	HookEventName  string          `json:"hook_event_name"`
	ToolName       string          `json:"tool_name"`
	ToolInput      map[string]any  `json:"tool_input"`
	ToolUseID      string          `json:"tool_use_id"`
	MCPServer      codingMCPServer `json:"mcp_server"`
}

// codingMCPServer is the server that serves a call, as a hook is told it: the
// run's own `--mcp-config` server is source `dynamic`.
type codingMCPServer struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

// allow plays the run's [codingEventToolCall] hooks before a call of tool on
// server, as Claude Code does: each whose matcher takes `mcp__<server>__<tool>`
// runs under sh, its input on stdin, within its timeout. A hook that denies
// the call or stops the loop, or fails, is the run's failure in its words,
// the call never made, so a guard that refused the bridge's own server fails
// the case rather than passing unplayed.
func (h codingHooks) allow(ctx context.Context, thread *codingSessionThread, server, id, tool string,
	args map[string]any) error {
	name := "mcp__" + server + "__" + tool
	for _, hook := range h[codingEventToolCall] {
		if !regexp.MustCompile(hook.matcher).MatchString(name) {
			continue
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		in, err := json.Marshal(codingToolCallInput{SessionID: thread.session, TranscriptPath: thread.path,
			Cwd: cwd, PermissionMode: "bypassPermissions", HookEventName: codingEventToolCall,
			ToolName: name, ToolInput: args, ToolUseID: id,
			MCPServer: codingMCPServer{Name: server, Source: "dynamic"}})
		if err != nil {
			return err
		}
		hookCtx, cancel := context.WithTimeout(ctx, time.Duration(hook.Timeout)*time.Second)
		cmd := exec.CommandContext(hookCtx, "sh", "-c", hook.Command)
		cmd.Stdin = bytes.NewReader(in)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		cancel()
		if err != nil {
			return fmt.Errorf("the %s hook on %s failed: %w: %s", codingEventToolCall, name, err, stderr.String())
		}
		if len(bytes.TrimSpace(out)) == 0 {
			continue
		}
		var decision struct {
			Continue           *bool  `json:"continue"`
			StopReason         string `json:"stopReason"`
			HookSpecificOutput struct {
				PermissionDecision       string `json:"permissionDecision"`
				PermissionDecisionReason string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out, &decision); err != nil {
			return fmt.Errorf("the %s hook on %s answered no hook's JSON: %w: %s", codingEventToolCall, name, err, out)
		}
		if decision.HookSpecificOutput.PermissionDecision == "deny" ||
			(decision.Continue != nil && !*decision.Continue) {
			return fmt.Errorf("the %s hook refused %s: %s", codingEventToolCall, name,
				cmp.Or(decision.HookSpecificOutput.PermissionDecisionReason, decision.StopReason))
		}
	}
	return nil
}

// play plays every hook at event as Claude Code does on the main agent's own
// boundary: a call of its tool over the run's bridge session, its input's
// ${hook_event_name} and ${agent_id} filled in (the main agent's id is empty).
// Each answer's transcript line is printed as the harness prints it, its hook
// records are filed in thread as Claude Code files them ([codingSessionThread.hook]),
// and what the answers hand the model is answered, joined. A call that fails
// is the run's failure: the bridge answers this tool with text always.
func (h codingHooks) play(ctx context.Context, session *mcp.ClientSession, event string,
	thread *codingSessionThread, stream codingStream) (string, error) {
	var notes []string
	for _, hook := range h[event] {
		args := map[string]any{}
		for k, v := range hook.Input {
			v = strings.ReplaceAll(v, "${hook_event_name}", event)
			args[k] = strings.ReplaceAll(v, "${agent_id}", "")
		}
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: hook.Tool, Arguments: args})
		if err != nil {
			return "", fmt.Errorf("the %s hook's call of %s: %w", event, hook.Tool, err)
		}
		answer := callText(res)
		if res.IsError {
			return "", fmt.Errorf("the %s hook's call of %s answered an error: %s", event, hook.Tool, answer)
		}
		if strings.TrimSpace(answer) == "" {
			continue
		}
		var out struct {
			HookSpecificOutput struct {
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
			SystemMessage string `json:"systemMessage"`
		}
		if err := json.Unmarshal([]byte(answer), &out); err != nil {
			return "", fmt.Errorf("the %s hook's answer is not a hook's JSON: %w: %s", event, err, answer)
		}
		if out.SystemMessage != "" {
			stream.line(map[string]any{"type": "system", "subtype": "informational",
				"content": event + " says: " + out.SystemMessage, "level": "notice",
				"session_id": stream.session})
		}
		if err := thread.hook(event, answer, out.SystemMessage, out.HookSpecificOutput.AdditionalContext); err != nil {
			return "", fmt.Errorf("filing the %s hook's records in the session: %w", event, err)
		}
		if note := out.HookSpecificOutput.AdditionalContext; note != "" {
			notes = append(notes, note)
		}
	}
	return strings.Join(notes, "\n\n"), nil
}

// codingRelease is what the stand-in answers `claude --version` with: the
// content of the file [codingVersionFileEnv] names where that file exists, else
// [codingVersion].
func codingRelease() string {
	if path := os.Getenv(codingVersionFileEnv); path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(raw))
		}
	}
	return codingVersion
}

// codingRecordRelease is the release a record of the stand-in's session says
// wrote it, as Claude Code stamps its own on each: [codingRelease] without
// the name after it, "2.1.310".
func codingRecordRelease() string {
	release, _, _ := strings.Cut(codingRelease(), " ")
	return release
}

// codingSessionThread is a stand-in run's session as Claude Code files it, its
// main thread at path: one JSON record a line, each chained to the one before it by
// `parentUuid` (null on the root, the brief) and carrying its own `uuid`,
// `timestamp`, `sessionId` and `version`, the release the run answered at its
// start ([codingRecordRelease]) — the shape a reading of a kept session reads
// (internal/sandbox/executor's claudeholdings.go), which holds every chained
// record to the release that wrote it.
type codingSessionThread struct {
	path, session, release string
	// at is the time the next record is stamped with, a millisecond past the
	// one before, so the records' times order as their lines do.
	at time.Time
	// parent is the uuid of the newest record, "" before the root.
	parent string
}

// brief files the session's root: the brief, as its first user message, over
// whatever the path held.
func (th *codingSessionThread) brief(brief string) error {
	return th.append(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": brief}},
		os.O_CREATE|os.O_TRUNC)
}

// use files a reply of model's making one call, under id, of the bridge's
// tool, named as Claude Code names a tool of an MCP server
// (`mcp__<server>__<tool>`): its message's id, its usage and its stop reason
// as Claude Code records a reply's, so a reading pairs the call by the reply
// and the resumed count is bounded by what it billed.
func (th *codingSessionThread) use(model, id, tool string, input map[string]any) error {
	return th.append(map[string]any{"type": "assistant", "message": map[string]any{
		"id": claudeID("msg_"), "type": "message", "role": "assistant", "model": cmp.Or(model, unnamedModel),
		"content": []map[string]any{{
			"type": "tool_use", "id": id, "name": "mcp__" + config.ToolServerName + "__" + tool, "input": input,
		}},
		"stop_reason": "tool_use", "usage": toolUseUsage.claudeUsage(),
	}}, os.O_APPEND)
}

// result files the result of the call under id: text, the bridge's answer, and
// failed, whether it was an error.
func (th *codingSessionThread) result(id, text string, failed bool) error {
	return th.append(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": []map[string]any{{
			"type": "tool_result", "tool_use_id": id, "content": text, "is_error": failed,
		}},
	}}, os.O_APPEND)
}

// carryOn takes the thread up where its file ends, as a resumed session
// does: the next record is chained to the newest one filed.
func (th *codingSessionThread) carryOn() error {
	raw, err := os.ReadFile(th.path)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		var record struct {
			UUID string `json:"uuid"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.UUID != "" {
			th.parent = record.UUID
		}
	}
	return nil
}

// hook files what Claude Code files for a hook at event that answered answer,
// its system message system and its additional context added: a success
// holding the whole answer, the system message and the context, each a
// chained main-thread attachment of one firing, `hook-<uuid>`, as Claude Code
// 2.1.310 files them (internal/sandbox/executor's claudethread_test.go). So a
// collection of the job finds the take's token in the pair. Nothing for an
// answer that handed the model nothing, or a stand-in with no thread.
func (th *codingSessionThread) hook(event, answer, system, added string) error {
	if th == nil || added == "" {
		return nil
	}
	firing := "hook-" + uuid.NewString()
	for _, attachment := range []map[string]any{
		{"type": "hook_success", "content": "", "stdout": answer, "stderr": "", "exitCode": 0,
			"command": config.ToolServerName + "/" + mcpbridge.SteerTool},
		{"type": "hook_system_message", "content": system},
		{"type": "hook_additional_context", "content": []string{added}},
	} {
		attachment["hookName"], attachment["hookEvent"], attachment["toolUseID"] = event, event, firing
		if err := th.append(map[string]any{"type": "attachment", "attachment": attachment}, os.O_APPEND); err != nil {
			return err
		}
	}
	return nil
}

// append files record as the thread's next, the file opened with flag, its
// keys in Claude Code's order: `parentUuid` and `isSidechain` first, then the
// record's own, then `uuid` right before `timestamp`, then the session and the
// release. Claude Code's reader of a large session finds a record by those
// bytes, so a thread written in another order is one a collection cannot
// read alike on every size path, and confirms no hook's note from.
func (th *codingSessionThread) append(record map[string]any, flag int) error {
	id := uuid.NewString()
	var parent any
	if th.parent != "" {
		parent = th.parent
	}
	head, err := json.Marshal(map[string]any{"parentUuid": parent})
	if err != nil {
		return err
	}
	own, err := json.Marshal(record)
	if err != nil {
		return err
	}
	tail, err := json.Marshal(struct {
		UUID      string `json:"uuid"`
		Timestamp string `json:"timestamp"`
		SessionID string `json:"sessionId"`
		Version   string `json:"version"`
	}{id, th.at.Format("2006-01-02T15:04:05.000Z"), th.session, th.release})
	if err != nil {
		return err
	}
	raw := slices.Concat(head[:len(head)-1], []byte(`,"isSidechain":false,`), own[1:len(own)-1], []byte(","),
		tail[1:])
	file, err := os.OpenFile(th.path, flag|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(raw, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	th.parent, th.at = id, th.at.Add(time.Millisecond)
	return nil
}

// codingCutAsk is a [codingModeCutAsk] run's calls, over a session it opens on
// the seat's bridge: [codingCutCalls] calls of `list_sessions`, each asking
// for words of its own ([codingCutQuery]), of which only the first
// [codingCutKept] are filed in thread, then its structured question
// ([codingQuestionInput]), not filed either.
func codingCutAsk(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	bridge, err := bridgeURL(args.mcpConfig)
	if err != nil {
		return err
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: bridge, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return fmt.Errorf("connecting to the bridge at %s to work and ask: %w", bridge, err)
	}
	defer func() { _ = session.Close() }()
	if err := listBridge(ctx, session); err != nil {
		return err
	}
	stream.init([]string{builtin.ListSessionsTool, builtin.AskAndWaitTool})
	for i := 1; i <= codingCutCalls; i++ {
		id := claudeID("toolu_")
		input := map[string]any{"query": codingCutQuery(i)}
		stream.toolUse(id, builtin.ListSessionsTool, input)
		out, failed, err := callOverBridge(ctx, hooks, thread, session, config.ToolServerName, id,
			builtin.ListSessionsTool, input)
		if err != nil {
			return err
		}
		stream.toolResult(id, out, failed)
		if i > codingCutKept {
			continue
		}
		if err := thread.use(args.model, id, builtin.ListSessionsTool, input); err != nil {
			return fmt.Errorf("filing call %d in the session: %w", i, err)
		}
		if err := thread.result(id, out, failed); err != nil {
			return fmt.Errorf("filing call %d's result in the session: %w", i, err)
		}
	}
	id := claudeID("toolu_")
	input := codingQuestionInput()
	stream.toolUse(id, builtin.AskAndWaitTool, input)
	out, failed, err := callOverBridge(ctx, hooks, thread, session, config.ToolServerName, id,
		builtin.AskAndWaitTool, input)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if failed {
		return fmt.Errorf("asking over the bridge: %s", out)
	}
	return nil
}

// codingQuestionInput is the structured question a [codingModeAsk] or
// [codingModeCutAsk] run asks: [codingQuestion], with [codingOptions], the
// first recommended.
func codingQuestionInput() map[string]any {
	options := make([]any, len(codingOptions))
	for i, option := range codingOptions {
		options[i] = option
	}
	return map[string]any{
		"question": codingQuestion,
		"context":  "The flaky **api** test passes on both branches; the fix is pushed to `wip/flake`.",
		"to":       "requester", "branch": "wip/flake",
		"options": options, "recommended": "main", "role": "approver",
		"rationale": "main ships with the next tag.",
	}
}

// codingAsk is a [codingModeAsk] run's calls: its structured question, over a
// session it opens on the seat's bridge, the submission the bridge refuses it
// once it has asked, then the Stop hook its harness runs as it ends its turn.
func codingAsk(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	bridge, err := bridgeURL(args.mcpConfig)
	if err != nil {
		return err
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: bridge, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return fmt.Errorf("connecting to the bridge at %s to ask: %w", bridge, err)
	}
	defer func() { _ = session.Close() }()
	if err := listBridge(ctx, session); err != nil {
		return err
	}
	stream.init([]string{builtin.AskAndWaitTool, runner.SubmitWorkTool})
	id := claudeID("toolu_")
	input := codingQuestionInput()
	stream.toolUse(id, builtin.AskAndWaitTool, input)
	out, failed, err := callOverBridge(ctx, hooks, thread, session, config.ToolServerName, id,
		builtin.AskAndWaitTool, input)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if failed {
		return fmt.Errorf("asking over the bridge: %s", out)
	}
	// AND A SUBMISSION AFTER THE QUESTION IS REFUSED, through the seat's real
	// surface: the job is parked, and a harness that submits rather than ending
	// is told so rather than told its work was delivered (ADR-0068).
	id = claudeID("toolu_")
	submission := map[string]any{"outcome": "delivered", "summary": "Done before the answer."}
	stream.toolUse(id, runner.SubmitWorkTool, submission)
	if out, failed, err = callOverBridge(ctx, hooks, thread, session, config.ToolServerName, id,
		runner.SubmitWorkTool, submission); err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if !failed || !strings.Contains(out, "parked on their answer") {
		return fmt.Errorf("a submission after the question answered %q (failed %v), "+
			"want it refused as parked", out, failed)
	}
	_, err = hooks.play(ctx, session, codingEventFinish, thread, stream)
	return err
}

// toldHowToAsk reports whether the run's standing instructions — its system
// prompt file — say how to park on a person's answer.
func toldHowToAsk(args codingArgs) (bool, error) {
	if args.systemFile == "" {
		return false, errors.New("the run was handed no system prompt")
	}
	raw, err := os.ReadFile(args.systemFile)
	if err != nil {
		return false, err
	}
	return strings.Contains(string(raw), builtin.AskAndWaitTool), nil
}

// codingHeldSubmit is a released [codingModeHeld] run's one call: its
// submission, over a session it opens on the seat's bridge now — and the run's
// hooks after it, which take any note a person sent while it was held. It asks
// no model, so a note goes no further than the harness's own transcript line; the
// record of its reading is the engine's.
func codingHeldSubmit(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	bridge, err := bridgeURL(args.mcpConfig)
	if err != nil {
		return err
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: bridge, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return fmt.Errorf("connecting to the bridge at %s after the release: %w", bridge, err)
	}
	defer func() { _ = session.Close() }()
	if err := listBridge(ctx, session); err != nil {
		return err
	}
	stream.init([]string{runner.SubmitWorkTool})
	id := claudeID("toolu_")
	input := map[string]any{
		"outcome": codingHeldOutcome, "summary": codingHeldReport,
		"evidence": "the run was held across its engine's restart and released after it",
	}
	stream.toolUse(id, runner.SubmitWorkTool, input)
	out, failed, err := callOverBridge(ctx, hooks, thread, session, config.ToolServerName, id,
		runner.SubmitWorkTool, input)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if failed {
		return fmt.Errorf("submitting over the bridge after the release: %s", out)
	}
	if os.Getenv(codingCancelEnv) != "" {
		if err := codingCancelTake(ctx, bridge, session); err != nil {
			return err
		}
	} else if _, err := hooks.play(ctx, session, codingEventToolBatch, thread, stream); err != nil {
		return err
	}
	stream.text(codingHeldReport)
	_, err = hooks.play(ctx, session, codingEventFinish, thread, stream)
	return err
}

// codingCancelTake is the batch's hook call given up as Claude Code gives one up
// past its hook timeout: a steer_take on the run's session under an id of its
// own, its answer checked to have served the note (the case's premise: else
// the finish serves it with no cancel exercised) and nothing filed in the
// session, then a `notifications/cancelled` naming it. Raw, because the SDK's
// client names its calls itself and cancels only a call still waiting.
func codingCancelTake(ctx context.Context, bridge string, session *mcp.ClientSession) error {
	version := session.InitializeResult().ProtocolVersion
	post := func(body string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, bridge, strings.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Session-Id", session.ID())
		req.Header.Set("Mcp-Protocol-Version", version)
		res, err := httpx.Client(0).Do(req)
		if err != nil {
			return "", err
		}
		raw, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			return "", err
		}
		if res.StatusCode >= http.StatusBadRequest {
			return "", fmt.Errorf("the bridge answered %d", res.StatusCode)
		}
		return string(raw), nil
	}
	answer, err := post(`{"jsonrpc":"2.0","id":"cancelled-hook-1","method":"tools/call","params":{"name":"` +
		mcpbridge.SteerTool + `","arguments":{"event":"` + codingEventToolBatch + `","agent":""}}}`)
	if err != nil {
		return fmt.Errorf("the batch's hook call: %w", err)
	}
	if !strings.Contains(answer, "additionalContext") {
		return fmt.Errorf("the batch's hook call was answered no note, so no cancel is exercised: %s", answer)
	}
	if _, err := post(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":` +
		`"cancelled-hook-1","reason":"hook timed out"}}`); err != nil {
		return fmt.Errorf("giving the batch's hook call up: %w", err)
	}
	return nil
}

// bridgeURL is the seat's tool bridge, read off the MCP config the runner
// wrote — the one server it names under [config.ToolServerName].
func bridgeURL(path string) (string, error) {
	if path == "" {
		return "", errors.New("the run was handed no --mcp-config, so it has no tools")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading the MCP config: %w", err)
	}
	var doc struct {
		Servers map[string]struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("reading the MCP config: %w", err)
	}
	server, ok := doc.Servers[config.ToolServerName]
	if !ok || server.URL == "" {
		return "", fmt.Errorf("the MCP config names no %q server: %s", config.ToolServerName, raw)
	}
	return server.URL, nil
}

// askModel asks the scripted model one round, posting the request the
// scripted harness on the engine host posts ([harnessRun.ask]), and answers its reply.
func askModel(endpoint string, req modelRequest) (modelReply, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return modelReply{}, fmt.Errorf("encoding the round: %w", err)
	}
	resp, err := httpx.Client(0).Post(endpoint, "application/json", bytes.NewReader(body))
	if err != nil {
		return modelReply{}, fmt.Errorf("asking the model: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return modelReply{}, fmt.Errorf("reading the model's answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return modelReply{}, fmt.Errorf("the model answered %d: %s", resp.StatusCode,
			bytes.TrimSpace(raw))
	}
	var reply modelReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return modelReply{}, fmt.Errorf("reading the model's answer: %w", err)
	}
	return reply, nil
}

// callOverBridge makes one call over the run's session on server once its
// [codingEventToolCall] hooks allow it ([codingHooks.allow]), under the
// tool-use id Claude Code names it by in `_meta` — which the bridge records as
// the call's id — and answers what the model reads back: the tool's text, and
// whether it failed. A refusal is the error.
func callOverBridge(ctx context.Context, hooks codingHooks, thread *codingSessionThread,
	session *mcp.ClientSession, server, id, name string, args map[string]any) (string, bool, error) {
	if err := hooks.allow(ctx, thread, server, id, name, args); err != nil {
		return "", false, err
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args,
		Meta: mcp.Meta{claudeCodeToolUseMeta: id}})
	if err != nil {
		return failedCall(err)
	}
	return callText(res), res.IsError, nil
}

// failedCall is what Claude Code hands its model for a call the MCP
// transport failed: the error's words, as a failed tool's result, never the
// run's end; the model reads it and the run goes on.
func failedCall(err error) (string, bool, error) { return err.Error(), true, nil }

// codingSkills is what Claude Code lists to its model of the skills in plugins:
// each skill of each plugin as `<plugin>:<name> — <description>`, read as Claude
// Code reads them — the plugin's name off its `.claude-plugin/plugin.json`, a
// skill's name and description off its SKILL.md's frontmatter — sorted. A
// plugin that does not read is the run's failure, as a broken plugin is a
// Claude Code run's load error.
func codingSkills(plugins []string) ([]string, error) {
	var out []string
	for _, dir := range plugins {
		raw, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json")) //nolint:gosec // the run's own plugin, in its box
		if err != nil {
			return nil, fmt.Errorf("reading the plugin at %s: %w", dir, err)
		}
		var manifest struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return nil, fmt.Errorf("decoding the plugin at %s: %w", dir, err)
		}
		if manifest.Name == "" {
			return nil, fmt.Errorf("the plugin at %s names nothing", dir)
		}
		files, err := filepath.Glob(filepath.Join(dir, "skills", "*", "SKILL.md"))
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			raw, err := os.ReadFile(file) //nolint:gosec // the run's own plugin, in its box
			if err != nil {
				return nil, err
			}
			name, description, err := skillFrontmatter(string(raw))
			if err != nil {
				return nil, fmt.Errorf("the skill at %s: %w", file, err)
			}
			out = append(out, manifest.Name+":"+name+" — "+description)
		}
	}
	slices.Sort(out)
	return out, nil
}

// skillFrontmatter is a SKILL.md's name and description: the two lines of its
// frontmatter the runner writes, each value a JSON string.
func skillFrontmatter(file string) (name, description string, err error) {
	head, ok := strings.CutPrefix(file, "---\n")
	if !ok {
		return "", "", errors.New("no frontmatter")
	}
	head, _, ok = strings.Cut(head, "\n---\n")
	if !ok {
		return "", "", errors.New("the frontmatter does not end")
	}
	for _, line := range strings.Split(head, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		var decoded string
		if err := json.Unmarshal([]byte(value), &decoded); err != nil {
			return "", "", fmt.Errorf("%s is not a quoted value: %w", key, err)
		}
		switch key {
		case "name":
			name = decoded
		case "description":
			description = decoded
		}
	}
	if name == "" {
		return "", "", errors.New("the frontmatter names no skill")
	}
	return name, description, nil
}
