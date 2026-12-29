package executor

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A STOP HOOK THAT ASKS OUTLASTS THE LONGEST HOLD: Grok Build, Muse Code and
// Antigravity CLI kill a hook past its limit and go on with nothing from it,
// and the engine answers a held run within one check interval of the hold, its
// last beat and the ask's own tries on top. So the hook that asks is given
// [hookHoldSeconds], in each harness's own unit, and asks through the note
// helper reading the hold route from its file; every other hook keeps its ten
// seconds. Muse Code 1.4.25 installs no plugin whose hook command has a word
// with a `/` past its start (measured), so no Muse hook's word has one.
//
// Mutations: the Stop hook kept at ten seconds; the limit at the check alone; Muse's in
// seconds; the route's file, or the one Grok's keeps its words in, left out; Muse's Stop
// through a shell; its hook before a request left out, or there for a run that asks nobody.
func TestAStopHookThatAsksOutlastsTheLongestHold(t *testing.T) {
	t.Parallel()
	if want := config.MaxHoldCheckSeconds + int(2*sandbox.HoldBeat/time.Second); hookHoldSeconds < want {
		t.Fatalf("the hook's limit is %d s, under the longest check, a beat and the ask's tries (%d s)",
			hookHoldSeconds, want)
	}
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	asks := func(t *testing.T, harness, command string) {
		t.Helper()
		if strings.Contains(command, holdEnv) || strings.Contains(command, "cat '"+paths.HoldURL()) {
			t.Errorf("%s's asking Stop hook %q sets its route in its command", harness, command)
		}
		words := strings.ReplaceAll(command, "'", "")
		for _, part := range []string{"-hold-file " + paths.HoldURL(), "-tries " + paths.HoldTries(), "-say " + paths.HoldSaid(),
			"-beat " + paths.HoldBeat(), "-hook-seconds " + strconv.Itoa(hookHoldSeconds), "-asking " + paths.HoldAsking(),
			"-asking-nonce " + askingNonce(paths)} {
			if !strings.Contains(words, part) {
				t.Errorf("%s's asking Stop hook %q lacks %q", harness, command, part)
			}
		}
	}

	t.Run("grok", func(t *testing.T) {
		t.Parallel()
		hooks := grokHooks(paths, true, false, true, 0, nil)
		stop := hooks[strings.Index(hooks, "[[hooks.Stop]]"):]
		if !strings.Contains(stop, "timeout = "+strconv.Itoa(hookHoldSeconds)+" }") {
			t.Errorf("the Stop hook is %q, want its limit %d s", stop, hookHoldSeconds)
		}
		if strings.Count(hooks, "timeout = 10 }") != 2 {
			t.Errorf("the hooks are %q, want PostToolUse and PostToolUseFailure at ten seconds", hooks)
		}
		asks(t, "Grok", strings.ReplaceAll(stop, `\"`, `"`))
		if !strings.Contains(stop, "-ended") {
			t.Errorf("the Stop hook %q marks no end, which Grok waiting on a sub-agent needs", stop)
		}
		if !strings.Contains(strings.ReplaceAll(stop, "'", ""), "-out "+paths.GrokSaid()) {
			t.Errorf("the Stop hook %q keeps nowhere the words the engine ends the run on", stop)
		}
		if only := grokHooks(paths, false, false, true, 0, nil); strings.Count(only, "[[hooks.") != 1 ||
			strings.Contains(only, "-loads-only") {
			t.Errorf("a run that asks and takes no notes hooks %q, want its Stop alone, asking", only)
		}
	})

	t.Run("muse", func(t *testing.T) {
		t.Parallel()
		ask := museAsks(sandbox.RunRequest{Hold: "https://engine.example.com/hold"}, paths)
		raw, err := musePluginManifest(museNotesPlugin, nil, paths.MuseNoteHelper(), paths.MuseTakeConfig(), true, true,
			museNestedCommand(paths), ask)
		if err != nil {
			t.Fatal(err)
		}
		type hook struct {
			ID      string   `json:"id"`
			Event   string   `json:"event"`
			Command []string `json:"command"`
			Timeout int64    `json:"timeoutMs"`
		}
		hooks := func(raw []byte) []hook {
			t.Helper()
			var manifest struct {
				Capabilities struct {
					Hooks []hook `json:"hooks"`
				} `json:"capabilities"`
			}
			if err := json.Unmarshal(raw, &manifest); err != nil {
				t.Fatal(err)
			}
			return manifest.Capabilities.Hooks
		}
		refuses := func(hooks []hook) (all []hook) {
			for _, h := range hooks {
				if h.Event == "PreLLMCall" {
					all = append(all, h)
				}
			}
			return all
		}
		// WHAT REFUSES A REQUEST PAST THE RUN'S END reads its mark and asks nobody.
		if got, want := refuses(hooks(raw)), []string{paths.MuseNoteHelper(), "-adapter", "muse-hook", "-config",
			paths.MuseTakeConfig(), "-ended", paths.HoldEnded()}; len(got) != 1 || got[0].ID != museEndHookID ||
			!slices.Equal(got[0].Command, want) {
			t.Errorf("the hooks before a request are %+v, want %s alone, running %q", got, museEndHookID, want)
		}
		unasked, err := musePluginManifest(museNotesPlugin, nil, paths.MuseNoteHelper(), paths.MuseTakeConfig(), true, true,
			museNestedCommand(paths), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := refuses(hooks(unasked)); len(got) != 0 {
			t.Errorf("a run that asks nobody hooks %+v before a request, want nothing: it has no end to mark", got)
		}
		for _, h := range hooks(raw) {
			for _, word := range h.Command {
				if strings.Contains(word, "/") && !strings.HasPrefix(word, "/") {
					t.Errorf("a %s hook's word %q holds a `/` past its start, which Muse reads as the plugin's "+
						"own file", h.Event, word)
				}
			}
			if h.Event != "Stop" {
				if h.Timeout != museHookTimeout.Milliseconds() {
					t.Errorf("a %s hook's limit is %d ms, want %d", h.Event, h.Timeout, museHookTimeout.Milliseconds())
				}
				continue
			}
			if h.Timeout != int64(hookHoldSeconds)*1000 || h.Command[0] != paths.MuseNoteHelper() {
				t.Fatalf("the Stop hook is %q at %d ms, want the note helper under %d ms", h.Command, h.Timeout,
					int64(hookHoldSeconds)*1000)
			}
			asks(t, "Muse", strings.Join(h.Command, " "))
		}
	})

	t.Run("agy", func(t *testing.T) {
		t.Parallel()
		raw, err := agyHooks(paths, "crewlet_ab12", false, 0, true, true)
		if err != nil {
			t.Fatal(err)
		}
		type command struct {
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		}
		var hooks map[string]struct {
			PreInvocation, Stop []command
		}
		if err := json.Unmarshal(raw, &hooks); err != nil {
			t.Fatal(err)
		}
		events := hooks["crewlet_ab12"]
		if len(events.Stop) != 1 || events.Stop[0].Timeout != hookHoldSeconds {
			t.Fatalf("the Stop hooks are %+v, want one under %d s", events.Stop, hookHoldSeconds)
		}
		asks(t, "Antigravity", events.Stop[0].Command)
		if ended := "'-ended' '" + paths.HoldEnded() + "'"; !strings.Contains(events.Stop[0].Command, ended) {
			t.Errorf("the Stop hook %q marks no end, by which agy's script ends a run a message waits in", events.Stop[0].Command)
		}
		for _, h := range events.PreInvocation {
			if h.Timeout != agyHookTimeout {
				t.Errorf("a PreInvocation hook's limit is %d s, want %d", h.Timeout, agyHookTimeout)
			}
		}
	})
}

// AN END THE ENGINE GAVE ENDS A HARNESS THAT WOULD WAIT ON ITS WORK: Grok
// Build and Muse Code wait on a sub-agent at work once their Stop hook answers
// nothing, so each run's script ends its harness once the hook marked the end,
// an empty mark being one still written; and a turn's beat still running once
// the harness is over is ended, so no try is kept after the run.
//
// Mutations: either harness's watch blind to the mark, or taking an empty one
// for it; a script that leaves the beat running.
func TestAnEndTheEngineGaveEndsAHarnessThatWouldWait(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	mark := "[ -s '" + paths.HoldEnded() + "' ]"
	if over := grokOver(paths); !strings.HasPrefix(over, "{ "+mark+" && grokreopened; } || { { "+mark+" || ") {
		t.Errorf("Grok's over-watch %q is not ended by the mark %s", over, mark)
	}
	if held := museHeldOpen(paths); !strings.Contains(held, "if "+mark+"; then ") {
		t.Errorf("Muse's watch %q is not ended by the mark %s", held, mark)
	}
	req := sandbox.RunRequest{Brief: "Do it.", Hold: "https://engine.example.com/hold"}
	for name, script := range map[string]string{
		"grok": grokScript(req, Session{ID: "s"}, paths, sandbox.JobStopGrace),
		"muse": museScript(req, Session{ID: "s"}, paths, sandbox.JobStopGrace),
		"agy":  agyScript(req, Session{ID: "s"}, paths),
	} {
		if !strings.Contains(script, holdStops(paths)) {
			t.Errorf("the %s script never ends a Stop hook or a turn's beat its harness left", name)
		}
	}
}

// A SESSION STARTED IN A CONTINUED ONE'S PLACE ASKS UNDER ITS OWN TOKEN: the
// route under the job's other token is written beside the run's own and moved
// over it where the script starts a session of its own; a wiring that holds no
// route for that session is refused, never left asking under the other's.
//
// Mutations: no fresh route written; a run with one wiring moving one; a fresh
// wiring without a hold route taken.
func TestASessionOfItsOwnAsksUnderItsOwnToken(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	box := sandbox.NewFakeSandbox("b")
	paths := PathsFor(box)
	continued := Session{ID: "s", Continues: true, Fresh: "f"}
	req := sandbox.RunRequest{Hold: "https://engine.example.com/a/hold",
		FreshWiring: &sandbox.Wiring{Hold: "https://engine.example.com/b/hold"}}
	if err := writeHookHold(ctx, box, req, continued, paths); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{paths.HoldURL(): req.Hold, paths.HoldURLFresh(): req.FreshWiring.Hold} {
		if got, err := box.ReadFile(ctx, file); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", file, got, err, want)
		}
	}
	if gate := hookHoldGate(req, continued, paths); gate != freshRoute(paths.HoldURL(), paths.HoldURLFresh()) {
		t.Errorf("the gate is %q, want the fresh route moved over the run's", gate)
	}
	if gate := hookHoldGate(req, Session{ID: "s"}, paths); gate != "" {
		t.Errorf("a run continuing nothing gates %q, want nothing", gate)
	}
	req.FreshWiring.Hold = ""
	if err := writeHookHold(ctx, box, req, continued, paths); err == nil {
		t.Error("a fresh wiring with no hold route was taken")
	}
}

// A GROK RUN THAT ONLY ASKS NAMES ITS SESSION TO ITS STOP HOOK: the hook asks
// only in the run's own session, read off [Paths.GrokThread], and runs the
// note helper by its path, so a run that takes no notes and reports no load
// but asks at its finish still names its session and makes the helper
// executable, or its Stop hook asks nothing (measured on 2.0.15).
//
// Mutation: name the session only where notes or loads are wired.
func TestAGrokRunThatOnlyAsksNamesItsSessionToItsStopHook(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	req := sandbox.RunRequest{Brief: "Do it.", Hold: "https://engine.example.com/hold"}
	script := grokScript(req, Session{ID: "s"}, paths, sandbox.JobStopGrace)
	for _, want := range []string{`printf '%s\n' "$s" > '` + paths.GrokThread() + `'`,
		`chmod 0755 '` + paths.GrokNoteHelper() + `'`} {
		if !strings.Contains(script, want) {
			t.Errorf("a run that only asks lacks %q", want)
		}
	}
}

// AN ANTIGRAVITY RUN NAMES ITS CONTINUED TRANSCRIPT'S START to its Stop hook:
// the transcript of the conversation the run continues, with its lines as the
// run began; and nothing for a new conversation, an earlier job's start gone.
//
// Mutations: no start named, or not to the Stop; an earlier job's left.
func TestAnAntigravityRunNamesItsContinuedTranscriptsStart(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	script := agyScript(sandbox.RunRequest{Brief: "Do it.", Hold: "https://engine.example.com/hold"}, Session{ID: "s"},
		paths)
	if !strings.Contains(script, agyTranscriptStart(paths)) {
		t.Error("an Antigravity run that asks never names its transcript's start")
	}
	raw, err := agyHooks(paths, "crewlet_ab12", false, 0, false, true)
	if err != nil || !strings.Contains(strings.ReplaceAll(string(raw), "'", ""), "-pointer "+paths.AgyTranscriptStart()) {
		t.Errorf("the Stop hook %s (%v) is not handed the transcript's start", raw, err)
	}
	p := museScriptHome(t, nil)
	transcript := p.AgyBrain() + "/c1/.system_generated/logs/transcript.jsonl"
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n{}\n{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runSh(t, "s=c1\n"+agyTranscriptStart(p))
	if raw, err := os.ReadFile(p.AgyTranscriptStart()); err != nil || strings.Fields(string(raw))[0] != transcript ||
		strings.Fields(string(raw))[1] != "3" {
		t.Errorf("the start reads %q (%v), want %s and its 3 lines", raw, err, transcript)
	}
	runSh(t, "s=\n"+agyTranscriptStart(p))
	if _, err := os.Stat(p.AgyTranscriptStart()); !os.IsNotExist(err) {
		t.Errorf("a new conversation's run names a start: %v", err)
	}
}

// GROK IS NEVER ENDED UNDER ITS STOP HOOK'S ASK, NOR ON AN ANSWER ITS NOTE'S
// TURN HAS NOT GIVEN: the over-watch, which ends a run left holding shells
// alone, holds while the hook asks, and an answered last message ends it only
// once the turn's beat is gone, each mark only while the process it names runs.
// A turn that failed or met the cap ends it under a standing beat: a block opens
// no turn and a turn settles after its last Stop, so it is the note's own, with
// no Stop to come (measured on 2.0.15). The engine's end still ends it, once
// its mark holds what the hook wrote and no memory capture is still out.
//
// Mutations: an over-watch blind to the ask, or to the beat; a beat that holds
// a failed turn; a mark held whatever its process; an empty end mark taken; an
// end the engine gave skipping the capture wait.
func TestGrokIsNeverEndedUnderItsStopHooksAsk(t *testing.T) {
	t.Parallel()
	p, runtime := grokLeftAShell(t)
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	live, dead := strconv.Itoa(os.Getpid()), strconv.Itoa(gone.Process.Pid)
	const failed, started = `"outcome":"Failed"`, `"msg":"agent-host live turn started"`
	for _, tc := range []struct {
		name      string
		turn      string // the latest line of Grok's log for the main agent
		answered  bool   // the helper's word on the last message
		capturing bool   // the helper's word on a capture still to settle
		marks     map[string]string
		want      string
	}{
		{name: "a failed turn, nothing asking", turn: failed, want: "over"},
		{name: "a failed turn under its Stop hook's ask", turn: failed, marks: map[string]string{p.HoldAsking(): live},
			want: "held"},
		{name: "a failed turn under a killed hook's ask", turn: failed,
			marks: map[string]string{p.HoldAsking(): dead}, want: "over"},
		{name: "its note's own turn failed under its beat", turn: failed,
			marks: map[string]string{p.HoldBeat(): live}, want: "over"},
		{name: "an answer under its Stop hook's ask", turn: started, answered: true,
			marks: map[string]string{p.HoldAsking(): live}, want: "held"},
		{name: "an answer before its note's turn gives one", turn: started, answered: true,
			marks: map[string]string{p.HoldBeat(): live}, want: "held"},
		{name: "an answer under a killed beat", turn: started, answered: true,
			marks: map[string]string{p.HoldBeat(): dead}, want: "over"},
		{name: "an answer with no beat", turn: started, answered: true, want: "over"},
		{name: "a turn still working", turn: started, want: "held"},
		{name: "the engine ended it", turn: started, marks: map[string]string{p.HoldAsking(): live,
			p.HoldBeat(): live, p.HoldEnded(): ""}, want: "over"},
		{name: "the engine ended it, a capture still out", turn: started, capturing: true,
			marks: map[string]string{p.HoldEnded(): ""}, want: "held"},
		{name: "an end still being marked", turn: started, marks: map[string]string{p.HoldAsking(): live,
			p.HoldBeat(): live, p.HoldEnded(): "-"}, want: "held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, path := range []string{p.HoldAsking(), p.HoldBeat(), p.HoldEnded()} {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			for path, pid := range tc.marks {
				if pid == "-" { // created, its one write not yet made
					pid = ""
				} else {
					pid += " 0a1b2c3d4e5f6789\n" // an id and its nonce ([holdStops])
				}
				if err := os.WriteFile(path, []byte(pid), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			answered, capturing := "no", "no"
			if tc.answered {
				answered = "yes"
			}
			if tc.capturing {
				capturing = "yes"
			}
			got := strings.TrimSpace(string(runSh(t, "GROK_AGENT_HOST_RUNTIME_DIR="+shellword.Quote(runtime)+
				"; GROK_ANSWERED="+answered+"; GROK_CAPTURING="+capturing+"; export GROK_ANSWERED GROK_CAPTURING; s=s\n"+
				sinceShell(openCodeClock)+"grokagents() { :; }; grokidle() { false; }; grokreopened() { false; }; grokturn() { echo "+
				shellword.Quote(tc.turn)+"; }\nif "+grokOver(p)+"; then echo over; else echo held; fi")))
			if got != tc.want {
				t.Errorf("the run is %s, want %s", got, tc.want)
			}
		})
	}
}

// grokLeftAShell is a box home whose run's stream shows a shell left in the background,
// and the directory of a Grok runtime whose node stands in for the run's helper: it says
// the main agent answered the last message where GROK_ANSWERED is yes, and a memory
// capture still to settle where GROK_CAPTURING is.
func grokLeftAShell(t *testing.T) (p Paths, runtime string) {
	t.Helper()
	p, runtime = museScriptHome(t, nil), t.TempDir()
	stdout, node := Grok{}.Output(p).Stdout, filepath.Join(runtime, "build", "node", "bin", "node")
	for _, dir := range []string{filepath.Dir(stdout), filepath.Dir(node)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(stdout, []byte(`{"type":"BackgroundTaskStarted"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, node, []byte("#!/bin/sh\n[ \"$3\" != capturing ] || { [ \"$GROK_CAPTURING\" = yes ] && echo j1; exit; }\n"+
		"[ \"$GROK_ANSWERED\" = yes ]\n"), 0o700)
	return p, runtime
}

// AN ANSWERED GROK RUN IS OVER ONCE THE TURN ITS HOOK LET GO FOR NEVER CAME: the hook
// returned for a turn Grok was to open itself, its beat standing from then on, so with no
// such turn nobody holds the agent's rest or asks what becomes of the shell beside it. Its
// last turn's end stands [grokOpensWithin] looks first, and a turn that did open starts
// them anew. A line of another session's, or of an earlier run's, is none of its turns.
//
// Mutations, each red: a beat that holds a turn that never came; over at the first look; a
// count no turn starts anew; a turn under way taken for one that ended.
func TestAnAnsweredGrokRunIsOverOnceTheTurnItWasLetGoForNeverCame(t *testing.T) {
	t.Parallel()
	p, runtime := grokLeftAShell(t)
	line := func(session, turn, word string) string {
		return fmt.Sprintf(`{"sid":%q,"msg":"agent-host live turn %s","ctx":{"turn_id":%q,"outcome":"Completed"}}`, session, word, turn)
	}
	if err := os.MkdirAll(filepath.Dir(p.GrokLog()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.GrokLog(), []byte(line("s", "earlier", "settled")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.HoldBeat(), []byte(strconv.Itoa(os.Getpid())+" 0a1b2c3d4e5f6789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := func(text string) string {
		return "printf '%s\\n' " + shellword.Quote(text) + " >> " + shellword.Quote(p.GrokLog()) + "\n"
	}
	most := grokOpensWithin
	script := "GROK_AGENT_HOST_RUNTIME_DIR=" + shellword.Quote(runtime) + "; GROK_ANSWERED=yes; export GROK_ANSWERED; s=s\n" +
		sinceShell(openCodeClock) + "grokagents() { :; }\n" + grokTurns(p) +
		"looks() { zn=$1; while [ \"$zn\" -gt 0 ]; do zn=$((zn - 1)); if " + grokOver(p) +
		"; then zw=over; else zw=held; fi; done; printf '%s ' \"$zw\"; }\n" +
		fmt.Sprintf("looks %d\n", most+1) + // no turn of this run's yet
		logs(line("s", "one", "started")) + fmt.Sprintf("looks %d\n", most+1) +
		logs(line("s", "one", "settled")) + logs(line("other", "two", "started")) + fmt.Sprintf("looks %d\nlooks 1\n", most-1) +
		logs(line("s", "three", "started")) + "looks 1\n" +
		logs(line("s", "three", "settled")) + fmt.Sprintf("looks %d\nlooks 1\n", most-1)
	if got, want := strings.TrimSpace(string(runSh(t, script))), "held held held over held held over"; got != want {
		t.Errorf("the run is %q, want %q: before its first turn, in it, %d looks past it, one more, in the next, %d looks "+
			"past that, one more", got, want, most-1, most-1)
	}
}

// A TURN GROK OPENS PAST THE ENGINE'S END IS ENDED AT ONCE, whatever its memory still saves:
// one it opened on work that ended meanwhile, which nobody asked for and whose requests the
// run pays for. The engine's mark names the size of Grok's log as it was given, so a turn
// before it, the one that ended there among them, is none, nor is one of another session's;
// and a mark that names no size, or a log that is gone, ends the run as any end does.
//
// Mutations, each red: wait on the capture past such a turn; take a turn before the mark for
// one; another session's; the ended turn's own end; a mark with no size for one.
func TestATurnGrokOpensPastTheEnginesEndIsEndedAtOnce(t *testing.T) {
	t.Parallel()
	line := func(session, turn, word string) string {
		return fmt.Sprintf(`{"sid":%q,"msg":"agent-host live turn %s","ctx":{"turn_id":%q}}`+"\n", session, word, turn)
	}
	before := line("s", "one", "started") + line("s", "one", "settled") + line("s", "two", "started")
	for name, tc := range map[string]struct {
		mark, since string // the mark's first line, "" for the log's size as it was given
		log         bool   // whether Grok keeps a log
		want        string
	}{
		"no turn since":                 {log: true, want: "held"},
		"the turn it was given in ends": {log: true, since: line("s", "two", "settled"), want: "held"},
		"another session's turn":        {log: true, since: line("s", "two", "settled") + line("other", "x", "started"), want: "held"},
		"a turn since":                  {log: true, since: line("s", "two", "settled") + line("s", "three", "started"), want: "over"},
		"a turn since, ended":           {log: true, since: line("s", "three", "started") + line("s", "three", "settled"), want: "over"},
		"a mark that names no size":     {log: true, mark: "-", since: line("s", "three", "started"), want: "held"},
		"no log":                        {want: "held"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, runtime := grokLeftAShell(t)
			mark := tc.mark
			if mark == "" {
				mark = strconv.Itoa(len(before))
			}
			if err := os.WriteFile(p.HoldEnded(), []byte(mark+"\nchosen\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			script := "GROK_AGENT_HOST_RUNTIME_DIR=" + shellword.Quote(runtime) + "; GROK_CAPTURING=yes; export GROK_CAPTURING; s=s\n" +
				sinceShell(openCodeClock) + "grokagents() { :; }\n" + grokTurns(p)
			if tc.log {
				if err := os.MkdirAll(filepath.Dir(p.GrokLog()), 0o700); err != nil {
					t.Fatal(err)
				}
				script += "printf '%s' " + shellword.Quote(before+tc.since) + " > " + shellword.Quote(p.GrokLog()) + "\n"
			}
			script += "if " + grokOver(p) + "; then echo over; else echo held; fi"
			if got := strings.TrimSpace(string(runSh(t, script))); got != tc.want {
				t.Errorf("the run is %s, want %s", got, tc.want)
			}
		})
	}
}

// A CAPPED RUN THAT ASKS REPORTS ITS STEPS LEFT, off what its count reads:
// Grok's daemon logs past their size at the launch, Muse's main and sub-agents'
// records, and agy's job's stream with the firings its PreInvocation records,
// what its run's requests are counted off; an uncapped run reports none.
//
// Mutations: the cap left out of any harness's hook; agy's Stop counting off
// no stream, or off another file than the one the run is counted by, or
// without the firings.
func TestACappedRunThatAsksReportsItsStepsLeft(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	has := func(t *testing.T, harness, command string, parts ...string) {
		t.Helper()
		words := strings.ReplaceAll(strings.ReplaceAll(command, `\"`, `"`), "'", "")
		for _, part := range parts {
			if !strings.Contains(words, part) {
				t.Errorf("%s's hook %q lacks %q", harness, command, part)
			}
		}
	}
	grok := grokHooks(paths, false, false, true, 30, nil)
	has(t, "Grok", grok, "-limit 30", "-daemon-start "+paths.GrokDaemonStart(), "-daemon-logs "+paths.GrokDaemonLogs(), "-home "+paths.Home)
	uncapped := grokHooks(paths, false, false, true, 0, nil)
	if strings.Contains(uncapped, "-limit") {
		t.Error("an uncapped Grok run's hook reports a cap")
	}
	has(t, "an uncapped Grok", uncapped, "-log "+paths.GrokLog(), "-daemon-start "+paths.GrokDaemonStart(),
		"-stream "+Grok{}.Output(paths).Stdout)
	req := sandbox.RunRequest{Hold: "https://engine.example.com/hold", Limits: sandbox.Limits{MaxTurns: 30}}
	has(t, "Muse", strings.Join(museAsks(req, paths), " "), "-limit 30", "-child-lines "+paths.MuseChildLines(),
		"-pointer "+paths.CountRecord())
	req.Limits.MaxTurns = 0
	if strings.Contains(strings.Join(museAsks(req, paths), " "), "-limit") {
		t.Error("an uncapped Muse run's hook reports a cap")
	}
	raw, err := agyHooks(paths, "crewlet_ab12", false, 30, false, true)
	if err != nil {
		t.Fatal(err)
	}
	var hooks map[string]map[string][]struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(raw, &hooks); err != nil {
		t.Fatal(err)
	}
	events := hooks["crewlet_ab12"]
	has(t, "Antigravity's Stop", events["Stop"][0].Command, "-step-cap 30",
		"-stream "+AntigravityCLI{}.Output(paths).Stdout, "-fired "+paths.AgyFired())
	if raw, err = agyHooks(paths, "crewlet_ab12", false, 0, false, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "-stream") {
		t.Error("an uncapped Antigravity run's hook counts its requests")
	}
}

// WITH NO /proc, A STOP HOOK OR A TURN'S BEAT IS FOUND BY PS: a box whose /proc
// has no such process (a darwin box) reads the pid's command line off `ps -ww
// -o args= -p`, whole where a ps may cut it at the terminal's width, by the
// nonce its mark names, which ps lists as written where it escapes a path
// (darwin's strvis), so the process is ended; and a process of its id that is
// no such, an earlier one's id taken again, another box's (a Direct box shares
// its host's ids), or a ps that takes no -p or -ww (busybox's) is left alone.
// One deaf to being told is killed once its file stood past the wait.
//
// Mutations: no ps read, so the process runs on; any process taken for one;
// ps read by the path, or for any nonce; ps asked without -ww; no kill after
// the wait.
func TestWithNoProcAStopHookOrATurnsBeatIsFoundByPs(t *testing.T) {
	t.Parallel()
	const probe = `[ -r "/proc/$hkp/cmdline" ]`
	const other = "f0e1d2c3b4a59687"
	for _, mark := range []struct {
		name, flag string
		file       func(Paths) string
	}{{"a turn's beat", "-beat-nonce", Paths.HoldBeat}, {"a Stop hook", "-asking-nonce", Paths.HoldAsking}} {
		for name, c := range map[string]struct {
			args  string
			noP   bool
			ended bool
			deaf  bool // the process ignores being told
		}{
			"its own": {args: "/home/user/.crewlet/notehelper -adapter hook-beat -hold-file /w/hold-url -beat MARK FLAG NONCE",
				ended: true},
			"its own, deaf to being told": {args: "/home/user/.crewlet/notehelper -beat MARK FLAG NONCE", ended: true,
				deaf: true},
			"its own, its path escaped": {args: "/home/user/.crewlet/notehelper -beat /w/a\\tb FLAG NONCE", ended: true},
			"its own, its line past 79 columns": {args: "/Users/someone/Library/Application Support/crewlet/b1/notehelper " +
				"-adapter hook-beat -hold-file /Users/someone/Library/Application Support/crewlet/b1/w/hold-url " +
				"-beat MARK FLAG NONCE", ended: true},
			"its id taken again":           {args: "sleep 300"},
			"a ps that takes no -p or -ww": {noP: true},
			"a word holding its nonce":     {args: "/usr/bin/grep FLAG NONCE0"},
			"another box's":                {args: "/home/other/.crewlet/notehelper -beat /home/other/w/hold-beat FLAG " + other},
			"another flag's":               {args: "/home/user/.crewlet/notehelper -nonce NONCE"},
		} {
			t.Run(mark.name+", "+name, func(t *testing.T) {
				t.Parallel()
				p := museScriptHome(t, nil)
				file := mark.file(p)
				trap := `trap 'rm -f "$0"; exit 0' TERM`
				if c.deaf {
					trap = `trap '' TERM`
				}
				stand := exec.CommandContext(t.Context(), "sh", "-c", trap+`; echo up; while :; do sleep 0.1; done`, file) //nolint:gosec // the case's stand-in
				up, err := stand.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := stand.Start(); err != nil {
					t.Fatal(err)
				}
				// Told before its trap is set, it would end as any process does.
				if _, err := io.ReadFull(up, make([]byte, len("up\n"))); err != nil {
					t.Fatalf("the stand-in never came up: %v", err)
				}
				exited := make(chan error, 1)
				go func() { exited <- stand.Wait() }()
				t.Cleanup(func() { _ = stand.Process.Kill() })
				pid, nonce := strconv.Itoa(stand.Process.Pid), "0a1b2c3d4e5f6789"
				if err := os.WriteFile(file, []byte(pid+" "+nonce+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				args := strings.NewReplacer("MARK", file, "FLAG", mark.flag, "NONCE", nonce).Replace(c.args)
				bin := t.TempDir()
				// A ps that cuts at the terminal's width, 79 columns, unless
				// asked with -ww.
				ps := "#!/bin/sh\ncase \"$*\" in\n" +
					shellword.Quote("-ww -o args= -p "+pid) + ") printf '%s\\n' " + shellword.Quote(args) + " ;;\n" +
					shellword.Quote("-o args= -p "+pid) + ") printf '%s\\n' " + shellword.Quote(args) + " | cut -c 1-79 ;;\n" +
					"*) echo \"ps asked $*\" >&2; exit 2 ;;\nesac\n"
				if c.noP {
					ps = "#!/bin/sh\necho \"ps: invalid option -- 'w'\" >&2; exit 1\n"
				}
				writeHostProgram(t, filepath.Join(bin, "ps"), []byte(ps), 0o700)
				stop := holdStops(p)
				if strings.Count(stop, probe) != 1 {
					t.Fatalf("the end no longer reads /proc through %q:\n%s", probe, stop)
				}
				cmd := exec.CommandContext(t.Context(), "sh", "-c", strings.Replace(stop, probe, "false", 1)) //nolint:gosec // the script under test
				cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				out, _ := cmd.CombinedOutput()
				if strings.Contains(string(out), "ps asked") {
					t.Fatalf("the script asked ps another question: %s", out)
				}
				if !c.ended {
					select {
					case err := <-exited:
						t.Fatalf("a process ps named %q was ended (%v), want it left alone", args, err)
					default:
					}
					if _, err := os.Stat(file); err != nil {
						t.Errorf("the file naming a process that is no such went: %v", err)
					}
					return
				}
				if c.deaf {
					// Killed before the end returned, so no write of its own
					// comes after it: a hangup now ends only one left running.
					_ = stand.Process.Signal(syscall.SIGHUP)
					if err := <-exited; err == nil || err.Error() != "signal: killed" {
						t.Errorf("a process deaf to being told ended %v, want killed by the end", err)
					}
					return
				}
				// The end waits for a told process's file to go, so one
				// standing here is one left running, whose exit never comes.
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Fatalf("the file stands once the script ended %q: %v", args, err)
				}
				if err := <-exited; err != nil {
					t.Errorf("the process ended %v, want an exit of its own on being told", err)
				}
			})
		}
	}
}

// A STOP HOOK'S NONCE IS ITS BOX'S, IN HEX: ps lists lowercase hex as written,
// where it may escape a path, and another box's hook, under an id this box's
// mark names, carries another nonce, so ps never takes it for this box's.
//
// Mutations: one nonce for every box; a nonce ps may escape.
func TestAStopHooksNonceIsItsBoxsInHex(t *testing.T) {
	t.Parallel()
	a, b := askingNonce(Paths{Home: "/home/a"}), askingNonce(Paths{Home: "/home/b"})
	if a == b {
		t.Errorf("two boxes' hooks share the nonce %s", a)
	}
	for _, nonce := range []string{a, b} {
		if nonce == "" || strings.Trim(nonce, "0123456789abcdef") != "" {
			t.Errorf("the nonce %q is not lowercase hex", nonce)
		}
	}
}
