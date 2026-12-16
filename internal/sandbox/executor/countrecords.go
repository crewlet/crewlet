package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// The runners counted live off their harness's own records ([recordCounted],
// [recordsCounted]), each by the rule its collection counts the same record by:
// read off the lines its script appends of it, or off the record itself
// ([recordCollected]).

// codexRolloutName is a rollout's file name, `rollout-<time>-<thread>.jsonl`.
var codexRolloutName = regexp.MustCompile(`^rollout-[0-9A-Za-z.:-]+\.jsonl$`)

// codexRolloutPlace is where Codex keeps its rollouts.
func codexRolloutPlace(paths Paths) recordPlace {
	return recordPlace{root: paths.CodexSessions(), depth: 3, name: codexRolloutName}
}

// liveRecord implements [recordCounted]: the rollout the script found for the
// run's thread, and its lines before the run began ([codexPointer]).
func (Codex) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return codexRolloutPlace(paths).named(ctx, box, paths)
}

// threadsCount implements [threadsCounted].
func (Codex) threadsCount(root *recordCount) boxCount { return &codexThreadsCount{root: root} }

// codexThreadsCount is a Codex run's live count: its own thread's rollout, and
// each rollout of a sub-agent's the script named ([codexSpawnedPointer]), summed
// by the collection's rule ([codexResponses]): a sub-agent's response counts
// under one of the run's own turns, so an earlier run's never does, however
// many of its lines the rollout holds.
type codexThreadsCount struct {
	root    *recordCount
	spawned []*recordCount
	most    sandbox.RequestCount
}

// Read implements [boxCount]: a rollout that could not be read fails the read,
// the others' count still standing.
func (c *codexThreadsCount) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error) {
	_, err := c.root.Read(ctx, box)
	errs := []error{err, c.name(ctx, box)}
	for _, s := range c.spawned {
		_, err := s.Read(ctx, box)
		errs = append(errs, err)
	}
	own, _ := c.root.rec.(*codexRolloutCount)
	if own == nil {
		return c.most, errors.Join(errs...)
	}
	requests, undecided := own.requests(), own.undecided()
	for _, s := range c.spawned {
		if sub, _ := s.rec.(*codexRolloutCount); sub != nil {
			requests += sub.responses.spawnedUnder(own.responses.turns) + sub.skipped
			undecided += sub.undecided()
		}
	}
	c.most = sandbox.RequestCount{Requests: max(c.most.Requests, requests), InFlight: c.root.inFlight,
		Undecided: max(c.most.Undecided, undecided)}
	return c.most, errors.Join(errs...)
}

// name starts a count of each sub-agent's rollout the script newly named, held
// to the place Codex keeps them ([recordPlace.holds]), as the run can write the
// names too; and to [spawnedRecordsMost] of them.
func (c *codexThreadsCount) name(ctx context.Context, box sandbox.Sandbox) error {
	paths := PathsFor(box)
	raw, err := box.ReadFile(ctx, paths.CodexSpawnedRecords())
	if err != nil {
		return fmt.Errorf("executor: reading the names of the run's sub-agents' rollouts: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	session := lines[0]
	if !codexSessionID.MatchString(session) {
		return nil
	}
	for _, path := range lines[1:] {
		if len(c.spawned) >= spawnedRecordsMost {
			return nil
		}
		if !codexRolloutPlace(paths).holds(path) || path == c.root.path || slices.ContainsFunc(c.spawned,
			func(s *recordCount) bool { return s.path == path }) {
			continue
		}
		c.spawned = append(c.spawned, &recordCount{harness: codexSpawnedRollout{session: session}, path: path,
			bound: c.root.bound, readBytes: c.root.readBytes, inFlight: c.root.inFlight})
	}
	return nil
}

// codexSessionID is a session's id as the script names one.
var codexSessionID = regexp.MustCompile(`^[0-9A-Za-z-]+$`)

// spawnedRecordsMost is how many sub-agents' records a live count reads, each
// opened at every 2-second read of the watch. Each has made a request, so a run
// of 256 is past any cap but one larger still, and the bound is what a run that
// writes the names itself can cost its node. The collection counts every one.
const spawnedRecordsMost = 256

// codexSpawnedRollout is a sub-agent's rollout as a record: its place is in the
// names the script wrote, and it counts the session's records alone, as the
// script appends them ([codexSpawned]).
type codexSpawnedRollout struct{ session string }

// liveRecord implements [recordCounted]; a count of one starts at its path.
func (codexSpawnedRollout) liveRecord(context.Context, sandbox.Sandbox, Paths) (string, int, bool, error) {
	return "", 0, false, nil
}

// recordTally implements [recordCounted].
func (r codexSpawnedRollout) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &codexRolloutCount{session: []byte(`"session_id":"` + r.session + `"`)}, nil
}

// recordTally implements [recordCounted].
func (Codex) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &codexRolloutCount{}, nil
}

// codexRolloutCount counts a rollout's responses as the collection counts the lines
// the script appends of it ([codexEvents.keepRollout], [codexRolloutSkipped]):
// skipped, those of lines past the bound. session is what a sub-agent's line
// holds to be the run's, nil for the run's own thread's.
type codexRolloutCount struct {
	responses       codexResponses
	skipped, unread int
	session         []byte
}

// Line counts a response the script would append ([codexKept]).
func (c *codexRolloutCount) Line(line []byte) {
	if codexKept.Match(line) && bytes.Contains(line, c.session) {
		c.responses.add(line)
	}
}

// Skipped judges the line as the script wraps it, and only where the script
// would append it: its kind opens it ([codexRolloutKinds]).
func (c *codexRolloutCount) Skipped(line LongLine) {
	if !codexKept.Match(line.Head) || !bytes.Contains(line.Head, c.session) {
		return
	}
	response, undecided := codexRolloutSkipped(wrapped(line, `{"type":"`+codexRolloutEvent+`","line":`, "}"))
	if response {
		c.skipped++
	}
	if undecided {
		c.unread++
	}
}

func (c *codexRolloutCount) requests() int  { return c.responses.count() + c.skipped }
func (c *codexRolloutCount) undecided() int { return c.unread }

// liveRecord implements [recordCounted]: the session's events.jsonl, and its
// lines as the run began ([copilotJournalAtLaunch]). IT LAGS: Copilot writes a
// request's record about a second after it (measured on 1.0.114: at most 1.2
// s, half under 0.6 s), so a run its count ends goes about one tick further
// past its cap than the watch's 2 s tick alone would let it.
func (Copilot) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.CopilotHome() + "/" + copilotSessionState, depth: 1,
		name: regexp.MustCompile(`^events\.jsonl$`)}.named(ctx, box, paths)
}

// recordTally implements [recordCounted]: the usage records the script appends
// to the stream after its mark ([copilotUsage]: a line opening with the type),
// each a request with its usage as [copilotEvents.Line] counts it; and the
// compactions the journal starts, which the stream starts too (measured on
// 1.0.114: 529 of each in one run).
func (Copilot) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &copilotJournalCount{}, nil
}

// copilotUsagePrefix is how the script's awk picks a usage record out.
const copilotUsagePrefix = `{"type":"session.usage_record"`

// copilotJournalCount is a journal's count. A CHECKPOINT, the copy of an earlier
// record a rotation writes into a new head, is no request of its own.
type copilotJournalCount struct{ n, compactions, unread int }

func (c *copilotJournalCount) Line(line []byte) {
	var ev struct {
		Type       string `json:"type"`
		Checkpoint bool   `json:"checkpoint"`
		Data       struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"data"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Checkpoint {
		return
	}
	switch {
	case ev.Type == "session.compaction_start":
		c.compactions++
	case bytes.HasPrefix(line, []byte(copilotUsagePrefix)) && wireObject(ev.Data.Usage):
		c.n++
	}
}

func (c *copilotJournalCount) Skipped(line LongLine) {
	switch t := lineType(line); {
	case bytes.Contains(line.Head, []byte(`"checkpoint":true`)):
	case t == "session.compaction_start":
		c.compactions++
	case t == "session.usage_record" && bytes.HasPrefix(line.Head, []byte(copilotUsagePrefix)):
		c.n++
	case t == "":
		c.unread++
	}
}

func (c *copilotJournalCount) requests() int  { return c.n + c.compactions }
func (c *copilotJournalCount) undecided() int { return c.unread }

// countedRecords implements [recordsCounted]: the chat file, beside the
// telemetry's counter ([GeminiCLI.keptCounters]), each a lower bound of the
// run's requests and neither the whole. The chat file shows each main-model
// response at once (at most 0.14 s behind it, measured on 0.70.0) and never a
// side call on the flash model; the telemetry shows the side calls too (41 for
// 41), but a batch at a time, and an exit that skips Gemini CLI's flush (its
// own turn limit's, exit 53, or an end the engine asks) loses its last
// unflushed batch (8 of 20 at a cap of 20). So the count is their larger. NOT
// COUNTED: side calls in that last batch before such an exit.
func (GeminiCLI) countedRecords() []recordCounted {
	return []recordCounted{geminiChatRecord{}}
}

// geminiChatRecord is a Gemini CLI run's chat file as a record its requests
// are counted off ([GeminiCLI.countedRecords]): read live, its collection's
// count being the helper's of the same file, which the script appends to the
// stream ([geminiEvents.Requests]).
type geminiChatRecord struct{}

// geminiChatName is a session's chat file name, `session-<time>-<id8>.jsonl`.
var geminiChatName = regexp.MustCompile(`^session-[0-9A-Za-z.:_-]+\.jsonl$`)

// liveRecord implements [recordCounted]: the chat file the script found for
// the run's session ([geminiPointer]).
func (geminiChatRecord) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.GeminiChats(), depth: 0, name: geminiChatName}.named(ctx, box, paths)
}

// recordTally implements [recordCounted]: the helper's own rule
// (gemini_helper.mjs, usage): the distinct responses with tokens, but those the
// session held as the run began ([Paths.GeminiUsageBefore]). Where that list
// was never written the helper counts none, and the script names no record
// ([geminiPointer]).
func (geminiChatRecord) recordTally(ctx context.Context, box sandbox.Sandbox, paths Paths) (recordTally, error) {
	raw, err := box.ReadFile(ctx, paths.GeminiUsageBefore())
	if err != nil {
		return nil, fmt.Errorf("executor: reading the responses the session held as the run began: %w", err)
	}
	before := map[string]bool{}
	for _, id := range strings.Split(string(raw), "\n") {
		before[id] = true
	}
	return &geminiChatCount{before: before, ids: map[string]bool{}}, nil
}

// geminiChatCount is a chat file's count. ONE ID A RESPONSE: the file appends a
// response's entry again as it completes (measured on 0.70.0: 91 entries for
// 31 responses). The ids held are the responses', one a request.
type geminiChatCount struct {
	before, ids map[string]bool
	unread      int
}

func (g *geminiChatCount) Line(line []byte) {
	var entry struct {
		Type   string          `json:"type"`
		ID     string          `json:"id"`
		Tokens json.RawMessage `json:"tokens"`
	}
	if json.Unmarshal(line, &entry) != nil || entry.Type != "gemini" || entry.ID == "" ||
		!jsTruthy(entry.Tokens) {
		return
	}
	g.add(entry.ID)
}

// Skipped reads the entry's kind and id at its head, where the file writes
// them; a line whose head names no kind may be a response the count cannot read.
func (g *geminiChatCount) Skipped(line LongLine) {
	switch t := windowField(line.Head, "type", false); {
	case t == "gemini" && windowField(line.Head, "id", false) != "":
		g.add(windowField(line.Head, "id", false))
	case t == "":
		g.unread++
	}
}

func (g *geminiChatCount) add(id string) {
	if !g.before[id] {
		g.ids[id] = true
	}
}

func (g *geminiChatCount) requests() int  { return len(g.ids) }
func (g *geminiChatCount) undecided() int { return g.unread }

// jsTruthy reports whether a JSON value reads as true where the helper tests
// it: present, and neither null, false, a zero nor an empty string.
func jsTruthy(v json.RawMessage) bool {
	switch s := strings.TrimSpace(string(v)); s {
	case "", "null", "false", `""`:
		return false
	default:
		var n float64
		return json.Unmarshal([]byte(s), &n) != nil || n != 0
	}
}

// liveRecord implements [recordCounted]: the main thread's session.jsonl the
// script found for the run's session, and its lines as the run began
// ([musePointer]).
func (Muse) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.MuseSessions(), depth: 4,
		name: regexp.MustCompile(`^session\.jsonl$`)}.named(ctx, box, paths)
}

// recordTally implements [recordCounted].
func (Muse) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &museTraceCount{}, nil
}

// threadsCount implements [threadsCounted].
func (Muse) threadsCount(root *recordCount) boxCount { return &museThreadsCount{root: root} }

// museThreadsCount is a Muse Code run's live count: its main thread's record
// and each subagent's the script named ([musePointer]), a workflow's agents
// among them, each counted by the rule its collection counts the lines the
// script appends of it by ([museChildUsage]): its traces past the lines it held
// as the run began, and its compactions' summaries.
type museThreadsCount struct {
	root     *recordCount
	children []*recordCount
	most     sandbox.RequestCount
}

// Read implements [boxCount]: a record that could not be read fails the read,
// the others' count still standing.
func (c *museThreadsCount) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error) {
	_, err := c.root.Read(ctx, box)
	errs := []error{err}
	if c.root.path != "" {
		errs = append(errs, c.name(ctx, box))
	}
	for _, child := range c.children {
		_, err := child.Read(ctx, box)
		errs = append(errs, err)
	}
	own, _ := c.root.rec.(*museTraceCount)
	if own == nil {
		return c.most, errors.Join(errs...)
	}
	requests, undecided := own.requests(), own.undecided()
	for _, child := range c.children {
		if t, _ := child.rec.(*museTraceCount); t != nil {
			requests += t.requests()
			undecided += t.undecided()
		}
	}
	c.most = sandbox.RequestCount{Requests: max(c.most.Requests, requests), InFlight: c.root.inFlight,
		Undecided: max(c.most.Undecided, undecided)}
	return c.most, errors.Join(errs...)
}

// name starts a count of each subagent's record the script newly named, held
// to the main thread's session directory's `subagent/` tree, as the run can
// write the names too; and to [spawnedRecordsMost] of them.
func (c *museThreadsCount) name(ctx context.Context, box sandbox.Sandbox) error {
	raw, err := box.ReadFile(ctx, PathsFor(box).MuseChildRecords())
	if err != nil {
		return fmt.Errorf("executor: reading the names of the run's subagents' records: %w", err)
	}
	under := c.root.path[:strings.LastIndex(c.root.path, "/")] + "/subagent/"
	for _, line := range strings.Split(string(raw), "\n") {
		if len(c.children) >= spawnedRecordsMost {
			return nil
		}
		before, named, ok := strings.Cut(line, " ")
		skip := lineCount(before)
		if !ok || skip < 0 || !museChildPlace(under, named) || slices.ContainsFunc(c.children,
			func(r *recordCount) bool { return r.path == named }) {
			continue
		}
		c.children = append(c.children, &recordCount{harness: museChildRecord{}, path: named, skip: skip,
			bound: c.root.bound, readBytes: c.root.readBytes, inFlight: c.root.inFlight})
	}
	return nil
}

// museChildPlace reports whether p is a subagent's record under the tree
// under: a session.jsonl below it with no part that climbs, stays or names
// nothing, as `find` lists one, a subagent's own subagents' included.
func museChildPlace(under, p string) bool {
	rest, ok := strings.CutPrefix(p, under)
	if !ok || !strings.HasSuffix(rest, "/session.jsonl") {
		return false
	}
	for _, part := range strings.Split(rest, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// museChildRecord is a subagent's record as a record: its place is in the names
// the script wrote, and it counts as the main thread's does.
type museChildRecord struct{}

// liveRecord implements [recordCounted]; a count of one starts at its path.
func (museChildRecord) liveRecord(context.Context, sandbox.Sandbox, Paths) (string, int, bool, error) {
	return "", 0, false, nil
}

// recordTally implements [recordCounted].
func (museChildRecord) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &museTraceCount{}, nil
}

// museTraceCount counts a session's model requests as the collection counts the
// lines the script appends of it: its traces ([museTraceLine]) and its
// compactions' summaries ([museCompactions]).
type museTraceCount struct {
	n, unread   int
	compactions museCompactions
}

func (m *museTraceCount) Line(line []byte) {
	if museTraceLine(line) {
		m.n++
	} else {
		m.compactions.line(line)
	}
}

// Skipped judges a line the script would append, one holding the trace's kind
// at an end, as the collection does. A record names its payload's type before
// its payload, so a line whose head is no session event's is none; an event's
// keys are sorted, its kind among them, so a session event whose ends show no
// trace may be one the count cannot read.
func (m *museTraceCount) Skipped(line LongLine) {
	switch {
	case inEither(line, museTraceNeedle):
		m.n++
	case bytes.Contains(line.Head, []byte(`"payload_type":"runtime.session"`)):
		m.unread++
	}
}

func (m *museTraceCount) requests() int  { return m.n + m.compactions.calls }
func (m *museTraceCount) undecided() int { return m.unread }

// countedRecords implements [recordsCounted]: the chat file beside the stream.
// The stream shows the driver's usage of each request but none of a
// compression's (measured on 0.28.4: 18 of 46 with a compression every three
// requests); the chat file writes an api_response line for every answered
// request, compressions included, as it is answered (measured: 31 for 31, 6
// for 6 beside a 429 and a 500 its api_error lines record apart, 5 for 5 left
// by a kill -9). So the count is their larger, live and at collection, and the
// run's spend is the chat file's ([qwenChatCount.recordSpend]).
func (QwenCode) countedRecords() []recordCounted { return []recordCounted{qwenChatRecord{}} }

// qwenChatRecord is a Qwen Code run's chat file as a record its requests are
// counted off ([QwenCode.countedRecords]), live and at its collection alike.
type qwenChatRecord struct{}

// qwenChatName is a session's chat file name, `<session>.jsonl`, its session
// a UUID as the runner mints one.
var qwenChatName = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.jsonl$`)

// liveRecord implements [recordCounted]: the chat file the script found for
// the run's session, and its lines as the run began ([qwenPointer]).
func (qwenChatRecord) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.QwenDir() + "/projects", depth: 2, name: qwenChatName}.named(ctx, box, paths)
}

// recordTally implements [recordCounted].
func (qwenChatRecord) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &qwenChatCount{}, nil
}

// collectsFromRecord implements [recordCollected].
func (qwenChatRecord) collectsFromRecord() {}

// qwenResponseHead opens the chat line that records one answered request,
// written whole by Qwen Code with its keys in this order (0.28.4).
const qwenResponseHead = `"subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_response"`

// qwenChatCount is a chat file's count of its answered requests and what they
// spent: uncharged is the requests it counted whose tokens it could not read.
type qwenChatCount struct {
	n, unread, uncharged int
	spend                runSpend
}

// Line counts an answered request's line and charges its tokens, which hold
// what the stream's usage of the same request holds (measured on 0.28.4:
// input_token_count is inputTokens, the whole prompt, the cache inside it;
// cached_content_token_count is cachedReadTokens; output_token_count is
// outputTokens, the thoughts inside it), so [qwenEvents.countRequest]'s
// accounting. A line holding the event's head that does not decode may be a
// request the count cannot read; none is charged.
func (q *qwenChatCount) Line(line []byte) {
	var entry struct {
		Type          string `json:"type"`
		Subtype       string `json:"subtype"`
		SystemPayload struct {
			UIEvent struct {
				Name   string          `json:"event.name"`
				Input  json.RawMessage `json:"input_token_count"`
				Output json.RawMessage `json:"output_token_count"`
				Cached json.RawMessage `json:"cached_content_token_count"`
			} `json:"uiEvent"`
		} `json:"systemPayload"`
	}
	if json.Unmarshal(line, &entry) != nil {
		if bytes.Contains(line, []byte(qwenResponseHead)) {
			q.unread++
		}
		return
	}
	ev := entry.SystemPayload.UIEvent
	if entry.Type != "system" || entry.Subtype != "ui_telemetry" || ev.Name != "qwen-code.api_response" {
		return
	}
	q.n++
	input, cached := int(looseInt(ev.Input)), int(looseInt(ev.Cached))
	q.spend.input += max(0, input-cached)
	q.spend.cacheRead += max(0, cached)
	q.spend.output += max(0, int(looseInt(ev.Output)))
}

// Skipped reads a line too long to decode at its head: an answered request's
// line names its event there, and is counted but not charged, its tokens
// unread; any other line its type; a head naming neither may be one the count
// cannot read.
func (q *qwenChatCount) Skipped(line LongLine) {
	switch {
	case bytes.Contains(line.Head, []byte(`"type":"system"`)) && bytes.Contains(line.Head, []byte(qwenResponseHead)):
		q.n++
		q.uncharged++
	case windowField(line.Head, "type", false) == "":
		q.unread++
	}
}

// recordSpend implements [recordSpender].
func (q *qwenChatCount) recordSpend() recordSpend {
	return recordSpend{spend: q.spend, requests: q.n, uncharged: q.uncharged, unread: q.unread}
}

func (q *qwenChatCount) requests() int  { return q.n }
func (q *qwenChatCount) undecided() int { return q.unread }
