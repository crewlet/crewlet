package executor_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// box mints a fake sandbox with the shared plumbing installed, reading whole
// up to [boxReadCap] rather than the real 32 MiB, so a case going past the cap
// builds a mebibyte rather than thirty-two of them. Every case here sizes a
// file past the cap from [sandbox.FakeSandbox.ReadCap]; that real boxes read
// to MaxFileBytes is the file contract's to certify.
func box(t testing.TB, runner *executor.Runner) *sandbox.FakeSandbox {
	t.Helper()
	b := sandbox.NewFakeSandbox("box-1").CapReads(boxReadCap)
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	return b
}

func paths(b sandbox.Sandbox) executor.Paths { return executor.PathsFor(b) }

// boxReadCap is the whole-read cap of the box [box] mints: four times the
// record's bound ([sandbox.MaxRunTextBytes]), so a report past what the
// record keeps — which the runner must hand on whole — is still a file the
// box reads whole, as it is on a real one.
const boxReadCap = 4 * sandbox.MaxRunTextBytes

// ---------------------------------------------------------------------
// paths
// ---------------------------------------------------------------------

// A local backend runs many boxes on one filesystem; a shared work dir would
// have every run reading its neighbour's done marker.
func TestEveryArtefactPathIsUnderTheBoxsOwnHome(t *testing.T) {
	t.Parallel()
	b := sandbox.NewFakeSandbox("box-1")
	p := executor.PathsFor(b)
	for _, path := range []string{
		p.WorkDir(), p.Result(), p.Stream(), p.Err(), p.Done(), p.ExitCode(), p.MemoryBefore(), p.MemoryAfter(),
		p.MCPConfig(), p.Findings(), p.BinDir(),
		p.Brief(), p.System(), p.ClaudeNotesSystem(), p.ClaudeSettings(), p.ClaudeNotesSettings(),
		p.ClaudeHooksOff(), p.ClaudeHooksOffBy(), p.ClaudeSettingsPinned(), p.ClaudeNotesSettingsPinned(),
		p.ClaudeSettingsGuarded(), p.ClaudeSettingsGuardedLine(),
		p.ClaudeNotesSettingsGuarded(), p.ClaudeBridgeGuard(), p.ClaudeUnbridged(), p.ClaudeMarks(), p.CommitAttribution(),
		p.AttributionHook(), p.GitHooks(), p.ProgramStaging(),
		p.SessionRecord(), p.SessionCapture(), p.SessionCarried(), p.SessionStaging(), p.SessionDigests(),
		p.SessionPackStaging("a-pack"), p.SessionPackHeld("a-pack"), p.ClaudeConfigDir(), p.JobScript(),
		p.JobEnded(), p.SessionSave("node-a:a-taker", "a-save"), p.SessionSaveStaging("node-a:a-taker", "a-save"),
	} {
		if !strings.HasPrefix(path, b.Home()+"/") {
			t.Fatalf("%q is not under the box home %q", path, b.Home())
		}
	}
}

// ---------------------------------------------------------------------
// start
// ---------------------------------------------------------------------

func TestStartLaunchesDetachedAndWritesBothMarkers(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)

	handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "fix the flake"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if handle.CommandID == "" {
		t.Fatal("Start returned no handle — nothing could ever probe the job")
	}
	// The wrapper the job's shell sources: the harness's script run as a
	// file, and the redirections around it.
	script := lastBackground(t, b)
	for _, want := range []string{
		"sh " + shellword.Quote(p.HarnessScript()) + " ",
		// A headless agent must never block on input: its stdin is the
		// brief's file, which ends.
		"< " + shellword.Quote(p.Brief()),
		p.Stream(),   // stdout is the event stream
		p.Result(),   // its last line is the result
		p.Err(),      // stderr is the transcript fallback
		p.ExitCode(), // the crash explanation
		p.Done(),     // the completion signal
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("the launch script is missing %q:\n%s", want, script)
		}
	}
	// The marker must CARRY THE EXIT CODE, not be a zero-byte touch:
	// ReadFile answers the same for a missing and an empty file, so a
	// touched marker would read as "not written yet" forever. Twice —
	// once into the exit-code file, once into the marker.
	if got := strings.Count(script, "echo $code >"); got != 2 {
		t.Fatalf("the exit code is written %d times, want 2 (the code file and the marker):\n%s", got, script)
	}
}

// THE JOB STARTS WHERE THE BOX'S SETUP RAN: in no directory of its own, which
// every backend reads as the one default its setup commands run in too, so a
// repository a clone step checked out at ./<name> is at ./<name> to the agent
// (sandbox.TestSetupAndTheRunShareAWorkingDirectory holds the backend's half).
//
// Mutation: start the job in the box's home — red.
func TestTheJobStartsWhereTheSetupRan(t *testing.T) {
	t.Parallel()
	for _, runner := range []*executor.Runner{executor.NewClaudeCode(), executor.NewOpenCode()} {
		b := box(t, runner)
		if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "fix the flake"}); err != nil {
			t.Fatalf("%s: Start: %v", runner.Name(), err)
		}
		var jobs []sandbox.FakeExec
		for _, e := range b.Execs() {
			if e.Background {
				jobs = append(jobs, e)
			}
		}
		if len(jobs) != 1 || jobs[0].Cwd != "" {
			t.Errorf("%s started %+v, want one job, in the box's default directory", runner.Name(), jobs)
		}
	}
}

// An executable a setup step installs in the box's own bin directory only
// resolves ahead of the image's if that directory is first on the agent's PATH.
func TestTheBoxsBinDirectoryIsOnTheAgentsPath(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	script := startAndScript(t, runner, b, sandbox.RunRequest{Brief: "fix it"})
	if !strings.Contains(script, paths(b).BinDir()) || !strings.Contains(script, `:"$PATH"`) {
		t.Fatalf("the box's bin directory is not on PATH:\n%s", script)
	}
}

// The findings path is a property of the box, which the launch does not know —
// so the runner adds the report instruction, addressed at this box, and adds it
// to the run's STANDING instructions: it is how every run ends, not part of
// what this one was asked. A run whose launch gave it no system text of its own
// still gets it, on the same channel.
func TestTheReportInstructionForThisBoxIsAStandingInstruction(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	script := startAndScript(t, runner, b, sandbox.RunRequest{Brief: "fix the flake"})

	if brief, err := b.ReadFile(t.Context(), p.Brief()); err != nil || string(brief) != "fix the flake" {
		t.Fatalf("the brief was lost: %q (%v)", brief, err)
	}
	system, err := b.ReadFile(t.Context(), p.System())
	if err != nil || !strings.Contains(string(system), p.Findings()) {
		t.Fatalf("the agent was not told where to write its report (system text %q, %v)", system, err)
	}
	if strings.Contains(script, p.Findings()) || strings.Contains(script, "Before you finish") {
		t.Errorf("the report instruction rides the prompt the harness runs, not its system prompt:\n%s", script)
	}
	if !strings.Contains(script, "--append-system-prompt-file") {
		t.Errorf("the system text was written and never handed to the harness:\n%s", script)
	}
}

// A reused box carries the prior run's marker; uncleared, the poll fires at
// once and collect reads the old result. The last job's END RECORDS go too,
// each with the file it was written beside: a request read off its pid before
// this script publishes its own would reach another process, and its end
// record would be collected as this run's.
//
// Mutation: leave either record, or the file beside it, out of the clear, and
// its row goes red. Join the removal of every save's files, or of every pack's
// staging directory, to the statement before it by `&&`, or leave the work
// directory either names unquoted, and the clear no longer ends with the two
// removals as statements of their own.
func TestStartClearsThePriorRunsArtefacts(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Done(), "0")
	b.Put(p.Findings(), "the previous run's report")

	if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "second pass"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// The clear may first put back a home file a killed run left ([homeKeeper]).
	cleared := executor.ClearOf(t, b)
	if _, ok := executor.ClearedPaths(cleared); !ok || !strings.Contains(cleared, p.Done()) {
		t.Fatalf("the prior run's artefacts were never cleared: %s", cleared)
	}
	for _, want := range []string{
		p.Done(), p.ExitCode(), p.Result(), p.Stream(), p.Findings(),
		// The previous job's memory records, which would count its kills as this one's.
		p.MemoryBefore(), p.MemoryAfter(),
		// The previous run's instructions, which are not this run's — its
		// hooks name a bridge session its end closed.
		p.Brief(), p.System(), p.ClaudeNotesSystem(), p.ClaudeSettings(), p.ClaudeNotesSettings(),
		p.ClaudeHooksOff(), p.ClaudeHooksOffBy(), p.ClaudeSettingsPinned(), p.ClaudeNotesSettingsPinned(),
		p.ClaudeSettingsGuarded(), p.ClaudeSettingsGuardedLine(),
		p.ClaudeNotesSettingsGuarded(), p.ClaudeBridgeGuard(), p.ClaudeUnbridged(), p.ClaudeMarks(), p.OpenCodeConfig(),
		// And its MCP configuration under either token, which names a bridge
		// session that is over, and which this run's start writes as a new file.
		"'" + p.MCPConfig() + "'", "'" + p.MCPConfigFresh() + "'",
		// And its session's pieces: a run that packs nothing must never be
		// collected with the last run's capture as its own, nor restore the
		// last run's carried archive.
		p.SessionRecord(), p.SessionCapture(), p.SessionCarried(),
		// And the last job's end records, and what each was written beside.
		"'" + p.JobScript() + "'", "'" + p.JobScript() + ".next'", "'" + p.JobEnded() + "'",
		"'" + p.JobEnded() + ".next'",
	} {
		if !strings.Contains(cleared, want) {
			t.Fatalf("%q was not cleared: %s", want, cleared)
		}
	}
	// OpenCode's values and notes plugin, the commit attribution, the programs'
	// staging, and each harness's run skills with their load reporter are
	// DIRECTORIES, removed whole: a run with fewer than the last would keep the
	// last one's beside its own (a plugin nothing names, a hook crediting the
	// last run, loads reported to an endpoint that is over).
	removed, _ := executor.ClearedPaths(cleared)
	for _, dir := range []string{p.OpenCodeValues(), p.OpenCodeSteerPlugin(), p.CommitAttribution(),
		p.SessionStaging(), p.ProgramStaging(), p.ClaudeSkillsPlugin(), p.OpenCodeSkills(), p.OpenCodeSkillsPlugin()} {
		if !slices.Contains(removed, shellword.Quote(dir)) {
			t.Fatalf("the directory %q was not removed whole: %s", dir, cleared)
		}
	}
	// AND EVERY SAVE'S FILES, EVERY PACK ON DEMAND'S, EVERY END MARK'S
	// LEFTOVER, EVERY OPENCODE CALL'S MARKER AND EVERY KILLED WRITE'S FILE, whatever a run left at each (a directory too), by its pattern
	// in a statement of its own (joined by `&&`, one removal that failed would
	// keep them all), under the work directory quoted, so a home path holding a
	// space is never split into words.
	saves := "; rm -rf " + shellword.Quote(p.WorkDir()) + "/session-save*"
	packs := "; rm -rf " + shellword.Quote(p.WorkDir()) + "/session-pack-staging.*"
	marks := "; rm -rf " + shellword.Quote(p.WorkDir()) + "/.hold-ended-*"
	calls := "; rm -rf " + shellword.Quote(p.WorkDir()) + "/opencode-call-*"
	writes := "; rm -rf " + shellword.Quote(p.WorkDir()) + "/.crewlet-tmp-*; rm -rf " + shellword.Quote(p.WorkDir()) + "/.crewlet-write-*"
	if want := saves + packs + marks + calls + writes; !strings.HasSuffix(cleared, want) {
		t.Fatalf("the clear does not end with %q, every save's files, every pack's, every end mark's leftover, "+
			"every OpenCode call's marker and every killed write's file removed: %s", want, cleared)
	}
	// The CHECKOUT is left alone (that disk state is why a box is reused), and
	// so are the harness's own session store, which a run here continues, and
	// the digests of what it holds, without which an archive the box packed
	// itself would be restored over the copy that ran on past it.
	if strings.Contains(cleared, "/"+sandbox.WorkspaceSubdir) {
		t.Fatalf("the clear reached into the checkout: %s", cleared)
	}
	if strings.Contains(cleared, p.ClaudeConfigDir()) {
		t.Fatalf("the clear reached into the harness's own sessions: %s", cleared)
	}
	if strings.Contains(cleared, p.SessionDigests()) {
		t.Fatalf("the clear removed the digests of the sessions the box holds: %s", cleared)
	}
}

// ---------------------------------------------------------------------
// poll — the three signals
// ---------------------------------------------------------------------

func TestARunningJobIsNotDone(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	handle := start(t, runner, b)
	// The wrapper answers the liveness probe.
	b.ExecFunc = alive(true)

	state, err := runner.Poll(t.Context(), b, handle)
	if err != nil || state != sandbox.JobRunning {
		t.Fatalf("Poll = %v, %v; want a running job", state, err)
	}
}

func TestTheDoneMarkerEndsTheRun(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	handle := start(t, runner, b)
	b.ExecFunc = alive(true)
	b.Put(paths(b).Done(), "0")

	state, err := runner.Poll(t.Context(), b, handle)
	if err != nil || state != sandbox.JobEnded {
		t.Fatalf("Poll = %v, %v; want ended", state, err)
	}
}

// A SCRIPT WHOSE HARNESS IS OVER IS CLOSING, neither running nor ended: it has
// yet to read what the run spent and pack its session. Its own end is still its
// wrapper's marker, or its death.
//
// Mutation: read any marker as the wrapper's, or the harness's end as a run at
// work, and a case goes red.
func TestAScriptWhoseHarnessIsOverIsClosing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		alive bool
		want  sandbox.JobState
	}{{true, sandbox.JobClosing}, {false, sandbox.JobEnded}} {
		runner := executor.NewClaudeCode()
		b := box(t, runner)
		handle := start(t, runner, b)
		b.ExecFunc = alive(tc.alive)
		b.Put(paths(b).Done(), "harness-over\n")
		if state, err := runner.Poll(t.Context(), b, handle); err != nil || state != tc.want {
			t.Errorf("Poll of a script alive %v = %v, %v; want %v", tc.alive, state, err, tc.want)
		}
	}
}

// A zero-byte marker reads identically to a missing one, which is why the
// shell writes the exit code into it.
func TestAnEmptyMarkerIsNotACompletion(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	handle := start(t, runner, b)
	b.ExecFunc = alive(true)
	b.Put(paths(b).Done(), "")

	state, err := runner.Poll(t.Context(), b, handle)
	if err != nil || state != sandbox.JobRunning {
		t.Fatalf("Poll = %v, %v; an empty marker is indistinguishable from none", state, err)
	}
}

// The whole process group died before the tail echo ran. Without this the run
// hangs forever.
func TestADeadWrapperWithNoMarkerEndsTheRun(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	handle := start(t, runner, b)
	b.ExecFunc = alive(false)

	state, err := runner.Poll(t.Context(), b, handle)
	if err != nil || state != sandbox.JobEnded {
		t.Fatalf("Poll = %v, %v; want the dead job ended and collected", state, err)
	}
}

// lostBox is a box that says its job was lost with the engine that last saw it
// running, as a local box does once its engine's restart killed it — writing
// the done marker as the box is asked, where marked says to: a wrapper that
// finished between the poll's first read and the box's answer.
type lostBox struct {
	*sandbox.FakeSandbox
	marker string
}

func (b *lostBox) Job(context.Context, string) (sandbox.JobState, error) {
	if b.marker != "" {
		b.Put(paths(b).Done(), b.marker)
	}
	return sandbox.JobLost, nil
}

// A JOB ITS BOX SAYS WAS LOST IS LOST, NOT ENDED: it went with the engine that
// last saw it running, mid-step, and what it left is no result — so the poll
// says so, and the waiter has its round carried on rather than collected. SO IS
// ONE WHOSE HARNESS WAS OVER: its script had yet to pack its session.
//
// Mutation: answer every job that is not running as ended, or read the
// harness's end as the wrapper's, and a job its engine's restart killed is
// collected as the round's result.
func TestAJobItsBoxSaysWasLostIsLost(t *testing.T) {
	t.Parallel()
	for _, marker := range []string{"", "harness-over\n"} {
		runner := executor.NewClaudeCode()
		b := &lostBox{FakeSandbox: box(t, runner), marker: marker}
		handle := start(t, runner, b.FakeSandbox)
		if state, err := runner.Poll(t.Context(), b, handle); err != nil || state != sandbox.JobLost {
			t.Errorf("Poll of a job whose marker holds %q = %v, %v; want the job lost", marker, state, err)
		}
	}
}

// A JOB THAT WROTE ITS MARKER AS IT WAS ASKED ABOUT FINISHED: the wrapper
// writes the marker and exits, and one that did both between the poll's read
// and the box's answer is a job that ended, whatever the box then says of its
// process.
//
// Mutation: drop the second read of the marker, and a run that finished is
// started again.
func TestALostJobWhoseMarkerIsThereAfterAllEnded(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := &lostBox{FakeSandbox: box(t, runner), marker: "0"}
	handle := start(t, runner, b.FakeSandbox)

	state, err := runner.Poll(t.Context(), b, handle)
	if err != nil || state != sandbox.JobEnded {
		t.Fatalf("Poll = %v, %v; want the job that wrote its marker ended", state, err)
	}
}

// A genuinely hung-but-alive process is indistinguishable from a working one
// without a timer, and imposing one is exactly what this design refuses.
func TestAnAliveWrapperKeepsWaitingHoweverLong(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	handle := start(t, runner, b)
	b.ExecFunc = alive(true)

	for range 100 {
		if state, _ := runner.Poll(t.Context(), b, handle); state.Over() {
			t.Fatal("a live job was declared finished")
		}
	}
}

// An unreadable probe is not proof of death; collecting on one would read a
// partial result from a job that is still working.
func TestAnUnreadableLivenessProbeIsNotACompletion(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	handle := start(t, runner, b)
	b.ExecFunc = func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, context.DeadlineExceeded
	}
	state, err := runner.Poll(t.Context(), b, handle)
	if err != nil || state != sandbox.JobRunning {
		t.Fatalf("Poll = %v, %v; want the next tick to ask again", state, err)
	}
}

// ---------------------------------------------------------------------
// collect
// ---------------------------------------------------------------------

// The report survives a run whose streamed message was lost and one that
// parsed to no text at all, so it wins.
func TestTheFindingsFileIsTheResultCarrierOfRecord(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Result(), `{"type":"result","result":"streamed summary","subtype":"success"}`)
	b.Put(p.Findings(), "Outcome: succeeded\nOpened https://github.com/acme/api/pull/42")
	b.Put(p.ExitCode(), "0")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !strings.Contains(res.Text, "Outcome: succeeded") {
		t.Fatalf("the report did not win: %q", res.Text)
	}
	if !res.Success {
		t.Fatal("a written report on a clean exit did not read as success")
	}
	if len(res.DeliveredRefs) != 1 || !strings.Contains(res.DeliveredRefs[0], "/pull/42") {
		t.Fatalf("the delivered ref was not scraped: %v", res.DeliveredRefs)
	}
}

// A report plus a crash is a partial run, not a success.
func TestACrashOverridesTheReportsSuccessSignal(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Findings(), "Outcome: partial")
	b.Put(p.ExitCode(), "137")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Success {
		t.Fatal("a run killed mid-flight reported success because it had written a report")
	}
}

// A silent stall must report a real failure, not an empty success.
func TestARunThatProducedNothingReportsWhyRatherThanStallingSilently(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Err(), "claude: command not found")
	b.Put(p.ExitCode(), "127")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Success {
		t.Fatal("a run that produced nothing reported success")
	}
	if !strings.Contains(res.Error, "127") || !strings.Contains(res.Error, "command not found") {
		t.Fatalf("the failure does not say what happened: %q", res.Error)
	}
}

// THE ERROR STREAM IS THE TRANSCRIPT ONLY WHERE THE STREAM SAYS NOTHING: a
// harness that never got as far as streaming, which says why on stderr. Claude
// Code in print mode under `--output-format json` writes nothing to stderr.
func TestTheTranscriptFallsBackToStderrWhereTheStreamSaysNothing(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Err(), "error: unknown option '--output-formt'")
	b.Put(p.ExitCode(), "1")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Transcript != "error: unknown option '--output-formt'" {
		t.Fatalf("transcript = %q; want what the harness said before it could stream", res.Transcript)
	}
}

// Everything collected came out of a box whose environment holds the seat's
// credentials, and everything returned reaches a model, a store and a screen.
func TestEverythingCollectedIsRedacted(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	secret := "ghp_" + strings.Repeat("b", 36)
	b.Put(p.Findings(), "cloned with "+secret+"\nDelivered: "+secret)
	b.Put(p.Err(), "git clone https://"+secret+"@example.com/acme/api")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(res.DeliveredRefs) != 1 {
		t.Fatalf("refs = %q, want the one the report named", res.DeliveredRefs)
	}
	for name, field := range map[string]string{
		"text": res.Text, "transcript": res.Transcript, "error": res.Error,
		"delivered ref": res.DeliveredRefs[0],
	} {
		if strings.Contains(field, secret) {
			t.Fatalf("a credential survived in %s: %q", name, field)
		}
	}
}

// THE SHELLS A RUN'S END STOPPED REACH THE NEXT TURN'S PROMPT WITH NO CREDENTIAL,
// a command that holds one where its name is cut included: half a credential is
// none a redactor knows.
//
// Mutations, each red: leave the names as the stream holds them; redact them
// once cut; drop them from the collection.
func TestTheShellsACollectionNamesHoldNoCredential(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "claude-code-2.1.310", "shell.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	secret := "ghp_" + strings.Repeat("b", 36)
	for name, command := range map[string]string{
		"in its name": "sleep 100000 # " + secret,
		"at its cut":  "sleep 100000 # " + strings.Repeat("x", sandbox.MaxShellNameRunes-25) + " " + secret,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewClaudeCode()
			b := box(t, runner)
			p := paths(b)
			stream := strings.ReplaceAll(string(raw), "sleep 100000", command)
			b.Put(p.Stream(), stream)
			b.Put(p.Result(), stream[strings.LastIndex(strings.TrimSpace(stream), "\n")+1:])
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if len(res.ShellsStopped) != 1 || res.ShellsStoppedMore != 0 || !strings.HasPrefix(res.ShellsStopped[0], "sleep 100000 # ") {
				t.Fatalf("the run names the shells %q and %d more, want the one its main agent left", res.ShellsStopped, res.ShellsStoppedMore)
			}
			if strings.Contains(res.ShellsStopped[0], secret[:8]) {
				t.Errorf("a credential survived in a shell's name: %q", res.ShellsStopped[0])
			}
		})
	}
}

// THE TRANSCRIPT LEAVES THE RUNNER REDACTED, AND WHOLE WHERE THE FAILURE BOUND
// HOLDS IT. The error stream is read once, for the failure and the transcript
// alike, to that bound, which sits within the record's; a runner that cut a
// transcript shorter would decide by position what of the log a reader sees.
func TestTheTranscriptLeavesTheRunnerWholeAndRedacted(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	secret := "sk-ant-" + strings.Repeat("Q7", 20)
	// Just inside the failure bound the stream is read to.
	stderr := "start " + secret + "\n" + strings.Repeat("日", (sandbox.MaxFailureBytes-4096)/3) + "\nTHE CONCLUSION"
	b.Put(p.Findings(), "Outcome: succeeded")
	b.Put(p.Err(), stderr)

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if strings.Contains(res.Transcript, secret) {
		t.Error("a credential left the runner unredacted")
	}
	if !strings.HasPrefix(res.Transcript, "start ") || !strings.HasSuffix(res.Transcript, "THE CONCLUSION") ||
		len(res.Transcript) < len(stderr)-len(secret) {
		t.Errorf("the transcript is %d bytes opening %.20q; want the whole of it", len(res.Transcript), res.Transcript)
	}
	if !utf8.ValidString(res.Transcript) {
		t.Error("the transcript is not valid UTF-8")
	}
}

// A crash explains itself at the bottom, so the failure a run that produced
// nothing reports is its WHOLE stderr behind its exit status wherever the
// failure bound holds it: nothing condenses a failure, so the runner's bound is
// the most of it the run's record carries.
func TestACrashDetailIsCarriedWholeBehindItsStatus(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	// Just inside the failure bound the runner reads the stream to.
	stderr := strings.Repeat("noise\n", (sandbox.MaxFailureBytes-1024)/6) + "FATAL: migrations/0007.sql is missing"
	b.Put(p.Err(), stderr)
	b.Put(p.ExitCode(), "1")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	// The harness produced no output, so its own "no output" is the middle part.
	want := "the harness exited with status 1:\nthe harness produced no output:\n" + stderr
	if res.Error != want {
		t.Errorf("the failure is %d bytes opening %.80q, want the status, the harness's error and "+
			"the whole stderr (%d bytes)", len(res.Error), res.Error, len(want))
	}
}

// THE HARNESS'S OWN ERROR SURVIVES A STDERR, ahead of it: a run that hit its
// turn cap and printed one deprecation warning fails for the cap, not the
// warning.
func TestTheHarnessErrorIsNotReplacedByItsStderr(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Result(), `{"type":"result","subtype":"error_max_turns","is_error":false,`+
		`"errors":["Reached maximum number of turns (30)"]}`)
	b.Put(p.Err(), "warning: a deprecated flag")
	b.Put(p.ExitCode(), "0")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Error != "error_max_turns: Reached maximum number of turns (30):\nwarning: a deprecated flag" {
		t.Errorf("failure = %q, want the harness's error and then the stderr", res.Error)
	}
}

// THE REPORT LEAVES THE RUNNER WHOLE. It is what the run's reviewer judges the
// round on, and a cut keeping its head reads as the whole report; the
// coordinator holds it to the record's bound by condensing it.
func TestTheReportLeavesTheRunnerWhole(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	// Past the record's bound, which the runner leaves to the coordinator,
	// and inside the cap the box reads a report to.
	report := "Outcome: succeeded\n" + strings.Repeat("detail\n", sandbox.MaxRunTextBytes/7+1024)
	b.Put(p.Findings(), report)
	b.Put(p.Result(), `{"type":"result","subtype":"success","result":"done"}`)
	b.Put(p.ExitCode(), "0")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Text != strings.TrimSpace(report) {
		t.Errorf("the report is %d bytes, want the whole %d", len(res.Text), len(strings.TrimSpace(report)))
	}
	if !res.Success {
		t.Error("a long report stopped reading as a success")
	}
}

// ---------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------

func start(t *testing.T, r *executor.Runner, b *sandbox.FakeSandbox) sandbox.RunHandle {
	t.Helper()
	handle, err := r.Start(t.Context(), b, sandbox.RunRequest{Brief: "do the work"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return handle
}

// startAndScript starts req's run and answers both files its job runs: the
// wrapper ([lastBackground]), then the harness's script it runs
// ([harnessScriptOf]).
func startAndScript(t *testing.T, r *executor.Runner, b *sandbox.FakeSandbox, req sandbox.RunRequest) string {
	t.Helper()
	if _, err := r.Start(t.Context(), b, req); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return lastBackground(t, b) + "\n" + harnessScriptOf(t, b)
}

// alive answers the kill -0 probe.
func alive(yes bool) func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if strings.HasPrefix(cmd, "kill -0 ") && !yes {
			return sandbox.ExecResult{ExitCode: 1}, nil
		}
		return sandbox.ExecResult{}, nil
	}
}

// lastBackground is the script the fake was asked to run detached: the file
// its login shell sources ([executor.Paths.Launch]).
func lastBackground(t *testing.T, b *sandbox.FakeSandbox) string {
	t.Helper()
	if len(b.Background()) == 0 {
		t.Fatal("nothing was started in the background")
	}
	script, err := b.ReadFile(t.Context(), paths(b).Launch())
	if err != nil || len(script) == 0 {
		t.Fatalf("the started job's script reads %d bytes (%v), want it written", len(script), err)
	}
	return string(script)
}

// harnessScriptOf is the harness's script the started job's wrapper runs
// ([executor.Paths.HarnessScript]).
func harnessScriptOf(t *testing.T, b *sandbox.FakeSandbox) string {
	t.Helper()
	script, err := b.ReadFile(t.Context(), paths(b).HarnessScript())
	if err != nil || len(script) == 0 {
		t.Fatalf("the harness's script reads %d bytes (%v), want it written", len(script), err)
	}
	return string(script)
}

// containerLike is a box whose network is not the engine host's, as a
// container box's is: it names the host by alias.
type containerLike struct {
	*sandbox.FakeSandbox
}

func (containerLike) EngineHost() string { return "host.docker.internal" }

// THE HARNESS DIALS ITS SERVERS FROM INSIDE THE BOX, so its config names the
// engine host as the box reaches it: a container's 127.0.0.1 is its own
// loopback. Every run's config comes through Start, so the translation is
// there and only there.
func TestTheBoxsConfigNamesTheEngineHostAsTheBoxReachesIt(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := containerLike{sandbox.NewFakeSandbox("box-1").CapReads(boxReadCap)}
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	servers := map[string]sandbox.MCPServer{
		"crewlet": {Name: "crewlet", Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:8000/mcp/tok"},
	}
	if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "b", MCPServers: servers}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	body, err := b.ReadFile(t.Context(), paths(b).MCPConfig())
	if err != nil {
		t.Fatalf("reading the MCP config: %v", err)
	}
	if !strings.Contains(string(body), "http://host.docker.internal:8000/mcp/tok") ||
		strings.Contains(string(body), "127.0.0.1") {
		t.Fatalf("the box's MCP config does not name the engine host by its alias:\n%s", body)
	}
	if servers["crewlet"].URL != "http://127.0.0.1:8000/mcp/tok" {
		t.Fatalf("the caller's servers were rewritten: %q", servers["crewlet"].URL)
	}
}

// THE NOTES ROUTE IS DIALLED FROM INSIDE THE BOX TOO: OpenCode's plugin polls
// it by URL rather than through the MCP server Claude Code's hooks name, so
// Start translates it like the servers' own; left as the host's loopback, a
// container box's plugin would poll the container and its run read no note.
//
// Mutation: drop the notes route's translation from Start, and the plugin's
// route names 127.0.0.1.
func TestTheBoxsNotesRouteNamesTheEngineHostAsTheBoxReachesIt(t *testing.T) {
	t.Parallel()
	runner := executor.NewOpenCode()
	b := containerLike{sandbox.NewFakeSandbox("box-1").CapReads(boxReadCap)}
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	const route = "http://127.0.0.1:8000/mcp/tok/steer"
	req := sandbox.RunRequest{Brief: "b",
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: route}}
	if _, err := runner.Start(t.Context(), b, req); err != nil {
		t.Fatalf("Start: %v", err)
	}
	raw, err := b.ReadFile(t.Context(), paths(b).OpenCodeConfig())
	if err != nil {
		t.Fatalf("reading the configuration: %v", err)
	}
	var cfg struct {
		Plugins []openCodePlugin `json:"plugins"`
	}
	if err = json.Unmarshal(raw, &cfg); err != nil || len(runPlugins(cfg.Plugins)) != 1 {
		t.Fatalf("the configuration names no notes plugin (%v):\n%s", err, raw)
	}
	steer := runPlugins(cfg.Plugins)[0]
	file, ok := referencedPath(steer.Options.URL)
	if !ok {
		t.Fatalf("the plugin's route is %q, want a reference to a file", steer.Options.URL)
	}
	value, err := b.ReadFile(t.Context(), file)
	if err != nil {
		t.Fatalf("reading the route's file: %v", err)
	}
	if got := strings.TrimSpace(string(value)); got != "http://host.docker.internal:8000/mcp/tok/steer" {
		t.Fatalf("the plugin polls %q, want the engine host by its alias", got)
	}
	if req.Steer.URL != route {
		t.Fatalf("the caller's wiring was rewritten: %q", req.Steer.URL)
	}
}

// A RUN CONTINUING A SESSION CARRIES EVERY BRIEF ITS BOX MAY HAND INSTEAD: the
// fresh brief, and the one told under a refusal where the run carries one, each
// written where its script reads it; a run that continues nothing writes
// neither, and one handed no refused telling writes none.
//
// Mutation: write the refused brief nowhere, or for a run that continues
// nothing, and a case goes red.
func TestARunContinuingASessionCarriesEveryBriefItsBoxMayHand(t *testing.T) {
	t.Parallel()
	const session = "0b5e0000-0000-4000-8000-0000000000b1"
	for name, tc := range map[string]struct {
		req            sandbox.RunRequest
		fresh, refused string
	}{
		"continuing, both told": {req: sandbox.RunRequest{Brief: "carry on", Resume: session,
			FreshBrief: "start over", RefusedBrief: "start over, refused"},
			fresh: "start over", refused: "start over, refused"},
		"continuing, no refusal told": {req: sandbox.RunRequest{Brief: "carry on", Resume: session,
			FreshBrief: "start over"}, fresh: "start over"},
		"continuing nothing": {req: sandbox.RunRequest{Brief: "fix it", RefusedBrief: "start over, refused"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewHermes()
			b := box(t, runner)
			p := paths(b)
			if _, err := runner.Start(t.Context(), b, tc.req); err != nil {
				t.Fatalf("Start: %v", err)
			}
			fresh, _ := b.ReadFile(t.Context(), p.FreshBrief())
			refused, _ := b.ReadFile(t.Context(), p.RefusedBrief())
			if string(fresh) != tc.fresh || string(refused) != tc.refused {
				t.Errorf("the box holds fresh %q and refused %q, want %q and %q", fresh, refused, tc.fresh, tc.refused)
			}
		})
	}
}

// A RUNNER REFUSES A SESSION AT ITS SCRIPT UNDER ITS OWN LOSS, and the box's
// word on it is its session record's `refused` line: that loss where the line
// names it, none where it names another's, or nothing, as on a record not yet
// written. Hermes Agent's gate refuses a history past what it resumes
// (history_too_large), Antigravity CLI's a root its start no longer adds
// (roots_withheld); Claude Code's refuses none.
//
// Mutation: declare another runner's loss, or none, for either, read the word
// off another line, or believe a loss the runner does not refuse under, and a
// case goes red.
func TestARunnersRefusalIsItsRecordsWord(t *testing.T) {
	t.Parallel()
	for runner, want := range map[*executor.Runner]executorkeep.Loss{
		executor.NewHermes(): executorkeep.LossHistoryTooLarge, executor.NewAntigravityCLI(): executorkeep.LossRootsWithheld,
		executor.NewClaudeCode(): "",
	} {
		if got := runner.ResumeRefusal(); got != want {
			t.Errorf("%s refuses a resume under %q, want %q", runner.Name(), got, want)
		}
	}
	for name, tc := range map[string]struct {
		record string
		said   executorkeep.Loss
	}{
		"refused": {record: "id s\ncontinued no\nwhy past its frame\nrefused history_too_large\nrelease 0.23.3\n",
			said: executorkeep.LossHistoryTooLarge},
		"another's loss": {record: "id s\ncontinued no\nwhy past its frame\nrefused roots_withheld\nrelease 0.23.3\n"},
		"not refused":    {record: "id s\ncontinued no\nwhy its archive could not be restored\nrefused \nrelease 0.23.3\n"},
		"no record":      {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewHermes()
			b := box(t, runner)
			if tc.record != "" {
				if err := b.WriteFile(t.Context(), paths(b).SessionRecord(), []byte(tc.record)); err != nil {
					t.Fatal(err)
				}
			}
			said, err := runner.FellBackRefusal(t.Context(), b)
			if err != nil || said != tc.said {
				t.Errorf("the box says %q (%v), want %q", said, err, tc.said)
			}
		})
	}
}

// NO LAUNCH IS AN ARGUMENT: Start writes the run's wrapper to
// [executor.Paths.Launch] and the harness's script to
// [executor.Paths.HarnessScript], and hands the box's login shell a command
// sourcing the first, so no launch meets the one argument Linux takes
// (MAX_ARG_STRLEN, 128 KiB), which Claude Code's script passes at 140 KB under
// a home of 200 bytes. Nor does the script of any shell a command before it
// starts, under a home of 3,800 bytes or the longest a Codex run's socket allows.
//
// Mutation: hand the shell the script itself again, or the wrapper the
// harness's script, and every runner goes red.
func TestNoLaunchIsAnArgument(t *testing.T) {
	t.Parallel()
	long := "/" + strings.Repeat("h", 3799)
	for _, h := range executor.Registered() {
		homes, req := []string{"", long}, sandbox.RunRequest{Brief: "x"}
		if h.Name() == executor.CodexName {
			homes[1] = long[:executor.MaxCodexSocketPath-len(executor.Paths{}.CodexSocket())]
		}
		if s, ok := h.(interface{ HandsSkills() bool }); ok && s.HandsSkills() {
			req.Skills, req.SkillLoads = handedSkills(), skillWiring()
		}
		for _, home := range homes {
			t.Run(fmt.Sprintf("%s/home of %d bytes", h.Name(), len(home)), func(t *testing.T) {
				t.Parallel()
				runner := executor.New(h)
				// A script under the long home passes the default whole-read cap
				// (Muse Code's is 1.5 MB), which the box's own shell never meets.
				fake := box(t, runner).CapReads(16 << 20)
				// A machine the note helper is built for, which Codex's launch asks.
				fake.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
					if cmd == executor.NoteHelperUname {
						return sandbox.ExecResult{Stdout: "Linux x86_64\n"}, nil
					}
					return sandbox.ExecResult{}, nil
				}
				var b sandbox.Sandbox = fake
				if home != "" {
					b = homedAt{fake, home}
				}
				_, err := runner.Start(t.Context(), b, req)
				for _, e := range fake.Execs() {
					// The kernel counts the argument's closing NUL: 131,072 bytes is refused.
					if n := longestShellScript(e.Command); n >= 128<<10 {
						t.Errorf("a shell was started with a script of %d bytes, past the one argument Linux takes: %.200s",
							n, e.Command)
					}
				}
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				want := "sh -lc " + shellword.Quote(shellword.LoginPath+". "+shellword.Quote(paths(b).Launch()))
				if started := fake.Background(); len(started) != 1 || started[0] != want {
					t.Errorf("the box was handed %d job(s), %d bytes in all; want one, %q", len(started),
						len(strings.Join(started, "")), want)
				}
				launch, err := fake.ReadFile(t.Context(), paths(b).Launch())
				if err != nil {
					t.Fatalf("reading the wrapper: %v", err)
				}
				inner := "sh " + shellword.Quote(paths(b).HarnessScript()) + " <"
				if !strings.Contains(string(launch), inner) || !strings.Contains(string(launch), paths(b).Done()) {
					t.Errorf("the wrapper the job sources (%d bytes) does not run %q or never writes its done marker",
						len(launch), inner)
				}
				script, err := fake.ReadFile(t.Context(), paths(b).HarnessScript())
				if err != nil {
					t.Fatalf("reading the harness's script: %v", err)
				}
				if len(script) == 0 || strings.Contains(string(launch), string(script)) {
					t.Errorf("the harness's script (%d bytes) is not a file of its own", len(script))
				}
			})
		}
	}
}

// longestShellScript is the length of the longest script command hands a shell it
// starts, `sh -c '…'` or `sh -lc '…'`, as that shell reads it.
func longestShellScript(command string) (longest int) {
	for _, at := range regexp.MustCompile(`sh -l?c '`).FindAllStringIndex(command, -1) {
		n, rest, quoted := 0, command[at[1]:], true
		for quoted {
			held, after, _ := strings.Cut(rest, "'")
			rest, quoted = strings.CutPrefix(after, `\''`) // a quote of the script's own
			n += len(held)
			if quoted {
				n++
			}
		}
		longest = max(longest, n)
	}
	return longest
}

// homedAt is a box whose home is home, for a case about a long one.
type homedAt struct {
	*sandbox.FakeSandbox
	home string
}

func (b homedAt) Home() string { return b.home }
