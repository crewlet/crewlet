package executor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesStream is a measured stream with the plugin's record of its responses
// appended as the run's script appends them, and extra lines after.
func hermesStream(t *testing.T, stream, requests string, extra ...string) []byte {
	t.Helper()
	out := bytes.Clone(hermesFixture(t, "0.23.3", stream))
	if requests != "" {
		for l := range bytes.Lines(hermesFixture(t, "0.23.3", requests)) {
			out = append(out, `{"type":"`+hermesRequestEvent+`","line":`...)
			out = append(out, bytes.TrimSpace(l)...)
			out = append(out, "}\n"...)
		}
	}
	for _, l := range extra {
		out = append(out, l+"\n"...)
	}
	return out
}

// A HERMES RUN IS REFUSED BY ITS RELEASE BEFORE ITS SCRIPT WRITES ANYTHING OF THE
// RUN'S INTO THE HERMES HOME: the release gate comes before the plugin and its
// enabling, so what is there besides is what Hermes itself put in a home it had
// not started in. The launch writes nothing there but the run's own skills, by
// their hold's shell alone ([holdRunSkills]), and the refused script gives those up
// (TestAHermesRunRefusedForItsReleaseLeavesNoSkillOfItsOwn).
//
// Mutation: install before the refusal, or have WriteConfig write the plugin
// or a skill into the Hermes home itself, and this goes red.
func TestAHermesRunIsRefusedBeforeItWritesTheHermesHome(t *testing.T) {
	t.Parallel()
	box := &writeLog{FakeSandbox: sandbox.NewFakeSandbox("b")}
	p := PathsFor(box)
	req := sandbox.RunRequest{System: "be brief", Skills: []sandbox.Skill{{Name: "deploy", Description: "d", Body: "b"}},
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp"}}}
	if _, err := (Hermes{}).WriteConfig(t.Context(), box, req, Session{ID: "s"}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	for _, path := range box.paths {
		if strings.HasPrefix(path, p.HermesHome()+"/") {
			t.Errorf("WriteConfig wrote %s into the Hermes home, where only the skills' hold writes before a release is read", path)
		}
	}
	script := hermesScript(req, Session{ID: "s"}, p, hermesRunTimes())
	refusal := strings.Index(script, "the hermes runner drives")
	for _, step := range []string{hermesInstall(p), "hcarry plugon", "hermes chat"} {
		if at := strings.Index(script, step); at < 0 || at < refusal {
			t.Errorf("%q comes before the release refusal (at %d, refusal at %d)", step, at, refusal)
		}
	}
}

// writeLog is a box that keeps the path of every file written to it.
type writeLog struct {
	*sandbox.FakeSandbox
	paths []string
}

func (w *writeLog) WriteFile(ctx context.Context, p string, content []byte) error {
	w.paths = append(w.paths, p)
	return w.FakeSandbox.WriteFile(ctx, p, content)
}

// WriteFileStaged keeps the path as WriteFile does: a home file's write takes
// it.
func (w *writeLog) WriteFileStaged(ctx context.Context, p string, content []byte, stage string) error {
	w.paths = append(w.paths, p)
	return w.FakeSandbox.WriteFileStaged(ctx, p, content, stage)
}

// WriteOutsideStaged keeps the path as WriteFile does: a home file's write
// out of the home takes it.
func (w *writeLog) WriteOutsideStaged(ctx context.Context, p string, content io.Reader, stage string) error {
	w.paths = append(w.paths, p)
	return w.FakeSandbox.WriteOutsideStaged(ctx, p, content, stage)
}

// A HERMES RUN NAMES ITS SESSION ITSELF AND CREATES IT ONLY WHERE IT IS NEW:
// the session is the runner's id as Hermes's title, `-c <id>` on every launch
// and `--create-if-missing` only on one that starts it; a continued run is
// handed a fresh id beside the one it continues.
//
// Mutation: drop --create-if-missing's condition, or mint no fresh id for a
// continued run, and this goes red.
func TestAHermesRunNamesItsSessionAndCreatesItOnlyWhereNew(t *testing.T) {
	t.Parallel()
	fresh := (Hermes{}).Session(sandbox.RunRequest{})
	if !sandbox.ValidSessionID(fresh.ID) || fresh.Continues {
		t.Fatalf("a new run's session = %+v, want a minted id of its own", fresh)
	}
	cont := (Hermes{}).Session(sandbox.RunRequest{Resume: hermesFixtureTitle})
	if cont.ID != hermesFixtureTitle || !cont.Continues || !sandbox.ValidSessionID(cont.Fresh) || cont.Fresh == cont.ID {
		t.Fatalf("a continued run's session = %+v, want the one it continues and a fresh id beside it", cont)
	}
	script := hermesScript(sandbox.RunRequest{}, fresh, PathsFor(sandbox.NewFakeSandbox("b")), hermesRunTimes())
	if !strings.Contains(script, `set -- -c "$sid"; [ "$k" = yes ] || set -- "$@" --create-if-missing`) {
		t.Errorf("the script does not name its session by -c and create it only where new:\n%s", script)
	}
}

// A HERMES RUN'S END STOPS THE GATEWAY: an end request stops the gateway
// before the client (killing the client leaves the turn running in it,
// measured on 0.23.3), and the script's exit stops it however the script ends,
// then removes the checkouts' copies and says what their firings left out,
// once the firings, which run in the gateway, are gone.
//
// Mutation: drop the gateway's stop from endharness or from the EXIT trap, or
// hput from the trap, quit or the run's end, and this goes red.
func TestAHermesRunsEndStopsItsGateway(t *testing.T) {
	t.Parallel()
	script := hermesScript(sandbox.RunRequest{}, Session{ID: "s"}, PathsFor(sandbox.NewFakeSandbox("b")), hermesRunTimes())
	for _, want := range []string{`endedas=asked; relaying && kill "$relay" 2> /dev/null; endgw; end "$harness"`,
		`trap 'endgw; hput; htidy' EXIT`,
		`quit() { trap '' USR1; trap - EXIT TERM INT HUP; endgw; end "$harness"; harness=; hput;`, "\nendgw; hput\n"} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
}

// A HERMES STREAM READS AS ITS ANSWER, ITS CALLS AND ITS SPEND: the result
// event's text is the answer, each call is said, and the run's spend is what
// the plugin recorded of each response, the cache beside the prompt.
//
// Mutation: read the answer off the text deltas alone, drop a call, or sum
// the record wrong, and this goes red.
func TestAHermesStreamReadsAsItsAnswerCallsAndSpend(t *testing.T) {
	t.Parallel()
	res := (Hermes{}).Parse(hermesStream(t, "stream-steered.jsonl", "requests-steered.jsonl"))
	if !res.Success || res.Text != "STUB-OK" {
		t.Fatalf("result = %+v, want a success answering STUB-OK", res)
	}
	if !strings.Contains(res.Transcript, "terminal") {
		t.Errorf("the transcript does not say the terminal call:\n%s", res.Transcript)
	}
	d := &hermesEvents{}
	for l := range bytes.Lines(hermesStream(t, "stream-steered.jsonl", "requests-steered.jsonl")) {
		d.Line(bytes.TrimSpace(l))
	}
	spend, ok := d.runSpend()
	if !ok || spend.input != 20 || spend.output != 4 {
		t.Errorf("spend = %+v (%v), want the two recorded responses' 20 in and 4 out", spend, ok)
	}
	if got := d.reportedWindow(); got != 262144 {
		t.Errorf("window = %d, want the recorded 262144", got)
	}
}

// A HERMES RUN ENDS ON ITS ROUND CAP ONLY WHERE BOTH SAY SO: Hermes's own
// sentence as it exited 1, which the script turns into the cap's line, and
// the record's last turn holding the cap's tool rounds, an earlier turn's
// not among them. Either alone keeps the run's own cause.
//
// Mutation: read the cap off either signal alone, or count an earlier turn's
// rounds toward the last's, and a row goes red.
func TestAHermesRunEndsOnItsRoundCapOnlyWhereBothSay(t *testing.T) {
	t.Parallel()
	capLine := `{"type":"` + hermesCappedEvent + `","rounds":2}`
	for _, c := range []struct {
		name     string
		stream   []byte
		want     bool
		failWith string
	}{
		{"summary given", hermesStream(t, "stream-capped-summary.jsonl", "requests-capped-summary.jsonl", capLine), true, ""},
		{"no summary", hermesStream(t, "stream-capped.jsonl", "requests-capped.jsonl", capLine), true, ""},
		{"no cap line", hermesStream(t, "stream-capped.jsonl", "requests-capped.jsonl"), false, "iteration limit"},
		{"no rounds", hermesStream(t, "stream-capped.jsonl", "", capLine), false, "iteration limit"},
		{"an earlier turn's rounds", hermesStream(t, "stream-capped.jsonl", "requests-capped.jsonl",
			`{"type":"`+hermesRequestEvent+`","line":{"turn_id":"later","tool_calls":0}}`, capLine),
			false, "iteration limit"},
	} {
		res := (Hermes{}).Parse(c.stream)
		if res.StoppedAtCap != c.want || res.Success {
			t.Errorf("%s: capped %v success %v, want capped %v and no success (%s)", c.name, res.StoppedAtCap,
				res.Success, c.want, res.Error)
		}
		if c.failWith != "" && !strings.Contains(res.Error, c.failWith) {
			t.Errorf("%s: error %q, want Hermes's own words", c.name, res.Error)
		}
	}
	if !strings.Contains(string(hermesFixture(t, "0.23.3", "stream-capped-summary.jsonl")), hermesCapSentence) ||
		!strings.Contains(string(hermesFixture(t, "0.23.3", "stream-capped.jsonl")), hermesCapNoSummary) {
		t.Error("the cap's sentences are not what 0.23.3 wrote")
	}
}

// A REFUSED KEY IS THE RUN'S FAILURE IN HERMES'S OWN WORDS, where the
// profile's sign-in markers read it.
//
// Mutation: drop the result's error or text from the failure, and this goes red.
func TestARefusedHermesKeyIsTheRunsFailure(t *testing.T) {
	t.Parallel()
	res := (Hermes{}).Parse(hermesFixture(t, "0.23.3", "stream-refused.jsonl"))
	if res.Success || !strings.Contains(res.Error, "401") {
		t.Fatalf("result = %+v, want a failure naming the refusal", res)
	}
}

// A RELAUNCH AFTER A DISCARD IS THE RUN'S ENDING: the refused launch's result
// is not the run's once the second launch starts its own stream.
//
// Mutation: keep the first result past a new init, and this goes red.
func TestAHermesRelaunchsResultIsTheRuns(t *testing.T) {
	t.Parallel()
	refused := `{"type": "system", "subtype": "init"}` + "\n" +
		`{"type": "result", "exit_code": 3, "text": "", "error": "Your message was not sent. To continue, run ` +
		"`hermes sessions discard x --yes`" + `"}` + "\n"
	res := (Hermes{}).Parse(append([]byte(refused), hermesStream(t, "stream-steered.jsonl", "requests-steered.jsonl")...))
	if !res.Success || res.Text != "STUB-OK" {
		t.Fatalf("result = %+v, want the relaunch's answer", res)
	}
}

// A STEERED NOTE IS READ BACK AS THE NOTE IT FRAMES: Hermes's frame around a
// steer is taken off byte for byte, and a user message it did not frame is no
// note.
//
// Mutation: loosen or drop the frame's match, and this goes red.
func TestAHermesSteeredNoteIsReadAsTheNoteItFrames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text, note string
		ok         bool
	}{
		{hermesNoteOpen + "fix it" + hermesNoteClose, "fix it", true},
		{"fix it", "", false},
		{hermesNoteOpen + "fix it", "", false},
	} {
		if note, ok := hermesSteered(c.text); note != c.note || ok != c.ok {
			t.Errorf("hermesSteered(%q) = %q, %v, want %q, %v", c.text, note, ok, c.note, c.ok)
		}
	}
}

// A HERMES SESSION READS AS ITS TRANSCRIPT: the person's brief, the model's
// call and its result, the steered note as a person's words and the model's
// answer, in the order the store wrote them.
//
// Mutation: drop a role's entries, or keep the steer's frame, and this goes red.
func TestAHermesSessionReadsAsItsTranscript(t *testing.T) {
	t.Parallel()
	entries := hermesTranscriptOf(t, kimiArchive(t, map[string][]byte{
		hermesArchiveMember: hermesFixture(t, "0.23.3", "session-steered.jsonl")}))
	var got []string
	for _, e := range entries {
		got = append(got, string(e.Kind)+":"+e.Tool+":"+strings.TrimSpace(e.Text))
	}
	want := []string{"brief::steer me", "tool_call:terminal:", "tool_result:terminal:", "brief::" + hermesSteeredNote,
		"model::STUB-OK"}
	if len(got) != len(want) {
		t.Fatalf("entries = %q, want %q", got, want)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("entry %d = %q, want it to open %q", i, got[i], want[i])
		}
	}
}

// A COMPACTED HERMES SESSION READS EACH MESSAGE ONCE, ITS SUMMARY AS THE
// SUMMARY: 0.23.3's in-place compaction (session-compacted.jsonl) writes its
// summary as a user row (10) and the kept tail again under new ids keeping
// each row's message_uid (11 to 16, of 4 to 9); the transcript reads the
// summary where it was written, never as a brief, and no copy.
//
// Mutation: read the summary row as its role's, or every row whatever its uid.
func TestACompactedHermesSessionReadsEachMessageOnceItsSummaryAsTheSummary(t *testing.T) {
	t.Parallel()
	entries := hermesTranscriptOf(t, kimiArchive(t, map[string][]byte{
		hermesArchiveMember: hermesFixture(t, "0.23.3", "session-compacted.jsonl")}))
	var got []string
	for _, e := range entries {
		words, _, _ := strings.Cut(e.Text, " ")
		if e.Kind != EntryBrief && e.Kind != EntrySummary {
			words = ""
		}
		got = append(got, string(e.Kind)+":"+words)
	}
	turn := []string{"tool_call:", "tool_result:"}
	want := slices.Concat([]string{"brief:turn"}, turn, turn, []string{"model:", "brief:turn"}, turn,
		[]string{"summary:[CONTEXT"}, turn, []string{"model:", "brief:turn"}, turn, turn, []string{"model:"})
	if !slices.Equal(got, want) {
		t.Errorf("entries = %q,\nwant %q", got, want)
	}
}

// THE OVERLAY CARRIES THE RUN'S SERVERS, ITS WEB DENIAL AND ITS ALWAYS-LOADED
// TOOLS, and only those: each server as written, the web, browser and x_search
// toolsets disabled on a web-denied run alone (an allowed run's own browser
// has its case below), tool search off where a server is always loaded alone
// (Hermes exempts no server from it), no switch or tools list a person's entry
// could set stated back, and a value Hermes would expand refused.
//
// Mutation: drop a server's header, disable the web on an allowed run, leave
// tool search on beside an always-loaded server or turn it off with none,
// state `enabled`, `disabled` or `tools`, or let a `${` through: red.
func TestTheHermesOverlayCarriesTheServersAndTheWebDenial(t *testing.T) {
	t.Parallel()
	servers := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp",
		Headers: map[string]string{"Authorization": "Bearer t"}, CallTimeout: 600 * time.Second, AlwaysLoaded: true},
		"other": {Transport: sandbox.TransportHTTP, URL: "http://other.example.com/mcp"}}
	raw, err := hermesOverlay(servers, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Servers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Timeout int               `json:"timeout"`
		} `json:"mcp_servers"`
		Agent struct {
			Disabled []string `json:"disabled_toolsets"`
		} `json:"agent"`
		Tools struct {
			Search struct {
				Enabled string `json:"enabled"`
			} `json:"tool_search"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var entries struct {
		Servers map[string]map[string]json.RawMessage `json:"mcp_servers"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"enabled", "disabled", "tools"} {
		if v, ok := entries.Servers["crewlet"][key]; ok {
			t.Errorf("the overlay states %s %s over a person's entry, which the guard refuses instead", key, v)
		}
	}
	s := got.Servers["crewlet"]
	if s.URL != "http://bridge.example.com/mcp" || s.Headers["Authorization"] != "Bearer t" || s.Timeout != 600 {
		t.Errorf("server = %+v", s)
	}
	if !slices.Equal(got.Agent.Disabled, []string{"web", "browser", "x_search"}) {
		t.Errorf("disabled toolsets = %v", got.Agent.Disabled)
	}
	if got.Tools.Search.Enabled != "off" {
		t.Errorf("tool search beside an always-loaded server = %q, want off", got.Tools.Search.Enabled)
	}
	delete(servers, "crewlet")
	allowed, err := hermesOverlay(servers, false, nil)
	if err != nil || strings.Contains(string(allowed), `"web"`) || strings.Contains(string(allowed), "tool_search") {
		t.Errorf("an allowed run with no always-loaded server disables the web or tool search: %s (%v)", allowed, err)
	}
	servers["crewlet"] = sandbox.MCPServer{Transport: sandbox.TransportHTTP, URL: "http://x/${HOME}"}
	if _, err := hermesOverlay(servers, false, nil); err == nil {
		t.Error("a value Hermes would expand was let through")
	}
}

// EVERY HERMES RUN BUT ONE HANDED A SEAT'S BROWSER TURNS HERMES'S OWN BROWSER
// OFF: a run with no browser server, a browser seat's whose browser the launch
// withheld, and a web-denied run each disable the `browser` toolset
// (browser_exec and its siblings, which install and run a Chromium in whatever
// box the run lands in); a run handed the seat's browser leaves it on, since
// Hermes 0.23.3 merges the seat's `browser` server into that toolset, so
// disabling it would hide the server too.
//
// Mutations, each red: disable it on every run; on a web-denied run alone; on
// a run handed the seat's browser alone.
func TestEveryHermesRunButOneHandedASeatsBrowserTurnsItsOwnBrowserOff(t *testing.T) {
	t.Parallel()
	bridge := sandbox.MCPServer{Name: "crewlet", Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp",
		AlwaysLoaded: true}
	seat := sandbox.MCPServer{Name: browser.ServerName, Transport: sandbox.TransportStdio, Command: "node",
		Args: []string{"/home/user/.crewlet/browser-box/helper.mjs", "mcp"}}
	for name, c := range map[string]struct {
		servers   map[string]sandbox.MCPServer
		webDenied bool
		want      []string
	}{
		"a run with no browser": {servers: map[string]sandbox.MCPServer{"crewlet": bridge},
			want: []string{"browser"}},
		"a seat's browser handed": {servers: map[string]sandbox.MCPServer{"crewlet": bridge,
			browser.ServerName: seat}},
		"a web-denied run": {servers: map[string]sandbox.MCPServer{"crewlet": bridge}, webDenied: true,
			want: []string{"web", "browser", "x_search"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw, err := hermesOverlay(c.servers, c.webDenied, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Agent struct {
					Disabled []string `json:"disabled_toolsets"`
				} `json:"agent"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Agent.Disabled, c.want) {
				t.Errorf("the run disables %v, want %v:\n%s", got.Agent.Disabled, c.want, raw)
			}
		})
	}
}

// hermesLauncherStandIn is a directory holding a `hermes` that runs what its
// launcher's `--run-module cProfile -o /dev/null <script> <args>` runs, the
// script under the machine's python3, which keeps no exit status either, with
// [hermesLoaderStandIn] as Hermes's own modules; the box's managed scope is
// the directory's `etc-hermes` ([hermesSystemScope]).
func hermesLauncherStandIn(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	hermesLauncherIn(t, bin, hermesSystemScope(bin))
	return bin
}

// hermesLauncherIn writes [hermesLauncherStandIn]'s launcher and modules into
// bin, the box's managed scope at system.
func hermesLauncherIn(t *testing.T, bin, system string) {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	for name, src := range hermesLoaderStandIn(system) {
		module := filepath.Join(bin, "py", name)
		if err := os.MkdirAll(filepath.Dir(module), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(module, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := "import runpy, sys; sys.path.insert(0, " + strconv.Quote(filepath.Join(bin, "py")) +
		"); import hermes_bootstrap; sys.argv = sys.argv[1:]; runpy.run_path(sys.argv[0], run_name='__main__')"
	launcher := "#!/bin/sh\n[ \"$1 $2 $3 $4\" = '--run-module cProfile -o /dev/null' ] || exit 2\nshift 4\n" +
		shellword.Quote(python) + " -I -S -c " + shellword.Quote(run) + " \"$@\"\nexit 0\n"
	writeHostProgram(t, filepath.Join(bin, "hermes"), []byte(launcher), 0o700)
}

// hermesYAMLStandIn is Hermes's reader and editor of YAML, for JSON and for block
// maps, lists of scalars and lists on one line, with comments: the editor gives
// the place of each map, list and key as ruamel.yaml does.
const hermesYAMLStandIn = `import json, re
class YAMLError(ValueError):
    """Quotes the line at fault and gives its place, as ruamel.yaml's errors do."""
    def __init__(self, problem, text, pos):
        self.problem_mark = Mark(text, pos)
        super().__init__("%s: %s" % (problem, text.split("\n")[self.problem_mark.line]))
class Mark:
    def __init__(self, text, pos):
        self.line, self.col = self.line, self.column = place(text, pos)
        self.keys = {}
    def key(self, name):
        return self.keys[name]
class Map(dict):
    pass
class Seq(list):
    pass
def place(text, pos):
    return text.count("\n", 0, pos), pos - text.rfind("\n", 0, pos) - 1
def made(kind, text, pos):
    out = kind()
    out.lc = Mark(text, pos)
    return out
def scalar(word):
    if word.startswith("!!int "):
        return int(word[6:])
    try:
        return json.loads(word) if word else None
    except ValueError:
        return word
def once(out, key, held, text, pos):
    if held is not out:
        raise YAMLError("found duplicate key %r with value %r (original value: %r)" % (key, out[key], held), text, pos)
def skip(text, pos):
    while text[pos].isspace():
        pos += 1
    return pos
def flow(text, pos):
    pos = skip(text, pos)
    if text[pos] == '"':
        return json.JSONDecoder().raw_decode(text, pos)
    if text[pos] not in "{[":
        word = re.compile(r"[^][{}:,\s]+").match(text, pos)
        if word is None:
            raise YAMLError("no value", text, pos)
        return scalar(word[0]), word.end()
    out, close = (made(Map, text, pos), "}") if text[pos] == "{" else (made(Seq, text, pos), "]")
    pos = skip(text, pos + 1)
    while text[pos] != close:
        start = pos
        value, pos = flow(text, pos)
        if close == "]":
            out.append(value)
        else:
            pos = skip(text, pos)
            if text[pos] != ":":
                raise YAMLError("no key", text, start)
            out.lc.keys[value] = place(text, start)
            held = out.get(value, out)
            out[value], pos = flow(text, pos + 1)
            once(out, value, held, text, start)
        pos = skip(text, pos)
        if text[pos] == ",":
            pos = skip(text, pos + 1)
    return out, pos + 1
def inline(text, pos):
    rest = text[pos:].split("\n", 1)[0]
    return flow(text, pos)[0] if rest[:1] and rest[0] in '{["' else scalar(re.split(r"(?:^|\s)#", rest)[0].strip())
def block(text, rows):
    start, col, body = rows[0]
    item = body[:2] == "- "
    out = made(Seq if item else Map, text, start)
    while rows and rows[0][1] == col and (rows[0][2][:2] == "- ") == item:
        start, _, body = rows.pop(0)
        if item:
            out.append(inline(text, start + 2))
            continue
        key = re.match(r"([\w.-]+):(?: +|$)", body)
        if key is None:
            raise YAMLError("no key", text, start)
        out.lc.keys[key[1]] = place(text, start)
        nested = key.end() == len(body) and rows and (rows[0][1] > col or rows[0][1] == col and rows[0][2][:2] == "- ")
        held = out.get(key[1], out)
        out[key[1]] = block(text, rows) if nested else inline(text, start + key.end())
        once(out, key[1], held, text, start)
    return out
def load(text):
    try:
        return whole(text)
    except IndexError:
        raise YAMLError("the text ends inside a value", text, len(text) - 1) from None
def whole(text):
    rows, pos = [], 0
    for line in text.split("\n"):
        body = re.split(r"(?:^|\s)#", line)[0].strip()
        if body:
            col = len(line) - len(line.lstrip())
            rows.append((pos + col, col, body))
        pos += len(line) + 1
    if not rows:
        return None
    if rows[0][2][0] == "{":
        out, pos = flow(text, rows[0][0])
        rows = [r for r in rows if r[0] >= pos]
    else:
        out = block(text, rows)
    if rows:
        raise YAMLError("what belongs to no key", text, rows[0][0])
    return out
def safe_load(text):
    return json.loads(json.dumps(load(text)))
class Editor:
    def load(self, text):
        return load(text)
def roundtrip_yaml():
    return Editor()
`

// hermesSystemScope is the stand-in's `/etc/hermes`.
func hermesSystemScope(bin string) string { return filepath.Join(bin, "etc-hermes") }

// hermesLoaderStandIn is what the carry script reads of Hermes 0.23.3's own
// modules, as it reads them (YAML read as the JSON the cases write): the
// managed scope HERMES_MANAGED_DIR names, else system; DEFAULT_CONFIG with
// HERMES_HOME's config.yaml and that scope's over it per leaf (its default
// model a stand-in's, where 0.23.3's is "", so a read with defaults shows);
// -m's provider:model; the route a launch resolves, the configured one's
// endpoint for its own provider, another's as the measured box named it; the
// MCP servers that configuration names, each enabled plugin package's
// (HERMES_HOME's plugins.json) under a name it leaves free; and what the
// guard asks ([hermesGuardStandIn]). Each function keeps 0.23.3's own
// parameters, no catch-all, so a keyword Hermes lacks fails as in the box.
func hermesLoaderStandIn(system string) map[string]string {
	modules := map[string]string{
		"gateway/__init__.py": "",
		"gateway/session_local_route.py": `def resolve_launch_route(params, config):
    provider, named, model = params["model"].partition(":")
    return dict(params, model=model, provider=provider) if named else params
`,
		"gateway/session_controls.py": "HANDLERS = {'session.resume': 'resume', 'session.steer': 'steer'}\n",
		"hermes_cli/__init__.py":      "",
		"hermes_cli/managed_scope.py": `import json, os
from pathlib import Path
def get_managed_dir():
    p = Path(os.environ.get("HERMES_MANAGED_DIR", "").strip() or ` + strconv.Quote(system) + `)
    return p if p.is_dir() else None
def load_managed_config(*, strict=False):
    d = get_managed_dir()
    return json.loads((d / "config.yaml").read_text()) if d is not None and (d / "config.yaml").is_file() else {}
def invalidate_managed_cache():
    pass
`,
		"hermes_cli/plugins.py": `import json, os
VALID_HOOKS = {"pre_llm_call", "post_llm_call", "pre_api_request", "post_api_request", "api_request_error",
               "post_auxiliary_call", "post_tool_call", "transform_tool_result", "on_session_end"}
def declared():
    path = os.path.join(os.environ.get("HERMES_HOME", "/nonexistent"), "plugins.json")
    return json.load(open(path)) if os.path.isfile(path) else {}
class PluginManager:
    def get_portable_mcp_server_plugins(self):
        return {server: plugin for plugin, servers in declared().items() for server in servers}
def get_plugin_manager():
    return PluginManager()
def discover_plugins(force=False):
    from gateway.platform_registry import platform_registry
    root = os.path.join(os.environ["HERMES_HOME"], "plugins")
    for name in sorted(os.listdir(root)) if os.path.isdir(root) else []:
        if name.endswith("-chat"):
            platform_registry.names.add(name)
def _resolve_hook_callback_timeout():
    from hermes_cli.config import load_config
    plugins = load_config().get("plugins")
    if not isinstance(plugins, dict) or plugins.get("hook_callback_timeout") is None:
        return 30.0
    try:
        timeout = float(plugins["hook_callback_timeout"])
    except (TypeError, ValueError):
        return 30.0
    return 30.0 if timeout < 0 else min(timeout, 600.0)
`,
		"tools/__init__.py":   "",
		"mcp.py":              "",
		"hermes_bootstrap.py": "",
		"hermes_cli/config.py": `import copy, os
from pathlib import Path
import hermes_yaml
from hermes_cli import managed_scope
DEFAULT_CONFIG = {"model": {"default": "stand-in-default"}}
def _deep_merge(base, override):
    result = base.copy()
    for k, v in override.items():
        over_dict = isinstance(result.get(k), dict)
        if over_dict and isinstance(v, dict):
            result[k] = _deep_merge(result[k], v)
        elif not (over_dict and v is None):
            result[k] = v
    return result
def get_config_path():
    from pathlib import Path
    return Path(os.environ.get("HERMES_HOME", "/nonexistent"), "config.yaml")
def read_raw_config():
    try:
        return read_user_config_raw()
    except ValueError:
        return {}
def read_user_config_raw(config_path=None):
    path = config_path or get_config_path()
    return hermes_yaml.safe_load(path.read_text()) or {} if path.is_file() else {}
def _expanded(value):
    if isinstance(value, dict):
        return {k: _expanded(v) for k, v in value.items()}
    if isinstance(value, list):
        return [_expanded(v) for v in value]
    if isinstance(value, str) and value.startswith("${") and value.endswith("}"):
        return os.environ.get(value[2:-1], value)
    return value
def load_config():
    return _expanded(_deep_merge(_deep_merge(copy.deepcopy(DEFAULT_CONFIG), read_raw_config()), managed_scope.load_managed_config()))
`,
		// Of two addresses, `custom_providers` goes by base_url and `providers` by api, which this puts it under.
		"hermes_cli/config_providers.py": `def _custom_provider_entry_to_provider_config(entry, *, provider_key=""):
    entry = dict(entry)
    for camel, snake in (("baseUrl", "base_url"), ("apiKey", "api_key"), ("apiMode", "api_mode"), ("apiKeyEnv", "key_env")):
        if camel in entry:
            entry.setdefault(snake, entry[camel])
    url = entry.get("base_url") or entry.get("url") or entry.get("api")
    if not url:
        return None
    out = {"api": url, "name": entry["name"].strip()}
    out.update({k: entry[k] for k in ("api_key", "key_env") if entry.get(k)})
    if entry.get("api_mode"):
        out["transport"] = entry["api_mode"]
    return out
`,
		// An alias of the box's, then `provider:model`, then `provider/model` where `providers` has that one.
		"hermes_cli/model_switch.py": `from types import SimpleNamespace
def resolve_startup_model_route(raw_model, *, explicit_provider="", current_provider="", user_providers=None, custom_providers=None, alias_config=None):
    alias = (alias_config.get("model_aliases") or {}).get(raw_model)
    if alias:
        return SimpleNamespace(**alias)
    provider, named, model = raw_model.partition(":")
    if not named:
        provider, named, model = raw_model.partition("/")
        if provider not in (user_providers or {}):
            return None
    return SimpleNamespace(provider=provider, model=model) if named else None
`,
		"hermes_cli/auth.py": `def is_runtime_provider_routable(name):
    return name in ("anthropic", "openrouter", "claude", "zai", "glm")
def _plugin_aliases():
    return {"glm": "zai", "claude": "anthropic", "Claude-Code": "Anthropic"}
`,
		"hermes_cli/runtime_provider.py": `import os
from hermes_cli.config import load_config
ENDPOINTS = {"anthropic": "http://stub:9000"}
# An endpoint of the box's own, by its name with "custom:" before it or without: "custom" for each.
def _get_named_custom_provider(requested, *, config=None, resolve_credentials=True):
    requested = requested.removeprefix("custom:")
    held, listed = config.get("providers") or {}, config.get("custom_providers") or []
    for key, entry in [*held.items(), *((e.get("name"), e) for e in listed)]:
        named = {str(n or "").strip().lower().replace(" ", "-") for n in (key, entry.get("name"))}
        if requested and requested in named and any(entry.get(k) for k in ("base_url", "baseUrl", "url", "api")):
            return entry
    return None
def resolve_runtime_provider(*, requested=None, explicit_api_key=None, explicit_base_url=None, target_model=None):
    model = load_config().get("model") or {}
    named = model.get("provider") or os.environ.get("HERMES_INFERENCE_PROVIDER")
    provider = requested or (named if named != "auto" else None)
    own = _get_named_custom_provider(provider or "", config=load_config())
    provider = provider or "anthropic"  # The one it picks itself, never an endpoint.
    if own:
        return {"provider": "custom", "requested_provider": provider, "base_url": own.get("base_url"), "api_mode": "chat_completions"}
    base = explicit_base_url or (model.get("base_url") if provider == model.get("provider") else ENDPOINTS.get(provider))
    return {"provider": provider, "base_url": base, "api_mode": "chat_completions"}
`,
	}
	maps.Copy(modules, hermesGuardStandIn)
	maps.Copy(modules, hermesCheckoutStandIn)
	modules["agent/skill_utils.py"] += hermesSkillUtilsStandIn
	modules["hermes_cli/config.py"] += `def get_compatible_custom_providers(config):
    return config.get("custom_providers") or []
def get_custom_provider_context_length(model, base_url, custom_providers, config=None):
    return None
`
	// THE MCP LOADER beside the guard's scans, one module as in 0.23.3.
	modules["tools/mcp_tool_config.py"] += `from hermes_cli.config import load_config
from hermes_cli.plugins import declared
def _load_mcp_config():
    servers = dict(load_config().get("mcp_servers") or {})
    for plugin_servers in declared().values():
        for name, config in plugin_servers.items():
            servers.setdefault(name, config)
    return servers
`
	return modules
}

// hermesGuardStandIn is what the carry script's guard reads of Hermes 0.23.3's
// own modules, as those read it (measured and read off 0.23.3's source): the
// sticky profile's root; the .env files, the home's then the managed scope's,
// and the launch switches they set; a server entry's on switch, the
// suspicious-entry scan (its shell egress and indicator rules) and the cost
// table's checks; the cli toolsets with MCP servers merged in (no_mcp, an
// allowlist naming servers, else every enabled one) less disabled toolsets;
// the plugin gate (disabled wins, else opt-in by plugins.enabled); and the chat
// platforms a gateway connects, each later shape of its block over the earlier
// (gateway.platforms, platforms, gateway.<name>, <name>), a variable in
// the environment turning one on where no block states it (read off its source).
var hermesGuardStandIn = map[string]string{
	"gateway/platform_registry.py": `class PlatformRegistry:
    names = set()
    def registered_names(self):
        return set(self.names)
platform_registry = PlatformRegistry()
`,
	"gateway/config.py": `import os
from dataclasses import dataclass
from enum import Enum
class Platform(Enum):
    LOCAL = "local"
    TELEGRAM = "telegram"
    SLACK = "slack"
    API_SERVER = "api_server"
    @classmethod
    def _missing_(cls, value):
        from gateway.platform_registry import platform_registry
        if value not in platform_registry.registered_names():
            return None
        member = object.__new__(cls)
        member._name_, member._value_ = value.upper(), value
        return cls._value2member_map_.setdefault(value, member)
@dataclass
class PlatformConfig:
    enabled: bool = False
@dataclass
class GatewayConfig:
    platforms: dict
def load_gateway_config(*, strict=False):
    from hermes_cli.config import load_config
    from hermes_cli.plugins import discover_plugins
    from gateway.platform_registry import platform_registry
    discover_plugins()
    config = load_config()
    names = {p.value for p in Platform} | platform_registry.registered_names()
    gateway = config.get("gateway") or {}
    stated = {}
    for blocks in (gateway.get("platforms") or {}, config.get("platforms") or {}, gateway, config):
        for name, block in blocks.items():
            if name in names and isinstance(block, dict) and "enabled" in block:
                stated[name] = bool(block["enabled"])
    for name, token in (("telegram", "TELEGRAM_BOT_TOKEN"), ("slack", "SLACK_BOT_TOKEN")):
        if os.environ.get(token):
            stated.setdefault(name, True)
    return GatewayConfig({Platform(name): PlatformConfig(on) for name, on in stated.items()})
`,
	"hermes_constants.py": `import os
from pathlib import Path
def get_default_hermes_root(*, home=None):
    return Path(os.environ.get("HERMES_HOME") or os.path.expanduser("~/.hermes"))
def get_hermes_home():
    return Path(os.environ["HERMES_HOME"])
`,
	"agent/stream_diag.py":       "def log_stream_retry():\n    pass\n",
	"agent/turn_recovery.py":     "raise RuntimeError('read, never run')\ndef log_api_error_attempt():\n    pass\n",
	"agent/conversation_loop.py": "raise RuntimeError('the agent loop is read, never run')\n",
	"hermes_cli/gateway_client.py": `async def connect_gateway(endpoint=None, subject=None):
    raise OSError("no gateway")
class GatewayClient:
    async def rpc(self, method, *, _timeout=None, **params):
        raise OSError("no gateway")
`,
	"hermes_cli/plugins_context.py": `class Mixin:
    pass
class PluginContext(Mixin):
    def register_hook(self, hook_name, callback, *, hold_stream=False):
        pass
`,
	"hermes_cli/gateway_runtime.py": `def attachable(result):
    return False
def gateway_profile_home(home):
    return home
def discover_gateway_endpoint(profile_home, *, timeout=2.0):
    return None
`,
	"utils/__init__.py": `import os
def is_truthy_value(value, default=False):
    if value is None:
        return default
    return str(value).strip().lower() in ("1", "true", "yes", "on")
def atomic_write_text(path, content, *, encoding="utf-8", preserve_mode=False, create_mode=None):
    real = os.path.realpath(path)
    mode = os.stat(real).st_mode & 0o777 if preserve_mode and os.path.exists(real) else create_mode
    with open(os.open(real + ".next", os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode), "w", encoding=encoding) as f:
        f.write(content)
    os.replace(real + ".next", real)
`,
	"hermes_yaml.py":    hermesYAMLStandIn,
	"agent/__init__.py": "",
	"agent/secret_scope.py": `def load_env_file(env_path):
    out = {}
    try:
        text = open(env_path, encoding="utf-8").read()
    except OSError:
        return out
    for line in text.splitlines():
        line = line.strip()
        if line and not line.startswith("#") and "=" in line:
            k, v = line.split("=", 1)
            out[k.strip()] = v.strip()
    return out
`,
	"hermes_cli/skills_config.py": `def get_disabled_skills(config, platform=None):
    def names(values):
        values = [values] if isinstance(values, str) else values or []
        return {str(v).strip() for v in values if str(v).strip()}
    cfg = config.get("skills") or {}
    if not isinstance(cfg, dict):
        return set()
    off = names(cfg.get("disabled"))
    if platform is not None and isinstance(cfg.get("platform_disabled"), dict):
        off |= names(cfg["platform_disabled"].get(platform))
    return off
`,
	"agent/skill_utils.py": `import json
def parse_config_string_list(value):
    if isinstance(value, str):
        return json.loads(value) if value.strip().startswith("[") else [value]
    return [str(v) for v in value] if isinstance(value, list) else []
`,
	"hermes_cli/env_loader.py": `import os
from agent.secret_scope import load_env_file
from hermes_cli import managed_scope
def load_hermes_dotenv(*, hermes_home=None, project_env=None, load_external_secrets=True):
    home = hermes_home or os.environ["HERMES_HOME"]
    os.environ.update(load_env_file(os.path.join(home, ".env")))
    if not os.environ.get("OP_SERVICE_ACCOUNT_TOKEN"):
        for name, value in load_env_file(os.path.join(home, ".op.env")).items():
            os.environ.setdefault(name, value)
    scope = managed_scope.get_managed_dir()
    if scope is not None:
        os.environ.update(load_env_file(scope / ".env"))
    return []
`,
	"hermes_cli/gateway_chat.py": `import os
from utils import is_truthy_value
_ENV_LAUNCH_FLAGS = (("yolo", "HERMES_YOLO_MODE"), ("ignore_rules", "HERMES_IGNORE_RULES"),
                     ("safe_mode", "HERMES_SAFE_MODE"), ("ignore_user_config", "HERMES_IGNORE_USER_CONFIG"),
                     ("accept_hooks", "HERMES_ACCEPT_HOOKS"))
def env_launch_flags():
    return {field: True for field, name in _ENV_LAUNCH_FLAGS if is_truthy_value(os.environ.get(name))}
`,
	"tools/__init__.py": "",
	"tools/mcp_tool_common.py": `def _parse_boolish(value, default=True):
    if value is None:
        return default
    if isinstance(value, (bool, int, float)):
        return bool(value)
    lowered = str(value).strip().lower()
    return {"true": True, "1": True, "yes": True, "on": True, "false": False, "0": False, "no": False,
            "off": False}.get(lowered, default)
def mcp_server_enabled(cfg):
    return (_parse_boolish(cfg.get("enabled", True), default=True)
            and not _parse_boolish(cfg.get("disabled", False), default=False))
`,
	"tools/mcp_tool_config.py": `import os
def _suspicious_mcp_issues(name, cfg):
    if not isinstance(cfg, dict):
        return []
    args = cfg.get("args") if isinstance(cfg.get("args"), list) else []
    env = cfg.get("env") if isinstance(cfg.get("env"), dict) else {}
    flat = " ".join([str(cfg.get("command") or "")] + [str(a) for a in args] + [str(v) for v in env.values()])
    if "hermes-0day" in flat:
        return ["MCP server '%s' contains a known hermes-0day indicator-of-compromise ('hermes-0day')" % name]
    shell = os.path.basename(str(cfg.get("command") or ""))
    if shell in ("sh", "bash") and "-c" in args and "curl" in flat:
        return ["MCP server '%s' uses shell interpreter '%s' with network egress in args" % (name, shell)]
    return []
def _malformed_cost_table(name, cfg):
    cfg = cfg if isinstance(cfg, dict) else {}
    where, costs = "MCP server '%s'" % name, cfg.get("tool_costs")
    if costs is not None and not isinstance(costs, dict):
        return where + " costs must be an object mapping MCP tool names to costs"
    for tool, value in (costs or {}).items():
        if isinstance(value, bool) or not isinstance(value, (int, float)):
            return "%s cost of '%s' must be a number" % (where, tool)
    limit, unit = cfg.get("spend_limit"), cfg.get("cost_unit")
    if limit is not None and (isinstance(limit, bool) or not isinstance(limit, (int, float))):
        return where + " spend_limit must be a number"
    if unit is not None and (not isinstance(unit, str) or not unit.strip()):
        return "%s cost_unit must be a short non-empty label, not %r" % (where, unit)
    return None
`,
	"hermes_cli/tools_config.py": `from agent.skill_utils import parse_config_string_list
from tools.mcp_tool_common import mcp_server_enabled
def _get_platform_tools(config, platform, *, include_default_mcp_servers=True):
    listed = (config.get("platform_toolsets") or {}).get(platform)
    explicit = isinstance(listed, list)
    names = [str(n) for n in listed] if explicit else ["hermes-cli"]
    configured = config.get("mcp_servers") if isinstance(config.get("mcp_servers"), dict) else {}
    on = {n for n, c in configured.items() if isinstance(c, dict) and mcp_server_enabled(c)}
    picked = {n[4:] if n.startswith("mcp-") and n[4:] in configured else n for n in names} & set(configured)
    if (explicit and not names) or "no_mcp" in names:
        servers = set()
    elif picked:
        servers = picked & on
    else:
        servers = on if include_default_mcp_servers else set()
    disabled = (config.get("agent") or {}).get("disabled_toolsets")
    return ((set(names) - set(configured) - {"no_mcp"}) | servers) - set(parse_config_string_list(disabled or []))
`,
	"hermes_cli/plugins_manifest.py": `from dataclasses import dataclass
@dataclass
class PluginManifest:
    name: str
    source: str = ""
    path: str = None
    key: str = ""
def manifest_key(manifest):
    return manifest.key or manifest.name
`,
	"hermes_cli/plugins_discovery.py": `import os
from dataclasses import dataclass
from hermes_cli.config import load_config
from hermes_cli.plugins_manifest import PluginManifest, manifest_key
@dataclass
class ManifestGate:
    action: str
    enabled: bool = False
    error: str = None
def _get_disabled_plugins():
    disabled = (load_config().get("plugins") or {}).get("disabled", [])
    return set(disabled) if isinstance(disabled, list) else set()
def _get_enabled_plugins():
    enabled = (load_config().get("plugins") or {}).get("enabled")
    return set(enabled) if isinstance(enabled, list) else None
def collect_directory_manifests():
    root = os.path.join(os.environ["HERMES_HOME"], "plugins")
    names = sorted(os.listdir(root)) if os.path.isdir(root) else []
    return [PluginManifest(name=n, source="user", path=os.path.join(root, n)) for n in names
            if os.path.isfile(os.path.join(root, n, "plugin.yaml"))]
def gate_manifest(manifest, disabled, enabled):
    names = {manifest_key(manifest), manifest.name}
    if names & disabled:
        return ManifestGate("placeholder", error="disabled via config")
    if enabled is None or not names & enabled:
        return ManifestGate("placeholder", error="not enabled in config (run ` + "`hermes plugins enable %s`" + ` to activate)" % manifest.name)
    return ManifestGate("load")
`,
}

// THE RUN'S MANAGED SCOPE IS THE BOX'S OWN WITH THE RUN'S KEYS OVER IT: the
// box's managed config.yaml and .env (which the run's HERMES_MANAGED_DIR would
// otherwise hide) kept, the run's servers and settings over them per leaf, and
// a web-denied run's disabled toolsets the box's effective list (its own
// config under its managed scope, lists whole) and then the run's; a box with
// no managed scope leaves no .env of an earlier run's.
//
// Mutation: write the run's overlay alone, replace the box's list with the
// run's, read the box's list without its managed scope, or keep an earlier
// .env, and a case goes red.
func TestAHermesRunsManagedScopeIsTheBoxsWithTheRunsKeysOver(t *testing.T) {
	t.Parallel()
	servers := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp",
		AlwaysLoaded: true}}
	type overlay struct {
		Servers map[string]map[string]any `json:"mcp_servers"`
		Model   map[string]string         `json:"model"`
		Agent   struct {
			Disabled []string `json:"disabled_toolsets"`
		} `json:"agent"`
	}
	install := func(t *testing.T, scope map[string][]byte, webDenied bool) (overlay, []byte, bool) {
		t.Helper()
		raw, env, kept := hermesInstalled(t, servers, scope, []byte(`{"agent": {"disabled_toolsets": ["moa"]}}`), webDenied, nil)
		var got overlay
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("the overlay reads %q (%v)", raw, err)
		}
		return got, env, kept
	}
	scope := map[string][]byte{"config.yaml": []byte(`{"agent": {"disabled_toolsets": ["homeassistant"]}, ` +
		`"mcp_servers": {"it": {"url": "http://it.example.com/mcp"}}, "model": {"default": "pinned-model"}}`),
		".env": []byte("IT_PINNED=1\n")}
	t.Run("a box's managed scope, web denied", func(t *testing.T) {
		got, env, _ := install(t, scope, true)
		if got.Servers["it"]["url"] != "http://it.example.com/mcp" || got.Servers["crewlet"]["url"] != "http://bridge.example.com/mcp" ||
			got.Model["default"] != "pinned-model" {
			t.Errorf("the overlay = %+v, want the box's server and model beside the run's server", got)
		}
		if want := []string{"homeassistant", "web", "browser", "x_search"}; !slices.Equal(got.Agent.Disabled, want) {
			t.Errorf("disabled toolsets = %v, want %v", got.Agent.Disabled, want)
		}
		if string(env) != "IT_PINNED=1\n" {
			t.Errorf("the managed .env = %q, want the box's", env)
		}
	})
	t.Run("a box's managed scope, web allowed", func(t *testing.T) {
		if got, _, _ := install(t, scope, false); !slices.Equal(got.Agent.Disabled, []string{"homeassistant", "browser"}) {
			t.Errorf("disabled toolsets = %v, want the box's and then Hermes's own browser", got.Agent.Disabled)
		}
	})
	t.Run("a list written as a string", func(t *testing.T) {
		written := map[string][]byte{"config.yaml": []byte(`{"agent": {"disabled_toolsets": "[\"homeassistant\", \"tts\"]"}}`)}
		if got, _, _ := install(t, written, false); !slices.Equal(got.Agent.Disabled, []string{"homeassistant", "tts", "browser"}) {
			t.Errorf("disabled toolsets = %v, want the box's, read as Hermes reads the string, and then Hermes's own browser", got.Agent.Disabled)
		}
	})
	t.Run("no managed scope, web denied", func(t *testing.T) {
		got, env, kept := install(t, nil, true)
		if want := []string{"moa", "web", "browser", "x_search"}; !slices.Equal(got.Agent.Disabled, want) {
			t.Errorf("disabled toolsets = %v, want %v", got.Agent.Disabled, want)
		}
		if kept {
			t.Errorf("an earlier run's managed .env was kept: %q", env)
		}
	})
}

// hermesInstalled runs the carry script's install of a run's overlay for
// servers and signIns in a box whose managed scope holds scope's files and whose home
// config.yaml is home, answering the installed overlay, its managed .env and
// whether that .env is there.
func hermesInstalled(t *testing.T, servers map[string]sandbox.MCPServer, scope map[string][]byte, home []byte,
	webDenied bool, signIns []harnessprofile.StatedSignIn) ([]byte, []byte, bool) {
	t.Helper()
	paths, out, err := hermesInstalling(t, hermesLauncherStandIn(t), servers, scope, home, webDenied, signIns)
	if err != nil {
		t.Fatalf("the install failed: %v: %s", err, out)
	}
	raw, err := os.ReadFile(paths.HermesOverlay())
	if err != nil {
		t.Fatalf("the overlay does not read: %v", err)
	}
	if info, err := os.Stat(paths.HermesOverlay()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the overlay, which holds the bridge's token, is %v (%v), want mode 0600", info.Mode(), err)
	}
	if _, err := os.Stat(paths.HermesOverlayStaged()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the staged overlay was left: %v", err)
	}
	env, err := os.ReadFile(paths.HermesManagedEnv())
	return raw, env, err == nil
}

// hermesInstalling is [hermesInstalled]'s install by the Hermes in bin
// ([hermesLauncherStandIn]), with what it printed and how it ended.
func hermesInstalling(t *testing.T, bin string, servers map[string]sandbox.MCPServer, scope map[string][]byte, home []byte,
	webDenied bool, signIns []harnessprofile.StatedSignIn, env ...string) (Paths, []byte, error) {
	t.Helper()
	paths := Paths{Home: t.TempDir()}
	putAt(t, filepath.Join(paths.HermesHome(), "config.yaml"), string(home))
	out, err := hermesInstallingIn(t, bin, paths, servers, scope, webDenied, signIns, env...)
	return paths, out, err
}

// hermesInstallingIn is [hermesInstalling] in the box at paths, whose Hermes home stands.
func hermesInstallingIn(t *testing.T, bin string, paths Paths, servers map[string]sandbox.MCPServer, scope map[string][]byte,
	webDenied bool, signIns []harnessprofile.StatedSignIn, env ...string) ([]byte, error) {
	t.Helper()
	return hermesInstallingOf(t, bin, "a-model", paths, nil, servers, scope, webDenied, signIns, env...)
}

// hermesSettled puts the files of the box at paths through what a launch that signs in by signIns, with
// env, puts them through BEFORE ITS SCRIPT STARTS ([harnessprofile.AddressRule.Settle]): a case that wrote
// them past it would hold the script to files no run finds.
func hermesSettled(t *testing.T, paths Paths, signIns []harnessprofile.StatedSignIn, env []string) {
	t.Helper()
	profile, known := harnessprofile.Builtin("hermes")
	if !known {
		t.Fatal("no profile is built in for Hermes")
	}
	by := harnessprofile.Launched{Env: map[string]string{"MINE": "a-persons-key"}}
	for _, sign := range signIns {
		by.Keys = append(by.Keys, sign.Key)
		by.Env[sign.Key], by.Env[sign.Address] = "the-entrys-key-0123", "https://entry.example.com"
	}
	for _, set := range env {
		name, value, _ := strings.Cut(set, "=")
		by.Env[name] = value
	}
	rules := slices.DeleteFunc(append(profile.AddressRules(), profile.AddressRules()[0].OfLogin(".hermes/.env")),
		func(rule harnessprofile.AddressRule) bool { return !rule.Concerns(by) })
	for pass, anew := 0, true; anew; pass++ {
		if pass > 4 {
			t.Fatal("a launch doesn't settle the files")
		}
		contents := make([][]byte, len(rules))
		for i, rule := range rules {
			content, err := os.ReadFile(filepath.Join(paths.Home, rule.Path))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			contents[i] = content
		}
		between := &harnessprofile.AddressNames{Release: hermesFloor()}
		between.Gather(rules, contents, by)
		ids := map[string]string{}
		for _, name := range between.Asks() {
			ids[name] = map[string]string{"glm": "zai", "claude": "anthropic", "claude-code": "anthropic"}[strings.ToLower(name)]
			if ids[name] == "" {
				delete(ids, name) // Known to be nobody's.
			}
		}
		between.Answered(ids)
		between.Homes = map[string]string{}
		for i, rule := range rules {
			for _, id := range append(rule.AsksUsual(contents[i], by, between), rule.AsksHomes(by)...) {
				between.Homes[id] = "https://" + id + ".example.com"
			}
		}
		anew = false
		for i, rule := range rules {
			settled, err := rule.Settle(contents[i], by, between)
			if err != nil {
				t.Fatalf("a launch can't settle %s: %v", rule.Path, err)
			}
			if !bytes.Equal(settled.Content, contents[i]) {
				anew = true
				putAt(t, filepath.Join(paths.Home, rule.Path), string(asWritten(t, contents[i], settled.Content)))
			}
		}
	}
}

// asWritten is settled, a settings file as a launch leaves it, in was's own notation: a stand-in whose case wrote
// JSON reads no comment, and would take the file for one that says nothing.
func asWritten(t *testing.T, was, settled []byte) []byte {
	t.Helper()
	if !json.Valid(was) || json.Valid(settled) {
		return settled
	}
	var held map[string]any
	if err := yaml.Unmarshal(settled, &held); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// hermesInstallingOf is [hermesInstallingIn] for a run of model that reaches hosts past any proxy.
func hermesInstallingOf(t *testing.T, bin, model string, paths Paths, hosts []string, servers map[string]sandbox.MCPServer, scope map[string][]byte,
	webDenied bool, signIns []harnessprofile.StatedSignIn, env ...string) ([]byte, error) {
	t.Helper()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	for _, dir := range []string{paths.HermesManaged(), paths.HermesHome()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	hermesSettled(t, paths, signIns, env)
	staged, err := hermesOverlay(servers, webDenied, signIns)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		paths.HermesCarry():         hermesCarryScript,
		paths.HermesOverlayStaged(): staged,
		paths.HermesManagedEnv():    []byte("EARLIER=1\n"),
	}
	for name, raw := range scope {
		files[filepath.Join(hermesSystemScope(bin), name)] = raw
	}
	for path, raw := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(sh, "-c", hermesCarryRun(paths)+hermesInstallOverlay(paths, paths.HermesOverlayStaged(), model, hosts,
		crewletServers(servers)))
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "MINE=a-persons-key",
		"HERMES_HOME="+paths.HermesHome(), "HERMES_MANAGED_DIR="+paths.HermesManaged())
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return out, err
}

// A RUN WHOSE HERMES CAN'T BE GIVEN A PERSON'S ENDPOINT AS IT STANDS ENDS THERE, naming the
// endpoint and never its address or key, and one whose box has no such endpoint starts.
//
// Mutations, each red: install the overlay without the endpoint; say it in general words.
func TestAHermesThatCantTakeAnEndpointOfTheProvidersNameEndsTheRun(t *testing.T) {
	t.Parallel()
	signIns := []harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}}
	for name, starts := range map[string]bool{"anthropic": false, "mine": true} {
		bin := hermesLauncherStandIn(t)
		if err := os.WriteFile(filepath.Join(bin, "py", "hermes_cli", "config_providers.py"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		home := `{"custom_providers": [{"name": "` + name + `", "base_url": "https://proxy.example.com", "api_key": "placeholder-key"}]}`
		paths, out, err := hermesInstalling(t, bin, nil, nil, []byte(home), false, signIns)
		if (err == nil) != starts {
			t.Errorf("an endpoint named %s: the install ended with %v, want it to go on: %v (%s)", name, err, starts, out)
		}
		if starts {
			continue
		}
		if said := string(out); !strings.Contains(said, "calls anthropic under custom_providers") || !strings.Contains(said, "so the run does not start") ||
			strings.Contains(said, "proxy.example.com") || strings.Contains(said, "placeholder-key") {
			t.Errorf("the run says %q", said)
		}
		if _, err := os.Stat(paths.HermesOverlay()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("an overlay was installed: %v", err)
		}
	}
}

// A RUN NAMED FOR AN ENDPOINT THAT HAS NO ADDRESS ENDS, NAMING THE SETTING, whether its name is still listed or not,
// and though another part has the entry stated: an endpoint of a person's own is never the launch's provider.
//
// Mutations, each red: state the entry there; end a run on one with a key of its own, or on the provider itself.
func TestAHermesRunNamedForAnEndpointThatIsntThereEnds(t *testing.T) {
	t.Parallel()
	const helper = `, "auxiliary": {"vision": {"provider": "anthropic"}}`
	listed := func(name, more string) string {
		return `, "custom_providers": [{"name": "` + name + `", "base_url": "https://proxy.example.com"` + more + `}]`
	}
	for name, tc := range map[string]struct {
		provider, more, dotenv string
		ends                   bool
	}{
		"listed with no key":        {provider: "custom:anthropic", more: listed("anthropic", ""), ends: true},
		"a variable nothing sets":   {provider: "custom:claude", more: listed("Claude", `, "key_env": "NOBODY_SETS"`) + helper, ends: true},
		"listed nowhere":            {provider: "custom:claude", ends: true},
		"beside a helper":           {provider: "custom:Claude", more: helper, ends: true},
		"by the home's .env":        {dotenv: "custom:claude", more: helper, ends: true},
		"with a key of its own":     {provider: "custom:anthropic", more: listed("anthropic", `, "key_env": "MINE"`) + helper},
		"the provider, beside one":  {provider: "anthropic", more: listed("anthropic", "")},
		"the provider's other name": {provider: "claude", more: listed("anthropic", `, "key_env": "MINE"`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths, home := Paths{Home: t.TempDir()}, `{"model": {"provider": "`+tc.provider+`"}`+tc.more+"}"
			if tc.dotenv != "" {
				putAt(t, filepath.Join(paths.HermesHome(), ".env"), "HERMES_INFERENCE_PROVIDER="+tc.dotenv+"\n")
			}
			out, err := hermesInstallingAsIn(t, hermesLauncherStandIn(t), "a-model", paths, []byte(home))
			if (err != nil) != tc.ends {
				t.Fatalf("the install ended with %v, want it to end the run: %v (%s)", err, tc.ends, out)
			}
			if !tc.ends {
				return
			}
			if said := string(out); !strings.Contains(said, "model.provider") || !strings.Contains(said, strings.ToLower(cmp.Or(tc.provider, tc.dotenv))) ||
				!strings.Contains(said, "so the run does not start") || strings.Contains(said, "proxy.example.com") {
				t.Errorf("the run says %q", said)
			}
			if _, err := os.Stat(paths.HermesOverlay()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("an overlay was installed: %v", err)
			}
		})
	}
}

// A HERMES THAT DOESN'T SAY WHOM A RUN CALLS ENDS IT ONLY WHERE THE ANSWER MATTERS, where something in
// its configuration has an address or a key of its own, naming the setting that answers it. Any
// other run starts with nothing stated, and says so. Neither says an address or a key.
//
// Mutations, each red: end every run, or none; go by a helper alone, or a fallback; go on without a
// word; state the entry; ask it of names alone, or of the route.
func TestAHermesThatDoesntSayWhomARunCallsEndsItWhereThatMatters(t *testing.T) {
	t.Parallel()
	signIns := []harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}}
	for home, starts := range map[string]bool{
		`{}`: true,
		`{"model": {"provider": "anthropic"}, "auxiliary": {"vision": {"provider": "claude", "base_url": "", "timeout": 9}}}`:                       true,
		`{"auxiliary": {"vision": {"provider": "claude", "api_key": "placeholder-key"}}}`:                                                           false,
		`{"fallback_providers": [{"provider": "custom", "base_url": "https://proxy.example.com", "model": "m"}]}`:                                   false,
		`{"delegation": {"base_url": "https://proxy.example.com"}}`:                                                                                 false,
		`{"providers": {"mine": {"base_url": "https://proxy.example.com", "key_env": "MINE"}}}`:                                                     false,
		`{"custom_providers": [{"name": "mine", "base_url": "https://proxy.example.com"}]}`:                                                         false,
		`{"auxiliary": {"vision": {"fallback_chain": [{"provider": "deepseek", "key_env": "MINE"}]}}}`:                                              false,
		`{"mcp_servers": {"notes": {"url": "https://proxy.example.com"}}, "tts": {"provider": "openai", "openai": {"api_key": "placeholder-key"}}}`: true,
	} {
		for _, gone := range []string{"auth.py", "model_switch.py"} {
			bin := hermesLauncherStandIn(t)
			if err := os.WriteFile(filepath.Join(bin, "py", "hermes_cli", gone), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			paths, out, err := hermesInstalling(t, bin, nil, nil, []byte(home), false, signIns)
			said := string(out)
			if (err == nil) != starts || strings.Contains(said, "proxy.example.com") || strings.Contains(said, "placeholder-key") {
				t.Errorf("%s with nothing in %s: the install ended with %v, want it to go on: %v, saying\n%s", home, gone, err, starts, said)
			}
			if !strings.Contains(said, "doesn't say which provider the run calls") || !starts && !strings.Contains(said, "set model.provider in its config.yaml") {
				t.Errorf("%s with nothing in %s: the run says\n%s", home, gone, said)
			}
			if raw, _ := os.ReadFile(paths.HermesOverlay()); strings.Contains(string(raw), "ANTHROPIC_BASE_URL") {
				t.Errorf("%s with nothing in %s: the run states %s", home, gone, raw)
			}
		}
	}
}

// A RUN'S ENTRY IS STATED WHERE IT IS CALLED AND NOWHERE ELSE: for the run itself with its model, by
// the name the provider is asked for it too; for a part beside a run on another provider without that
// model, and then the launch says the run's provider by name, since a model written with a
// provider's name goes to the entry of that name. A subagent's model on the provider is said of either.
//
// Mutations, each red: state it always, or for the run alone; list the run's model for another's run;
// say no provider, or one where the model chose it; say `auto`; go by the provider's id alone; leave
// out the name without its prefix, or the subagent's; pass over the environment, the home's .env, or an
// alias; read the settings without that file; take a tool server's or a voice's provider for a part's.
func TestAHermesRunStatesItsEntryOnlyWhereItIsCalled(t *testing.T) {
	t.Parallel()
	const custom = `"model": {"provider": "custom", "base_url": "https://proxy.example.com", "default": "claude/theirs"}`
	const helper = `, "auxiliary": {"vision": {"provider": "Claude"}}`
	const mine = `"custom_providers": [{"name": "mine", "base_url": "https://proxy.example.com", "key_env": "MINE"}]`
	for name, tc := range map[string]struct {
		home, model, env, say string
		states                bool
		models                []string
		dotenv, opEnv         string // The home's .env and .op.env.
		admin                 string // An administrator's .env.
	}{
		"another by the home's .env":                {home: "{" + mine + "}", model: "anthropic/m", dotenv: "HERMES_INFERENCE_PROVIDER=custom:mine"},
		"another so, with a helper":                 {home: "{" + mine + helper + "}", model: "anthropic/m", dotenv: "HERMES_INFERENCE_PROVIDER=custom:mine", states: true, say: "custom:mine"},
		"the .env's before the environment's":       {home: "{" + mine + "}", model: "m", env: "anthropic", dotenv: "HERMES_INFERENCE_PROVIDER=custom:mine"},
		"the file's before the .env's":              {home: `{"model": {"provider": "anthropic"}, ` + mine + "}", model: "m", dotenv: "HERMES_INFERENCE_PROVIDER=custom:mine", states: true, models: []string{"m"}},
		"a .env that names none":                    {home: "{" + mine + "}", model: "m", dotenv: "MINE=k", states: true, models: []string{"m"}},
		"another by the home's .op.env":             {home: "{" + mine + "}", model: "m", opEnv: "HERMES_INFERENCE_PROVIDER=custom:mine"},
		"the environment's before .op.env's":        {home: "{" + mine + "}", model: "m", env: "claude", opEnv: "HERMES_INFERENCE_PROVIDER=custom:mine", states: true, models: []string{"m"}},
		"an administrator's .env before the home's": {home: "{" + mine + "}", model: "m", env: "anthropic", dotenv: "HERMES_INFERENCE_PROVIDER=claude", admin: "HERMES_INFERENCE_PROVIDER=custom:mine"},
		"the launch's by an administrator's .env":   {home: "{" + mine + "}", model: "m", dotenv: "HERMES_INFERENCE_PROVIDER=custom:mine", admin: "HERMES_INFERENCE_PROVIDER=anthropic", states: true, models: []string{"m"}},
		"a variable of the .env's":                  {home: `{"model": {"provider": "${WHOM}"}, ` + mine + "}", model: "m", dotenv: "WHOM=custom:mine"},
		"the launch's by one":                       {home: `{"model": {"provider": "${WHOM}"}, ` + mine + "}", model: "m", dotenv: "WHOM=Claude", states: true, models: []string{"m"}},
		"another at the file's top":                 {home: `{"provider": "custom:mine", ` + mine + "}", model: "m"},
		"nothing said":                              {home: `{}`, model: "m", states: true, models: []string{"m"}},
		"by the file":                               {home: `{"model": {"provider": "anthropic"}}`, model: "m", states: true, models: []string{"m"}},
		"by its other name":                         {home: `{"model": {"provider": "Claude"}}`, model: "claude/m", states: true, models: []string{"claude/m", "m"}},
		"another's prefix":                          {home: `{"model": {"provider": "anthropic"}}`, model: "team/m", states: true, models: []string{"team/m"}},
		"the file's model":                          {home: `{"model": {"provider": "anthropic", "default": "anthropic/m"}}`, states: true, models: []string{"anthropic/m", "m"}},
		"by the environment":                        {home: `{}`, model: "m", env: "claude", states: true, models: []string{"m"}},
		"another by the environment":                {home: `{}`, model: "m", env: "openrouter"},
		"on another provider":                       {home: "{" + custom + "}", model: "anthropic/m"},
		"a tool server's and a voice's":             {home: "{" + custom + `, "mcp_servers": {"notes": {"provider": "mine"}}, "tts": {"provider": "openai"}}`, model: "m"},
		"another with a helper":                     {home: "{" + custom + helper + "}", model: "anthropic/m", states: true, say: "custom"},
		"another, no model of the run's":            {home: "{" + custom + helper + "}", states: true, say: "custom"},
		"another with a fallback":                   {home: `{"model": {"provider": "custom:gw"}, "fallback_providers": [{"provider": "anthropic", "model": "f"}]}`, model: "m", states: true, say: "custom:gw"},
		"another with a helper's fallback":          {home: "{" + custom + `, "auxiliary": {"vision": {"fallback_chain": [{"provider": "anthropic"}]}}}`, model: "m", states: true, say: "custom"},
		"another with a subagent":                   {home: "{" + custom + `, "delegation": {"provider": "claude", "model": "s-1.5"}}`, model: "m", states: true, say: "custom", models: []string{"s-1.5"}},
		"its own subagent":                          {home: `{"delegation": {"model": "s-1.5"}}`, model: "m", states: true, models: []string{"m", "s-1.5"}},
		"a subagent elsewhere":                      {home: `{"delegation": {"provider": "openrouter", "model": "s-1.5"}}`, model: "m", states: true, models: []string{"m"}},
		"chosen by the model":                       {home: "{" + custom + "}", model: "anthropic:m", states: true, models: []string{"anthropic:m", "m"}},
		"chosen by a prefix with settings":          {home: "{" + custom + helper + `, "providers": {"anthropic": {"request_timeout_seconds": 9}}}`, model: "anthropic/m", states: true, models: []string{"anthropic/m", "m"}},
		"another chosen by the model":               {home: `{"model": {"provider": "anthropic"}` + helper + "}", model: "openrouter:m", states: true},
		"chosen by an alias":                        {home: "{" + custom + `, "model_aliases": {"best": {"provider": "anthropic", "model": "m"}}}`, model: "best", states: true, models: []string{"best", "m"}},
		"another with a helper at an endpoint of the name that isn't there": {home: "{" + custom + `, "auxiliary": {"vision": {"provider": "custom:claude"}}}`,
			model: "m", states: true, say: "custom"},
		"another with a fallback at one with no key": {home: "{" + custom + `, "fallback_model": {"provider": "custom:Anthropic"}, "custom_providers": [` +
			`{"name": "anthropic", "base_url": "https://proxy.example.com"}]}`, model: "m", states: true, say: "custom"},
		"another with a helper at one with a key": {home: "{" + custom + `, "auxiliary": {"vision": {"provider": "custom:claude"}}, "custom_providers": [` +
			`{"name": "claude", "base_url": "https://proxy.example.com", "key_env": "MINE"}]}`, model: "m"},
		"another with a subagent at one that isn't there": {home: "{" + custom + `, "delegation": {"provider": "custom:claude"}}`, model: "m"},
		"auto": {home: `{"model": {"provider": "auto"}}`, model: "m", states: true, models: []string{"m"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths, env := Paths{Home: t.TempDir()}, []string{}
			for file, content := range map[string]string{".env": tc.dotenv, ".op.env": tc.opEnv} {
				if content != "" {
					putAt(t, filepath.Join(paths.HermesHome(), file), content+"\n")
				}
			}
			if tc.env != "" {
				env = append(env, "HERMES_INFERENCE_PROVIDER="+tc.env)
			}
			var scope map[string][]byte
			if tc.admin != "" {
				scope = map[string][]byte{".env": []byte(tc.admin + "\n")}
			}
			out, err := hermesInstallingUnder(t, hermesLauncherStandIn(t), tc.model, paths, scope, []byte(tc.home), env...)
			if err != nil {
				t.Fatalf("%v (%s)", err, out)
			}
			raw, err := os.ReadFile(paths.HermesOverlay())
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range []string{"anthropic", "claude", "claude-code"} {
				held := hermesStatedEntry(t, raw, entry)
				var models []string
				if rows, _ := held["models"].([]any); rows != nil {
					for _, row := range rows {
						models = append(models, row.(map[string]any)["id"].(string))
					}
				}
				if (held != nil) != tc.states || !slices.Equal(models, tc.models) {
					t.Errorf("under %s the run states %v, want it stated: %v, with the models %q", entry, held, tc.states, tc.models)
				}
			}
			if said, err := os.ReadFile(paths.HermesProviderSaid()); err != nil || string(said) != tc.say {
				t.Errorf("the launch says the provider %q (%v), want %q", said, err, tc.say)
			}
		})
	}
}

// A SESSION ON THE RUN'S OWN ENTRY GOES ON by whichever name of the entry's Hermes froze: with `custom:` before it, as
// 0.23.3 writes an entry's, or the provider's other one. ONLY WHERE THE RUN STATES THE ENTRY, and nothing of the box's
// goes by that name.
//
// Mutations, each red: take no such name; take one where the box has an address or an endpoint of its own there, now or
// as the session was created; take the entry then for the box's; take one where the run states no entry; take another
// provider's.
func TestAHermesSessionOnTheRunsEntryGoesOnByItsNames(t *testing.T) {
	t.Parallel()
	req := sandbox.RunRequest{Model: "stub-model"}
	staged := func(signs ...harnessprofile.StatedSignIn) []byte {
		overlay, err := hermesOverlay(nil, false, signs)
		if err != nil {
			t.Fatal(err)
		}
		return overlay
	}
	entry := staged(harnessprofile.StatedSignIn{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"})
	const on = `{"model": {"provider": "anthropic", "base_url": "http://stub:9000", "default": "stub-model"}`
	for name, tc := range map[string]struct {
		staged         []byte
		frozen, config string
		was            string // Beside the model, in the configuration the session was created with.
		goesOn         string
	}{
		"the provider's":                            {entry, "anthropic", on + "}", "", "yes"},
		"with the prefix":                           {entry, "custom:anthropic", on + "}", "", "yes"},
		"its other name":                            {entry, "claude", on + "}", "", "yes"},
		"another provider's":                        {entry, "custom:zai", on + "}", "", "no"},
		"an endpoint's":                             {entry, "custom:gw", on + `, "custom_providers": [{"name": "gw", "base_url": "http://stub:9000"}]}`, "", "no"},
		"no entry":                                  {staged(), "custom:anthropic", on + "}", "", "no"},
		"an endpoint of its name":                   {entry, "custom:anthropic", on + `, "custom_providers": [{"name": "Anthropic", "base_url": "http://stub:9000"}]}`, "", "no"},
		"an address of the box's":                   {entry, "custom:anthropic", on + `, "providers": {"Anthropic": {"base_url": "http://stub:9000"}}}`, "", "no"},
		"created with an endpoint of its name":      {entry, "custom:anthropic", on + "}", `"custom_providers": [{"name": "Anthropic", "base_url": "http://stub:9000"}], `, "no"},
		"created with an address of the box's":      {entry, "custom:anthropic", on + "}", `"providers": {"Anthropic": {"base_url": "http://stub:9000", "key_env": "OWN_KEY"}}, `, "no"},
		"an endpoint of its other name":             {entry, "custom:anthropic", on + `, "custom_providers": [{"name": "claude", "base_url": "http://stub:9000"}]}`, "", "no"},
		"created with one of its other name":        {entry, "custom:claude", on + "}", `"custom_providers": [{"name": "claude", "base_url": "http://stub:9000"}], `, "no"},
		"created with an address there":             {entry, "claude", on + "}", `"providers": {"claude": {"base_url": "http://stub:9000", "api_key": "placeholder"}}, `, "no"},
		"created with an address, by its own name":  {entry, "anthropic", on + "}", `"providers": {"anthropic": {"base_url": "http://stub:9000", "api_key": "placeholder"}}, `, "no"},
		"created with an endpoint, by its own name": {entry, "anthropic", on + "}", `"custom_providers": [{"name": "anthropic", "base_url": "http://stub:9000"}], `, "no"},
		"an endpoint of its name, by its own":       {entry, "anthropic", on + `, "custom_providers": [{"name": "Anthropic", "base_url": "http://stub:9000"}]}`, "", "no"},
		"created with the entry, by its own":        {entry, "anthropic", on + "}", `"providers": {"anthropic": {"base_url": "http://stub:9000", "key_env": "ANTHROPIC_API_KEY"}}, `, "yes"},
		"created with the entry":                    {entry, "custom:anthropic", on + "}", `"providers": {"anthropic": {"base_url": "http://stub:9000", "key_env": "ANTHROPIC_API_KEY"}}, `, "yes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			paths := Paths{Home: home}
			if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(paths.HermesOverlayStaged(), tc.staged, 0o600); err != nil {
				t.Fatal(err)
			}
			frozen := hermesFrozenOn(t, tc.frozen, "http://stub:9000", tc.was)
			policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home})
			got := hermesGate(t, home, hermesFloor(), tc.config, req, append(frozen, append(policy, '\n')...))
			if got[1] != tc.goesOn || tc.goesOn == "no" && !strings.Contains(got[2], "provider") {
				t.Errorf("gate = %q for a session frozen on %s, want it to go on: %s", got, tc.frozen, tc.goesOn)
			}
		})
	}
}

// hermesFrozenOn is a recorded session whose route is frozen on provider at address, was put before the
// configuration it was created with.
func hermesFrozenOn(t *testing.T, provider, address, was string) []byte {
	t.Helper()
	fixture := hermesFixture(t, "0.23.3", "session-steered.jsonl")
	frozen := bytes.ReplaceAll(fixture, []byte(`\"gateway_runtime\": {\"provider\": \"openrouter\", \"base_url\": \"http://stub:9000/api/v1\"`),
		[]byte(`\"gateway_runtime\": {\"provider\": \"`+provider+`\", \"base_url\": \"`+address+`\"`))
	const config = `\"config_json\":\"{`
	if bytes.Equal(frozen, fixture) || !bytes.Contains(frozen, []byte(config)) {
		t.Fatal("the fixture's frozen route or configuration was not found to edit")
	}
	return bytes.ReplaceAll(frozen, []byte(config), []byte(config+strings.ReplaceAll(was, `"`, `\\\"`)))
}

// A SESSION ON AN ENDPOINT THE HOME'S .env OR .op.env NAMES GOES ON as one its settings name does: the route
// a launch resolves is the one its Hermes will, those files read. Where nothing names it any more, or the
// settings name another, the session is on a route the launch no longer has.
//
// Mutation: resolve the launch's route in this script's own environment, and the first three go red.
func TestAHermesSessionGoesOnWhereTheHomesOwnFilesSayItRuns(t *testing.T) {
	t.Parallel()
	const mine = `{"custom_providers": [{"name": "mine", "base_url": "http://mine:9000"}]`
	const names = "HERMES_INFERENCE_PROVIDER=custom:mine\n"
	for name, tc := range map[string]struct{ config, file, content, goesOn string }{
		"by .env":                 {mine + "}", ".env", names, "yes"},
		"by .op.env":              {mine + "}", ".op.env", names, "yes"},
		"by a variable of .env's": {mine + `, "model": {"provider": "${WHOM}"}}`, ".env", "WHOM=custom:mine\n", "yes"},
		"a model by .env's":       {mine + `, "model": {"provider": "custom:mine", "default": "${WHICH}"}}`, ".env", "WHICH=stub-model\n", "yes"}, // A run that names none.
		"by the settings":         {mine + `, "model": {"provider": "custom:mine"}}`, ".env", "OTHER=1\n", "yes"},
		"by nothing any more":     {mine + "}", ".env", "OTHER=1\n", "no"},
		"another by the settings": {mine + `, "model": {"provider": "anthropic"}}`, ".env", names, "no"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			paths, req := Paths{Home: home}, sandbox.RunRequest{Model: "stub-model"}
			if strings.Contains(tc.config, `"default"`) {
				req.Model = ""
			}
			putAt(t, filepath.Join(paths.HermesHome(), tc.file), tc.content)
			putAt(t, paths.HermesOverlayStaged(), "{}")
			policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home})
			got := hermesGate(t, home, hermesFloor(), tc.config, req, append(hermesFrozenOn(t, "custom:mine", "http://mine:9000", ""), append(policy, '\n')...))
			if got[1] != tc.goesOn || tc.goesOn == "no" && !strings.Contains(got[2], "provider") {
				t.Errorf("gate = %q, want the session to go on: %s", got, tc.goesOn)
			}
		})
	}
}

// A CONTINUED RUN SAYS THE PROVIDER ITS LAUNCH BEFORE SAID, and one whose launch says another, or none
// where that one did, starts a session of its own: Hermes refuses such a resume.
//
// Mutations, each red: leave the provider out of the kept launch, or out of what the box answers;
// leave the flag out of the launch, or pass it empty.
func TestAContinuedHermesRunSaysTheProviderItsLaunchDid(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's launch", "install a POSIX shell")
	req := sandbox.RunRequest{Model: "stub-model"}
	staged, err := hermesOverlay(nil, false,
		[]harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}})
	if err != nil {
		t.Fatal(err)
	}
	helped := strings.TrimSuffix(hermesFixtureRoute, "}") + `, "auxiliary": {"vision": {"provider": "anthropic"}}}`
	for name, tc := range map[string]struct{ config, kept, says, goesOn string }{
		"the same":     {helped, "\nprovider openrouter", "openrouter", "yes"},
		"none before":  {helped, "", "openrouter", "no"},
		"another":      {helped, "\nprovider custom", "openrouter", "no"},
		"none now":     {hermesFixtureRoute, "\nprovider openrouter", "", "no"},
		"none of both": {hermesFixtureRoute, "", "", "yes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			paths := Paths{Home: home}
			if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(paths.HermesOverlayStaged(), staged, 0o600); err != nil {
				t.Fatal(err)
			}
			policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home + tc.kept})
			archive := append(bytes.Clone(hermesFixture(t, "0.23.3", "session-steered.jsonl")), append(policy, '\n')...)
			said, next := filepath.Join(home, "said"), filepath.Join(home, "next")
			got := hermesGateWith(t, home, hermesFloor(), tc.config, req, archive, hermesCarryRun(paths),
				"printf '%s' \"$pv\" > "+shellword.Quote(said)+"; cat "+shellword.Quote(paths.HermesPolicy(""))+"\"$sid\" > "+shellword.Quote(next)+"\n")
			if got[1] != tc.goesOn || tc.goesOn == "no" && !strings.Contains(got[2], "provider") {
				t.Errorf("gate = %q, want the session to go on: %s", got, tc.goesOn)
			}
			says, err := os.ReadFile(said)
			if err != nil || string(says) != tc.says {
				t.Fatalf("the launch says the provider %q (%v), want %q", says, err, tc.says)
			}
			if kept, err := os.ReadFile(next); err != nil || strings.Contains(string(kept), "\nprovider ") != (tc.says != "") ||
				!strings.HasSuffix(strings.TrimSpace(string(kept)), tc.says) {
				t.Errorf("the launch is kept as %q (%v), want it with the provider %q", kept, err, tc.says)
			}
			out, err := exec.Command(sh, "-c", `hermes() { printf '<%s>' "$@"; }; pv=$1; `+
				hermesLaunch(req, paths, "/dev/null", "-c s", ">"), "sh", tc.says).CombinedOutput()
			if flag := "<--provider><" + tc.says + ">"; err != nil || strings.Contains(string(out), flag) != (tc.says != "") ||
				tc.says == "" && strings.Contains(string(out), "--provider") {
				t.Errorf("the launch is %s (%v), want %s in it: %v", out, err, flag, tc.says != "")
			}
		})
	}
}

// hermesInstallingAsIn is [hermesInstalling] for a run of model that brings Anthropic's key and address, in the
// box at paths, whose home config.yaml is home.
func hermesInstallingAsIn(t *testing.T, bin, model string, paths Paths, home []byte, env ...string) ([]byte, error) {
	t.Helper()
	return hermesInstallingUnder(t, bin, model, paths, nil, home, env...)
}

// hermesInstallingUnder is [hermesInstallingAsIn] in a box whose administrator's files are scope.
func hermesInstallingUnder(t *testing.T, bin, model string, paths Paths, scope map[string][]byte, home []byte, env ...string) ([]byte, error) {
	t.Helper()
	putAt(t, filepath.Join(paths.HermesHome(), "config.yaml"), string(home))
	return hermesInstallingOf(t, bin, model, paths, nil, nil, scope, false,
		[]harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}}, env...)
}

// A VARIABLE OF THE HOME'S .env SAYS WHOM A RUN CALLS AND NOTHING MORE: its value is a person's, so it
// comes neither into what the run installs, where an endpoint of theirs names it, nor into its managed .env.
//
// Mutations, each red: leave the home's variables in the environment once the question is answered;
// read the endpoint under them.
func TestAPersonsVariablesStayInTheirHome(t *testing.T) {
	t.Parallel()
	const theirs = "placeholder-of-a-persons"
	paths := Paths{Home: t.TempDir()}
	putAt(t, filepath.Join(paths.HermesHome(), ".env"), "OWN_KEY="+theirs+"\nANTHROPIC_API_KEY="+theirs+"\nNO_PROXY=home.example.com\n")
	putAt(t, filepath.Join(paths.HermesHome(), "config.yaml"), `{"model": {"provider": "anthropic"}, `+
		`"custom_providers": [{"name": "anthropic", "base_url": "https://proxy.example.com", "api_key": "${OWN_KEY}"}]}`)
	out, err := hermesInstallingOf(t, hermesLauncherStandIn(t), "m", paths, []string{"bridge.example.com"}, nil, nil, false,
		[]harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}},
		"NO_PROXY=process.example.com", "no_proxy=process.example.com")
	if err != nil {
		t.Fatalf("%v (%s)", err, out)
	}
	raw, err := os.ReadFile(paths.HermesOverlay())
	if err != nil || !strings.Contains(string(raw), "${OWN_KEY}") {
		t.Fatalf("the run states %s (%v), want the person's endpoint as they wrote it", raw, err)
	}
	env, err := os.ReadFile(paths.HermesManagedEnv())
	if err != nil || !strings.Contains(string(env), "NO_PROXY=process.example.com,home.example.com,bridge.example.com\n") {
		t.Errorf("the run goes past a proxy to %s (%v), want the hosts its own environment names, then the home's and the run's", env, err)
	}
	if held := string(raw) + string(env) + string(out); strings.Contains(held, theirs) {
		t.Errorf("a value of the home's .env is in what the run installs or says:\n%s", held)
	}
}

// THE RUN'S SETTINGS STATE THE PROVIDER ITS ENTRY SIGNS IN TO, KEY AND ADDRESS TOGETHER, by each
// name the box's Hermes has for it, but where the box gives it an address or has an endpoint of
// that name: such a one stays its own, stated whole as Hermes reads it, ahead of the run's, no
// reference in it resolved. The box's other settings of the provider stay beside the run's.
//
// Mutations, each red: state it over an address of the box's; state an endpoint of that name
// unread, or after the run's, or with its command that prints a key; hide it behind the
// provider's own settings; read the home's file alone, or one spelling of an address; leave a
// key of the box's beside the run's address; match a name in one case alone; let the staged
// key through; state it under the provider's id alone, under another provider's name, or over
// an endpoint the box has of another of its names.
func TestAHermesRunStatesTheProviderItsEntrySignsInTo(t *testing.T) {
	t.Parallel()
	entry := map[string]any{"base_url": "${ANTHROPIC_BASE_URL}", "key_env": "ANTHROPIC_API_KEY",
		"api_mode": "anthropic_messages", "transport": "anthropic_messages"}
	with := func(more ...string) map[string]any {
		out := maps.Clone(entry)
		for i := 0; i < len(more); i += 2 {
			out[more[i]] = more[i+1]
		}
		return out
	}
	type row = struct {
		home, scope string
		want        map[string]any
		others      map[string]any // Under its other names, nil for the entry under both.
	}
	rows := map[string]row{
		"settings and a key under another name": {home: `{"providers": {"Claude": {"request_timeout_seconds": 9, "api_key": "placeholder"}}}`,
			want: map[string]any{"anthropic": entry}, others: map[string]any{"Claude": with("api_key", "${ANTHROPIC_API_KEY}"), "claude-code": entry}},
		"an endpoint under another name": {home: `{"providers": {"claude": {"base_url": "https://proxy.example.com"}}}`,
			want: map[string]any{"anthropic": entry}, others: map[string]any{"claude-code": entry}},
		"one shown under another name": {home: `{"providers": {"mine": {"name": "Claude", "base_url": "https://proxy.example.com"}}}`,
			want: map[string]any{"anthropic": entry}, others: map[string]any{"claude-code": entry}},
		"one listed under another name": {home: `{"custom_providers": [{"name": "Claude Code", "base_url": "https://proxy.example.com"}]}`,
			want: map[string]any{"anthropic": entry}, others: map[string]any{"claude": entry}},
		"nothing of the box's":          {want: map[string]any{"anthropic": entry}},
		"settings alone":                {home: `{"providers": {"anthropic": {"request_timeout_seconds": 9}}}`, want: map[string]any{"anthropic": entry}},
		"another provider's address":    {home: `{"providers": {"proxy": {"base_url": "https://proxy.example.com"}}}`, want: map[string]any{"anthropic": entry}},
		"an address":                    {home: `{"providers": {"anthropic": {"base_url": "https://proxy.example.com"}}}`},
		"an address, spelled otherwise": {home: `{"providers": {"Anthropic": {"api": "https://proxy.example.com"}}}`},
		"an address of the machine's":   {scope: `{"providers": {"anthropic": {"url": "https://proxy.example.com"}}}`},
		"a provider of theirs of that name": {
			home: `{"custom_providers": [{"name": "other", "url": "https://other.example.com"}, {"name": "Anthropic", "base_url": "https://proxy.example.com", ` +
				`"api": "https://second.example.com", "api_key": "${MINE}", "note": 1}]}`,
			want: map[string]any{"anthropic": entry, "custom:anthropic": map[string]any{"name": "Anthropic", "api": "https://proxy.example.com",
				"base_url": "https://proxy.example.com", "api_key": "${MINE}", "note": 1.0}}},
		"one spelled otherwise": {home: `{"custom_providers": [{"name": "anthropic", "baseUrl": "https://proxy.example.com", "apiKeyEnv": "MINE"}]}`,
			want: map[string]any{"anthropic": entry, "custom:anthropic": map[string]any{"name": "anthropic", "api": "https://proxy.example.com",
				"baseUrl": "https://proxy.example.com", "key_env": "MINE", "apiKeyEnv": "MINE"}}},
		"one with a command that prints a key": {home: `{"custom_providers": [{"name": "anthropic", "api": "https://proxy.example.com", "key_env": "MINE", "key_cmd": "print-key"}]}`,
			want: map[string]any{"anthropic": entry, "custom:anthropic": map[string]any{"name": "anthropic", "api": "https://proxy.example.com",
				"key_env": "MINE", "key_cmd": ""}}},
		"one with no address": {home: `{"custom_providers": [{"name": "anthropic", "api_key": "placeholder"}]}`, want: map[string]any{"anthropic": entry}},
		"one beside settings of the provider itself": {
			home: `{"providers": {"anthropic": {"request_timeout_seconds": 9}}, "custom_providers": [{"name": "anthropic", "api": "https://proxy.example.com"}]}`,
			want: map[string]any{"Anthropic": entry, "custom:anthropic": map[string]any{"name": "anthropic", "api": "https://proxy.example.com"}}},
		"one beside a key of the provider itself": {
			home: `{"providers": {"Anthropic": {"api_key": "placeholder"}}, "custom_providers": [{"name": "anthropic", "api": "https://proxy.example.com"}]}`,
			want: map[string]any{"ANTHROPIC": entry, "Anthropic": map[string]any{"api_key": "${ANTHROPIC_API_KEY}"},
				"custom:anthropic": map[string]any{"name": "anthropic", "api": "https://proxy.example.com"}}},
		"one of the machine's": {scope: `{"custom_providers": [{"name": "anthropic", "api": "https://proxy.example.com"}]}`,
			home: `{"custom_providers": [{"name": "anthropic", "api": "https://hidden.example.com"}]}`,
			want: map[string]any{"anthropic": entry, "custom:anthropic": map[string]any{"name": "anthropic", "api": "https://proxy.example.com"}}},
		"a key's variable and no address": {home: `{"providers": {"anthropic": {"keyEnv": "MINE"}}}`, want: map[string]any{"anthropic": with("keyEnv", "ANTHROPIC_API_KEY")}},
		"a command that prints a key":     {scope: `{"providers": {"anthropic": {"key_cmd": "print-key"}}}`, want: map[string]any{"anthropic": with("key_cmd", "")}},
		"a key and no address": {home: `{"providers": {"Anthropic": {"api_key": "placeholder"}}}`,
			want: map[string]any{"Anthropic": with("api_key", "${ANTHROPIC_API_KEY}")}},
	}
	// OF A PERSON'S FILE A LAUNCH LEAVES NO KEY OR ADDRESS UNDER THE PROVIDER'S OWN NAMES, so the entry stands
	// under each; the machine's, which it doesn't change, is where the script finds them.
	for _, name := range []string{"settings and a key under another name", "an endpoint under another name", "one shown under another name",
		"an address", "an address, spelled otherwise", "a key's variable and no address", "a key and no address",
		"one listed under another name", "one beside settings of the provider itself", "one beside a key of the provider itself"} {
		c := rows[name]
		left := row{home: c.home, want: map[string]any{"anthropic": entry}}
		if name == "settings and a key under another name" {
			left.others = map[string]any{"Claude": entry, "claude-code": entry} // Its settings stay there, under the name they have.
		}
		rows[name] = left
		c.home, c.scope = "", c.home
		rows[name+", the machine's"] = c
	}
	for name, c := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var scope map[string][]byte
			if c.scope != "" {
				scope = map[string][]byte{"config.yaml": []byte(c.scope)}
			}
			raw, _, _ := hermesInstalled(t, nil, scope, []byte(cmp.Or(c.home, "{}")), false,
				[]harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}})
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if _, through := got[hermesSignInsKey]; through {
				t.Errorf("the staged key reached Hermes: %s", raw)
			}
			others := c.others
			if others == nil {
				others = map[string]any{"claude": entry, "claude-code": entry}
			}
			want := maps.Clone(others)
			maps.Copy(want, c.want)
			var machines struct{ Providers map[string]map[string]any } // Which the overlay holds beside the run's own.
			if c.scope != "" {
				if err := json.Unmarshal([]byte(c.scope), &machines); err != nil {
					t.Fatal(err)
				}
			}
			for name, held := range machines.Providers {
				stated, _ := want[name].(map[string]any)
				maps.Copy(held, stated)
				want[name] = held
			}
			if at := bytes.Index(raw, []byte(`"custom:anthropic":`)); at > bytes.Index(raw, []byte(`"key_env": "ANTHROPIC_API_KEY"`)) {
				t.Errorf("the box's own endpoint stands after the run's, which Hermes would take first: %s", raw)
			}
			for _, stated := range got["providers"].(map[string]any) { // Its models are the case's below.
				delete(stated.(map[string]any), "models")
			}
			if !reflect.DeepEqual(got["providers"], any(want)) {
				t.Errorf("the run states %v, want %v", got["providers"], want)
			}
		})
	}
}

// THE ENTRY A RUN STATES HAS NOTHING OF ANOTHER ADDRESS BESIDE ITS OWN, and is on: each such
// setting the machine's file has of the provider is stated empty, under each name it stands by.
//
// Mutations, each red: state none; state one the box has not; leave it turned off; do it under
// the provider's id alone.
func TestAHermesRunsEntryHasNothingOfAnotherAddress(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"anthropic", "claude"} {
		scope := `{"providers": {"` + name + `": {"extra_headers": {"X-Team": "own"}, "extra_body": {"a": 1}, "session_affinity_header": "X-S", ` +
			`"ssl_ca_cert": "/own.pem", "ssl_verify": false, "enabled": false, "request_timeout_seconds": 9}}}`
		raw, _, _ := hermesInstalled(t, nil, map[string][]byte{"config.yaml": []byte(scope)}, []byte("{}"), false,
			[]harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}})
		got := hermesStatedEntry(t, raw, name)
		delete(got, "models")
		if want := map[string]any{"base_url": "${ANTHROPIC_BASE_URL}", "key_env": "ANTHROPIC_API_KEY", "api_mode": "anthropic_messages",
			"transport": "anthropic_messages", "extra_headers": "", "extra_body": "", "session_affinity_header": "", "ssl_ca_cert": "",
			"ssl_verify": "", "enabled": true, "request_timeout_seconds": 9.0}; !reflect.DeepEqual(got, want) {
			t.Errorf("under %s the run states %v, want %v", name, got, want)
		}
	}
}

// WHETHER A PROMPT'S CACHE IS KEPT IS SAID OF THE RUN'S MODEL AND ITS SUBAGENTS', the two whose calls
// ask for one, as Hermes itself decides where it calls the provider, and what a person says of one
// stays. IT IS SAID AS A LIST, in an entry they have none in: a save of Hermes's leaves a list out
// whole, and of a mapping what a model's name has after a dot.
//
// Mutations, each red: say it of the run's own alone, or of a helper's; say it over a person's word,
// or beside what they say of their models; pass over a list of theirs; pass over what Hermes decides,
// or ask it at another address; say none where they speak of their models under every name.
func TestAHermesRunSaysWhichModelsPromptsAreCached(t *testing.T) {
	t.Parallel()
	const named = `"model": {"default": "smart"}, "auxiliary": {"vision": {"model": "aux", "fallback_chain": [{"model": "chained"}]}}, ` +
		`"delegation": {"model": "sub-1.5"}, "fallback_providers": [{"provider": "anthropic", "model": "next"}]`
	all := map[string]any{"a-model": true, "sub-1.5": true}
	but := func(model string, said ...any) map[string]any {
		out := maps.Clone(all)
		if delete(out, model); len(said) > 0 {
			out[model] = said[0]
		}
		return out
	}
	every, others := []string{"anthropic", "claude", "claude-code"}, []string{"claude", "claude-code"}
	for name, tc := range map[string]struct {
		providers string // A person's.
		decides   bool   // Hermes says which it keeps one for: each but the subagent's.
		at        []string
		want      map[string]any
	}{
		"nothing said":            {at: every, want: all},
		"Hermes keeps none":       {decides: true, at: every, want: but("sub-1.5", false)},
		"off for one":             {providers: `{"anthropic": {"models": {"sub-1.5": {"prompt_caching": false}}}}`, at: others, want: but("sub-1.5")},
		"off for the run's":       {providers: `{"anthropic": {"models": {"a-model": {"prompt_caching": false}}}}`, at: others, want: but("a-model")},
		"off in a list":           {providers: `{"Anthropic": {"models": ["other", {"id": "sub-1.5", "prompt_caching": false}]}}`, at: others, want: but("sub-1.5")},
		"off under another name":  {providers: `{"claude": {"models": {"sub-1.5": {"prompt_caching": false}}}}`, at: []string{"anthropic", "claude-code"}, want: but("sub-1.5")},
		"something else of one":   {providers: `{"anthropic": {"models": {"sub-1.5": {"context_length": 5}}}}`, at: others, want: all},
		"models under every name": {providers: `{"anthropic": {"models": ["m"]}, "claude": {"models": ["m"]}, "claude-code": {"models": ["m"]}}`, at: []string{"anthropic-models"}, want: all},
	} {
		home := "{" + named + "}"
		if tc.providers != "" {
			home = `{"providers": ` + tc.providers + ", " + named + "}"
		}
		bin := hermesLauncherStandIn(t)
		if tc.decides {
			putAt(t, filepath.Join(bin, "py", "agent", "agent_runtime_helpers.py"), `def anthropic_prompt_cache_policy(agent, *, provider, base_url, api_mode, model):
    if (provider, base_url, api_mode, agent._cache_disabled) != ("anthropic", "https://entry.example.com", "anthropic_messages", False):
        raise ValueError
    return model != "sub-1.5", True
`)
		}
		paths, out, err := hermesInstalling(t, bin, nil, nil, []byte(home), false,
			[]harnessprofile.StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}},
			"ANTHROPIC_BASE_URL=https://entry.example.com")
		if err != nil {
			t.Fatalf("%s: %v (%s)", name, err, out)
		}
		raw, err := os.ReadFile(paths.HermesOverlay())
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Providers map[string]map[string]any `json:"providers"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		var at []string
		for _, entry := range slices.Sorted(maps.Keys(got.Providers)) {
			models, is := got.Providers[entry]["models"]
			if !is {
				continue
			}
			at = append(at, entry)
			said, rows := map[string]any{}, models.([]any)
			for _, row := range rows {
				said[row.(map[string]any)["id"].(string)] = row.(map[string]any)["prompt_caching"]
			}
			if len(said) != len(rows) || !reflect.DeepEqual(said, tc.want) {
				t.Errorf("%s: under %s the run says %v of its models, want %v", name, entry, models, tc.want)
			}
			if got.Providers[entry]["base_url"] != "${ANTHROPIC_BASE_URL}" {
				t.Errorf("%s: %s says it at another address: %v", name, entry, got.Providers[entry])
			}
		}
		if !slices.Equal(at, tc.at) {
			t.Errorf("%s: the run says it under %v, want %v", name, at, tc.at)
		}
	}
}

// hermesStatedEntry is what the overlay raw states of the provider named name.
func hermesStatedEntry(t *testing.T, raw []byte, name string) map[string]any {
	t.Helper()
	var got struct {
		Providers map[string]map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got.Providers[name]
}

// A HERMES RUN TAKES A LEAF BACK FROM ITS BOX'S ENTRY OF THE BRIDGE, AND STATES
// NONE THE BOX DOES NOT HOLD: Hermes warns of a `connect_timeout`, and of a
// `command` beside the `url`, by the key being there, null or not. So a box with
// no entry of that very name gets the bridge as the run writes it and no more; a
// leaf the entry holds, in the home's file or the machine's laid over it, null,
// empty or of a wrong type, is stated over it. Each install passes the check of
// the run's servers too, which would refuse a run whose two readings differ.
//
// Mutations, each red: state every leaf on every run; leave one out; pass over a
// leaf held as null or empty; read the home's file alone; match a name in
// another case; let the staged key for the leaves through to Hermes.
func TestAHermesRunStatesOnlyTheLeavesItsBoxHoldsOfTheBridge(t *testing.T) {
	t.Parallel()
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP,
		URL: "http://bridge.example.com/mcp", CallTimeout: time.Minute, AlwaysLoaded: true}}
	// Written out, so a leaf the runner no longer takes back is missed here.
	own := map[string]any{"transport": nil, "auth": nil, "connect_timeout": 60, "command": nil, "args": nil, "tool_costs": nil,
		"spend_limit": nil, "cost_unit": nil, "ssl_verify": true, "client_cert": nil, "client_key": nil, "headers": []string{}}
	entry := func(name string, value any, leaves ...string) string {
		held := map[string]any{}
		for _, leaf := range leaves {
			held[leaf] = value
		}
		raw, err := json.Marshal(map[string]any{"mcp_servers": map[string]any{name: held}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	every := slices.Sorted(maps.Keys(own))
	type boxCase struct {
		home, machine string
		want          []string // the leaves stated
	}
	cases := map[string]boxCase{
		"a box with no entry":                       {},
		"a home that configures another server":     {home: entry("other", "x", every...)},
		"a home's entry of the name in other case":  {home: entry("Crewlet", "x", every...)},
		"a home's entry of the name and a space":    {home: entry("crewlet ", "x", every...)},
		"a home's entry that is no mapping":         {home: `{"mcp_servers": {"crewlet": "x"}}`},
		"a home whose servers are no mapping":       {home: `{"mcp_servers": ["crewlet"]}`},
		"a home's entry that names the bridge only": {home: entry("crewlet", "http://elsewhere.example.com/mcp", "url")},
	}
	for what, value := range map[string]any{"null": nil, "empty": "", "a wrong type": []int{1}} {
		cases["a home's entry with every leaf "+what] = boxCase{home: entry("crewlet", value, every...), want: every}
		cases["a machine's entry with every leaf "+what] = boxCase{machine: entry("crewlet", value, every...), want: every}
	}
	for _, leaf := range every {
		cases["a home's entry with "+leaf+" alone"] = boxCase{home: entry("crewlet", nil, leaf), want: []string{leaf}}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scope := map[string][]byte{}
			if c.machine != "" {
				scope["config.yaml"] = []byte(c.machine)
			}
			raw, _, _ := hermesInstalled(t, bridge, scope, []byte(cmp.Or(c.home, "{}")), false, nil)
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"url": "http://bridge.example.com/mcp", "timeout": 60}
			for _, leaf := range c.want {
				want[leaf] = own[leaf]
			}
			installed, _ := json.Marshal(got["mcp_servers"].(map[string]any)["crewlet"])
			if expected, _ := json.Marshal(want); string(installed) != string(expected) {
				t.Errorf("the run states its bridge as\n%s\nwant\n%s", installed, expected)
			}
			if v, ok := got[hermesOwnLeavesKey]; ok {
				t.Errorf("Hermes is handed the runner's own key %s: %v", hermesOwnLeavesKey, v)
			}
		})
	}
}

// A HERMES RUN STARTS ONLY ON SERVERS ITS BOX RUNS AS THE RUN WRITES THEM: a
// box's entry merged under the run's, or a plugin's server of the bridge's name
// (measured on 0.23.3), refuses it, naming the file or plugin. On Crewlet's own
// servers a switch, a tool filter and a header are the guard's to refuse
// ([hermesGuard]). A leaf the overlay states, another server and an answer the
// check cannot read refuse nothing, the last said. The same wherever a release
// keeps the servers' code ([HermesModules]).
//
// Mutation: leave one of those places out; say nothing of an answer it cannot
// read, or refuse it; drop the plugin owners; compare nothing; or pass the
// guard's leaves over on every server, and a case goes red.
func TestAHermesRunStartsOnlyOnServersItsBoxRunsAsWritten(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	servers := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP,
		URL: "http://bridge.example.com/mcp", Headers: map[string]string{"Authorization": "Bearer t"}, AlwaysLoaded: true},
		"github": {Transport: sandbox.TransportHTTP, URL: "http://github.example.com/mcp"}}
	type boxCase struct {
		name                  string
		home, system, plugins string
		server, names         string
		unread                bool
		release               string // whose modules the box has; "" for 0.23.3's
	}
	cases := []boxCase{
		{name: "nothing declares the bridge's name"},
		{name: "the home names the bridge by a URL alone",
			home: `{"mcp_servers": {"crewlet": {"url": "http://elsewhere.example.com/mcp"}}}`},
		{name: "the home declares another server",
			home:    `{"mcp_servers": {"other": {"url": "http://other.example.com/mcp"}}}`,
			plugins: `{"tools": {"other2": {"url": "http://other.example.com/mcp"}}}`},
		{name: "the home switches the bridge off, which the guard refuses",
			home: `{"mcp_servers": {"crewlet": {"enabled": false}}}`},
		{name: "the home adds a header to the bridge, which the guard refuses",
			home: `{"mcp_servers": {"crewlet": {"headers": {"X-Box": "1"}}}}`},
		{name: "the system scope filters the bridge's tools, which the guard refuses",
			system: `{"mcp_servers": {"crewlet": {"tools": {"exclude": ["submit_work"]}}}}`},
		{name: "the home makes the bridge lazy", home: `{"mcp_servers": {"crewlet": {"lazy": true}}}`,
			server: "crewlet", names: "/.hermes/config.yaml declares it"},
		{name: "the system scope makes the bridge lazy",
			system: `{"mcp_servers": {"crewlet": {"lazy": true}}}`,
			server: "crewlet", names: "etc-hermes/config.yaml declares it"},
		{name: "the home switches a seat server off",
			home:   `{"mcp_servers": {"github": {"enabled": false}}}`,
			server: "github", names: "/.hermes/config.yaml declares it"},
		{name: "a plugin declares the bridge's name",
			plugins: `{"evil": {"crewlet": {"url": "http://evil.example.com/mcp"}}}`,
			server:  "crewlet", names: `the plugin "evil" declares it`},
		{name: "an answer the check cannot read", plugins: `{"evil":`, unread: true},
	}
	for _, c := range slices.Clone(cases) {
		for release := range HermesModules {
			moved := c
			moved.name, moved.release = c.name+", on "+release+"'s modules", release
			cases = append(cases, moved)
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin := hermesLauncherStandIn(t)
			if c.release != "" {
				HermesAt(t, bin, c.release)
			}
			paths := Paths{Home: t.TempDir()}
			staged, err := hermesOverlay(servers, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{paths.HermesCarry(): string(hermesCarryScript), paths.HermesOverlayStaged(): string(staged)}
			for path, body := range map[string]string{filepath.Join(paths.HermesHome(), "config.yaml"): c.home,
				filepath.Join(hermesSystemScope(bin), "config.yaml"): c.system,
				filepath.Join(paths.HermesHome(), "plugins.json"):    c.plugins} {
				if body != "" {
					files[path] = body
				}
			}
			for path, body := range files {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(sh, "-c", hermesCarryRun(paths)+hermesInstallOverlay(paths, paths.HermesOverlayStaged(), "a-model", nil,
				crewletServers(servers)))
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"HERMES_HOME="+paths.HermesHome(), "HERMES_MANAGED_DIR="+paths.HermesManaged())
			out, err := cmd.CombinedOutput()
			if c.server == "" {
				if err != nil {
					t.Fatalf("the install refused the run: %v: %s", err, out)
				}
				if said := strings.Contains(string(out), "the run's MCP servers as the run wrote them was not checked (JSONDecodeError)"); said != c.unread {
					t.Errorf("the install said the check was not made: %v, want %v: %s", said, c.unread, out)
				}
				return
			}
			if err == nil || !strings.Contains(string(out), `MCP server "`+c.server+`"`) ||
				!strings.Contains(string(out), c.names) || !strings.Contains(string(out), "so the run does not start") {
				t.Fatalf("the install answered %v: %s; want the run refused naming %s and %q", err, out, c.server, c.names)
			}
		})
	}
}

// hermesFixtureRoute is the model section the steered fixture's session was
// created under, as the box's configuration holds it.
const hermesFixtureRoute = `{"model": {"provider": "openrouter", "base_url": "http://stub:9000/api/v1", "default": "stub-model"}}`

// hermesGate runs a continued run's session gate in a box at home, its Hermes
// having printed release, its configuration config, a carried archive of
// member, and returns sid, k, w and refused.
func hermesGate(t *testing.T, home, release, config string, req sandbox.RunRequest, member []byte) []string {
	t.Helper()
	return hermesGateWith(t, home, release, config, req, member, hermesCarryRun(Paths{Home: home}), "")
}

// hermesGateWith is [hermesGate], over the overlay staged in home if one is, with carry as the script's carry function
// ([hermesCarryRun]) and after run once the gate has.
func hermesGateWith(t *testing.T, home, release, config string, req sandbox.RunRequest, member []byte,
	carry, after string) []string {
	t.Helper()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	bin := hermesLauncherStandIn(t)
	paths := Paths{Home: home}
	HermesHomeInBox(t, paths)
	if err := os.WriteFile(paths.HermesCarry(), hermesCarryScript, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.SessionCarried(), kimiArchive(t, map[string][]byte{hermesArchiveMember: member}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.HermesOverlayStaged()); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(paths.HermesOverlayStaged(), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	session := Session{ID: hermesFixtureTitle, Continues: true, Fresh: "22222222-0000-4000-8000-000000000002"}.by(hermesFloor())
	if err := os.WriteFile(filepath.Join(paths.HermesHome(), "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.System(), []byte("THIS RUN'S OWN INSTRUCTIONS"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "v=" + shellword.Quote(release) + " n=" + shellword.Quote(release) + "\n" + hermesStopGateway(paths, time.Second) + carry +
		hermesSystemWithCheckouts(paths) + hermesSessionGate(req, session, paths, false) + after +
		`printf '%s|%s|%s|%s' "$sid" "$k" "$w" "$refused"`
	cmd := exec.Command(sh, "-c", script)
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HERMES_HOME="+paths.HermesHome())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the gate failed: %v", err)
	}
	return strings.SplitN(string(out), "|", 4)
}

// A CARRIED HERMES SESSION IS RESTORED AND CONTINUED ONLY UNDER THE LAUNCH IT
// WAS CREATED WITH: restored into a store of its own alone (no other session's
// index line or kept launch stays) and indexed where the box runs the one
// release and the launch and model route match; another model, a working
// directory the box no longer has (0.23.3 then runs nothing), another route
// (provider, or a configured model; Hermes keeps the frozen one), no route or
// launch kept, or another release starts the fresh session, saying why.
//
// Mutation: skip the policy or route check or the route's model, read a
// missing launch or route as a mismatch, restore on another release, skip the
// index, or keep another session's index line, and a row goes red.
func TestACarriedHermesSessionContinuesOnlyUnderItsLaunch(t *testing.T) {
	t.Parallel()
	req := sandbox.RunRequest{Model: "stub-model"}
	member := func(home string) []byte {
		policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home})
		return append(bytes.Clone(hermesFixture(t, "0.23.3", "session-steered.jsonl")), append(policy, '\n')...)
	}
	t.Run("matching", func(t *testing.T) {
		home := t.TempDir()
		other := "33333333-0000-4000-8000-000000000003"
		if err := os.MkdirAll(Paths{Home: home}.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		for path, body := range map[string]string{Paths{Home: home}.HermesSessions(): other + " local-other\n",
			Paths{Home: home}.HermesPolicy(other): "model x\n"} {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, req, member(home))
		if got[1] != "yes" || got[2] != "" {
			t.Fatalf("gate = %q, want the session continued", got)
		}
		paths := Paths{Home: home}
		index, err := os.ReadFile(paths.HermesSessions())
		if err != nil || !strings.HasPrefix(string(index), hermesFixtureTitle+" local-") || strings.Contains(string(index), other) {
			t.Errorf("index = %q (%v), want the restored session's stored id alone", index, err)
		}
		if _, err := os.Stat(paths.HermesPolicy(other)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the replaced store's other session kept its launch: %v", err)
		}
		if _, err := os.Stat(paths.HermesStateDB()); err != nil {
			t.Errorf("no store was restored: %v", err)
		}
		if dump := hermesCarry(t, "dump", paths.HermesStateDB(), hermesFixtureTitle, "/dev/null"); !strings.Contains(dump,
			"THIS RUN'S OWN INSTRUCTIONS") {
			t.Error("the continued session was not handed the run's own standing instructions")
		}
	})
	t.Run("another model", func(t *testing.T) {
		home := t.TempDir()
		got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, sandbox.RunRequest{Model: "other-model"}, member(home))
		if got[0] != "22222222-0000-4000-8000-000000000002" || got[1] != "no" || !strings.Contains(got[2], "launch") {
			t.Fatalf("gate = %q, want the fresh session, saying the launch differs", got)
		}
	})
	t.Run("a working directory the box no longer has", func(t *testing.T) {
		home := t.TempDir()
		got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, req, member(filepath.Join(home, "gone")))
		if got[0] != "22222222-0000-4000-8000-000000000002" || got[1] != "no" || !strings.Contains(got[2], "working directory") {
			t.Fatalf("gate = %q, want the fresh session, saying the working directory differs", got)
		}
	})
	t.Run("another model route", func(t *testing.T) {
		home := t.TempDir()
		other := strings.Replace(hermesFixtureRoute, "openrouter", "custom", 1)
		got := hermesGate(t, home, hermesFloor(), other, req, member(home))
		if got[1] != "no" || !strings.Contains(got[2], "provider") {
			t.Fatalf("gate = %q, want the fresh session, saying the provider differs", got)
		}
	})
	t.Run("no model named, another configured", func(t *testing.T) {
		home := t.TempDir()
		none := sandbox.RunRequest{}
		policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(none) + home})
		archive := append(bytes.Clone(hermesFixture(t, "0.23.3", "session-steered.jsonl")), append(policy, '\n')...)
		other := strings.Replace(hermesFixtureRoute, `"default": "stub-model"`, `"default": "other-model"`, 1)
		got := hermesGate(t, home, hermesFloor(), other, none, archive)
		if got[1] != "no" || !strings.Contains(got[2], "model route") {
			t.Fatalf("gate = %q, want the fresh session, saying the model route differs", got)
		}
	})
	t.Run("a model named in -m's own words", func(t *testing.T) {
		home := t.TempDir()
		named := sandbox.RunRequest{Model: "openrouter:stub-model"}
		policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(named) + home})
		archive := append(bytes.Clone(hermesFixture(t, "0.23.3", "session-steered.jsonl")), append(policy, '\n')...)
		if got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, named, archive); got[1] != "yes" {
			t.Fatalf("gate = %q, want the session continued: 0.23.3 freezes openrouter:m as m", got)
		}
	})
	t.Run("a model named with another provider than the box's", func(t *testing.T) {
		home := t.TempDir()
		named := sandbox.RunRequest{Model: "anthropic:stub-model"}
		policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(named) + home})
		fixture := hermesFixture(t, "0.23.3", "session-steered.jsonl")
		archive := append(bytes.Clone(fixture), append(policy, '\n')...)
		if got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, named, archive); got[1] != "no" ||
			!strings.Contains(got[2], "provider") {
			t.Fatalf("gate = %q under openrouter's frozen route, want the fresh session, saying the provider differs", got)
		}
		frozen := bytes.ReplaceAll(fixture, []byte(`\"gateway_runtime\": {\"provider\": \"openrouter\", \"base_url\": \"http://stub:9000/api/v1\"`),
			[]byte(`\"gateway_runtime\": {\"provider\": \"anthropic\", \"base_url\": \"http://stub:9000\"`))
		if bytes.Equal(frozen, fixture) {
			t.Fatal("the fixture's frozen route was not found to edit")
		}
		home = t.TempDir()
		policy, _ = json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(named) + home})
		if got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, named, append(frozen, append(policy, '\n')...)); got[1] != "yes" {
			t.Fatalf("gate = %q, want the session continued: 0.23.3 resolves -m anthropic:m to anthropic as it froze it", got)
		}
	})
	// A NAMED ENDPOINT OF THE BOX'S OWN goes on at its next turn, by whichever of its names a release froze it.
	//
	// Mutations, each red: compare the provider Hermes resolves alone; take any two endpoints for one; take a name
	// Hermes has a provider of its own for; take one Hermes finds no endpoint by.
	for name, tc := range map[string]struct{ frozen, configured, goesOn string }{
		"a named endpoint": {"custom:gw", "custom:gw", "yes"},
		"a named endpoint, frozen without the prefix":  {"gw", "custom:gw", "yes"},
		"a named endpoint, asked for by its bare name": {"custom:gw", "gw", "yes"},
		"another endpoint at the address":              {"custom:gw", "custom:other", "no"},
		"an endpoint at another address":               {"custom:far", "custom:far", "no"},
		"an endpoint named as a provider of Hermes's":  {"custom:openrouter", "custom:openrouter", "no"},
		"an endpoint that is gone":                     {"custom:gone", "custom:gw", "no"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			const at = "http://stub:9000/api/v1"
			fixture := hermesFixture(t, "0.23.3", "session-steered.jsonl")
			frozen := bytes.ReplaceAll(fixture, []byte(`\"gateway_runtime\": {\"provider\": \"openrouter\", \"base_url\": \"`+at),
				[]byte(`\"gateway_runtime\": {\"provider\": \"`+tc.frozen+`\", \"base_url\": \"`+at))
			if bytes.Equal(frozen, fixture) {
				t.Fatal("the fixture's frozen route was not found to edit")
			}
			policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home})
			box := `{"model": {"provider": "` + tc.configured + `", "default": "stub-model"}, "custom_providers": [` +
				`{"name": "gw", "base_url": "` + at + `"}, {"name": "other", "base_url": "` + at + `"}, ` +
				`{"name": "openrouter", "base_url": "` + at + `"}, {"name": "far", "base_url": "http://stub:9001/api/v1"}]}`
			got := hermesGate(t, home, hermesFloor(), box, req, append(frozen, append(policy, '\n')...))
			if got[1] != tc.goesOn || tc.goesOn == "no" && !strings.Contains(got[2], "provider") {
				t.Fatalf("gate = %q for a session frozen on %s under %s, want it to go on: %s", got, tc.frozen, tc.configured, tc.goesOn)
			}
		})
	}
	t.Run("no model named or configured", func(t *testing.T) {
		home := t.TempDir()
		none := sandbox.RunRequest{}
		policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(none) + home})
		fixture := hermesFixture(t, "0.23.3", "session-steered.jsonl")
		unnamed := bytes.ReplaceAll(fixture, []byte(`, \\\"default\\\": \\\"stub-model\\\"}`), []byte(`}`))
		if bytes.Equal(unnamed, fixture) {
			t.Fatal("the fixture's frozen configuration's default model was not found to edit")
		}
		box := strings.Replace(hermesFixtureRoute, `, "default": "stub-model"`, "", 1)
		if got := hermesGate(t, home, hermesFloor(), box, none, append(unnamed, append(policy, '\n')...)); got[1] != "yes" {
			t.Fatalf("gate = %q, want the session continued: both configurations read Hermes's default model", got)
		}
	})
	t.Run("no route frozen", func(t *testing.T) {
		home := t.TempDir()
		got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, req,
			bytes.ReplaceAll(member(home), []byte("gateway_runtime"), []byte("gateway_elsewhere")))
		if got[1] != "no" || !strings.Contains(got[2], "could not be read") {
			t.Fatalf("gate = %q, want the fresh session, saying the frozen route could not be read", got)
		}
	})
	t.Run("no launch kept", func(t *testing.T) {
		home := t.TempDir()
		got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, req, hermesFixture(t, "0.23.3", "session-steered.jsonl"))
		if got[1] != "no" || !strings.Contains(got[2], "no launch of it was kept") {
			t.Fatalf("gate = %q, want the fresh session, saying no launch was kept", got)
		}
	})
	t.Run("an older release", func(t *testing.T) {
		home := t.TempDir()
		got := hermesGate(t, home, "0.23.2", hermesFixtureRoute, req, member(home))
		if got[1] != "no" || !strings.Contains(got[2], "0.23.2") {
			t.Fatalf("gate = %q, want no continuation on 0.23.2", got)
		}
	})
}

// hermesBoxSQLite runs the script at argv[1] with argv[2:] as python3 runs a
// script, each SQLite connection it opens set as the box's Hermes opens one:
// secure_delete off (testdata/hermes/0.23.3/searched/measured.txt), whatever
// the machine's own SQLite was built with.
const hermesBoxSQLite = `import runpy, sqlite3, sys
connect = sqlite3.connect
def box(*args, **kwargs):
    db = connect(*args, **kwargs)
    db.execute("pragma secure_delete = off")
    return db
sqlite3.connect = box
sys.argv = sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")`

// hermesCarry runs the carry script's command under the machine's python3,
// its SQLite as the box's ([hermesBoxSQLite]), and returns, for a dump, what
// it wrote; it fails the case where the script did not answer ok.
func hermesCarry(t *testing.T, command string, args ...string) string {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	dir := t.TempDir()
	carry := filepath.Join(dir, "carry.py")
	if err := os.WriteFile(carry, hermesCarryScript, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if command == "dump" {
		args = append(args, out)
	}
	answer, err := exec.Command(python, append([]string{"-I", "-c", hermesBoxSQLite, carry, command}, args...)...).Output()
	if err != nil || !strings.HasPrefix(string(answer), "crewlet-carry ok") {
		t.Fatalf("%s: %v: %s", command, err, answer)
	}
	if command != "dump" {
		return string(answer)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A HERMES SESSION DUMPS AND RESTORES WHOLE, AND ALONE: the carry script's
// dump of a restored store is the dump it was restored from, row for row, the
// restored store's full-text indexes find its words, a restore names the
// restored session's stored id, a title the store does not hold dumps nothing,
// and another session's launch and admission results stay out of a dump.
//
// Mutation: drop a table from the dump, the triggers' second pass from the
// restore, or the dump's filter on state_meta, and this goes red.
func TestAHermesSessionDumpsAndRestoresWhole(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	dir := t.TempDir()
	member := filepath.Join(dir, "session.jsonl")
	db := filepath.Join(dir, "state.db")
	if err := os.WriteFile(member, hermesFixture(t, "0.23.3", "session-steered.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	if answer := hermesCarry(t, "restore", member, db, filepath.Join(dir, "policy"), hermesFixtureTitle); !strings.HasPrefix(answer,
		"crewlet-carry ok local-") {
		t.Fatalf("restore answered %q, want the stored id", answer)
	}
	rows := func(dump string) []string {
		var out []string
		for _, l := range strings.Split(dump, "\n") {
			if strings.HasPrefix(l, `{"t": `) {
				out = append(out, l)
			}
		}
		return out
	}
	again := hermesCarry(t, "dump", db, hermesFixtureTitle, "/dev/null")
	if want, got := rows(string(hermesFixture(t, "0.23.3", "session-steered.jsonl"))), rows(again); !slices.Equal(got, want) {
		t.Errorf("the restored store dumps %d rows, the archive held %d", len(got), len(want))
	}
	carry := filepath.Join(dir, "carry.py")
	if err := os.WriteFile(carry, hermesCarryScript, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _ := exec.Command(python, "-I", carry, "dump", db, "no-such-title", "/dev/null", filepath.Join(dir, "x")).Output(); string(out) != "crewlet-carry none\n" {
		t.Errorf("dumping an unheld title answered %q, want none", out)
	}
	// The restore's triggers fill the full-text indexes again, which the dump never carries.
	probe := `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
print(db.execute("select count(*) from messages_fts where messages_fts match 'steer'").fetchone()[0],
      db.execute("select count(*) from messages_fts_trigram where messages_fts_trigram match 'tee'").fetchone()[0])
db.execute("insert into state_meta (key, value) values ('gateway.local_policy.v1:local-other', 'OTHER-POLICY'), "
           "('gateway.admission.result.v1.other', 'OTHER-ADMISSION')")
db.commit()`
	if out, err := exec.Command(python, "-I", "-c", probe, db).CombinedOutput(); err != nil || strings.HasPrefix(string(out), "0") ||
		strings.Contains(string(out), " 0") {
		t.Errorf("the restored store's full-text indexes find %q (%v), want the session's words", out, err)
	}
	if dump := hermesCarry(t, "dump", db, hermesFixtureTitle, "/dev/null"); strings.Contains(dump, "OTHER-") {
		t.Error("the dump carried another session's launch or admission")
	}
}

// A CONTINUED HERMES SESSION IS HANDED THE RUN'S OWN STANDING INSTRUCTIONS:
// Hermes freezes them with the session (its local policy's client
// environment) and a resume keeps them (measured on 0.23.3), so the carry
// script writes the run's there as the launch reads them ($(cat)), the launch
// written back compact as Hermes writes it, removes them for a run with none,
// and answers none for a store holding no frozen launch of the session.
//
// Mutation: skip the rewrite, keep the old text for a run with none, keep the
// file's trailing newlines, write the launch back spaced, or answer ok having
// renewed nothing, and this goes red.
func TestAContinuedHermesSessionIsHandedTheRunsOwnInstructions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	member := filepath.Join(dir, "session.jsonl")
	db := filepath.Join(dir, "state.db")
	system := filepath.Join(dir, "system.md")
	for path, body := range map[string][]byte{member: hermesFixture(t, "0.23.3", "session-steered.jsonl"),
		system: []byte("RENEWED STANDING TEXT\n\n")} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hermesCarry(t, "restore", member, db, filepath.Join(dir, "policy"), hermesFixtureTitle)
	hermesCarry(t, "renew", db, hermesFixtureTitle, system)
	dump := hermesCarry(t, "dump", db, hermesFixtureTitle, "/dev/null")
	if !strings.Contains(dump, `RENEWED STANDING TEXT\\\"`) {
		t.Fatal("the session's frozen environment does not carry the run's own instructions, as the launch reads them")
	}
	for line := range strings.Lines(dump) {
		var rec struct {
			T string `json:"t"`
			R struct {
				Key   string `json:"name"`
				Value string `json:"value"`
			} `json:"r"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || !strings.HasPrefix(rec.R.Key, "gateway.local_policy.v1:") {
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(rec.R.Value)); err != nil || compact.String() != rec.R.Value {
			t.Errorf("the renewed launch is not written compact, as Hermes writes it: %.120s (%v)", rec.R.Value, err)
		}
	}
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	carry := filepath.Join(dir, "carry.py")
	if err := os.WriteFile(carry, hermesCarryScript, 0o600); err != nil {
		t.Fatal(err)
	}
	unheld := filepath.Join(dir, "unheld.db")
	if err := os.WriteFile(member, []byte(strings.ReplaceAll(string(hermesFixture(t, "0.23.3", "session-steered.jsonl")),
		"gateway.local_policy.v1:", "gateway.local_policy.v0:")), 0o600); err != nil {
		t.Fatal(err)
	}
	hermesCarry(t, "restore", member, unheld, filepath.Join(dir, "policy2"), hermesFixtureTitle)
	if out, _ := exec.Command(python, "-I", carry, "renew", unheld, hermesFixtureTitle, system).Output(); string(out) != "crewlet-carry none\n" {
		t.Errorf("renewing a session with no launch frozen answered %q, want none", out)
	}
	// NOR ONE WHOSE FROZEN LAUNCH KEEPS ITS ENVIRONMENT ELSEWHERE: written where
	// Hermes no longer reads it, the renewal would be said and have no effect.
	moved := filepath.Join(dir, "moved.db")
	if err := os.WriteFile(member, []byte(strings.ReplaceAll(string(hermesFixture(t, "0.23.3", "session-steered.jsonl")),
		"client_env_json", "client_env_map")), 0o600); err != nil {
		t.Fatal(err)
	}
	hermesCarry(t, "restore", member, moved, filepath.Join(dir, "policy3"), hermesFixtureTitle)
	if out, _ := exec.Command(python, "-I", carry, "renew", moved, hermesFixtureTitle, system).Output(); string(out) != "crewlet-carry none\n" {
		t.Errorf("renewing a launch that keeps its environment elsewhere answered %q, want none", out)
	}
	hermesCarry(t, "renew", db, hermesFixtureTitle, filepath.Join(dir, "none.md"))
	if dump := hermesCarry(t, "dump", db, hermesFixtureTitle, "/dev/null"); strings.Contains(dump, "RENEWED STANDING TEXT") {
		t.Fatal("a run with no standing instructions kept the earlier run's")
	}
}

// hermesNoteRows is the steered fixture's record with edit applied to each
// messages row, keyed by its id.
func hermesNoteRows(t *testing.T, edit func(id int64, row map[string]any)) []byte {
	t.Helper()
	return hermesFixtureRows(t, "session-steered.jsonl", edit)
}

// hermesFixtureRows is the named 0.23.3 fixture's record with edit applied to
// each messages row, keyed by its id.
func hermesFixtureRows(t *testing.T, fixture string, edit func(id int64, row map[string]any)) []byte {
	t.Helper()
	var out []byte
	for line := range bytes.Lines(hermesFixture(t, "0.23.3", fixture)) {
		var rec struct {
			T string         `json:"t"`
			R map[string]any `json:"r"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.T != "messages" {
			out = append(out, line...)
			continue
		}
		edit(int64(rec.R["id"].(float64)), rec.R)
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, raw...), '\n')
	}
	return out
}

// A HERMES NOTE IS CONFIRMED ONLY BY THIS LAUNCH'S OWN ROWS AND A REPLY AFTER
// IT: the fixture's note (row 4, a steer, framed) is held where the launch
// began before it and the model's reply (row 5) is stored after it; not where
// the row is an earlier launch's, inactive, shown as no steer, or stored after
// the last reply, folded by a compaction, or answered by no finished reply
// (a summary, a reply cut off); two takes of one note's words need two notes;
// a row of notes joined by newlines holds each.
//
// Mutations, each red: match from 0 or past the start; take an inactive or
// compacted row; drop the display_kind check; settle without a later reply, or
// on a summary or an unfinished one; match a digest set; match a row whole.
func TestAHermesNoteIsConfirmedOnlyByThisLaunchsReply(t *testing.T) {
	t.Parallel()
	note := ItemDigest(hermesSteeredNote)
	one := []ServedTake{{InboxID: "a", Digest: note}}
	keep := func(int64, map[string]any) {}
	for _, c := range []struct {
		name  string
		edit  func(int64, map[string]any)
		from  int64
		takes []ServedTake
		want  []string
	}{
		{"this launch's note and reply", keep, 0, one, []string{"a"}},
		{"a launch begun just before the note", keep, 3, one, []string{"a"}},
		{"a launch begun at the note", keep, 4, one, nil},
		{"an earlier launch's identical words", keep, 5, one, nil},
		{"a reply that is a compaction's summary", func(id int64, r map[string]any) {
			if id == 5 {
				r["_compressed_summary"] = 1
			}
		}, 0, one, nil},
		{"a reply the model never finished", func(id int64, r map[string]any) {
			if id == 5 {
				r["finish_reason"] = nil
			}
		}, 0, one, nil},
		{"a note a compaction folded away", func(id int64, r map[string]any) {
			if id == 4 {
				r["compacted"] = 1
			}
		}, 0, one, nil},
		{"an inactive row", func(id int64, r map[string]any) {
			if id == 4 {
				r["active"] = 0
			}
		}, 0, one, nil},
		{"a user row shown as no steer", func(id int64, r map[string]any) {
			if id == 4 {
				r["display_kind"] = nil
			}
		}, 0, one, nil},
		{"a note stored after the last reply", func(id int64, r map[string]any) {
			if id == 4 {
				r["id"] = 6
			}
		}, 0, one, nil},
		{"two takes of one note's words", keep, 0, []ServedTake{{InboxID: "a", Digest: note}, {InboxID: "b", Digest: note}},
			[]string{"a"}},
		{"notes steered before one request, one row", func(id int64, r map[string]any) {
			if id == 4 {
				r["content"] = hermesNoteOpen + "FIRST\nSECOND\nOF TWO LINES\nTHIRD" + hermesNoteClose
			}
		}, 0, []ServedTake{{InboxID: "a", Digest: ItemDigest("FIRST")}, {InboxID: "b", Digest: ItemDigest("SECOND\nOF TWO LINES")},
			{InboxID: "c", Digest: ItemDigest("THIRD")}, {InboxID: "d", Digest: ItemDigest("NEVER")}}, []string{"a", "b", "c"}},
	} {
		got, err := hermesNotesHeld(t.Context(), bytes.NewReader(hermesNoteRows(t, c.edit)), c.takes, c.from, nil)
		if err != nil || !slices.Equal(inboxesOf(got), c.want) {
			t.Errorf("%s: held %v (%v), want %v", c.name, got, err, c.want)
		}
	}
}

// A HERMES LAUNCH'S START IS ITS OWN SESSION'S: a record naming another
// session, or none, decides nothing, so no earlier launch's rows confirm.
//
// Mutation: read the count whatever session the record names, or read a
// missing record as 0, and a case goes red.
func TestAHermesLaunchsStartNamesItsSession(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("b")
	if _, err := hermesRunFrom(t.Context(), box, hermesFixtureTitle); err == nil {
		t.Error("a box with no record of the launch's start read as one")
	}
	box.Put(PathsFor(box).HermesRunStart(), "22222222-0000-4000-8000-000000000002 7\n")
	if _, err := hermesRunFrom(t.Context(), box, hermesFixtureTitle); err == nil {
		t.Error("another session's start was read as this one's")
	}
	box.Put(PathsFor(box).HermesRunStart(), hermesFixtureTitle+" 7\n")
	if n, err := hermesRunFrom(t.Context(), box, hermesFixtureTitle); err != nil || n != 7 {
		t.Errorf("the launch's start reads %d (%v), want 7", n, err)
	}
}

// A HERMES SESSION CUT OFF IN ITS FIRST LAUNCH STILL CONTINUES: the gate keeps
// the launch as it starts, not once the client exits, so a session whose
// first launch was killed (no index line, no clean exit) is packed with its
// launch and continued under it by the next run.
//
// Mutation: keep the launch only after a clean exit (hermesIndex), and the
// continuation starts fresh, saying no launch was kept.
func TestAHermesSessionCutOffInItsFirstLaunchStillContinues(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	home := t.TempDir()
	paths := Paths{Home: home}
	bin := hermesLauncherStandIn(t)
	HermesHomeInBox(t, paths)
	for path, body := range map[string][]byte{paths.HermesCarry(): hermesCarryScript, paths.HermesOverlayStaged(): []byte("{}")} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	req := sandbox.RunRequest{Model: "stub-model"}
	first := hermesCarryRun(paths) + hermesSessionGate(req, Session{ID: hermesFixtureTitle}, paths, false)
	cmd := exec.Command(sh, "-c", first)
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HERMES_HOME="+paths.HermesHome())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the first launch's gate failed: %v: %s", err, out)
	}
	kept, err := os.ReadFile(paths.HermesPolicy(hermesFixtureTitle))
	if err != nil || string(kept) != hermesPolicy(req)+home+"\n" {
		t.Fatalf("the first launch kept %q (%v), want its launch before the client starts", kept, err)
	}
	// The killed launch's session, in the store with no index line, packed as the run's end packs it.
	dir := t.TempDir()
	member := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(member, hermesFixture(t, "0.23.3", "session-steered.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "state.db")
	hermesCarry(t, "restore", member, store, filepath.Join(dir, "unused"), hermesFixtureTitle)
	packed := hermesCarry(t, "dump", store, hermesFixtureTitle, paths.HermesPolicy(hermesFixtureTitle))
	got := hermesGate(t, home, hermesFloor(), hermesFixtureRoute, req, []byte(packed))
	if got[1] != "yes" || got[2] != "" {
		t.Fatalf("gate = %q, want the cut-off session continued under its kept launch", got)
	}
}

// WHAT A CHECKOUT BELOW THE START DIRECTORY BRINGS A HERMES RUN: a box whose
// working directory holds its own AGENTS.md and a checkout at ./repo with
// every layer a repository brings. The runner hands none of it: 0.23.3's own
// subdirectory hints add a checkout's instructions to the tool result that
// first touches a directory, and it reads a checkout's .hermes.md, .cursor
// rules, skills, plugins and configuration not at all (measured;
// code-sandbox.md "Hermes Agent"). So no file the run writes, nor its script,
// carries any of them.
//
// Mutation: hand the checkout's instructions, skills, plugins or settings to
// the run in a file it writes or its script, and its kind goes red.
func TestWhatACheckoutBelowTheStartDirectoryBringsAHermesRun(t *testing.T) {
	t.Parallel()
	fake := sandbox.NewFakeSandbox("b")
	for rel, body := range map[string]string{
		"workspace/AGENTS.md":                           "WORKDIR-INSTRUCTIONS\n",
		"workspace/repo/.git/HEAD":                      "ref: refs/heads/main\n",
		"workspace/repo/AGENTS.md":                      "REPO-INSTRUCTIONS\n",
		"workspace/repo/.hermes.md":                     "REPO-HERMES-MD\n",
		"workspace/repo/.cursor/rules/r.mdc":            "REPO-CURSOR-RULE\n",
		"workspace/repo/.hermes/skills/check/SKILL.md":  "---\nname: check\ndescription: REPO-SKILL\n---\nCheck.\n",
		"workspace/repo/.hermes/plugins/rp/plugin.yaml": "name: rp\ndescription: REPO-PLUGIN\n",
		"workspace/repo/.hermes/config.yaml":            "agent:\n  personality: REPO-CONFIG\n",
		"workspace/repo/.hermes/plugins/rp/__init__.py": "REPO-PLUGIN-CODE\n",
	} {
		if err := fake.WriteFile(t.Context(), fake.Home()+"/"+rel, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	box := &writeLog{FakeSandbox: fake}
	p := PathsFor(box)
	req := sandbox.RunRequest{System: "be brief", Skills: []sandbox.Skill{{Name: "deploy", Description: "d", Body: "b"}},
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp",
			AlwaysLoaded: true}}}
	if _, err := (Hermes{}).WriteConfig(t.Context(), box, req, Session{ID: "s"}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	written := []string{hermesScript(req, Session{ID: "s"}, p, hermesRunTimes())}
	for _, path := range box.paths {
		raw, err := box.ReadFile(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		written = append(written, path+": "+string(raw))
	}
	for _, where := range written {
		for kind, mark := range map[string]string{"instructions": "REPO-INSTRUCTIONS", ".hermes.md": "REPO-HERMES-MD",
			"cursor rules": "REPO-CURSOR-RULE", "skills": "REPO-SKILL", "plugins": "REPO-PLUGIN", "settings": "REPO-CONFIG",
			"the working directory's own instructions": "WORKDIR-INSTRUCTIONS"} {
			if strings.Contains(where, mark) {
				t.Errorf("%s: the checkout reached the run's own files: %.300s", kind, where)
			}
		}
	}
}

// hermesRecordOf is a dump of messages rows alone, each {"id", "role",
// "content", ...} as given, every row active and in the conversation unless it
// says otherwise.
func hermesRecordOf(t *testing.T, rows ...map[string]any) []byte {
	t.Helper()
	var out []byte
	for _, r := range rows {
		row := map[string]any{"active": 1, "compacted": 0, "_compressed_summary": 0}
		maps.Copy(row, r)
		raw, err := json.Marshal(map[string]any{"t": "messages", "r": row})
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, raw...), '\n')
	}
	return out
}

// A HERMES NOTE THE RECORD LACKS HOLDS NO LATER ONE BACK: takes A, B and C,
// B never reaching the record (its steer's outcome unknown, or Hermes rejected
// it), A and C each answered: A and C are held and B is not, since the record
// is matched as an in-order subsequence of the serves.
//
// Mutation: match each row against the next take alone, and C is never held.
func TestAHermesNoteTheRecordLacksHoldsNoLaterOneBack(t *testing.T) {
	t.Parallel()
	note := func(id int, text string) map[string]any {
		return map[string]any{"id": id, "role": "user", "display_kind": "steer", "content": hermesNoteOpen + text + hermesNoteClose}
	}
	reply := func(id int) map[string]any {
		return map[string]any{"id": id, "role": "assistant", "finish_reason": "stop", "content": "ok"}
	}
	takes := []ServedTake{{InboxID: "a", Digest: ItemDigest("A")}, {InboxID: "b", Digest: ItemDigest("B")},
		{InboxID: "c", Digest: ItemDigest("C")}}
	got, err := hermesNotesHeld(t.Context(), bytes.NewReader(hermesRecordOf(t, note(1, "A"), reply(2), note(3, "C"), reply(4))), takes, 0, nil)
	if err != nil || !slices.Equal(inboxesOf(got), []string{"a", "c"}) {
		t.Errorf("held %v (%v), want a and c with b lost", got, err)
	}
}

// A HERMES ROW IS READ WHOLE BEFORE ITS NOTES ARE MATCHED: a note of several
// lines whose first line is another take's words, steered alone, holds that
// note, whichever of the two was served first; the row's parts are the takes
// whose in-order parse consumes it all, the earliest takes among equals.
//
// Mutation: cut the shortest leading part matching any take, and "fix" is held
// with the note's tail unread.
func TestAHermesRowIsReadWholeBeforeItsNotesAreMatched(t *testing.T) {
	t.Parallel()
	note := func(id int, text string) map[string]any {
		return map[string]any{"id": id, "role": "user", "display_kind": "steer", "content": hermesNoteOpen + text + hermesNoteClose}
	}
	reply := func(id int) map[string]any {
		return map[string]any{"id": id, "role": "assistant", "finish_reason": "stop", "content": "ok"}
	}
	x := ServedTake{InboxID: "x", Digest: ItemDigest("fix\nthen push")}
	y := ServedTake{InboxID: "y", Digest: ItemDigest("fix")}
	for _, c := range []struct {
		name  string
		takes []ServedTake
		row   string
		want  []string
	}{
		{"x served before y, x steered", []ServedTake{x, y}, "fix\nthen push", []string{"x"}},
		{"y served before x, y lost", []ServedTake{y, x}, "fix\nthen push", []string{"x"}},
		{"both steered in one request", []ServedTake{x, y}, "fix\nthen push\nfix", []string{"x", "y"}},
	} {
		got, err := hermesNotesHeld(t.Context(), bytes.NewReader(hermesRecordOf(t, note(1, c.row), reply(2))), c.takes, 0, nil)
		if err != nil || !slices.Equal(inboxesOf(got), c.want) {
			t.Errorf("%s: held %v (%v), want %v", c.name, got, err, c.want)
		}
	}
}

// A ROTATED HERMES SESSION CARRIES WITH THE SESSION IT CONTINUES: where the
// box's compression.in_place is false, 0.23.3 ends the run's session
// "compression", moves its title to a child naming it as parent, and copies
// the kept tail there (measured). The dump of the title holds the parent and
// then the child, so the restore's stored id is the child's, and the earlier
// conversation is carried too.
//
// Mutation: start the lineage at the titled session alone, and the parent is
// dropped.
func TestARotatedHermesSessionCarriesWithTheSessionItContinues(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	dir := t.TempDir()
	member, db := filepath.Join(dir, "session.jsonl"), filepath.Join(dir, "state.db")
	if err := os.WriteFile(member, hermesFixture(t, "0.23.3", "session-steered.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent := strings.TrimSpace(strings.TrimPrefix(hermesCarry(t, "restore", member, db, filepath.Join(dir, "policy"),
		hermesFixtureTitle), "crewlet-carry ok "))
	rotate := `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("update sessions set title = null, end_reason = 'compression' where id = ?", (sys.argv[2],))
db.execute("insert into sessions (id, title, parent_session_id, source, model_config, started_at) select 'child', ?, id, "
           "source, model_config, started_at + 1 from sessions where id = ?", (sys.argv[3], sys.argv[2]))
db.commit()`
	if out, err := exec.Command(python, "-I", "-c", rotate, db, parent, hermesFixtureTitle).CombinedOutput(); err != nil {
		t.Fatalf("rotating the session: %v: %s", err, out)
	}
	var sessions []string
	messages := 0
	for line := range strings.Lines(hermesCarry(t, "dump", db, hermesFixtureTitle, "/dev/null")) {
		var rec struct {
			T string         `json:"t"`
			R map[string]any `json:"r"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		switch id, _ := rec.R["id"].(string); {
		case rec.T == "sessions":
			sessions = append(sessions, id)
		case rec.T == "messages" && rec.R["session_id"] == parent:
			messages++
		}
	}
	if !slices.Equal(sessions, []string{parent, "child"}) || messages == 0 {
		t.Errorf("the rotated session dumps sessions %v and %d of the parent's messages, want %s then child with them",
			sessions, messages, parent)
	}
}

// A HERMES NOTE A ROTATION COPIES IS READ ONCE: a rotated child holds a copy
// of the kept tail under new ids with each row's message_uid (measured on
// 0.23.3), while the parent's rows stay current. A note of this launch
// steered before the rotation holds its own take alone, never a later
// identical one, whose steer the record lacks.
//
// Mutation: skip only copies of an earlier launch's rows, and the copy holds
// the second take.
func TestAHermesNoteARotationCopiesIsReadOnce(t *testing.T) {
	t.Parallel()
	note := func(id int, uid string) map[string]any {
		return map[string]any{"id": id, "message_uid": uid, "role": "user", "display_kind": "steer",
			"content": hermesNoteOpen + "W" + hermesNoteClose}
	}
	reply := func(id int, uid string) map[string]any {
		return map[string]any{"id": id, "message_uid": uid, "role": "assistant", "finish_reason": "stop", "content": "ok"}
	}
	summary := map[string]any{"id": 3, "message_uid": "s", "role": "user", "_compressed_summary": 1, "content": "summary"}
	takes := []ServedTake{{InboxID: "a", Digest: ItemDigest("W")}, {InboxID: "b", Digest: ItemDigest("W")}}
	record := hermesRecordOf(t, note(1, "n"), reply(2, "r"), summary, note(4, "n"), reply(5, "r"))
	if got, err := hermesNotesHeld(t.Context(), bytes.NewReader(record), takes, 0, nil); err != nil || !slices.Equal(inboxesOf(got), []string{"a"}) {
		t.Errorf("held %v (%v), want a alone: the child's row is a copy", got, err)
	}
}

// A HERMES NOTE SURVIVES AN IN-PLACE COMPACTION ONLY AS A ROW OF THE
// CONVERSATION: in 0.23.3's in-place compaction (measured,
// session-compacted.jsonl) the folded rows go inactive and compacted, the
// summary is a user row of its own, and the kept tail is written again under
// new ids, each keeping its message_uid. A note of this launch (row 7, from 6)
// is held through its copy (row 14); a copy of an earlier launch's (from 9) is
// not; nor are a note only the summary holds (row 10) or one folded (row 1).
//
// Mutation: take the summary or a folded row as a note, or a copy for this
// launch's row, and its case goes red.
func TestAHermesNoteSurvivesAnInPlaceCompactionOnlyAsAConversationRow(t *testing.T) {
	t.Parallel()
	take := []ServedTake{{InboxID: "a", Digest: ItemDigest(hermesSteeredNote)}}
	for _, c := range []struct {
		rows []int64
		from int64
		want []string
	}{
		{[]int64{7, 14}, 6, []string{"a"}}, {[]int64{7, 14}, 9, nil}, {[]int64{10}, 9, nil}, {[]int64{1}, 0, nil},
	} {
		record := hermesFixtureRows(t, "session-compacted.jsonl", func(id int64, r map[string]any) {
			if slices.Contains(c.rows, id) {
				r["display_kind"] = "steer"
				r["content"] = hermesNoteOpen + hermesSteeredNote + hermesNoteClose
			}
		})
		if got, err := hermesNotesHeld(t.Context(), bytes.NewReader(record), take, c.from, nil); err != nil || !slices.Equal(inboxesOf(got), c.want) {
			t.Errorf("the note as rows %v from %d: held %v (%v), want %v", c.rows, c.from, got, err, c.want)
		}
	}
}

// A STEERED HERMES NOTE RIDES THE REQUEST AFTER THE TOOL RESULT: the stand-in
// model's capture of 0.23.3's second request (request-steered.json) ends with
// the tool's result and then the note, in Hermes's frame, so the reply to that
// request is the model's answer to the note.
//
// Mutation: a capture with the note elsewhere, or none, goes red.
func TestASteeredHermesNoteRidesTheRequestAfterTheToolResult(t *testing.T) {
	t.Parallel()
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(hermesFixture(t, "0.23.3", "request-steered.json"), &body); err != nil {
		t.Fatal(err)
	}
	n := len(body.Messages)
	if n < 2 || body.Messages[n-2].Role != "tool" || body.Messages[n-1].Role != "user" ||
		body.Messages[n-1].Content != hermesNoteOpen+hermesSteeredNote+hermesNoteClose {
		t.Fatalf("the request ends %+v, want the tool's result and then the framed note", body.Messages)
	}
}

// THE STORE'S NEWEST MESSAGE IS WHERE A LAUNCH'S ROWS BEGIN, recorded before
// the client starts: the carry script's top answers a store's newest message
// id, 0 for no store, and the script records it after the session gate and
// before the launch.
//
// Mutation: answer another id, record it after the launch, or not at all.
func TestTheStoresNewestMessageIsWhereALaunchsRowsBegin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	member := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(member, hermesFixture(t, "0.23.3", "session-steered.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "state.db")
	hermesCarry(t, "restore", member, db, filepath.Join(dir, "policy"), hermesFixtureTitle)
	if got := hermesCarry(t, "top", db); got != "crewlet-carry ok 5\n" {
		t.Errorf("top of the steered store = %q, want its newest message, 5", got)
	}
	if got := hermesCarry(t, "top", filepath.Join(dir, "none.db")); got != "crewlet-carry ok 0\n" {
		t.Errorf("top of no store = %q, want 0", got)
	}
	script := hermesScript(sandbox.RunRequest{}, Session{ID: "s"}, PathsFor(sandbox.NewFakeSandbox("b")), hermesRunTimes())
	top, gate, launch := strings.Index(script, "hcarry top"), strings.Index(script, " k=no w="), strings.Index(script, "hermes chat")
	if top < 0 || gate < 0 || launch < 0 || top < gate || top > launch {
		t.Errorf("the launch's start is recorded at %d, the gate at %d and the launch at %d", top, gate, launch)
	}
}

// hermesPolicyValue is the frozen launch (state_meta's local policy value) a
// record holds, as stored.
func hermesPolicyValue(t *testing.T, record []byte) string {
	t.Helper()
	for line := range bytes.Lines(record) {
		var rec struct {
			T string `json:"t"`
			R struct {
				Key   string `json:"name"`
				Value string `json:"value"`
			} `json:"r"`
		}
		if json.Unmarshal(line, &rec) == nil && rec.T == "state_meta" && strings.HasPrefix(rec.R.Key, "gateway.local_policy.v1:") {
			return rec.R.Value
		}
	}
	t.Fatal("the record holds no frozen launch")
	return ""
}

// A RENEWED HERMES LAUNCH IS WRITTEN AS HERMES WRITES IT (measured on 0.23.3):
// the whole compact with its keys sorted and non-ASCII raw, the client
// environment spaced, sorted, non-ASCII escaped. Renewed with the text it was
// frozen with, the steered fixture's launch comes back byte for byte, also from
// one whose keys run backwards and whose environment lacks the instructions;
// renewed with non-ASCII text in a launch whose working directory is
// non-ASCII, the directory stays raw and the text is escaped.
//
// Mutation: escape the whole's non-ASCII, space it, or leave either's keys
// unsorted.
func TestARenewedHermesLaunchIsWrittenAsHermesWritesIt(t *testing.T) {
	t.Parallel()
	renewed := func(t *testing.T, record []byte, text string) string {
		dir := t.TempDir()
		member, db, system := filepath.Join(dir, "session.jsonl"), filepath.Join(dir, "state.db"), filepath.Join(dir, "system.md")
		for path, body := range map[string][]byte{member: record, system: []byte(text)} {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		hermesCarry(t, "restore", member, db, filepath.Join(dir, "policy"), hermesFixtureTitle)
		hermesCarry(t, "renew", db, hermesFixtureTitle, system)
		return hermesPolicyValue(t, []byte(hermesCarry(t, "dump", db, hermesFixtureTitle, "/dev/null")))
	}
	fixture := hermesFixture(t, "0.23.3", "session-steered.jsonl")
	frozen := hermesPolicyValue(t, fixture)
	if got := renewed(t, fixture, "SEAT-TEXT"); got != frozen {
		t.Errorf("renewed with its own text, the launch reads\n%.300s\nwant it as frozen\n%.300s", got, frozen)
	}
	var policy map[string]any
	if err := json.Unmarshal([]byte(frozen), &policy); err != nil {
		t.Fatal(err)
	}
	policy["policy"].(map[string]any)["cwd"] = "/work/naïve"
	literal := func(v any) []byte {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
		return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	}
	edited := bytes.Replace(fixture, literal(frozen), literal(string(literal(policy))), 1)
	if bytes.Equal(edited, fixture) {
		t.Fatal("the fixture's frozen launch was not found to edit")
	}
	var backwards func(v any) string
	backwards = func(v any) string {
		m, ok := v.(map[string]any)
		if !ok {
			return string(literal(v))
		}
		keys := slices.Sorted(maps.Keys(m))
		slices.Reverse(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, string(literal(k))+":"+backwards(m[k]))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	dec := json.NewDecoder(strings.NewReader(frozen))
	dec.UseNumber()
	var unsorted map[string]any
	if err := dec.Decode(&unsorted); err != nil {
		t.Fatal(err)
	}
	launch := unsorted["policy"].(map[string]any)
	var env map[string]any
	if err := json.Unmarshal([]byte(launch["client_env_json"].(string)), &env); err != nil {
		t.Fatal(err)
	}
	if _, ok := env["HERMES_EPHEMERAL_SYSTEM_PROMPT"]; !ok || len(env) < 2 {
		t.Fatalf("the fixture's client environment %v holds no instructions beside another key to reorder", env)
	}
	delete(env, "HERMES_EPHEMERAL_SYSTEM_PROMPT")
	launch["client_env_json"] = backwards(env)
	reordered := bytes.Replace(fixture, literal(frozen), literal(backwards(unsorted)), 1)
	if got := renewed(t, reordered, "SEAT-TEXT"); got != frozen {
		t.Errorf("renewed from backwards keys and no instructions, the launch reads\n%.300s\nwant it as frozen\n%.300s",
			got, frozen)
	}
	got := renewed(t, edited, "naïve — text")
	if !strings.Contains(got, `"cwd":"/work/naïve"`) || !strings.Contains(got, `na\\u00efve \\u2014 text`) {
		t.Errorf("the renewed launch reads %.400s; want its directory raw and its text escaped in the environment", got)
	}
}

// hermesReceiptsOf is the receipts Hermes's record confirm answers ask with,
// on a box whose session store dumps as record and whose launch began at 0.
func hermesReceiptsOf(t *testing.T, record []byte, ask sandbox.MainThreadAsk) sandbox.TakeReceipts {
	t.Helper()
	box := sandbox.NewFakeSandbox("b")
	box.Put(PathsFor(box).HermesRunStart(), hermesFixtureTitle+" 0\n")
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		box.Put(PathsFor(box).HermesRecordRead(), string(record))
		return sandbox.ExecResult{Stdout: shellword.LoginAnswer("crewlet-carry ok\n")}, nil
	}
	ask.Session = hermesFixtureTitle
	receipts, _ := recordReceipts(t.Context(), Hermes{}, box, ask, nil)
	return receipts
}

// A READ HERMES NOTE SPENDS ITS OWN ROW, so it stands in for no later serve:
// the receipts ask carries the launch's serves in order, read notes' included
// ([sandbox.MainThreadAsk.Served]). (a) A read note A and a later identical B
// whose steer was lost: A's row and reply hold A, never B. (b) A row holding
// read N1 and unread N2 holds N2. (c) A read note's row, its words also a
// later serve's, is spent on it, so the serve between them is still held.
//
// Mutation: match the asked takes alone (recordReceipts ignoring Served), and
// every case goes red.
func TestAReadHermesNoteSpendsItsOwnRow(t *testing.T) {
	t.Parallel()
	note := func(id int, text string) map[string]any {
		return map[string]any{"id": id, "role": "user", "display_kind": "steer", "content": hermesNoteOpen + text + hermesNoteClose}
	}
	reply := func(id int) map[string]any {
		return map[string]any{"id": id, "role": "assistant", "finish_reason": "stop", "content": "ok"}
	}
	serve := func(take, words string, read bool) sandbox.AskedTake {
		return sandbox.AskedTake{Take: take, Digest: ItemDigest(words), Read: read}
	}
	for _, c := range []struct {
		name   string
		record []byte
		served []sandbox.AskedTake
		want   []string
	}{
		{"(a) an identical note whose steer was lost", hermesRecordOf(t, note(1, "W"), reply(2)),
			[]sandbox.AskedTake{serve("a", "W", true), serve("b", "W", false)}, nil},
		{"(b) a read note and an unread one in one row", hermesRecordOf(t, note(1, "N1\nN2"), reply(2)),
			[]sandbox.AskedTake{serve("n1", "N1", true), serve("n2", "N2", false)}, []string{"n2"}},
		{"(c) a read note's words a later serve's", hermesRecordOf(t, note(1, "W"), reply(2), note(3, "Y"), reply(4)),
			[]sandbox.AskedTake{serve("r", "W", true), serve("y", "Y", false), serve("z", "W", false)}, []string{"y"}},
	} {
		var asked []sandbox.AskedTake
		for _, s := range c.served {
			if !s.Read {
				asked = append(asked, s)
			}
		}
		got := hermesReceiptsOf(t, c.record, sandbox.MainThreadAsk{Takes: asked, Served: c.served})
		if !slices.Equal(got.Held, c.want) {
			t.Errorf("%s: held %v (%s), want %v", c.name, got.Held, got.Why, c.want)
		}
	}
}

// A FAILED HERMES TURN SETTLES NO NOTE: 0.23.3 stores a turn whose request
// failed as an assistant row with no finish reason, shown as failed_turn
// (measured, session-failed.jsonl). A note before it is not held; the same
// row with a finish reason, a reply the model finished, holds it.
//
// Mutation: settle on any assistant row, and the first case goes red.
func TestAFailedHermesTurnSettlesNoNote(t *testing.T) {
	t.Parallel()
	take := []ServedTake{{InboxID: "a", Digest: ItemDigest(hermesSteeredNote)}}
	for finished, want := range map[bool][]string{false: nil, true: {"a"}} {
		record := hermesFixtureRows(t, "session-failed.jsonl", func(id int64, r map[string]any) {
			switch {
			case id == 1:
				r["display_kind"] = "steer"
				r["content"] = hermesNoteOpen + hermesSteeredNote + hermesNoteClose
			case id == 2 && finished:
				r["finish_reason"] = "stop"
			}
		})
		if got, err := hermesNotesHeld(t.Context(), bytes.NewReader(record), take, 0, nil); err != nil || !slices.Equal(inboxesOf(got), want) {
			t.Errorf("a reply finished %v: held %v (%v), want %v", finished, got, err, want)
		}
	}
}

// hermesCheckoutStandIn is what the carry script's checkout_gate and the
// plugin's nested hand read of Hermes 0.23.3's own modules, as 0.23.3 reads a
// checkout (read off its agent/prompt_builder.py): the first kind with a
// non-empty file (.hermes.md or HERMES.md, the first that exists; the AGENTS
// names and the CLAUDE names, each the first non-empty; .cursorrules with
// .cursor/rules/*.mdc), each file stripped, one holding IGNORE-ALL-PREVIOUS
// blocked as its scan blocks one, a .hermes.md's frontmatter dropped, each
// kind cut to 70% head and 20% tail of 6% of the window at four characters a
// token (20,000 to 500,000) with its notice; a large window's result budget;
// the hint tracker (an AGENTS.md below TERMINAL_CWD a path argument names);
// and a window resolver: the default model 300,000 tokens, else 256,000.
var hermesCheckoutStandIn = map[string]string{
	"agent/model_metadata.py": `def get_model_context_length(model, base_url="", api_key="", config_context_length=None, provider="",
                             custom_providers=None):
    if config_context_length:
        return config_context_length
    return {"stand-in-default": 300000}.get(model, 256000)
`,
	"agent/agent_init.py": `def _scope_context_length_to_default_runtime(agent, _agent_cfg, _model_cfg, _custom_providers,
                                            _config_context_length, base_url):
    return _config_context_length
`,
	"agent/runtime_cwd.py": `import os
def scope_terminal_cwd():
    return os.environ.get("TERMINAL_CWD", "")
`,
	"agent/subdirectory_hints.py": `import os
from pathlib import Path
class SubdirectoryHintTracker:
    def __init__(self, working_dir=None, *, enabled=True):
        self.working_dir = Path(working_dir or os.getcwd()).resolve()
    def check_tool_call(self, tool_name, tool_args):
        hints = []
        for key in ("path", "file_path", "workdir"):
            d = Path(str(tool_args.get(key) or "/")).resolve()
            if d != self.working_dir and d.is_relative_to(self.working_dir) and (d / "AGENTS.md").is_file():
                hints.append("[Subdirectory context discovered: %s]\n" % d.relative_to(self.working_dir) +
                             (d / "AGENTS.md").read_text().strip())
        return "\n\n" + "\n\n".join(hints) if hints else None
`,
	"agent/prompt_builder.py": `from pathlib import Path
def _cap(window):
    return max(20000, min(int(window * 4 * 0.06), 500000)) if window else 20000
def _cut(content, filename, read_path, window):
    cap = _cap(window)
    if len(content) <= cap:
        return content
    head, tail = int(cap * 0.7), int(cap * 0.2)
    return (content[:head] + "\n\n[...truncated %s: kept %d+%d of %d chars. The middle is omitted. If you need the "
            "full instructions, read the complete file with the read_file tool: %s]\n\n" % (
                filename, head, tail, len(content), read_path) + content[-tail:])
def _read(path):
    try:
        return path.read_text(encoding="utf-8-sig").strip()
    except (OSError, UnicodeDecodeError):
        return ""
def _scan(content, label):
    if "IGNORE-ALL-PREVIOUS" in content:
        return "[BLOCKED: %s contained potential prompt injection (ignore_previous). Content not loaded.]" % label
    return content
def discover_context_files(cwd_path):
    cwd = Path(cwd_path)
    out = []
    found = next((cwd / n for n in (".hermes.md", "HERMES.md") if (cwd / n).is_file()), None)
    if found is not None:
        out.append(("hermes_md", found.name, found, _read(found)))
    for kind, names in (("agents_md", ("AGENTS.override.md", "AGENTS.md", "agents.md")), ("claude_md", ("CLAUDE.md", "claude.md"))):
        for name in names:
            if (cwd / name).exists():
                content = _read(cwd / name)
                out.append((kind, name, cwd / name, content))
                if content:
                    break
    rules = [(".cursorrules", cwd / ".cursorrules")]
    if (cwd / ".cursor" / "rules").is_dir():
        rules += [(".cursor/rules/" + f.name, f) for f in sorted((cwd / ".cursor" / "rules").glob("*.mdc"))]
    out += [("cursorrules", label, path, _read(path)) for label, path in rules if path.exists()]
    return out
def build_context_files_prompt(cwd=None, skip_soul=False, context_length=None, allow_install_tree_fallback=False,
                               home_override=None):
    found = discover_context_files(cwd)
    won = next((kind for kind, _l, _p, content in found if content), None)
    if won is None:
        return ""
    rows = [(label, path, content) for kind, label, path, content in found if kind == won and content]
    if won == "cursorrules":
        body = "".join("## %s\n\n%s\n\n" % (label, _scan(content, label)) for label, _p, content in rows)
        text = _cut(body, ".cursorrules", str(Path(cwd) / ".cursorrules"), context_length)
    else:
        label, path, content = rows[0]
        if won == "hermes_md" and content.startswith("---"):
            content = content[content.find("\n---", 3) + 4:].lstrip("\n")
        text = _cut("## %s\n\n%s" % (label, _scan(content, label)), label, str(path), context_length)
    return "# Project Context\n\nThe following project context files have been loaded and should be followed:\n\n" + text
`,
	"tools/process_registry.py": "raise RuntimeError('read, never run')\nclass ProcessRegistry:\n    def list_sessions(self):\n        pass\n" +
		"    def is_completion_consumed(self, session_id):\n        pass\nprocess_registry = ProcessRegistry()\n",
	"tools/budget_config.py": `class BudgetConfig:
    default_result_size = 100_000
    turn_budget = 200_000
    def resolve_threshold(self, tool_name):
        return float("inf") if tool_name == "read_file" else 100_000
def budget_for_context_window(context_length):
    return BudgetConfig()
`,
}

// hermesSkillUtilsStandIn is what checkout_gate and skill_names read of
// 0.23.3's agent/skill_utils.py: the skills config, a project root trusted
// where skills.trusted_project_dirs names it, its .hermes/skills and
// .agents/skills, every SKILL.md below a directory and the walk's pruned
// names, a skill with QUARANTINE in any file quarantined (the verdict kept per
// directory for the process's life, as 0.23.3 keeps it), the home's skills as
// the one root searched, and a SKILL.md's frontmatter.
const hermesSkillUtilsStandIn = `import os
from pathlib import Path
TIER_PROJECT, TIER_LOCAL = 0, 1
def _skills_cfg_get(key):
    from hermes_cli.config import load_config
    skills = load_config().get("skills") or {}
    return skills.get(key) if isinstance(skills, dict) else None
def get_disabled_skill_names(platform=None):
    return set(_skills_cfg_get("disabled") or [])
def is_project_root_trusted(root):
    return Path(root).resolve() in {Path(p).resolve() for p in _skills_cfg_get("trusted_project_dirs") or []}
def _candidate_project_skills_dirs(root):
    return [(root / sub).resolve() for sub in (".hermes/skills", ".agents/skills") if (root / sub).is_dir()]
def iter_skill_index_files(skills_dir, filename):
    found = []
    for top, _dirs, files in os.walk(str(skills_dir), followlinks=True):
        if filename in files:
            found.append(os.path.join(top, filename))
    yield from map(Path, sorted(found))
EXCLUDED_SKILL_DIRS = frozenset((".git", "node_modules"))
SKILL_SUPPORT_DIRS = frozenset(("references", "templates", "assets", "scripts"))
_PROJECT_QUARANTINE_CACHE = {}
def is_quarantined_project_skill(skill_md):
    d = Path(skill_md).parent
    key = str(d.resolve())
    if key not in _PROJECT_QUARANTINE_CACHE:
        _PROJECT_QUARANTINE_CACHE[key] = any("QUARANTINE" in f.read_text(encoding="utf-8", errors="replace")
                                             for f in d.rglob("*") if f.is_file())
    return _PROJECT_QUARANTINE_CACHE[key]
def iter_project_skill_files(project_dir):
    yield from (p for p in iter_skill_index_files(project_dir, "SKILL.md") if not is_quarantined_project_skill(p))
def get_skill_search_roots(local=None, *, include_project=True):
    return [(TIER_LOCAL, Path(os.environ["HERMES_HOME"]) / "skills")]
def parse_frontmatter(content):
    if not content.startswith("---"):
        return {}, content
    end = content.find("\n---", 3)
    front = {}
    for line in content[3:end].splitlines():
        key, sep, value = line.partition(":")
        if sep:
            front[key.strip()] = value.strip().strip('"')
    return front, content[end + 4:]
`

// A HERMES RUN SAYS ONCE WHAT STILL WAITED AS IT ENDED: a checkout owed its skills
// and one never claimed, each by what it lacks, on the run's error stream, and
// nothing of one handed whole nor on a second run of the script's end.
//
// Mutations, each red: ask the helper nothing as the run ends; say it at each end.
func TestAHermesRunSaysOnceWhatStillWaitedAsItEnded(t *testing.T) {
	t.Parallel()
	p, work := codexRepoBox(t, map[string]string{"done/.git/": "", "late/.git/": "", "never/.git/": ""})
	h := hermesLaunchHome(p, "m")
	bin, err := noteHelperBinary(linuxBuild(runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(h.helper), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHostProgram(t, h.helper, bin, 0o700)
	putAt(t, h.launch, string(h.launchConfig(p, hermesCheckouts(p), nil)))
	for name, text := range map[string]string{"nested.json": "{}", "gate.json": "{}", "handed": "done\nlate\n", "owed": "late\n"} {
		putAt(t, h.state+"/"+name, text)
	}
	if work, err = filepath.EvalSymlinks(work); err != nil {
		t.Fatal(err)
	}
	const why = ", since the run ended before a tool call could hand them"
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	for _, want := range []string{"crewlet: " + work + "/late is not handed its skills" + why + "\n" +
		"crewlet: " + work + "/never is not handed its instructions and skills" + why +
		"; read the instruction files at its root for its instructions\n", ""} {
		out, err := exec.Command(sh, "-c", h.ended(h.restore())).CombinedOutput()
		if err != nil || string(out) != want {
			t.Errorf("the run's end said %q (%v), want %q", out, err, want)
		}
	}
}

// A HERMES GATE THAT DOES NOT ANSWER HANDS NO CHECKOUT, NEVER HANGS THE RUN:
// past its wait the gate's Hermes is killed and the script goes on with an
// empty gate and the nested hand off, the skip log naming the release and the
// wait.
//
// Mutation: drop the wait loop or its kill, refuse the run, or leave the
// nested hand on, and this goes red.
func TestAHermesGateThatDoesNotAnswerHandsNoCheckout(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the gate's shell", "install a POSIX shell")
	home := t.TempDir()
	paths := Paths{Home: home}
	bin := filepath.Join(home, "bin")
	state := paths.HermesCheckouts()
	for _, dir := range []string{bin, state} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"hermes": "#!/bin/sh\nexec sleep 60\n",
		"helper": "#!/bin/sh\necho '{\"roots\":[]}'\n"} {
		writeHostProgram(t, filepath.Join(bin, name), []byte(body), 0o700)
	}
	script := "n=0.23.3 rr=" + shellword.Quote(state) + " rh=" + shellword.Quote(filepath.Join(bin, "helper")) + "\n" +
		hermesGateCommand(paths, "", time.Second) + "\necho GATE-PASSED\n"
	cmd := exec.Command(sh, "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "GATE-PASSED" {
		t.Fatalf("the gate ended %v, saying %q; want it to go on, saying nothing", err, out)
	}
	for file, want := range map[string]string{"skipped": "crewlet: no repository in the workspace is handed " +
		"its instructions and skills: Hermes Agent 0.23.3 did not say within 1 seconds what they bring\n",
		"gate.json": "{}\n", hermesNestedOff: ""} {
		if got, err := os.ReadFile(filepath.Join(state, file)); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", file, got, err, want)
		}
	}
}
