package executor_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// spend is a result's charge, compared field by field.
type spend struct {
	input, output, cacheRead, cacheWrite int
	cost                                 float64
}

func spendOf(r sandbox.Result) spend {
	return spend{input: r.InputTokens, output: r.OutputTokens,
		cacheRead: r.CacheReadTokens, cacheWrite: r.CacheWriteTokens, cost: r.CostUSD}
}

func (s spend) near(o spend) bool {
	return s.input == o.input && s.output == o.output && s.cacheRead == o.cacheRead &&
		s.cacheWrite == o.cacheWrite && math.Abs(s.cost-o.cost) < 1e-9
}

// claudeResultLine is a Claude Code result line stating the session's totals
// (usage, total_cost_usd) and, where since is not "", the run's own figures
// since its previous result.
func claudeResultLine(input, output, read, write int, cost float64, since string) string {
	line := `{"type":"result","subtype":"success","is_error":false,"result":"done",` +
		`"session_id":"5e55f1d0-0000-4000-8000-00000000c1a0","num_turns":3,` +
		`"total_cost_usd":` + ftoa(cost) + `,"usage":{"input_tokens":` + itoa(input) +
		`,"output_tokens":` + itoa(output) + `,"cache_read_input_tokens":` + itoa(read) +
		`,"cache_creation_input_tokens":` + itoa(write) + `}`
	if since != "" {
		line += `,"model_usage_since_last_result":` + since
	}
	return line + "}"
}

func itoa(n int) string { return strconv.Itoa(n) }

func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// A CLAUDE CODE RUN IS CHARGED WHAT ITS OWN RESULTS STATED. From 2.1.310 each
// result states, per model, what this process's calls cost since its previous
// result, so their sum is the run's own spend however many results it printed
// and whatever the session's totals say after a resume.
//
// Mutation: charge the last result's usage, or only its per-run figures, and
// the run pays for the session's earlier jobs, or loses its first loop's
// calls.
func TestAClaudeRunIsChargedWhatItsOwnResultsStated(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	first := claudeResultLine(5000, 900, 70000, 4000, 9.5,
		`{"claude-opus-5-5":{"inputTokens":10,"outputTokens":5,"cacheReadInputTokens":100,`+
			`"cacheCreationInputTokens":1,"costUSD":0.10}}`)
	last := claudeResultLine(5030, 912, 70300, 4003, 9.8,
		`{"claude-opus-5-5":{"inputTokens":15,"outputTokens":4,"cacheReadInputTokens":150,`+
			`"cacheCreationInputTokens":1,"costUSD":0.12},`+
			`"claude-haiku-5-5":{"inputTokens":5,"outputTokens":3,"cacheReadInputTokens":50,`+
			`"cacheCreationInputTokens":1,"costUSD":0.08}}`)
	b.Put(p.Stream(), first+"\n"+last+"\n")
	b.Put(p.Result(), last)
	b.Put(p.ExitCode(), "0")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := spend{input: (10 + 100 + 1) + (15 + 150 + 1) + (5 + 50 + 1), output: 5 + 4 + 3,
		cacheRead: 100 + 150 + 50, cacheWrite: 1 + 1 + 1, cost: 0.10 + 0.12 + 0.08}
	if got := spendOf(res); !got.near(want) {
		t.Fatalf("the run was charged %+v, want what its results stated, %+v", got, want)
	}
}

// A CLAUDE CODE RUN IS CHARGED ITS SUB-AGENTS' REQUESTS. Recorded on 2.1.310
// against a scripted API (testdata/claude/2.1.310/subagents-stream.jsonl, the
// stream's assistant and result lines): nine requests of 100 in and 20 out,
// four of them a foreground and a background sub-agent's. The results' `usage`
// is the main thread's alone (400 then 100 in); their per-run figures are all
// nine requests', 900 in, 180 out and $0.0054, which the run is charged.
//
// Mutation: charge the results' `usage`, and the sub-agents' 400 in go
// uncharged.
func TestAClaudeRunIsChargedItsSubAgentsRequests(t *testing.T) {
	t.Parallel()
	stream, err := os.ReadFile(filepath.Join("testdata", "claude", "2.1.310", "subagents-stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(stream)), "\n")
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Stream(), string(stream))
	b.Put(p.Result(), lines[len(lines)-1])
	b.Put(p.ExitCode(), "0")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := spend{input: 9 * 100, output: 9 * 20, cost: 9 * 0.0006}
	if got := spendOf(res); !got.near(want) {
		t.Fatalf("the run was charged %+v, want its nine requests', its sub-agents' four among them, %+v",
			got, want)
	}
}

// A CLAUDE CODE RUN WHOSE RESULT STATES SPEND FOR MORE MODELS THAN
// ClaudeResultModelsMax IS CHARGED WHAT ITS RESULT STATES, as on a release with
// no per-model spend: summing the earlier results, or the models before the
// bound, would leave calls it made uncharged.
//
// Mutation: drop the bound, or read a result past it as one that states
// nothing, and the run is charged a sum of its results' spend model by model.
func TestAClaudeRunWhoseResultNamesTooManyModelsIsChargedItsResult(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	models := make([]string, 0, executor.ClaudeResultModelsMax+1)
	for i := range executor.ClaudeResultModelsMax + 1 {
		models = append(models, `"claude-test-`+itoa(i)+`":{"inputTokens":1,"outputTokens":1,"costUSD":0.01}`)
	}
	first := claudeResultLine(5000, 900, 70000, 4000, 9.5,
		`{"claude-opus-5-5":{"inputTokens":10,"outputTokens":5,"cacheReadInputTokens":100,`+
			`"cacheCreationInputTokens":1,"costUSD":0.10}}`)
	last := claudeResultLine(5030, 912, 70300, 4003, 9.8, "{"+strings.Join(models, ",")+"}")
	b.Put(p.Stream(), first+"\n"+last+"\n")
	b.Put(p.Result(), last)
	b.Put(p.ExitCode(), "0")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := spend{input: 5030 + 70300 + 4003, output: 912, cacheRead: 70300, cacheWrite: 4003, cost: 9.8}
	if got := spendOf(res); !got.near(want) {
		t.Fatalf("the run was charged %+v, want what its result states, %+v", got, want)
	}
}

// A RESULT THAT STATES NO PER-RUN FIGURES IS CHARGED AS IT IS, where the run
// did not continue a session: its totals are the run's own on every release.
//
// Mutation: read the per-run figures as zero when absent, and the run is free.
func TestAFreshClaudeRunOnAnOlderReleaseIsChargedItsResult(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	line := claudeResultLine(40, 20, 300, 7, 0.42, "")
	b.Put(p.Stream(), line+"\n")
	b.Put(p.Result(), line)
	b.Put(p.ExitCode(), "0")

	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got, want := spendOf(res), (spend{input: 347, output: 20, cacheRead: 300, cacheWrite: 7, cost: 0.42}); !got.near(want) {
		t.Fatalf("a fresh run was charged %+v, want its result as stated, %+v", got, want)
	}
}

// A CONTINUED RUN ON A RELEASE THAT RESTORES THE SESSION'S TOTALS IS CHARGED
// THE DIFFERENCE. On 2.1.277–2.1.309 a continued session starts from the job
// before's totals and its result states no per-run figures, so the run keeps
// that result as a base at Start, before its artefacts are cleared, and the
// collection takes it off. Before 2.1.277 the totals start at zero, as they do
// for a run whose script started a new session in place of the one it could
// not find or restore (its record says so).
//
// Mutation: keep no base at Start, subtract it whatever the release, or
// whether the run continued its session or not, and a case below is charged
// the session's earlier jobs, or a negative spend.
func TestAContinuedClaudeRunIsChargedOnlyWhatItAddedToTheSession(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		version   string
		continued string
		want      spend
	}{
		"a release that restores the totals": {version: "2.1.290 (Claude Code)", continued: "yes",
			want: spend{input: (130 + 1600 + 70) - (100 + 1000 + 50), output: 15, cacheRead: 600,
				cacheWrite: 20, cost: 0.60}},
		"a release that starts them at zero": {version: "2.1.263 (Claude Code)", continued: "yes",
			want: spend{input: 130 + 1600 + 70, output: 25, cacheRead: 1600, cacheWrite: 70, cost: 1.60}},
		"a run that started a session in its place": {version: "2.1.290 (Claude Code)", continued: "no",
			want: spend{input: 130 + 1600 + 70, output: 25, cacheRead: 1600, cacheWrite: 70, cost: 1.60}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewClaudeCode()
			b := box(t, runner)
			p := paths(b)
			// The job before: parked on a question, its result left in the box.
			b.Put(p.Result(), claudeResultLine(100, 10, 1000, 50, 1.00, ""))

			if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{
				Brief: "the answer: main", Resume: "5e55f1d0-0000-4000-8000-00000000c1a0"}); err != nil {
				t.Fatalf("Start: %v", err)
			}
			kept, err := b.ReadFile(t.Context(), p.BaseResult())
			if err != nil || !strings.Contains(string(kept), `"input_tokens":100`) {
				t.Fatalf("the continued run kept no base (%v): %s", err, kept)
			}

			// The continued job's end: the session's totals, no per-run figures.
			line := claudeResultLine(130, 25, 1600, 70, 1.60, "")
			b.Put(p.Stream(), line+"\n")
			b.Put(p.Result(), line)
			b.Put(p.SessionRecord(), "id 5e55f1d0-0000-4000-8000-00000000c1a0\ncontinued "+tc.continued+
				"\nrelease "+tc.version+"\n")
			b.Put(p.ExitCode(), "0")

			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if got := spendOf(res); !got.near(tc.want) {
				t.Fatalf("the continued run was charged %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A CONTINUED RUN WHOSE RESULT STATES NO TOTALS OF THE BASE'S SESSION IS
// CHARGED WHAT IT STATED, never less the base: a relaunch whose harness stopped
// before its result (it states nothing), and a result of another session than
// the one the base was left by.
//
// Mutation: take the base off whatever the run's result, and the stopped run is
// charged below nothing (the coordinator's sandbox_usage_negative).
func TestAContinuedRunWithoutItsSessionsTotalsIsNotChargedBelowNothing(t *testing.T) {
	t.Parallel()
	other := strings.Replace(claudeResultLine(30, 5, 200, 10, 0.20, ""),
		"5e55f1d0-0000-4000-8000-00000000c1a0", "0be7a11e-0000-4000-8000-00000000c1a0", 1)
	for name, tc := range map[string]struct {
		stream string
		want   spend
	}{
		"a harness that stopped before its result": {
			stream: `{"type":"system","subtype":"init","session_id":"5e55f1d0-0000-4000-8000-00000000c1a0"}`,
			want:   spend{}},
		"a result of another session": {stream: other,
			want: spend{input: 30 + 200 + 10, output: 5, cacheRead: 200, cacheWrite: 10, cost: 0.20}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewClaudeCode()
			b := box(t, runner)
			p := paths(b)
			b.Put(p.Result(), claudeResultLine(100, 10, 1000, 50, 1.00, ""))
			if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{
				Brief: "go on", Resume: "5e55f1d0-0000-4000-8000-00000000c1a0"}); err != nil {
				t.Fatalf("Start: %v", err)
			}
			b.Put(p.Stream(), tc.stream+"\n")
			b.Put(p.Result(), tc.stream)
			b.Put(p.SessionRecord(), "id 5e55f1d0-0000-4000-8000-00000000c1a0\ncontinued yes"+
				"\nrelease 2.1.290 (Claude Code)\n")
			b.Put(p.ExitCode(), "1")

			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if got := spendOf(res); !got.near(tc.want) {
				t.Fatalf("the run was charged %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A RELAUNCH THAT STOPPED BEFORE ITS RESULT PASSES ITS BASE ON: the launch after
// it is charged what the session gained since the last result that was charged,
// the stopped launch's calls with its own, never the whole session again.
//
// Mutation: keep whatever the job before left as the base, and the third launch
// is charged the first launch's spend a second time.
func TestALaunchAfterAStoppedRelaunchIsChargedOnlyItsOwnDelta(t *testing.T) {
	t.Parallel()
	const session = "5e55f1d0-0000-4000-8000-00000000c1a0"
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	// THE CLEAR REMOVES THE KEPT BASE, as a real box's does: what the next
	// launch is charged from is only what its Start kept again.
	b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if removed, _ := executor.ClearedPaths(cmd); slices.Contains(removed, shellword.Quote(p.BaseResult())) {
			b.Put(p.BaseResult(), "")
		}
		return sandbox.ExecResult{}, nil
	}
	launch := func(t *testing.T, stream string) spend {
		t.Helper()
		if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "go on", Resume: session}); err != nil {
			t.Fatalf("Start: %v", err)
		}
		b.Put(p.Stream(), stream+"\n")
		b.Put(p.Result(), stream)
		b.Put(p.SessionRecord(), "id "+session+"\ncontinued yes\nrelease 2.1.290 (Claude Code)\n")
		b.Put(p.ExitCode(), "0")
		res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		return spendOf(res)
	}
	// The job before the turn: its result left in the box.
	b.Put(p.Result(), claudeResultLine(100, 10, 1000, 50, 1.00, ""))

	if got := launch(t, `{"type":"system","subtype":"init","session_id":"`+session+`"}`); !got.near(spend{}) {
		t.Fatalf("the stopped relaunch was charged %+v, want nothing", got)
	}
	got := launch(t, claudeResultLine(150, 15, 1500, 70, 1.50, ""))
	want := spend{input: (150 + 1500 + 70) - (100 + 1000 + 50), output: 5, cacheRead: 500, cacheWrite: 20, cost: 0.50}
	if !got.near(want) {
		t.Fatalf("the launch after the stopped one was charged %+v, want its own delta %+v", got, want)
	}
}

// A RUN THAT STARTS A SESSION OF ITS OWN KEEPS NO BASE: there is nothing it
// took up, and a base left from an earlier job would take that job's spend off
// a run that never continued it.
//
// Mutation: keep the base whatever the request, and the fresh run's base is
// the job before's.
func TestAFreshRunKeepsNoBase(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	b := box(t, runner)
	p := paths(b)
	b.Put(p.Result(), claudeResultLine(100, 10, 1000, 50, 1.00, ""))
	if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "a new task"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if kept, _ := b.ReadFile(t.Context(), p.BaseResult()); len(kept) != 0 {
		t.Fatalf("a fresh run kept a base: %s", kept)
	}
}

// A CLAUDE CODE RUN RECORDS ITS HARNESS'S RELEASE beside its session before the
// harness starts, asked once, first, of the harness on the box's PATH: every
// script gate decides by it, the collection reads it to know what a continued
// run's result states, and it is reported as [sandbox.Result.HarnessVersion].
//
// Mutation: drop the record, or write it after the harness, and a continued run on
// 2.1.277–2.1.309 is read as a current release with nothing to say otherwise;
// ask the version twice, and every run asks its harness once for nothing.
func TestAClaudeRunRecordsItsRelease(t *testing.T) {
	t.Parallel()
	p := executor.Paths{Home: "/box"}
	for name, req := range map[string]sandbox.RunRequest{
		"fresh":     {Brief: "x"},
		"continued": {Brief: "x", Resume: "sess"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := scriptFor(claude(), req, p, "")
			// FIRST, AFTER THE END PROTOCOL alone, which a run's script sets
			// up before it runs anything (end.go).
			before, _, asked := strings.Cut(script, "v=$(claude --version < /dev/null 2> /dev/null)")
			if !asked || strings.Count(script, "--version") != 1 || strings.Contains(before, "claude") ||
				!strings.Contains(before, "trap endask USR1") {
				t.Errorf("the run does not ask its harness's release once, first after its end protocol:\n%s", script)
			}
			record := strings.Index(script, `"$s" "$k" "$w" "$unc" "$v" > '`+p.SessionRecord()+"'")
			start := strings.Index(script, "; exec claude -p ")
			if record < 0 || start < 0 || record > start {
				t.Errorf("the run does not record its session and release before its harness starts:\n%s", script)
			}
		})
	}
}

// THE RELEASE THAT RESTORES A CONTINUED SESSION'S TOTALS is read off what the
// harness printed: from 2.1.277 on, and a release this code cannot read is taken
// for a current one, as the notes gate takes it.
func TestTheReleaseThatRestoresTotalsIsReadOffTheHarness(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]bool{
		"2.1.276 (Claude Code)": false,
		"2.1.277 (Claude Code)": true,
		"2.1.310 (Claude Code)": true,
		"2.2.0 (Claude Code)":   true,
		"1.9.400":               false,
		"":                      true,
		"Claude Code nightly":   true,
	} {
		if got := (executor.ClaudeCode{}).TotalsRestored(version); got != want {
			t.Errorf("TotalsRestored(%q) = %v, want %v", version, got, want)
		}
	}
}

// AN OPENCODE RUN THAT CONTINUED A SESSION IS CHARGED WHAT THE SESSION GAINED
// DURING IT: OpenCode reports lifetime totals (imports included), so the script
// also reads the report before the run and the run is charged the difference.
//
// Mutation: ignore the report before, and the run pays for every step the
// session ever ran.
func TestAContinuedOpenCodeRunIsChargedWhatItsSessionGained(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		`{"type":"crewlet.usage_before","report":{"data":{"id":"ses_abc","cost":0.40,` +
			`"tokens":{"input":80,"output":15,"reasoning":4,"cache":{"read":200,"write":5}}}}}`,
		`{"type":"text","part":{"text":"done"}}`,
		`{"type":"crewlet.usage","session":"ses_abc","sessions":{"data":[{"id":"ses_abc","cost":0.70,` +
			`"tokens":{"input":100,"output":20,"reasoning":5,"cache":{"read":300,"write":7}}}]}}`,
	}, "\n")
	res := opencode().Parse([]byte(stream))
	want := spend{input: (100 + 300 + 7) - (80 + 200 + 5), output: 25 - 19, cacheRead: 100, cacheWrite: 2, cost: 0.30}
	if got := spendOf(res); !got.near(want) {
		t.Fatalf("the continued run was charged %+v, want what its session gained, %+v", got, want)
	}
	if res.SessionID != "ses_abc" || res.Text != "done" {
		t.Errorf("session %q answer %q: the report before leaked into the result", res.SessionID, res.Text)
	}
}

// AN OPENCODE RUN IS CHARGED EVERY SESSION UNDER ITS OWN, a subagent's being a child
// session (measured on 2.3.2) that may start one of its own: each once, less what a continued
// session had spent before, and never another session's tree listed beside it. ONE THAT WORKED
// IN ITS SERVER, or one since deleted, is charged as its plugin's last line of it states; and
// so is every one, cut, where the list, or what a continued session had spent, did not read.
// With no line either a run is charged nothing, its spend unknown. A full list is cut.
//
// Mutation: drop the walk or stop at the children, count a child twice, charge another
// session's tree, one beside the run its totals, its every line, those ahead of the list
// alone, or with a child the list holds, or a run with no list no line of its own, or each
// less what its session had spent before; mark a full list only where it ends in the run's
// own, or either short list as another's: each goes red.
func TestAnOpenCodeRunIsChargedEverySessionUnderItsOwn(t *testing.T) {
	t.Parallel()
	session := func(id, parent string, cost float64, in, out int) string {
		return fmt.Sprintf(`{"id":%q,"parentID":%q,"cost":%g,"tokens":{"input":%d,"output":%d,`+
			`"reasoning":1,"cache":{"read":10,"write":2}}}`, id, parent, cost, in, out)
	}
	usage := func(sid string, sessions ...string) string {
		return `{"type":"crewlet.usage","session":"` + sid + `","sessions":{"data":[` +
			strings.Join(sessions, ",") + `]}}`
	}
	run, child, grandchild := session("ses_run", "", 0.5, 100, 20), session("ses_c", "ses_run", 0.25, 1000, 200),
		session("ses_g", "ses_c", 0.125, 10000, 2000)
	beside := []string{session("ses_old", "", 4, 7, 7), session("ses_oldchild", "ses_old", 8, 9, 9)}
	spent := func(session string) string { return `{"type":"crewlet.spent","spent":` + session + `}` }
	var past []string
	for i := range executor.OpenCodeTreeSessions + 1 {
		past = append(past, spent(session(fmt.Sprintf("ses_gone%d", i), "", 0, 1, 0)))
	}
	for name, tc := range map[string]struct {
		stream []string
		want   spend
		note   string
		gap    types.SpendGap
		why    types.SpendGapWhy
	}{
		"a child's child": {stream: []string{usage("ses_run", append([]string{grandchild, run, child}, beside...)...)},
			want: spend{input: 11100 + 3*12, output: 2220 + 3, cacheRead: 30, cacheWrite: 6, cost: 0.875}},
		"a child listed twice": {stream: []string{usage("ses_run", run, child, child)},
			want: spend{input: 1100 + 2*12, output: 220 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.75}},
		"continued": {stream: []string{`{"type":"crewlet.usage_before","report":` +
			`{"data":{"id":"ses_run","cost":0.5,"tokens":{"input":100,"output":20,"reasoning":1,` +
			`"cache":{"read":10,"write":2}}}}}`, usage("ses_run", run, child, grandchild)},
			want: spend{input: 11000 + 2*12, output: 2200 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.375}},
		"one beside it that worked": {stream: []string{spent(session("ses_old", "", 1, 2, 2)),
			usage("ses_run", append([]string{run}, beside...)...), spent(session("ses_old", "", 2, 5, 5))},
			want: spend{input: 105 + 2*12, output: 25 + 2, cacheRead: 20, cacheWrite: 4, cost: 2.5}},
		"one of its own since deleted": {stream: []string{spent(child), usage("ses_run", run)},
			want: spend{input: 1100 + 2*12, output: 220 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.75}},
		"one deleted once it was listed": {stream: []string{usage("ses_run", run, child), spent(child)},
			want: spend{input: 1100 + 2*12, output: 220 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.75}},
		"its server lost": {stream: []string{spent(run), spent(child), spent(session("ses_old", "", 2, 5, 5))},
			want: spend{input: 1105 + 3*12, output: 225 + 3, cacheRead: 30, cacheWrite: 6, cost: 2.75},
			gap:  types.SpendCut, why: types.SpendWhyReportAfter},
		"continued, what it had spent unread": {stream: []string{`{"type":"crewlet.usage_before_unread"}`,
			usage("ses_run", session("ses_run", "", 9, 90000, 9000), child), spent(run), spent(child)},
			want: spend{input: 1100 + 2*12, output: 220 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.75},
			gap:  types.SpendCut, why: types.SpendWhyReportBefore},
		"continued, its server lost": {stream: []string{`{"type":"crewlet.usage_before","report":` +
			`{"data":{"id":"ses_run","cost":0.5,"tokens":{"input":100,"output":20,"reasoning":1,` +
			`"cache":{"read":10,"write":2}}}}}`, spent(run), spent(child)},
			want: spend{input: 1100 + 2*12, output: 220 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.75},
			gap:  types.SpendCut, why: types.SpendWhyReportAfter},
		"more beside it than it may hold": {stream: append(slices.Clone(past), usage("ses_run", run)),
			want: spend{input: 100 + executor.OpenCodeTreeSessions + (executor.OpenCodeTreeSessions+1)*12, output: 20 + executor.OpenCodeTreeSessions + 1,
				cacheRead: 10 * (executor.OpenCodeTreeSessions + 1), cacheWrite: 2 * (executor.OpenCodeTreeSessions + 1), cost: 0.5},
			note: fmt.Sprintf("this run's server may have worked in more sessions than the %d it is charged for", executor.OpenCodeTreeSessions),
			gap:  types.SpendCut, why: types.SpendWhySessionsPastList},
		"its session not listed": {stream: []string{usage("ses_run", child, grandchild)},
			note: "this run's session ses_run was not among the 2 sessions its server listed",
			gap:  types.SpendUnknown, why: types.SpendWhySessionUnlisted},
		"a full list ending in its own": {stream: []string{usage("ses_run", fullList(run, child)...)},
			want: spend{input: 1100 + 2*12, output: 220 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.75},
			note: fmt.Sprintf("this run's sessions may run past the %d its server listed",
				executor.OpenCodeTreeSessions),
			gap: types.SpendCut, why: types.SpendWhySessionsPastList},
		"a full list ending in another's": {stream: []string{usage("ses_run", fullListOf("ses_old", run, child)...)},
			want: spend{input: 1100 + 2*12, output: 220 + 2, cacheRead: 20, cacheWrite: 4, cost: 0.75},
			note: fmt.Sprintf("this run's sessions may run past the %d its server listed",
				executor.OpenCodeTreeSessions),
			gap: types.SpendCut, why: types.SpendWhySessionsPastList},
		"continued, a full list ending in another's": {stream: []string{`{"type":"crewlet.usage_before","report":` +
			`{"data":{"id":"ses_run","cost":0.5,"tokens":{"input":100,"output":20,"reasoning":1,` +
			`"cache":{"read":10,"write":2}}}}}`, usage("ses_run", fullListOf("ses_old", run, child)...)},
			want: spend{input: 1000 + 12, output: 200 + 1, cacheRead: 10, cacheWrite: 2, cost: 0.25},
			note: fmt.Sprintf("this run's sessions may run past the %d its server listed",
				executor.OpenCodeTreeSessions),
			gap: types.SpendCut, why: types.SpendWhySessionsPastList},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// A STEP, so the run made a request its sessions must account for.
			stream := append([]string{`{"type":"step_start","part":{"messageID":"msg_1"}}`}, tc.stream...)
			res := opencode().Parse([]byte(strings.Join(append(stream, `{"type":"text","part":{"text":"done"}}`),
				"\n")))
			if got := spendOf(res); !got.near(tc.want) {
				t.Errorf("the run was charged %+v, want %+v", got, tc.want)
			}
			if tc.note == "" && strings.Contains(res.Transcript, "its server listed") ||
				!strings.Contains(res.Transcript, tc.note) {
				t.Errorf("the transcript is %q, want it to say %q", res.Transcript, tc.note)
			}
			if res.SpendGap != tc.gap || res.SpendGapWhy != tc.why {
				t.Errorf("the run's spend is marked %q (%q), want %q (%q)", res.SpendGap, res.SpendGapWhy,
					tc.gap, tc.why)
			}
		})
	}
}

// fullList is [fullListOf] a list whose oldest entry is still the run's.
func fullList(sessions ...string) []string { return fullListOf("ses_run", sessions...) }

// fullListOf is sessions then unrelated ones to the usage line's bound, the
// last a child of parent's.
func fullListOf(parent string, sessions ...string) []string {
	for i := len(sessions); i < executor.OpenCodeTreeSessions-1; i++ {
		sessions = append(sessions, fmt.Sprintf(`{"id":"ses_x%d"}`, i))
	}
	return append(sessions, fmt.Sprintf(`{"id":"ses_last","parentID":%q}`, parent))
}

// A CONTINUED OPENCODE RUN'S SCRIPT ASKS FOR THE REPORT BEFORE THE RUN, of the
// session it continues and from the server that runs it; a fresh run's does
// not, since its session's totals begin at the run.
//
// Mutation: ask after the run, or for every run, and the case goes red.
func TestAContinuedOpenCodeRunReadsItsSessionBeforeTheRun(t *testing.T) {
	t.Parallel()
	const session = "0123456789abcdef0123456789abcdef"
	continued := scriptFor(opencode(), sandbox.RunRequest{Brief: "x", Resume: "ses_" + session},
		executor.Paths{}, "")
	before := strings.Index(continued, `"type":"crewlet.usage_before"`)
	run := strings.Index(continued, `opencode run --server "$url"`)
	if before < 0 || run < 0 || before > run {
		t.Fatalf("a continued run does not read its session's report before the run:\n%s", continued)
	}
	// OF THE SESSION THE RUN TOOK UP, and only where it did take it up: one
	// that started a session in its place has no earlier totals to take off.
	asked := strings.LastIndex(continued[:before], "\n") + 1
	if !strings.Contains(continued, "sid='ses_"+session+"' k=yes") ||
		!strings.HasPrefix(continued[asked:], `if [ "$k" = yes ]; then if bounded before `) ||
		!strings.Contains(continued[asked:before], `opencode api --server "$url" session.get --param sessionID="$sid" > `) {
		t.Errorf("the report before is not the continued session's:\n%s", continued[:run])
	}
	fresh := scriptFor(opencode(), sandbox.RunRequest{Brief: "x"}, executor.Paths{}, "")
	if strings.Contains(fresh, "crewlet.usage_before") {
		t.Errorf("a fresh run reads a report before its run:\n%s", fresh)
	}
}
