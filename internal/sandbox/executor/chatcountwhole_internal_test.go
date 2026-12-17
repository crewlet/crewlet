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

// THE WHOLE-LINE COUNTS OF A CHAT FILE (Qwen Code's) are the oracles the
// counts on the walk are held to (chatcountscan_internal_test.go): the reads
// this build made before it, each line held to its bound and decoded whole,
// with what the walk decides applied where it decides it: a line trimmed of
// white space JSON takes no blank for is unread; a restart past
// [sandbox.RestartIDMaxBytes] leaves its count unread; a Qwen Code message of
// more calls and answers than [qwenCountIDs], or more calls open, is unread. A
// key written twice in a member a count reads leaves the walk's count unread,
// which no oracle applies: a test of its own holds it.

// countWhole is a count's whole-line read: it takes a line, and counts.
type countWhole interface {
	line(raw []byte)
	count(marks countMarks, taken int64) *sandbox.ResumedCount
	unread()
}

func (c *qwenCountingWhole) unread() { c.marks = c.marks.with(sandbox.CountUnread) }

// chatFileLinesWhole hands c each line of r, one chat file, held whole to
// [codexRolloutLineMaxBytes] and trimmed ([codexLines]), a blank one passed
// over, a torn last one never read, one past the bound failing the read; a
// line with white space about it that JSON takes no blank for is unread, as
// the walk's scanner refuses it.
func chatFileLinesWhole(ctx context.Context, r io.Reader, c countWhole) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for n := 1; ; n++ {
		line, past, err := codexRolloutLine(br)
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("executor: reading chat file line %d: %w", n, err)
		case past:
			return fmt.Errorf("%w: line %d", errChatLine, n)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		body := bytes.TrimSpace(line)
		switch {
		case len(body) == 0:
		case !bytes.Equal(body, bytes.Trim(line, " \t\r\n")):
			c.unread()
		default:
			c.line(body)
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
func (c *qwenCountingWhole) line(raw []byte) {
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
