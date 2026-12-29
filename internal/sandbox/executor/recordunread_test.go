//go:build unix

package executor_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	homeBox
	bin string
}

func (b pathBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return b.homeBox.Exec(ctx, "PATH="+shellword.Quote(b.bin)+":$PATH\n"+cmd, opts)
}

// A RECORD OF WHAT A RUN SPENT THAT ITS SCRIPT CANNOT READ IS NEVER A LOWER
// FIGURE CALLED WHOLE: for every runner whose script, or whose count asked of
// the box, reads the harness's own files, one of them a pipe, a directory, a
// link or closed leaves the run collected, its spend marked short, the record
// named withheld, its cap unheld unless a store count reading none of it
// counted its steps, and a live count that reads it an error, never a lower
// count. The records as the harness left them mark nothing, nor does its own
// directory of them kept as a link. Each runs the runner's own script parts.
//
// Mutation: skip what is no plain file, let a failed read or sort pass, drop the
// collection's reading, refuse a link at the harness's directory or follow one
// below it, have Hermes's count read again, or keep a cap unheld its store counted.
func TestARecordAScriptCannotReadIsSaid(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	prereqtest.OnPath(t, "mkfifo", "the case stands a pipe for a record", "install coreutils")
	python := prereqtest.OnPath(t, "python3", "Hermes's count runs on it", "install python3")
	// GROK'S LOGS AS 2.0.15 WRITES THEM: each request's agent step, then its usage,
	// its session named, by which a log kept outside the home is the run's.
	grokLine := func(id string) string {
		return `@anysphere/agent: Running step {"loop":"local_loop"}` + "\n" +
			`xai-grok-agent-host usage {"conversationId":"` + fixtureSession + `","usage":{"invocationId":"` + id +
			`","usage":{"inputTokens":10,"outputTokens":1,"inputTokensDetails":{"cachedTokens":0}}}}` + "\n"
	}
	rollout := `{"timestamp":"t","ordinal":5,"type":"token_usage_record","payload":{"turn_id":"t","response_id":"resp_5",` +
		`"usage":{"input_tokens":5,"output_tokens":1},"turn_token_usage":{"input_tokens":5,"output_tokens":1}}}` + "\n"
	spawned := `{"timestamp":"t","ordinal":1,"type":"token_usage_record","payload":{"thread_id":"c","turn_id":"ct",` +
		`"session_id":"` + fixtureSession + `","root_turn_id":"t","usage":{"input_tokens":3,"output_tokens":1},` +
		`"turn_token_usage":{"input_tokens":3,"output_tokens":1}}}` + "\n"
	child := strings.Replace(museEvent(2, "model_completed"), `"kind":"model_completed"`,
		`"kind":"model_completed","usage":{"input_tokens":9,"output_tokens":1}`, 1) + "\n"
	wire := `{"type":"usage.record","agentId":"main","usage":{"inputOther":7,"output":1},"usageScope":"turn"}` + "\n"
	// Each runner's records, by path, as the run writes them, what it is charged
	// of them, whole, the paths refused, one a row: a file's, or a directory's,
	// under a name ending in a slash, for which no directory stands: an empty one
	// holds no record, which is none refused; and what its store count reads,
	// for one counted off its store ([executor.StoreCounted]).
	for _, c := range []struct {
		harness executor.Harness
		in, out int
		records func(p executor.Paths) map[string]string
		refused func(p executor.Paths) map[string]string
		store   func(p executor.Paths) []string
	}{
		{executor.Codex{}, 8, 2, func(p executor.Paths) map[string]string {
			day := p.CodexSessions() + "/2026/11/25/rollout-2026-11-25T00-00-0"
			return map[string]string{day + "0-" + fixtureSession + ".jsonl": rollout, day + "1-" + codexSubAgent + ".jsonl": spawned}
		}, func(p executor.Paths) map[string]string {
			day := p.CodexSessions() + "/2026/11/25/rollout-2026-11-25T00-00-0"
			return map[string]string{"its rollout": day + "0-" + fixtureSession + ".jsonl",
				"a sub-agent's rollout": day + "1-" + codexSubAgent + ".jsonl",
				"its day/":              p.CodexSessions() + "/2026/11/25", "its sessions/": p.CodexSessions()}
		}, nil},
		{executor.Copilot{}, 5, 1, func(p executor.Paths) map[string]string {
			return map[string]string{p.CopilotHome() + "/session-state/" + fixtureSession + "/events.jsonl": copilotUsage(5) + "\n"}
		}, func(p executor.Paths) map[string]string {
			dir := p.CopilotHome() + "/session-state/" + fixtureSession
			return map[string]string{"its journal": dir + "/events.jsonl", "its session/": dir, "every session/": p.CopilotHome() + "/session-state"}
		}, nil},
		{executor.Grok{}, 30, 3, func(p executor.Paths) map[string]string {
			return map[string]string{p.GrokDaemonLogs() + "/daemon-1-aa.log": grokLine("a"),
				p.GrokDaemonLogs() + "/daemon-2-bb.log": grokLine("b") + grokLine("c")}
		}, func(p executor.Paths) map[string]string {
			return map[string]string{"one of its logs": p.GrokDaemonLogs() + "/daemon-2-bb.log", "its logs/": p.GrokDaemonLogs(),
				"the launch's sizes": p.GrokDaemonStart()}
		}, func(p executor.Paths) []string { return []string{p.GrokDaemonLogs(), p.GrokDaemonStart()} }},
		{executor.Hermes{}, 4, 1, func(p executor.Paths) map[string]string {
			return map[string]string{p.HermesRecord(): `{"turn_id":"t_1","finish_reason":"stop","usage":{"input_tokens":4,"output_tokens":1}}` + "\n",
				p.HermesRunStart(): "t 1\n", p.HermesCarry(): string(executor.HermesCarryScript)}
		}, func(p executor.Paths) map[string]string {
			return map[string]string{"its record": p.HermesRecord()}
		}, func(p executor.Paths) []string {
			return []string{p.HermesRunStart(), p.HermesStateDB(), p.HermesCarry()}
		}},
		{executor.Kimi{}, 14, 2, func(p executor.Paths) map[string]string {
			agents := p.KimiSessions() + "/wd_1/session_1/agents"
			return map[string]string{agents + "/main/wire.jsonl": wire, agents + "/agent-0/wire.jsonl": wire}
		}, func(p executor.Paths) map[string]string {
			agents := p.KimiSessions() + "/wd_1/session_1/agents"
			return map[string]string{"a subagent's record": agents + "/agent-0/wire.jsonl", "its agents/": agents,
				"its workspace/": p.KimiSessions() + "/wd_1", "its session/": p.KimiSessions() + "/wd_1/session_1",
				"a subagent/": agents + "/agent-0", "its sessions/": p.KimiSessions(),
				"the lines before": p.KimiLinesBefore()}
		}, nil},
		{executor.Muse{}, 9, 1, func(p executor.Paths) map[string]string {
			dir := p.MuseSessions() + "/2026/11/25/" + fixtureSession
			return map[string]string{dir + "/session.jsonl": museEvent(1, "model_input_trace_recorded") + "\n",
				dir + "/subagent/t1/session.jsonl": child}
		}, func(p executor.Paths) map[string]string {
			dir := p.MuseSessions() + "/2026/11/25/" + fixtureSession
			return map[string]string{"its thread": dir + "/session.jsonl", "its sessions/": p.MuseSessions(), "its day/": p.MuseSessions() + "/2026/11/25",
				"its year/": p.MuseSessions() + "/2026", "its session/": dir, "its task/": dir + "/subagent/t1", "a subagent's record": dir + "/subagent/t1/session.jsonl",
				"its subagents/": dir + "/subagent", "the lines before": p.MuseChildLines()}
		}, nil},
	} {
		// collect is the run collected: its records, an earlier run's where
		// earlier, then refuse, the shell that stands something else for the one
		// named what, with a bin of programs its scripts find first.
		collect := func(t *testing.T, earlier bool, what string, refuse func(p executor.Paths, bin string) string) sandbox.Result {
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
			box := pathBox{asHomeBox(real), t.TempDir()}
			p := executor.PathsFor(box)
			session := fixtureSession
			if c.harness.Name() == executor.KimiName {
				session = "session_1"
			}
			written := ""
			for path, content := range c.records(p) {
				written += "mkdir -p " + shellword.Quote(filepath.Dir(path)) + " && printf %s " + shellword.Quote(content) +
					" > " + shellword.Quote(path) + "\n"
			}
			if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if c.harness.Name() == executor.HermesName {
				if err := os.MkdirAll(p.BinDir(), 0o700); err != nil {
					t.Fatal(err)
				}
				executor.WriteHostProgram(t, p.BinDir()+"/hermes", "#!/bin/sh\nshift 4\nexec "+python+" \"$@\"\n")
				executor.HermesHomeInBox(t, p)
				if out, err := exec.CommandContext(t.Context(), python, "-I", "-c", hermesStore, p.HermesStateDB()).CombinedOutput(); err != nil {
					t.Fatalf("writing the store: %v: %s", err, out)
				}
			}
			before, after := executor.RecordParts(t, c.harness, p, session)
			refused, killed := "", false
			if refuse != nil {
				refused = refuse(p, box.bin) + "\n"
				killed = strings.HasPrefix(refused, killsItself)
			}
			if earlier {
				before = "k=yes\n" + written + refused + before
			} else {
				before = "k=no\n" + before + written + refused
			}
			// A READ THAT WAITS on a pipe is ended here with whatever program of
			// the script waits, and fails the row.
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			// From a file, as a box runs it: one argument holds 128 KiB at most.
			parts := filepath.Join(t.TempDir(), "script.sh")
			if err := os.WriteFile(parts, []byte("cd "+shellword.Quote(p.Home)+"\nPATH="+shellword.Quote(box.bin)+":$PATH\n"+before+after), 0o600); err != nil {
				t.Fatal(err)
			}
			script := exec.CommandContext(ctx, sh, parts)
			script.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			script.Cancel = func() error { return syscall.Kill(-script.Process.Pid, syscall.SIGKILL) }
			added, err := script.Output()
			if killed {
				var ended *exec.ExitError
				if !errors.As(err, &ended) || ended.ExitCode() != -1 || ctx.Err() != nil {
					t.Fatalf("the script's parts ended with %v; want them started and killed by their own signal", err)
				}
			} else if err != nil {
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
				reads := what != "" && storeReads(c.store(p), c.refused(p)[what])
				if root := os.Geteuid() == 0; (err != nil) != reads && !root && !earlier && !killed { // permissions close nothing to root.
					t.Errorf("the live count read %+v (%v); want an error where a record it reads is refused, and none "+
						"where none is", live, err)
				}
			}
			res, err := runner.Collect(t.Context(), box, sandbox.RunHandle{TurnCap: 1000}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v; want the run collected without the record", err)
			}
			return res
		}
		whole := func(t *testing.T, res sandbox.Result) {
			t.Helper()
			if res.InputTokens != c.in || res.OutputTokens != c.out {
				t.Errorf("charged %d in, %d out, want its records' %d and %d", res.InputTokens, res.OutputTokens, c.in, c.out)
			}
			if !res.Success || res.SpendGapWhy == types.SpendWhyRecordRefused || len(res.Withheld) > 0 {
				t.Errorf("success %v (%q), marked %q (%q), withheld %v; want every record read", res.Success, res.Error,
					res.SpendGap, res.SpendGapWhy, res.Withheld)
			}
		}
		// shortFor wants the run's spend short and its record withheld, and its
		// cap unheld unless held, its store having counted its steps.
		shortFor := func(t *testing.T, res sandbox.Result, reason sandbox.WithheldReason, why types.SpendGapWhy, held bool) {
			t.Helper()
			withheld := sandbox.Withholding{Piece: sandbox.WithheldRequestRecord, Reason: reason}
			want := types.SpendCut
			if res.InputTokens+res.OutputTokens+res.CacheReadTokens == 0 {
				want = types.SpendUnknown
			}
			if res.SpendGap != want || res.SpendGapWhy != why {
				t.Errorf("charged %d in, %d out, marked %q (%q); want %q (%q)", res.InputTokens, res.OutputTokens,
					res.SpendGap, res.SpendGapWhy, want, why)
			}
			if !slices.Contains(res.Withheld, withheld) {
				t.Errorf("withheld %v, want the record named", res.Withheld)
			}
			if !held && (res.Success || !strings.Contains(res.Error, "its steps were not counted")) {
				t.Errorf("success %v (%q); want its cap not held", res.Success, res.Error)
			}
			// THE FAILURE SAYS WHY, and never that the run took too many steps.
			said := map[sandbox.WithheldReason]string{sandbox.WithheldRefused: "could not be read where the run left it",
				sandbox.WithheldChanged: "changed while it was counted"}[reason]
			if !held && (res.TurnCapExceeded || !strings.Contains(res.Error, said)) {
				t.Errorf("past its cap %v, saying %q; want it to say its record %s", res.TurnCapExceeded, res.Error, said)
			}
			if held && (!res.Success || strings.Contains(res.Error, "steps were not counted")) {
				t.Errorf("success %v (%q); want its cap held, its store having counted its steps", res.Success, res.Error)
			}
		}
		// short is shortFor a record refused, the one named what: a cap is held
		// where a store count reads none of it.
		short := func(t *testing.T, res sandbox.Result, what string) {
			t.Helper()
			held := c.store != nil && !storeReads(c.store(executor.Paths{Home: "/h"}), c.refused(executor.Paths{Home: "/h"})[what])
			shortFor(t, res, sandbox.WithheldRefused, types.SpendWhyRecordRefused, held)
		}
		t.Run(c.harness.Name()+"/as the harness left them", func(t *testing.T) {
			t.Parallel()
			whole(t, collect(t, false, "", nil))
		})
		// A SCRIPT THAT ENDED once its harness had, before it read a record.
		t.Run(c.harness.Name()+"/never read", func(t *testing.T) {
			t.Parallel()
			shortFor(t, collect(t, false, "", func(executor.Paths, string) string { return killsItself }),
				sandbox.WithheldUnreached, types.SpendWhyRecordUnreached, c.store != nil)
		})
		// WHAT AN EARLIER RUN LEFT beside this one's record is none of its own,
		// at its launch or its end: a link, here to what holds the record, or a
		// directory closed.
		if root := besideRecords[c.harness.Name()]; root != nil {
			for how, command := range map[string]string{
				"a link":             `set -- "$at"/*; ln -s "$1" "$at/stray"`,
				"a closed directory": `mkdir "$at/stray" && chmod 000 "$at/stray"`,
			} {
				stray := func(p executor.Paths, _ string) string {
					return "at=" + shellword.Quote(root(p)) + "\n" + command
				}
				t.Run(c.harness.Name()+"/beside its record/"+how, func(t *testing.T) {
					t.Parallel()
					whole(t, collect(t, false, "", stray))
				})
				t.Run(c.harness.Name()+"/beside its record at the launch/"+how, func(t *testing.T) {
					t.Parallel()
					if res := collect(t, true, "", stray); res.InputTokens+res.OutputTokens != 0 || len(res.Withheld) > 0 {
						t.Errorf("charged %d in, %d out, withheld %v; want none of an earlier run's, and nothing withheld",
							res.InputTokens, res.OutputTokens, res.Withheld)
					}
				})
			}
		}
		for what := range c.refused(executor.Paths{}) {
			dir := strings.HasSuffix(what, "/")
			root := slices.Contains(ownRecords, what)
			if root {
				// THE HARNESS'S OWN DIRECTORY, A LINK THE PERSON KEEPS: read
				// where it leads, an earlier run's told from this one's, and one
				// that leads to no directory said unread.
				for how, target := range map[string]string{"nothing": `mv "$1" "$2"; ln -s "$2.gone" "$1"`,
					"a file": `mv "$1" "$2"; : > "$2.file"; ln -s "$2.file" "$1"`} {
					t.Run(c.harness.Name()+"/"+strings.TrimSuffix(what, "/")+"/a link to "+how, func(t *testing.T) {
						t.Parallel()
						aside := filepath.Join(t.TempDir(), "aside")
						short(t, collect(t, false, what, func(p executor.Paths, _ string) string {
							return "set -- " + shellword.Quote(c.refused(p)[what]) + " " + shellword.Quote(aside) + "\n" + target
						}), what)
					})
				}
				t.Run(c.harness.Name()+"/"+strings.TrimSuffix(what, "/")+"/a link at the launch", func(t *testing.T) {
					t.Parallel()
					aside := filepath.Join(t.TempDir(), "aside")
					res := collect(t, true, "", func(p executor.Paths, _ string) string {
						return "set -- " + shellword.Quote(c.refused(p)[what]) + " " + shellword.Quote(aside) + "\n" + unreadableBy["a link"]
					})
					if res.InputTokens+res.OutputTokens != 0 || len(res.Withheld) > 0 {
						t.Errorf("charged %d in, %d out, withheld %v; want none of an earlier run's, and nothing withheld",
							res.InputTokens, res.OutputTokens, res.Withheld)
					}
				})
			}
			for how, command := range unreadableBy {
				// WHAT REPLACES A DIRECTORY ABOVE THE RECORD'S OWN leaves the record
				// gone, which is none refused; closed or a link, it still holds it.
				if dir && how == "a directory" || how == "a pipe" &&
					slices.Contains([]string{"its day/", "its year/", "its workspace/", "its task/"}, what) {
					continue
				}
				t.Run(c.harness.Name()+"/"+strings.TrimSuffix(what, "/")+"/"+how, func(t *testing.T) {
					t.Parallel()
					aside := filepath.Join(t.TempDir(), "aside")
					refused := what
					if root && how == "a link" {
						refused = ""
					}
					res := collect(t, false, refused, func(p executor.Paths, _ string) string {
						at := c.refused(p)[what]
						t.Cleanup(func() { _ = os.Chmod(at, 0o700) })
						return "set -- " + shellword.Quote(at) + " " + shellword.Quote(aside) + "\n" + command
					})
					if refused == "" || how == "closed" && os.Geteuid() == 0 {
						whole(t, res) // permissions close nothing to root.
						return
					}
					short(t, res, what)
					if dir && res.InputTokens+res.OutputTokens >= c.in+c.out {
						t.Errorf("charged %d in, %d out, as much as the records refused hold", res.InputTokens, res.OutputTokens)
					}
				})
			}
			if dir {
				continue
			}
			// A READ THAT FAILS on a plain file, which no judging of it foretells.
			t.Run(c.harness.Name()+"/"+what+"/a failed read", func(t *testing.T) {
				t.Parallel()
				short(t, collect(t, false, what, func(p executor.Paths, bin string) string {
					failReads(t, bin, c.refused(p)[what])
					return ""
				}), what)
			})
		}
		if c.harness.Name() == executor.MuseName {
			// ITS SUB-AGENTS' RECORDS LISTED, each whole, and none handed on.
			t.Run(c.harness.Name()+"/its subagents/unsorted", func(t *testing.T) {
				t.Parallel()
				short(t, collect(t, false, "", func(_ executor.Paths, bin string) string {
					executor.WriteHostProgram(t, filepath.Join(bin, "sort"), "#!/bin/sh\ncat > /dev/null\nexit 1\n")
					return ""
				}), "")
			})
		}
		if !slices.Contains([]string{executor.CodexName, executor.CopilotName, executor.GrokName, executor.KimiName,
			executor.MuseName}, c.harness.Name()) {
			continue
		}
		// AN EARLIER RUN'S RECORDS, whose lines this one's launch could not count,
		// charge it nothing and are never taken for none.
		t.Run(c.harness.Name()+"/not counted at the launch", func(t *testing.T) {
			t.Parallel()
			res := collect(t, true, "", func(_ executor.Paths, bin string) string {
				executor.WriteHostProgram(t, filepath.Join(bin, "wc"), "#!/bin/sh\nexit 1\n")
				return ""
			})
			if res.InputTokens+res.OutputTokens != 0 {
				t.Errorf("charged %d in, %d out, an earlier run's", res.InputTokens, res.OutputTokens)
			}
			if c.harness.Name() != executor.GrokName {
				short(t, res, "")
			} else if res.Success || !strings.Contains(res.Error, "its steps were not counted") || !res.SpendGap.Gapped() {
				// Its logs unmeasured, it is read off its stream alone.
				t.Errorf("success %v (%q), marked %q; want its cap not held and its spend marked", res.Success, res.Error, res.SpendGap)
			}
		})
	}
}

// EVERY FIND CODEX'S SCRIPTS RUN OVER A DIRECTORY THEY ARE BUILT WITH ENTERS IT
// THROUGH A LINK, its sessions and its skills being ones a person may keep as
// links: a find given one without -H lists nothing and says nothing, which the
// scripts read as no such session.
//
// Mutation: drop one find's -H.
func TestEveryFindOfCodexsDirectoriesEntersALink(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("codex*.go")
	if err != nil {
		t.Fatal(err)
	}
	built, entered := regexp.MustCompile("\\bfind (-H )?(%|[`\"] *\\+)"), 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for n, line := range strings.Split(string(src), "\n") {
			for _, m := range built.FindAllStringSubmatch(line, -1) {
				if entered++; m[1] == "" {
					t.Errorf("%s:%d: %q enters no link at the directory it is given; want find -H", file, n+1, m[0])
				}
			}
		}
	}
	if entered == 0 {
		t.Error("no find was read, so nothing was held")
	}
}

// ownRecords is what a row names each harness's own directory of records, which
// may be a person's link where nothing below it may.
var ownRecords = []string{"its sessions/", "every session/", "its logs/"}

// EVERY SHELL AND FIND A BOX MAY RUN reads the harness's own directory of
// records through a link and refuses one below it: whether the directory may be
// read (crroot), be listed whole (crrootwhole) and holds no link (crlisted),
// BusyBox's own find among them.
//
// Mutation: drop find's -H, or a check of what the link leads to, and a row
// goes red.
func TestAHarnesssOwnDirectoryOfRecordsIsReadThroughItsLink(t *testing.T) {
	t.Parallel()
	for _, sh := range selectorShells(t) {
		for _, c := range []struct {
			name, plant string
			want        string // of crroot, crrootwhole and crlisted, a crroot that says one unread `u`
		}{
			{"a directory", `mkdir "$r"`, "yyy"},
			{"a link to one", `mkdir "$d"; ln -s "$d" "$r"`, "yyy"},
			{"a link by another", `mkdir "$d"; ln -s "$d" "$d.by"; ln -s "$d.by" "$r"`, "yyy"},
			{"a link to one that holds a link", `mkdir "$d"; ln -s "$d" "$d/in"; ln -s "$d" "$r"`, "yyn"},
			{"a link to nothing", `ln -s "$d" "$r"`, "unn"},
			{"a link to a file", `: > "$d"; ln -s "$d" "$r"`, "uny"},
			{"none", ``, "ny-"},
		} {
			t.Run(sh.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				out, err := sh.command(t, "r="+shellword.Quote(dir+"/records")+" d="+shellword.Quote(dir+"/dotfiles")+"\n"+c.plant+"\n"+
					executor.UnreadRecordShell+`if said=$(crroot "$r"); then printf y; elif [ -n "$said" ]; then printf u; else printf n; fi
crrootwhole "$r" && printf y || printf n
[ -e "$r" ] || [ -L "$r" ] || { printf -- -; exit 0; }
[ -z "$(crlisted "$r")" ] && printf y || printf n`).Output()
				if err != nil || string(out) != c.want {
					t.Errorf("read, listed whole and free of links: %q (%v), want %q", out, err, c.want)
				}
			})
		}
	}
}

// besideRecords is the directory each harness files every session's record
// below, and finds the run's own in by its name.
var besideRecords = map[string]func(executor.Paths) string{
	executor.CodexName: executor.Paths.CodexSessions,
	executor.KimiName:  executor.Paths.KimiSessions,
	executor.MuseName:  executor.Paths.MuseSessions,
}

// killsItself is the shell that ends the script running it at once, as a kill
// of its job does.
const killsItself = "kill -s KILL $$"

// EVERY SCRIPT THAT READS ITS RUN'S RECORDS SAYS THAT IT WILL, BEFORE ITS HARNESS
// STARTS, AND THAT IT HAS, so one ended in between is told from one that read
// them; a script that reads none says neither. Each runner's whole script runs
// in a real box over a stand-in for its harness.
//
// Mutation: leave either line out of a runner's script, or write the second
// before the harness is over, and its row goes red.
func TestAScriptThatReadsRecordsSaysWhenItHas(t *testing.T) {
	t.Parallel()
	reads := []string{executor.AntigravityCLIName, executor.CodexName, executor.CopilotName, executor.GrokName,
		executor.HermesName, executor.KimiName, executor.MuseName}
	for _, name := range executor.Names() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b, _ := shellRows[name].box(t)
			seat := seatEnv()
			seat[shellRows[name].signIn] = "sign-in-placeholder"
			if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(shellRows[name].scenario)); err != nil {
				t.Fatal(err)
			}
			handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, name, runner, b, seat)})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, b, handle, time.Minute, "a stand-in printing its environment takes seconds")
			var said []string
			for line := range strings.Lines(boxFile(t, b, executor.PathsFor(b).Result())) {
				if line = strings.TrimSpace(line); line == executor.RecordsDueMark || line == executor.RecordsReadMark {
					said = append(said, line)
				}
			}
			want := []string(nil)
			if slices.Contains(reads, name) {
				want = []string{executor.RecordsDueMark, executor.RecordsReadMark}
			}
			if !slices.Equal(said, want) {
				t.Errorf("the script said %q, want %q", said, want)
			}
		})
	}
}

// codexSubAgent is the thread of a Codex run's sub-agent, whose rollout
// names the run's session.
const codexSubAgent = "0b5e0000-0000-4000-8000-00000000000c"

// storeReads is whether a store count reading paths reads at, or below or
// above it; nothing refused, at "", is none it reads.
func storeReads(paths []string, at string) bool {
	return at != "" && slices.ContainsFunc(paths, func(p string) bool {
		return p == at || strings.HasPrefix(at, p+"/") || strings.HasPrefix(p, at+"/")
	})
}

// failReads puts in bin, for each program a script reads a record with, one
// that fails where it is handed the file at refused and is the host's own
// otherwise.
func failReads(t *testing.T, bin, refused string) {
	t.Helper()
	for _, name := range []string{"awk", "cat", "sed", "tail"} {
		real := prereqtest.OnPath(t, name, "a script reads a record with it", "install coreutils, sed and an awk")
		executor.WriteHostProgram(t, filepath.Join(bin, name), "#!/bin/sh\nfor a; do [ \"$a\" != "+shellword.Quote(refused)+
			" ] || exit 1; done\nexec "+shellword.Quote(real)+" \"$@\"\n")
	}
}

// A CLAUDE CODE RUN WHOSE SUB-AGENTS COULD NOT BE NAMED FOR ITS COLLECTION SAYS
// SO: that counts the transcripts its script named alone, so one not named would
// leave the count short, unsaid, and a cap judged by it. Named, it says nothing.
//
// Mutation: drop the last naming's failure, or let one with no lines to go by
// pass for whole, and a row collects a success.
func TestAClaudeRunWhoseLastNamingFailedSaysSo(t *testing.T) {
	t.Parallel()
	const ended = `"$HOME/ended"`
	for how, c := range map[string]struct {
		stands, scenario string
		said             bool
	}{
		"named":                    {"", "", false},
		"unsorted":                 {`sort() { if [ -e ` + ended + ` ]; then cat > /dev/null; return 1; fi; command sort "$@"; }` + "\n", "", true},
		"the lines before removed": {"", `rm "$LINES_BEFORE"`, true},
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				runner, box := creditBoxes[executor.ClaudeCodeName](t)
				if err := runner.Install(t.Context(), box); err != nil {
					t.Fatal(err)
				}
				p := executor.PathsFor(box)
				runsUnder(t, box, sh, c.stands)
				writeBoxStandIn(t, box, p.BinDir()+"/claude", "#!/bin/sh\ncase \"$1\" in --version) echo '2.1.310 (Claude Code)'; exit 0;; esac\n"+
					"LINES_BEFORE="+shellword.Quote(p.ClaudeThreadLines())+"\n"+c.scenario+"\n: > "+ended+"\n"+
					`echo '{"type":"result","subtype":"success","is_error":false,"result":"Outcome: succeeded","num_turns":1,"usage":{"input_tokens":7,"output_tokens":1}}'`+"\n")
				handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				awaitOver(t, runner, box, handle, time.Minute, "its harness exits at once")
				handle.TurnCap = 1000
				res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
				if err != nil {
					t.Fatalf("Collect: %v", err)
				}
				withheld := slices.Contains(res.Withheld, sandbox.Withholding{Piece: sandbox.WithheldRequestRecord, Reason: sandbox.WithheldRefused})
				if withheld != c.said || res.Success == c.said || strings.Contains(res.Error, "its steps were not counted") != c.said ||
					(res.SpendGapWhy == types.SpendWhyRecordRefused) != c.said {
					t.Errorf("success %v (%q), withheld %v, marked %q (%q); want it said: %v", res.Success, res.Error, res.Withheld,
						res.SpendGap, res.SpendGapWhy, c.said)
				}
			})
		})
	}
}
