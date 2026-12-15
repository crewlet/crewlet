package executor

import (
	"bufio"
	"context"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/jsonscan"
)

// ANTIGRAVITY CLI'S RECORD, read as a transcript: one step a line, appended as
// the conversation goes and across resumes (measured on 1.5.30), each
// `{"step_index","source","type","status","created_at","content",...}`. A
// USER_INPUT step is the brief, its text inside the harness's
// `<USER_REQUEST>` frame; a PLANNER_RESPONSE one response, its words in
// `content` and its calls in `tool_calls` (`{"name","args"}`, no id); a
// GENERIC step a call's output; a SYSTEM_MESSAGE step a hook's injected
// message (the run's notes, [agyHookFrame]) or one of the harness's own. Any
// other type (ERROR_MESSAGE among them) is no part of the conversation.

// agyRecord reads one conversation's record from r into b on the bounded line
// walk ([lineWalk.setupBounded]), step by step, until b's page is whole or r
// ends.
func (b *transcriptBuilder) agyRecord(ctx context.Context, r io.Reader) error {
	a := &agyReading{}
	a.setupBounded(b, a, bufio.NewReaderSize(r, lineChunkBytes))
	return a.member(ctx)
}

// agyParts joins a step's one text as one part.
var agyParts = joinRule{anyKind: true}

// agyReading is a person's transcript of one record: each step's type, time,
// text and calls, its text shaped as each kind a type may pick until the
// type, which may follow it, picks one.
type agyReading struct {
	lineWalk
	mistyped     bool
	typ, stamp   string
	brief, words textJoin
	result, note textJoin
	calls        callList
	name, input  valueText
	s            entryShape
}

// Step types of 1.5.30's record.
const (
	agyStepUser     = "USER_INPUT"
	agyStepResponse = "PLANNER_RESPONSE"
	agyStepOutput   = "GENERIC"
	agyStepSystem   = "SYSTEM_MESSAGE"
)

func (r *agyReading) start() {
	r.mistyped, r.typ, r.stamp = false, "", ""
	r.textStart()
	r.calls.reset(r.b.seen)
}

// textStart starts the step's text in each reading: one written again
// replaces it.
func (r *agyReading) textStart() {
	b := r.b
	r.brief.start(b, TranscriptEntry{Kind: EntryBrief}, b.shapes(EntryBrief, b.seen), agyParts)
	r.words.start(b, TranscriptEntry{Kind: EntryModel}, b.shapes(EntryModel, b.seen), agyParts)
	r.result.start(b, TranscriptEntry{Kind: EntryToolResult}, b.shapes(EntryToolResult, b.seen), agyParts)
	r.note.start(b, TranscriptEntry{Kind: EntryBrief}, false, agyParts)
}

func (*agyReading) own(*valueText) error { return nil }

func (r *agyReading) linesPast() error { return r.b.linesPast("record", "lines") }

func (*agyReading) said() error { return nil }

// took notes whether a member's field took its value: one it refuses refuses
// the line.
func (r *agyReading) took(ok bool) { r.mistyped = r.mistyped || !ok }

// record reads a step's type, time, text and calls.
func (r *agyReading) record() error {
	return r.members(func(name string, k jsonscan.Kind) error {
		var ok bool
		var err error
		switch name {
		case "type":
			r.typ, ok, err = r.wordField(k)
		case "created_at":
			r.stamp, ok, err = r.wordField(k)
		case "content":
			r.textStart()
			ok, err = r.content(k)
		case "tool_calls":
			r.calls.reset(r.b.seen)
			ok, err = r.listField(k, r.call)
		default:
			return r.scan.Skip()
		}
		r.took(ok)
		return err
	})
}

// content reads a step's text, a string or null, into each reading.
func (r *agyReading) content(k jsonscan.Kind) (bool, error) {
	switch k {
	case jsonscan.Null:
		return true, nil
	case jsonscan.String:
	default:
		return false, r.scan.Skip()
	}
	tee := io.MultiWriter(&r.brief, &r.words, &r.result, &r.note)
	joins := []*textJoin{&r.brief, &r.words, &r.result, &r.note}
	for _, j := range joins {
		j.partStart()
		j.partText()
	}
	err := r.read(tee)
	for _, j := range joins {
		j.partEnd()
	}
	return true, err
}

// call reads one of a response's calls, an object or null: its tool's name and
// its arguments, compacted as written.
func (r *agyReading) call(k jsonscan.Kind) error {
	var tool toolName
	var input *valueText
	called := k == jsonscan.ObjectStart
	ok, err := r.objectField(k, func(name string, k jsonscan.Kind) error {
		var took bool
		var readErr error
		switch name {
		case "name":
			tool, took, readErr = r.toolName(&r.name, k)
		case "args":
			if input != nil {
				input.drop()
			}
			input = r.input.begin(r.b, TranscriptEntry{Kind: EntryToolCall}, r.calls.shapes(r.b))
			c := jsonCompactor{w: r.asWritten(input)}
			if readErr = r.scan.Tee(&c); readErr == nil {
				readErr = r.skip(k)
			}
			took = true
		default:
			return r.scan.Skip()
		}
		r.took(took)
		return readErr
	})
	r.took(ok)
	switch {
	case err == nil && called:
		r.calls.add(r.b, input, tool, "")
	case input != nil:
		input.drop()
	}
	return err
}

// commit commits the step its type picks; a line a field refused is said as no
// record.
func (r *agyReading) commit() error {
	b, s := r.b, &r.s
	if r.mistyped {
		return r.refused()
	}
	at := chatStamp(r.stamp)
	s.reset(b.seen)
	switch r.typ {
	case agyStepUser:
		if text, held := r.brief.text(); held {
			b.proseInto(s, EntryBrief, agyRequest(text))
		} else if r.brief.said() {
			s.add(b, textAs(b, &r.brief, s, EntryBrief), at)
		}
	case agyStepResponse:
		words := r.words.said()
		if words {
			s.add(b, textAs(b, &r.words, s, EntryModel), at)
		}
		if err := b.commitThread(s, at); err != nil {
			return err
		}
		return r.calls.commitAfter(b, words, at)
	case agyStepOutput:
		p := b.held(TranscriptEntry{Kind: EntryToolResult}, "", s.next())
		if r.result.said() {
			p = textAs(b, &r.result, s, EntryToolResult)
		}
		s.addEvent(b, p, at, claudeEvent{kind: eventResult})
	case agyStepSystem:
		// A HOOK'S MESSAGE IS THE NOTES, LATE CALLS AND WAKES IT CARRIES, each
		// under an engine heading, its take's token off; the harness's own
		// messages carry none, and past the value bound none is read.
		if text, held := r.note.text(); held {
			if inner := withoutTakeToken(agyHookText(text)); opensWithHeading(inner) {
				b.proseInto(s, EntryBrief, inner)
			}
		}
	default:
		return nil
	}
	return b.commitThread(s, at)
}

// agyRequest is a USER_INPUT step's text without the harness's frame: what
// `<USER_REQUEST>` holds, or the whole text where it holds none.
func agyRequest(text string) string {
	_, rest, ok := strings.Cut(text, "<USER_REQUEST>\n")
	if !ok {
		return text
	}
	request, _, ok := strings.Cut(rest, "\n</USER_REQUEST>")
	if !ok {
		return text
	}
	return request
}

// agyHookFrame is what 1.5.30 frames an injected system message in, as its
// record and its request hold it, and agyInjectHead and agyStopFrame what it
// heads a PreInvocation hook's message and a Stop hook's reason with inside it
// (measured).
const (
	agyHookFrame  = "<SYSTEM_MESSAGE>\n"
	agyInjectHead = "The following system message was injected by a PreInvocation hook:\n"
	agyStopFrame  = "Stop hook blocked termination: "
)

// agyHookText is a SYSTEM_MESSAGE step's message without the harness's
// frame: what its last `<SYSTEM_MESSAGE>` holds, a hook's head off.
func agyHookText(text string) string {
	if at := strings.LastIndex(text, agyHookFrame); at >= 0 {
		text, _, _ = strings.Cut(text[at+len(agyHookFrame):], "\n</SYSTEM_MESSAGE>")
	}
	return strings.TrimPrefix(strings.TrimPrefix(text, agyInjectHead), agyStopFrame)
}
