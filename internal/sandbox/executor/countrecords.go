package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// The runners counted live off their harness's own records ([recordCounted],
// [agentsRecorded]), each by the rule its collection counts the same record by:
// read off the lines its script appends of it, or off the record itself
// ([recordCollected]).

// codexRolloutName is a rollout's file name, `rollout-<time>-<thread>.jsonl`.
var codexRolloutName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^rollout-[0-9A-Za-z.:-]+\.jsonl$`)
})

// codexRolloutPlace is where Codex keeps its rollouts.
func codexRolloutPlace(paths Paths) recordPlace {
	return recordPlace{root: paths.CodexSessions(), depth: 3, name: codexRolloutName()}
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
	spawned spawnedRecords
	most    sandbox.RequestCount
}

// Read implements [boxCount]: a rollout that could not be read fails the read,
// the others' count still standing.
func (c *codexThreadsCount) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	err := c.spawned.read(ctx, box, false, c.root, func() error { return c.name(ctx, box) })
	own, _ := c.root.rec.(*codexRolloutCount)
	if own == nil {
		return c.spawned.unread(c.most), err
	}
	requests, undecided := own.requests(), own.undecided()+c.root.lost+c.spawned.past
	for _, s := range c.spawned.records {
		if sub, _ := s.rec.(*codexRolloutCount); sub != nil {
			requests += sub.responses.spawnedUnder(own.responses.turns) + sub.skipped
			undecided += sub.undecided() + s.lost
		}
	}
	c.most = sandbox.RequestCount{Requests: max(c.most.Requests, requests), InFlight: c.root.inFlight,
		Undecided: max(c.most.Undecided, undecided)}
	return c.spawned.unread(c.most), err
}

// name starts a count of each sub-agent's rollout the script newly named, held
// to the place Codex keeps them ([recordPlace.holds]), as the run can write the
// names too; and to [spawnedRecordsMost] of them ([spawnedRecords]).
func (c *codexThreadsCount) name(ctx context.Context, box sandbox.Sandbox) error {
	paths := PathsFor(box)
	raw, err := box.ReadFile(ctx, paths.CodexSpawnedRecords())
	if err != nil {
		return fmt.Errorf("executor: reading the names of the run's sub-agents' rollouts: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	session := lines[0]
	if !codexSessionID().MatchString(session) {
		return nil
	}
	c.spawned.past = 0
	for _, path := range lines[1:] {
		if !codexRolloutPlace(paths).holds(path) || path == c.root.path || c.spawned.followed(path) {
			continue
		}
		if !c.spawned.follow(&recordCount{harness: codexSpawnedRollout{session: session}, path: path,
			bound: c.root.bound, readBytes: c.root.readBytes, inFlight: c.root.inFlight}, false) {
			c.spawned.past++
		}
	}
	return nil
}

// codexSessionID is a session's id as the script names one.
var codexSessionID = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9A-Za-z-]+$`)
})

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

// codexRolloutCount counts a rollout's steps as the collection counts the lines
// the script appends of it ([codexEvents.keepRollout], [codexRolloutSkipped]):
// skipped, those of lines past the bound. session is what a sub-agent's line
// holds to be the run's, nil for the run's own thread's.
//
// held is the newest response until the thread's next line says what it was: a
// `compacted` follows its summary's within 100 ms, a token_count between them
// (measured on 0.171.0 and 0.180.0), and a count never goes down.
type codexRolloutCount struct {
	responses       codexResponses
	held            *codexResponse
	skipped, unread int
	session         []byte
}

// codexTokenCount matches the one kind of line Codex writes between a summary's
// record and its `compacted`.
var codexTokenCount = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"event_msg","payload":[{]"type":"token_count"`)
})

// settle counts the held response, now a line opening with head and ending with
// tail follows it, less one that line says made a summary.
func (c *codexRolloutCount) settle(head, tail []byte) {
	if codexTokenCount().Match(head) {
		return
	}
	if c.held != nil {
		c.responses.step(*c.held)
		c.held = nil
	}
	if id, ok := codexCompactionOf(head, tail); ok {
		c.responses.compacted(id)
	}
}

// Line holds a response the script would append ([codexKept]).
func (c *codexRolloutCount) Line(line []byte) {
	c.settle(line, line)
	if codexKept().Match(line) && bytes.Contains(line, c.session) {
		if at, ok := codexResponseOf(line); ok {
			c.held = &at
		}
	}
}

// Skipped judges the line as the script wraps it, and only where the script
// would append it: its kind opens it ([codexRolloutKinds]).
func (c *codexRolloutCount) Skipped(line LongLine) {
	c.settle(line.Head, line.Tail)
	if !codexKept().Match(line.Head) || !bytes.Contains(line.Head, c.session) {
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
// request's record within a second of it (measured on 1.0.129: at most 0.67
// s, half under 0.32 s), so a run its count ends goes about one tick further
// past its cap than the watch's 2 s tick alone would let it.
func (Copilot) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.CopilotHome() + "/" + copilotSessionState, depth: 1,
		name: regexp.MustCompile(`^events\.jsonl$`)}.named(ctx, box, paths)
}

// recordTally implements [recordCounted]: the usage records the script appends
// to the stream after its mark ([copilotUsage]: a line opening with the type),
// each a request with its usage as [copilotEvents.Line] counts it; and the
// compactions the journal starts, which the stream starts too (measured on
// 1.0.129: 4 of each in compacted-each-request).
func (Copilot) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &copilotJournalCount{}, nil
}

// copilotUsagePrefix is how the script's awk picks a usage record out.
const copilotUsagePrefix = `{"type":"session.usage_record"`

// copilotJournalCount is a journal's count. A CHECKPOINT, the copy of an earlier
// record a rotation writes into a new head, is no step of its own, nor is a
// cancelled compaction's summary ([copilotEvents.Requests]).
type copilotJournalCount struct{ n, unread int }

func (c *copilotJournalCount) Line(line []byte) {
	var ev struct {
		Type       string `json:"type"`
		Checkpoint bool   `json:"checkpoint"`
		Data       struct {
			Usage             json.RawMessage `json:"usage"`
			CompactionAttempt string          `json:"compactionAttemptId"`
		} `json:"data"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Checkpoint {
		return
	}
	if bytes.HasPrefix(line, []byte(copilotUsagePrefix)) && wireObject(ev.Data.Usage) && ev.Data.CompactionAttempt == "" {
		c.n++
	}
}

// copilotAttemptNamed reports whether a usage record too long to read names the
// compaction whose summary it is of, at its end, where Copilot writes it.
func copilotAttemptNamed(line LongLine) bool {
	return bytes.Contains(line.Tail, []byte(`"compactionAttemptId":"`))
}

func (c *copilotJournalCount) Skipped(line LongLine) {
	switch t := lineType(line); {
	case bytes.Contains(line.Head, []byte(`"checkpoint":true`)):
	case t == "session.usage_record" && bytes.HasPrefix(line.Head, []byte(copilotUsagePrefix)) &&
		!copilotAttemptNamed(line):
		c.n++
	case t == "":
		c.unread++
	}
}

func (c *copilotJournalCount) requests() int  { return c.n }
func (c *copilotJournalCount) undecided() int { return c.unread }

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

// threadsCount implements [threadsCounted]: the main thread's record and each
// subagent's the script named ([musePointer]), a workflow's agents among them,
// each counted by the rule its collection counts the lines the script appends of
// it by ([museChildUsage]): its traces past the lines it held as the run began,
// and its compactions' summaries.
func (Muse) threadsCount(root *recordCount) boxCount {
	return threadRecordsOf(root, threadRecords{names: Paths.MuseChildRecords, holds: museChildPlace,
		record: museChildRecord{}})
}

// museChildPlace reports whether p is a subagent's record of the session whose
// main thread's is root: a session.jsonl below its `subagent/` tree, as `find`
// lists one, a subagent's own subagents' included.
func museChildPlace(_ Paths, root, p string) bool {
	parts, ok := partsUnder(root[:strings.LastIndex(root, "/")]+"/subagent", p)
	return ok && len(parts) > 1 && parts[len(parts)-1] == "session.jsonl"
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

// museTraceCount counts a session's agent steps as the collection counts the
// lines the script appends of it: its traces ([museTraceLine]), never its
// compactions' summaries, which are spend ([museCompactions]).
type museTraceCount struct{ n, unread int }

func (m *museTraceCount) Line(line []byte) {
	if museTraceLine(line) {
		m.n++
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

func (m *museTraceCount) requests() int  { return m.n }
func (m *museTraceCount) undecided() int { return m.unread }

// agentRecord implements [agentsRecorded]: the chat file beside the stream. The
// stream shows each step of the main agent and of a subagent it waits for, none
// of one working in the background and none of a side call's (measured on 0.28.4
// and 0.31.1); the session's records hold an api_response line for every
// answered request, side calls included, as it is answered (measured on 0.28.4:
// 31 for 31, 6 for 6 beside a 429 and a 500 its api_error lines record apart, 5
// for 5 left by a kill -9).
func (QwenCode) agentRecord() recordCollected { return qwenChatRecord{} }

// qwenChatRecord is the file a Qwen Code run's requests are recorded in, its
// session's chat file or the telemetry file beside it ([qwenTelemetryExt]), as a
// record they are counted off, live and at its collection alike.
type qwenChatRecord struct{}

// qwenChatName is the name of either, `<session>.jsonl` or
// `<session>.telemetry.json`, its session a UUID as the runner mints one.
var qwenChatName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(\.jsonl|` +
		regexp.QuoteMeta(qwenTelemetryExt) + `)$`)
})

// liveRecord implements [recordCounted]: the one of the two the script found the
// run's requests in, and its lines as the run began ([qwenPointer]).
func (qwenChatRecord) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.QwenDir() + "/projects", depth: 2, name: qwenChatName()}.named(ctx, box, paths)
}

// recordTally implements [recordCounted].
func (qwenChatRecord) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &qwenChatCount{}, nil
}

// collectsFromRecord implements [recordCollected].
func (qwenChatRecord) collectsFromRecord() {}

// qwenResponseHead opens the line that records one answered request, written
// whole by Qwen Code with its keys in this order (0.28.4 and 0.31.0).
const qwenResponseHead = `"subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_response"`

// qwenErrorHead opens the line of a request that failed, as qwenResponseHead
// does an answered one's.
const qwenErrorHead = `"subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_error"`

// The marks a request's line carries where it is one, each written past its
// reply's text: a subagent's of the model's own, by the task the model gave it;
// and a compression's, whichever agent's (0.31.1; 0.28.4 marks none).
const (
	qwenTaskMark = `"subagent_task_name":"`
	qwenSideMark = `"timing_excluded":true`
)

// qwenOwnAgents opens the name of each agent Qwen Code runs for itself, to
// extract, sort and recall its memory or a skill (read, 0.31.1).
const qwenOwnAgents = "managed-"

// qwenChatCount is that file's count of its subagents' steps, and of its
// answered requests, n, and what they spent: uncharged is the requests whose
// tokens it could not read, and failed its api_error lines, which n leaves out.
//
// A STEP IS WHAT ITS LINE MARKS AS ONE: a subagent's with a task and no
// compression's mark. So a side agent a later release adds is spend and no
// step, and open counts those neither marked nor Qwen Code's own by name
// ([unmarkedTally]). THE MAIN AGENT'S ARE THE STREAM'S, whose lines here look
// like a compression's on a release that marks none.
type qwenChatCount struct {
	n, unread, uncharged, failed int
	steps, open                  int
	spend                        runSpend
}

// agent judges an answered request by what its line says of its agent.
func (q *qwenChatCount) agent(name string, tasked, side bool) {
	switch {
	case name == "" && !tasked, side:
	case tasked:
		q.steps++
	case !strings.HasPrefix(name, qwenOwnAgents):
		q.open++
	}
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
				Agent  json.RawMessage `json:"subagent_name"`
				Task   json.RawMessage `json:"subagent_task_name"`
				Side   json.RawMessage `json:"timing_excluded"`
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
	if entry.Type != "system" || entry.Subtype != "ui_telemetry" {
		return
	}
	if ev.Name == "qwen-code.api_error" {
		q.failed++
	}
	if ev.Name != "qwen-code.api_response" {
		return
	}
	q.n++
	q.agent(looseString(ev.Agent), looseString(ev.Task) != "", looseTrue(ev.Side))
	input, cached := int(looseInt(ev.Input)), int(looseInt(ev.Cached))
	q.spend.input += max(0, input-cached)
	q.spend.cacheRead += max(0, cached)
	q.spend.output += max(0, int(looseInt(ev.Output)))
}

// Skipped reads a line too long to decode at its ends: an answered request's
// line names its event at its head, and is counted but not charged, its tokens
// unread, and a subagent's its marks at its tail; any other line its type; a
// head naming neither may be one the count cannot read.
func (q *qwenChatCount) Skipped(line LongLine) {
	switch {
	case bytes.Contains(line.Head, []byte(`"type":"system"`)) && bytes.Contains(line.Head, []byte(qwenResponseHead)):
		q.n++
		q.uncharged++
		q.agent("", inEither(line, qwenTaskMark), inEither(line, qwenSideMark))
	case bytes.Contains(line.Head, []byte(`"type":"system"`)) && bytes.Contains(line.Head, []byte(qwenErrorHead)):
		q.failed++
	case windowField(line.Head, "type", false) == "":
		q.unread++
	}
}

// recordSpend implements [recordSpender].
func (q *qwenChatCount) recordSpend() recordSpend {
	return recordSpend{spend: q.spend, requests: q.n, uncharged: q.uncharged, unread: q.unread,
		failed: q.failed}
}

func (q *qwenChatCount) requests() int  { return q.steps }
func (q *qwenChatCount) undecided() int { return q.unread }

// unmarked implements [unmarkedTally].
func (q *qwenChatCount) unmarked() int { return q.open + q.unread }
