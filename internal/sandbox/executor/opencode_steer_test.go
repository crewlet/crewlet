package executor_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// probeScript drives the plugin under node: opencode_steer_probe.mjs, beside
// the plugin it drives.
const probeScript = "opencode_steer_probe.mjs"

// openCodeTrailingNoteHeld is whether OpenCode's plugin confirms a note once
// the request carrying it plain is sent, no reply after it: the plugin as
// WriteConfig writes it, run against a stand-in of OpenCode's plugin context.
func openCodeTrailingNoteHeld(t *testing.T) bool {
	node := nodeForNotes(t)
	_, box := openCodeBox(t, t.TempDir())
	cfgPath, err := executor.OpenCode{}.WriteConfig(t.Context(), box, sandbox.RunRequest{
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: "http://127.0.0.1:9/mcp/run-token/steer"},
	}, executor.Session{}, executor.PathsFor(box))
	if err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	route, pr := newNotesRoute(t), startProbe(t, node, filepath.Join(steerPluginOf(t, cfgPath).Package, "index.js"))
	pr.setup("a", route.url(), steerSession)
	pr.expect("setup")
	pr.event("a", "session.execution.started", steerSession, nil)
	note := noteNumbered(1)
	route.next("GET notes", "poll once the session's execution started").reply(http.StatusOK, notesBody(note))
	pr.expect("prompt-started")
	pr.expect("prompt")
	held := route.next("GET notes", "poll past the note it admitted")
	pr.sees("a", steerSession, userText("msg_brief", "Fix the flake."), plainNote(note))
	read := route.next("POST read", "confirm the note the request carries")
	read.reply(http.StatusNoContent, "")
	pr.event("a", "session.execution.succeeded", steerSession, nil)
	route.letGo(held, "the session's execution succeeded")
	return confirms(read.body, "note-1")
}

// nodeForNotes is the node the notes plugin is driven under, found through
// prereqtest.OnPath.
func nodeForNotes(t *testing.T) string {
	t.Helper()
	return prereqtest.OnPath(t, "node", "the OpenCode notes plugin's probe runs the plugin under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
}

// confirms reports whether body is a read naming ids alone and saying how long
// ago each was seen.
func confirms(body string, ids ...string) bool {
	var read struct {
		IDs  []string         `json:"ids"`
		Seen map[string]int64 `json:"seen_ago_ms"`
	}
	if json.Unmarshal([]byte(body), &read) != nil || !slices.Equal(read.IDs, ids) || len(read.Seen) != len(ids) {
		return false
	}
	return !slices.ContainsFunc(ids, func(id string) bool {
		ago, said := read.Seen[id]
		return !said || ago < 0 || ago > time.Hour.Milliseconds()
	})
}

// seenAgo is how many milliseconds ago body, a read, says id was seen.
func seenAgo(t *testing.T, body, id string) int64 {
	t.Helper()
	var read struct {
		Seen map[string]int64 `json:"seen_ago_ms"`
	}
	if err := json.Unmarshal([]byte(body), &read); err != nil {
		t.Fatalf("the read %s: %v", body, err)
	}
	return read.Seen[id]
}

// notesCall is one request the plugin made of the notes route, held until the
// case answers it or the plugin lets go of it.
type notesCall struct {
	// verb is the method and the route's last segment: `GET notes` or
	// `POST read`.
	verb  string
	after string
	body  string
	at    time.Time
	// gone is closed once the plugin has let go of the request.
	gone   <-chan struct{}
	answer chan<- notesAnswer
}

type notesAnswer struct {
	status int
	body   string
}

// reply answers the call.
func (c *notesCall) reply(status int, body string) { c.answer <- notesAnswer{status, body} }

// notesRoute is a stand-in of the bridge's notes route (internal/api/mcpbridge,
// SteerPattern): every request is handed to the case, which answers it.
type notesRoute struct {
	t     *testing.T
	srv   *httptest.Server
	calls chan *notesCall
}

func newNotesRoute(t *testing.T) *notesRoute {
	t.Helper()
	r := &notesRoute{t: t, calls: make(chan *notesCall, 64)}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		answer := make(chan notesAnswer, 1)
		r.calls <- &notesCall{
			verb: req.Method + " " + path.Base(req.URL.Path), after: req.URL.Query().Get("after"),
			body: string(body), at: time.Now(), gone: req.Context().Done(), answer: answer,
		}
		select {
		case a := <-answer:
			w.WriteHeader(a.status)
			_, _ = io.WriteString(w, a.body)
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// url is the route as a run's configuration hands it to the plugin.
func (r *notesRoute) url() string { return r.srv.URL + "/mcp/run-token/steer" }

// next is the plugin's next request, failing the case after ten seconds.
func (r *notesRoute) next(want, what string) *notesCall {
	r.t.Helper()
	select {
	case c := <-r.calls:
		if c.verb != want {
			r.t.Fatalf("waiting for the plugin to %s, it made %s (after=%q, body %q), want %s",
				what, c.verb, c.after, c.body, want)
		}
		return c
	case <-time.After(10 * time.Second):
		r.t.Fatalf("waited 10s for the plugin to %s", what)
		return nil
	}
}

// none fails the case if the plugin makes any request within d.
func (r *notesRoute) none(d time.Duration, why string) {
	r.t.Helper()
	select {
	case c := <-r.calls:
		r.t.Fatalf("%s, and the plugin made %s (after=%q, body %q)", why, c.verb, c.after, c.body)
	case <-time.After(d):
	}
}

// letGo waits for the plugin to let go of a request it made.
func (r *notesRoute) letGo(c *notesCall, why string) {
	r.t.Helper()
	select {
	case <-c.gone:
	case <-time.After(5 * time.Second):
		r.t.Fatalf("%s, and the plugin still holds its %s after 5s", why, c.verb)
	}
}

// probeReport is one line the probe printed.
type probeReport struct {
	Op      string         `json:"op"`
	Name    string         `json:"name"`
	Method  string         `json:"method"`
	URL     string         `json:"url"`
	Ms      float64        `json:"ms"`
	Cleanup bool           `json:"cleanup"`
	Count   int            `json:"count"`
	Input   map[string]any `json:"input"`
	OK      bool           `json:"ok"`
	Message string         `json:"message"`
}

// probe is the plugin running under node, driven over the probe's stdin.
type probe struct {
	t       *testing.T
	stdin   io.WriteCloser
	reports chan probeReport
	mu      sync.Mutex
	stderr  bytes.Buffer
}

func startProbe(t *testing.T, node, plugin string) *probe {
	t.Helper()
	script, err := filepath.Abs(probeScript)
	if err != nil {
		t.Fatal(err)
	}
	p := &probe{t: t, reports: make(chan probeReport, 256)}
	cmd := exec.Command(node, script, plugin) //nolint:gosec // the suite's own probe, of the plugin under test
	cmd.Env = append(os.Environ(), "NODE_NO_WARNINGS=1")
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = lockedWriter{&p.mu, &p.stderr}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the probe: %v", err)
	}
	go func() {
		defer close(p.reports)
		scan := bufio.NewScanner(stdout)
		// A REPORT CARRIES THE ADMISSION'S WHOLE TEXT, a note at OpenCode's
		// ceiling among them, escaped as JSON.
		scan.Buffer(make([]byte, 0, 64*1024), 8<<20)
		for scan.Scan() {
			var r probeReport
			if err := json.Unmarshal(scan.Bytes(), &r); err != nil {
				r = probeReport{Op: "error", Message: "an unreadable report: " + scan.Text()}
			}
			p.reports <- r
		}
	}()
	t.Cleanup(func() {
		_ = p.stdin.Close()
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	return p
}

// lockedWriter is a writer the probe's stderr copier and a failing case's read
// of it can share.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func (p *probe) stderrText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr.String()
}

func (p *probe) send(command map[string]any) {
	p.t.Helper()
	line, err := json.Marshal(command)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		p.t.Fatalf("writing to the probe: %v\n%s", err, p.stderrText())
	}
}

// setup sets a plugin up as name, against url and for session.
func (p *probe) setup(name, url, session string) {
	p.t.Helper()
	p.send(map[string]any{"op": "setup", "name": name, "url": url, "session": session})
}

// event hands plugin name one event of the server's about session.
func (p *probe) event(name, typ, session string, data map[string]any) {
	p.t.Helper()
	fields := map[string]any{"sessionID": session}
	for k, v := range data {
		fields[k] = v
	}
	p.send(map[string]any{"op": "event", "name": name, "event": map[string]any{"type": typ, "data": fields}})
}

// sees runs plugin name's "context" hooks on a model request of session
// carrying messages, as OpenCode runs them before sending it, and waits until
// they returned.
func (p *probe) sees(name, session string, messages ...map[string]any) {
	p.t.Helper()
	if messages == nil {
		messages = []map[string]any{}
	}
	p.send(map[string]any{"op": "hook", "name": name, "hook": "context",
		"input": map[string]any{"sessionID": session, "messages": messages}})
	if r := p.expect("hooked"); r.Count != 1 {
		p.t.Fatalf("the request ran %d context hooks, want the plugin's one", r.Count)
	}
}

// userText is a user message of a model request as OpenCode 2.3.2 hands its
// hooks one: its id and a single text part.
func userText(id, text string) map[string]any {
	return map[string]any{"id": id, "role": "user", "content": []map[string]any{{"type": "text", "text": text}}}
}

// plainNote is note as the message OpenCode made of its admission: under the
// id the note was admitted under, its words whole.
func plainNote(note mcpbridge.SteerNote) map[string]any { return userText(note.Inbox, note.Message) }

// expect is the probe's next report but a subscription's, which must be op.
func (p *probe) expect(op string) probeReport {
	p.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case r, ok := <-p.reports:
			switch {
			case !ok:
				p.t.Fatalf("the probe ended waiting for %s:\n%s", op, p.stderrText())
			case r.Op == "subscribed":
				continue
			case r.Op != op:
				p.t.Fatalf("the probe reported %s (%+v), want %s\n%s", r.Op, r, op, p.stderrText())
			}
			return r
		case <-deadline:
			p.t.Fatalf("waited 10s for the probe to report %s\n%s", op, p.stderrText())
		}
	}
}

// pollStarts is the instants, on the plugin's own clock, at which its next n
// polls of the notes route began — reported once [probe] was asked to watch
// fetches ({"op":"watch-fetches"}), skipping subscriptions.
func (p *probe) pollStarts(n int) []time.Duration {
	p.t.Helper()
	var out []time.Duration
	deadline := time.After(10 * time.Second)
	for len(out) < n {
		select {
		case r, ok := <-p.reports:
			switch {
			case !ok:
				p.t.Fatalf("the probe ended waiting for poll %d\n%s", len(out)+1, p.stderrText())
			case r.Op == "subscribed":
			case r.Op != "fetch":
				p.t.Fatalf("the probe reported %s (%+v), want the start of a poll\n%s", r.Op, r, p.stderrText())
			case r.Method == http.MethodGet && strings.Contains(r.URL, "/notes?"):
				out = append(out, time.Duration(r.Ms*float64(time.Millisecond)))
			}
		case <-deadline:
			p.t.Fatalf("waited 10s for the start of poll %d\n%s", len(out)+1, p.stderrText())
		}
	}
	return out
}

// quiet fails the case if the probe reports anything but a subscription
// within d.
func (p *probe) quiet(d time.Duration, why string) {
	p.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case r, ok := <-p.reports:
			if ok && r.Op == "subscribed" {
				continue
			}
			p.t.Fatalf("%s, and the probe reported %s (%+v)\n%s", why, r.Op, r, p.stderrText())
		case <-deadline:
			return
		}
	}
}

// noteNumbered is a note as the bridge's route answers it — the bridge's own
// type, so a field it renames is a field this stand-in renames too.
func noteNumbered(seq int) mcpbridge.SteerNote {
	id := "note-" + string(rune('0'+seq))
	return mcpbridge.SteerNote{Seq: seq, ID: id, Inbox: executor.InboxID(executor.OpenCodeName, "job-1", id),
		Message: "## A note from ada, sent while this turn was running\n\nnote " + id}
}

func notesBody(notes ...mcpbridge.SteerNote) string {
	if notes == nil {
		notes = []mcpbridge.SteerNote{}
	}
	raw, _ := json.Marshal(map[string]any{"notes": notes})
	return string(raw)
}

// wantAdmitted fails the case unless input is note admitted to session as the
// plugin must admit it: under its inbox id, as a steer, without resuming the
// session.
func wantAdmitted(t *testing.T, input map[string]any, session string, note mcpbridge.SteerNote) {
	t.Helper()
	wantAdmittedAs(t, input, session, note, note.Inbox)
}

// wantReadmitted is [wantAdmitted] for the note's one admission again, under
// its second id ([againOf]), once a compaction folded the first.
func wantReadmitted(t *testing.T, input map[string]any, session string, note mcpbridge.SteerNote) {
	t.Helper()
	wantAdmittedAs(t, input, session, note, againOf(note))
}

// againOf is the second id the engine grants note in job-1, the job every
// case's notes are served to.
func againOf(note mcpbridge.SteerNote) string {
	return executor.AgainID(executor.OpenCodeName, "job-1", note.ID)
}

func wantAdmittedAs(t *testing.T, input map[string]any, session string, note mcpbridge.SteerNote, id string) {
	t.Helper()
	want := map[string]any{"sessionID": session, "id": id, "text": note.Message,
		"delivery": "steer", "resume": false}
	if len(input) != len(want) {
		t.Errorf("the admission is %v, want exactly %v", input, want)
	}
	for k, v := range want {
		if input[k] != v {
			t.Errorf("the admission's %s = %#v, want %#v (whole: %v)", k, input[k], v, input)
		}
	}
}

const (
	steerSession = "ses_0123456789abcdef0123456789abcdef"
	otherSession = "ses_fedcba9876543210fedcba9876543210"
)

// THE PLUGIN ADMITS A PERSON'S NOTES INTO THE RUN'S SESSION AT ITS NEXT STEP,
// run as WriteConfig writes it into a real box, under node, against stand-ins
// of the bridge's notes route and of OpenCode's plugin context. Its setup
// resolves at once, it polls only while its own session executes, and it
// writes nothing under its own directory, which OpenCode reloads it on any
// change to; each subtest names one more invariant.
//
// Mutations, each red: admit with `resume: true`; open the gate at setup;
// advance the cursor on a failed admission; leave the gate open on
// `succeeded`; confirm on a delivery, another session's request, or twice;
// retry a 401 or a 404; drop the doubling, or its reset; await a poll in
// setup; write a file beside the plugin; cut a long note's text.
func pluginAdmitsNotesAtTheRunsNextStep(t *testing.T) {
	t.Parallel()
	node := nodeForNotes(t)

	// THE PLUGIN AS A RUN IS HANDED IT: written by WriteConfig into a real
	// box, its route named by a reference to a file holding it.
	_, box := openCodeBox(t, t.TempDir())
	p := executor.PathsFor(box)
	const configured = "http://127.0.0.1:9/mcp/run-token/steer"
	cfgPath, err := executor.OpenCode{}.WriteConfig(t.Context(), box, sandbox.RunRequest{
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: configured},
	}, executor.Session{}, p)
	if err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	plugin := steerPluginOf(t, cfgPath)
	if plugin.Package != p.OpenCodeSteerPlugin() {
		t.Fatalf("the configuration names the plugin at %q, want %q", plugin.Package, p.OpenCodeSteerPlugin())
	}
	if got := readReference(t, plugin.Options.URL); got != configured {
		t.Fatalf("the plugin's route reads as %q, want %q", got, configured)
	}
	entry := filepath.Join(plugin.Package, "index.js")
	before := snapshot(t, plugin.Package)
	t.Cleanup(func() {
		after := snapshot(t, plugin.Package)
		if len(after) != len(before) {
			t.Errorf("the plugin's directory changed while it ran:\nbefore %v\nafter  %v", keys(before), keys(after))
		}
		for name, was := range before {
			if after[name] != was {
				t.Errorf("%s in the plugin's directory changed while it ran", name)
			}
		}
	})

	t.Run("admits each note at its next step and confirms only what its model is sent plain", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("a", route.url(), steerSession)
		if r := pr.expect("setup"); r.Ms > 1000 || !r.Cleanup {
			t.Fatalf("setup took %.0f ms and returned a cleanup: %v, want it at once and with one", r.Ms, r.Cleanup)
		}
		route.none(300*time.Millisecond, "the session's execution has not started")
		pr.event("a", "session.execution.started", otherSession, nil)
		route.none(300*time.Millisecond, "only another session's execution started")

		pr.event("a", "session.execution.started", steerSession, nil)
		poll := route.next("GET notes", "poll once the session's execution started")
		if poll.after != "0" {
			t.Errorf("the first poll asks past %q, want 0", poll.after)
		}
		first := noteNumbered(1)
		poll.reply(http.StatusOK, notesBody(first))
		wantAdmitted(t, pr.expect("prompt-started").Input, steerSession, first)
		if !pr.expect("prompt").OK {
			t.Fatal("the stand-in refused an admission it was not told to")
		}
		held := route.next("GET notes", "poll past the note it admitted")
		if held.after != "1" {
			t.Errorf("the poll after an admitted note asks past %q, want 1", held.after)
		}

		// CONFIRMED ONLY ONCE ITS OWN SESSION'S MODEL IS SENT IT PLAIN, never on
		// its delivery alone: delivered, a compaction can still fold it.
		pr.event("a", "session.inbox.delivered", steerSession, map[string]any{"inboxID": first.Inbox})
		pr.sees("a", otherSession, plainNote(first))
		pr.sees("a", steerSession, userText("msg_brief", "Fix the flake."))
		route.none(300*time.Millisecond, "no model request of the plugin's session carried the note")
		pr.sees("a", steerSession, userText("msg_brief", "Fix the flake."), plainNote(first))
		read := route.next("POST read", "confirm the note its session's model is sent")
		if !confirms(read.body, "note-1") {
			t.Errorf("the confirmation reads %s, want the note's id", read.body)
		}
		// HOW LONG AGO IS COUNTED AFRESH ON EVERY TRY: a pause passed since the first,
		// so a plugin that always says none ago would date the note late by the wait.
		read.reply(http.StatusServiceUnavailable, "")
		again := route.next("POST read", "confirm the note again after the failed try")
		if first, second := seenAgo(t, read.body, "note-1"), seenAgo(t, again.body, "note-1"); second <= first {
			t.Errorf("the note was seen %d ms ago at the first try and %d at the next, want it longer ago", first, second)
		}
		again.reply(http.StatusNoContent, "")
		pr.sees("a", steerSession, userText("msg_brief", "Fix the flake."), plainNote(first))
		route.none(300*time.Millisecond, "the note was confirmed already")

		// THE EXECUTION SETTLES: the held poll is let go and nothing more is
		// asked, until OpenCode starts another execution.
		pr.event("a", "session.execution.succeeded", steerSession, nil)
		route.letGo(held, "the session's execution succeeded")
		route.none(1500*time.Millisecond, "the session's execution succeeded")
		pr.event("a", "session.execution.started", steerSession, nil)
		poll = route.next("GET notes", "poll again once OpenCode started another execution")
		if poll.after != "1" {
			t.Errorf("the poll of a later execution asks past %q, want 1", poll.after)
		}

		// A NOTE LEFT IN A BATCH WHEN THE EXECUTION SETTLES IS NOT ADMITTED.
		pr.send(map[string]any{"op": "hold-prompts", "name": "a"})
		second, third := noteNumbered(2), noteNumbered(3)
		poll.reply(http.StatusOK, notesBody(second, third))
		wantAdmitted(t, pr.expect("prompt-started").Input, steerSession, second)
		pr.event("a", "session.execution.succeeded", steerSession, nil)
		pr.send(map[string]any{"op": "release-prompts", "name": "a"})
		if !pr.expect("prompt").OK {
			t.Fatal("the stand-in refused an admission it was not told to")
		}
		pr.quiet(500*time.Millisecond, "the execution settled before the third note")
		route.none(time.Second, "the session's execution succeeded")
	})

	t.Run("admits a note at OpenCode's ceiling whole", func(t *testing.T) {
		t.Parallel()
		// THE CEILING THE RUNNER STATES, so a plugin that cut a note anywhere
		// below it is caught.
		ceiling, _ := executor.PollCeiling(executor.OpenCodeName)
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("a", route.url(), steerSession)
		pr.expect("setup")
		pr.event("a", "session.execution.started", steerSession, nil)
		long := noteNumbered(1)
		long.Message += "\n\n" + strings.Repeat("a", ceiling-executor.UTF16Len(long.Message)-2)
		route.next("GET notes", "poll once the session's execution started").reply(http.StatusOK, notesBody(long))
		input := pr.expect("prompt-started").Input
		wantAdmitted(t, input, steerSession, long)
		if text, _ := input["text"].(string); executor.UTF16Len(text) != ceiling {
			t.Errorf("the plugin admitted %d UTF-16 units of a %d-unit note", executor.UTF16Len(text), ceiling)
		}
		if !pr.expect("prompt").OK {
			t.Fatal("the stand-in refused an admission it was not told to")
		}
	})

	t.Run("moves its cursor past a note only once the note is admitted", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("a", route.url(), steerSession)
		pr.expect("setup")
		pr.send(map[string]any{"op": "fail-prompts", "name": "a", "count": 1})
		pr.event("a", "session.execution.started", steerSession, nil)
		first := noteNumbered(1)
		refused := route.next("GET notes", "poll once the session's execution started")
		refused.reply(http.StatusOK, notesBody(first))
		wantAdmitted(t, pr.expect("prompt-started").Input, steerSession, first)
		if pr.expect("prompt").OK {
			t.Fatal("the stand-in admitted what it was told to refuse")
		}
		again := route.next("GET notes", "ask again for the note it could not admit")
		if again.after != "0" {
			t.Errorf("after a failed admission the poll asks past %q, want 0 — the note not admitted", again.after)
		}
		if gap := again.at.Sub(refused.at); gap < 900*time.Millisecond {
			t.Errorf("asked again %s after a failed admission, want a pause of a second", gap)
		}
		again.reply(http.StatusOK, notesBody(first))
		wantAdmitted(t, pr.expect("prompt-started").Input, steerSession, first)
		if !pr.expect("prompt").OK {
			t.Fatal("the stand-in refused an admission it was not told to")
		}
		if past := route.next("GET notes", "poll past the admitted note"); past.after != "1" {
			t.Errorf("after the admission the poll asks past %q, want 1", past.after)
		}
	})

	t.Run("asks a failing route again after a pause that doubles and resets", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("a", route.url(), steerSession)
		pr.expect("setup")
		pr.event("a", "session.execution.started", steerSession, nil)
		var calls []*notesCall
		for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusOK,
			http.StatusServiceUnavailable} {
			c := route.next("GET notes", "poll")
			calls = append(calls, c)
			if status == http.StatusOK {
				// A SUCCESS THAT ADMITTED A NOTE, whose next poll is at once
				// — one that admitted nothing waits out the floor instead.
				c.reply(status, notesBody(noteNumbered(1)))
				continue
			}
			c.reply(status, `{"error":"try again"}`)
		}
		last := route.next("GET notes", "poll after the success's own failure")
		calls = append(calls, last)
		gap := func(i int) time.Duration { return calls[i+1].at.Sub(calls[i].at) }
		if g := gap(0); g < 900*time.Millisecond {
			t.Errorf("asked again %s after the first failure, want a second's pause", g)
		}
		if g := gap(1); g < 1800*time.Millisecond {
			t.Errorf("asked again %s after the second failure in a row, want the pause doubled to two seconds", g)
		}
		if g := gap(2); g > 900*time.Millisecond {
			t.Errorf("asked again %s after a poll that admitted a note, want at once", g)
		}
		if g := gap(3); g < 900*time.Millisecond || g > 3500*time.Millisecond {
			t.Errorf("asked again %s after a failure that followed a success, want the pause back at a second", g)
		}
	})

	t.Run("waits a second before polling again after an answer that admitted nothing", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.send(map[string]any{"op": "watch-fetches"})
		pr.setup("a", route.url(), steerSession)
		pr.expect("setup")
		pr.event("a", "session.execution.started", steerSession, nil)
		// AN EMPTY ANSWER AT ONCE, as a server that would not hold the poll
		// gives one — twice, so a floor that only spaced the first is red.
		first := route.next("GET notes", "poll")
		first.reply(http.StatusOK, notesBody())
		second := route.next("GET notes", "poll after an empty answer")
		second.reply(http.StatusOK, `{"notes":[]}`)
		third := route.next("GET notes", "poll after a second empty answer")
		// MEASURED WHERE THE FLOOR IS KEPT, poll start to poll start on the
		// plugin's own clock: the route's first arrival pays for the client's
		// setup and connection, so under load its first gap reads short by
		// more than the tolerance below.
		starts := pr.pollStarts(3)
		for i := range 2 {
			if gap := starts[i+1] - starts[i]; gap < 950*time.Millisecond {
				t.Errorf("poll %d began %s after an empty answer that arrived at once, want a second's floor",
					i+2, gap)
			}
		}
		// AND AN ANSWER THAT ARRIVED AFTER THE FLOOR IS ASKED AGAIN AT ONCE:
		// the long poll's own empty answer, after its hold.
		time.Sleep(1200 * time.Millisecond)
		answered := time.Now()
		third.reply(http.StatusOK, notesBody())
		if fourth := route.next("GET notes", "poll after a held empty answer"); fourth.at.Sub(answered) > 800*time.Millisecond {
			t.Errorf("a poll held past the floor was asked again %s after its answer, want at once",
				fourth.at.Sub(answered))
		}
	})

	t.Run("ends when the route refuses the run's token", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("a", route.url(), steerSession)
		pr.expect("setup")
		pr.event("a", "session.execution.started", steerSession, nil)
		route.next("GET notes", "poll").reply(http.StatusUnauthorized, `{"error":"invalid_token"}`)
		route.none(2500*time.Millisecond, "the route refused the run's token")
		pr.event("a", "session.execution.started", steerSession, nil)
		route.none(1500*time.Millisecond, "the route refused the run's token before this execution")
	})

	t.Run("ends when the run has no notes route", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("a", route.url(), steerSession)
		pr.expect("setup")
		pr.event("a", "session.execution.started", steerSession, nil)
		first := noteNumbered(1)
		route.next("GET notes", "poll").reply(http.StatusOK, notesBody(first))
		pr.expect("prompt-started")
		pr.expect("prompt")
		held := route.next("GET notes", "poll past the admitted note")
		pr.sees("a", steerSession, plainNote(first))
		route.next("POST read", "confirm the note sent plain").reply(http.StatusNotFound, `{"error":"not_found"}`)
		route.letGo(held, "the route answered that the run has no notes")
		route.none(2500*time.Millisecond, "the route answered that the run has no notes")
	})

	t.Run("ends everything at its cleanup", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("a", route.url(), steerSession)
		pr.expect("setup")
		pr.event("a", "session.execution.started", steerSession, nil)
		held := route.next("GET notes", "poll")
		pr.send(map[string]any{"op": "cleanup", "name": "a"})
		pr.expect("cleaned")
		route.letGo(held, "the plugin was cleaned up")
		pr.event("a", "session.execution.started", steerSession, nil)
		route.none(1500*time.Millisecond, "the plugin was cleaned up")
	})

	t.Run("polls nothing for a run wired to no notes", func(t *testing.T) {
		t.Parallel()
		route, pr := newNotesRoute(t), startProbe(t, node, entry)
		pr.setup("no-route", "", steerSession)
		if pr.expect("setup").Cleanup {
			t.Error("a plugin given no route returned a cleanup, as if it had started something")
		}
		pr.setup("no-session", route.url(), "")
		if pr.expect("setup").Cleanup {
			t.Error("a plugin given no session returned a cleanup, as if it had started something")
		}
		for _, name := range []string{"no-route", "no-session"} {
			pr.event(name, "session.execution.started", steerSession, nil)
			pr.event(name, "session.execution.started", "", nil)
		}
		route.none(time.Second, "the plugin was given nothing to poll")
	})
}

// routeInbox is a run's inbox as the real bridge serves it to the plugin: the
// notes it holds, answered past each poll's cursor, and every read the route
// handed it.
type routeInbox struct {
	mu    sync.Mutex
	notes []mcpbridge.SteerNote
	reads chan []string
	folds chan []string
	asks  chan []string
}

func (i *routeInbox) Take(context.Context, string, *sandbox.NoteCall) string { return "" }

func (i *routeInbox) Cancelled(context.Context, sandbox.NoteCall) {}

func (i *routeInbox) Wait(_ context.Context, after int) ([]mcpbridge.SteerNote, <-chan struct{}) {
	i.mu.Lock()
	defer i.mu.Unlock()
	var out []mcpbridge.SteerNote
	for _, n := range i.notes {
		if n.Seq > after {
			out = append(out, n)
		}
	}
	// NOTHING MORE ARRIVES: a poll past the last note is held to the
	// route's own hold.
	return out, make(chan struct{})
}

func (i *routeInbox) Due(context.Context) (bool, <-chan struct{}) { return false, make(chan struct{}) }

func (i *routeInbox) Read(_ context.Context, ids []string, _ map[string]time.Time) error {
	i.reads <- ids
	return nil
}

func (i *routeInbox) Folded(_ context.Context, ids []string) { i.folds <- ids }

// Again grants every note asked its second id in job-1.
func (i *routeInbox) Again(_ context.Context, ids []string) (map[string]string, []string, error) {
	i.asks <- ids
	granted := map[string]string{}
	for _, id := range ids {
		granted[id] = executor.AgainID(executor.OpenCodeName, "job-1", id)
	}
	return granted, nil, nil
}

func (i *routeInbox) Close() {}

// THE PLUGIN READS THE BRIDGE'S OWN NOTES ROUTE: run against a real bridge (its
// inbox a stand-in of the engine's), the route's answer, read and fold are
// crossed as a run's harness crosses them: the note's place, id, both its
// inbox ids and message, the cursor polled past, the ids confirmed and the ids
// given up. A field either side renamed would leave every OpenCode run
// admitting, confirming or giving up nothing with no error anywhere, since the
// plugin skips a note it cannot read.
//
// Mutation: rename `inbox`, `message` or `seq` on mcpbridge.SteerNote, `ids`
// on the route's read, the `again` answer's fields, or the `again` or
// `folded` verb, or the field the plugin reads for any of them, and this goes
// red.
func pluginReadsTheBridgesOwnNotesRoute(t *testing.T) {
	t.Parallel()
	node := nodeForNotes(t)
	entry := steerEntry(t)
	note := mcpbridge.SteerNote{Seq: 3, ID: "req-7", Inbox: executor.InboxID(executor.OpenCodeName, "job-1", "req-7"),
		Message: "## A note from ada, sent while this turn was running\n\nTarget the release branch."}
	folded := mcpbridge.SteerNote{Seq: 4, ID: "req-8", Inbox: executor.InboxID(executor.OpenCodeName, "job-1", "req-8"),
		Message: "## A note from ada, sent while this turn was running\n\nAnd tag it."}
	inbox := &routeInbox{notes: []mcpbridge.SteerNote{note, folded}, reads: make(chan []string, 4),
		folds: make(chan []string, 4), asks: make(chan []string, 4)}
	endpoint := probeBridge(t, inbox, &probeLedger{})

	pr := startProbe(t, node, entry)
	pr.setup("a", mcpbridge.SteerURL(endpoint), steerSession)
	pr.expect("setup")
	pr.event("a", "session.execution.started", steerSession, nil)
	for _, n := range []mcpbridge.SteerNote{note, folded} {
		wantAdmitted(t, pr.expect("prompt-started").Input, steerSession, n)
		if !pr.expect("prompt").OK {
			t.Fatal("the stand-in refused an admission it was not told to")
		}
	}
	pr.sees("a", steerSession, plainNote(note))
	// ONE BOUND FOR THE CASE'S TWO CROSSINGS, the read and the fold.
	deadline := time.After(10 * time.Second)
	select {
	case ids := <-inbox.reads:
		if len(ids) != 1 || ids[0] != note.ID {
			t.Errorf("the route handed the inbox the read %v, want the note's id %q", ids, note.ID)
		}
	case <-deadline:
		t.Fatalf("the plugin's confirmation never reached the run's inbox through the route\n%s",
			pr.stderrText())
	}
	// THE OTHER NOTE IS FOLDED TWICE: admitted again under the second id the
	// route granted it, then given up through the route's fold.
	pr.event("a", "session.inbox.delivered", steerSession, map[string]any{"inboxID": folded.Inbox})
	pr.event("a", "session.compaction.ended", steerSession, nil)
	wantReadmitted(t, pr.expect("prompt-started").Input, steerSession, folded)
	pr.expect("prompt")
	if asked := <-inbox.asks; len(asked) != 1 || asked[0] != folded.ID {
		t.Errorf("the route handed the inbox the ask %v, want the folded note's id %q", asked, folded.ID)
	}
	pr.event("a", "session.inbox.delivered", steerSession, map[string]any{"inboxID": againOf(folded)})
	pr.event("a", "session.compaction.ended", steerSession, nil)
	select {
	case ids := <-inbox.folds:
		if len(ids) != 1 || ids[0] != folded.ID {
			t.Errorf("the route handed the inbox the fold %v, want the note's id %q", ids, folded.ID)
		}
	case <-deadline:
		t.Fatalf("the plugin's fold never reached the run's inbox through the route\n%s", pr.stderrText())
	}
	// AND THE NEXT POLL ASKS PAST THE NOTES IT ADMITTED: nothing is admitted
	// twice, nor read.
	pr.quiet(1500*time.Millisecond, "every note was admitted already")
	if len(inbox.reads) != 0 {
		t.Errorf("the route handed the inbox another read: %v", <-inbox.reads)
	}
}

// steerEntry is the notes plugin as a run is handed it: written by WriteConfig
// into a real box, as index.js in the directory the configuration names.
func steerEntry(t *testing.T) string {
	t.Helper()
	_, box := openCodeBox(t, t.TempDir())
	p := executor.PathsFor(box)
	cfgPath, err := executor.OpenCode{}.WriteConfig(t.Context(), box, sandbox.RunRequest{
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: mcpbridge.SteerTool,
			URL: "http://127.0.0.1:9/mcp/run-token/steer"},
	}, executor.Session{}, p)
	if err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	return filepath.Join(steerPluginOf(t, cfgPath).Package, "index.js")
}

// openCodePlugin is a run configuration's plugin entry: a plugin it names, or
// the removal of one of OpenCode's own (`-<id>`), whose id Removes holds.
type openCodePlugin struct {
	Package string `json:"package"`
	Options struct {
		URL string `json:"url"`
	} `json:"options"`
	Removes string `json:"-"`
}

// UnmarshalJSON reads an entry of either shape, and refuses a string that
// removes nothing.
func (p *openCodePlugin) UnmarshalJSON(raw []byte) error {
	var removal string
	if json.Unmarshal(raw, &removal) == nil {
		id, ok := strings.CutPrefix(removal, "-")
		if !ok || id == "" {
			return fmt.Errorf("the plugin entry %q names no plugin of OpenCode's own to remove", removal)
		}
		p.Removes = id
		return nil
	}
	type entry openCodePlugin
	return json.Unmarshal(raw, (*entry)(p))
}

// runPlugins is plugins without the removals of OpenCode's own plugins, the
// four every run's configuration names ([Paths.OpenCodeSessionsPlugin] first,
// [Paths.OpenCodeCountPlugin], [Paths.OpenCodeOverPlugin], and
// [Paths.OpenCodeToolEnvPlugin] last) and the checkouts plugin a run on a box
// with the note helper names ([Paths.OpenCodeCheckoutsPlugin]), which their
// own cases hold (opencodesessions_test.go, opencode_config_test.go,
// opencodeover_test.go, toolenv_test.go, opencode_checkout_test.go).
func runPlugins(plugins []openCodePlugin) []openCodePlugin {
	return slices.DeleteFunc(slices.Clone(plugins), func(p openCodePlugin) bool {
		return p.Removes != "" || slices.Contains([]string{"opencode-sessions", "opencode-count", "opencode-over-plugin",
			"opencode-tool-env", "opencode-checkouts-plugin"}, path.Base(p.Package))
	})
}

// steerPluginOf is the one plugin the run's configuration at path names, but
// those every run's does ([runPlugins]).
func steerPluginOf(t *testing.T, path string) openCodePlugin {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the run's configuration, under the test's box
	if err != nil {
		t.Fatalf("read the configuration: %v", err)
	}
	var cfg struct {
		Plugins []openCodePlugin `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, raw)
	}
	plugins := runPlugins(cfg.Plugins)
	if len(plugins) != 1 {
		t.Fatalf("the configuration names %d plugins, want the notes plugin alone:\n%s", len(plugins), raw)
	}
	return plugins[0]
}

// readReference is what OpenCode reads a `{file:<path>}` reference as: the
// file's content, trimmed.
func readReference(t *testing.T, ref string) string {
	t.Helper()
	file, ok := referencedPath(ref)
	if !ok {
		t.Fatalf("%q is not a reference to a file", ref)
	}
	raw, err := os.ReadFile(file) //nolint:gosec // a value file under the test's box
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	return strings.TrimSpace(string(raw))
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
