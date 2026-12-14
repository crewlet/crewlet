package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// The runners counted live off their harness's own records ([recordCounted],
// [recordsCounted]), each by the rule its collection counts the same record by:
// read off the lines its script appends of it, or off the record itself
// ([recordCollected]).

// codexRolloutName is a rollout's file name, `rollout-<time>-<thread>.jsonl`.
var codexRolloutName = regexp.MustCompile(`^rollout-[0-9A-Za-z.:-]+\.jsonl$`)

// liveRecord implements [recordCounted]: the rollout the script found for the
// run's thread, and its lines before the run began ([codexPointer]).
func (Codex) liveRecord(ctx context.Context, box sandbox.Sandbox, paths Paths) (string, int, bool, error) {
	return recordPlace{root: paths.CodexSessions(), depth: 3, name: codexRolloutName}.named(ctx, box, paths)
}

// recordTally implements [recordCounted].
func (Codex) recordTally(context.Context, sandbox.Sandbox, Paths) (recordTally, error) {
	return &codexRolloutCount{}, nil
}

// codexRolloutCount counts a rollout's responses as the collection counts the lines
// the script appends of it ([codexEvents.keepRollout], [codexRolloutSkipped]).
type codexRolloutCount struct{ responses, unread int }

// Line counts a response the script would append ([codexKept]).
func (c *codexRolloutCount) Line(line []byte) {
	if codexKept.Match(line) && codexResponseLine(line) {
		c.responses++
	}
}

// Skipped judges the line as the script wraps it, and only where the script
// would append it: its kind opens it ([codexRolloutKinds]).
func (c *codexRolloutCount) Skipped(line LongLine) {
	if !codexKept.Match(line.Head) {
		return
	}
	response, undecided := codexRolloutSkipped(wrapped(line, `{"type":"`+codexRolloutEvent+`","line":`, "}"))
	if response {
		c.responses++
	}
	if undecided {
		c.unread++
	}
}

func (c *codexRolloutCount) requests() int  { return c.responses }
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

// museTraceCount counts a session's model requests as the collection counts the
// lines the script appends of it ([museTraceLine], [museTraceSkipped]).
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

// countedRecords implements [recordsCounted]: the chat file beside the stream.
// The stream shows the driver's usage of each request but none of a
// compression's side requests (measured on 0.28.4: 1 of 2); the chat file
// writes an api_response line for every answered request, side requests
// included, a few milliseconds after it (3 ms median, measured: 31 for 31, 6
// for 6 beside a 429 and a 500 its api_error lines record apart, 3 for 3 with
// a compression's 2). So the count is their larger, live and at collection.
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

// qwenChatCount is a chat file's count of its answered requests.
type qwenChatCount struct{ n, unread int }

func (q *qwenChatCount) Line(line []byte) {
	var entry struct {
		Type          string `json:"type"`
		Subtype       string `json:"subtype"`
		SystemPayload struct {
			UIEvent struct {
				Name string `json:"event.name"`
			} `json:"uiEvent"`
		} `json:"systemPayload"`
	}
	if json.Unmarshal(line, &entry) == nil && entry.Type == "system" && entry.Subtype == "ui_telemetry" &&
		entry.SystemPayload.UIEvent.Name == "qwen-code.api_response" {
		q.n++
	}
}

// Skipped reads a line too long to decode at its head: an answered request's
// line names its event there, any other line its type; a head naming neither
// may be one the count cannot read.
func (q *qwenChatCount) Skipped(line LongLine) {
	switch {
	case bytes.Contains(line.Head, []byte(`"type":"system"`)) && bytes.Contains(line.Head, []byte(qwenResponseHead)):
		q.n++
	case windowField(line.Head, "type", false) == "":
		q.unread++
	}
}

func (q *qwenChatCount) requests() int  { return q.n }
func (q *qwenChatCount) undecided() int { return q.unread }
