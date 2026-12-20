package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// THE REQUESTS A RESTING RUN HAS LEFT: a Stop hook that asks reports them
// under the run's cap (-limit, or agy's -step-cap), so the engine never says a
// note to an agent too short of requests to act on it. Each harness's are
// counted off the record its run is counted by, by the same rule: agy's off
// its job's stream (-stream) and its PreInvocation firings (-fired), Grok's off
// its daemon logs and Muse's off its sessions' records, as
// internal/sandbox/executor's live count reads each.

// hookLeft is the requests a run capped at limit has left once made says what
// it made; nil for a run with no cap, which reports none, as is a count made
// says is unknown ([errCountUnknown]).
func hookLeft(limit int, made func() (int, error)) func(context.Context) (*int, error) {
	if limit <= 0 {
		return nil
	}
	return func(context.Context) (*int, error) {
		n, err := made()
		if errors.Is(err, errCountUnknown) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return new(max(limit-n, 0)), nil
	}
}

// agyStreamCount is an Antigravity CLI run's requests off its job's stream, by
// internal/sandbox/executor's agyEvents.Requests: one for each agent_response
// step done and one for each checkpoint done, whose summary requests fire no
// PreInvocation; a line past [engineLineBytes] is counted by the type its
// head or tail names, as that count counts a line it skips. Where fired names
// the run's firings ([agyFired]) it is the larger of that and the firings with
// the checkpoints, as the engine's count of a capped run is, live and at its
// collection.
type agyStreamCount struct {
	tail                   *recordTail
	fired                  string
	responses, checkpoints int
}

func newAgyStreamCount(stream, fired string) *agyStreamCount {
	a := &agyStreamCount{fired: fired}
	a.tail = &recordTail{path: stream, bound: engineLineBytes, long: a.long}
	return a
}

// made is [hookLeft]'s count.
func (a *agyStreamCount) made() (int, error) {
	if err := a.tail.read(a.line); err != nil {
		return 0, err
	}
	n := a.responses + a.checkpoints
	if a.fired == "" {
		return n, nil
	}
	fired, err := os.Stat(a.fired)
	switch {
	case err == nil && fired.Size() > math.MaxInt32:
		return math.MaxInt32, nil
	case err == nil:
		return max(n, int(fired.Size())+a.checkpoints), nil
	case os.IsNotExist(err):
		return n, nil
	}
	return 0, err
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
	switch e.Step.Type {
	case "agent_response":
		a.responses++
	case "checkpoint":
		a.checkpoints++
	}
}

// engineLineBytes is the longest stream or record line a count reads whole:
// the engine's count's bound (internal/sandbox's MaxFileBytes), so the two
// judge every line alike and the hook reports what the cap will be held to.
const engineLineBytes = 32 << 20

// long counts the request of a line past the bound, off its ends.
func (a *agyStreamCount) long(head, tail []byte) {
	names := func(step string) bool {
		return bytes.Contains(head, []byte(step)) || bytes.Contains(tail, []byte(step))
	}
	switch {
	case names(`"step_type":"agent_response"`):
		a.responses++
	case names(`"step_type":"checkpoint"`):
		a.checkpoints++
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

// errCountUnknown is a count its record could not tell: the run's cap is
// held by its harness alone, and no requests left are reported.
var errCountUnknown = errors.New("the run's record does not say what its turn cap counts")

// grokStepPrefix and grokUsagePrefix open the Grok Build daemon log lines the
// run's turn cap counts, one as each agent's step starts its request, and one
// as each request is answered: internal/sandbox/executor's, by its
// grokCapLines, where 2.0.15's wording is pinned.
const (
	grokStepPrefix  = "@anysphere/agent: Running step "
	grokUsagePrefix = "xai-grok-agent-host usage "
)

// grokDaemonCount is a Grok Build run's agents' steps off its daemon logs, by
// internal/sandbox/executor's storeRequests: each log in logs read from its
// size at the launch (start, `<size> <name>` a line), whole where it was not
// listed; answered requests and no step is [errCountUnknown].
type grokDaemonCount struct {
	start, logs    string
	from           map[string]int64
	tails          map[string]*recordTail
	steps, answers int
}

func newGrokDaemonCount(start, logs string) *grokDaemonCount {
	return &grokDaemonCount{start: start, logs: logs, tails: map[string]*recordTail{}}
}

// count is [hookLeft]'s count: an error where the launch measured no logs, as
// the run's own count then has none either.
func (g *grokDaemonCount) count() (int, error) {
	if g.from == nil {
		from, err := readDaemonStart(g.start)
		if err != nil {
			return 0, err
		}
		g.from = from
	}
	logs, err := filepath.Glob(filepath.Join(g.logs, "*.log"))
	if err != nil {
		return 0, err
	}
	for _, log := range logs {
		t, ok := g.tails[log]
		if !ok {
			t = &recordTail{path: log, off: g.from[filepath.Base(log)]}
			g.tails[log] = t
		}
		// A LOG GONE since the glob is passed over, as the run's count passes over
		// one it cannot read.
		if err = t.read(func(line []byte) {
			switch {
			case bytes.HasPrefix(line, []byte(grokStepPrefix)):
				g.steps++
			case bytes.HasPrefix(line, []byte(grokUsagePrefix)):
				g.answers++
			}
		}); err != nil && !os.IsNotExist(err) {
			return 0, err
		}
	}
	if g.steps == 0 && g.answers > 0 {
		return 0, errCountUnknown
	}
	return g.steps, nil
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

// museRequestCount is a Muse Code run's requests off its sessions' records, by
// internal/sandbox/executor's museTraceCount: the main record the pointer names
// past its lines at the launch, and each sub-agent's the script names in
// children (`<lines at the launch> <path>` a line), each request's trace and
// each compaction's summary requests; a line past [engineLineBytes] is a trace
// where either end names one, as that count counts a line it skips.
type museRequestCount struct {
	pointer, children string
	tails             map[string]*recordTail
	n                 int
}

func newMuseRequestCount(pointer, children string) *museRequestCount {
	return &museRequestCount{pointer: pointer, children: children, tails: map[string]*recordTail{}}
}

// made is [hookLeft]'s count.
func (m *museRequestCount) made() (int, error) {
	path, skip, err := readRecordPointer(m.pointer)
	if err != nil {
		return 0, err
	}
	records := map[string]int{path: skip}
	if raw, rerr := os.ReadFile(m.children); rerr == nil { //nolint:gosec // the run's own record
		for _, line := range strings.Split(string(raw), "\n") {
			lines, child, ok := strings.Cut(line, " ")
			if n, nerr := strconv.Atoi(lines); ok && nerr == nil && n >= 0 {
				records[child] = n
			}
		}
	}
	for path, skip := range records {
		t, ok := m.tails[path]
		if !ok {
			t = &recordTail{path: path, skip: skip, bound: engineLineBytes, long: m.long}
			m.tails[path] = t
		}
		if err = t.read(m.line); err != nil && !os.IsNotExist(err) {
			return 0, err
		}
	}
	return m.n, nil
}

// museTraceNeedle is how a trace's line names its kind
// (internal/sandbox/executor's museTraceNeedle).
const museTraceNeedle = `"kind":"model_input_trace_recorded"`

// long counts the request of a line past the bound, off its ends.
func (m *museRequestCount) long(head, tail []byte) {
	if bytes.Contains(head, []byte(museTraceNeedle)) || bytes.Contains(tail, []byte(museTraceNeedle)) {
		m.n++
	}
}

// line counts one session record's requests.
func (m *museRequestCount) line(raw []byte) {
	var rec struct {
		PayloadType string `json:"payload_type"`
		Payload     struct {
			Event struct {
				Kind        string `json:"kind"`
				Diagnostics []struct {
					Message *string `json:"message"`
					Reason  string  `json:"reason"`
				} `json:"diagnostics"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &rec) != nil || rec.PayloadType != "runtime.session" {
		return
	}
	switch rec.Payload.Event.Kind {
	case "model_input_trace_recorded":
		m.n++
	case "context_compaction_candidate":
		for _, d := range rec.Payload.Event.Diagnostics {
			var calls struct {
				ProviderCalls int `json:"provider_calls"`
			}
			if d.Reason == "summary_call_metrics" && d.Message != nil &&
				json.Unmarshal([]byte(*d.Message), &calls) == nil {
				m.n += calls.ProviderCalls
				return
			}
		}
	}
}
