package executor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenScheduleRecording is the session's updates of a run on Qwen Code 0.28.4
// that scheduled jobs, recorded on the build VM: a recurring job, a durable
// one, one deleted, a one-time job and a loop wakeup, each by its call; a
// list; the fires of the one-time job and of the wakeup; a list again.
func qwenScheduleRecording(t *testing.T) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "schedule.updates.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var updates []map[string]any
	for line := range strings.Lines(string(raw)) {
		var u map[string]any
		if err := json.Unmarshal([]byte(line), &u); err != nil {
			t.Fatal(err)
		}
		updates = append(updates, u)
	}
	return updates
}

// qwenCron is the updates of one scheduling call of the main agent's in the
// shape 0.28.4 sends them: the recording's first call, its id and tool made
// call and tool, its input input and its result's output.
func qwenCron(t *testing.T, call, tool string, input map[string]any, output string) []map[string]any {
	t.Helper()
	recorded := qwenScheduleRecording(t)[:5]
	id := recorded[0]["toolCallId"].(string)
	var updates []map[string]any
	for _, u := range recorded {
		raw, _ := json.Marshal(u)
		var made map[string]any
		_ = json.Unmarshal([]byte(strings.ReplaceAll(strings.ReplaceAll(string(raw), id, call), `"cron_create"`, `"`+tool+`"`)), &made)
		switch made["status"] {
		case "in_progress":
			made["rawInput"] = input
		case "completed":
			made["rawOutput"] = output
		}
		updates = append(updates, made)
	}
	return updates
}

// A QWEN RUN NAMES THE JOBS IT LEFT WITH QWEN CODE'S OWN SCHEDULER: each job a
// cron call made that nothing ended, by its schedule, kind and prompt, a
// durable one so marked; a job deleted, a one-time job or a wakeup that fired,
// and a wakeup whose time has passed, are not.
//
// Mutations: write no line, keep a deleted job, keep a one-time job or a
// wakeup past its fire, or keep a wakeup past its time: red.
func TestAQwenRunNamesTheJobsItLeftScheduled(t *testing.T) {
	t.Parallel()
	recording := qwenScheduleRecording(t)
	fires := slices.IndexFunc(recording, func(u map[string]any) bool { return u["sessionUpdate"] == "user_message_chunk" })
	for _, c := range []struct {
		name    string
		updates []map[string]any
	}{
		{"to the end", recording},
		{"before the fires, the one-time job left out", append(slices.Clone(recording[:20]), recording[25:fires]...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, stream, code := qwenLeft(t, map[string]any{"asks": []map[string]any{{"tasks": []any{}}}, "updates": c.updates})
			res := executor.QwenCode{}.Parse(stream)
			want := []string{"*/9 * * * * (recurring): check the deploy", "0 * * * * (recurring, durable): hourly"}
			if code != 0 || !slices.Equal(res.Scheduled, want) || res.ScheduledMore != 0 {
				t.Errorf("exit %d: the run names the pending jobs %q and %d more, want %q", code, res.Scheduled, res.ScheduledMore, want)
			}
		})
	}
}

// qwenWakeup is a loop_wakeup call's updates: a wakeup id set for at (an ISO
// time, or the stand-in's @IN<ms>@) to say prompt.
func qwenWakeup(t *testing.T, call, id, at, prompt string) []map[string]any {
	return qwenCron(t, call, "loop_wakeup", map[string]any{"prompt": prompt, "delaySeconds": 60, "reason": "probe"},
		"Loop wakeup "+id+" scheduled for "+at+" — probe")
}

// qwenNever is a recurring job's cron_create updates whose schedule names no
// minute to come, so it is never due.
func qwenNever(t *testing.T, prompt string) []map[string]any {
	return qwenCron(t, "cron-never", "cron_create", map[string]any{"cron": "0 0 31 2 *", "prompt": prompt, "recurring": true},
		"Scheduled e0e0e0e0 (0 0 31 2 *)")
}

// A QWEN WAKEUP IS A SCHEDULED FIRE LIKE A CRON JOB'S: a loop wakeup's prompt
// beginning a turn as the note goes in is named folded, by the wakeup's time
// and its prompt as Qwen Code keeps it, trimmed.
//
// Mutations: read a fire from `loop` as no fire, or keep a prompt untrimmed:
// red.
func TestAHeldQwenRunNamesTheWakeupItsNoteCrossed(t *testing.T) {
	t.Parallel()
	stream, code, _, _, _ := qwenHeldRun(t, map[string]any{"launched": []string{"c1"},
		"updates": qwenWakeup(t, "wake-1", "w0w0w0w0", "@IN0@", "  LOOPMARK wake\n"),
		"fold":    map[string]any{"prompt": "LOOPMARK wake", "source": "loop", "atMs": 0},
		"asks":    []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
	res := executor.QwenCode{}.Parse(stream)
	if code != 0 || len(res.Folded) != 1 || !strings.HasSuffix(res.Folded[0], "Z (wakeup): LOOPMARK wake") || res.DroppedUnnamed {
		t.Errorf("exit %d: the run names %q folded, others unnamed %v; want the wakeup", code, res.Folded, res.DroppedUnnamed)
	}
}

// A QWEN CROSSING NAMES WHAT WAS DUE AS THE FIRE BEGAN: read at the fire, a
// wakeup set for three seconds after it is not named though the note's turn
// runs past it. A one-time job, durable, whose minute comes within 90 s is
// named dropped where that minute is a multiple of 30, which Qwen Code may
// fire up to 90 s early, and not where it is any other, which it fires no
// earlier than its minute. The half-hour case stops the run's schedule clock
// five seconds into the minute before; the other runs on the wall clock, the
// note's turn running past the wakeup's time.
//
// Mutations: read what was due once the note's turn ends, fire every one-time
// job up to 90 s early, fire none early, or keep the scheduling on the wall
// clock: red.
func TestAQwenCrossingNamesWhatWasDueAsTheFireBegan(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		env     []string
		early   bool
		dropped bool
	}{
		{"a minute no multiple of 30", nil, true, false},
		// A DAY OF NO CLOCK CHANGE, so the minute before is a minute long anywhere.
		{"a half-hour minute", []string{"QWEN_FAKE_CLOCK_MS=" +
			strconv.FormatInt(time.Date(2030, time.March, 4, 10, 29, 5, 0, time.Local).UnixMilli(), 10)}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			once := qwenCron(t, "cron-once", "cron_create", map[string]any{"cron": "@CRONNEXT@", "prompt": "CRONMARK-O once",
				"recurring": false, "durable": true}, "Scheduled f0f0f0f0 (@CRONNEXT@)")
			updates := append(append(qwenNever(t, "CRONMARK-A tick"), once...),
				qwenWakeup(t, "wake-1", "w0w0w0w0", "@IN13000@", "LOOPMARK later")...)
			stream, code, _, _, _ := qwenHeldRunEnv(t, nil, c.env, map[string]any{"launched": []string{"c1"}, "updates": updates,
				"early": c.early, "fold": map[string]any{"prompt": "CRONMARK-A tick", "atMs": 10_000, "slowMs": 5000},
				"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
				`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
			res := executor.QwenCode{}.Parse(stream)
			named := len(res.Dropped) == 1 && strings.HasSuffix(res.Dropped[0], " (once, durable): CRONMARK-O once")
			if code != 0 || len(res.Folded) != 1 || named != c.dropped || (!c.dropped && len(res.Dropped) != 0) || res.DroppedUnnamed {
				t.Errorf("exit %d: the run names %q folded and %q dropped, others unnamed %v; want the fire folded and the once job dropped %v",
					code, res.Folded, res.Dropped, res.DroppedUnnamed, c.dropped)
			}
		})
	}
}

// A QWEN FIRE AFTER THE NOTE SHOWED CROSSED NOTHING: Qwen Code starts a fire
// queued behind a prompt before it answers that prompt (measured on 0.28.4),
// a turn of its own, so the run names no crossing.
//
// Mutation: count a fire as a crossing until the note's turn ends: red.
func TestAQwenFireAfterTheNoteShowedCrossedNothing(t *testing.T) {
	t.Parallel()
	stream, code, _, _, _ := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "updates": qwenNever(t, "CRONMARK-A tick"),
		"fold": map[string]any{"prompt": "CRONMARK-A tick", "atMs": 0, "after": true},
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
	res := executor.QwenCode{}.Parse(stream)
	if code != 0 || len(res.Folded) != 0 || len(res.Dropped) != 0 || res.DroppedUnnamed {
		t.Errorf("exit %d: the run names %q folded and %q dropped, others unnamed %v; want no crossing",
			code, res.Folded, res.Dropped, res.DroppedUnnamed)
	}
}

// A QWEN CROSSING SAYS OTHERS MAY HAVE BEEN DROPPED WHERE THE RUN CANNOT SEE
// EVERY JOB: a durable job an earlier run left with the project, which Qwen
// Code fires in this one, or an earlier fire of no job the run saw made.
//
// Mutation: read neither: red.
func TestAQwenCrossingIsUnsureOfJobsItCannotSee(t *testing.T) {
	t.Parallel()
	fold := map[string]any{"prompt": "CRONMARK-A tick", "atMs": 0}
	agent := map[string]any{"tasks": []any{qwenTask("agent", "c1", "running")}}
	// A FIRE'S TURN holds the gate until a beat at rest, which the second ask
	// of the tasks brings.
	unseen := map[string]any{"sessionUpdate": "user_message_chunk",
		"content": map[string]any{"type": "text", "text": "CRONMARK-X unseen"}, "_meta": map[string]any{"source": "cron"}}
	for _, c := range []struct {
		name    string
		durable bool
		updates []map[string]any
	}{
		{"a durable job of an earlier run", true, qwenNever(t, "CRONMARK-A tick")},
		{"a fire of no job seen made", false, append(qwenNever(t, "CRONMARK-A tick"), unseen)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var config map[string]any
			if c.durable {
				home := t.TempDir()
				tasks := filepath.Join(home, "tmp", "0123abcd", "scheduled_tasks.json")
				if err := os.MkdirAll(filepath.Dir(tasks), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(tasks, []byte(`[{"id":"a1b2c3d4","cron":"*/5 * * * *","prompt":"left","recurring":true}]`), 0o600); err != nil {
					t.Fatal(err)
				}
				config = map[string]any{"qwenHome": home}
			}
			stream, code, _, _, _ := qwenHeldRunWith(t, config, map[string]any{"launched": []string{"c1"}, "updates": c.updates, "fold": fold,
				"asks": []map[string]any{agent, {"tasks": agent["tasks"], "busy": "end"}}}, 60_000,
				`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
			res := executor.QwenCode{}.Parse(stream)
			if code != 0 || len(res.Folded) != 1 || !res.DroppedUnnamed {
				t.Errorf("exit %d: the run names %q folded, others unnamed %v; want A folded and others unnamed", code, res.Folded, res.DroppedUnnamed)
			}
		})
	}
}

// A QWEN WAKEUP REPLACES THE ONE PENDING: Qwen Code keeps one loop wakeup at a
// time, a new one replacing the last (measured on 0.28.4), so the run names
// the newest alone as left.
//
// Mutation: keep every wakeup set: red.
func TestAQwenWakeupReplacesTheOnePending(t *testing.T) {
	t.Parallel()
	updates := append(qwenWakeup(t, "wake-1", "w1w1w1w1", "@IN600000@", "LOOPMARK first"),
		qwenWakeup(t, "wake-2", "w2w2w2w2", "@IN900000@", "LOOPMARK second")...)
	_, stream, code := qwenLeft(t, map[string]any{"asks": []map[string]any{{"tasks": []any{}}}, "updates": updates})
	res := executor.QwenCode{}.Parse(stream)
	if code != 0 || len(res.Scheduled) != 1 || !strings.HasSuffix(res.Scheduled[0], "Z (wakeup): LOOPMARK second") {
		t.Errorf("exit %d: the run names the pending jobs %q, want the second wakeup alone", code, res.Scheduled)
	}
}

// A QWEN LOOP'S FIRE NAMES ITS JOB BY ITS ECHO: Qwen Code fires a /loop job's
// sentinel prompt with an echo of its own (loop-sentinel.updates.jsonl, a
// `<<loop.md>>` job made and fired on 0.28.4), so a fire folded into the
// note's turn names that job where it is the one job pending its echo may be
// of, and says others may have been dropped where two are: "Loop tick — …" is
// a loop.md sentinel's alone, and "Autonomous loop tick" any sentinel's, a
// `<<loop.md>>` job firing so with loop.md missing. A wakeup fires from
// "loop" and a cron job from "cron", so two of one prompt are told apart.
//
// Mutation: match a fire on its prompt alone, on any sentinel whatever the
// count or the echo, on its echo's own family alone, or whatever its source:
// red.
func TestAQwenLoopsFireNamesItsJobByItsEcho(t *testing.T) {
	t.Parallel()
	recorded := qwenLoopRecording(t)
	made, echo := recorded[:5], recorded[len(recorded)-1]["content"].(map[string]any)["text"].(string)
	second := qwenCron(t, "cron-dynamic", "cron_create", map[string]any{"cron": "0 0 31 2 *", "prompt": "<<loop.md-dynamic>>",
		"recurring": true}, "Scheduled d0d0d0d0 (0 0 31 2 *)")
	autonomous := qwenCron(t, "cron-autonomous", "cron_create", map[string]any{"cron": "0 0 31 2 *",
		"prompt": "<<autonomous-loop>>", "recurring": true}, "Scheduled a0a0a0a0 (0 0 31 2 *)")
	shared := append(qwenWakeup(t, "wake-1", "w0w0w0w0", "@IN600000@", "LOOPMARK same"), qwenNever(t, "LOOPMARK same")...)
	const loopMd = "* * * * * (recurring): <<loop.md>>"
	for name, tc := range map[string]struct {
		updates []map[string]any
		echo    string
		source  string
		folded  []string
		unsure  bool
	}{
		"one /loop job":                   {made, echo, "cron", []string{loopMd}, false},
		"loop.md missing":                 {made, "Autonomous loop tick", "cron", []string{loopMd}, false},
		"two loop.md jobs":                {append(slices.Clone(made), second...), echo, "cron", nil, true},
		"a loop.md job and an autonomous": {append(slices.Clone(made), autonomous...), echo, "cron", []string{loopMd}, false},
		"the autonomous echo of two":      {append(slices.Clone(made), autonomous...), "Autonomous loop tick", "cron", nil, true},
		"a wakeup's prompt a job shares":  {shared, "LOOPMARK same", "loop", []string{"Z (wakeup): LOOPMARK same"}, false},
		"a job's prompt a wakeup shares":  {shared, "LOOPMARK same", "cron", []string{"0 0 31 2 * (recurring): LOOPMARK same"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stream, code, _, _, _ := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "updates": tc.updates,
				"fold": map[string]any{"prompt": tc.echo, "source": tc.source, "atMs": 0},
				"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
				`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
			res := executor.QwenCode{}.Parse(stream)
			folded := len(res.Folded) == len(tc.folded)
			for i := range tc.folded {
				folded = folded && strings.HasSuffix(res.Folded[i], tc.folded[i])
			}
			if code != 0 || !folded || res.DroppedUnnamed != tc.unsure {
				t.Errorf("exit %d: the run names %q folded, others unnamed %v; want %q and %v",
					code, res.Folded, res.DroppedUnnamed, tc.folded, tc.unsure)
			}
		})
	}
}

// qwenLoopRecording is loop-sentinel.updates.jsonl's updates: a `<<loop.md>>`
// job made by its call, a list, and its fire's echo, recorded on 0.28.4.
func qwenLoopRecording(t *testing.T) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "loop-sentinel.updates.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var updates []map[string]any
	for line := range strings.Lines(string(raw)) {
		var u map[string]any
		if err := json.Unmarshal([]byte(line), &u); err != nil {
			t.Fatal(err)
		}
		updates = append(updates, u)
	}
	return updates
}
