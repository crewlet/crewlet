package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// kimiHandHelper is a stand-in note helper for the driver's hands: each run
// appends its arguments to `fired` beside it, prints its own trouble, in its
// first run says so into the pipe `hold` beside it where there is one and
// waits for `release` there, and prints `hand-<n>` beside it, n its run's
// number, where there is one.
const kimiHandHelper = `#!/bin/sh
d=$(dirname "$0"); n=1
[ -f "$d/fired" ] && n=$(( $(wc -l < "$d/fired") + 1 ))
echo "$*" >> "$d/fired"
echo "notehelper: trouble $n" >&2
[ "$n" != 1 ] || [ ! -p "$d/hold" ] || { echo held > "$d/hold"; until [ -f "$d/release" ]; do sleep 0.05; done; }
[ ! -f "$d/hand-$n" ] || cat "$d/hand-$n"
`

// kimiToolEnded is a tool call's end as the session's socket sends it, of the
// agent agent ("main" for the main loop).
func kimiToolEnded(agent, id string) string {
	return `{"type":"item.ended","turn_id":"t_1","agent_id":"` + agent + `","item":{"type":"tool_call","item_id":"` + id +
		`","name":"Bash","status":"ended","outcome":"completed"}}`
}

// kimiSpawned is the parent's event that names its subagent agent, on which the
// driver subscribes to it.
func kimiSpawned(agent string) string {
	return `{"type":"item.updated","item_id":"c1","set":{"agent_refs":[{"agent_id":"` + agent + `","role":"child"}]},"agent_id":"main"}`
}

// kimiHands is a probe whose run hands checkouts through [kimiHandHelper],
// each firing n's text hands[n-1] ("" for none), and the helper's directory.
func kimiHands(t *testing.T, events []string, hands ...string) (*kimiProbe, string) {
	t.Helper()
	dir := t.TempDir()
	helper := filepath.Join(dir, "notehelper")
	writeHostProgram(t, helper, []byte(kimiHandHelper), 0o700)
	for i, text := range hands {
		if text == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, "hand-"+string(rune('1'+i))), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &kimiProbe{t: t, idle: make(chan struct{}, 4), events: events, checkouts: map[string]any{"helper": helper,
		"config": "/state/nested.json", "timeoutMs": 10_000, "maxOutput": 1 << 20,
		"skipped": filepath.Join(dir, "skipped")}}, dir
}

// kimiFired is each firing's arguments the stand-in helper recorded.
func kimiFired(t *testing.T, dir string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "fired"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Fields(strings.ReplaceAll(string(raw), " ", "_"))
}

// A KIMI RUN HANDS A CHECKOUT AT THE MAIN LOOP'S TOOL CALLS, EACH TEXT ONCE:
// each main-loop call's end runs a firing of kimi-nested, one at a time, and
// a firing's text is steered whole under a prompt_id of its own, with the
// run's disabled tools; a firing that hands nothing steers nothing, and a
// subagent's call (2.7.2 sends none; here one naming another agent) fires
// nothing; the helper's own trouble reaches the run's error stream, and the
// run ends 0 once every firing has settled.
//
// Mutation: fire on every event, steer an empty text, take a note's prefix,
// or drop the helper's stderr: red.
func TestAKimiRunHandsACheckoutAtTheMainLoopsToolCalls(t *testing.T) {
	probe, dir := kimiHands(t, []string{kimiSpawned("agent_sub"), kimiToolEnded("agent_sub", "call_s"),
		kimiToolEnded("main", "call_1"), kimiToolEnded("main", "call_2")}, "for `late` with root /w/late\n\nLATE", "")
	probe.denied = []string{"ToolOne", "ToolTwo"}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
	}
	want := "-adapter_kimi-nested_-config_/state/nested.json"
	if got := kimiFired(t, dir); !slices.Equal(got, []string{want, want}) {
		t.Errorf("the helper ran %q, want once per main-loop call", got)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.steers) != 1 || !strings.HasPrefix(probe.steers[0], "crewlet-checkouts-") ||
		!strings.HasSuffix(probe.steers[0], " for `late` with root /w/late\n\nLATE") {
		t.Errorf("steers = %q, want the one hand under its own prompt_id", probe.steers)
	}
	if !slices.Equal(probe.handDisabled, []string{"ToolOne,ToolTwo"}) {
		t.Errorf("the hand's disabled_tools = %q, want the run's", probe.handDisabled)
	}
	for _, n := range []string{"1", "2"} {
		if !strings.Contains(probe.stderr.String(), "notehelper: trouble "+n+"\n") {
			t.Errorf("the driver's stderr lacks firing %s's trouble:\n%s", n, &probe.stderr)
		}
	}
	// A subagent's call alone: the session goes idle as the brief is posted, and
	// no firing runs.
	sub, subDir := kimiHands(t, []string{kimiSpawned("agent_sub"), kimiToolEnded("agent_sub", "call_s")}, "SUB")
	sub.idle <- struct{}{}
	cmd, stdout = kimiDriverRun(t, sub, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the subagent's run exited %d, want 0:\n%s%s", code, stdout, &sub.stderr)
	}
	if got := kimiFired(t, subDir); len(got) != 0 {
		t.Errorf("a subagent's call ran the helper %q", got)
	}
}

// A HAND A HOOK KEEPS FROM THE MODEL NEVER ENDS A KIMI RUN: the hand
// carries no note, brief or tool of the run's, so the run goes on and ends 0,
// its outcome its last turn's before the kept hand's, the skip log saying
// once which hook kept it; a person's note the same hook keeps is still named
// on the stream as not delivered.
//
// Mutation: refuse a kept hand, take its turn for the run's outcome, write
// nothing or a line per hand, or let a kept hand hide a kept note: red.
func TestAHandAHookKeepsNeverEndsAKimiRun(t *testing.T) {
	hooks := map[string]any{"hooks": []any{map[string]any{"event": "UserPromptSubmit", "matcher": "^for |^ship", "command": "exit 2"}}}
	for _, note := range []bool{false, true} {
		t.Run(map[bool]string{false: "the hand alone", true: "and a note"}[note], func(t *testing.T) {
			probe, dir := kimiHands(t, []string{kimiToolEnded("main", "call_1"), kimiToolEnded("main", "call_2")},
				"for `late` with root /w/late", "for `later` with root /w/later")
			probe.keepHands, probe.config = true, hooks
			probe.turns = []map[string]any{{"turn_id": "t_1", "outcome": "completed", "steps": []any{map[string]any{}},
				"items": []map[string]any{}}}
			if note {
				probe.early = []map[string]any{kimiNote(1, "a", "ship it")}
				probe.turns = append(probe.turns, map[string]any{"turn_id": "t_2", "end_reason": "blocked", "steps": []any{},
					"items": []map[string]any{{"type": "user_message", "item_id": KimiNoteID("a"), "text": "ship it"}}})
			}
			cmd, stdout := kimiDriverRun(t, probe, "")
			code := kimiDriverEnds(t, cmd)
			skipped, _ := os.ReadFile(filepath.Join(dir, "skipped"))
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if note {
				if res := (Kimi{}).Parse(stdout.Bytes()); code != 0 || len(res.NotesKept) != 1 {
					t.Errorf("the driver exited %d naming %q kept, want 0 and the note named", code, res.NotesKept)
				}
				return
			}
			if code != 0 || strings.Contains(stdout.String(), "crewlet.refused") {
				t.Fatalf("the driver exited %d, want 0 and no refusal:\n%s%s", code, stdout, &probe.stderr)
			}
			want := "crewlet: a UserPromptSubmit hook kept the instructions and skills of a checkout cloned during the run " +
				"from the model: " + filepath.Join(probe.home, "config.toml") +
				`: its [[hooks]] entry event UserPromptSubmit, matcher "^for |^ship", command "exit 2"` + "\n"
			hands := slices.Concat(probe.steers, probe.posted[1:])
			if len(hands) != 2 || string(skipped) != want {
				t.Errorf("after %d hands the skip log holds %q, want once\n%q", len(hands), skipped, want)
			}
		})
	}
}

// A FIRING IN FLIGHT AS THE SESSION GOES IDLE IS HANDED OVER BEFORE THE RUN
// ENDS: the clone the run's last call made is handed, its turn waited out, so
// the driver settles every firing, one at a time, before it judges the run
// over. Here the session reads idle once the first firing has begun, which is
// held until it has, a second call's end coming meanwhile; the session at
// rest, the hand is posted as a prompt.
//
// Mutation: judge the run at idle without settling the firings, or run
// firings at once (the later one alone then settled): red.
func TestAKimiFiringInFlightAtIdleIsHandedOverBeforeTheRunEnds(t *testing.T) {
	probe, dir := kimiHands(t, []string{kimiToolEnded("main", "call_1"), kimiToolEnded("main", "call_2")},
		"for `late` with root /w/late")
	hold := filepath.Join(dir, "hold")
	if err := syscall.Mkfifo(hold, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		raw, err := os.ReadFile(hold) // returns once the firing has begun and said so
		if err == nil && len(raw) > 0 {
			probe.idle <- struct{}{}
		}
	}()
	t.Cleanup(func() { // a reader still waiting is let go
		if f, err := os.OpenFile(hold, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
	probe.onIdle = func() { _ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o600) }
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.steers) != 0 || len(probe.posted) != 2 || !strings.HasSuffix(probe.posted[1], " for `late` with root /w/late") {
		t.Errorf("steers %q, posted %q; want the held firing's hand posted after the brief", probe.steers, probe.posted)
	}
	handed := slices.IndexFunc(probe.calls, func(c string) bool { return strings.HasPrefix(c, "prompt crewlet-checkouts-") })
	if settled := slices.Index(probe.calls[handed+1:], "prompts"); handed < 0 || settled < 0 {
		t.Errorf("calls = %q, want the hand posted before the run's prompts are asked once more", probe.calls)
	}
}

// A KIMI RUN THE ENGINE ENDED IS HANDED NO CHECKOUT: one cloned after that, in the
// turn Kimi opens to tell of the sub-agent the end stopped, would open a turn more for
// a run that is over.
//
// Mutation: hand it all the same: red.
func TestAKimiRunTheEngineEndedIsHandedNoCheckout(t *testing.T) {
	t.Parallel()
	shell, _ := kimiShell(t)
	holds, _ := holdHelper(t, `{"do":"end","why":"chosen"}`)
	probe, dir := kimiHands(t, kimiTurnEvents("t_1", time.Now(), kimiOpenedByBrief, "LEAVE IT", "completed"), "for `late` with root /w/late")
	probe.grows = []map[string]string{kimiHeldRecords(shell.Process.Pid)}
	probe.hold = map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": holds, "tries": filepath.Join(t.TempDir(), "tries")}
	probe.onCancel = func(string) {
		<-probe.sent
		probe.mu.Lock()
		tell := probe.tell
		probe.mu.Unlock()
		tell(kimiToolEnded("main", "call_1"))
		probe.grow(kimiStoppedRecords())
	}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
	}
	if fired := kimiFired(t, dir); len(fired) != 1 {
		t.Fatalf("the clone's call ran the helper %q, want once", fired)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.steers) != 0 || len(probe.posted) != 1 {
		t.Errorf("steers %q, posted %q; want the brief alone", probe.steers, probe.posted)
	}
}

// A KIMI RUN SHORT OF REQUESTS IS HANDED NO CHECKOUT CLONED AS IT ANSWERED: the hand
// would open a turn past its answer. With two left the hand is its agent's to read.
//
// Mutations, each red: hand it whatever is left; judge that by the records as last
// polled.
func TestAKimiRunShortOfRequestsIsHandedNoCheckout(t *testing.T) {
	t.Parallel()
	for turnCap, handed := range map[int]int{2: 0, 3: 0, 4: 1, 0: 1} {
		t.Run(fmt.Sprintf("a cap of %d", turnCap), func(t *testing.T) {
			t.Parallel()
			probe, dir := kimiHands(t, []string{kimiToolEnded("main", "call_1")}, "for `late` with root /w/late")
			probe.turnCap = turnCap
			hold := filepath.Join(dir, "hold")
			if err := syscall.Mkfifo(hold, 0o600); err != nil {
				t.Fatal(err)
			}
			answered := kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
				kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")
			go func() {
				raw, err := os.ReadFile(hold) // returns once the firing has begun and said so
				if err == nil && len(raw) > 0 {
					probe.grow(map[string]string{kimiMain: answered})
					probe.idle <- struct{}{}
				}
			}()
			t.Cleanup(func() { // a reader still waiting is let go
				if f, err := os.OpenFile(hold, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = f.Close()
				}
			})
			probe.onIdle = func() { _ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o600) }
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
			}
			if fired := kimiFired(t, dir); len(fired) != 1 {
				t.Fatalf("the clone's call ran the helper %q, want once", fired)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if got := len(probe.steers) + len(probe.posted) - 1; got != handed {
				t.Errorf("steers %q, posted %q; want %d hands beside the brief", probe.steers, probe.posted, handed)
			}
		})
	}
}

// A PERSON'S NOTE IS NEVER STEERED INTO A TURN BEING REFUSED, a checkout's hand's whose
// requests a sub-agent spent as it waited: the cancel of that turn would take the note
// with it. It is posted, and its turn is the run's.
//
// Mutation: steer it into any turn on the driver's own prompt: red.
func TestAPersonsNoteIsNeverSteeredIntoARefusedKimiTurn(t *testing.T) {
	t.Parallel()
	const sub, note = "agent-l90zd02w", "crewlet-note-inbox1"
	probe, _ := kimiHands(t, kimiAllRead("agent-gate"), "for `late` with root /w/late")
	probe.turnCap = 4
	probe.grows = []map[string]string{{"agent-0": `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n",
		kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
			kimiTaskBegins(sub, "agent-0") + kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")}}
	noted, over := make(chan struct{}), make(chan struct{})
	given := sync.OnceFunc(func() { close(noted) })
	probe.onPrompt = func(id string) {
		switch {
		case strings.HasPrefix(id, "crewlet-checkouts-"):
			probe.grow(map[string]string{"agent-0": kimiWholeStep("agent-0", 0, 1, "end_turn") + kimiTurnEnds("agent-0", 0, "completed")})
			probe.grow(map[string]string{kimiMain: kimiTaskEnds(sub, "agent-0", "completed") + kimiTurnOpens(1, id, kimiFromClient, time.Now())})
		case id == note:
			given()
		}
	}
	probe.onSteer = func(string) { given() }
	var once sync.Once
	probe.onCancel = func(string) {
		once.Do(func() { // the refused turn's, held until the note went somewhere
			probe.mu.Lock()
			probe.early = []map[string]any{kimiNote(1, "inbox1", "## A note from ada\n\nTarget main.")}
			probe.mu.Unlock()
			select {
			case <-noted:
			case <-t.Context().Done():
			}
			probe.grow(map[string]string{kimiMain: kimiCutTurn(1) + kimiTurnOpens(2, note, kimiFromClient, time.Now()) +
				kimiWholeStep(kimiMain, 2, 1, "end_turn") + kimiTurnEnds(kimiMain, 2, "completed")})
			close(over)
		})
		probe.mu.Lock()
		probe.live = ""
		probe.mu.Unlock()
	}
	probe.busy = func(n int) {
		if n != 1 {
			return
		}
		<-probe.sent
		probe.mu.Lock()
		tell := probe.tell
		probe.live = "" // the brief's turn is over, so the hand opens one
		probe.mu.Unlock()
		tell(kimiToolEnded("main", "call_1"))
		select {
		case <-over:
		case <-t.Context().Done():
		}
	}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if refused := strings.Count(stdout.String(), `"`+kimiTurnRefused+`"`); refused != 1 || len(probe.steers) != 0 || len(probe.posted) != 3 ||
		!strings.HasPrefix(probe.posted[2], note+" ") {
		t.Errorf("%d turns refused, steers %q, posted %q; want the hand's refused and the note posted after it", refused, probe.steers, probe.posted)
	}
}

// A CHECKOUT'S HAND NEVER CUTS A TURN KIMI OPENED ITSELF: handed over as a
// note is, a clone made during a background task's notice turn (its prompt
// `task:<id>:<status>`, KAP's active prompt) is posted as a prompt, which Kimi
// queues behind that turn, never steered into it, which would drop the turn's
// request and its answer (measured on 2.7.2).
//
// Mutation: steer every hand, or read the active prompt as the run's own: red.
func TestAKimiCloneDuringATurnKimiOpenedIsPostedAsAPrompt(t *testing.T) {
	t.Parallel()
	probe, _ := kimiHands(t, []string{kimiToolEnded("main", "call_1")}, "for `late` with root /w/late")
	probe.liveID = "task:agent-t2god6ql:completed"
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	hand := slices.IndexFunc(probe.posted, func(p string) bool {
		return strings.HasPrefix(p, "crewlet-checkouts-") && strings.HasSuffix(p, " for `late` with root /w/late")
	})
	if len(probe.steers) != 0 || hand < 0 {
		t.Errorf("steers %q, posted %q; want the hand posted as a prompt, never steered", probe.steers, probe.posted)
	}
}
