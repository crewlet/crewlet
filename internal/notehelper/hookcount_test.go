package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// EACH HARNESS REPORTS WHAT ITS RUN HAS LEFT UNDER ITS CAP, off the record it is
// counted by: agy's stream's responses done, never a checkpoint; Muse's traces, never
// its summaries, past each record's lines at the launch, its sub-agents' too, a
// line past the engine's bound by either end, unknown where a session event's show
// none; Grok's agents' steps past each daemon log's size at the launch, a subagent's
// too, never a request, an unlisted log whole, one gone passed over; none uncapped.
//
// Mutations: agy's or Muse's line past the bound uncounted, one within it skipped,
// or Muse's showing no trace counted as none; agy's checkpoints counted, or a
// step not done, past the bound too; a long line read off its head; Grok's requests counted, a
// subagent's not, no step as 0, a log read whole or one gone failing; Muse's
// earlier lines or summaries counted, its child not.
func TestEachHarnessReportsWhatItsRunHasLeftUnderItsCap(t *testing.T) {
	t.Parallel()
	trace := `{"payload_type":"runtime.session","payload":{"event":{"kind":"model_input_trace_recorded"}}}` + "\n"
	compaction := `{"payload_type":"runtime.session","payload":{"event":{"kind":"context_compaction_candidate",` +
		`"diagnostics":[{"reason":"summary_call_metrics","message":"{\"provider_calls\":2}"}]}}}` + "\n"
	step := `@anysphere/agent: Running step {"loop":"local_loop","action":"userMessageAction"}` + "\n"
	subagentStep := `@anysphere/agent: Running step {"loop":"local_loop","toolName":"TASK","toolId":"call_1"}` + "\n"
	usage := `xai-grok-agent-host usage {"usage":{"invocationId":"t","usage":{"inputTokens":9,"outputTokens":1}}}` + "\n"
	compacting := `summarization-handler: [summarization-handler] Attempt started {"loop":"local_loop"}` + "\n"
	for _, tc := range []struct {
		name string
		fire func(t *testing.T, ask stopAsk) // its Stop, after what the run made
		want *int
	}{
		{name: "agy", want: new(6), fire: func(t *testing.T, ask stopAsk) {
			if engineLineBytes != sandbox.MaxFileBytes {
				t.Errorf("agy's count reads a line whole within %d bytes, the engine's within %d",
					engineLineBytes, sandbox.MaxFileBytes)
			}
			f, stop, _ := agyStopBox(t, 7)
			f.stepCap, f.stream = 10, filepath.Join(t.TempDir(), "result.json")
			write(t, f.stream, strings.Join([]string{agyStreamLine("user_input", "DONE", ""),
				agyStreamLine("agent_response", "DONE", ""), agyStreamLine("tool", "ACTIVE", ""),
				agyStreamLine("tool", "DONE", ""), agyStreamLine("agent_response", "ERROR", ""),
				agyStreamLine("agent_response", "DONE", ""), agyStreamLine("checkpoint", "DONE", ""),
				agyStreamLine("checkpoint", "DONE", strings.Repeat("x", engineLineBytes)),
				agyStreamLine("agent_response", "ACTIVE", strings.Repeat("x", engineLineBytes*2/3)),
				agyStreamLine("agent_response", "ACTIVE", strings.Repeat("x", engineLineBytes)),
				`{"event":"step_update","step_update":{"text_delta":"` + strings.Repeat("x", engineLineBytes) +
					`","step_type":"agent_response"}}` + "\n",
				agyStreamLine("agent_response", "DONE", ""), `{"event":"result","result":{"status":"SUCCESS"}}` + "\n"},
				""))
			fireOn(t.Context(), agyHook, f, ask, stop, hookEnv)
		}},
		{name: "grok", want: new(7), fire: func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			logs := t.TempDir()
			earlier := step
			write(t, filepath.Join(logs, "daemon-1.log"),
				earlier+usage+step+"INFO unrelated Running step\n"+usage+compacting+usage+subagentStep)
			write(t, filepath.Join(logs, "daemon-2.log"), step)
			b.f.limit, b.f.daemonLogs, b.f.daemonStart = 10, logs, filepath.Join(t.TempDir(), "daemon-start")
			b.f.home = logs
			write(t, b.f.daemonStart, strconv.Itoa(len(earlier))+" daemon-1.log\n")
			b.fire(t.Context(), ask, b.stop)
		}},
		{name: "grok, a log gone since its glob", want: new(9), fire: func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			logs := t.TempDir()
			write(t, filepath.Join(logs, "daemon-1.log"), step)
			if err := os.Symlink(filepath.Join(logs, "gone"), filepath.Join(logs, "daemon-2.log")); err != nil {
				t.Fatal(err)
			}
			b.f.limit, b.f.daemonLogs, b.f.daemonStart = 10, logs, filepath.Join(t.TempDir(), "daemon-start")
			b.f.home = logs
			write(t, b.f.daemonStart, "")
			b.fire(t.Context(), ask, b.stop)
		}},
		{name: "grok, requests and no step", fire: func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			logs := t.TempDir()
			write(t, filepath.Join(logs, "daemon-1.log"), usage+compacting+usage)
			b.f.limit, b.f.daemonLogs, b.f.daemonStart = 10, logs, filepath.Join(t.TempDir(), "daemon-start")
			b.f.home = logs
			write(t, b.f.daemonStart, "")
			b.fire(t.Context(), ask, b.stop)
		}},
		{name: "grok, an empty log", want: new(10), fire: func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			logs := t.TempDir()
			write(t, filepath.Join(logs, "daemon-1.log"), "")
			b.f.limit, b.f.daemonLogs, b.f.daemonStart = 10, logs, filepath.Join(t.TempDir(), "daemon-start")
			b.f.home = logs
			write(t, b.f.daemonStart, "")
			b.fire(t.Context(), ask, b.stop)
		}},
		{name: "grok uncapped", fire: func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			b.fire(t.Context(), ask, b.stop)
		}},
		{name: "muse", want: new(6), fire: func(t *testing.T, ask stopAsk) {
			f := museStopBox(t)
			dir := t.TempDir()
			main := filepath.Join(dir, "session.jsonl")
			event := func(fields string) string {
				return `{"payload_type":"runtime.session","payload":{"event":{` + fields + `}}}` + "\n"
			}
			pad := func(n int) string { return strings.Repeat("x", n) }
			write(t, main, trace+trace+compaction+
				// Past the engine's bound: a trace by its head.
				event(`"kind":"model_input_trace_recorded","input":"`+pad(engineLineBytes)+`"`)+
				// Within it, its kind at neither end: read whole, as the engine reads it.
				event(`"input":"`+pad(engineLineBytes*2/3)+`","kind":"model_input_trace_recorded","z":"`+pad(32<<10)+`"`))
			write(t, f.pointer, main+"\n1\n")
			child := filepath.Join(dir, "subagent", "c1", "session.jsonl")
			write(t, child, trace+trace)
			f.limit, f.children = 10, filepath.Join(dir, "children")
			write(t, f.children, "1 "+child+"\n")
			fireOn(t.Context(), museHook, f, ask, museStop, museHoldEnv)
		}},
		{name: "muse, an event past the bound showing no trace", fire: func(t *testing.T, ask stopAsk) {
			f := museStopBox(t)
			main := filepath.Join(t.TempDir(), "session.jsonl")
			// Past the bound, its kind in the middle: neither end the hook keeps shows it.
			write(t, main, trace+`{"payload_type":"runtime.session","payload":{"event":{"input":"`+
				strings.Repeat("x", engineLineBytes)+`","kind":"model_input_trace_recorded","z":"`+
				strings.Repeat("x", 32<<10)+`"}}}`+"\n")
			write(t, f.pointer, main+"\n0\n")
			f.limit = 10
			fireOn(t.Context(), museHook, f, ask, museStop, museHoldEnv)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
				tc.fire(t, (&stopRig{}).ask(e))
				tries := e.all()
				if len(tries) != 1 {
					t.Fatalf("the Stop reported %d times, want once", len(tries))
				}
				if got := tries[0].report.StepsLeft; !reflect.DeepEqual(got, tc.want) {
					t.Errorf("the report has %v steps left, want %v", leftOf(got), leftOf(tc.want))
				}
			})
		})
	}
}

// THE HOOK COUNTS EVERY RECORDED GROK LOG'S STEPS AS THE ENGINE DOES: each
// daemon log recorded under internal/sandbox/executor's testdata/grok counts
// to the steps its steps.txt row states, the table the engine's cap count is
// held to, so the two counts agree on every recording; every recording has
// its row, and every row a recording read.
//
// Mutation: count usage lines or compactions, or leave a subagent's step out,
// and a recording goes red.
func TestTheHookCountsEveryRecordedGrokLogsStepsAsTheEngineDoes(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "sandbox", "executor", "testdata", "grok")
	table, err := os.ReadFile(filepath.Join(root, "steps.txt"))
	if err != nil {
		t.Fatal(err)
	}
	steps := map[string]int{}
	for l := range strings.Lines(string(table)) {
		name, n, _ := strings.Cut(strings.TrimSpace(l), " ")
		if want, err := strconv.Atoi(n); err == nil && !strings.HasPrefix(name, "#") {
			steps[name] = want
		}
	}
	recorded, err := filepath.Glob(filepath.Join(root, "*", "*.daemon-log.txt"))
	if err != nil || len(recorded) == 0 {
		t.Fatalf("no recorded daemon log under %s (%v)", root, err)
	}
	seen := map[string]bool{}
	for _, path := range recorded {
		name := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		seen[name] = true
		want, ok := steps[name]
		if !ok {
			t.Errorf("%s has no row in steps.txt", name)
			continue
		}
		log, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		logs, start := t.TempDir(), filepath.Join(t.TempDir(), "daemon-start")
		write(t, filepath.Join(logs, "daemon-1.log"), string(log))
		write(t, start, "")
		if n, err := newGrokDaemonCount(start, logs, logs, "s").count(); n != want || err != nil {
			t.Errorf("%s: the hook counted %d (%v), want its %d steps", name, n, err, want)
		}
	}
	for name := range steps {
		if !seen[name] {
			t.Errorf("%s has a row in steps.txt that this test reads no recording for", name)
		}
	}
}

// AN AGY STOP COUNTS THE REQUESTS ITS STREAM HAS NOT WRITTEN YET: while a
// background command runs, agy's stream stops at the command's `tool ACTIVE`
// step (measured on 1.5.30), so the Stop counts the PreInvocation firings
// whose requests were sent, over the run's turns (invocationNum runs on), or
// the stream's own steps where that is larger, a checkpoint counted by
// neither; a firing the cap stops is no request.
//
// Mutations: the stream alone counted; the firings alone; a capped firing
// recorded, or none; the checkpoints counted beside the firings.
func TestAnAgyStopCountsTheRequestsItsStreamHasNotWrittenYet(t *testing.T) {
	t.Parallel()
	frozen := agyStreamLine("user_input", "DONE", "") + agyStreamLine("checkpoint", "DONE", "") +
		agyStreamLine("agent_response", "DONE", "") + agyStreamLine("tool", "ACTIVE", "")
	for _, tc := range []struct {
		name    string
		stream  string
		invoked []int // each PreInvocation's invocationNum, in turn
		want    int
	}{
		{name: "three sent, one stopped at the cap, the stream frozen", stream: frozen,
			invoked: []int{0, 1, 2, 10}, want: 10 - 3},
		{name: "fewer recorded than the stream shows", stream: frozen + agyStreamLine("agent_response", "DONE", ""),
			invoked: []int{0}, want: 10 - 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
				ask := (&stopRig{}).ask(e)
				f, stop, _ := agyStopBox(t, 7)
				f.stepCap, f.stream = 10, filepath.Join(t.TempDir(), "result.json")
				f.fired = filepath.Join(t.TempDir(), "agy-fired")
				write(t, f.stream, tc.stream)
				for _, n := range tc.invoked {
					fireOn(t.Context(), agyHook, f, ask,
						`{"hookEventName":"PreInvocation","invocationNum":`+strconv.Itoa(n)+`}`, hookEnv)
				}
				fireOn(t.Context(), agyHook, f, ask, stop, hookEnv)
				tries := e.all()
				if len(tries) != 1 {
					t.Fatalf("the Stop reported %d times, want once", len(tries))
				}
				if got := tries[0].report.StepsLeft; leftOf(got) != tc.want {
					t.Errorf("the report has %v steps left, want %d", leftOf(got), tc.want)
				}
			})
		})
	}
}

// leftOf is what n points at, for a message.
func leftOf(n *int) any {
	if n == nil {
		return "none"
	}
	return *n
}

// A COUNT THAT NEVER READS GIVES THE ASK UP, as a look that never reads does:
// the hold client asks again after a count that failed, so a record never
// written would rest the agent until the hook's limit; one that counts late is
// still asked, with what it counted.
//
// Mutations: give the ask up on the first count that fails; never give it up.
func TestACountThatNeverReadsGivesTheAskUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failing int
		asked   bool
	}{
		{name: "never counted", failing: math.MaxInt},
		{name: "counted on the third count", failing: 2, asked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
				f := hookFlags(t, t.TempDir())
				counts := 0
				left := hookLeft(10, func() (int, error) {
					if counts++; counts <= tc.failing {
						return 0, errors.New("no record yet")
					}
					return 3, nil
				})
				look := func(context.Context) ([]heldWork, error) { return []heldWork{{ID: "1", Kind: "shell"}}, nil }
				var errs bytes.Buffer
				start := time.Now()
				word, _ := (&stopRig{}).ask(e).ask(t.Context(), f, takeConfig{}, &errs, "grok-hook", look, left)
				tries := e.all()
				switch {
				case !tc.asked && (word.Do != "none" || len(tries) != 0 ||
					!strings.Contains(errs.String(), errHookUncounted.Error())):
					t.Errorf("never counted, the ask is %+v after %d tries (%s), want given up unasked",
						word, len(tries), errs.String())
				case !tc.asked && time.Since(start) >= time.Minute:
					t.Errorf("the ask gave up after %v, want within its first look's bound and a backoff",
						time.Since(start))
				case tc.asked && (word.Do != "end" || len(tries) != 1 || leftOf(tries[0].report.StepsLeft) != 7):
					t.Errorf("counted late, the ask is %+v after %d tries, want asked once with 7 left",
						word, len(tries))
				}
			})
		})
	}
}

// agyStreamLine is one line of an agy job's stream: a step of type and state, its
// text delta text.
func agyStreamLine(typ, state, text string) string {
	line, _ := json.Marshal(map[string]any{"event": "step_update", "step_update": map[string]any{
		"conversation_id": "c0ffee00", "state": state, "step_type": typ, "text_delta": text}})
	return string(line) + "\n"
}

// THE HOOK COUNTS THE GROK LOGS THE ENGINE CHARGES, where ~/.grok leads out of the
// box's home, itself reached through a link: its session's, and those whose Grok
// started in the home by the line above their first answer; another box's not;
// and a log that shows a request and says neither is left out, the count unknown
// only where none is known to be the run's.
//
// Mutations, each red: count every log; judge by the session alone; take the home
// as spelled alone; call the count unknown for an unsaid log; count none known as
// no step; read past the first answer; judge one that gained nothing.
func TestTheHookCountsTheGrokLogsOfItsBoxsHome(t *testing.T) {
	t.Parallel()
	const step, answer = grokStepPrefix + "{}\n", grokUsagePrefix + "{}\n"
	turnOf := func(session string) string { return grokTurnPrefix + `{"conversationId":"` + session + `"}` + "\n" }
	serving := func(dir string) string { return "[mcp x] serving " + dir + grokServingEnd + "\n" }
	asked := turnOf("another") + step + answer + step
	for name, tc := range map[string]struct {
		log     func(home, others string) string
		listed  bool // as large at the launch
		alone   bool // no log of its session's beside it
		want    int
		unknown bool
	}{
		"its session's":                   {log: func(_, _ string) string { return serving("/tmp") + turnOf("s") + step + answer }, want: 2},
		"one its shell started":           {log: func(home, _ string) string { return serving(home+"/workspace") + asked }, want: 3},
		"another box's":                   {log: func(_, others string) string { return serving(others) + asked }, want: 1},
		"another box's, this home later":  {log: func(home, others string) string { return serving(others) + asked + serving(home) }, want: 1},
		"one started elsewhere":           {log: func(_, _ string) string { return serving("/tmp") + asked }, want: 1},
		"one that names no directory":     {log: func(_, _ string) string { return asked }, want: 1},
		"one that names it too late":      {log: func(home, _ string) string { return asked + serving(home) }, want: 1},
		"two that differ":                 {log: func(home, _ string) string { return serving("/tmp") + serving(home) + asked }, want: 1},
		"one in another form":             {log: func(home, _ string) string { return "[mcp x] serving " + home + "\n" + asked }, want: 1},
		"none known to be the run's":      {log: func(_, _ string) string { return serving("/tmp") + asked }, alone: true, unknown: true},
		"elsewhere, nothing asked yet":    {log: func(_, _ string) string { return serving("/tmp") }, want: 1},
		"elsewhere, nothing gained since": {log: func(_, _ string) string { return serving("/tmp") + asked }, listed: true, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			boxes, logs, start := filepath.Join(root, "boxes"), filepath.Join(root, "shared"), filepath.Join(root, "daemon-start")
			for _, dir := range []string{logs, filepath.Join(boxes, "h1", "home")} {
				if err = os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.Symlink(boxes, filepath.Join(root, "linked")); err != nil {
				t.Fatal(err)
			}
			log := tc.log(filepath.Join(boxes, "h1", "home"), filepath.Join(boxes, "h2", "home"))
			if !tc.alone {
				write(t, filepath.Join(logs, "daemon-1.log"), turnOf("s")+step)
			}
			write(t, filepath.Join(logs, "daemon-2.log"), log)
			sizes := ""
			if tc.listed {
				sizes = strconv.Itoa(len(log)) + " daemon-2.log\n"
			}
			write(t, start, sizes)
			n, err := newGrokDaemonCount(start, logs, filepath.Join(root, "linked", "h1", "home"), "s").count()
			if errors.Is(err, errCountUnknown) != tc.unknown || !tc.unknown && (n != tc.want || err != nil) {
				t.Errorf("the hook counted %d (%v), want %d, unknown: %v", n, err, tc.want, tc.unknown)
			}
		})
	}
}
