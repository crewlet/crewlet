package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE WHOLE-LINE COUNTS OF A CHAT FILE (Qwen Code's, and Copilot CLI's
// journal) are the oracles the counts on the walk are held to
// (chatcountscan_internal_test.go): each line held to its bound and decoded
// whole, with what the walk decides applied where it decides it: a line trimmed
// of white space JSON takes no blank for is unread; a restart past
// [sandbox.RestartIDMaxBytes] leaves its count unread; a Qwen Code message of
// more calls and answers than [qwenCountIDs], or more calls open, is unread. A
// key written twice in a member Qwen Code's count reads leaves the walk's count
// unread, which no oracle applies: a test of its own holds it.

// countWhole is a count's whole-line read: it takes a line, size its bytes with
// its break, and counts; keepsTorn as [chatCounter]'s.
type countWhole interface {
	line(raw []byte, size int64)
	count(marks countMarks, taken int64) *sandbox.ResumedCount
	unread()
	keepsTorn() bool
}

func (c *qwenCountingWhole) unread() { c.marks = c.marks.with(sandbox.CountUnread) }

func (*qwenCountingWhole) keepsTorn() bool { return false }

// chatFileLinesWhole hands c each line of r, one chat file, held whole to
// [codexRolloutLineMaxBytes] and trimmed ([codexLines]), a blank one passed
// over, a torn last one read only where c keeps it and it is one JSON object,
// one past the bound failing the read; a line with white space about it that
// JSON takes no blank for is unread, as the walk's scanner refuses it.
func chatFileLinesWhole(ctx context.Context, r io.Reader, c countWhole) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for n := 1; ; n++ {
		line, past, err := codexRolloutLine(br)
		torn := errors.Is(err, io.EOF)
		switch {
		case err != nil && !torn:
			return fmt.Errorf("executor: reading chat file line %d: %w", n, err)
		case torn && (!c.keepsTorn() || !past && (!wireObject(bytes.Trim(line, " \t\r")) || !json.Valid(line))):
			return nil
		case past:
			return fmt.Errorf("%w: line %d", errChatLine, n)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		size := int64(len(line))
		if torn {
			size++
		}
		body := bytes.TrimSpace(line)
		switch {
		case len(body) == 0:
		case !bytes.Equal(body, bytes.Trim(line, " \t\r\n")):
			c.unread()
		default:
			c.line(body, size)
		}
		if torn {
			return nil
		}
	}
}

// countWholeOf reads chat into c under release's rules alone, and is the
// marks of its count and the read's error.
func countWholeOf(ctx context.Context, c countWhole, chat []byte, release, measured string) (countMarks, error) {

	var marks countMarks
	if release != measured {
		marks = marks.with(sandbox.CountRelease)
	}
	err := chatFileLinesWhole(ctx, bytes.NewReader(chat), c)
	if err != nil {
		marks = marks.with(sandbox.CountUnread)
	}
	return marks, err
}

// qwenCountingWhole is one walk's account of a Qwen Code chat file for its count
// ([qwenCountingWhole.line]): the anchor's figure, the bytes of every message
// after it, the calls no answer followed, the images and the bytes of tool
// answers since the restart, whether the restart's own history did not read,
// and what the walk could not read.
type qwenCountingWhole struct {
	anchored, compacted, unsure, historyUnread bool
	base, tail, answers                        int64
	restart                                    string
	open                                       map[string]bool
	images                                     int
	marks                                      countMarks
}

// qwenCountLineWhole is one record as the count reads it.
type qwenCountLineWhole struct {
	UUID    json.RawMessage `json:"uuid"`
	Type    json.RawMessage `json:"type"`
	Subtype json.RawMessage `json:"subtype"`
	Message json.RawMessage `json:"message"`
	Usage   json.RawMessage `json:"usageMetadata"`
	Payload json.RawMessage `json:"systemPayload"`
}

// qwenCountUsageWhole is a reply's usage as the count reads it, nil where absent.
type qwenCountUsageWhole struct {
	Prompt     *int64 `json:"promptTokenCount"`
	Candidates *int64 `json:"candidatesTokenCount"`
	Thoughts   *int64 `json:"thoughtsTokenCount"`
	Total      *int64 `json:"totalTokenCount"`
}

// line reads one record: a compression restarts the count at its new size; a
// reply with a figure anchors it again; every other message adds its bytes.
func (c *qwenCountingWhole) line(raw []byte, _ int64) {
	var w qwenCountLineWhole
	var kind, subtype string
	if !wireObject(raw) || wireAlias(raw, &w) != nil || wireDecode(w.Type, &kind) != nil {
		c.marks = c.marks.with(sandbox.CountUnread)
		return
	}
	_ = wireDecode(w.Subtype, &subtype)
	switch {
	case kind == "system" && subtype == "chat_compression":
		c.compression(w)
	case kind == "assistant":
		if figure, ok, read := qwenFigureWhole(w.Usage); !read {
			c.unsure = true
		} else if ok {
			c.anchored, c.unsure, c.base, c.tail = true, false, figure, 0
		}
		c.message(w.Message)
	case kind == "user" || kind == "tool_result":
		c.message(w.Message)
	}
}

// compression restarts the count at a chat_compression: its uuid the restart,
// its history's images and answers counted, its new size the figure where it
// reads. A history that does not read is marked for good: no later reply
// counts what it restores ([qwenCountingWhole.count]).
func (c *qwenCountingWhole) compression(w qwenCountLineWhole) {
	c.restart = ""
	_ = wireDecode(w.UUID, &c.restart)
	c.open, c.images, c.answers, c.tail = map[string]bool{}, 0, 0, 0
	c.anchored, c.compacted, c.unsure = false, true, false
	var payload struct {
		Info struct {
			New *int64 `json:"newTokenCount"`
		} `json:"info"`
		History json.RawMessage `json:"compressedHistory"`
	}
	var history []json.RawMessage
	c.historyUnread = wireDecode(w.Payload, &payload) != nil || absent(payload.History) ||
		wireDecode(payload.History, &history) != nil
	for _, content := range history {
		c.images += qwenImagesWhole(content)
		c.answers += qwenAnswerBytesWhole(content)
	}
	if !c.historyUnread && payload.Info.New != nil && *payload.Info.New > 0 {
		c.anchored, c.compacted, c.base = true, false, *payload.Info.New
	}
}

// qwenFigureWhole is what 0.28.4 reads off a reply's usage: its prompt beside its
// output where the prompt is above zero (the larger of the total and the
// three parts), its total where it names no prompt; ok false where it reads
// none (the reply is passed over), read false where the usage does not decode.
func qwenFigureWhole(raw json.RawMessage) (figure int64, ok, read bool) {
	if absent(raw) {
		return 0, false, true
	}
	var u qwenCountUsageWhole
	if wireDecode(raw, &u) != nil {
		return 0, false, false
	}
	of := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return max(*p, 0)
	}
	switch {
	case u.Prompt != nil && *u.Prompt > 0:
		return max(of(u.Total), *u.Prompt+of(u.Candidates)+of(u.Thoughts)), true, true
	case u.Prompt == nil && of(u.Total) > 0:
		return *u.Total, true, true
	}
	return 0, false, true
}

// message adds a record's message to the tail, a token a byte, and reads its
// calls and answers and images.
func (c *qwenCountingWhole) message(raw json.RawMessage) {
	if absent(raw) {
		return
	}
	c.tail += int64(len(raw))
	c.images += qwenImagesWhole(raw)
	c.answers += qwenAnswerBytesWhole(raw)
	var m struct {
		Parts []struct {
			Call *struct {
				ID string `json:"id"`
			} `json:"functionCall"`
			Answer *struct {
				ID string `json:"id"`
			} `json:"functionResponse"`
		} `json:"parts"`
	}
	if wireDecode(raw, &m) != nil {
		return
	}
	if c.open == nil {
		c.open = map[string]bool{}
	}
	calls := 0
	for _, p := range m.Parts {
		switch {
		case p.Call != nil:
			c.open[p.Call.ID], calls = true, calls+1
		case p.Answer != nil:
			delete(c.open, p.Answer.ID)
			calls++
		}
	}
	// THE WALK'S BOUND ON A MESSAGE'S CALLS AND ON THOSE OPEN ([qwenCountIDs]).
	if calls > qwenCountIDs || len(c.open) > qwenCountIDs {
		c.marks = c.marks.with(sandbox.CountUnread)
	}
}

// qwenAnswerBytesWhole is at least the characters of the tool answers a message's
// parts hold, toward [qwenClearsAt]: each answer's bytes as the file holds
// them, which JSON.stringify wrote, never fewer than its UTF-16 units; the
// whole message where its parts do not read.
func qwenAnswerBytesWhole(raw json.RawMessage) int64 {
	var m struct {
		Parts []struct {
			Answer json.RawMessage `json:"functionResponse"`
		} `json:"parts"`
	}
	if wireDecode(raw, &m) != nil {
		return int64(len(raw))
	}
	var n int64
	for _, p := range m.Parts {
		if !absent(p.Answer) {
			n += int64(len(p.Answer))
		}
	}
	return n
}

// qwenImagesWhole is how many inline or file data parts a message's parts hold,
// directly or in a tool answer's own parts.
func qwenImagesWhole(raw json.RawMessage) int {
	type data struct {
		Inline json.RawMessage `json:"inlineData"`
		File   json.RawMessage `json:"fileData"`
	}
	var m struct {
		Parts []struct {
			data
			Answer *struct {
				Parts []data `json:"parts"`
			} `json:"functionResponse"`
		} `json:"parts"`
	}
	if wireDecode(raw, &m) != nil {
		return 0
	}
	n := 0
	count := func(d data) {
		if !absent(d.Inline) || !absent(d.File) {
			n++
		}
	}
	for _, p := range m.Parts {
		count(p.data)
		if p.Answer != nil {
			for _, d := range p.Answer.Parts {
				count(d)
			}
		}
	}
	return n
}

// count is the count c read, under marks the read set before the walk, with
// taken bytes put back ([chatCounter]): the anchor's figure, every message
// after it and a failure for each call left unanswered;
// [sandbox.CountCompacted] for a compression whose size or
// history does not read, [sandbox.CountUsage] where nothing recorded a figure
// or the newest usage does not read, [sandbox.CountMasked] where the answers
// since the restart, a failure for each unanswered call among them, may reach
// [qwenClearsAt].
func (c *qwenCountingWhole) count(marks countMarks, taken int64) *sandbox.ResumedCount {
	marks |= c.marks
	// THE WALK'S RESTART PAST WHAT A COUNT CARRIES, unread as it is read.
	if len(c.restart) > sandbox.RestartIDMaxBytes {
		marks = marks.with(sandbox.CountUnread)
	}
	switch {
	case c.historyUnread || c.compacted && !c.anchored:
		marks = marks.with(sandbox.CountCompacted)
	case !c.anchored || c.unsure:
		marks = marks.with(sandbox.CountUsage)
	}
	// WHAT THE SCRUB TOOK OUT may have been any answer's: on the answers'
	// bytes, and a token a byte on the figure.
	if c.answers+taken+int64(len(c.open))*qwenSyntheticFailureBytes >= qwenClearsAt {
		marks = marks.with(sandbox.CountMasked)
	}
	if c.images >= qwenImageCompaction {
		marks = marks.with(sandbox.CountMedia)
	}
	restart := c.restart
	out := &sandbox.ResumedCount{Restart: &restart}
	switch mark := marks.first(); mark {
	case "":
		out.Tokens = c.base + c.tail + taken + int64(len(c.open))*qwenSyntheticFailureBytes
	case sandbox.CountUnread, sandbox.CountRelease:
		out.Mark, out.Restart = mark, nil
	default:
		out.Mark = mark
	}
	return out
}

// copilotCountingWhole is one walk's account of a Copilot journal for its
// count ([copilotCounting]), each line decoded whole.
type copilotCountingWhole struct {
	stated, compacted, prompted, image, restarted, cut, cutting bool
	base, tail, tools, open                                     int64
	restart, model, tier                                        string
	marks                                                       countMarks
}

// anchor is what the count was made under ([copilotCounting.anchor]).
func (c *copilotCountingWhole) anchor() string { return copilotAnchor(c.tier, c.model) }

func (c *copilotCountingWhole) unread() { c.marks = c.marks.with(sandbox.CountUnread) }

func (*copilotCountingWhole) keepsTorn() bool { return true }

// copilotCountLineWhole is one record as the count reads it, and
// copilotCountDataWhole its data.
type copilotCountLineWhole struct {
	ID        json.RawMessage `json:"id"`
	Type      json.RawMessage `json:"type"`
	Agent     json.RawMessage `json:"agentId"`
	Timestamp json.RawMessage `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

type copilotCountDataWhole struct {
	ClientTurn   json.RawMessage `json:"clientTurnId"`
	Delivery     json.RawMessage `json:"delivery"`
	Success      json.RawMessage `json:"success"`
	Attempt      json.RawMessage `json:"compactionAttemptId"`
	Selected     json.RawMessage `json:"selectedModel"`
	New          json.RawMessage `json:"newModel"`
	Tier         json.RawMessage `json:"contextTier"`
	System       json.RawMessage `json:"systemTokens"`
	Conversation json.RawMessage `json:"conversationTokens"`
	Requests     json.RawMessage `json:"toolRequests"`
	Attachments  json.RawMessage `json:"attachments"`
	Result       json.RawMessage `json:"result"`
	Usage        json.RawMessage `json:"usage"`
}

// line reads one record, size its bytes with its break: a shutdown or an
// applied compaction stating the session's size restarts the count there; any
// other of the main agent's that may be a message adds its bytes.
func (c *copilotCountingWhole) line(raw []byte, size int64) {
	var l copilotCountLineWhole
	var d copilotCountDataWhole
	var u struct {
		Interaction json.RawMessage `json:"interactionType"`
		Tools       json.RawMessage `json:"toolTokenCount"`
	}
	var kind, agent, interaction, word string
	object := func(raw json.RawMessage, v any) bool {
		return absent(raw) || wireObject(raw) && wireAlias(raw, v) == nil
	}
	text := func(raw json.RawMessage, v *string) bool { return absent(raw) || wireDecode(raw, v) == nil }
	if !wireObject(raw) || wireAlias(raw, &l) != nil || !text(l.Type, &kind) || wordWhole(kind) == "" || !text(l.Agent, &agent) ||
		!text(l.Timestamp, &word) || !object(l.Data, &d) || !text(d.ClientTurn, &word) || !text(d.Delivery, &word) ||
		!object(d.Usage, &u) || !text(u.Interaction, &interaction) {
		c.unread()
		return
	}
	if agent != "" {
		return
	}
	interaction = wordWhole(interaction)
	stated := looseInt(d.System) > 0 && looseInt(d.Conversation) > 0 && !c.cutting
	state := func() {
		c.stated, c.compacted, c.image, c.cut = true, false, false, false
		c.base, c.tail = looseInt(d.System)+looseInt(d.Conversation), 0
	}
	restart := func(id json.RawMessage) {
		c.restart, c.restarted = "", true
		_ = wireDecode(id, &c.restart)
	}
	switch {
	case kind == "session.compaction_complete" && string(d.Success) != "false":
		if restart(d.Attempt); stated {
			state()
		}
		c.compacted = !stated
		return
	case kind == "session.shutdown" && stated:
		state()
		return
	case kind == "session.start", kind == "session.resume", kind == "session.model_change":
		c.model, c.tier = "", ""
		_, _, _ = wireDecode(d.Selected, &c.model), wireDecode(d.New, &c.model), wireDecode(d.Tier, &c.tier)
		c.cutting = c.cutting && kind == "session.model_change"
	case kind == "session.context_cleared", kind == "session.truncation", kind == "session.snapshot_rewind":
		restart(l.ID)
		c.cut, c.cutting = c.cut || kind == "session.truncation", c.cutting || kind == "session.truncation"
	case kind == "session.usage_record" && interaction == copilotMainRequest:
		c.tools = max(c.tools, looseInt(u.Tools))
	case kind == "system.message":
		c.prompted = true
	case kind == "assistant.message":
		c.open += elementsWhole(d.Requests)
	case kind == "tool.execution_complete":
		c.open = max(0, c.open-1)
	}
	var result struct {
		Images json.RawMessage `json:"binaryResultsForLlm"`
	}
	if wireObject(d.Result) {
		_ = wireAlias(d.Result, &result)
	}
	c.image = c.image || kind == copilotAsset || elementsWhole(d.Attachments)+elementsWhole(result.Images) > 0
	switch kind {
	case "hook.start", "assistant.turn_start", "assistant.turn_end", "tool.execution_start", "session.start",
		"session.permissions_changed", "session.permission_grants_recorded", "session.tool_baseline",
		"session.usage_record", "session.info":
		return
	case "hook.end":
		bare := true
		if wireObject(l.Data) {
			_ = eachKeyInPlace(l.Data, func(name []byte, _ json.RawMessage) error {
				bare = bare && (string(name) == "hookInvocationId" || string(name) == "hookType" || string(name) == "success")
				return nil
			})
		}
		if bare {
			return
		}
	}
	c.tail += size
}

// elementsWhole is how many elements the list raw holds, 0 where it is none.
func elementsWhole(raw json.RawMessage) int64 {
	var list []json.RawMessage
	if absent(raw) || wireDecode(raw, &list) != nil {
		return 0
	}
	return int64(len(list))
}

// count is the count c read, under marks the read set before the walk, with
// taken bytes put back ([copilotCounting.count]).
func (c *copilotCountingWhole) count(marks countMarks, taken int64) *sandbox.ResumedCount {
	marks |= c.marks
	if c.restarted && (c.restart == "" || len(c.restart) > sandbox.RestartIDMaxBytes) {
		marks = marks.with(sandbox.CountUnread)
	}
	if c.compacted {
		marks = marks.with(sandbox.CountCompacted)
	}
	if c.tools == 0 || !c.stated && !c.prompted {
		marks = marks.with(sandbox.CountUsage)
	}
	if c.cut {
		marks = marks.with(sandbox.CountCleared)
	}
	if c.image {
		marks = marks.with(sandbox.CountMedia)
	}
	restart := c.restart
	out := &sandbox.ResumedCount{Restart: &restart}
	switch mark := marks.first(); mark {
	case "":
		out.Tokens = c.base + c.tail + c.tools + c.open*copilotInterruptedBytes + taken
	case sandbox.CountUnread, sandbox.CountRelease:
		out.Mark, out.Restart = mark, nil
	default:
		out.Mark = mark
	}
	return out
}
