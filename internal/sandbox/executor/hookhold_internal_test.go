package executor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
// Mutations: the Stop hook kept at ten seconds; the limit at the check alone;
// Muse's limit in seconds; the route's file left out; Muse's Stop through a
// shell.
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
			"-beat " + paths.HoldBeat(), "-hook-seconds " + strconv.Itoa(hookHoldSeconds)} {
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
		if only := grokHooks(paths, false, false, true, 0, nil); strings.Count(only, "[[hooks.") != 1 ||
			strings.Contains(only, "-loads-only") {
			t.Errorf("a run that asks and takes no notes hooks %q, want its Stop alone, asking", only)
		}
	})

	t.Run("muse", func(t *testing.T) {
		t.Parallel()
		ask := museAsks(sandbox.RunRequest{Hold: "https://engine.example.com/hold"}, paths)
		raw, err := musePluginManifest(paths.MuseNoteHelper(), paths.MuseTakeConfig(), true, true,
			museNestedCommand(paths), ask)
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Capabilities struct {
				Hooks []struct {
					Event   string   `json:"event"`
					Command []string `json:"command"`
					Timeout int64    `json:"timeoutMs"`
				} `json:"hooks"`
			} `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(err)
		}
		for _, h := range manifest.Capabilities.Hooks {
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
		raw, err := agyHooks(paths, "crewlet_ab12", 0, true, true, true)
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
	if over := grokOver(paths); !strings.HasPrefix(over, mark+" || ") {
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
		if !strings.Contains(script, holdBeatStop(paths)) {
			t.Errorf("the %s script never ends a turn's beat once its harness is over", name)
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
	raw, err := agyHooks(paths, "crewlet_ab12", 0, false, true, true)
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
// its mark holds what the hook wrote.
//
// Mutations: an over-watch blind to the ask, or to the beat; a beat that holds
// a failed turn; a mark held whatever its process; an empty end mark taken.
func TestGrokIsNeverEndedUnderItsStopHooksAsk(t *testing.T) {
	t.Parallel()
	p := museScriptHome(t, nil)
	stdout := Grok{}.Output(p).Stdout
	if err := os.MkdirAll(filepath.Dir(stdout), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stdout, []byte(`{"type":"BackgroundTaskStarted"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The helper's stand-in says the main agent answered the last message
	// where the case says so.
	runtime := t.TempDir()
	node := filepath.Join(runtime, "build", "node", "bin", "node")
	if err := os.MkdirAll(filepath.Dir(node), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(node, []byte("#!/bin/sh\n[ \"$GROK_ANSWERED\" = yes ]\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	live, dead := strconv.Itoa(os.Getpid()), strconv.Itoa(gone.Process.Pid)
	const failed, started = `"outcome":"Failed"`, `"msg":"agent-host live turn started"`
	for _, tc := range []struct {
		name     string
		turn     string // the latest line of Grok's log for the main agent
		answered bool   // the helper's word on the last message
		marks    map[string]string
		want     string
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
					pid += "\n"
				}
				if err := os.WriteFile(path, []byte(pid), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			answered := "no"
			if tc.answered {
				answered = "yes"
			}
			got := strings.TrimSpace(string(runSh(t, "GROK_AGENT_HOST_RUNTIME_DIR="+shellword.Quote(runtime)+
				"; GROK_ANSWERED="+answered+"; export GROK_ANSWERED; s=s\ngrokagents() { :; }; grokturn() { echo "+
				shellword.Quote(tc.turn)+"; }\nif "+grokOver(p)+"; then echo over; else echo held; fi")))
			if got != tc.want {
				t.Errorf("the run is %s, want %s", got, tc.want)
			}
		})
	}
}

// A CAPPED RUN THAT ASKS REPORTS ITS REQUESTS LEFT, off what its count reads:
// Grok's daemon logs past their size at the launch, Muse's main and sub-agents'
// records, and agy's job's stream with the firings its PreInvocation records,
// what its run's requests are counted off; an uncapped run reports none.
//
// Mutations: the cap left out of any harness's hook; agy's Stop counting off
// no stream, or off another file than the one the run is counted by, or
// without the firings.
func TestACappedRunThatAsksReportsItsRequestsLeft(t *testing.T) {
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
	has(t, "Grok", grok, "-limit 30", "-daemon-start "+paths.GrokDaemonStart(), "-daemon-logs "+paths.GrokDaemonLogs(),
		"-asking "+paths.HoldAsking())
	if strings.Contains(grokHooks(paths, false, false, true, 0, nil), "-limit") {
		t.Error("an uncapped Grok run's hook reports a cap")
	}
	req := sandbox.RunRequest{Hold: "https://engine.example.com/hold", Limits: sandbox.Limits{MaxTurns: 30}}
	has(t, "Muse", strings.Join(museAsks(req, paths), " "), "-limit 30", "-children "+paths.MuseChildRecords(),
		"-pointer "+paths.CountRecord())
	req.Limits.MaxTurns = 0
	if strings.Contains(strings.Join(museAsks(req, paths), " "), "-limit") {
		t.Error("an uncapped Muse run's hook reports a cap")
	}
	raw, err := agyHooks(paths, "crewlet_ab12", 30, false, true, true)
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
	if raw, err = agyHooks(paths, "crewlet_ab12", 0, false, true, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "-stream") {
		t.Error("an uncapped Antigravity run's hook counts its requests")
	}
}

// WITH NO /proc, A TURN'S BEAT IS FOUND BY PS: a box whose /proc has no such
// process (a darwin box) reads the pid's command line off `ps -o args= -p`,
// so the beat is ended, and a process of its id that is no beat, an earlier
// one's id taken again, another box's beat (a Direct box shares its host's
// ids), or a ps that takes no -p (busybox's) is left alone.
//
// Mutations: no ps read, so the beat runs on; any process taken for a beat;
// any beat taken for this box's.
func TestWithNoProcATurnsBeatIsFoundByPs(t *testing.T) {
	t.Parallel()
	const probe = `[ -r "/proc/$hb/cmdline" ]`
	for name, c := range map[string]struct {
		args  string
		noP   bool
		ended bool
	}{
		"a beat": {args: "/home/user/.crewlet/notehelper -adapter hook-beat -hold-file /w/hold-url -beat BEAT",
			ended: true},
		"its id taken again":      {args: "sleep 300"},
		"a ps that takes no -p":   {noP: true},
		"a word holding its name": {args: "/usr/bin/grep hook-beats -beat BEAT"},
		"another box's beat":      {args: "/home/other/.crewlet/notehelper -adapter hook-beat -beat /home/other/w/hold-beat"},
		"a beat of a longer name": {args: "/home/user/.crewlet/notehelper -adapter hook-beat -beat BEAT.old"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, nil)
			beat := exec.CommandContext(t.Context(), "sh", "-c", `trap 'rm -f "$0"; exit 0' TERM; while :; do sleep 0.1; done`, //nolint:gosec // the case's stand-in
				p.HoldBeat())
			if err := beat.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- beat.Wait() }()
			t.Cleanup(func() { _ = beat.Process.Kill() })
			pid := strconv.Itoa(beat.Process.Pid)
			if err := os.WriteFile(p.HoldBeat(), []byte(pid+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			ps := "#!/bin/sh\n[ \"$*\" = " + shellword.Quote("-o args= -p "+pid) + " ] || { echo \"ps asked $*\" >&2; exit 2; }\n" +
				"printf '%s\\n' " + shellword.Quote(strings.ReplaceAll(c.args, "BEAT", p.HoldBeat())) + "\n"
			if c.noP {
				ps = "#!/bin/sh\necho 'ps: invalid option -- p' >&2; exit 1\n"
			}
			writeHostProgram(t, filepath.Join(bin, "ps"), []byte(ps), 0o700)
			stop := holdBeatStop(p)
			if strings.Count(stop, probe) != 1 {
				t.Fatalf("the beat's end no longer reads /proc through %q:\n%s", probe, stop)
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
					t.Fatalf("a process ps named %q was ended (%v), want it left alone", c.args, err)
				default:
				}
				if _, err := os.Stat(p.HoldBeat()); err != nil {
					t.Errorf("the file naming a process that is no beat went: %v", err)
				}
				return
			}
			// The script's end waits for a told beat's file to go, so one
			// standing here is a beat left running, whose exit never comes.
			if _, err := os.Stat(p.HoldBeat()); !os.IsNotExist(err) {
				t.Fatalf("the beat's file stands once the script ended it: %v", err)
			}
			if err := <-exited; err != nil {
				t.Errorf("the beat ended %v, want an exit of its own on being told", err)
			}
		})
	}
}
