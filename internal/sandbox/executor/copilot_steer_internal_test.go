package executor

import (
	"bufio"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// copilotRouteCall is one request the extension made of the stand-in notes
// route, held until the case answers it.
type copilotRouteCall struct {
	verb, after string
	gone        <-chan struct{}
	answer      chan<- copilotRouteAnswer
}

type copilotRouteAnswer struct {
	status int
	body   string
}

func (c copilotRouteCall) reply(status int, body string) {
	c.answer <- copilotRouteAnswer{status, body}
}

// copilotRoute is a stand-in of the bridge's notes route: every request is
// handed to the case.
type copilotRoute struct {
	t     *testing.T
	url   string
	calls chan copilotRouteCall
}

func newCopilotRoute(t *testing.T) *copilotRoute {
	t.Helper()
	r := &copilotRoute{t: t, calls: make(chan copilotRouteCall, 64)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		answer := make(chan copilotRouteAnswer, 1)
		r.calls <- copilotRouteCall{verb: req.Method + " " + path.Base(req.URL.Path),
			after: req.URL.Query().Get("after"), gone: req.Context().Done(), answer: answer}
		select {
		case a := <-answer:
			w.WriteHeader(a.status)
			_, _ = io.WriteString(w, a.body)
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL + "/mcp/run-token/steer"
	return r
}

// next is the extension's next request, which must be want.
func (r *copilotRoute) next(want, what string) copilotRouteCall {
	r.t.Helper()
	select {
	case c := <-r.calls:
		if c.verb != want {
			r.t.Fatalf("waiting for the extension to %s, it made %s (after=%q)", what, c.verb, c.after)
		}
		return c
	case <-time.After(10 * time.Second): //fixedwait:liveness
		r.t.Fatalf("waited 10s for the extension to %s", what)
		return copilotRouteCall{}
	}
}

// none fails the case on any request made within d.
func (r *copilotRoute) none(d time.Duration, why string) {
	r.t.Helper()
	select {
	case c := <-r.calls:
		r.t.Fatalf("%s, and the extension made %s (after=%q)", why, c.verb, c.after)
	case <-time.After(d): //fixedwait:liveness
	}
}

// copilotProbeReport is one line the stand-in SDK printed.
type copilotProbeReport struct {
	Op      string         `json:"op"`
	Hooks   []string       `json:"hooks"`
	Input   map[string]any `json:"input"`
	Message string         `json:"message"`
	Level   string         `json:"level"`
	Name    string         `json:"name"`
	Output  map[string]any `json:"output"`
}

// copilotProbe is the rendered extension running under node against the
// stand-in SDK (copilot_steer_probe.mjs), driven over its stdin.
type copilotProbe struct {
	t       *testing.T
	stdin   io.WriteCloser
	reports chan copilotProbeReport
	cmd     *exec.Cmd
}

// startCopilotProbe renders the extension with settings into a directory whose
// node_modules holds the stand-in SDK, and runs it.
//
// env, where given, is added to its environment, and it runs under a shell in
// Copilot's place, which reports `terminated` when it is sent SIGTERM and then
// ends the extension and itself, or, with PROBE_STAYS set, goes on. With
// PROBE_DELETE_HANGS set, its session's delete is never answered.
func startCopilotProbe(t *testing.T, settings copilotExtensionSettings, env ...string) *copilotProbe {
	t.Helper()
	node := prereqtest.OnPath(t, "node", "the Copilot notes extension's probe runs it under node",
		"install any current node, as ci.yml does")
	dir := t.TempDir()
	sdk := filepath.Join(dir, "node_modules", "@microsoft", "copilot-sdk")
	stub, err := os.ReadFile("copilot_steer_probe.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if settings.State == "" {
		// A RUN ALWAYS KEEPS ITS STATE (Copilot.WriteConfig): a case that is
		// not about it keeps it beside the extension.
		settings.State, settings.Run = filepath.Join(dir, "copilot-notes-state.json"), "launch-1"
	}
	if settings.GraceMs == 0 {
		settings.GraceMs = sandbox.JobStopGrace.Milliseconds()
	}
	settings.HookMs = cmp.Or(settings.HookMs, copilotHookWait.Milliseconds())
	settings.SettleMs = cmp.Or(settings.SettleMs, copilotHookSettle.Milliseconds())
	source, err := copilotExtension(settings)
	if err != nil {
		t.Fatal(err)
	}
	client, err := os.ReadFile("copilot_client_probe.mjs")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		filepath.Join(sdk, "package.json"): `{"name":"@microsoft/copilot-sdk","type":"module",` +
			`"exports":{".":"./index.mjs","./extension":"./extension.mjs"}}`,
		filepath.Join(sdk, "extension.mjs"):           string(stub),
		filepath.Join(sdk, "index.mjs"):               string(client),
		filepath.Join(dir, "ext", "extension.mjs"):    source,
		filepath.Join(dir, "ext", "copilot_hold.mjs"): string(copilotHoldScript),
		filepath.Join(dir, "ext", holdClientFile):     string(holdClient),
		filepath.Join(dir, "ext", copilotServersFile): string(copilotServersScript),
		filepath.Join(dir, "ext", copilotHooksFile):   string(copilotHooksScript),
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := &copilotProbe{t: t, reports: make(chan copilotProbeReport, 256)}
	cmd := exec.Command(node, filepath.Join(dir, "ext", "extension.mjs")) //nolint:gosec // the suite's own probe
	if len(env) > 0 {
		cmd = exec.Command("/bin/sh", "-c", `exec 3<&0
trap 'echo "{\"op\":\"terminated\"}"; [ -n "$PROBE_STAYS" ] || { kill -9 "$c"; exit 0; }' TERM
"$@" <&3 3<&- & c=$!
exec 3<&- < /dev/null
while kill -0 "$c" 2> /dev/null; do wait "$c"; done`, "copilot", node, filepath.Join(dir, "ext", "extension.mjs")) //nolint:gosec // the suite's own probe
	}
	p.cmd = cmd
	cmd.Env = append(append(os.Environ(), "NODE_NO_WARNINGS=1", "SESSION_ID="+copilotProbeSession), env...)
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.reports)
		scan := bufio.NewScanner(stdout)
		for scan.Scan() {
			var r copilotProbeReport
			if json.Unmarshal(scan.Bytes(), &r) != nil {
				r = copilotProbeReport{Op: "error", Message: scan.Text()}
			}
			p.reports <- r
		}
	}()
	t.Cleanup(func() {
		_ = p.stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return p
}

// copilotProbeSession is the session Copilot names to the probe's extension,
// as it names its own to an extension it starts (SESSION_ID).
const copilotProbeSession = "probe-session"

// quiet fails the case on any report within d, a liveness bound on a report
// that would come at once.
func (p *copilotProbe) quiet(d time.Duration, why string) {
	p.t.Helper()
	select {
	case r, ok := <-p.reports:
		if ok {
			p.t.Fatalf("%s, and the probe reported %s (%+v)", why, r.Op, r)
		}
	case <-time.After(d): //fixedwait:liveness
	}
}

// end ends the extension's process as Copilot's extensions_reload does, and
// waits for it to be gone.
func (p *copilotProbe) end() {
	p.t.Helper()
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
	for range p.reports {
	}
}

// terminate sends the extension's process SIGTERM, as Copilot's teardown and
// its extensions_reload do.
func (p *copilotProbe) terminate() {
	p.t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		p.t.Fatalf("SIGTERM to the probe: %v", err)
	}
}

// expectGone waits for the extension's process to end, reporting nothing more.
func (p *copilotProbe) expectGone() {
	p.t.Helper()
	if !p.gone() {
		p.t.Fatal("waited 10s for the probe to end")
	}
}

// gone is whether the extension's process ends within a liveness bound,
// reporting nothing more.
func (p *copilotProbe) gone() bool {
	p.t.Helper()
	select {
	case r, ok := <-p.reports:
		if ok {
			p.t.Fatalf("the probe reported %s (%+v), want it gone", r.Op, r)
		}
		return true
	case <-time.After(10 * time.Second): //fixedwait:liveness
		return false
	}
}

func (p *copilotProbe) send(command map[string]any) {
	p.t.Helper()
	line, _ := json.Marshal(command)
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		p.t.Fatalf("writing to the probe: %v", err)
	}
}

// holdSends holds every send from here until release-sends, and waits for the
// probe to say so: the hold is read off stdin, the notes route's answer off a
// socket, and an answer read first would be sent unheld.
func (p *copilotProbe) holdSends() {
	p.t.Helper()
	p.send(map[string]any{"op": "hold-sends"})
	p.expect("holding")
}

// event hands the extension one session event; agent names a subagent's, on
// the envelope as Copilot puts it (subagent-note).
func (p *copilotProbe) event(typ, agent string, data map[string]any) {
	p.t.Helper()
	if data == nil {
		data = map[string]any{}
	}
	event := map[string]any{"type": typ, "data": data}
	if agent != "" {
		event["agentId"] = agent
	}
	p.send(map[string]any{"op": "event", "event": event})
}

// hook calls the extension's hook name with input.
func (p *copilotProbe) hook(name string, input map[string]any) {
	p.t.Helper()
	p.send(map[string]any{"op": "hook", "name": name, "input": input})
}

// expect is the probe's next report, which must be op.
func (p *copilotProbe) expect(op string) copilotProbeReport {
	p.t.Helper()
	select {
	case r, ok := <-p.reports:
		if !ok {
			p.t.Fatalf("the probe ended waiting for %s", op)
		}
		if r.Op != op {
			p.t.Fatalf("the probe reported %s (%+v), want %s", r.Op, r, op)
		}
		return r
	case <-time.After(10 * time.Second): //fixedwait:liveness
		p.t.Fatalf("waited 10s for the probe to report %s", op)
		return copilotProbeReport{}
	}
}

// expectArmed is the probe's next report, which must be the extension's line
// saying it runs, which a capped run's collection requires ([copilotArmedMessage]).
func (p *copilotProbe) expectArmed() {
	p.t.Helper()
	if logged := p.expect("log"); logged.Message != copilotArmedMessage {
		p.t.Fatalf("the extension logged %q first, want %q", logged.Message, copilotArmedMessage)
	}
}

// copilotNote is a note as the route answers it.
func copilotNote(seq int, inbox, words string) string {
	raw, _ := json.Marshal(map[string]any{"notes": []map[string]any{{"seq": seq, "id": "note-" + inbox,
		"inbox": inbox, "message": "## A note from ada, sent while this turn was running\n\n" + words}}})
	return string(raw)
}

// The extension asks the route only while the main agent works: a subagent's
// turn opens nothing, the main agent's does, and each note is sent at once
// under the clientTurnId of its inbox id. It never posts /read: the runner
// confirms from Copilot's record.
//
// Mutation: open the gate on a subagent's turn, send without the clientTurnId,
// or post /read after a send — the case fails.
func TestTheCopilotExtensionSendsANoteWhileTheMainAgentWorks(t *testing.T) {
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url})
	if joined := p.expect("joined"); strings.Join(joined.Hooks, ",") != "onAgentStop,onPostToolUse,onPostToolUseFailure,onPreToolUse,onSessionEnd,onSessionStart,onUserPromptSubmitted" {
		t.Fatalf("hooks = %v", joined.Hooks)
	}
	p.expectArmed()
	p.event("assistant.turn_start", "sub-1", nil)
	route.none(300*time.Millisecond, "a subagent's turn started")

	p.event("assistant.turn_start", "", nil)
	poll := route.next("GET notes", "poll as the main agent works")
	if poll.after != "0" {
		t.Fatalf("first poll after=%q, want 0", poll.after)
	}
	poll.reply(http.StatusOK, copilotNote(1, "msg_a", "check X"))
	sent := p.expect("send")
	if sent.Input["clientTurnId"] != CopilotClientTurnID("msg_a") || sent.Input["mode"] != "immediate" ||
		!strings.HasSuffix(sent.Input["prompt"].(string), "check X") {
		t.Fatalf("sent %v", sent.Input)
	}
	again := route.next("GET notes", "poll past the note sent")
	if again.after != "1" {
		t.Fatalf("next poll after=%q, want past the note sent", again.after)
	}
	p.event("assistant.idle", "", nil)
	select {
	case <-again.gone:
	case <-time.After(5 * time.Second): //fixedwait:liveness
		t.Fatal("the idle session's poll was still held after 5s")
	}
	route.none(1500*time.Millisecond, "the main agent went idle")
}

// AN EXTENSION DOES NOTHING IN A SESSION THAT IS NOT ITS RUN'S: told another run's
// name, or none (a person's own session over the same home), it joins with no hooks,
// says nothing and asks nothing; told its own, it works.
//
// Mutation, red: arm it whatever it is told.
func TestACopilotExtensionIsIdleInAnySessionButItsRuns(t *testing.T) {
	const own = "crewlet-notes-00000000000a"
	for name, tc := range map[string]struct {
		env   []string
		works bool
	}{
		"its own run's":       {env: []string{copilotExtensionVar + "=" + own}, works: true},
		"another box's run's": {env: []string{copilotExtensionVar + "=crewlet-notes-00000000000b"}},
		"a person's":          {},
	} {
		t.Run(name, func(t *testing.T) {
			route := newCopilotRoute(t)
			p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url, Cap: 1, Name: own}, tc.env...)
			if joined := p.expect("joined"); len(joined.Hooks) > 0 != tc.works {
				t.Fatalf("it joined with the hooks %v, want any: %v", joined.Hooks, tc.works)
			}
			if tc.works {
				p.expectArmed()
			}
			p.event("assistant.turn_start", "", nil)
			if tc.works {
				route.next("GET notes", "poll as the main agent works").reply(http.StatusNoContent, "")
				return
			}
			p.quiet(300*time.Millisecond, "the main agent worked in another's session")
			route.none(300*time.Millisecond, "the main agent worked in another's session")
		})
	}
}

// As the main agent stops, the route is asked once more and a waiting note
// sent — the run answers it before it ends; one note answered twice by the two
// asks is sent once.
//
// Mutation: ask nothing at the stop, or drop the admitted set — the case fails.
func TestTheCopilotExtensionAsksOnceMoreAsTheAgentStops(t *testing.T) {
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	loop := route.next("GET notes", "poll as the main agent works")

	// THE STOP'S SEND HELD while the loop's poll answers the same note, so
	// neither ask has moved its cursor past it: the note is sent once.
	p.holdSends()
	p.hook("onAgentStop", map[string]any{"stopReason": "end_turn"})
	stop := route.next("GET notes", "ask as the agent stops")
	stop.reply(http.StatusOK, copilotNote(1, "msg_b", "one more thing"))
	if sent := p.expect("send"); sent.Input["clientTurnId"] != CopilotClientTurnID("msg_b") {
		t.Fatalf("sent %v", sent.Input)
	}
	loop.reply(http.StatusOK, copilotNote(1, "msg_b", "one more thing"))
	select {
	case r := <-p.reports:
		t.Fatalf("the probe reported %s (%v) while the first send was held, want nothing: the note sent twice",
			r.Op, r.Input)
	case <-time.After(500 * time.Millisecond): //fixedwait:liveness
	}
	p.send(map[string]any{"op": "release-sends"})
	p.expect("hooked")
	// A SUBAGENT'S STOP asks nothing.
	p.hook("onAgentStop", map[string]any{"agentId": "sub-1"})
	p.expect("hooked")
}

// A send that fails leaves the note to be asked for again: an ask moves past
// a note only once its send has gone, and one that meets a note another ask is
// sending waits for that send. Once the gate closes, nothing more is sent.
//
// Mutation: move the cursor past a note before its send has gone — the stop's
// ask asks past it; skip a note another ask is sending — the stop returns at
// once and the loop's next poll asks past the failed note; drop the gate check
// — the second note of the closed loop's answer is sent.
func TestTheCopilotExtensionAsksAgainForANoteWhoseSendFailed(t *testing.T) {
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	p.holdSends()
	route.next("GET notes", "poll as the main agent works").reply(http.StatusOK, copilotNote(1, "msg_c", "try this"))
	p.expect("send")

	// THE STOP'S ASK, the loop's send still out: it asks before the note, and
	// waits on that send rather than moving past it.
	p.hook("onAgentStop", map[string]any{"stopReason": "end_turn"})
	stop := route.next("GET notes", "ask as the agent stops")
	if stop.after != "0" {
		t.Fatalf("the stop's ask asked after=%q while the note's send was out, want 0", stop.after)
	}
	stop.reply(http.StatusOK, copilotNote(1, "msg_c", "try this"))
	select {
	case r := <-p.reports:
		t.Fatalf("the probe reported %s (%v) while the note's send was out, want the stop waiting on it", r.Op, r.Input)
	case <-time.After(500 * time.Millisecond): //fixedwait:liveness
	}
	p.send(map[string]any{"op": "release-sends", "fail": true})
	p.expect("hooked")
	again := route.next("GET notes", "ask again for the note whose send failed")
	if again.after != "0" {
		t.Fatalf("the poll after the failed send asked after=%q, want 0: the note is never asked for again",
			again.after)
	}
	again.reply(http.StatusOK, copilotNote(1, "msg_c", "try this"))
	if sent := p.expect("send"); sent.Input["clientTurnId"] != CopilotClientTurnID("msg_c") {
		t.Fatalf("sent %v", sent.Input)
	}
	closing := route.next("GET notes", "poll past the note sent")
	p.event("assistant.idle", "", nil)
	<-closing.gone

	// TWO NOTES IN ONE ANSWER, the gate closing while the first is sent:
	// the second waits for the next turn's poll.
	p.event("assistant.turn_start", "", nil)
	both := route.next("GET notes", "poll as the next turn works")
	p.holdSends()
	both.reply(http.StatusOK, `{"notes":[`+
		`{"seq":2,"id":"note-d","inbox":"msg_d","message":"## A note from ada\n\nfirst"},`+
		`{"seq":3,"id":"note-e","inbox":"msg_e","message":"## A note from ada\n\nsecond"}]}`)
	if sent := p.expect("send"); sent.Input["clientTurnId"] != CopilotClientTurnID("msg_d") {
		t.Fatalf("sent %v", sent.Input)
	}
	p.event("assistant.idle", "", nil)
	p.send(map[string]any{"op": "release-sends"})
	select {
	case r := <-p.reports:
		t.Fatalf("the probe reported %s (%v) after the gate closed, want nothing more sent", r.Op, r.Input)
	case <-time.After(500 * time.Millisecond): //fixedwait:liveness
	}
	p.event("assistant.turn_start", "", nil)
	if next := route.next("GET notes", "poll as a third turn works"); next.after != "2" {
		t.Fatalf("the third turn's poll asked after=%q, want 2: past the note sent, before the one held back",
			next.after)
	}
}

// A failed poll waits before the next — a second, then twice that — and a
// 404 ends the polling for the rest of the run, as a 401 does.
//
// Mutation: poll again at once after a failure, or keep the first wait —
// a poll comes inside the wait; retry a 404 as a failure — the extension
// polls again.
func TestTheCopilotExtensionBacksOffAndStopsOnAMissingRoute(t *testing.T) {
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	route.next("GET notes", "poll").reply(http.StatusServiceUnavailable, "")
	route.none(800*time.Millisecond, "the route failed a moment ago")
	route.next("GET notes", "poll again after a second").reply(http.StatusServiceUnavailable, "")
	route.none(1800*time.Millisecond, "the route failed twice, and the wait doubled")
	route.next("GET notes", "poll again after two seconds").reply(http.StatusNotFound, "")
	route.none(1500*time.Millisecond, "the route is gone")
	p.event("assistant.turn_start", "", nil)
	p.hook("onAgentStop", map[string]any{})
	p.expect("hooked")
	route.none(300*time.Millisecond, "the route is gone")
}

// The turn cap, which every agent's request spends: once its last is made, the
// run is stopped as the main agent's tools answer — its line first, then the
// abort — and no ask is made at a stop past it.
//
// Mutation: count the main agent's requests alone, abort only at the turn past
// the cap (the event path alone), or skip the line — the case fails.
func TestTheCopilotExtensionStopsTheRunAtItsCap(t *testing.T) {
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url, Cap: 3})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	route.next("GET notes", "poll as the main agent works")
	p.hook("onPostToolUse", map[string]any{"toolName": "crewlet-echo"})
	p.expect("hooked")
	p.event("assistant.turn_start", "", nil)
	p.event("assistant.turn_start", "sub-1", nil)
	// A SUBAGENT IS NOT STOPPED HERE, at its own tool: the engine's watch does it.
	p.hook("onPostToolUse", map[string]any{"agentId": "sub-1"})
	p.expect("hooked")
	p.hook("onPostToolUse", map[string]any{"toolName": "crewlet-echo"})
	logged := p.expect("log")
	if !strings.HasPrefix(logged.Message, copilotCapMessage+"3 ") || logged.Level != "warning" {
		t.Fatalf("logged %+v", logged)
	}
	p.expect("abort")
	p.expect("hooked")
	p.hook("onAgentStop", map[string]any{})
	p.expect("hooked")
	route.none(300*time.Millisecond, "the run was past its cap at its stop")
}

// THE MAIN AGENT PAST ITS CAP IS STOPPED EACH TIME IT GOES ON: a workflow that
// outlives the cap's stop wakes the main agent as it settles, with a prompt of
// its own (measured on 1.0.129). Past the cap, that prompt is refused, so no
// model turn runs for it, whether or not the run was stopped (its last turn
// called no tool); past the stop, a tool call of the main agent's is refused
// and the turn aborted, as is a turn that starts all the same. The cap's line
// is logged once. The last turn the cap allows keeps its tools, and a
// subagent is let be.
//
// Mutation: stop only the first time (`if (aborting) return`), let the prompt
// through, refuse the last allowed turn's tools, or refuse a subagent's prompt
// or tool, and the case fails.
func TestTheCopilotExtensionStopsTheMainAgentEachTimeItGoesPastItsCap(t *testing.T) {
	p := startCopilotProbe(t, copilotExtensionSettings{Cap: 1})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	p.hook("onPreToolUse", map[string]any{"toolName": "run_dynamic_workflow"})
	if hooked := p.expect("hooked"); hooked.Output != nil {
		t.Fatalf("the last turn the cap allows: its tool answered %v, want it let through", hooked.Output)
	}
	p.hook("onPostToolUse", map[string]any{"toolName": "run_dynamic_workflow"})
	if logged := p.expect("log"); !strings.HasPrefix(logged.Message, copilotCapMessage+"1 ") {
		t.Fatalf("logged %+v", logged)
	}
	p.expect("abort")
	p.expect("hooked")

	p.hook("onUserPromptSubmitted", map[string]any{"prompt": "<system_notification>\nWorkflow \"fanout\" run r1 " +
		"reached terminal status completed.\n</system_notification>"})
	if hooked := p.expect("hooked"); hooked.Output["decision"] != "block" {
		t.Fatalf("a prompt waking the main agent past its stop: answered %v, want it blocked", hooked.Output)
	}
	p.hook("onPreToolUse", map[string]any{"toolName": "run_dynamic_workflow"})
	p.expect("abort")
	if hooked := p.expect("hooked"); hooked.Output["permissionDecision"] != "deny" ||
		hooked.Output["permissionDecisionReason"] != copilotSpentMessage {
		t.Fatalf("a main tool call past the stop: answered %v, want it refused: %s", hooked.Output,
			copilotSpentMessage)
	}
	p.event("assistant.turn_start", "", nil)
	p.expect("abort")
	for _, hook := range []string{"onUserPromptSubmitted", "onPreToolUse"} {
		p.hook(hook, map[string]any{"agentId": "sub-1", "toolName": "bash", "prompt": "SUBTASK"})
		if hooked := p.expect("hooked"); hooked.Output != nil {
			t.Fatalf("a subagent's %s past the stop: answered %v, want it let be", hook, hooked.Output)
		}
	}

	q := startCopilotProbe(t, copilotExtensionSettings{Cap: 1})
	q.expect("joined")
	q.expectArmed()
	q.event("assistant.turn_start", "", nil)
	q.hook("onAgentStop", map[string]any{})
	q.expect("hooked")
	q.hook("onUserPromptSubmitted", map[string]any{"prompt": "<system_notification>"})
	if hooked := q.expect("hooked"); hooked.Output["decision"] != "block" {
		t.Fatalf("a prompt past the cap with no stop yet: answered %v, want it blocked", hooked.Output)
	}
	q.quiet(300*time.Millisecond, "the main agent was stopped")
}

// AN ENDING RUN'S EXTENSION OUTLIVES COPILOT'S TEARDOWN: Copilot ends its
// extensions with SIGTERM as the engine ends it, then wakes the main agent as
// a workflow settles in its grace (measured on 1.0.129). So the extension
// stays to refuse that prompt where the engine marked the end, a run within
// its cap included (its workflow's agents may have passed the cap), and where
// the run is spent; it exits at its stop grace should nothing kill it. A run
// within its cap with no mark, as on a reload, exits as SIGTERM's default
// would.
//
// Mutation: leave SIGTERM to its default, ignore the mark, stay whatever
// either says, or stay with no bound, and a case fails.
func TestAnEndingCopilotExtensionOutlivesCopilotsTeardown(t *testing.T) {
	// TWICE: the first answer shows the process outlived SIGTERM's delivery,
	// which kills before any later read where nothing handles it, and may come
	// before the handler has run (the signal and the hook ready at once); the
	// second comes after it has.
	refused := func(p *copilotProbe, reason string) {
		t.Helper()
		p.hook("onUserPromptSubmitted", map[string]any{"prompt": "<system_notification>"})
		p.expect("hooked")
		p.hook("onUserPromptSubmitted", map[string]any{"prompt": "<system_notification>"})
		if hooked := p.expect("hooked"); hooked.Output["decision"] != "block" || hooked.Output["reason"] != reason {
			t.Fatalf("the settle's prompt after SIGTERM: answered %v, want it blocked: %s", hooked.Output, reason)
		}
	}
	spent := startCopilotProbe(t, copilotExtensionSettings{Cap: 1})
	spent.expect("joined")
	spent.expectArmed()
	spent.event("assistant.turn_start", "", nil)
	spent.hook("onPostToolUse", map[string]any{"toolName": "run_dynamic_workflow"})
	spent.expect("log")
	spent.expect("abort")
	spent.expect("hooked")
	spent.terminate()
	refused(spent, copilotSpentMessage)

	mark := filepath.Join(t.TempDir(), "copilot-ending")
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ended := startCopilotProbe(t, copilotExtensionSettings{Cap: 10, Ending: mark, GraceMs: 500})
	ended.expect("joined")
	ended.expectArmed()
	ended.event("assistant.turn_start", "", nil)
	ended.terminate()
	refused(ended, copilotEndingMessage)
	ended.expectGone()

	// A GRACE PAST THE LIVENESS BOUND, so only an exit at SIGTERM ends it in time.
	for name, settings := range map[string]copilotExtensionSettings{
		"no mark":         {Cap: 10, Ending: filepath.Join(t.TempDir(), "copilot-ending"), GraceMs: 60_000},
		"no mark written": {Cap: 10, GraceMs: 60_000},
	} {
		within := startCopilotProbe(t, settings)
		within.expect("joined")
		within.expectArmed()
		within.event("assistant.turn_start", "", nil)
		within.terminate()
		if !within.gone() {
			t.Fatalf("%s: the extension of a run within its cap outlived SIGTERM", name)
		}
	}
}

// A RUN THE ENGINE MARKED ENDED REFUSES THE MAIN PROMPT WITH NO SIGTERM YET:
// the extension reads the script's mark on every main prompt, so the refusal
// holds whatever order Copilot's teardown takes. Within its cap and unmarked,
// the prompt goes on; a subagent's is let be.
//
// Mutation: read the mark only at SIGTERM, and the case fails.
func TestAMarkedCopilotRunRefusesTheMainPromptBeforeAnySIGTERM(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "copilot-ending")
	p := startCopilotProbe(t, copilotExtensionSettings{Cap: 10, Ending: mark})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	prompt := func(agent string) map[string]any {
		t.Helper()
		input := map[string]any{"prompt": "<system_notification>"}
		if agent != "" {
			input["agentId"] = agent
		}
		p.hook("onUserPromptSubmitted", input)
		return p.expect("hooked").Output
	}
	if out := prompt(""); out != nil {
		t.Fatalf("an unmarked run within its cap: answered %v, want the prompt let through", out)
	}
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := prompt(""); out["decision"] != "block" || out["reason"] != copilotEndingMessage {
		t.Fatalf("a marked run's main prompt: answered %v, want it blocked as ended", out)
	}
	if out := prompt("sub-1"); out != nil {
		t.Fatalf("a marked run's subagent prompt: answered %v, want it let be", out)
	}
}

// AN AGENT THAT ANSWERED IS NOT WOKEN BY WORK THAT ENDED WHILE FEWER THAN TWO
// REQUESTS ARE LEFT UNDER ITS CAP: its turn would take a call and an answer, so
// it could only end the run at the cap, or on words that are no answer. Copilot
// tells of an end in a prompt of its own, in the frames 1.0.129 was recorded
// writing, and that prompt alone is refused: a note still is answered on the
// last request, and a subagent's prompts are its own.
//
// Mutation: let Copilot's prompt through with one request left, or refuse it
// with two; count the main agent's requests alone; refuse a note or a subagent.
func TestACopilotRunShortOfRequestsIsNotWokenByWorkThatEnded(t *testing.T) {
	for name, c := range map[string]struct {
		cap      int
		requests []string // the agent each request is of
		woken    bool
	}{
		"two requests left": {cap: 4, requests: []string{"", ""}, woken: true},
		"one left":          {cap: 3, requests: []string{"", ""}},
		"one left, a subagent having spent a turn": {cap: 4, requests: []string{"", "sub-1", ""}},
		"no cap": {requests: []string{"", ""}, woken: true},
	} {
		t.Run(name, func(t *testing.T) {
			route := newCopilotRoute(t)
			p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url, Cap: c.cap})
			p.expect("joined")
			p.expectArmed()
			for _, agent := range c.requests {
				p.event("assistant.turn_start", agent, nil)
			}
			prompted := func(prompt, agent string) map[string]any {
				t.Helper()
				input := map[string]any{"prompt": prompt}
				if agent != "" {
					input["agentId"] = agent
				}
				p.hook("onUserPromptSubmitted", input)
				return p.expect("hooked").Output
			}
			for _, ended := range []string{
				"Shell command \"run it\" (shellId: 0) has completed successfully.",
				"Agent \"side\" (general-purpose) has finished processing and is now idle.",
				"Workflow \"fanout\" run r1 reached terminal status completed.",
			} {
				own := "<system_notification>\n" + ended + "\n</system_notification>"
				if out := prompted(own, ""); (out == nil) != c.woken || (!c.woken && out["reason"] != copilotShortMessage) {
					t.Errorf("%q: answered %v, want its agent woken: %v", own, out, c.woken)
				}
				if out := prompted(own, "sub-1"); out != nil {
					t.Errorf("%q to a subagent: answered %v, want it let be", own, out)
				}
			}
			if out := prompted("## A note from ada, sent while this turn was running\n\none more thing", ""); out != nil {
				t.Errorf("a note: answered %v, want it let through", out)
			}
		})
	}
}

// A refusal of the route ends the extension's asking for the rest of the run.
//
// Mutation: retry a 401 as a failure — the extension polls again.
func TestTheCopilotExtensionStopsOnARefusedRoute(t *testing.T) {
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	route.next("GET notes", "poll").reply(http.StatusUnauthorized, "")
	route.none(1500*time.Millisecond, "the route refused the run's token")
	p.event("tool.execution_start", "", nil)
	p.hook("onAgentStop", map[string]any{})
	p.expect("hooked")
	route.none(300*time.Millisecond, "the route refused the run's token")
}

// A RESTARTED EXTENSION RESUMES ITS RUN'S CAP. Copilot's extensions_reload ends
// the extension's process and starts another in the same session, which knows
// nothing the first did (measured on 1.0.129). The second process,
// reading the run's state, stops the run at the cap's last request all the
// same, a subagent's counted; a state another run left counts nothing.
//
// Mutation: count turns in memory alone, keep the main agent's alone, or honour
// another run's state: the restarted extension lets the third request through,
// or stops the other run's at its first.
func TestARestartedCopilotExtensionKeepsItsRunsCap(t *testing.T) {
	state := filepath.Join(t.TempDir(), "copilot-notes-state.json")
	settings := copilotExtensionSettings{Cap: 3, State: state, Run: "session-1"}
	first := startCopilotProbe(t, settings)
	first.expect("joined")
	first.expectArmed()
	for _, agent := range []string{"", "sub-1"} {
		first.event("assistant.turn_start", agent, nil)
		first.hook("onPostToolUse", map[string]any{"toolName": "crewlet-echo"})
		first.expect("hooked")
	}
	first.end()
	kept, err := os.ReadFile(state)
	if err != nil {
		t.Fatalf("the extension kept no state: %v", err)
	}

	// ANOTHER RUN finding that state counts from nothing: its first request
	// is no third.
	other := startCopilotProbe(t, copilotExtensionSettings{Cap: 3, State: state, Run: "session-2"})
	other.expect("joined")
	other.expectArmed()
	other.event("assistant.turn_start", "", nil)
	other.hook("onPostToolUse", map[string]any{"toolName": "crewlet-echo"})
	other.expect("hooked")
	other.end()
	if err = os.WriteFile(state, kept, 0o600); err != nil {
		t.Fatal(err)
	}

	second := startCopilotProbe(t, settings)
	second.expect("joined")
	second.expectArmed()
	second.event("assistant.turn_start", "", nil)
	second.hook("onPostToolUse", map[string]any{"toolName": "extensions_reload"})
	if logged := second.expect("log"); !strings.HasPrefix(logged.Message, copilotCapMessage+"3 ") {
		t.Fatalf("the restarted extension logged %+v, want the cap of 3 reached at the run's third request", logged)
	}
	second.expect("abort")
}

// EXTENSIONS_RELOAD IS REFUSED ONCE THE MAIN AGENT HAS RESTED, when Copilot
// never returns from it, and never before.
//
// Mutation: refuse it from the start, or never.
func TestACopilotReloadIsRefusedOnlyOnceItsAgentHasRested(t *testing.T) {
	p := startCopilotProbe(t, copilotExtensionSettings{Cap: 9})
	p.expect("joined")
	p.expectArmed()
	reload := func() any {
		p.hook("onPreToolUse", map[string]any{"toolName": "extensions_reload"})
		return p.expect("hooked").Output["permissionDecision"]
	}
	if got := reload(); got != nil {
		t.Errorf("a reload in the first turn is answered %v, want it let be", got)
	}
	p.event("assistant.idle", "sub-1", nil)
	if got := reload(); got != nil {
		t.Errorf("a reload as a sub-agent rests is answered %v, want it let be", got)
	}
	p.event("assistant.idle", "", nil)
	if got := reload(); got != "deny" {
		t.Errorf("a reload once the main agent has rested is answered %v, want deny", got)
	}
}

// A RESTARTED EXTENSION NEVER SENDS A NOTE ITS RUN SENT: the cursor and every
// inbox id sent are in the run's state, the id kept before its send, so a
// note sent before the restart is passed over whether its send had gone (the
// cursor past it) or was cut off with the process (the cursor before it).
//
// Mutation: keep the cursor in memory alone, and the first note is sent again;
// keep the id only once its send has gone, and the cut-off note is sent again.
func TestARestartedCopilotExtensionSendsNoNoteTwice(t *testing.T) {
	route := newCopilotRoute(t)
	state := filepath.Join(t.TempDir(), "copilot-notes-state.json")
	settings := copilotExtensionSettings{URL: route.url, State: state, Run: "session-1"}
	first := startCopilotProbe(t, settings)
	first.expect("joined")
	first.expectArmed()
	first.event("assistant.turn_start", "", nil)
	route.next("GET notes", "poll as the main agent works").reply(http.StatusOK, copilotNote(1, "msg_a", "sent whole"))
	first.expect("send")
	past := route.next("GET notes", "poll past the note sent")
	if past.after != "1" {
		t.Fatalf("the poll after the send asked after=%q, want 1", past.after)
	}
	first.holdSends()
	past.reply(http.StatusOK, copilotNote(2, "msg_b", "cut off"))
	first.expect("send")
	first.end()

	second := startCopilotProbe(t, settings)
	second.expect("joined")
	second.expectArmed()
	second.event("assistant.turn_start", "", nil)
	resumed := route.next("GET notes", "poll as the restarted extension works")
	if resumed.after != "1" {
		t.Fatalf("the restarted extension asked after=%q, want 1: past the note its run sent", resumed.after)
	}
	resumed.reply(http.StatusOK, `{"notes":[`+
		`{"seq":1,"id":"note-msg_a","inbox":"msg_a","message":"## A note from ada\n\nsent whole"},`+
		`{"seq":2,"id":"note-msg_b","inbox":"msg_b","message":"## A note from ada\n\ncut off"}]}`)
	if next := route.next("GET notes", "poll past both notes"); next.after != "2" {
		t.Fatalf("the restarted extension asked after=%q, want 2: past the note cut off with the last process",
			next.after)
	}
	// A HOOK'S ANSWER COMES AFTER any send the answer above made, on the same
	// stream: the next report being it is no note sent again.
	second.hook("onPostToolUse", map[string]any{"toolName": "crewlet-echo"})
	if r := second.expect("hooked"); r.Name != "onPostToolUse" {
		t.Fatalf("hooked %+v", r)
	}
}

// AN ID THAT CANNOT BE KEPT IS NOT SENT: a note whose id the extension could
// not write to the run's state (here no directory to write it in) stays
// before the cursor and is asked for again, as after a failed send, so no
// restart can send it a second time; the stream is told once why no note
// arrives.
//
// Mutation: send whatever the save answered, and the note is sent; say
// nothing, and the warning is missing.
func TestACopilotNoteWhoseIDCannotBeKeptIsNotSent(t *testing.T) {
	route := newCopilotRoute(t)
	state := filepath.Join(t.TempDir(), "gone", "copilot-notes-state.json")
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url, State: state, Run: "launch-1"})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	route.next("GET notes", "poll as the main agent works").reply(http.StatusOK, copilotNote(1, "msg_a", "unkept"))
	if logged := p.expect("log"); logged.Message != copilotNotesUnkeptMessage || logged.Level != "warning" {
		t.Fatalf("logged %+v, want the stream told why no note is sent", logged)
	}
	again := route.next("GET notes", "ask again for the note it could not keep")
	if again.after != "0" {
		t.Fatalf("the extension asked after=%q, want 0: the note it could not keep is asked for again", again.after)
	}
	// A HOOK'S ANSWER COMES AFTER any send made above, on the same stream.
	p.hook("onPostToolUse", map[string]any{"toolName": "crewlet-echo"})
	if r := p.expect("hooked"); r.Name != "onPostToolUse" {
		t.Fatalf("hooked %+v", r)
	}
}

// A CAPPED RUN WHOSE COUNT CANNOT BE KEPT, OR READ BACK, IS STOPPED: a turn
// the extension could not write, or a state file it cannot read whole, would
// let a restart count from nothing, so the run is aborted under its own line
// rather than the cap's (collected as a failure, never as capped).
//
// Mutation: go on where the save failed, or read an unreadable file as
// nothing done; the run is not stopped.
func TestACopilotRunWhoseCountCannotBeKeptIsStopped(t *testing.T) {
	stopped := func(t *testing.T, p *copilotProbe, what string) {
		t.Helper()
		if logged := p.expect("log"); logged.Message != copilotUnkeptMessage || logged.Level != "warning" {
			t.Fatalf("%s: logged %+v, want the run stopped for a count it cannot keep", what, logged)
		}
		p.expect("abort")
	}
	t.Run("a turn it cannot write", func(t *testing.T) {
		state := filepath.Join(t.TempDir(), "gone", "copilot-notes-state.json")
		p := startCopilotProbe(t, copilotExtensionSettings{Cap: 3, State: state, Run: "launch-1"})
		p.expect("joined")
		p.expectArmed()
		p.event("assistant.turn_start", "", nil)
		stopped(t, p, "a turn it could not write")
	})
	t.Run("a file it cannot read", func(t *testing.T) {
		state := filepath.Join(t.TempDir(), "copilot-notes-state.json")
		if err := os.WriteFile(state, []byte(`{"run":"launch-1","turns":`), 0o600); err != nil {
			t.Fatal(err)
		}
		p := startCopilotProbe(t, copilotExtensionSettings{Cap: 3, State: state, Run: "launch-1"})
		p.expect("joined")
		p.expectArmed()
		stopped(t, p, "a file it could not read")
	})
}
