package executor

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// kimiProbe is a stand-in of `kimi web` and the notes route the driver
// (kimi_driver.js) is run against: KAP's routes the driver calls, answered as
// 2.7.2 answers them, and each call recorded in order.
type kimiProbe struct {
	t      *testing.T
	report string
	down   string

	mu     sync.Mutex
	calls  []string
	brief  string
	steers []string
	// reportAtBrief is the report file as the brief was posted.
	reportAtBrief string
	// early is the route's notes while the first turn runs, late those it
	// adds once a `:wait` has returned idle; idled counts those waits.
	early, late []map[string]any
	idled       int
	// steerCodes and promptCodes are KAP's code for each steer and each
	// prompt posted, in turn; past the last, 0.
	steerCodes, promptCodes []int
	// activeAsks is how many asks of the prompts route answer a prompt still
	// active, as 2.7.2 does between a steered note's turn and the one it opens.
	activeAsks int
	// live is the prompt the prompts route answers active: the one posted last
	// until a `:wait` returns idle, liveID in its place where set (a turn Kimi
	// opened itself); posted is each prompt posted, its id then its text.
	live, liveID string
	posted       []string
	// home and work are the run's KIMI_CODE_HOME and working directory; a
	// session created there is filed as Kimi files one, its record holding
	// its profile's bind (bind), and the continued session is session_probe.
	home, work, bind string
	prompt           string
	// denied is the run's settings' disabledTools; disabled is the brief's
	// disabled_tools as posted, nil where the body carried none, and
	// handDisabled each note's and hand's, steered or posted, the engine's to a
	// held run among them, "none" where its body carried none.
	denied       []string
	disabled     *[]string
	handDisabled []string
	// turnCap is the run's settings' turnCap; with idleOnCancel, a `:cancel`
	// has the session go idle once the socket has sent every event (sent), and
	// with idleWhenSent the socket's last event does.
	turnCap      int
	idleOnCancel bool
	// cancels is each `:cancel`'s body; a cancel naming an agent in stopped,
	// which a cancel before stopped with its parent, is refused.
	cancels      []string
	stopped      map[string]bool
	idleWhenSent bool
	sent         chan struct{}
	sentOnce     sync.Once
	// idle is sent a value, by each steer and each note or hand posted as a
	// prompt (the turn it joins or opens ending), for a `:wait` to return idle;
	// with none sent every wait is held open until its request ends, but one
	// after an idle answered, nothing posted since (rested), is answered at once,
	// as 2.7.2 answers one outside a turn.
	idle   chan struct{}
	rested bool
	// servers are the run's MCP servers its settings name, and listed KAP's
	// answer to the guard's listing of them (an envelope's data, or listCode
	// and its message where that is not 0).
	servers  []string
	listed   []map[string]any
	listCode int
	// starts is the settings' serverStartMs, missing where the driver keeps the
	// servers the run went without, and unlisted whether server has no tool at
	// the nth look at the session's.
	starts    map[string]int64
	missing   string
	unlisted  func(n int, server string) bool
	toolLooks int
	// inactive are the run's servers' tools the session lists inactive, of
	// those the tools route lists (submit_work of each server); config,
	// plugins and manifests KAP's answers naming hooks and tool lists; turns
	// the main agent's turns as its record holds them at idle.
	inactive []string
	config   map[string]any
	plugins  []map[string]any
	manifest map[string]string
	turns    []map[string]any
	// events are the frames the session's socket sends once the brief is
	// posted (briefed), its socket served only where there are any; stderr is
	// the driver's.
	events  []string
	briefed chan struct{}
	// tell sends the socket one frame more, once its events are out: what a
	// callback has the session do later.
	tell func(event string)
	// refusals is how many of the driver's first dials of that socket are
	// refused, dials those it made; with unanswered, the socket is served and
	// answers none, each dial sent on dialled.
	refusals, dials int
	unanswered      bool
	dialled         chan struct{}
	// callBoundMs stands in for the driver's own bound of a call, 0 for that.
	callBoundMs int
	// asked is every frame the driver sent on that socket; heard is sent a
	// value by each.
	asked  []string
	heard  chan struct{}
	stderr bytes.Buffer
	// checkouts is the settings' hand of a checkout cloned during the run,
	// nil for none; with keepHands, each hand steered adds a turn a hook
	// blocked to the record, and the session's last outcome is `failed`.
	checkouts map[string]any
	keepHands bool
	// lastFailed has the session's last turn end `failed`, whichever it is.
	lastFailed bool
	// onIdle runs once, after the first `:wait` answered idle.
	onIdle func()
	// grows, where set, has every `:wait` answer at once that something runs
	// in the background, the nth after its text is added to the agents'
	// records, by agent (kimiGone has them go); records is what they hold as
	// the run starts.
	grows   []map[string]string
	records map[string]string
	// busy runs in the nth `:wait` once its growth is in, and holds that answer until it
	// returns, as 2.7.2 answers none while a turn is under way (kimiProbe.plays); onStop
	// runs as the server is told to stop, onTurns as the turns are asked for, and onList
	// and onAbort once a listing of the prompts is answered and a queued one withdrawn.
	busy            func(n int)
	onStop, onTurns func()
	onList          func()
	onAbort         func(id string)
	// hold is the settings' hold, its unheardMs [holdUnheard] unless it
	// names one, nil for a run that asks nothing; onPrompt, onSteer and
	// onCancel run with each prompt's id, each steer's and each `:cancel`'s
	// body before it is answered;
	// holds is each note of the engine's posted, its id then its text. With
	// queueHolds a note of the engine's is listed queued that many times,
	// then its turn runs (kimiNoteTurn), recorded as `open <id>`; with
	// queueNotes a person's note is, until it is withdrawn.
	hold       map[string]any
	onPrompt   func(id string)
	onSteer    func(id string)
	onCancel   func(body string)
	holds      []string
	queueHolds int
	queueNotes bool
	queued     string
	listings   int
}

// kimiGone in a grow has the named agent's record go, or every one for "".
const kimiGone = ""

// grow adds text to the session's records, by agent, where Kimi files them for
// the run's working directory.
func (p *kimiProbe) grow(text map[string]string) {
	key := sha256.Sum256([]byte(p.work))
	session := filepath.Join(p.home, "sessions", "wd_"+filepath.Base(p.work)+"_"+hex.EncodeToString(key[:])[:12], "session_probe")
	if agent, gone := text[kimiGone]; gone {
		if err := os.RemoveAll(filepath.Join(session, "agents", agent)); err != nil {
			p.t.Error(err)
		}
		return
	}
	for agent, lines := range text {
		wire := filepath.Join(session, "agents", agent, "wire.jsonl")
		if err := os.MkdirAll(filepath.Dir(wire), 0o700); err != nil {
			p.t.Error(err)
			return
		}
		// WHOLE AT ONCE, as Kimi appends each line: a reader never finds a part of it.
		held, _ := os.ReadFile(wire)
		err := os.WriteFile(wire+".next", append(held, lines...), 0o600)
		if err == nil {
			err = os.Rename(wire+".next", wire)
		}
		if err != nil {
			p.t.Error(err)
		}
	}
}

// kimiRecorded is 2.7.2's answers to GET /prompts and to a queued prompt's
// `:abort`, recorded on a real session (testdata/kimi/2.7.2/prompts.json): at
// rest, a client prompt active with one queued, a cron fire's turn and a
// background task's notice turn each active with a note queued, the abort, and
// the record of the cron turn, which ran whole.
var kimiRecorded = sync.OnceValues(func() (map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(filepath.Join("testdata", "kimi", "2.7.2", "prompts.json"))
	if err != nil {
		return nil, err
	}
	var answers map[string]json.RawMessage
	return answers, json.Unmarshal(raw, &answers)
})

// kimiRecordedPrompts is [kimiRecorded], an error reported on t.
func kimiRecordedPrompts(t *testing.T) map[string]json.RawMessage {
	answers, err := kimiRecorded()
	if err != nil {
		t.Errorf("the recorded prompts answers: %v", err)
	}
	return answers
}

// kimiPromptAs is the active prompt, or the first queued, of the recorded
// answer named, each of its fields holding the recorded prompt's id (a
// client's `crewlet-…`, a cron fire's `msg_…`, a notice's `task:…`) holding id
// instead: the probe answers in 2.7.2's own shape, so a driver reading the id
// where 2.7.2 does not write it reads none.
func kimiPromptAs(t *testing.T, name string, queued bool, id string) map[string]any {
	var answer struct {
		Data struct {
			Active map[string]any   `json:"active"`
			Queued []map[string]any `json:"queued"`
		} `json:"data"`
	}
	if err := json.Unmarshal(kimiRecordedPrompts(t)[name], &answer); err != nil {
		t.Errorf("the recorded answer %s: %v", name, err)
	}
	entry := answer.Data.Active
	if queued && len(answer.Data.Queued) > 0 {
		entry = answer.Data.Queued[0]
	}
	out := map[string]any{}
	for k, v := range entry {
		if s, _ := v.(string); strings.HasPrefix(s, "crewlet-") || strings.HasPrefix(s, "msg_") || strings.HasPrefix(s, "task:") {
			v = id
		}
		out[k] = v
	}
	return out
}

// kimiMCPHome is the home's MCP file the probe's run names in its settings.
const kimiMCPHome = "/home/u/.kimi-code/mcp.json"

func (p *kimiProbe) record(call string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, call)
}

func (p *kimiProbe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	ok := func(data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "success", "data": data})
	}
	if r.URL.Path == "/mcp/steer/notes" {
		p.mu.Lock()
		p.calls = append(p.calls, "notes after="+r.URL.Query().Get("after"))
		notes := slices.Clone(p.early)
		if p.idled > 0 {
			notes = append(notes, p.late...)
		}
		p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"notes": notes})
		return
	}
	if r.Header.Get("Authorization") != "Bearer t" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch path := r.URL.Path; {
	case path == "/api/v1/mcp/servers" && r.Method == http.MethodGet:
		p.record("servers cwd=" + r.URL.Query().Get("cwd"))
		if p.listCode != 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": p.listCode, "msg": "Invalid JSON in /repo/.mcp.json"})
			return
		}
		ok(p.listed)
	case path == "/api/v1/sessions" && r.Method == http.MethodPost:
		p.record("create " + string(body))
		if p.bind == "" {
			ok(map[string]any{"id": "session_probe", "workspace_id": "wd_probe"})
			return
		}
		wire := filepath.Join(p.home, "sessions", "wd_throwaway", "session_throwaway", "agents", "main", "wire.jsonl")
		_ = os.MkdirAll(filepath.Dir(wire), 0o700)
		_ = os.WriteFile(wire, []byte(`{"type":"metadata"}`+"\n"+p.bind+"\n"), 0o600)
		ok(map[string]any{"id": "session_throwaway", "workspace_id": "wd_throwaway"})
	case path == "/api/v1/tools" && r.Method == http.MethodGet:
		p.record("tools")
		p.toolLooks++
		var tools []map[string]any
		for _, s := range p.servers {
			if p.unlisted != nil && p.unlisted(p.toolLooks, s) {
				continue
			}
			name := "mcp__" + s + "__submit_work"
			tools = append(tools, map[string]any{"name": name, "source": "mcp", "active": !slices.Contains(p.inactive, name)})
		}
		ok(map[string]any{"tools": append(tools, map[string]any{"name": "Bash", "source": "builtin", "active": true})})
	case path == "/api/v1/config":
		p.record("config")
		ok(p.config)
	case path == "/api/v1/plugins":
		p.record("plugins")
		ok(map[string]any{"plugins": p.plugins})
	case strings.HasPrefix(path, "/api/v1/plugins/"):
		id := strings.TrimPrefix(path, "/api/v1/plugins/")
		p.record("plugin " + id)
		ok(map[string]any{"id": id, "manifest_path": p.manifest[id]})
	case path == "/api/v1/sessions/session_probe/agents/main/turns":
		p.record("turns")
		if p.onTurns != nil {
			p.onTurns()
		}
		p.mu.Lock()
		turns := slices.Clone(p.turns)
		for _, s := range slices.Concat(p.steers, p.posted) {
			if id, text, _ := strings.Cut(s, " "); p.keepHands && strings.HasPrefix(id, "crewlet-checkouts-") {
				turns = append(turns, map[string]any{"turn_id": "t_hand", "outcome": "failed", "end_reason": "blocked",
					"steps": []any{}, "items": []map[string]any{{"type": "user_message", "item_id": id, "text": text}}})
			}
		}
		p.mu.Unlock()
		ok(map[string]any{"turns": turns, "has_more": false})
	case path == "/api/v1/sessions/session_throwaway:delete":
		p.record("delete")
		ok(map[string]any{"deleted": true})
	case path == "/api/v1/sessions/session_probe" && r.Method == http.MethodGet:
		p.record("get")
		ok(map[string]any{"id": "session_probe"})
	case path == "/api/v1/sessions/session_probe/prompts" && r.Method == http.MethodPost:
		var prompt struct {
			ID      string `json:"prompt_id"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Disabled *[]string `json:"disabled_tools"`
		}
		_ = json.Unmarshal(body, &prompt)
		report, _ := os.ReadFile(p.report)
		p.mu.Lock()
		recorded := prompt.ID
		switch {
		case strings.HasPrefix(recorded, "crewlet-brief-"):
			recorded = "crewlet-brief"
		case strings.HasPrefix(recorded, "crewlet-hold-"):
			recorded = "crewlet-hold " + recorded[max(len(recorded)-8, 0):]
			p.holds = append(p.holds, prompt.ID+" "+prompt.Content[0].Text)
			p.handDisabled = append(p.handDisabled, disabledOf(prompt.Disabled))
		}
		p.rested = false
		p.calls = append(p.calls, "prompt "+recorded)
		p.posted = append(p.posted, prompt.ID+" "+prompt.Content[0].Text)
		if strings.HasPrefix(prompt.ID, "crewlet-brief-") {
			p.brief, p.reportAtBrief, p.prompt, p.disabled = prompt.Content[0].Text, string(report), prompt.ID, prompt.Disabled
		}
		if p.queueHolds > 0 && strings.HasPrefix(prompt.ID, "crewlet-hold-") || p.queueNotes && strings.HasPrefix(prompt.ID, "crewlet-note-") {
			p.queued = prompt.ID
		} else {
			p.live = cmp.Or(p.liveID, prompt.ID)
		}
		code := 0
		if n := len(p.posted); n <= len(p.promptCodes) {
			code = p.promptCodes[n-1]
		}
		onPrompt := p.onPrompt
		p.mu.Unlock()
		if onPrompt != nil {
			onPrompt(prompt.ID)
		}
		if strings.HasPrefix(prompt.ID, "crewlet-note-") || strings.HasPrefix(prompt.ID, "crewlet-checkouts-") {
			p.mu.Lock()
			p.handDisabled = append(p.handDisabled, disabledOf(prompt.Disabled))
			p.mu.Unlock()
			p.idle <- struct{}{}
		}
		if code != 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": "prompt_id conflict"})
			return
		}
		if p.briefed != nil && strings.HasPrefix(prompt.ID, "crewlet-brief-") {
			close(p.briefed)
		}
		ok(map[string]any{"prompt_id": prompt.ID, "status": "running"})
	case path == "/api/v1/sessions/session_probe/prompts":
		p.mu.Lock()
		p.calls = append(p.calls, "prompts")
		var active any
		switch {
		case p.activeAsks > 0:
			p.activeAsks--
			active = kimiPromptAs(p.t, "client-active-note-queued", false, "crewlet-note-x")
		case strings.HasPrefix(p.live, "crewlet-"):
			active = kimiPromptAs(p.t, "client-active-note-queued", false, p.live)
		case strings.HasPrefix(p.live, "task:"):
			active = kimiPromptAs(p.t, "notification-turn-active", false, p.live)
		case p.live != "":
			active = kimiPromptAs(p.t, "kimi-turn-active", false, p.live)
		}
		queued, opens := []any{}, ""
		if p.queued != "" {
			if p.listings++; p.queueNotes || p.listings < p.queueHolds {
				behind := "kimi-turn-note-queued"
				if strings.HasPrefix(p.live, "task:") {
					behind = "notification-turn-note-queued"
				}
				queued = append(queued, kimiPromptAs(p.t, behind, true, p.queued))
			} else {
				opens, p.queued = p.queued, ""
				p.calls = append(p.calls, "open "+opens)
			}
		}
		p.mu.Unlock()
		if opens != "" {
			p.grow(kimiNoteTurn(opens))
		}
		ok(map[string]any{"active": active, "queued": queued})
		if p.onList != nil {
			p.onList()
		}
	case strings.HasPrefix(path, "/api/v1/sessions/session_probe/prompts/") && strings.HasSuffix(path, ":abort"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/sessions/session_probe/prompts/"), ":abort")
		p.record("abort " + id)
		p.mu.Lock()
		if p.queued == id {
			p.queued = ""
		}
		p.mu.Unlock()
		if p.onAbort != nil {
			p.onAbort(id)
		}
		var answer struct{ Data any }
		_ = json.Unmarshal(kimiRecordedPrompts(p.t)["abort-queued"], &answer)
		ok(answer.Data)
	case path == "/api/v1/sessions/session_probe/steer":
		var steer struct {
			ID      string `json:"prompt_id"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Disabled *[]string `json:"disabled_tools"`
		}
		_ = json.Unmarshal(body, &steer)
		p.mu.Lock()
		p.rested = false
		p.calls = append(p.calls, "steer "+steer.ID)
		p.handDisabled = append(p.handDisabled, disabledOf(steer.Disabled))
		p.steers = append(p.steers, steer.ID+" "+steer.Content[0].Text)
		code := 0
		if n := len(p.steers); n <= len(p.steerCodes) {
			code = p.steerCodes[n-1]
		}
		onSteer := p.onSteer
		p.mu.Unlock()
		if onSteer != nil {
			onSteer(steer.ID)
		}
		p.idle <- struct{}{}
		if code != 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": "prompt_id conflict"})
			return
		}
		ok(map[string]any{"prompt_id": steer.ID, "status": "running"})
	case path == "/api/v1/sessions/session_probe:wait":
		p.record("wait")
		idle := p.idle
		p.mu.Lock()
		if p.rested && len(p.idle) == 0 {
			idle = make(chan struct{})
			close(idle)
		}
		p.mu.Unlock()
		select {
		case <-idle:
			// The records grow before the wait counts, so the notes it
			// releases (late) are asked only once the records hold its growth.
			p.mu.Lock()
			n := p.idled + 1
			p.mu.Unlock()
			activity := "idle"
			if p.grows != nil {
				activity = "background"
				if n <= len(p.grows) {
					p.grow(p.grows[n-1])
				}
				p.idle <- struct{}{}
			}
			if p.busy != nil {
				p.busy(n)
			}
			p.mu.Lock()
			p.idled++
			p.live, p.rested = "", activity == "idle"
			last := "completed"
			if p.keepHands || p.lastFailed {
				last = "failed"
			}
			p.mu.Unlock()
			ok(map[string]any{"session": map[string]any{"activity": activity, "last_turn_outcome": last},
				"pending_interactions": []any{}, "timed_out": false})
			p.mu.Lock()
			idled := p.onIdle
			p.onIdle = nil
			p.mu.Unlock()
			if idled != nil {
				idled()
			}
		case <-r.Context().Done():
		}
	case path == "/api/v1/sessions/session_probe:cancel":
		p.record("cancel")
		var named struct {
			Agent string `json:"agent_id"`
		}
		_ = json.Unmarshal(body, &named)
		p.mu.Lock()
		p.cancels = append(p.cancels, string(body))
		onCancel, stopped := p.onCancel, p.stopped[named.Agent]
		p.mu.Unlock()
		if stopped {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 40400, "msg": "agent not found"})
			return
		}
		if onCancel != nil {
			onCancel(string(body))
		}
		ok(map[string]any{})
		if p.idleOnCancel {
			go func() {
				<-p.sent
				p.idle <- struct{}{}
			}()
		}
	case path == "/api/v1/shutdown":
		p.record("shutdown")
		if p.onStop != nil {
			p.onStop()
		}
		_ = os.WriteFile(p.down, nil, 0o600)
		ok(map[string]any{})
	default:
		p.record("unexpected " + r.Method + " " + path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// disabledOf is a body's disabled_tools as the probe records it, "none" where
// it carried none.
func disabledOf(list *[]string) string {
	if list == nil {
		return "none"
	}
	return strings.Join(*list, ",")
}

// kimiDriverRun starts the driver against probe, the brief on its stdin, its
// notes route probe's own where notes is "", and returns the running command
// and its stdout.
func kimiDriverRun(t *testing.T, probe *kimiProbe, notes string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	node := prereqtest.OnPath(t, "node", "the Kimi driver's probe runs the driver under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
	srv := httptest.NewServer(probe)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	probe.report, probe.down = filepath.Join(dir, "session-report"), filepath.Join(dir, "down")
	probe.missing = filepath.Join(dir, "missing")
	if probe.home == "" {
		probe.home, probe.work = filepath.Join(dir, "home"), filepath.Join(dir, "work")
	}
	if err := os.MkdirAll(probe.work, 0o700); err != nil {
		t.Fatal(err)
	}
	probe.grow(probe.records)
	kimi := filepath.Join(dir, "kimi")
	ws := "ws://127.0.0.1:1/api/v1/ws"
	if len(probe.events) > 0 || probe.unanswered {
		ws = "ws" + strings.TrimPrefix(kimiEventSocket(t, probe), "http") + "/api/v1/ws"
	}
	stub := "#!/bin/sh\nprintf '{\"origin\":\"%s\",\"ws_url\":\"%s\",\"token\":\"t\"," +
		"\"kimi_agent_protocol_version\":\"1.0.0\"}\\n' \"$PROBE_ORIGIN\" \"$PROBE_WS\"\n" +
		"while [ ! -f \"$PROBE_DOWN\" ]; do sleep 0.05; done\n"
	driver, source := filepath.Join(dir, "kimi-driver.mjs"), kimiDriverSource
	if probe.callBoundMs > 0 {
		const own = "const callBoundMs = 30_000\n"
		if strings.Count(source, own) != 1 {
			t.Fatalf("the driver holds %q %d times, want its one bound of a call", own, strings.Count(source, own))
		}
		source = strings.Replace(source, own, fmt.Sprintf("const callBoundMs = %d\n", probe.callBoundMs), 1)
	}
	if notes == "" {
		notes = srv.URL + "/mcp/steer"
	}
	if probe.hold != nil && probe.hold["unheardMs"] == nil {
		probe.hold["unheardMs"] = holdUnheard.Milliseconds()
	}
	settings, _ := json.Marshal(map[string]any{"profile": "crewlet-probe", "notes": notes,
		"report": probe.report, "reportStaging": probe.report + ".next", "serverPid": filepath.Join(dir, "kimi-server.pid"), "kimi": kimi,
		"profileFile": filepath.Join(dir, "profile.md"), "sections": filepath.Join(dir, "sections.md"),
		"servers": probe.servers, "mcpConfig": kimiMCPHome, "disabledTools": append([]string{}, probe.denied...), "checkouts": probe.checkouts,
		"turnCap": probe.turnCap, "hold": probe.hold, "serverStartMs": probe.starts, "missing": probe.missing})
	for name, body := range map[string][]byte{kimi: []byte(stub), driver: []byte(source),
		filepath.Join(dir, holdClientFile):  holdClient,
		filepath.Join(dir, "settings.json"): settings} {
		writeHostProgram(t, name, body, 0o700)
	}
	cmd := exec.Command(node, append([]string{driver, filepath.Join(dir, "settings.json")}, args...)...) //nolint:gosec // the suite's own probe
	cmd.Dir = probe.work
	cmd.Env = append(os.Environ(), "PROBE_ORIGIN="+srv.URL, "PROBE_WS="+ws, "PROBE_DOWN="+probe.down,
		"NODE_NO_WARNINGS=1", "KIMI_CODE_HOME="+probe.home)
	cmd.Stderr = &probe.stderr
	cmd.Stdin = strings.NewReader("Fix the flake.\n$(not run)")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.WaitDelay = kimiDescendantsWait
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Read only once Wait returned, the copy into probe.stderr done.
	t.Cleanup(func() {
		if cmd.ProcessState != nil && strings.Contains(probe.stderr.String(), kimiUnsettled) {
			t.Errorf("the run ended on the bound of its wait for what the engine's end stopped, not on Kimi's word:\n%s", &probe.stderr)
		}
	})
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, &stdout
}

// kimiUnsettled begins what the driver says when its wait for what the
// engine's end stopped runs out its bound: no run here ends on it.
const kimiUnsettled = "crewlet: Kimi did not settle within"

// kimiDescendantsWait is how long Wait waits, once the driver exited, for its
// descendants (the stand-in server, the hold client) to let go of its output,
// which is copied, not handed over: a liveness bound, never a decision. The
// driver bounds its server's stop at stopBoundMs, 10 s, so one still holding
// on past as long is a stray.
const kimiDescendantsWait = 10 * time.Second

// kimiDriverEnds waits for the driver to exit and returns its status.
func kimiDriverEnds(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode()
	case <-time.After(60 * time.Second): //fixedwait:liveness
		t.Fatal("the driver did not end within 60s")
		return 0
	}
}

// kimiNote is a note as the bridge's route answers it.
func kimiNote(seq int, inbox, message string) map[string]any {
	return map[string]any{"seq": seq, "id": "n" + inbox, "inbox": inbox, "message": message}
}

// THE DRIVER REPORTS THE SESSION ONCE, BEFORE THE BRIEF, POSTS THE BRIEF IN A
// BODY, AND SENDS EACH NOTE UNDER ITS INBOX ID: a note while the run's own turn
// runs steered into it, a note waiting at idle posted as a prompt to keep the
// run going, a conflict (40927) taken as admitted, the route's /read never
// posted, and the server shut down as the run ends, exiting 0 on a completed
// turn.
//
// Mutation: write the report after the brief, send under another prompt_id,
// re-post on a conflict, steer at rest, skip the idle ask, or post /read — the
// case fails.
func TestTheKimiDriverReportsOnceAndSteersEachNoteUnderItsInboxID(t *testing.T) {
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 4),
		early:       []map[string]any{kimiNote(1, "inbox1", "## A note from ada\n\nTarget main.")},
		late:        []map[string]any{kimiNote(2, "inbox2", "## A note from bob\n\nAlso docs.")},
		promptCodes: []int{0, 40927}}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s", code, stdout)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if probe.reportAtBrief != "session_probe\n" {
		t.Errorf("the report as the brief was posted = %q, want the session's id, whole", probe.reportAtBrief)
	}
	if probe.brief != "Fix the flake.\n$(not run)" {
		t.Errorf("the brief posted = %q, want stdin byte for byte", probe.brief)
	}
	if !slices.Equal(probe.steers, []string{"crewlet-note-inbox1 ## A note from ada\n\nTarget main."}) ||
		!slices.Equal(probe.posted[1:], []string{"crewlet-note-inbox2 ## A note from bob\n\nAlso docs."}) {
		t.Errorf("steers = %q, posted %q; want the note during the run's turn steered and the one at rest posted, "+
			"each once under its inbox id", probe.steers, probe.posted)
	}
	create := probe.calls[0]
	if !strings.HasPrefix(create, "create ") || !strings.Contains(create, `"permission_mode":"auto"`) ||
		!strings.Contains(create, `"profile":"crewlet-probe"`) {
		t.Errorf("the session was created with %s", create)
	}
	if probe.calls[1] != "prompt crewlet-brief" || !strings.HasPrefix(probe.prompt, "crewlet-brief-") ||
		len(probe.prompt) != len("crewlet-brief-")+36 {
		t.Errorf("calls = %q, want the brief right after the session", probe.calls)
	}
	if !slices.Contains(probe.calls, "shutdown") || slices.ContainsFunc(probe.calls, func(c string) bool {
		return strings.HasPrefix(c, "unexpected")
	}) {
		t.Errorf("calls = %q, want a shutdown and nothing else", probe.calls)
	}
	if !strings.Contains(stdout.String(), `{"type":"crewlet.end","asked":false,"code":0}`) {
		t.Errorf("stdout lacks the driver's end:\n%s", stdout)
	}
}

// WHAT A KIMI RUN IS REFUSED GOES WITH EVERY PROMPT: the names its settings list,
// posted as the disabled_tools of the brief and of every note, which every agent of the
// session is held to, a subagent of its own profile included (measured on 2.7.2). None
// is posted as an empty list, never left out: a carried session keeps the list last posted
// to it, and gets back what this run is not refused.
//
// Mutation: post none with the brief or with a note, leave an empty list out, or keep a
// list of the driver's own: a case fails.
func TestWhatAKimiRunIsRefusedGoesWithEveryPrompt(t *testing.T) {
	for _, denied := range [][]string{{"ToolOne", "ToolTwo"}, {}} {
		probe := &kimiProbe{t: t, idle: make(chan struct{}, 2), denied: denied,
			early: []map[string]any{kimiNote(1, "inbox1", "## A note from ada\n\nTarget main.")}}
		probe.idle <- struct{}{}
		cmd, stdout := kimiDriverRun(t, probe, "")
		if code := kimiDriverEnds(t, cmd); code != 0 {
			t.Fatalf("%q: the driver exited %d, want 0:\n%s", denied, code, stdout)
		}
		probe.mu.Lock()
		if probe.disabled == nil || !slices.Equal(*probe.disabled, denied) {
			t.Errorf("the brief's disabled_tools = %v, want %q", probe.disabled, denied)
		}
		if note := strings.Join(denied, ","); !slices.Equal(probe.handDisabled, []string{note}) {
			t.Errorf("the notes' disabled_tools = %q, want one note with %q", probe.handDisabled, note)
		}
		probe.mu.Unlock()
	}
}

// A KIMI RUN IS HELD TO ITS TURN CAP ACROSS ALL ITS TURNS, A GOAL'S INCLUDED: the
// driver counts the main agent's steps, every turn's together, lets the cap-th end
// its turn, and cancels each turn a goal opens after it, saying `crewlet.turn_cap`
// once. The request Kimi makes after the cancel (aborted, 2.7.2) cancels nothing.
// No cancel takes the background: Kimi tells of a sub-agent one kills in a turn of
// its own. Nor is a late note, or a late clone's hand, steered. The frames are a
// real goal run's at a cap of 3, a further turn of its goal's, then a tool call's end.
//
// Mutation: count each turn's steps apart; cancel the cap-th request, on every step
// past it, the first turn past it alone, or the background too; or steer a note or a
// hand past it — the case fails.
func TestAKimiRunIsHeldToItsTurnCapAcrossAGoalsTurns(t *testing.T) {
	var events []string
	for _, line := range strings.Split(string(kimiFixture(t, "2.7.2", "goal-capped.stream.jsonl")), "\n") {
		if strings.Contains(line, `"agent_id":"main"`) {
			events = append(events, line)
		}
	}
	const third, fourth, answered = `"turn_id":"t_a39fc75ed8ee","item":{"type":"user_message"`, `"turn_id":"t_4"`, `"turn.ended","turn":{"turn_id":"t_8a93fff9673a"`
	events = append(events, kimiTurnEvents("t_4", time.Now(), `{"type":"user_message","item_id":"msg_goal","origin":{"kind":"goal"}}`, "", "interrupted")...)
	events = append(append(events, kimiToolEnded("main", "call_after")), kimiAllRead("t_gate")...)
	probe, dir := kimiHands(t, events, "", "for `late` with root /w/late\n\nLATE")
	probe.turnCap, probe.idleWhenSent = 3, true
	probe.late = []map[string]any{kimiNote(1, "inbox1", "## A note from ada\n\nTarget main.")}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 && code != 1 {
		t.Fatalf("the driver exited %d, want the run judged:\n%s%s", code, stdout, &probe.stderr)
	}
	out := stdout.String()
	if !strings.Contains(out, answered) || !strings.Contains(out, third) || !strings.Contains(out, fourth) {
		t.Fatalf("the driver did not forward the capped request's turn and the two after it:\n%s", out)
	}
	capAt := strings.Index(out, `{"type":"crewlet.turn_cap","requests":3}`)
	if capAt < 0 || strings.Count(out, `"crewlet.turn_cap"`) != 1 || capAt < strings.Index(out, answered) || capAt > strings.Index(out, third) {
		t.Fatalf("stdout = %s, want one turn_cap of 3 requests, between the end of the third's turn and the next turn's first item", out)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.cancels) != 2 {
		t.Errorf("%d cancels, want one for each of the 2 turns opened at the cap", len(probe.cancels))
	}
	for _, body := range probe.cancels {
		if body != `{"include_background":false}` {
			t.Errorf("a cancel at the cap says %s, want the main agent's turn alone", body)
		}
	}
	if len(probe.steers) != 0 || len(kimiFired(t, dir)) != 2 {
		t.Errorf("steers = %q after %d firings, want nothing steered past the cap, the hand's firing run",
			probe.steers, len(kimiFired(t, dir)))
	}
}

// A KIMI RUN'S CAP IS KIMI'S TO STOP WITHIN ONE TURN AND THE DRIVER'S ACROSS
// TURNS, off real 2.7.2 runs: a single-turn run whose final answer is its
// cap-th request (at caps of 1 and 3, the answer 4 s long) is never cancelled,
// as Kimi's own cap stops that turn exactly; a goal run at a cap of 3, its
// cap-th request its second turn's whole, is cancelled as its third starts; and
// one at a cap of 1, whose first turn Kimi's own cap ended, as its next starts.
//
// Mutation: cancel at the cap-th request, or not as a turn starts past the cap —
// a case fails.
func TestAKimiRunsCapIsKimisWithinOneTurnAndTheDriversAcrossTurns(t *testing.T) {
	for _, c := range []struct {
		run     string
		turnCap int
		cancels bool
	}{{"goal-capped", 3, true}, {"goal-capped-at-one", 1, true}, {"plain-capped", 1, false}, {"plain-capped-three", 3, false}} {
		t.Run(c.run, func(t *testing.T) {
			var events []string
			for _, line := range strings.Split(string(kimiFixture(t, "2.7.2", c.run+".stream.jsonl")), "\n") {
				if strings.Contains(line, `"agent_id":"main"`) {
					events = append(events, line)
				}
			}
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), turnCap: c.turnCap, idleWhenSent: true, events: events}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 && code != 1 {
				t.Fatalf("the driver exited %d, want the run judged:\n%s%s", code, stdout, &probe.stderr)
			}
			out := stdout.String()
			if want := strings.Count(strings.Join(events, "\n"), `"type":"turn.updated"`); strings.Count(out, `"type":"turn.updated"`) != want {
				t.Fatalf("the driver forwarded %d of the run's %d step ends:\n%s", strings.Count(out, `"type":"turn.updated"`), want, out)
			}
			line := fmt.Sprintf(`{"type":"crewlet.turn_cap","requests":%d}`, c.turnCap)
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if cancelled := slices.Contains(probe.calls, "cancel"); cancelled != c.cancels || strings.Contains(out, line) != c.cancels ||
				strings.Count(out, `"crewlet.turn_cap"`) > 1 {
				t.Errorf("cancelled %v, stdout %s; want cancelled %v, saying %s", cancelled, out, c.cancels, line)
			}
		})
	}
}

// kimiAllRead is a frame naming a sub-agent, then one of that agent's, which the socket
// sends only once the driver subscribed to it ([kimiProbe.subscribed]): so once the
// driver has read every frame ahead of the two.
func kimiAllRead(name string) []string {
	return []string{`{"type":"item.started","turn_id":"` + name + `","item":{"type":"tool_call","item_id":"call_gate",` +
		`"agent_refs":[{"agent_id":"` + name + `","role":"child"}]},"agent_id":"main"}`, `{"type":"context","agent_id":"` + name + `"}`}
}

// kimiMainFrames is the main agent's frames of a stream: what the session's
// socket sent the driver of that agent's.
func kimiMainFrames(stream []byte) []string {
	var frames []string
	for line := range strings.SplitSeq(string(stream), "\n") {
		if strings.Contains(line, `"agent_id":"main"`) {
			frames = append(frames, line)
		}
	}
	return frames
}

// kimiRecordBehind is the measured compacted run's record, its last step's
// beginning cut off, as a record cut short is: its stream shows two steps, and
// it one beside the compaction; and that run's stream up to the script's mark.
func kimiRecordBehind(t *testing.T) (record, stream []byte) {
	t.Helper()
	compacted := kimiFixture(t, kimiSupported(), "compacted.wire.jsonl")
	last := bytes.LastIndex(compacted, []byte(kimiLoopPrefix+`,"agentId":"main","event":{"type":"step.begin"`))
	record = append(slices.Clone(compacted[:last]), compacted[last+bytes.IndexByte(compacted[last:], '\n')+1:]...)
	if bytes.Count(record, []byte(kimiStepNeedle)) != 1 {
		t.Fatalf("the premise: the record behind its stream holds %d steps, want 1", bytes.Count(record, []byte(kimiStepNeedle)))
	}
	stream = kimiFixture(t, kimiSupported(), "compacted.stream.jsonl")
	return record, stream[:bytes.Index(stream, []byte(`{"type":"`+kimiUsageMark+`"}`))]
}

// A KIMI RUN'S STEPS ONLY A RECORD OR A SUB-AGENT'S SOCKET SHOWS COUNT AS
// THEY ARE MADE: a sub-agent's step its record shows once the main agent's
// last step has begun is read by the driver's own poll of the records, as no
// step's start brings it, and a sub-agent's steps count off its socket, its
// record not yet written; either takes the run past its cap, which is cancelled
// there. The record is written once the driver has read every frame before it
// (a sub-agent's, sent once it is subscribed to).
//
// Mutation: read no record but at a step's start or a sub-agent's wait, or
// count no sub-agent's socket steps, and the run is never cancelled.
func TestAKimiRunCountsWhatOnlyARecordOrASubAgentShowsAsItWorks(t *testing.T) {
	_, compacted := kimiRecordBehind(t)
	main := kimiMainFrames(threadsFixtureOf(t, "two.stream.jsonl"))
	subStep := kimiLoopPrefix + `,"agentId":"agent-z","event":{"type":"step.begin","uuid":"u-z","turnId":"0","step":1}}` + "\n"
	for _, c := range []struct {
		name    string
		events  []string
		record  []byte
		turnCap int
	}{
		{"a sub-agent's step its record alone shows", append(kimiMainFrames(compacted), kimiAllRead("agent-z")...), []byte(subStep), 2},
		{"a sub-agent's steps its socket alone shows", append(slices.Clone(main),
			kimiSubStep(1), kimiSubStep(2), kimiSubStep(3), kimiSubStep(4)), nil, 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), turnCap: c.turnCap, idleOnCancel: true, events: c.events}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if c.record != nil {
				go func() {
					<-probe.sent
					probe.grow(map[string]string{"agent-z": string(c.record)})
				}()
			}
			if code := kimiDriverEnds(t, cmd); code != 0 && code != 1 {
				t.Fatalf("the driver exited %d, want the run judged:\n%s%s", code, stdout, &probe.stderr)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			said := fmt.Sprintf(`{"type":"crewlet.turn_cap","requests":%d}`, c.turnCap+1)
			if !strings.Contains(stdout.String(), said) || len(probe.cancels) == 0 {
				t.Errorf("stdout = %s after %d cancels, want %s and a cancel", stdout, len(probe.cancels), said)
			}
		})
	}
}

// kimiSubStep is a sub-agent's step's frame on the session's socket, index its
// step in its turn.
func kimiSubStep(index int) string {
	return fmt.Sprintf(`{"type":"turn.updated","turn_id":"t_sub","step":{"index":%d,"outcome":"completed"},"agent_id":"agent-0"}`, index)
}

// threadsFixtureOf is a file of the measured sub-agent runs.
func threadsFixtureOf(t *testing.T, name string) []byte {
	t.Helper()
	return kimiFixture(t, kimiSupported(), filepath.Join("subagents", name))
}

// AN ASKED END CANCELS THE TURN AND STOPS THE SERVER: SIGTERM while the session
// works is a `:cancel`, a shutdown, `crewlet.end` with asked, and exit 143.
//
// Mutation: exit on SIGTERM without the cancel — the case fails.
func TestTheKimiDriverEndsOnRequestByCancellingTheTurn(t *testing.T) {
	probe := &kimiProbe{t: t, idle: make(chan struct{})}
	cmd, stdout := kimiDriverRun(t, probe, "")
	for {
		probe.mu.Lock()
		waiting := slices.Contains(probe.calls, "wait")
		probe.mu.Unlock()
		if waiting {
			break
		}
		<-time.After(20 * time.Millisecond) //fixedwait:liveness
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := kimiDriverEnds(t, cmd); code != 143 {
		t.Fatalf("the driver exited %d, want 143:\n%s", code, stdout)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if !slices.Contains(probe.calls, "cancel") || !slices.Contains(probe.calls, "shutdown") {
		t.Errorf("calls = %q, want the turn cancelled and the server stopped", probe.calls)
	}
	if !strings.Contains(stdout.String(), `{"type":"crewlet.end","asked":true,"code":143}`) {
		t.Errorf("stdout lacks the asked end:\n%s", stdout)
	}
}

// A SESSION THAT READS IDLE WITH A PROMPT STILL ACTIVE IS NOT DONE: the driver
// waits on it again, since ending there cancelled a steered note's turn
// (measured on 2.7.2), and ends only once no prompt is active.
//
// Mutation: end at the first idle `:wait` (drop settled) — one wait, and the
// case fails.
func TestTheKimiDriverWaitsOutAPromptStillActiveAtIdle(t *testing.T) {
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 2), activeAsks: 1}
	probe.idle <- struct{}{}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s", code, stdout)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	waits := 0
	for _, c := range probe.calls {
		if c == "wait" {
			waits++
		}
	}
	if waits != 2 {
		t.Fatalf("calls = %q, want a second wait after the prompt still active", probe.calls)
	}
}

// kimiFiled files a session_probe for a run in probe's directory through the
// driver's own rekey, as the run's script does, and returns its main record.
func kimiFiled(t *testing.T, probe *kimiProbe) string {
	t.Helper()
	node := prereqtest.OnPath(t, "node", "the Kimi driver's probe runs the driver under it", "install any current node")
	dir := t.TempDir()
	probe.home, probe.work = filepath.Join(dir, "home"), filepath.Join(dir, "work")
	src := filepath.Join(dir, "carried", "session_probe")
	for name, body := range kimiSessionFiles("session_probe", "/elsewhere") {
		kimiWrite(t, filepath.Join(src, name), body)
	}
	kimiWrite(t, filepath.Join(probe.home, "agents", "crewlet", "crewlet-probe.md"),
		"---\nname: crewlet-probe\n---\n${base_prompt}\n\nSTANDING-NOW\n")
	settings := filepath.Join(dir, "s.json")
	kimiWrite(t, settings, `{}`)
	driver := filepath.Join(dir, "d.mjs")
	kimiWrite(t, driver, kimiDriverSource)
	kimiWrite(t, filepath.Join(dir, holdClientFile), string(holdClient))
	if err := os.MkdirAll(probe.work, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, driver, settings, "rekey", "session_probe", src) //nolint:gosec // the suite's own probe
	cmd.Dir, cmd.Env = probe.work, append(os.Environ(), "KIMI_CODE_HOME="+probe.home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rekey: %v\n%s", err, out)
	}
	wires, _ := filepath.Glob(filepath.Join(probe.home, "sessions", "wd_work_*", "session_probe", "agents", "main", "wire.jsonl"))
	if len(wires) != 1 {
		t.Fatalf("the session was filed at %v", wires)
	}
	return wires[0]
}

// A CONTINUED SESSION'S INSTRUCTIONS ARE RENEWED BY ITS BIND, AND IT REPORTS
// NOTHING: the driver creates a throwaway session with the run's profile in the
// run's directory, appends its bind to the continued session's record, deletes
// it, opens the continued session and posts the brief there as it is; no
// report is written, as a resume names exactly the session it continues.
//
// Mutation: skip the renewal, keep the throwaway, write a report on a resume,
// or post to another session — the case fails.
func TestAContinuedKimiSessionIsRenewedByItsBindAndReportsNothing(t *testing.T) {
	const bind = `{"type":"profile.bind","agentId":"main","profileName":"crewlet-probe","systemPrompt":"RENDERED-NOW"}`
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), bind: bind}
	wire := kimiFiled(t, probe)
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "", "resume", "session_probe")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s", code, stdout)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	record, _ := os.ReadFile(wire)
	if !strings.HasSuffix(string(record), bind+"\n") {
		t.Errorf("the continued record ends %q, want the fresh bind", record)
	}
	order := []string{}
	for _, c := range probe.calls {
		if strings.HasPrefix(c, "create") || c == "delete" || c == "get" || strings.HasPrefix(c, "prompt ") {
			order = append(order, strings.SplitN(c, " ", 2)[0])
		}
	}
	if !slices.Equal(order, []string{"create", "delete", "get", "prompt"}) {
		t.Errorf("calls = %q, want the throwaway created and deleted, then the session opened and prompted", probe.calls)
	}
	if probe.brief != "Fix the flake.\n$(not run)" || probe.reportAtBrief != "" {
		t.Errorf("brief %q, report %q; want the brief as it is and no report", probe.brief, probe.reportAtBrief)
	}
	if _, err := os.Stat(probe.report); !os.IsNotExist(err) {
		t.Errorf("a resume wrote a report (%v)", err)
	}
}

// kimiEventSocket serves the session's socket as KAP does, by the WebSocket
// handshake, and sends probe's events once the brief is posted, holding the
// connection open until the case ends. Its address is returned.
func kimiEventSocket(t *testing.T, probe *kimiProbe) string {
	t.Helper()
	probe.briefed, probe.heard, probe.sent = make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
	probe.dialled = make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.mu.Lock()
		probe.dials++
		refused := probe.dials <= probe.refusals
		probe.mu.Unlock()
		switch {
		case probe.unanswered:
			probe.dialled <- struct{}{}
			<-t.Context().Done()
			return
		case refused:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		accept := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // the protocol's own
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(accept[:]) + "\r\n\r\n")
		_ = buf.Flush()
		go probe.hear(buf.Reader)
		<-probe.briefed
		send := func(event string) {
			frame := []byte{0x81, byte(len(event))}
			if len(event) >= 126 {
				frame = []byte{0x81, 126, byte(len(event) >> 8), byte(len(event))}
			}
			_, _ = conn.Write(append(frame, event...))
		}
		for _, event := range probe.events {
			// As Kimi does, an agent's events go to a client that subscribed to it.
			if !probe.subscribed(t.Context().Done(), event) {
				return
			}
			send(event)
		}
		probe.mu.Lock()
		probe.tell = send
		probe.mu.Unlock()
		probe.sentOnce.Do(func() { close(probe.sent) })
		if probe.idleWhenSent {
			probe.idle <- struct{}{}
		}
		<-t.Context().Done()
	}))
	t.Cleanup(srv.CloseClientConnections)
	t.Cleanup(srv.Close)
	return srv.URL
}

// hear keeps each text frame a client sends, masked as the protocol has one.
func (p *kimiProbe) hear(r io.Reader) {
	for {
		head := make([]byte, 2)
		if _, err := io.ReadFull(r, head); err != nil {
			return
		}
		size := int(head[1] & 0x7f)
		if size == 126 {
			long := make([]byte, 2)
			if _, err := io.ReadFull(r, long); err != nil {
				return
			}
			size = int(long[0])<<8 | int(long[1])
		}
		frame := make([]byte, 4+size)
		if _, err := io.ReadFull(r, frame); err != nil {
			return
		}
		for i := range size {
			frame[4+i] ^= frame[i%4]
		}
		if head[0]&0x0f != 1 {
			continue // a close or a ping
		}
		p.mu.Lock()
		p.asked = append(p.asked, string(frame[4:]))
		p.mu.Unlock()
		select {
		case p.heard <- struct{}{}:
		default:
		}
	}
}

// subscribed waits for the client to have subscribed to the agent event is of,
// false where done closes first.
func (p *kimiProbe) subscribed(done <-chan struct{}, event string) bool {
	var of struct {
		Agent string `json:"agent_id"`
	}
	if json.Unmarshal([]byte(event), &of) != nil || of.Agent == "" {
		return true
	}
	for {
		p.mu.Lock()
		for _, frame := range p.asked {
			var ask struct {
				Type   string   `json:"type"`
				Agents []string `json:"agent_ids"`
			}
			if json.Unmarshal([]byte(frame), &ask) == nil && ask.Type == "subscribe" && slices.Contains(ask.Agents, of.Agent) {
				p.mu.Unlock()
				return true
			}
		}
		p.mu.Unlock()
		select {
		case <-p.heard:
		case <-done:
			return false
		}
	}
}

// THE GUARD REFUSES A RUN WHOSE OWN SERVER A REPOSITORY DISPLACES, before any
// session is made: Kimi, asked where each server it loads for the run's
// directory comes from, names a repository's file for one of the run's
// servers, or cannot load them, its error naming the file; a run whose
// servers are the home file's goes on (measured on 2.7.2).
//
// Mutation: drop the guard, or compare the origin to nothing: a case fails.
func TestTheKimiGuardRefusesARunARepositoryDisplacesTheServersOf(t *testing.T) {
	for _, c := range []struct {
		name     string
		listed   []map[string]any
		listCode int
		want     string
	}{
		{"a repository's server by the run's name", []map[string]any{
			{"name": "crewlet", "origin": "/repo/.kimi-code/mcp.json"}, {"name": "home-mcp", "origin": kimiMCPHome}},
			0, "/repo/.kimi-code/mcp.json names an MCP server crewlet"},
		{"a repository file Kimi cannot read", nil, 40001, "Invalid JSON in /repo/.mcp.json"},
		{"none of the run's servers", []map[string]any{{"name": "home-mcp", "origin": kimiMCPHome}}, 0,
			"did not load the MCP server crewlet"},
	} {
		t.Run(c.name, func(t *testing.T) {
			probe := &kimiProbe{t: t, idle: make(chan struct{}), servers: []string{"crewlet"}, listed: c.listed,
				listCode: c.listCode}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 1 {
				t.Fatalf("the driver exited %d, want 1:\n%s", code, stdout)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if !strings.Contains(probe.stderr.String(), c.want) {
				t.Errorf("the driver said %q, want %q", probe.stderr.String(), c.want)
			}
			if len(probe.calls) == 0 || !strings.HasPrefix(probe.calls[0], "servers cwd=") ||
				slices.ContainsFunc(probe.calls, func(c string) bool { return strings.HasPrefix(c, "create") }) {
				t.Errorf("calls = %q, want the listing alone, no session made", probe.calls)
			}
		})
	}
	t.Run("the home's own servers", func(t *testing.T) {
		probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), servers: []string{"crewlet"},
			listed: []map[string]any{{"name": "crewlet", "origin": kimiMCPHome}, {"name": "repo", "origin": "/repo/.mcp.json"}}}
		probe.idle <- struct{}{}
		cmd, stdout := kimiDriverRun(t, probe, "")
		if code := kimiDriverEnds(t, cmd); code != 0 {
			t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
		}
	})
}

// A CALL OF THE RUN'S OWN TOOL THAT KIMI DENIES BY A PERMISSION RULE ENDS THE
// RUN: no rule the run could add overrides a deny (2.7.2 decides every deny
// first), so the turn is cancelled and the run fails naming Kimi's message; a
// denied call of another server's tool is the session's own affair.
//
// Mutation: drop the event's check, or match any server's tool: a case fails.
func TestAKimiRunEndsWhereKimiDeniesItsOwnTool(t *testing.T) {
	denied := func(tool string) string {
		return `{"type":"item.ended","item":{"type":"tool_call","name":"` + tool +
			`","outcome":"failed","error":"Tool \"` + tool + `\" was denied by permission rule."}}`
	}
	probe := &kimiProbe{t: t, idle: make(chan struct{}), servers: []string{"crewlet"},
		listed: []map[string]any{{"name": "crewlet", "origin": kimiMCPHome}},
		events: []string{denied("mcp__crewlet-other__x"), denied("mcp__crewlet__report")}}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 1 {
		t.Fatalf("the driver exited %d, want 1:\n%s", code, stdout)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if got := probe.stderr.String(); !strings.Contains(got, "mcp__crewlet__report by a permission rule") ||
		strings.Contains(got, "crewlet-other") {
		t.Errorf("the driver said %q, want the run's own tool's denial alone", got)
	}
	if !slices.Contains(probe.calls, "cancel") || !slices.Contains(probe.calls, "shutdown") {
		t.Errorf("calls = %q, want the turn cancelled and the server stopped", probe.calls)
	}
}

// A KIMI RUN WAITS FOR A SERVER AS LONG AS KIMI DOES: until it lists its tools,
// until the main agent's record says Kimi gave it up, or past its limit, and what it
// goes without is kept, by the server's name alone, for the run to say. What an
// earlier run of the session recorded, or a sub-agent, is no word on this one.
//
// Mutation: wait out every limit, take a sub-agent's word, read a continued
// session's record from its start, or keep a server that came.
func TestAKimiRunWaitsForAServerAsLongAsKimiDoes(t *testing.T) {
	const hour = 3_600_000
	failed := func(agent, name string) string {
		return `{"type":"mcp.server_failed","agentId":"` + agent + `","serverName":"` + name + `","transport":"stdio","error":"it printed ` + madeUp + `","time":1}` + "\n"
	}
	for name, c := range map[string]struct {
		starts   map[string]int64
		record   string
		resumes  bool
		unlisted func(n int, server string) bool
		want     string
	}{
		"each on its third look": {starts: map[string]int64{"crewlet": hour, "files": hour}, unlisted: func(n int, _ string) bool { return n < 3 }},
		"one Kimi gave up": {starts: map[string]int64{"crewlet": hour, "files": hour}, record: failed("main", "files"),
			unlisted: func(_ int, s string) bool { return s == "files" }, want: "^files\t[0-9]+\n$"},
		"one past its limit": {starts: map[string]int64{"crewlet": hour, "files": 1}, record: `{"type":"other","serverName":"files"}` + "\n",
			unlisted: func(_ int, s string) bool { return s == "files" }, want: "^files\t[1-9][0-9]*\n$"},
		"one a sub-agent lost": {starts: map[string]int64{"crewlet": hour, "files": hour}, record: failed("agent-1", "files"),
			unlisted: func(n int, s string) bool { return s == "files" && n < 3 }},
		"one that came after all, another still awaited": {starts: map[string]int64{"crewlet": hour, "files": hour}, record: failed("main", "files"),
			unlisted: func(n int, s string) bool { return n < 3 || s == "crewlet" && n < 4 }},
		"one an earlier run lost": {starts: map[string]int64{"files": hour}, record: failed("main", "files"), resumes: true,
			unlisted: func(n int, s string) bool { return s == "files" && n < 3 }},
	} {
		t.Run(name, func(t *testing.T) {
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), servers: slices.Sorted(maps.Keys(c.starts)), starts: c.starts, unlisted: c.unlisted}
			for _, s := range probe.servers {
				probe.listed = append(probe.listed, map[string]any{"name": s, "origin": kimiMCPHome})
			}
			args := []string{}
			if c.resumes {
				probe.bind = `{"type":"profile.bind","agentId":"main","profileName":"crewlet-probe","systemPrompt":"RENDERED-NOW"}`
				kimiFiled(t, probe)
				args = []string{"resume", "session_probe"}
			}
			if c.record != "" {
				probe.records = map[string]string{"main": c.record}
			}
			probe.idle <- struct{}{}
			cmd, stdout := kimiDriverRun(t, probe, "", args...)
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, &probe.stderr)
			}
			kept, err := os.ReadFile(probe.missing)
			if err != nil || !regexp.MustCompile(cmp.Or(c.want, "^$")).Match(kept) {
				t.Errorf("the run keeps %q as missing (%v), want %q", kept, err, c.want)
			}
		})
	}
}

// WHAT A CALL WAS GIVEN REACHES THE TRANSCRIPT, off the one update the driver
// prints: Kimi starts a call while its model still writes it, and states the
// input as the call starts running. No other update says what the decoder reads.
//
// Mutation: print no update, or every one.
func TestTheKimiDriverPrintsTheUpdateThatSaysWhatACallWasGiven(t *testing.T) {
	update := func(set string) string {
		return `{"type":"item.updated","turn_id":"t_1","item_id":"call_1","set":` + set + `,"agent_id":"main"}`
	}
	given := update(`{"stage":"executing","input":{"command":"go test ./..."}}`)
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), idleWhenSent: true, events: []string{
		`{"type":"item.started","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_1","status":"running",` +
			`"name":"Bash","stage":"input","input_text":"{\"comm"},"agent_id":"main"}`,
		given, update(`{"fields":{}}`),
		`{"type":"item.ended","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_1","status":"ended",` +
			`"name":"Bash","outcome":"completed","output":"ok"},"agent_id":"main"}`}}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
	}
	var updates []string
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if strings.Contains(line, `"type":"item.updated"`) {
			updates = append(updates, line)
		}
	}
	if !slices.Equal(updates, []string{given}) {
		t.Errorf("the driver printed the updates %q, want %q alone", updates, given)
	}
	const want = "[tool 1] Bash: go test ./...\n[ok 1]"
	if got := (Kimi{}).Parse(stdout.Bytes()).Transcript; !strings.Contains(got, want) {
		t.Errorf("the transcript is %q, want the call as %q", got, want)
	}
}

// A PERSON'S NOTE A HOOK KEEPS FROM THE MODEL IS NAMED, AND THE RUN GOES ON:
// Kimi's record of the main agent's turns holds the note's turn ended
// `blocked` before any step, as a UserPromptSubmit hook ends it (measured on
// 2.7.2); the hook is the person's own, so the run ends well, the stream
// naming the note not delivered with each hook config.toml lists whose matcher
// matches its text. A blocked turn of a prompt this run did not post is not
// the run's.
//
// Mutation: skip the turns check, take any prompt as the run's, name a hook
// whose matcher does not match, or end the run on the note: a case fails.
func TestAKimiRunGoesOnWhereAHookKeepsAPersonsNoteFromTheModel(t *testing.T) {
	blocked := func(prompt string) []map[string]any {
		return []map[string]any{{"turn_id": "t_2", "end_reason": "blocked", "steps": []any{}, "items": []map[string]any{
			{"type": "user_message", "item_id": prompt, "text": "ship it"},
			{"type": "assistant_message", "text": "<hook_result hook_event=\"UserPromptSubmit\">\nno notes\n</hook_result>"}}}}
	}
	hooks := map[string]any{"hooks": []any{
		map[string]any{"event": "UserPromptSubmit", "matcher": "^ship", "command": "exit 2"},
		map[string]any{"event": "UserPromptSubmit", "matcher": "^never", "command": "exit 2"}}}
	for _, c := range []struct {
		name  string
		turns []map[string]any
		kept  bool
	}{
		{"the run's own note", blocked(KimiNoteID("a")), true},
		{"a prompt the run did not post", blocked(KimiNoteID("other")), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 1), early: []map[string]any{kimiNote(1, "a", "ship it")},
				turns: c.turns, config: hooks}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s%s", code, stdout, &probe.stderr)
			}
			res := Kimi{}.Parse(stdout.Bytes())
			if !c.kept {
				if len(res.NotesKept) != 0 {
					t.Errorf("the run names %q kept, want none", res.NotesKept)
				}
				return
			}
			want := filepath.Join(probe.home, "config.toml") + `: its [[hooks]] entry event UserPromptSubmit, matcher "^ship", ` +
				`command "exit 2"; it said "no notes"`
			// The stream's entry whole, and the run's as its report bounds one.
			said, _ := json.Marshal(want)
			bounded, _ := sandbox.BoundShells([]string{want})
			if !strings.Contains(stdout.String(), `"by":`+string(said)) || !slices.Equal(res.NotesKept, bounded) ||
				strings.Contains(stdout.String(), `"type":"crewlet.refused"`) {
				t.Errorf("the run names %q kept, want %q and no refusal:\n%s", res.NotesKept, want, stdout)
			}
		})
	}
}
