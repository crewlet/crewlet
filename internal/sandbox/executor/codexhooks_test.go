package executor_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/BurntSushi/toml"
	"golang.org/x/net/websocket"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// codexStandInHooked is the stand-in Codex's `hooked THREAD KIND`, a turn's hooks: the launch's own
// hook of a new thread's start (KIND is `resume` for another), as the app-server runs it; then, for
// the nth exec, record/notices-<n> told to whoever joined ([codexStandInClients]), SESSION in it the
// thread, once the exec is over where record/late-<n> exists; and, where record/unasked-<n> does, the
// end of a turn that asked its model nothing. And its `helped`, which puts the run's note helper, where
// record/helped exists, behind a program that appends its arguments there each time it is started: only
// as the run's script asks for Codex's version, when no other Codex runs that would do it too.
const codexStandInHooked = `helped() { if [ -e "$rec/helped" ] && [ -e "$nh" ] && [ ! -e "$nh.real" ]; then mv "$nh" "$nh.real"
  printf '#!/bin/sh\necho "$*" >> "%s"\nexec "%s" "$@"\n' "$rec/helped" "$nh.real" > "$nh"; chmod 700 "$nh" "$nh.real"; fi; }
hooked() {
  if [ "$2" != resume ] && grep -q '^hooks\.SessionStart=' "$rec/server-argv"; then sh -c "$(cat "$rec/hook-SessionStart")"; fi
  n=$(wc -l < "$rec/execs" | tr -d ' ')
  tell() { sed "s/SESSION/$1/g" "$rec/notices-$n" > "$rec/notices"; }
  if [ ! -e "$rec/notices-$n" ]; then :
  elif [ -e "$rec/late-$n" ]; then { while kill -0 $$; do sleep 0.02; done; tell "$1"; } > /dev/null 2>&1 &
  else tell "$1"; fi
  if [ -e "$rec/unasked-$n" ]; then
    printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":0,"cached_input_tokens":0,"output_tokens":0}}'; exit 0
  fi; }`

// listCodexStandInHooks answers the helper that asks for Codex's hooks over stdio: every hook its
// own arguments declare (`-c hooks.<Event>=…`), untrusted, each one's command kept as
// record/hook-<Event>, and those record/hooks holds, a JSON object a line. Its arguments go to
// record/hooks-argv. record/hooks-refused's words end it unanswered.
func listCodexStandInHooks(record string, argv []string) int {
	standInNote(record, "hooks-argv", []byte(strings.Join(argv, "\n")))
	if why, err := os.ReadFile(filepath.Join(record, "hooks-refused")); err == nil { //nolint:gosec // the case's own file
		fmt.Fprintln(os.Stderr, string(why))
		return 1
	}
	hooks := []json.RawMessage{}
	for _, arg := range argv {
		declaration, hook := strings.CutPrefix(arg, "hooks.")
		event, _, _ := strings.Cut(declaration, "=")
		if !hook || event == "state" {
			continue
		}
		var declared struct {
			Hooks map[string][]struct{ Hooks []struct{ Command string } }
		}
		if _, err := toml.Decode(arg, &declared); err != nil {
			fmt.Fprintln(os.Stderr, "the stand-in reads no hook in", arg, err)
			return 1
		}
		command := declared.Hooks[event][0].Hooks[0].Command
		_ = os.WriteFile(filepath.Join(record, "hook-"+event), []byte(command), 0o600) //nolint:gosec // the case's own file
		// AS CODEX NAMES THEM: PostToolUse is postToolUse here and post_tool_use in its key.
		snake := strings.ToLower(regexp.MustCompile(`([a-z])([A-Z])`).ReplaceAllString(event, "${1}_$2"))
		listed, _ := json.Marshal(map[string]any{"key": "/<session-flags>/config.toml:" + snake + ":0:0",
			"eventName": strings.ToLower(event[:1]) + event[1:], "source": "sessionFlags", "enabled": true,
			"trustStatus": "untrusted", "currentHash": "sha256:of-" + event})
		hooks = append(hooks, listed)
	}
	raw, _ := os.ReadFile(filepath.Join(record, "hooks")) //nolint:gosec // the case's own file
	for line := range strings.Lines(string(raw)) {
		hooks = append(hooks, json.RawMessage(line))
	}
	dec := json.NewDecoder(io.MultiReader(strings.NewReader(os.Getenv(codexStandInFirst)+"\n"), os.Stdin))
	for {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if dec.Decode(&call) != nil {
			return 0
		}
		var result any = map[string]any{}
		if call.Method == "hooks/list" {
			result = map[string]any{"data": []any{map[string]any{"hooks": hooks, "warnings": []any{}, "errors": []any{}}}}
		}
		if len(call.ID) > 0 {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"id": call.ID, "result": result})
		}
	}
}

// codexStandInClients is the clients that resumed a thread on the stand-in app-server.
type codexStandInClients struct {
	mu     sync.Mutex
	joined []*websocket.Conn
}

// join adds ws, whose thread is resumed and its turns told.
func (c *codexStandInClients) join(ws *websocket.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.joined, ws) {
		c.joined = append(c.joined, ws)
	}
}

// tellWhatIsSaid sends every client that joined, from now on, each line written to record/notices, a
// pipe of its own making, as the app-server notifies a thread's clients.
func (c *codexStandInClients) tellWhatIsSaid(record string) error {
	pipe := filepath.Join(record, "notices")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	// BOTH ENDS HELD, so that it never ends between one writer and the next.
	said, err := os.OpenFile(pipe, os.O_RDWR, 0) //nolint:gosec // the case's own file
	if err != nil {
		return err
	}
	go func() {
		for lines := bufio.NewScanner(said); lines.Scan(); {
			c.mu.Lock()
			for _, ws := range c.joined {
				_, _ = ws.Write(lines.Bytes()) // one that is gone is told nothing
			}
			c.mu.Unlock()
		}
	}()
	return nil
}

// codexHooksRun is the result of a whole run whose box brings hooks, its error stream in the log of
// a case that fails.
func codexHooksRun(t *testing.T, runner *executor.Runner, box sandbox.Sandbox, req sandbox.RunRequest) sandbox.Result {
	t.Helper()
	_, res := runToEnd(t, runner, box, req)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the run's error stream:\n%s", hostFile(t, executor.PathsFor(box).Err()))
		}
	})
	return res
}

// codexKeptHook is a hook of box's home as Codex lists it, untrusted.
func codexKeptHook(box sandbox.Sandbox, event string) string {
	file := box.Home() + "/.codex/hooks.json"
	raw, _ := json.Marshal(map[string]any{"key": file + ":" + event + ":0:0", "eventName": event, "sourcePath": file,
		"source": "user", "enabled": true, "trustStatus": "untrusted", "currentHash": "sha256:kept-" + event})
	return string(raw) + "\n"
}

// codexNotices is what Codex 0.180.0 tells a client of thread SESSION (measured), a word each:
// `<event>=<status>:<words>`, a hook of box's home starts and ends; `item:<type>` starts; `end`, the
// turn is over.
func codexNotices(t *testing.T, box sandbox.Sandbox, words ...string) string {
	t.Helper()
	var b strings.Builder
	tell := func(method string, params map[string]any) {
		params["threadId"], params["turnId"] = "SESSION", codexStandInTurn
		raw, err := json.Marshal(map[string]any{"method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(raw, '\n'))
	}
	for _, word := range words {
		what, said, _ := strings.Cut(word, ":")
		event, status, hook := strings.Cut(what, "=")
		run := map[string]any{"eventName": event, "handlerType": "command", "executionMode": "sync", "source": "user",
			"sourcePath": box.Home() + "/.codex/hooks.json", "status": "running", "entries": []any{}}
		switch {
		case hook:
			tell("hook/started", map[string]any{"run": run})
			run["status"] = status
			if said != "" {
				kind := map[string]string{"blocked": "feedback", "stopped": "stop"}[status]
				run["entries"] = []any{map[string]string{"kind": kind, "text": said}}
			}
			tell("hook/completed", map[string]any{"run": run})
		case what == "item":
			tell("item/started", map[string]any{"item": map[string]string{"id": "i", "type": said}})
		case what == "end":
			tell("turn/completed", map[string]any{"turn": map[string]string{"id": codexStandInTurn, "status": "completed"}})
		default:
			t.Fatalf("a notice says %q", word)
		}
	}
	return b.String()
}

// WHAT A HOOK OF THE BOX KEEPS FROM A CODEX RUN'S MODEL IS NAMED, THROUGH A WHOLE RUN: Codex is asked
// which hooks it has and told to run each, and one that keeps the brief from the model, or stops the
// run, fails it saying which hook and what it said, where Codex itself counts the turn as done. A
// person's note a hook kept is named; it fails the run only where Codex ended the turn on it with the
// agent still at work. So it goes for a run its engine hands nothing the helper would serve, and one
// it does.
//
// Mutations, each red: trust no hook; start the helper only for notes, a cap or skills; start a new
// thread before the helper has joined it; read the helper's word before its turn is over; count a
// stopped run's turn as its answer, or go on after it.
func TestWhatAHookKeepsFromACodexRunsModelIsNamed(t *testing.T) {
	t.Parallel()
	const kept, hook = ` (it said "NOT TODAY")`, " hook of ~/.codex/hooks.json"
	const prompt = "the UserPromptSubmit" + hook + kept
	brief := []string{"userPromptSubmit=completed", "item:userMessage", "item:agentMessage", "item:commandExecution"}
	for name, c := range map[string]struct {
		event   string
		notices []string
		// late is that the helper hears them once the exec is over, and unasked that no request was made.
		late, unasked bool
		limits        sandbox.Limits
		held          bool
		// fails is what the run's error ends with, "" for a run that succeeds, and note the
		// person's note it names.
		fails, note string
	}{
		"a brief": {event: "userPromptSubmit", notices: []string{"userPromptSubmit=blocked:NOT TODAY", "end"}, unasked: true,
			fails: "Codex asked its model nothing, so nothing worked on the brief, which a hook kept from it: " + prompt},
		"a brief, the run capped": {event: "userPromptSubmit", notices: []string{"userPromptSubmit=stopped:NOT TODAY", "end"},
			unasked: true, limits: sandbox.Limits{MaxTurns: 50}, fails: prompt},
		"a brief, the run held": {event: "userPromptSubmit", notices: []string{"userPromptSubmit=blocked:NOT TODAY", "end"},
			unasked: true, late: true, held: true, fails: prompt},
		"a run's start": {event: "sessionStart", notices: []string{"sessionStart=stopped:NOT TODAY", "end"}, unasked: true,
			fails: "a hook stopped the run before its agent finished: the SessionStart" + hook + kept},
		"a note at work": {event: "userPromptSubmit", late: true,
			notices: append(slices.Clone(brief), "userPromptSubmit=blocked:NOT TODAY", "end"),
			fails:   "which ended the turn its agent was working in, and no later turn carried that work on: " + prompt,
			note:    "Codex ended the turn the note came into, before its agent finished; " + prompt},
		"a note beside another": {event: "userPromptSubmit",
			notices: append(slices.Clone(brief), "userPromptSubmit=blocked:NOT TODAY", "userPromptSubmit=completed", "item:userMessage", "end"),
			note:    prompt},
		"nothing": {event: "userPromptSubmit", notices: append(slices.Clone(brief), "end")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.180.0")
			plantFile(t, filepath.Join(record, "hooks"), codexKeptHook(box, c.event))
			plantFile(t, filepath.Join(record, "notices-1"), codexNotices(t, box, c.notices...))
			if c.unasked {
				plantFile(t, filepath.Join(record, "unasked-1"), "")
			}
			if c.late {
				plantFile(t, filepath.Join(record, "late-1"), "")
			}
			req, hold := sandbox.RunRequest{Brief: "go", Limits: c.limits}, newHoldRoute(t, `{"do":"end","why":"done"}`)
			if c.held {
				req.Hold = hold.url
			}
			res := codexHooksRun(t, runner, box, req)
			if reports := hold.all(); len(reports) != 0 {
				t.Errorf("a run whose brief never reached its model asks what becomes of its work: %+v", reports)
			}
			server := strings.Join(recorded(t, record, "server-argv"), "\n")
			for _, want := range []string{"hooks.SessionStart=", "hooks.state={",
				`hooks.json:` + c.event + `:0:0"={trusted_hash="sha256:kept-` + c.event + `"}`,
				`/<session-flags>/config.toml:post_tool_use:0:0"={trusted_hash=`,
				`/<session-flags>/config.toml:session_start:0:0"={trusted_hash=`} {
				if !strings.Contains(server, want) {
					t.Errorf("the app-server is started without %q:\n%s", want, server)
				}
			}
			if res.Success != (c.fails == "") || !strings.HasSuffix(res.Error, c.fails) || res.NoLimitExit != (c.fails != "") {
				t.Errorf("the run ends with success %v, no limit %v and %q, want %q", res.Success, res.NoLimitExit, res.Error, c.fails)
			}
			if got := strings.Join(res.NotesKept, "\n"); got != c.note {
				t.Errorf("the run names the notes %q, want %q", got, c.note)
			}
			if c.unasked && (res.Text != "" || res.SpendGap != "" || res.InputTokens != 0) {
				t.Errorf("a run whose model was asked nothing answers %q, spending %d tokens and missing %q", res.Text, res.InputTokens,
					res.SpendGap)
			}
		})
	}
}

// A TURN THE ENGINE ADDS THAT A HOOK STOPS IS NAMED BESIDE THE ANSWER IT LEAVES STANDING, the
// delivery of sub-agents' results and the engine's own note alike, and costs the run's figure
// nothing: no request of it was cut. And work a refused note cut in one turn is no failure once the
// agent answers in a later one.
//
// Mutations, each red: read the helper's word of an earlier turn for this one's; read the exec's own
// status alone; mark the spend cut; keep a cut past a later answer.
func TestATurnOfTheEnginesThatAHookStopsIsNamed(t *testing.T) {
	t.Parallel()
	const said = "; a hook stopped that turn: the UserPromptSubmit hook of ~/.codex/hooks.json (it said \"NO\"))"
	accepted := []string{"userPromptSubmit=completed", "item:userMessage", "item:agentMessage", "end"}
	refused := []string{"userPromptSubmit=blocked:NO", "end"}
	for name, c := range map[string]struct {
		hold          bool
		first, second []string
		unasked       bool
		text, note    string
	}{
		"the delivery": {first: accepted, second: refused, unasked: true, text: "the one it gave before them" + said},
		"the note":     {hold: true, first: accepted, second: refused, unasked: true, text: "the one it gave before it" + said},
		"a cut carried on": {
			first:  []string{"userPromptSubmit=completed", "item:userMessage", "item:commandExecution", "userPromptSubmit=blocked:NO", "end"},
			second: accepted, text: "after-subagents", note: `Codex ended the turn the note came into, before its agent finished; ` +
				`the UserPromptSubmit hook of ~/.codex/hooks.json (it said "NO")`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var active []string
			req := sandbox.RunRequest{Brief: "fan out"}
			if c.hold {
				active = []string{codexStandInSub}
				req.Hold = newHoldRoute(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1,"wait_seconds":300}`,
					`{"do":"end","why":"chosen"}`).url
			}
			runner, box, record := codexSubAgentBox(t, []string{codexStandInHeld}, active...)
			plantFile(t, filepath.Join(record, "hooks"), codexKeptHook(box, "userPromptSubmit"))
			plantFile(t, filepath.Join(record, "notices-1"), codexNotices(t, box, c.first...))
			plantFile(t, filepath.Join(record, "notices-2"), codexNotices(t, box, c.second...))
			plantFile(t, filepath.Join(record, "late-2"), "")
			if c.unasked {
				plantFile(t, filepath.Join(record, "unasked-2"), "")
			}
			res := codexHooksRun(t, runner, box, req)
			if !res.Success || !strings.HasSuffix(res.Text, c.text) || strings.Join(res.NotesKept, "\n") != c.note || res.HoldSaid != 0 {
				t.Errorf("the run ends with success %v (%s), answering %q, naming the notes %q and note %d as given; want %q and %q",
					res.Success, res.Error, res.Text, res.NotesKept, res.HoldSaid, c.text, c.note)
			}
			if execs := recorded(t, record, "execs"); len(execs) != 2 || res.SpendGap != "" {
				t.Errorf("execs %q, the spend missing %q (%q); want two turns and nothing missing", execs, res.SpendGap, res.SpendGapWhy)
			}
			if c.unasked && res.SubagentGap != types.SubagentCut {
				t.Errorf("sub-agents' work the agent never heard of is marked %q, want cut", res.SubagentGap)
			}
		})
	}
}

// A RUN GOES ON WHERE CODEX DOES NOT SAY WHICH HOOKS IT HAS, on none the launch would trust, its
// error stream saying so: a hook declared with no trust would not run, and Codex says nothing of it.
//
// Mutation: end the run; or declare the launch's own all the same.
func TestARunGoesOnWhereCodexDoesNotSayWhichHooksItHas(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.180.0")
	plantFile(t, filepath.Join(record, "hooks-refused"), "NO SUCH METHOD")
	res := codexHooksRun(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
	if !res.Success || res.Text != "done" {
		t.Errorf("the run ends with success %v and %q (%s), want its answer", res.Success, res.Text, res.Error)
	}
	if server := strings.Join(recorded(t, record, "server-argv"), "\n"); strings.Contains(server, "hooks.") {
		t.Errorf("the app-server is started with hooks it would not run:\n%s", server)
	}
	stderr := boxFile(t, box, executor.PathsFor(box).Err())
	for _, want := range []string{"asking Codex which hooks it has: ",
		"crewlet: Codex did not say which hooks it has (above), so it runs only those its configuration trusts by itself, and not the one"} {
		if strings.Count(stderr, want) != 1 {
			t.Errorf("the run's error stream does not say %q once:\n%s", want, stderr)
		}
	}
}

// A RUN NO HOOK CAN KEEP ANYTHING FROM WAITS FOR NOTHING AND RUNS NO HELPER IT HAS NO OTHER USE FOR:
// its thread starts at once, though the hook it has is trusted.
//
// Mutation: declare the waiting hook, or start the helper, for any hook.
func TestACodexRunNoHookCanKeepFromWaitsForNoHelper(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.180.0")
	plantFile(t, filepath.Join(record, "hooks"), codexKeptHook(box, "postToolUse"))
	plantFile(t, filepath.Join(record, "helped"), "")
	if res := codexHooksRun(t, runner, box, sandbox.RunRequest{Brief: "go"}); !res.Success {
		t.Fatalf("the run failed: %s", res.Error)
	}
	server := strings.Join(recorded(t, record, "server-argv"), "\n")
	if !strings.Contains(server, `sha256:kept-postToolUse`) || strings.Contains(server, "hooks.SessionStart=") {
		t.Errorf("the app-server is started on\n%s\nwant the hook trusted and nothing that waits", server)
	}
	helped := strings.Join(recorded(t, record, "helped"), "\n")
	if !strings.Contains(helped, "-adapter codex-hooks ") || strings.Contains(helped, "-adapter codex-app-server ") {
		t.Errorf("the run started its note helper as\n%s\nwant it asked for the hooks alone, and no helper beside the run", helped)
	}
}
