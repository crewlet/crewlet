//go:build unix

package executor_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// pathBox is a box whose commands find the programs in bin first.
type pathBox struct {
	sandbox.Sandbox
	bin string
}

func (b pathBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return b.Sandbox.Exec(ctx, "PATH="+shellword.Quote(b.bin)+":$PATH\n"+cmd, opts)
}

// A RECORD OF WHAT A RUN SPENT THAT ITS SCRIPT CANNOT READ IS NEVER A LOWER
// FIGURE CALLED WHOLE: for every runner whose script, or whose count asked of
// the box, reads the harness's own files, a file or directory of them that is a
// pipe, a directory, a link or closed leaves the run collected, its spend marked
// short by a record refused, the record named withheld and its cap not held, and
// a live count asked of the box an error, never a lower count; the same run with
// its records as the harness left them is marked nothing of the kind. Each runs
// the runner's own script parts in a real box.
//
// Mutation: skip what is no plain file, let a failed read pass, or drop the
// collection's reading of the line, and a runner's rows go red.
func TestARecordAScriptCannotReadIsSaid(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	prereqtest.OnPath(t, "mkfifo", "the case stands a pipe for a record", "install coreutils")
	prereqtest.OnPath(t, "node", "Gemini CLI's helper runs on it", "install node")
	python := prereqtest.OnPath(t, "python3", "Hermes's count runs on it", "install python3")
	grokLine := func(id string) string {
		return `xai-grok-agent-host usage {"usage":{"invocationId":"` + id +
			`","usage":{"inputTokens":10,"outputTokens":1,"inputTokensDetails":{"cachedTokens":0}}}}` + "\n"
	}
	wire := `{"type":"usage.record","agentId":"main","usage":{"inputOther":7,"output":1},"usageScope":"turn"}` + "\n"
	// Each runner's records, by path, and the paths refused, one a row. A
	// day's or workspace's directory is closed alone, a link to one being
	// followed, and no directory stands for a directory: an empty one holds no
	// record, which is none refused.
	for _, c := range []struct {
		harness executor.Harness
		records func(p executor.Paths) map[string]string
		refused func(p executor.Paths) map[string]string
	}{
		{executor.Codex{}, func(p executor.Paths) map[string]string {
			return map[string]string{p.CodexSessions() + "/2026/11/25/rollout-2026-11-25T00-00-00-" + fixtureSession + ".jsonl": codexUsageRecord(5) + "\n"}
		}, func(p executor.Paths) map[string]string {
			return map[string]string{"its rollout": p.CodexSessions() + "/2026/11/25/rollout-2026-11-25T00-00-00-" + fixtureSession + ".jsonl",
				"its day": p.CodexSessions() + "/2026/11/25"}
		}},
		{executor.Copilot{}, func(p executor.Paths) map[string]string {
			return map[string]string{p.CopilotHome() + "/session-state/" + fixtureSession + "/events.jsonl": copilotUsage(5) + "\n"}
		}, func(p executor.Paths) map[string]string {
			dir := p.CopilotHome() + "/session-state/" + fixtureSession
			return map[string]string{"its journal": dir + "/events.jsonl", "its session": dir}
		}},
		{executor.GeminiCLI{}, func(p executor.Paths) map[string]string {
			return map[string]string{
				p.GeminiChats() + "/session-2026-11-25T00-00-" + fixtureSession[:8] + ".jsonl": `{"sessionId":"` + fixtureSession + `"}` +
					"\n" + geminiEntry("r1", `{"input":3,"output":1}`) + "\n",
				p.GeminiCount(): keptLine("1"),
			}
		}, func(p executor.Paths) map[string]string {
			return map[string]string{"its chat file": p.GeminiChats() + "/session-2026-11-25T00-00-" + fixtureSession[:8] + ".jsonl",
				"the earlier responses": p.GeminiUsageBefore()}
		}},
		{executor.Grok{}, func(p executor.Paths) map[string]string {
			return map[string]string{p.GrokDaemonLogs() + "/daemon-1-aa.log": grokLine("a"),
				p.GrokDaemonLogs() + "/daemon-2-bb.log": grokLine("b") + grokLine("c")}
		}, func(p executor.Paths) map[string]string {
			return map[string]string{"one of its logs": p.GrokDaemonLogs() + "/daemon-2-bb.log", "its logs": p.GrokDaemonLogs(),
				"the launch's sizes": p.GrokDaemonStart()}
		}},
		{executor.Hermes{}, func(p executor.Paths) map[string]string {
			return map[string]string{p.HermesRecord(): `{"turn_id":"t_1","finish_reason":"stop","usage":{"input_tokens":4,"output_tokens":1}}` + "\n",
				p.HermesRunStart(): "t 1\n", p.HermesCarry(): string(executor.HermesCarryScript)}
		}, func(p executor.Paths) map[string]string {
			return map[string]string{"its record": p.HermesRecord()}
		}},
		{executor.Kimi{}, func(p executor.Paths) map[string]string {
			agents := p.KimiSessions() + "/wd_1/session_1/agents"
			return map[string]string{agents + "/main/wire.jsonl": wire, agents + "/agent-0/wire.jsonl": wire}
		}, func(p executor.Paths) map[string]string {
			agents := p.KimiSessions() + "/wd_1/session_1/agents"
			return map[string]string{"a subagent's record": agents + "/agent-0/wire.jsonl", "its agents": agents,
				"its workspace":    p.KimiSessions() + "/wd_1",
				"the lines before": p.KimiLinesBefore()}
		}},
		{executor.Muse{}, func(p executor.Paths) map[string]string {
			dir := p.MuseSessions() + "/2026/11/25/" + fixtureSession
			return map[string]string{dir + "/session.jsonl": museEvent(1, "model_input_trace_recorded") + "\n",
				dir + "/subagent/t1/session.jsonl": museEvent(2, "model_completed") + "\n"}
		}, func(p executor.Paths) map[string]string {
			dir := p.MuseSessions() + "/2026/11/25/" + fixtureSession
			return map[string]string{"its thread": dir + "/session.jsonl", "its day": p.MuseSessions() + "/2026/11/25", "a subagent's record": dir + "/subagent/t1/session.jsonl",
				"its subagents": dir + "/subagent", "the lines before": p.MuseChildLines()}
		}},
	} {
		collect := func(t *testing.T, refuse func(executor.Paths) string) sandbox.Result {
			t.Helper()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			real, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = real.Close(t.Context()) })
			box := pathBox{real, t.TempDir()}
			p := executor.PathsFor(box)
			session := fixtureSession
			if c.harness.Name() == executor.KimiName {
				session = "session_1"
			}
			for path, content := range c.records(p) {
				if err := box.WriteFile(t.Context(), path, []byte(content)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if c.harness.Name() == executor.HermesName {
				executor.WriteHostProgram(t, filepath.Join(box.bin, "hermes"), "#!/bin/sh\nshift 4\nexec "+python+" \"$@\"\n")
				if err := os.MkdirAll(p.HermesHome(), 0o700); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.CommandContext(t.Context(), python, "-I", "-c", hermesStore, p.HermesStateDB()).CombinedOutput(); err != nil {
					t.Fatalf("writing the store: %v: %s", err, out)
				}
			}
			before, after := executor.RecordParts(t, c.harness, p, session)
			if refuse != nil {
				before += refuse(p) + "\n"
			}
			// A READ THAT WAITS on a pipe is ended here with whatever program of
			// the script waits, and fails the row.
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			script := exec.CommandContext(ctx, sh, "-c", "cd "+shellword.Quote(p.Home)+"\n"+before+after)
			script.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			script.Cancel = func() error { return syscall.Kill(-script.Process.Pid, syscall.SIGKILL) }
			added, err := script.Output()
			if err != nil {
				t.Fatalf("the script's parts failed: %v", err)
			}
			stream := requestStreams[c.harness.Name()](1)
			if c.harness.Name() != executor.GrokName && c.harness.Name() != executor.KimiName {
				stream = requestStreams[c.harness.Name()](0)
			}
			for path, content := range map[string]string{
				c.harness.Output(p).Stdout: stream + "\n" + string(added),
				p.Findings():               "Outcome: succeeded",
				p.ExitCode():               "0",
			} {
				if err := box.WriteFile(t.Context(), path, []byte(content)); err != nil {
					t.Fatal(err)
				}
			}
			runner := executor.New(c.harness)
			if executor.StoreCounted(c.harness) {
				// THE LIVE COUNT ASKS THE BOX ALONE, with no stream to say it.
				live, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 1000})).Read(t.Context(), box)
				if root := os.Geteuid() == 0; (err != nil) != (refuse != nil) && !root { // permissions close nothing to root.
					t.Errorf("the live count read %+v (%v); want an error where a record is refused, and none where none is", live, err)
				}
			}
			res, err := runner.Collect(t.Context(), box, sandbox.RunHandle{TurnCap: 1000}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v; want the run collected without the record", err)
			}
			return res
		}
		withheld := sandbox.Withholding{Piece: sandbox.WithheldRequestRecord, Reason: sandbox.WithheldRefused}
		whole := func(t *testing.T, res sandbox.Result) {
			t.Helper()
			if !res.Success || res.SpendGapWhy == types.SpendWhyRecordRefused || slices.Contains(res.Withheld, withheld) {
				t.Errorf("success %v (%q), marked %q (%q), withheld %v; want every record read", res.Success, res.Error,
					res.SpendGap, res.SpendGapWhy, res.Withheld)
			}
		}
		t.Run(c.harness.Name()+"/as the harness left them", func(t *testing.T) {
			t.Parallel()
			whole(t, collect(t, nil))
		})
		for what := range c.refused(executor.Paths{}) {
			for how, command := range unreadableBy {
				if (what == "its day" || what == "its workspace") && how != "closed" || how == "a directory" &&
					slices.Contains([]string{"its session", "its logs", "its agents", "its subagents"}, what) {
					continue
				}
				t.Run(c.harness.Name()+"/"+what+"/"+how, func(t *testing.T) {
					t.Parallel()
					res := collect(t, func(p executor.Paths) string {
						at := c.refused(p)[what]
						t.Cleanup(func() { _ = os.Chmod(at, 0o700) })
						return "set -- " + shellword.Quote(at) + "\n" + command
					})
					if how == "closed" && os.Geteuid() == 0 {
						whole(t, res) // permissions close nothing to root.
						return
					}
					want := types.SpendCut
					if res.InputTokens+res.OutputTokens+res.CacheReadTokens == 0 {
						want = types.SpendUnknown
					}
					if res.SpendGap != want || res.SpendGapWhy != types.SpendWhyRecordRefused {
						t.Errorf("charged %d in, %d out, marked %q (%q); want %q (%q)", res.InputTokens, res.OutputTokens,
							res.SpendGap, res.SpendGapWhy, want, types.SpendWhyRecordRefused)
					}
					if !slices.Contains(res.Withheld, withheld) {
						t.Errorf("withheld %v, want the record named", res.Withheld)
					}
					if res.Success || !strings.Contains(res.Error, "its requests were not counted") {
						t.Errorf("success %v (%q); want its cap not held", res.Success, res.Error)
					}
				})
			}
		}
	}
}
