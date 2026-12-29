package executor_test

import (
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenCappedRun is a run of the helper whose cap leaves its brief left steps, its session
// after the brief background, held where words are given (qwenHeldRun). One that waits for
// what never comes is stopped at its sixtieth look at the session's tasks, a minute in, and
// exits 143.
func qwenCappedRun(t *testing.T, left int, background map[string]any, words ...string) (stream []byte, code int,
	saw, heard []map[string]any) {
	t.Helper()
	briefed := executor.QwenCode{}.Parse(qwenFixture(t, "0.28.4", "acp-note.jsonl")).Turns
	if briefed == 0 {
		t.Fatal("the recorded brief shows no request")
	}
	background = maps.Clone(background)
	background["stopAt"] = 60
	config := map[string]any{"turnCap": briefed + left}
	if len(words) > 0 {
		stream, code, saw, _, heard = qwenHeldRunWith(t, config, background, 60_000, words...)
		return stream, code, saw, heard
	}
	run := startQwenHelper(t, "", "acp-note.jsonl", config, "QWEN_FAKE_BACKGROUND="+string(mustJSON(t, background)))
	stream, _ = io.ReadAll(run.stdout)
	_ = run.cmd.Wait()
	return stream, run.cmd.ProcessState.ExitCode(), run.standinSaw(t), nil
}

// qwenTook is how many turns Qwen Code asked for about what (a call's, or a shell's id) the
// helper took and refused.
func qwenTook(saw []map[string]any, what string) (taken, refused int) {
	for _, s := range saw {
		switch {
		case s["turn"] != what:
		case reflect.DeepEqual(s["answer"], map[string]any{}):
			taken++
		case reflect.DeepEqual(s["answer"], map[string]any{"accepted": false}):
			refused++
		}
	}
	return taken, refused
}

// qwenCancels is how many times the helper cancelled what the session had under way.
func qwenCancels(saw []map[string]any) (n int) {
	for _, s := range saw {
		if s["method"] == "session/cancel" {
			n++
		}
	}
	return n
}

// A QWEN RUN WITH FEWER THAN TWO STEPS LEFT UNDER ITS CAP TAKES NO TURN ON WORK THAT
// ENDED: the turn Qwen Code asks for to tell its main agent would replace what that agent
// answered, or end the run at its cap. So it is refused, held or not, and the run is over, a
// success with its answer and the sub-agent nobody heard marked cut, though Qwen Code
// beats the notice's hold for good. With two left the agent is told.
//
// Mutations, each red: take the turn with one step left; refuse it with two; wait for one
// refused, or for its hold to go; read the cap in a held run alone.
func TestAQwenRunShortOfStepsTakesNoTurnOnWorkThatEnded(t *testing.T) {
	t.Parallel()
	completed := qwenTask("agent", "c1", "completed")
	background := map[string]any{"launched": []string{"c1"}, "asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}},
		{"tasks": []any{completed}, "startTurn": map[string]any{"agent": "c1", "text": "WOKEN"}}, {"tasks": []any{completed}}}}
	for left, want := range []struct {
		text string
		gap  types.SubagentGap
	}{{"Final answer.", types.SubagentCut}, {"Final answer.", types.SubagentCut}, {"WOKEN", ""}} {
		for how, words := range map[string][]string{"held": {`{"do":"hold"}`}, "asking nothing": nil} {
			t.Run(fmt.Sprintf("%d left, %s", left, how), func(t *testing.T) {
				t.Parallel()
				stream, code, saw, _ := qwenCappedRun(t, left, background, words...)
				res, gap := executor.QwenCode{}.Parse(stream), executor.SubagentGapOf(executor.QwenCode{}, stream)
				if code != 0 || !res.Success || res.Text != want.text || gap != want.gap {
					t.Errorf("exit %d, success %v (%s): the run answers %q, marked %q; want %q, marked %q",
						code, res.Success, res.Error, res.Text, gap, want.text, want.gap)
				}
				if taken, refused := qwenTook(saw, "c1"); (taken > 0) != (left >= 2) || (refused > 0) != (left < 2) {
					t.Errorf("the turn on its sub-agent's end was taken %d times and refused %d", taken, refused)
				}
			})
		}
	}
}

// THE STEPS A HELD QWEN RUN HAS LEFT ARE WHAT ALL ITS AGENTS LEAVE OF ITS CAP: a request of
// a sub-agent's in the foreground counts once, though Qwen Code tells it twice, and one of a
// background one's by its lifecycle, all Qwen Code says of it; memory's own, and a request
// that failed, are no steps.
//
// Mutations, each red: count the main agent's alone; a foreground sub-agent's by its usage
// too; memory's; one that failed.
func TestAHeldQwenRunsStepsLeftCountEveryAgentsRequests(t *testing.T) {
	t.Parallel()
	const at = "general-purpose-call_f1"
	life := func(phase string) map[string]any {
		return map[string]any{"executionLifecycle": map[string]any{"v": 1, "kind": "request", "executionId": "exec-f1",
			"promptId": "s#" + at + "#0", "subagentId": at, "model": "stub-model", "phase": phase, "outcome": "success"}}
	}
	var updates []map[string]any
	for _, meta := range []map[string]any{life("started"), life("ended"),
		{"usage": map[string]any{"inputTokens": 1, "outputTokens": 1}, "parentToolCallId": "call_f1"}} {
		updates = append(updates, map[string]any{"sessionUpdate": "agent_message_chunk",
			"content": map[string]any{"type": "text", "text": ""}, "_meta": meta})
	}
	agent, shell := qwenTask("agent", "c1", "running"), qwenTask("shell", "bg_0123abcd", "running")
	made := func(agent, outcome string) map[string]any { return map[string]any{"agent": agent, "outcome": outcome} }
	stream, code, _, heard := qwenCappedRun(t, 20, map[string]any{"launched": []string{"c1"}, "updates": updates, "cancelQuiet": "together",
		"asks": []map[string]any{{"tasks": []any{agent, shell}}, {"tasks": []any{agent, shell}, "requests": []any{
			made("general-purpose-c1", "success"), made("general-purpose-c1", "success"), made("general-purpose-c1", "error"),
			made("managed-auto-memory-extractor-1", "success")}}, {"tasks": []any{agent}}}},
		`{"do":"hold"}`, `{"do":"end","why":"the engine ended it"}`)
	var left []any
	for _, h := range heard {
		if report, _ := h["report"].(map[string]any); report != nil && report["working"] != true {
			left = append(left, report["steps_left"])
		}
	}
	if want := []any{19.0, 17.0}; code != 0 || !slices.Equal(left, want) {
		t.Errorf("exit %d: the engine was told %v steps left, want %v:\n%s", code, left, want, stream)
	}
}

// A NOTICE'S TURN REFUSED FOR GOOD LEAVES THE ANSWER ALONE: past its fourth ask Qwen Code
// says it keeps the notice, in the frame of its agent's words, as the run waits for a
// sub-agent still at work.
//
// Mutation: take that for the agent's words.
func TestANoticeQwenCodeGivesUpTellingOfIsNoPartOfTheAnswer(t *testing.T) {
	t.Parallel()
	ended, works := qwenTask("agent", "c1", "completed"), qwenTask("agent", "c2", "running")
	stream, code, _, _ := qwenCappedRun(t, 1, map[string]any{"launched": []string{"c1", "c2"}, "asks": []map[string]any{
		{"tasks": []any{qwenTask("agent", "c1", "running"), works}},
		{"tasks": []any{ended, works}, "startTurn": map[string]any{"agent": "c1", "text": "WOKEN"}},
		{"tasks": []any{ended, works}, "gaveUp": []any{ended, qwenTask("agent", "c2", "completed")}}}})
	const gaveUp = "Background result retained after repeated start failures"
	if !strings.Contains(string(stream), gaveUp) {
		t.Fatalf("the run ended (exit %d) before Qwen Code gave the notice up:\n%s", code, stream)
	}
	res := executor.QwenCode{}.Parse(stream)
	if code != 0 || !res.Success || res.Text != "Final answer." || !strings.Contains(res.Transcript, gaveUp) {
		t.Errorf("exit %d, success %v (%s), the run answers %q, its transcript saying %v; want the answer its agent gave",
			code, res.Success, res.Error, res.Text, strings.Contains(res.Transcript, gaveUp))
	}
}

// A SCHEDULED PROMPT THAT COMES DUE IN A QWEN RUN SHORT OF STEPS IS CANCELLED, AND ITS JOB
// NAMED: Qwen Code asks nobody before it runs one, and its turn would replace the run's
// answer or end it at its cap. One shown before the brief is answered is cancelled only then,
// since the cancel ends the brief too. A sub-agent at work is waited for as ever, and every
// job still there is named, its time come or not. With two steps left the prompt runs.
//
// Mutations, each red: cancel none; cancel one with two left; cancel at once; take the words
// or the call of the turn cancelled, or Qwen Code's own on the jobs the cancel ended; name
// the jobs yet to come alone.
func TestAScheduledPromptDueInAQwenRunShortOfStepsIsCancelled(t *testing.T) {
	t.Parallel()
	const tick, final = "CRONMARK tick", "Final answer."
	jobs := append(qwenCron(t, "cron-a0", "cron_create", map[string]any{"cron": "* * * * *", "prompt": tick, "recurring": false},
		"Scheduled a0a0a0a0 (* * * * *)"), qwenWakeup(t, "wake-1", "w0w0w0w0", "@IN0@", "LOOPMARK wake")...)
	agent, shell := qwenTask("agent", "c1", "running"), qwenTask("shell", "bg_0123abcd", "running")
	const left = "Session ending. 1 active loop cancelled:\n  - [w0w0w0w0] wakeup at 2026-12-29T09:00:00.000Z: LOOPMARK wake"
	atRest := func(ends bool) map[string]any {
		b := map[string]any{"launched": []string{"c1"}, "updates": jobs, "cancelQuiet": "together", "jobsLeft": left, "asks": []map[string]any{
			{"tasks": []any{agent}}, {"tasks": []any{agent}, "busy": "start", "busyText": tick, "says": "TICKED"}, {"tasks": []any{agent}},
			{"tasks": []any{agent, shell}}}}
		if ends {
			b["asks"].([]map[string]any)[2]["busy"] = "end"
		}
		return b
	}
	behind := map[string]any{"updates": jobs, "jobsLeft": left, "asks": []map[string]any{{"tasks": []any{}}},
		"fold": map[string]any{"prompt": tick, "atMs": 0, "brief": true, "says": "TICKED"}}
	ended := maps.Clone(atRest(false))
	ended["asks"] = append(slices.Clone(ended["asks"].([]map[string]any)[:3]), map[string]any{"tasks": []any{qwenTask("agent", "c1", "completed")}})
	held := []string{`{"do":"hold"}`, `#2 {"do":"end","why":"the engine ended it"}`}
	for _, tc := range []struct {
		name       string
		left       int
		background map[string]any
		words      []string
		cancels    int
		gap        types.SubagentGap
	}{
		{"at rest, held", 1, atRest(false), held, 1, types.SubagentCut},
		{"at rest beside a sub-agent, asking nothing", 0, ended, nil, 1, types.SubagentCut},
		{"behind the brief", 1, behind, nil, 1, ""},
		{"with two left", 2, atRest(true), held, 0, types.SubagentCut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stream, code, saw, _ := qwenCappedRun(t, tc.left, tc.background, tc.words...)
			res, gap := executor.QwenCode{}.Parse(stream), executor.SubagentGapOf(executor.QwenCode{}, stream)
			if cancels := qwenCancels(saw); code != 0 || !res.Success || cancels != tc.cancels || gap != tc.gap {
				t.Errorf("exit %d, success %v (%s), %d turns cancelled, marked %q; want %d and %q",
					code, res.Success, res.Error, cancels, gap, tc.cancels, tc.gap)
			}
			if (res.Text == final) != (tc.cancels > 0) {
				t.Errorf("the run answers %q", res.Text)
			}
			named := slices.ContainsFunc(res.Scheduled, func(s string) bool { return s == "* * * * * (once): "+tick })
			woken := slices.ContainsFunc(res.Scheduled, func(s string) bool { return strings.HasSuffix(s, "Z (wakeup): LOOPMARK wake") })
			if want := tc.cancels > 0; named != want || woken != want {
				t.Errorf("the run names the jobs %q left, want both named %v", res.Scheduled, want)
			}
		})
	}
}

// A WAKEUP YET TO COME HOLDS NO QWEN RUN OPEN: 0.33.1 and 0.34.0 beat a session hold for one
// from the turn that set it until it fires, up to an hour on, with no turn under way. So the
// run is at rest beside it: it reports what it left running, says the engine's note and ends
// on the engine's word, after a scheduled turn of the session's own too.
//
// Mutations, each red: take the hold for a turn; end a scheduled turn only on a beat that
// holds nothing.
func TestAQwenWakeupYetToComeHoldsNoRunOpen(t *testing.T) {
	t.Parallel()
	agent := []any{qwenTask("agent", "c1", "running")}
	for name, asks := range map[string][]map[string]any{
		"alone":                  {{"tasks": agent}},
		"after a scheduled turn": {{"tasks": agent, "busy": "start"}, {"tasks": agent, "busy": "end"}, {"tasks": agent}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, code, saw, heard := qwenCappedRun(t, 20, map[string]any{"launched": []string{"c1"}, "wakeup": true, "cancelQuiet": "together", "asks": asks},
				`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
			if code != 0 || !slices.ContainsFunc(saw, func(s map[string]any) bool { return s["prompt"] == "HOLD-NOTE-1" }) {
				t.Errorf("exit %d: the hold client heard %v, want the run at rest, the note said and the engine's end", code, heard)
			}
		})
	}
}

// A NOTE OF THE ENGINE'S IS GIVEN UP ONCE THE STEPS FOR IT ARE SPENT: one waiting behind a
// scheduled turn, while a sub-agent at work spends what the run had left, is not said, since
// its turn could only replace the answer or end the run at its cap. The run reports itself
// at rest again, the note unheard and one step left, for the engine to end it.
//
// Mutation: say it all the same: red.
func TestAHeldQwenRunGivesUpTheEnginesNoteOnceItsStepsAreSpent(t *testing.T) {
	t.Parallel()
	agent := []any{qwenTask("agent", "c1", "running")}
	_, code, saw, heard := qwenCappedRun(t, 2, map[string]any{"launched": []string{"c1"}, "cancelQuiet": "together", "asks": []map[string]any{
		{"tasks": agent}, {"tasks": agent, "busy": "start"}, {"tasks": agent, "requests": []any{map[string]any{"agent": "general-purpose-c1"}}},
		{"tasks": agent, "busy": "end"}, {"tasks": agent}}},
		`working {"do":"say","say":"HOLD-NOTE-1","said":1}`, `{"do":"end","why":"the engine ended it"}`)
	var last map[string]any
	for _, h := range heard {
		if report, _ := h["report"].(map[string]any); report != nil && report["working"] != true {
			last = report
		}
	}
	said := slices.ContainsFunc(saw, func(s map[string]any) bool { return s["prompt"] != nil })
	if code != 0 || said || last["said"] != 0.0 || last["steps_left"] != 1.0 {
		t.Errorf("exit %d, the note said %v: the last report at rest is %v, want the note unsaid and one step left", code, said, last)
	}
}

// A PERSON'S NOTE THAT FINDS A QWEN RUN AT REST NEEDS A STEP: with one left it is said, the
// agent's to answer; with none it stays unread, for the run's review, since its turn would
// only end the run at its cap.
//
// Mutations, each red: say one with none left; hold one back with one left.
func TestAHeldQwenRunSaysAPersonsNoteOnlyWithAStepLeft(t *testing.T) {
	t.Parallel()
	const end = `{"do":"end","why":"the engine ended it"}`
	agent, shell := qwenTask("agent", "c1", "running"), qwenTask("shell", "bg_0123abcd", "running")
	briefed := executor.QwenCode{}.Parse(qwenFixture(t, "0.28.4", "acp-note.jsonl")).Turns
	for left, tc := range []struct {
		words []string
		text  string
		read  []string
	}{{[]string{`{"do":"hold"}`, "#2 " + end}, "Final answer.", nil}, {[]string{`working {"do":"hold"}`, end}, "NOTE-HEARD", []string{"n-1"}}} {
		t.Run(fmt.Sprintf("%d left", left), func(t *testing.T) {
			t.Parallel()
			bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "use staging", AtRest: true})
			helper, log := executor.HoldHelper(t, tc.words...)
			bridge.asked = log
			hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
				"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": 60_000}
			run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"hold": hold, "turnCap": briefed + left},
				"QWEN_FAKE_BACKGROUND="+string(mustJSON(t, map[string]any{"launched": []string{"c1"}, "noDrain": true, "cancelQuiet": "together",
					"stopAt": 60, "asks": []map[string]any{{"tasks": []any{agent}}, {"tasks": []any{agent}}, {"tasks": []any{agent}},
						{"tasks": []any{agent}}, {"tasks": []any{agent, shell}}}})))
			stream, _ := io.ReadAll(run.stdout)
			_ = run.cmd.Wait()
			res := executor.QwenCode{}.Parse(stream)
			if code := run.cmd.ProcessState.ExitCode(); code != 0 || !res.Success || res.Text != tc.text || !slices.Equal(bridge.read(), tc.read) {
				t.Errorf("exit %d, success %v (%s): the run answers %q, the notes read %v; want %q and %v",
					code, res.Success, res.Error, res.Text, bridge.read(), tc.text, tc.read)
			}
		})
	}
}

// WHAT QWEN CODE OPENS ONCE A RUN IS OVER LEAVES ITS ANSWER ALONE: while it is still open for
// what its memory saves, a scheduled prompt that comes due is cancelled and a turn asked for on
// a command's end refused, as often as it is asked, whatever steps are left.
//
// Mutations, each red: take turns until Qwen Code is closed; take the words or the call of
// the turn cancelled.
func TestATurnQwenCodeOpensPastARunsEndLeavesItsAnswerAlone(t *testing.T) {
	t.Parallel()
	run := startQwenHelper(t, "", "acp-note.jsonl", nil, "QWEN_FAKE_MEMORY="+string(mustJSON(t, []map[string]any{
		{"when": "usage", "turn": "cron", "says": "TICKED"}, {"when": "usage", "turn": "shell"}})))
	stream, _ := io.ReadAll(run.stdout)
	_ = run.cmd.Wait()
	saw, res := run.standinSaw(t), executor.QwenCode{}.Parse(stream)
	taken, refused := qwenTook(saw, "bg_late0000")
	if code := run.cmd.ProcessState.ExitCode(); code != 0 || !res.Success || res.Text != "Final answer." || taken != 0 || refused == 0 ||
		qwenCancels(saw) != 1 {
		t.Errorf("exit %d, success %v (%s): the run answers %q, a turn past its end taken %d times and refused %d, and %d cancelled",
			code, res.Success, res.Error, res.Text, taken, refused, qwenCancels(saw))
	}
}

// A HELD QWEN RUN IS REPORTED AS A SUB-AGENT AT WORK SPENDS THE LAST STEP UNDER ITS CAP,
// though what runs is the same, and the engine ends it then with the answer it gave. How
// many are left before that is no news.
//
// Mutations, each red: report only as what runs changes; report each step.
func TestAHeldQwenRunIsReportedAsItsLastStepIsSpent(t *testing.T) {
	t.Parallel()
	agent := qwenTask("agent", "c1", "running")
	asks := map[string]any{"tasks": []any{agent}, "requests": []any{map[string]any{"agent": "general-purpose-c1", "outcome": "success"}}}
	stream, code, _, heard := qwenCappedRun(t, 3, map[string]any{"launched": []string{"c1"}, "cancelQuiet": "together",
		"asks": []map[string]any{{"tasks": []any{agent}}, asks, asks, asks}}, `{"do":"hold"}`, `{"do":"hold"}`, `{"do":"end","why":"spent"}`)
	var left []any
	for _, h := range heard {
		if report, _ := h["report"].(map[string]any); report != nil && report["working"] != true {
			left = append(left, report["steps_left"])
		}
	}
	res := executor.QwenCode{}.Parse(stream)
	if want := []any{3.0, 1.0, 0.0}; code != 0 || !slices.Equal(left, want) || !res.Success || res.Text != "Final answer." {
		t.Errorf("exit %d: the engine was told %v left, want %v, and the run answers %q (%s)", code, left, want, res.Text, res.Error)
	}
}
