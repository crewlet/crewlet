package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/boxhome"
)

// WHAT A RESTING RUN HAS LEFT UNDER ITS CAP: a Stop hook that asks reports it
// (-limit, or agy's -step-cap), so the engine never says a note to an agent
// too short of steps to act on it. Each harness's are counted off the record
// its run is counted by, by the same rule: agy's off its job's stream (-stream)
// and its PreInvocation firings (-fired), Grok's off its daemon logs and
// Muse's off its sessions' records, as internal/sandbox/executor's live count
// reads each.

// capSteps is what a run capped at limit has left, in agent steps, once made says how
// many its agents made and whether one is still being answered (open): nil for a run
// with no cap, which reports none, as is a count made says is unknown
// ([errCountUnknown]). ONE READ AT A TIME: a count reads on from where it last stopped,
// and both a hook's ask and its watch for a note read it.
type capSteps struct {
	limit int
	made  func() (n int, open bool, err error)
	mu    sync.Mutex
}

// left is what is left with each request counted as it is made: what may still be handed
// to an agent goes by it.
func (c *capSteps) left(context.Context) (*int, error) {
	left, _, err := c.count()
	return left, err
}

// told is what a report says is left: ONE, NOT NONE, UNTIL THE LAST REQUEST THE CAP
// ALLOWS IS ANSWERED, since at none the engine ends the run over the sub-agent that made
// it. Past the cap it is none, whatever is still being answered.
func (c *capSteps) told(context.Context) (*int, error) {
	left, last, err := c.count()
	if last {
		left = new(1)
	}
	return left, err
}

// count is what is left, and whether the last request allowed is still being answered.
func (c *capSteps) count() (left *int, last bool, err error) {
	if c.limit <= 0 {
		return nil, false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n, open, err := c.made()
	switch {
	case errors.Is(err, errCountUnknown):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return new(max(c.limit-n, 0)), open && n == c.limit, nil
}

// agyStreamCount is an Antigravity CLI run's agent steps off its job's stream,
// by internal/sandbox/executor's agyEvents.Requests: one for each
// agent_response step done, never a checkpoint's summary requests, which are
// spend; a line past [engineLineBytes] is counted by the type its head or tail
// names, as that count counts a line it skips. Where fired names the run's
// firings ([agyFired]) it is the larger of that and the firings, as the
// engine's count of a capped run is, live and at its collection.
type agyStreamCount struct {
	tail      *recordTail
	fired     string
	responses int
}

func newAgyStreamCount(stream, fired string) *agyStreamCount {
	a := &agyStreamCount{fired: fired}
	a.tail = &recordTail{path: stream, bound: engineLineBytes, long: a.long}
	return a
}

// made is [capSteps]'s count: no request is under way while the hook that asks runs, as
// a run's main agent is its only one.
func (a *agyStreamCount) made() (int, bool, error) {
	if err := a.tail.read(a.line); err != nil {
		return 0, false, err
	}
	if a.fired == "" {
		return a.responses, false, nil
	}
	fired, err := agyFirings(a.fired)
	if err != nil {
		return 0, false, err
	}
	return max(a.responses, fired), false, nil
}

// line counts one stream line's request.
func (a *agyStreamCount) line(raw []byte) {
	var e struct {
		Event string `json:"event"`
		Step  *struct {
			State string `json:"state"`
			Type  string `json:"step_type"`
		} `json:"step_update"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Event != "step_update" || e.Step == nil || e.Step.State != "DONE" {
		return
	}
	if e.Step.Type == "agent_response" {
		a.responses++
	}
}

// engineLineBytes is the longest stream or record line a count reads whole:
// the engine's count's bound (internal/sandbox's MaxFileBytes), so the two
// judge every line alike and the hook reports what the cap will be held to.
const engineLineBytes = 32 << 20

// long counts the request of a line past the bound, off its ends; a piece of a
// response still being written is none.
func (a *agyStreamCount) long(head, tail []byte) {
	names := func(step string) bool {
		return bytes.Contains(head, []byte(step)) || bytes.Contains(tail, []byte(step))
	}
	if names(`"step_type":"agent_response"`) && !names(`"state":"ACTIVE"`) {
		a.responses++
	}
}

// agyFired records in path one PreInvocation firing whose request is sent, a
// newline a firing, so the file's size is the run's main-loop requests: while
// a background command runs, agy writes its stream nothing past that
// command's start until it ends, so a Stop, which asks only then, finds every
// response since missing from it (measured on 1.5.30); a firing is recorded
// as its request is made, and the count runs over the run's turns. A cut-off
// reply's re-ask fires none, nor does agy's own retry of a 429 or a 503, so
// the firings and the stream's count agree; a 500, never retried, ends the
// turn fired with no step written, each of several in a row its own firing,
// which the firings count as agy's own invocationNum and the engine's count
// do (measured on 1.5.30: one firing per invocationNum in 6 of 6 runs).
func agyFired(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // the run's own record
	if err != nil {
		return err
	}
	_, err = f.Write([]byte{'\n'})
	return errors.Join(err, f.Close())
}

// agyFirings is how many firings path records ([agyFired]), none for a file no
// firing wrote yet.
func agyFirings(path string) (int, error) {
	fired, err := os.Stat(path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return int(min(fired.Size(), math.MaxInt32)), nil
}

// errCountUnknown is a count its record could not tell: the run's cap is
// held by its harness alone, and no steps left are reported.
var errCountUnknown = errors.New("the run's record does not say what its turn cap counts")

// The words of the Grok Build daemon log lines a run's count reads, 2.0.15's as
// internal/sandbox/executor pins them: an agent's step starting its request,
// what the turn cap counts; a request answered; a conversation's turn starting;
// and those around the directory a log's Grok started in.
const (
	grokStepPrefix  = "@anysphere/agent: Running step "
	grokUsagePrefix = "xai-grok-agent-host usage "
	grokTurnPrefix  = "@anysphere/agent-host:turn-routing: Selected Agent Host turn runtime "
	grokServingOpen = "[mcp "
	grokServingAt   = "] serving "
	grokServingEnd  = "; its MCP servers start at their first use"
)

// grokDaemonCount is a Grok Build run's agents' steps off its daemon logs, by
// internal/sandbox/executor's storeRequests: each log in logs read from its
// size at the launch (start, `<size> <name>` a line), whole where it was not
// listed; answered requests and no step is [errCountUnknown]. Where logs lies
// out of the box's home it holds others' too, and homes, the box's, tell the
// run's ([grokDaemonCount.charged]); it is empty for a directory in the home. A
// log that does not say whose it is is left out, as the engine judges the cap by
// the steps known to be the run's; where none is, the count is unknown.
type grokDaemonCount struct {
	start, logs    string
	homes          boxhome.Homes
	session        []byte // as a line names the run's conversation
	from           map[string]int64
	tails          map[string]*recordTail
	steps, answers int
	// agents is each agent's conversation by the call that started it, the main
	// agent's by none, and open those whose newest step has no answer yet.
	agents map[string]string
	open   map[string]bool
}

func newGrokDaemonCount(start, logs, home, session string) *grokDaemonCount {
	g := &grokDaemonCount{start: start, logs: logs, session: []byte(`"conversationId":"` + session + `"`),
		tails: map[string]*recordTail{}, agents: map[string]string{}, open: map[string]bool{}}
	if !inHome(home, logs) {
		g.homes = append(g.homes, filepath.Clean(home))
		if real, err := filepath.EvalSymlinks(home); err == nil {
			g.homes = append(g.homes, real)
		}
	}
	return g
}

// count is [capSteps]'s count: an error where the launch measured no logs, as
// the run's own count then has none either.
func (g *grokDaemonCount) count() (int, bool, error) {
	if g.from == nil {
		from, err := readDaemonStart(g.start)
		if err != nil {
			return 0, false, err
		}
		g.from = from
	}
	logs, err := filepath.Glob(filepath.Join(g.logs, "*.log"))
	if err != nil {
		return 0, false, err
	}
	unplaced := false
	for _, log := range logs {
		// A LOG GONE since the glob is passed over, as the run's count passes over
		// one it cannot read.
		t, ok := g.tails[log]
		if !ok {
			from := g.from[filepath.Base(log)]
			charged, unread := g.charged(log, from)
			if errors.Is(unread, errCountUnknown) {
				unplaced = true
				continue
			}
			if unread != nil && !os.IsNotExist(unread) {
				return 0, false, unread
			}
			if !charged {
				continue
			}
			t = &recordTail{path: log, off: from}
			g.tails[log] = t
		}
		if err = t.read(g.line); err != nil && !os.IsNotExist(err) {
			return 0, false, err
		}
	}
	if g.steps == 0 && (g.answers > 0 || unplaced) {
		return 0, false, errCountUnknown
	}
	return g.steps, len(g.open) > 0, nil
}

// line counts one log line. A sub-agent's step names the call that started it alone, its
// turn's line that call and its conversation, and an answer the conversation (measured on
// 2.0.15, testdata/grok's subagent-steps log), so an answer closes its own agent's step.
func (g *grokDaemonCount) line(line []byte) {
	var of struct {
		Call         string `json:"toolId"`
		Conversation string `json:"conversationId"`
	}
	is := func(prefix string) bool {
		rest, ok := bytes.CutPrefix(line, []byte(prefix))
		if ok {
			_ = json.Unmarshal(rest, &of) // one in another form names nobody
		}
		return ok
	}
	switch {
	case is(grokTurnPrefix):
		g.agents[of.Call] = of.Conversation
	case is(grokStepPrefix):
		g.steps++
		if who := g.agents[of.Call]; who != "" {
			g.open[who] = true
		}
	case is(grokUsagePrefix):
		g.answers++
		delete(g.open, of.Conversation)
	}
}

// charged is whether the daemon log at path, of size from at the launch, is the
// run's to count, by internal/sandbox/executor's grokCharged: every one in the
// home; else one of its session's, or whose Grok started in the home, by the
// lines to its first answered request. Another box's is not, nor one that gained
// nothing or shows no request yet; one that says neither is [errCountUnknown].
func (g *grokDaemonCount) charged(path string, from int64) (bool, error) {
	if len(g.homes) == 0 {
		return true, nil
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == from {
		return false, err
	}
	var own, asked, answered, unread bool
	var dir string
	err = (&recordTail{path: path}).read(func(line []byte) {
		if answered {
			return
		}
		answered = bytes.HasPrefix(line, []byte(grokUsagePrefix))
		turn := answered || bytes.HasPrefix(line, []byte(grokTurnPrefix))
		asked = asked || turn || bytes.HasPrefix(line, []byte(grokStepPrefix))
		own = own || turn && bytes.Contains(line, g.session)
		_, rest, serving := strings.Cut(string(line), grokServingAt)
		if !serving || !bytes.HasPrefix(line, []byte(grokServingOpen)) {
			return
		}
		at, whole := strings.CutSuffix(rest, grokServingEnd+"\n")
		unread = unread || !whole || dir != "" && dir != at
		dir = at
	})
	if err != nil || own {
		return own, err
	}
	if unread {
		dir = ""
	}
	switch whose := g.homes.Of(dir); {
	case whose == boxhome.Unsaid && asked:
		return false, errCountUnknown
	default:
		return whose == boxhome.Own, nil
	}
}

// readDaemonStart is each log's size at the launch, by name.
func readDaemonStart(path string) (map[string]int64, error) {
	f, err := os.Open(path) //nolint:gosec // the run's own record, in its work directory
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	from := map[string]int64{}
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		size, name, ok := strings.Cut(lines.Text(), " ")
		if n, err := strconv.ParseInt(size, 10, 64); ok && err == nil && n >= 0 {
			from[name] = n
		}
	}
	return from, lines.Err()
}

// museStepCount is a Muse Code run's agent steps off its sessions' records, by
// internal/sandbox/executor's museTraceCount: the main record the pointer names and
// each sub-agent's under its `subagent/` tree, past the lines each held at the launch,
// each step's trace, never a compaction's summary requests. THE HOOK LISTS THE
// SUB-AGENTS' ITSELF, at each count: the run's script names them for the engine's live
// count once a second, by when a quick sub-agent has spent its steps and is over.
type museStepCount struct {
	pointer, childLines string
	records             map[string]*museThreadSteps
}

// museThreadSteps is one session record's part of the count. A line past
// [engineLineBytes] is a trace where either end names one, and a session event whose
// ends show none leaves the count unknown ([errCountUnknown]), as the engine's count
// judges a line it skips. open is a step with no answer yet, nor its thread's end.
type museThreadSteps struct {
	tail      *recordTail
	n, unread int
	open      bool
}

func newMuseStepCount(pointer, childLines string) *museStepCount {
	return &museStepCount{pointer: pointer, childLines: childLines, records: map[string]*museThreadSteps{}}
}

// made is [capSteps]'s count.
func (m *museStepCount) made() (int, bool, error) {
	path, skip, err := readRecordPointer(m.pointer)
	if err != nil {
		return 0, false, err
	}
	m.name(path, skip)
	if before, counted := readChildLines(m.childLines); counted {
		_ = filepath.WalkDir(filepath.Join(filepath.Dir(path), "subagent"), func(child string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && d.Name() == "session.jsonl" {
				m.name(child, before[child])
			}
			return nil // what cannot be listed holds none this count could read
		})
	}
	n, unread, open := 0, 0, false
	for _, r := range m.records {
		if err = r.tail.read(r.line); err != nil && !os.IsNotExist(err) {
			return 0, false, err
		}
		n, unread, open = n+r.n, unread+r.unread, open || r.open
	}
	if unread > 0 {
		return 0, false, errCountUnknown
	}
	return n, open, nil
}

// name starts the count of the record at path past its first skip lines, once.
func (m *museStepCount) name(path string, skip int) {
	if m.records[path] == nil {
		r := &museThreadSteps{}
		r.tail = &recordTail{path: path, skip: skip, bound: engineLineBytes, long: r.long}
		m.records[path] = r
	}
}

// readChildLines is how many lines each sub-agent's record held at the launch, as the
// run's script counted them (internal/sandbox/executor's MuseChildLines, `wc -l`'s
// words): counted is false where it could not, so no sub-agent's record is read, by the
// engine's count either.
func readChildLines(path string) (before map[string]int, counted bool) {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record, in its work directory
	before = map[string]int{}
	for line := range strings.Lines(string(raw)) {
		lines, record, _ := strings.Cut(strings.TrimSpace(line), " ")
		if n, nerr := strconv.Atoi(lines); nerr == nil && n >= 0 {
			before[filepath.Clean(record)] = n // as the walk spells it
		}
	}
	return before, err == nil
}

// museTraceNeedle is how a trace's line names its kind
// (internal/sandbox/executor's museTraceNeedle).
const museTraceNeedle = `"kind":"model_input_trace_recorded"`

// long counts the step of a line past the bound, off its ends; a session
// event whose ends show no trace may be one, so it is unread.
func (r *museThreadSteps) long(head, tail []byte) {
	switch {
	case bytes.Contains(head, []byte(museTraceNeedle)) || bytes.Contains(tail, []byte(museTraceNeedle)):
		r.n++
		r.open = true
	case bytes.Contains(head, []byte(`"payload_type":"runtime.session"`)):
		r.unread++
	}
}

// line counts one session record's agent step, its trace; a compaction's
// summary requests are spend, no step.
func (r *museThreadSteps) line(raw []byte) {
	var rec struct {
		PayloadType string `json:"payload_type"`
		Payload     struct {
			Event struct {
				Kind string `json:"kind"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &rec) != nil || rec.PayloadType != "runtime.session" {
		return
	}
	switch rec.Payload.Event.Kind {
	case "model_input_trace_recorded":
		r.n++
		r.open = true
	case "model_completed", "terminal":
		r.open = false
	}
}
