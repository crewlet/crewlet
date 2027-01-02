package executor_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// realBox is a local box on the engine host with the runner's plumbing
// installed, as a launch leaves one.
func realBox(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	return realBoxIn(t, t.TempDir())
}

// realBoxIn is [realBox] keeping its state, its home among it, in dir.
func realBoxIn(t *testing.T, dir string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{
		Placement: sandbox.Direct, StateDir: dir,
	})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })

	runner := executor.NewClaudeCode()
	if err = runner.Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	return runner, box
}

// realBoxUnder is [realBox] whose runs' scripts run under sh ([runsUnder]).
func realBoxUnder(t *testing.T, sh boxShell) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	runner, box := realBox(t)
	runsUnder(t, box, sh, "")
	return runner, box
}

// runsUnder has every run's script in box run under sh, behind sh's prelude
// and then prelude, rather than under the sh on PATH, so the cases about a
// run's end hold under every sh a box image may have ([boxShells]).
//
// It is a stand-in `sh` in the box's bin directory, first on the wrapper's
// PATH, that execs the shell asked for on a `-c` script or the harness's
// script file, so the pid the script publishes for its end request is that
// shell's own; anything else goes to this machine's sh.
func runsUnder(t *testing.T, box sandbox.Sandbox, sh boxShell, prelude string) {
	t.Helper()
	argv := sh.argv
	if len(argv) == 0 {
		argv = []string{"sh"}
	}
	words := make([]string, 0, len(argv))
	for i, word := range argv {
		if i == 0 {
			resolved, err := exec.LookPath(word)
			if err != nil {
				t.Fatalf("no %s on this machine's PATH to run the script under: %v", word, err)
			}
			word = resolved
		}
		words = append(words, shellword.Quote(word))
	}
	plain, err := exec.LookPath("sh")
	if err != nil {
		t.Fatalf("no sh on this machine's PATH: %v", err)
	}
	// The harness's script, which the wrapper runs as a file
	// ([executor.Paths.HarnessScript]), is sourced by the shell asked for.
	script := shellword.Quote(executor.PathsFor(box).HarnessScript())
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/sh", "#!/bin/sh\n"+
		`if [ "$1" = -c ] && [ "$#" -eq 2 ]; then exec `+strings.Join(words, " ")+` -c `+
		shellword.Quote(sh.prelude+prelude)+`"$2"; fi`+"\n"+
		`if [ "$#" -eq 1 ] && [ "$1" = `+script+` ]; then exec `+strings.Join(words, " ")+` -c `+
		shellword.Quote(sh.prelude+prelude)+`'. "$1"' _ "$1"; fi`+"\n"+
		"exec "+shellword.Quote(plain)+` "$@"`+"\n")
}

// steerWiring is what an executor run's launch hands its harness for its turn's
// notes: the bridge's server and its unlisted tool, as the engine names them.
var steerWiring = sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take",
	URL: "http://127.0.0.1:7/mcp/tok/steer"}

// CLAUDE'S COMMAND CARRIES NO BRIEF, AND NAMES ITS SETTINGS.
//
// The brief is the prompt `-p` reads on stdin, no part of it on the command
// line: it can pass one argument's 128 KiB cap, and a direct box's command
// line is readable by every account on its host. Every run is started with one
// settings file; only one wired to its notes names the hooked settings, for its
// release to choose between. Nothing that drops the repository's own settings and
// CLAUDE.md (--setting-sources) is passed, nor --include-hook-events but for a run
// that asks what to do with its work.
//
// Mutation: put the brief back after -p (first row), name the hooked settings
// whatever the request (unwired row), or drop --settings (both): a row goes red.
func TestClaudesCommandCarriesNoBriefAndNamesItsSettings(t *testing.T) {
	t.Parallel()
	p := executor.Paths{Home: "/box"}
	const brief = `fix it'; rm -rf / # "quoted" BRIEF-MARKER`
	for name, tc := range map[string]struct {
		steer  sandbox.SteerWiring
		hooked bool
	}{
		"wired to its notes": {steer: steerWiring, hooked: true},
		"wired to none":      {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := scriptFor(claude(), sandbox.RunRequest{Brief: brief, Steer: tc.steer}, p, "")
			// The brief's own words, not the script's own `rm -rf` of a quoted path.
			for _, piece := range []string{"BRIEF-MARKER", "rm -rf / #", "fix it"} {
				if strings.Contains(cmd, piece) {
					t.Fatalf("the brief is on the command line (%q):\n%s", piece, cmd)
				}
			}
			// Every run is one script that reads the harness's version first
			// ([claudeRelease]), the harness the last thing its child runs.
			if !strings.Contains(cmd, "; exec claude -p --output-format stream-json --verbose ") {
				t.Errorf("-p is not the bare print flag, with the prompt left to stdin:\n%s", cmd)
			}
			if every := "cs='" + p.ClaudeSettings() + "'"; !strings.Contains(cmd, every) ||
				!strings.Contains(cmd, `set -- "$@" --settings "$cs"`) {
				t.Errorf("the run is not started with one settings file, %s by default:\n%s", every, cmd)
			}
			hooked := "cs='" + p.ClaudeNotesSettings() + "'"
			if got := strings.Contains(cmd, hooked); got != tc.hooked {
				t.Errorf("names %s: %v, want %v:\n%s", hooked, got, tc.hooked, cmd)
			}
			for _, never := range []string{"--setting-sources", "--include-hook-events"} {
				if strings.Contains(cmd, never) {
					t.Errorf("the command passes %s:\n%s", never, cmd)
				}
			}
		})
	}
}

// CLAUDE'S BRIEF IS READ FROM STDIN: the runner writes it whole to the brief's
// file, and the wrapper points the harness's stdin there rather than at
// /dev/null; a file still ends, so a headless run never waits on input.
//
// Mutation: drop BriefOnStdin from Claude's Output and the harness reads nothing.
func TestClaudesBriefIsReadFromStdin(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	const brief = "fix the flake\n\n## A note from ada, sent while this turn was running\n\nuse `main` & \"staging\""
	script := startAndScript(t, runner, b, sandbox.RunRequest{Brief: brief, Steer: steerWiring})

	written, err := b.ReadFile(t.Context(), p.Brief())
	if err != nil || string(written) != brief {
		t.Fatalf("the brief's file holds %q (%v), want the brief whole", written, err)
	}
	if want := "< " + shellword.Quote(p.Brief()); !strings.Contains(script, want) {
		t.Errorf("the harness's stdin is not the brief's file (%s):\n%s", want, script)
	}
	// The version read before the harness and the pack after it take no stdin;
	// the harness's own line must not close it.
	_, line, _ := strings.Cut(script, "claude -p")
	if line, _, _ = strings.Cut(line, "\n"); strings.Contains(line, "< /dev/null") {
		t.Errorf("the harness's stdin is closed, so it runs no prompt:\n%s", script)
	}
}

// THE WRAPPER UNSETS THE VARIABLES THAT SWITCH HOOKS OFF, in a statement before
// the harness's: bare mode (CLAUDE_CODE_SIMPLE) drops every hook, and safe mode
// (CLAUDE_CODE_SAFE_MODE) drops hooks and the --mcp-config bridge. Either can
// come from the seat's environment, the image or a login-shell profile, and
// only the script runs after all three. Every Claude run (the bridge is every
// run's tools), and no other harness.
//
// Mutation: drop Unset from Claude's Output, or emit it after the harness, and
// this goes red.
func TestTheWrapperUnsetsTheVariablesThatSwitchHooksOff(t *testing.T) {
	t.Parallel()
	for name, req := range map[string]sandbox.RunRequest{
		"wired to its notes": {Brief: "x", Steer: steerWiring},
		"wired to none":      {Brief: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewClaudeCode()
			script := startAndScript(t, runner, box(t, runner), req)
			unset := strings.Index(script, "unset CLAUDE_CODE_SIMPLE CLAUDE_CODE_SAFE_MODE CLAUDE_CODE_REMOTE; ")
			launch := strings.Index(script, "claude -p")
			if unset < 0 || launch < 0 || unset > launch {
				t.Fatalf("the variables are not unset before the harness starts (unset at %d, harness at %d):\n%s",
					unset, launch, script)
			}
		})
	}
	runner := executor.NewOpenCode()
	if script := startAndScript(t, runner, box(t, runner), sandbox.RunRequest{Brief: "x"}); strings.Contains(script, "CLAUDE_CODE_") {
		t.Errorf("an OpenCode run unsets Claude Code's variables:\n%s", script)
	}
}

// EVERY CLAUDE CODE RUN STARTS OUTSIDE ITS HOSTED MODE, fresh or resumed, under
// every sh a box may have. CLAUDE_CODE_REMOTE marks Anthropic's hosted
// environment, which no box is: with it set, a resume's load gives a record
// whose parent the transcript lacks an earlier one picked by timestamp,
// continuing a conversation its session never recorded. The wrapper unsets it after the seat's environment,
// the image and the login-shell profile, on every run, so a relaunch runs as
// the job it continues ran. Played on a real box whose seat's environment and
// profile both set it, the harness a stand-in recording its environment.
//
// Mutation: drop it from the wrapper's unsets, unset it on the resume alone, or
// unset it around the login shell rather than in it, and a run starts with it.
func TestEveryClaudeCodeRunStartsOutsideItsHostedMode(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		runner, b := realBoxUnder(t, sh)
		writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/claude", sessionHarness("2.1.310"))
		if err := b.WriteFile(t.Context(), b.Home()+"/.profile", []byte("export CLAUDE_CODE_REMOTE=true\n")); err != nil {
			t.Fatalf("write the profile: %v", err)
		}
		seat := map[string]string{"CLAUDE_CODE_REMOTE": "true"}
		// outside reads the environment the run's harness started with and
		// clears the record, so a harness that never started reads as none.
		outside := func(run string) {
			t.Helper()
			env := boxFile(t, b, b.Home()+"/env")
			if env == "" {
				t.Fatalf("the %s run's harness recorded no environment:\n%s", run, boxFile(t, b, paths(b).Err()))
			}
			for kv := range strings.SplitSeq(env, "\n") {
				if strings.HasPrefix(kv, "CLAUDE_CODE_REMOTE=") {
					t.Errorf("the %s run's harness started with %s, in its hosted mode", run, kv)
				}
			}
			if err := b.WriteFile(t.Context(), b.Home()+"/env", nil); err != nil {
				t.Fatalf("clear the recorded environment: %v", err)
			}
		}
		_, ran := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "begin", Env: seat})
		outside("fresh")
		_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "carry on", Resume: ran.SessionID, Env: seat})
		if !res.Continued {
			t.Fatalf("the run did not continue its session:\n%s", boxFile(t, b, paths(b).Err()))
		}
		outside("resumed")
	})
}

// THE SETTINGS FILES ARE THE MEASURED SHAPES, and nothing more. Every run's
// holds the harness's retention sweep off and the place its addresses are written
// over; a run wired to its notes has that
// plus one mcp_tool hook each at PostToolBatch and Stop, calling the launch's
// tool on its server with the event and agent id, under a ten-second timeout.
// Neither switches hooks on: the box's own `disableAllHooks` stands. No key is
// newer than the oldest release each is handed (print mode ignores a file it
// cannot validate), so an unmeasured key goes red.
//
// Mutation: write disableAllHooks false into the notes' settings, or the hooks
// into every run's, and a document gains a key.
func TestTheSettingsFilesAreTheMeasuredShapes(t *testing.T) {
	t.Parallel()
	shape := func(t *testing.T, b sandbox.Sandbox, file, measured string) {
		t.Helper()
		raw, err := b.ReadFile(t.Context(), file)
		if err != nil {
			t.Fatalf("no settings were written at %s: %v", file, err)
		}
		var got, want any
		if err = json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("the settings are not JSON: %v\n%s", err, raw)
		}
		if err = json.Unmarshal([]byte(measured), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the settings at %s are not the measured shape:\n%s", file, raw)
		}
	}
	const every = `{"cleanupPeriodDays": 36500, "env": {"@CREWLET_ADDRESSES@": ""}}`

	b := sandbox.NewFakeSandbox("box-1")
	p := executor.PathsFor(b)
	if _, err := (executor.ClaudeCode{}).WriteConfig(t.Context(), b,
		sandbox.RunRequest{Brief: "x", Steer: steerWiring, Skills: handedSkills(), SkillLoads: skillWiring()}, executor.Session{},
		p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	shape(t, b, p.ClaudeSettings(), every)
	shape(t, b, p.ClaudeNotesSettings(), `{
		"cleanupPeriodDays": 36500,
		"env": {"@CREWLET_ADDRESSES@": ""},
		"hooks": {
			"PostToolBatch": [{"hooks": [{"type": "mcp_tool", "server": "crewlet", "tool": "steer_take",
				"input": {"event": "${hook_event_name}", "agent": "${agent_id}"}, "timeout": 10}]}],
			"Stop": [{"hooks": [{"type": "mcp_tool", "server": "crewlet", "tool": "steer_take",
				"input": {"event": "${hook_event_name}", "agent": "${agent_id}"}, "timeout": 10}]}]
		}
	}`)
	if executor.ClaudeHookTimeout != 10*time.Second {
		t.Errorf("the hook timeout is %v, and the file says ten seconds", executor.ClaudeHookTimeout)
	}

	// A run wired to no notes writes no hooks: hooks calling a tool its bridge
	// does not serve would be a call at every step for nothing. It still has
	// every run's settings.
	plain := sandbox.NewFakeSandbox("box-2")
	if _, err := (executor.ClaudeCode{}).WriteConfig(t.Context(), plain,
		sandbox.RunRequest{Brief: "x"}, executor.Session{}, executor.PathsFor(plain)); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	shape(t, plain, executor.PathsFor(plain).ClaudeSettings(), every)
	none := executor.PathsFor(plain).ClaudeNotesSettings()
	if raw, _ := plain.ReadFile(t.Context(), none); raw != nil {
		t.Errorf("a run wired to no notes wrote %s: %s", none, raw)
	}
}

// THE SETTINGS FILES ARE WRITTEN PRIVATE, UNDER THE BOX'S WORK DIRECTORY, on a
// real box: outside the checkout, which the run edits and a commit carries, and
// at a box's file mode even where a previous run left one wider, since a run's
// artefacts are cleared first and a box write replaces a file whole.
//
// Mutation: drop the settings from ClearArtifacts and write a local box's file
// in place (O_TRUNC), and the previous run's wide files keep their mode; either
// alone still holds it.
func TestTheSettingsFilesAreWrittenPrivateUnderTheWorkDir(t *testing.T) {
	t.Parallel()
	runner, box := realBox(t)
	p := executor.PathsFor(box)
	files := map[string]string{
		// What each holds of this run's own writing.
		p.ClaudeSettings():      `"cleanupPeriodDays"`,
		p.ClaudeNotesSettings(): `"steer_take"`,
	}
	for file := range files {
		if !strings.HasPrefix(file, p.WorkDir()+"/") || strings.Contains(file, "/"+sandbox.WorkspaceSubdir+"/") {
			t.Fatalf("the settings file %q is not under the work directory %q, out of the checkout",
				file, p.WorkDir())
		}
		// A PREVIOUS RUN'S FILE, left world-readable.
		if err := os.WriteFile(file, []byte(`{"hooks":{}}`), 0o644); err != nil {
			t.Fatalf("stage the previous run's file: %v", err)
		}
		if err := os.Chmod(file, 0o644); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
	installClaude(t, box, `echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`)
	waitRun(t, runner, box, sandbox.RunRequest{Brief: "x", Steer: steerWiring, Skills: handedSkills(),
		SkillLoads: skillWiring()})

	for file, own := range files {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatalf("stat the settings: %v", err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("the settings file %s is mode %o, want 0600", file, mode)
		}
		if raw, _ := os.ReadFile(file); !strings.Contains(string(raw), own) { //nolint:gosec // the case's own box
			t.Errorf("%s holds the previous run's settings: %s", file, raw)
		}
	}
}

// A HOOK-STOPPED RUN FAILS, AND SAYS WHY. On 2.1.263 and 2.1.310 a repository's
// hook that exits 2 ends the loop as subtype success with no error, an empty
// result and terminal reason hook_stopped: read as reported, a silent success.
// A completed loop, and a result with no terminal reason, stay successful.
//
// Mutation: drop the terminal reason from succeeded() and the stopped rows go
// green as successes.
func TestAHookStoppedRunFailsWithItsReason(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"2.1.263", "2.1.310"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			stopped := claude().Parse([]byte(fixture(t, version, "result-hook-stopped.json")))
			if stopped.Success {
				t.Fatal("a run a hook stopped read as a success")
			}
			for _, want := range []string{"hook_stopped", "a hook in the run stopped its loop"} {
				if !strings.Contains(stopped.Error, want) {
					t.Errorf("the failure does not say %q: %s", want, stopped.Error)
				}
			}
			completed := claude().Parse([]byte(fixture(t, version, "result-completed.json")))
			if !completed.Success || completed.Text != "final after stop note" {
				t.Errorf("a completed run = success %v, text %q, error %q; want the answer after "+
					"its finish's note", completed.Success, completed.Text, completed.Error)
			}
		})
	}
	if absent := claude().Parse([]byte(`{"type":"result","subtype":"success","is_error":false,"result":"done"}`)); !absent.Success {
		t.Errorf("a result with no terminal reason read as failed: %+v", absent)
	}
	// The transcript says it too, from the stream's own last line.
	dec := claude().Events()
	dec.Line([]byte(fixture(t, "2.1.310", "result-hook-stopped.json")))
	if got := dec.Result().Transcript; !strings.Contains(got, "[error] the run ended: a hook in the run stopped its loop") {
		t.Errorf("the transcript does not say the hook stopped the run: %q", got)
	}
}

// A BRIEF A HOOK REFUSED IS A FAILED RUN, SAID IN THE HOOK'S WORDS. A UserPromptSubmit hook
// that refuses the prompt, or stops there, ends the run as a success of no turns whose
// result is the hook's words and, refused, the whole brief behind them (recorded on the
// oldest and the newest release measured). Read as reported, a run that asked its model
// nothing answered in those words, delivered what its brief names, and met the limit its
// brief spells.
//
// Mutations, each red: such a success left standing; its words kept as the report; the brief
// left in the failure; its limit reading or its event left on; the words quoted whole.
func TestABriefAHookRefusedIsAFailedRun(t *testing.T) {
	t.Parallel()
	const brief = "Do the work."
	long := strings.Repeat("Usage limit reached. Delivered: feat/x https://github.com/acme/api/pull/7\n", 4000)
	for _, version := range []string{"2.1.263", "2.1.358"} {
		for file, tc := range map[string]struct{ words, quotes string }{
			"result-prompt-refused.json": {"[echo not today >&2; exit 2]: not today", brief},
			"result-prompt-stopped.json": {"Operation stopped by hook: stop it", ""},
		} {
			t.Run(version+"/"+file, func(t *testing.T) {
				t.Parallel()
				recorded := fixture(t, version, file)
				for name, line := range map[string]string{
					"as recorded": recorded,
					// Neither the brief's size nor what the hook printed before its reason is a failure's.
					"at length": strings.NewReplacer(brief, jsonWords(t, long),
						tc.words, jsonWords(t, strings.Repeat("noise\n", 1<<17)+tc.words)).Replace(recorded),
				} {
					res := claude().Parse([]byte(line))
					if res.Success || res.Text != "" || len(res.DeliveredRefs) != 0 || res.Event != "" || !res.NoLimitExit {
						t.Errorf("%s, a refused brief reads as success %v, text %.80q, delivered %d, event %.80q, no limit %v; "+
							"want a failure that says nothing of a model's", name, res.Success, res.Text, len(res.DeliveredRefs),
							res.Event, res.NoLimitExit)
					}
					if !strings.Contains(res.Error, "without asking its model anything") || !strings.Contains(res.Error, tc.words) {
						t.Errorf("%s, the failure does not say what happened in the hook's words: %.600q", name, res.Error)
					}
					if len(res.Error) > sandbox.MaxFailureBytes || strings.Contains(res.Error, "Original prompt") ||
						(tc.quotes != "" && strings.Contains(res.Error, tc.quotes)) || strings.Contains(res.Error, "Usage limit") {
						t.Errorf("%s, the failure carries the brief, or is past what one may be: %d bytes, %.600q", name,
							len(res.Error), res.Error)
					}
				}
			})
		}
	}
}

// A TURN A HOOK REFUSED AFTER THE RUN'S RESULT IS NAMED IN THE TRANSCRIPT, in the hook's
// words, and is not how the run ended: the model never heard of the background command
// whose end that turn was. One without words, Claude Code's own on a report it has handed
// over already, is not named. A refused brief is how its run ended.
//
// Mutations, each red: the later turn's line left out; either named as the other; one
// without words named.
func TestTheTranscriptNamesATurnAHookRefused(t *testing.T) {
	t.Parallel()
	const answered = `{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"First answer."}`
	const late, over = "[error] a turn after the run's result never reached the model: ", "[error] the run ended: "
	for name, tc := range map[string]struct {
		lines []string
		want  string // the transcript's one line of the two, "" for neither
	}{
		"a later turn refused": {[]string{answered, fixture(t, "2.1.358", "result-turn-refused.json")},
			late + "UserPromptSubmit operation blocked by hook: [p=$(cat);"},
		"a later turn stopped": {[]string{answered, fixture(t, "2.1.358", "result-turn-stopped.json")},
			late + "Operation stopped by hook: stop it"},
		"a later turn without words": {[]string{answered,
			`{"type":"result","subtype":"success","is_error":false,"num_turns":0,"result":""}`}, ""},
		"the brief refused": {[]string{fixture(t, "2.1.358", "result-prompt-refused.json")},
			over + "Claude Code ended the run without asking its model anything"},
	} {
		dec := claude().Events()
		for _, line := range tc.lines {
			dec.Line([]byte(line))
		}
		got := dec.Result().Transcript
		if !strings.Contains(got, tc.want) || strings.Contains(got, late) != strings.HasPrefix(tc.want, late) ||
			strings.Contains(got, over) != strings.HasPrefix(tc.want, over) {
			t.Errorf("%s, the transcript is %q; want %q, and of the two lines no other", name, got, tc.want)
		}
	}
}

// jsonWords is text as it stands within a JSON string.
func jsonWords(t *testing.T, text string) string {
	t.Helper()
	raw, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(raw), `"`)
}

// fixture is a measured stream's file, sanitized, for one Claude Code release.
func fixture(t *testing.T, version, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "claude", version, name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	return string(raw)
}

// installClaude puts a stand-in `claude` on a real box's PATH (the box's own
// bin directory, which the wrapper puts first), running body, and answering
// `--version` as the newest release measured does.
func installClaude(t *testing.T, box sandbox.Sandbox, body string) {
	t.Helper()
	p := executor.PathsFor(box)
	version := `[ "$1" = --version ] && { echo '2.1.310 (Claude Code)'; exit 0; }` + "\n"
	writeBoxStandIn(t, box, p.BinDir()+"/claude", "#!/bin/sh\n"+version+body+"\n")
}

// waitRun starts req on a real box and waits for it to finish.
func waitRun(t *testing.T, runner *executor.Runner, box sandbox.Sandbox, req sandbox.RunRequest) {
	t.Helper()
	handle, err := runner.Start(t.Context(), box, req)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitEnd(t, runner, box, handle)
}

// lines is a file's lines, as a stand-in recorded them one to a line.
func lines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the stand-in recorded nothing at %s: %v", path, err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// after is the argument following flag in argv, or "".
func after(argv []string, flag string) string {
	if i := slices.Index(argv, flag); i >= 0 && i+1 < len(argv) {
		return argv[i+1]
	}
	return ""
}

// scriptArgv runs a Claude Code run's script under sh, its harness a stand-in
// that answers `--version` with version and records the argv it was started
// with, and returns that argv and the script's error stream.
func scriptArgv(t *testing.T, sh boxShell, script, version string) ([]string, string) {
	t.Helper()
	argv, stderr, err := claudeScriptRun(t, sh, script, version)
	if err != nil {
		t.Fatalf("the script: %v\n%s", err, stderr)
	}
	if argv == nil {
		t.Fatalf("the harness never started:\n%s", stderr)
	}
	return argv, stderr
}

// claudeScriptRun is [scriptArgv] for a script that may refuse: the argv the
// harness was started with (nil where it never was), the error stream, and
// the script's own error.
func claudeScriptRun(t *testing.T, sh boxShell, script, version string) ([]string, string, error) {
	t.Helper()
	const standIn = `#!/bin/sh
if [ "$1" = --version ]; then printf '%s' "$FAKE_VERSION"; exit 0; fi
for a in "$@"; do printf '%s\n' "$a"; done > "$FAKE_DIR/argv"
`
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeStandIn(t, filepath.Join(bin, "claude"), standIn)
	argv := sh.argv
	if len(argv) == 0 {
		argv = []string{"sh"}
	}
	cmd := exec.Command(argv[0], append(append([]string{}, argv[1:]...), scriptFile(t, sh.prelude+script))...) //nolint:gosec // the script under test
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FAKE_DIR=" + dir, "FAKE_VERSION=" + version}
	var stderr strings.Builder
	cmd.Stdin, cmd.Stderr = strings.NewReader("x"), &stderr
	runErr := cmd.Run()
	raw, err := os.ReadFile(filepath.Join(dir, "argv")) //nolint:gosec // under the case's own dir
	if errors.Is(err, fs.ErrNotExist) {
		return nil, stderr.String(), runErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n"), stderr.String(), runErr
}

// A RUN WIRED TO NOTES ON A CLAUDE CODE OLDER THAN ITS NOTE FLOOR IS REFUSED.
// Releases from 2.1.118 run mcp_tool hooks but before 2.1.163 drop a Stop
// hook's answer, so a note served as the run finishes would be handed to a run
// that never sees it, and starting without the notes would switch them off
// unseen. The script reads the box's version and on 2.1.163 or later names
// the hooked settings and the system text told of notes; on an older release
// the harness never starts, the script exits non-zero and its error stream
// says why. An unreadable version is taken for current; from 2.1.310 the file
// is its pinned copy ([pinnedOf]). Under every sh a box may have.
//
// Mutation: start an older release with the plain settings, or compare the
// patch alone, and this goes red.
func TestARunWiredToNotesOnAClaudeCodeOlderThanItsFloorIsRefused(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for _, tc := range []struct {
			version       string
			hooks, pinned bool
		}{
			{"2.1.150 (Claude Code)", false, false},
			{"2.1.162 (Claude Code)", false, false},
			{"2.0.300 (Claude Code)", false, false},
			{"1.9.999 (Claude Code)", false, false},
			{"2.1.163 (Claude Code)", true, false},
			{"2.1.309 (Claude Code)", true, false},
			{"2.1.310 (Claude Code)", true, true},
			{"2.2.0 (Claude Code)", true, true},
			{"10.0.0 (Claude Code)", true, true},
			{"", true, true},
			{"Claude Code, a version of its own", true, true},
		} {
			t.Run(tc.version, func(t *testing.T) {
				p := executor.Paths{Home: t.TempDir()}
				if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil { // as a launch leaves it
					t.Fatal(err)
				}
				script := scriptFor(claude(), sandbox.RunRequest{Brief: "x", System: "be careful",
					Steer: steerWiring}, p, "")
				args, stderr, err := claudeScriptRun(t, sh, script, tc.version)
				if said := strings.Contains(stderr, "older than 2.1.163"); said == tc.hooks {
					t.Errorf("on %q the run's error stream said it is refused for its notes: %v, want %v\n%s",
						tc.version, said, !tc.hooks, stderr)
				}
				if !tc.hooks {
					if err == nil || args != nil {
						t.Errorf("on %q the run was not refused (script error %v, harness argv %q)", tc.version, err, args)
					}
					return
				}
				if err != nil || args == nil {
					t.Fatalf("on %q the run did not start (script error %v):\n%s", tc.version, err, stderr)
				}
				settings := p.ClaudeNotesSettings()
				if tc.pinned {
					settings = pinnedOf(p, settings)
				}
				if n := strings.Count(strings.Join(args, "\n"), "--settings"); n != 1 ||
					after(args, "--settings") != settings {
					t.Errorf("on %q the harness was handed %d settings files, %q, want %q alone (argv %q)",
						tc.version, n, after(args, "--settings"), settings, args)
				}
				want := p.ClaudeNotesSystem()
				if n := strings.Count(strings.Join(args, "\n"), "--append-system-prompt-file"); n != 1 ||
					after(args, "--append-system-prompt-file") != want {
					t.Errorf("on %q the harness was handed %d system texts, %q, want %q alone (argv %q)",
						tc.version, n, after(args, "--append-system-prompt-file"), want, args)
				}
			})
		}
	})
}

// EVERY CLAUDE CODE RUN IS STARTED WITH ITS BOX'S SWEEP HELD OFF: whatever its
// release and wiring, the settings file its harness is handed holds
// `cleanupPeriodDays` at a hundred years. The harness sweeps its configuration
// directory by each file's mtime seconds into every run, and a carried session
// keeps the mtimes it was packed with, so the default thirty days would strip
// a continued conversation's oldest tool results and task list (measured on
// 2.1.310). Played on a
// real box, the harness a stand-in that keeps the file its --settings names.
//
// Mutation: drop cleanupPeriodDays from every run's settings, embed no
// retention in the hooked ones, or start a run below the floor or wired to
// none without --settings, and a row goes red.
func TestEveryClaudeCodeRunIsStartedWithItsBoxsSweepHeldOff(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		version       string
		steer         sandbox.SteerWiring
		hooks, pinned bool
	}{
		"wired to its notes, on a release that reads them": {"2.1.310 (Claude Code)", steerWiring, true, true},
		"wired to its notes, on a release it cannot read": {"Claude Code, a version of its own", steerWiring,
			true, true},
		"wired to none":                       {"2.1.310 (Claude Code)", sandbox.SteerWiring{}, false, true},
		"wired to none, below the note floor": {"2.1.150 (Claude Code)", sandbox.SteerWiring{}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := startOn(t, tc.version, sandbox.RunRequest{Brief: "x", System: "be careful", Steer: tc.steer})
			want := run.paths.ClaudeSettings()
			if tc.hooks {
				want = run.paths.ClaudeNotesSettings()
			}
			if tc.pinned {
				want = pinnedOf(run.paths, want)
			}
			if run.named != want {
				t.Fatalf("the harness was handed %q, want %q (argv %q)", run.named, want, run.argv)
			}
			if days := string(run.settings["cleanupPeriodDays"]); days != "36500" {
				t.Errorf("the settings the harness was handed hold cleanupPeriodDays %q, want 36500: "+
					"its box would sweep the session it carries", days)
			}
			if hooked := len(run.settings["hooks"]) > 0; hooked != tc.hooks {
				t.Errorf("the settings the harness was handed hold hooks: %v, want %v", hooked, tc.hooks)
			}
		})
	}
}

// startedOn is what a Claude Code run's harness was started with on a real box
// ([startOn]): its argv, the box's paths, and the settings file its --settings
// named, by key, as the harness read it.
type startedOn struct {
	argv     []string
	paths    executor.Paths
	named    string
	settings map[string]json.RawMessage
}

// startOn runs req on a real box whose stand-in Claude Code answers `--version`
// with release, keeps the argv it was started with and the settings file its
// one --settings names, and answers a result.
func startOn(t *testing.T, release string, req sandbox.RunRequest) startedOn {
	t.Helper()
	runner, box := realBox(t)
	p := executor.PathsFor(box)
	record := t.TempDir()
	writeBoxStandIn(t, box, p.BinDir()+"/claude", "#!/bin/sh\n"+
		`[ "$1" = --version ] && { echo `+shellword.Quote(release)+`; exit 0; }`+"\n"+
		`d=`+shellword.Quote(record)+"\n"+
		`for a in "$@"; do printf '%s\n' "$a"; done > "$d/argv"`+"\n"+
		`prev=; for a in "$@"; do [ "$prev" = --settings ] && cp "$a" "$d/settings.json"; prev=$a; done`+"\n"+
		`echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`+"\n")
	waitRun(t, runner, box, req)
	argv := lines(t, filepath.Join(record, "argv"))
	if n := strings.Count(strings.Join(argv, "\n"), "--settings"); n != 1 {
		t.Fatalf("the harness was handed %d settings files, want one (argv %q)", n, argv)
	}
	var settings map[string]json.RawMessage
	readJSON(t, filepath.Join(record, "settings.json"), &settings)
	return startedOn{argv: argv, paths: p, named: after(argv, "--settings"), settings: settings}
}

// A RUN THAT CARRIES THE ENGINE'S HOOKS NEVER SWITCHES HOOKS ON: from 2.1.118,
// which runs the skills' plugin, the harness is handed every run's settings,
// or the notes' where it starts those, and neither holds `disableAllHooks`. A
// `false` there would win over the home's and the repository's own `true` and
// run their hooks where a person's session runs none; a box switching hooks
// off refuses the run instead ([TestClaudeCodesHooksCannotBeSwitchedOffUnseen]).
// Played on a real box, the harness a stand-in that keeps the file its
// --settings names.
//
// Mutation: write disableAllHooks false into the settings a hooked run is
// handed, or hand it settings of its own, and a row goes red.
func TestARunThatCarriesTheEnginesHooksNeverSwitchesHooksOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		release       string
		steer         sandbox.SteerWiring
		notes, pinned bool
	}{
		"at the skills' floor": {"2.1.118 (Claude Code)", sandbox.SteerWiring{}, false, false},
		"wired to none":        {"2.1.310 (Claude Code)", sandbox.SteerWiring{}, false, true},
		"wired to its notes, on a release that reads them": {"2.1.310 (Claude Code)", steerWiring, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := startOn(t, tc.release, sandbox.RunRequest{Brief: "x", System: "be careful", Steer: tc.steer,
				Skills: handedSkills(), SkillLoads: skillWiring()})
			if !slices.Contains(run.argv, "--plugin-dir") {
				t.Fatalf("the run was started without its skills' plugin (argv %q)", run.argv)
			}
			want := run.paths.ClaudeSettings()
			if tc.notes {
				want = run.paths.ClaudeNotesSettings()
			}
			if tc.pinned {
				want = pinnedOf(run.paths, want)
			}
			if run.named != want {
				t.Errorf("the harness was handed %q, want %q (argv %q)", run.named, want, run.argv)
			}
			if on, set := run.settings["disableAllHooks"]; set {
				t.Errorf("the settings of a run carrying the engine's hooks hold disableAllHooks %s, which "+
					"runs the home's and the repository's hooks where their own settings switch them off", on)
			}
			if days := string(run.settings["cleanupPeriodDays"]); days != "36500" {
				t.Errorf("the settings hold cleanupPeriodDays %q, want 36500", days)
			}
		})
	}
}

// A RUN THAT CARRIES NO HOOK OF THE ENGINE'S LEAVES HOOKS AS THE REPOSITORY SETS
// THEM: its settings hold the retention and no `disableAllHooks`, which would
// switch the repository's own hooks on for nothing. Such a run is handed no
// skills and wired to none below the checkouts' floor (a box with the note
// helper starts the checkouts' hook from it), wired to its notes on a release
// that does not read them, or handed advisory skills below the skills' floor.
//
// Mutation: write disableAllHooks into every run's settings, or add the
// plugin whatever the release, and a row goes red.
func TestARunThatCarriesNoHookOfTheEnginesLeavesHooksAsTheyAre(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		release string
		steer   sandbox.SteerWiring
		skills  []sandbox.Skill
		pinned  bool
	}{
		"handed no skills, wired to none":       {"2.1.309 (Claude Code)", sandbox.SteerWiring{}, nil, false},
		"handed no skills, on an older release": {"2.1.150 (Claude Code)", sandbox.SteerWiring{}, nil, false},
		"handed advisory skills, below the skills' floor": {"2.1.117 (Claude Code)", sandbox.SteerWiring{},
			handedSkills()[1:], false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := sandbox.RunRequest{Brief: "x", System: "be careful", Steer: tc.steer}
			if tc.skills != nil {
				req.Skills, req.SkillLoads = tc.skills, skillWiring()
			}
			run := startOn(t, tc.release, req)
			if slices.Contains(run.argv, "--plugin-dir") {
				t.Fatalf("the run was started with a plugin (argv %q)", run.argv)
			}
			want := run.paths.ClaudeSettings()
			if tc.pinned {
				want = pinnedOf(run.paths, want)
			}
			if run.named != want {
				t.Errorf("the harness was handed %q, want every run's settings, %q", run.named, want)
			}
			if on, set := run.settings["disableAllHooks"]; set {
				t.Errorf("the settings of a run carrying no hook of the engine's hold disableAllHooks %s, "+
					"which switches the repository's own hooks on", on)
			}
			if days := string(run.settings["cleanupPeriodDays"]); days != "36500" {
				t.Errorf("the settings hold cleanupPeriodDays %q, want 36500", days)
			}
		})
	}
}

// writesRecorded is a fake box that records the path of every file written to it.
type writesRecorded struct {
	*sandbox.FakeSandbox
	written []string
}

func (b *writesRecorded) WriteFile(ctx context.Context, path string, content []byte) error {
	b.written = append(b.written, path)
	return b.FakeSandbox.WriteFile(ctx, path, content)
}

// WriteFileStaged records as WriteFile does: a home file's write takes it.
func (b *writesRecorded) WriteFileStaged(ctx context.Context, path string, content []byte, stage string) error {
	b.written = append(b.written, path)
	return b.FakeSandbox.WriteFileStaged(ctx, path, content, stage)
}

// ReplaceFileStaged records as WriteFile does: a setup step's file takes it.
func (b *writesRecorded) ReplaceFileStaged(ctx context.Context, path string, content []byte, stage string) error {
	b.written = append(b.written, path)
	return b.FakeSandbox.ReplaceFileStaged(ctx, path, content, stage)
}

// WriteOutsideStaged records as WriteFile does: a home file's write out of
// the home takes it.
func (b *writesRecorded) WriteOutsideStaged(ctx context.Context, path string, content io.Reader, stage string) error {
	b.written = append(b.written, path)
	return b.FakeSandbox.WriteOutsideStaged(ctx, path, content, stage)
}

// claudeSettingsSince is, for each key a run's settings may hold, the oldest
// Claude Code release read whose shipped settings schema declares it (the
// first that does, where the release before it was read too).
var claudeSettingsSince = map[string]string{
	// A whole number ≥ 0 in the schema of 0.2.116, the oldest read (its
	// changelog adds it in 0.2.117): older than any file's floor.
	"cleanupPeriodDays": "0.2.116",
	// The key is older, but the engine writes only mcp_tool hooks under it
	// (held below), which 2.1.118 first runs (its changelog:
	// "Hooks can now invoke MCP tools directly via `type: \"mcp_tool\"`").
	"hooks": "2.1.118",
	// In the schema of 1.0.61, the oldest read for it, which assigns it over
	// the process's environment as every later release does.
	"env": "1.0.61",
}

// NO SETTINGS FILE HOLDS A KEY NEWER THAN THE OLDEST RELEASE IT IS HANDED:
// print mode silently ignores a file holding a key it does not know, the
// retention with it. Every run's file is handed from 1.0.61, the first with
// --settings (none up to it starts a run, lacking --append-system-prompt-file,
// both read in its shipped code); the notes' from the first that reads a Stop hook's answer; each pinned
// copy from the later of its file's floor and the pin's. A key or file this
// case knows no release of goes red too.
//
// Mutation: write the hooks into every run's settings, and this goes red.
func TestNoSettingsFileHoldsAKeyNewerThanTheOldestReleaseItIsHanded(t *testing.T) {
	t.Parallel()
	b := &writesRecorded{FakeSandbox: sandbox.NewFakeSandbox("box-1")}
	p := executor.PathsFor(b)
	if _, err := claude().WriteConfig(t.Context(), b, sandbox.RunRequest{Brief: "x", Steer: steerWiring,
		Skills: handedSkills(), SkillLoads: skillWiring()}, executor.Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	// A pinned copy is handed from the later of its file's own floor and the
	// pin's ([claudePinGate] runs after the gates that choose the file).
	pinned := func(floor string) string {
		if executor.ReleaseAtLeast(floor, executor.ClaudeSettingsPinFloor) {
			return floor
		}
		return executor.ClaudeSettingsPinFloor
	}
	oldest := map[string]string{
		p.ClaudeSettings():            "1.0.61",
		p.ClaudeNotesSettings():       executor.ClaudeNotesFloor,
		p.ClaudeSettingsPinned():      pinned("1.0.61"),
		p.ClaudeNotesSettingsPinned(): pinned(executor.ClaudeNotesFloor),
	}
	held := map[string]bool{}
	for _, file := range b.written {
		if !strings.HasPrefix(filepath.Base(file), "claude-settings") {
			continue
		}
		floor, ok := oldest[file]
		if !ok {
			t.Errorf("the configuration writes %s, a settings file this case knows no oldest release of", file)
			continue
		}
		held[file] = true
		raw, err := b.ReadFile(t.Context(), file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var doc map[string]json.RawMessage
		if err = json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s is not JSON: %v\n%s", file, err, raw)
		}
		for key, value := range doc {
			since, known := claudeSettingsSince[key]
			if !known {
				t.Errorf("%s holds %q, whose first release this case has not read: read it in the "+
					"shipped code and add it", file, key)
				continue
			}
			if !executor.ReleaseAtLeast(floor, since) {
				t.Errorf("%s is handed to Claude Code %s and later, older than %s, the first whose settings "+
					"know %q: those would ignore the whole file, its retention with it", file, floor, since, key)
			}
			if key != "hooks" {
				continue
			}
			var hooks map[string][]struct {
				Hooks []struct {
					Type string `json:"type"`
				} `json:"hooks"`
			}
			if err = json.Unmarshal(value, &hooks); err != nil {
				t.Fatalf("the hooks of %s do not read: %v", file, err)
			}
			for event, matchers := range hooks {
				for _, matcher := range matchers {
					for _, hook := range matcher.Hooks {
						if hook.Type != "mcp_tool" {
							t.Errorf("%s holds a %s hook of type %q, whose first release this case has not read",
								file, event, hook.Type)
						}
					}
				}
			}
		}
	}
	for file := range oldest {
		if !held[file] {
			t.Errorf("the configuration of a run wired to its notes and handed skills wrote no %s", file)
		}
	}
}

// A CLAUDE CODE RUN'S PINNED SETTINGS HOLD ITS WORKFLOWS AS ITS ENTRY SAYS:
// every pinned settings copy, and every guarded copy a run handed the bridge
// gets in their place, pins CLAUDE_CODE_DISABLE_WORKFLOWS to 1 over a
// repository's own where the run is not offered them (its entry does not turn
// them on, or it has no turn cap), and names it not at all where it is.
//
// Mutation: pin either copy's switch whatever the entry says, pin it off the
// entry alone, or leave it off the guarded copies, and a case goes red.
func TestAClaudeRunsPinnedSettingsHoldItsWorkflowsSwitch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		workflows bool
		maxTurns  int
		on        bool
	}{
		{workflows: false, maxTurns: 5},
		{workflows: true, maxTurns: 5, on: true},
		{workflows: true, maxTurns: 0},
	} {
		on := tc.on
		b := sandbox.NewFakeSandbox("box-1")
		p := executor.PathsFor(b)
		if _, err := claude().WriteConfig(t.Context(), b, sandbox.RunRequest{Brief: "x", Workflows: tc.workflows,
			Limits: sandbox.Limits{MaxTurns: tc.maxTurns}, Steer: steerWiring, MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP,
				URL: "http://127.0.0.1:7/mcp/tok", AlwaysLoaded: true}}}, executor.Session{}, p); err != nil {
			t.Fatalf("WriteConfig: %v", err)
		}
		for _, file := range []string{p.ClaudeSettingsPinned(), p.ClaudeNotesSettingsPinned(),
			p.ClaudeSettingsGuarded(), p.ClaudeSettingsGuardedLine(), p.ClaudeNotesSettingsGuarded()} {
			raw, err := b.ReadFile(t.Context(), file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			var doc struct {
				Env map[string]*string `json:"env"`
			}
			if err = json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("%s is not JSON: %v", file, err)
			}
			got, named := doc.Env["CLAUDE_CODE_DISABLE_WORKFLOWS"]
			if named == on || !on && (got == nil || *got != "1") {
				t.Errorf("workflows %v at a turn cap of %d: %s names CLAUDE_CODE_DISABLE_WORKFLOWS %v (%v), "+
					"want it 1 off, unnamed on", tc.workflows, tc.maxTurns, file, named, got)
			}
		}
	}
}

// pinnedOf is the pinned copy of one of a run's settings files: the file a
// release that takes the pin is handed in its place ([claudePinGate]).
func pinnedOf(p executor.Paths, file string) string {
	return map[string]string{
		p.ClaudeSettings():      p.ClaudeSettingsPinned(),
		p.ClaudeNotesSettings(): p.ClaudeNotesSettingsPinned(),
	}[file]
}

// EVERY SETTINGS FILE HAS A PINNED COPY THAT HOLDS THE RUN'S SWITCHES OVER THE
// REPOSITORY'S. Claude Code applies each settings source's `env` once started, a
// checkout's `.claude/settings.json` before the run's --settings, so a
// repository could move what the wrapper pinned. Each file written has a pinned
// copy with the same settings and an `env` of exactly the pin: the resume's two
// switches blank (the next case's), DISABLE_AUTOUPDATER 1, workflows off and no
// ceiling on the background wait. Nothing of where the harness compacts.
// The file itself, which a release below the floor gets, holds none of them. Both
// hold the place the run's addresses are written over, and no other name.
//
// Mutation: drop or change a pinned copy's block, leave a name out rather than
// blank, or write the block into the file itself, and this goes red.
func TestEverySettingsFileHasAPinnedCopyHoldingTheRunsSwitches(t *testing.T) {
	t.Parallel()
	b := sandbox.NewFakeSandbox("box-1")
	p := executor.PathsFor(b)
	if _, err := claude().WriteConfig(t.Context(), b, sandbox.RunRequest{Brief: "x", Steer: steerWiring,
		Skills: handedSkills(), SkillLoads: skillWiring()}, executor.Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	pin := map[string]any{
		executor.ClaudeAddressHolder:                   "",
		"CLAUDE_CODE_RESUME_INTERRUPTED_TURN":          "",
		"CLAUDE_CODE_DISABLE_PRECOMPACT_SKIP":          "",
		"DISABLE_AUTOUPDATER":                          "1",
		"CLAUDE_CODE_DISABLE_WORKFLOWS":                "1",
		"CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS":         "0",
		"CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD": "1",
	}
	read := func(file string) map[string]any {
		raw, err := b.ReadFile(t.Context(), file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var doc map[string]any
		if err = json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s is not JSON: %v\n%s", file, err, raw)
		}
		return doc
	}
	for _, file := range []string{p.ClaudeSettings(), p.ClaudeNotesSettings()} {
		plain, pinned := read(file), read(pinnedOf(p, file))
		if env := plain["env"]; !reflect.DeepEqual(env, map[string]any{executor.ClaudeAddressHolder: ""}) {
			t.Errorf("%s holds env %v, want the addresses' place alone", file, env)
		}
		delete(plain, "env")
		if env := pinned["env"]; !reflect.DeepEqual(env, pin) {
			got, _ := json.Marshal(env)
			want, _ := json.Marshal(pin)
			t.Errorf("%s's pinned copy holds env %s, want exactly %s", file, got, want)
		}
		delete(pinned, "env")
		if !reflect.DeepEqual(pinned, plain) {
			got, _ := json.Marshal(pinned)
			want, _ := json.Marshal(plain)
			t.Errorf("%s's pinned copy holds %s beside its env, want the file's own settings %s", file, got, want)
		}
	}
}

// EVERY PINNED SETTINGS COPY BLANKS WHAT MOVES WHAT A RESUME HANDS ITS MODEL.
// A resumed run's script unsets CLAUDE_CODE_RESUME_INTERRUPTED_TURN and
// CLAUDE_CODE_DISABLE_PRECOMPACT_SKIP, but Claude Code applies every settings
// source's `env`, a checkout's `.claude/settings.json` among them, before print
// mode resumes, so a repository setting either would rerun the cut-off turn
// before the brief, or read a transcript past 5 MiB by another rule. Every
// pinned copy names both as the empty string, which both releases read as off;
// a name left out leaves the repository's value standing.
//
// Mutation: leave either name out of the pin, or write it with a value of its
// own, and this goes red.
func TestEveryPinnedSettingsCopyBlanksWhatMovesWhatAResumeHandsItsModel(t *testing.T) {
	t.Parallel()
	b := sandbox.NewFakeSandbox("box-1")
	p := executor.PathsFor(b)
	if _, err := claude().WriteConfig(t.Context(), b, sandbox.RunRequest{Brief: "x", Steer: steerWiring,
		Skills: handedSkills(), SkillLoads: skillWiring()}, executor.Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	for _, file := range []string{p.ClaudeSettingsPinned(), p.ClaudeNotesSettingsPinned()} {
		raw, err := b.ReadFile(t.Context(), file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var doc struct {
			Env map[string]string `json:"env"`
		}
		if err = json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s is not settings with a string env block: %v\n%s", file, err, raw)
		}
		for _, name := range []string{"CLAUDE_CODE_RESUME_INTERRUPTED_TURN", "CLAUDE_CODE_DISABLE_PRECOMPACT_SKIP"} {
			switch value, set := doc.Env[name]; {
			case !set:
				t.Errorf("%s leaves %s out of its env, so a repository's own settings can switch it on for a "+
					"resume", file, name)
			case value != "":
				t.Errorf("%s sets %s to %q, want it blank", file, name, value)
			}
		}
	}
}

// A RELEASE THAT TAKES THE PIN IS HANDED THE PINNED COPY OF THE FILE ITS GATES
// CHOSE: at 2.1.310 or later, or a version the script cannot read, the script
// names the pinned copy of whichever settings file the notes' gate
// chose; an older release gets the file itself, which it can validate.
// Under every sh a box may have.
//
// Mutation: drop the pin's gate, lower its floor, or drop one file's arm, and a
// row goes red.
func TestAReleaseThatTakesThePinIsHandedThePinnedCopy(t *testing.T) {
	t.Parallel()
	variants := []struct {
		name string
		req  sandbox.RunRequest
		file func(executor.Paths) string
	}{
		{"every run's", sandbox.RunRequest{Brief: "x"}, executor.Paths.ClaudeSettings},
		{"every run's, handed skills", sandbox.RunRequest{Brief: "x", Skills: handedSkills(), SkillLoads: skillWiring()},
			executor.Paths.ClaudeSettings},
		{"the notes'", sandbox.RunRequest{Brief: "x", Steer: steerWiring}, executor.Paths.ClaudeNotesSettings},
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		// The work directory a launch leaves, which the checkouts' gate holds the
		// home's CLAUDE.md in from 2.1.310; one per sh, the shells run at once.
		p := executor.Paths{Home: t.TempDir()}
		if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, v := range variants {
			script := scriptFor(claude(), v.req, p, "")
			for _, tc := range []struct {
				version string
				pinned  bool
			}{
				{"2.1.309 (Claude Code)", false},
				{"2.1.310 (Claude Code)", true},
				{"2.2.0 (Claude Code)", true},
				{"Claude Code, a version of its own", true},
			} {
				t.Run(v.name+" on "+tc.version, func(t *testing.T) {
					args, _ := scriptArgv(t, sh, script, tc.version)
					want := v.file(p)
					if tc.pinned {
						want = pinnedOf(p, want)
					}
					if n := strings.Count(strings.Join(args, "\n"), "--settings"); n != 1 ||
						after(args, "--settings") != want {
						t.Errorf("the harness was handed %d settings files, %q, want %q alone (argv %q)",
							n, after(args, "--settings"), want, args)
					}
				})
			}
		}
	})
}

// A RUN THAT RAN OUT OF CONTEXT IS TOLD FROM EVERY OTHER FAILED ONE, by the
// harness's own field first, because a failure's words can quote anything.
func TestAContextExhaustedRunIsToldByTheHarnesssField(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, line string
		want       bool
	}{
		{"the terminal reason", `{"type":"result","subtype":"success","is_error":true,` +
			`"terminal_reason":"prompt_too_long","result":"Prompt is too long"}`, true},
		{"automatic compaction thrashing", `{"type":"result","subtype":"success","is_error":true,` +
			`"terminal_reason":"rapid_refill_breaker","result":"Autocompact is thrashing: the context refilled ` +
			`to the limit within 3 turns of the previous compact, 3 times in a row."}`, true},
		{"the blocking limit", `{"type":"result","subtype":"success","is_error":true,` +
			`"terminal_reason":"blocking_limit","result":"Context limit reached"}`, true},
		{"the thrashing sentence, on a release with no terminal reason",
			`{"type":"result","subtype":"success","is_error":true,"result":"Autocompact is thrashing: ` +
				`the context refilled to the limit within 3 turns of the previous compact, 3 times in a row."}`, true},
		{"the sentence, on a release with no terminal reason",
			`{"type":"result","subtype":"success","is_error":true,"result":"Prompt is too long"}`, true},
		{"the API's sentence in errors", `{"type":"result","subtype":"error_during_execution","is_error":true,` +
			`"errors":["input length and max_tokens exceed context limit: 200000"]}`, true},
		{"the field outweighs a quotation", `{"type":"result","subtype":"success","is_error":true,` +
			`"terminal_reason":"api_error","result":"tool said: Prompt is too long"}`, false},
		{"another failure", `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"cap"}`, false},
		{"a run that succeeded and wrote the words",
			`{"type":"result","subtype":"success","is_error":false,"result":"Prompt is too long, I trimmed it"}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := claude().Parse([]byte(c.line)); got.ContextExhausted != c.want {
				t.Errorf("ContextExhausted = %v, want %v, on %s", got.ContextExhausted, c.want, c.line)
			}
		})
	}
}

// CLAUDE CODE'S FILE-HISTORY IS NAMED FILE-EDIT SNAPSHOTS, NEVER CHECKPOINTS,
// a word a reader would take for the engine's own take of a session while it
// works: every passage on `file-history/` (the pack's doc, the sandbox's list
// of what an archive never holds, and the page documenting the pack) names it
// file-edit snapshots, and none says checkpoint.
//
// Mutation: put "checkpoint" back in any of the three passages, or take
// file-history out of one, and this goes red.
func TestTheFileEditSnapshotsAreNamedSo(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	for _, rel := range []string{"internal/sandbox/executor/claudecode.go", "internal/sandbox/carry.go",
		"docs/concepts/code-sandbox.md"} {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		read := 0
		for _, passage := range passages(string(raw), strings.HasSuffix(rel, ".go")) {
			if !strings.Contains(passage, "file-history") {
				continue
			}
			read++
			if !strings.Contains(passage, "file-edit snapshot") {
				t.Errorf("%s speaks of file-history/ without naming it file-edit snapshots: %s", rel, passage)
			}
			if strings.Contains(strings.ToLower(passage), "checkpoint") {
				t.Errorf("%s calls something beside file-history/ a checkpoint: %s", rel, passage)
			}
		}
		if read == 0 {
			t.Errorf("%s says nothing of file-history/: the passage this holds was moved or reworded, so "+
				"this case reads nothing", rel)
		}
	}
}

// passages is text's paragraphs, each one line: for Go source, its comments' —
// each `//` line's text, a blank comment line or a line of code ending one —
// and for a page, its runs of lines that are not blank.
func passages(text string, goSource bool) []string {
	var (
		out []string
		cur []string
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.Join(cur, " "))
			cur = nil
		}
	}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if goSource {
			body, comment := strings.CutPrefix(line, "//")
			if body = strings.TrimSpace(body); !comment || body == "" {
				flush()
				continue
			}
			line = body
		} else if line == "" {
			flush()
			continue
		}
		cur = append(cur, line)
	}
	flush()
	return out
}

// A REQUEST THE PROVIDER REFUSED AS BUILT IS TOLD BY ITS STATUS, which the
// harness reports beside its failure flag and the provider's message as its
// result: such a run failed with that message as its error, named apart from
// every other failure. A spent plan, an outage and a context past its model's
// are not it.
//
// Mutation: read the sentence instead of the status, or drop the context
// exception, and a case goes red.
func TestARequestItsProviderRefusedIsToldByItsStatus(t *testing.T) {
	t.Parallel()
	const said = "API Error: 400 tools.88.custom.name: String should match pattern '^[a-zA-Z0-9_-]{1,128}$'"
	for _, c := range []struct {
		name, line string
		want       bool
	}{
		{"an invalid request", `{"type":"result","subtype":"success","is_error":true,"api_error_status":400,` +
			`"terminal_reason":"api_error","result":"` + said + `"}`, true},
		{"a request too large", `{"type":"result","subtype":"success","is_error":true,"api_error_status":413,` +
			`"result":"API Error: 413 request too large"}`, true},
		{"a spent plan", `{"type":"result","subtype":"success","is_error":true,"api_error_status":429,` +
			`"result":"You've hit your limit"}`, false},
		{"an outage", `{"type":"result","subtype":"success","is_error":true,"api_error_status":529,` +
			`"result":"API Error: 529 overloaded"}`, false},
		{"a context past its model's", `{"type":"result","subtype":"success","is_error":true,` +
			`"api_error_status":400,"terminal_reason":"prompt_too_long","result":"Prompt is too long"}`, false},
		{"the sentence with no status", `{"type":"result","subtype":"success","is_error":true,` +
			`"result":"` + said + `"}`, false},
		{"a run that succeeded and quoted it", `{"type":"result","subtype":"success","is_error":false,` +
			`"api_error_status":400,"result":"` + said + `"}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := claude().Parse([]byte(c.line))
			if got.RequestRefused != c.want {
				t.Errorf("RequestRefused = %v, want %v, on %s", got.RequestRefused, c.want, c.line)
			}
			if c.want && (got.Success || got.Error == "") {
				t.Errorf("a refused run is %+v, want a failure carrying the provider's message", got)
			}
		})
	}
}
