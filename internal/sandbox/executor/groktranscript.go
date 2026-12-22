package executor

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/jsonscan"
)

// transcript reads a Grok Build archive ([grokArchiveFormat]): each session's
// record, `<session>.jsonl` at the archive's top, a message a line in the
// shape the helper exports (Cursor's ConversationHistory, as Grok Build 2.0
// runs Cursor's harness underneath), read by [grokReading]: the first its
// main thread and each subagent's, after it, a thread named by its session.
// Any other member, a session's store among them, is passed unread. Every record's lines count against
// [TranscriptBounds.ReadLines].
func (Grok) transcript(ctx context.Context, b *transcriptBuilder, archive io.Reader) error {
	tr := tar.NewReader(archive)
	b.handed.r = tr
	r := newGrokReading(b, bufio.NewReaderSize(&b.handed, lineChunkBytes))
	main := ""
	for {
		h, err := tr.Next()
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("%w: %w", errNotTar, err)
		}
		session, ok := grokRecordMember(h.Name)
		if !ok {
			continue
		}
		if main == "" {
			main = session
		}
		b.thread = ""
		if session != main {
			b.thread = session
		}
		if h.Typeflag != tar.TypeReg {
			if err := b.unread("a transcript of the harness's record is not a plain file in the archive, " +
				"and was not read"); err != nil {
				return err
			}
			continue
		}
		r.framed = 0
		r.lines.Reset(&b.handed)
		if err := r.member(ctx); err != nil {
			return err
		}
	}
}

// grokRecordMember is the session whose record an archive's member named name
// is, `<session>.jsonl` at the archive's top, and false for any other member.
func grokRecordMember(name string) (string, bool) {
	clean := path.Clean(name)
	session, ok := strings.CutSuffix(clean, ".jsonl")
	if !ok || session == "" || strings.ContainsAny(session, "/.") {
		return "", false
	}
	return session, true
}

// A GROK RECORD LINE IS ONE MESSAGE OF ITS ConversationHistory, as the helper
// exports it: `{"user"|"assistant"|"tool": {...}}`, its content a list of parts, each
// `{"text":{"text"}}` or `{"toolCall":{"toolCallId","toolName","argsJson"}}`.
// Its members are read by its whole-line decode's fields ([fieldKind]): a line
// one of them refuses, or that holds no message, is no record. A message's text
// is its parts' words joined; a call's arguments, a string of JSON, are
// compacted within the value bound and shown as written past it (R3).

// grokReading is a person's transcript of one conversation on the bounded
// line walk ([lineWalk.setupBounded]), in recorded order: a user's message is
// the brief, an assistant's its words and a call per tool call, a tool's its
// result, failed where the record marks it so or its words, within the value
// bound, are Grok Build's own of a call it failed ([grokFailedCall]). A line
// holding more than one message is read as its user's, else its assistant's.
type grokReading struct {
	lineWalk
	mistyped bool
	// Each message as written last: whether it is one (an object, not null),
	// and its words; an assistant's calls, a tool's call and failure.
	user, assistant, tool bool
	// hook is a line of a hook's answer (grok_helper.mjs): its words are
	// notes, never a brief.
	hook                 bool
	brief, words, result textJoin
	calls                callList
	callID               string
	failed               bool
	name, input          valueText
	s                    entryShape
}

// newGrokReading is a person's reading into b of the members lines reads.
func newGrokReading(b *transcriptBuilder, lines *bufio.Reader) *grokReading {
	r := &grokReading{}
	r.setupBounded(b, r, lines)
	return r
}

// grokParts is how a message's parts are joined: every text part's words
// that are not blank, a blank line between each two.
var grokParts = joinRule{anyKind: true, sep: "\n\n", dropBlank: true}

// start starts the record the next line holds.
func (r *grokReading) start() {
	r.mistyped, r.user, r.assistant, r.tool, r.hook = false, false, false, false, false
	r.userStart()
	r.assistantStart()
	r.toolStart()
}

// userStart, assistantStart and toolStart start a message of their kind: one
// written again replaces it.
func (r *grokReading) userStart() {
	r.brief.start(r.b, TranscriptEntry{Kind: EntryBrief}, r.b.shapes(EntryBrief, r.b.seen), grokParts)
}

func (r *grokReading) assistantStart() {
	r.words.start(r.b, TranscriptEntry{Kind: EntryModel}, r.b.shapes(EntryModel, r.b.seen), grokParts)
	r.calls.reset(r.b.seen)
}

func (r *grokReading) toolStart() {
	r.result.start(r.b, TranscriptEntry{Kind: EntryToolResult}, r.b.shapes(EntryToolResult, r.b.seen),
		grokParts)
	r.callID, r.failed = "", false
}

func (*grokReading) own(*valueText) error { return nil }

func (r *grokReading) linesPast() error { return r.b.linesPast("record", "lines") }

// took notes whether a member's field took its value: one it refuses refuses
// the line.
func (r *grokReading) took(ok bool) { r.mistyped = r.mistyped || !ok }

// record reads a line's messages.
func (r *grokReading) record() error {
	return r.members(func(name string, k jsonscan.Kind) error {
		var ok bool
		var err error
		switch name {
		case "user":
			r.userStart()
			r.user = k == jsonscan.ObjectStart
			ok, err = r.message(k, &r.brief, nil, r.userStart)
		case "assistant":
			r.assistantStart()
			r.assistant = k == jsonscan.ObjectStart
			ok, err = r.message(k, &r.words, &r.calls, r.assistantStart)
		case "tool":
			r.toolStart()
			r.tool = k == jsonscan.ObjectStart
			ok, err = r.toolMessage(k)
		case "hook":
			var event string
			event, ok, err = r.wordField(k)
			r.hook = event != ""
		default:
			return r.scan.Skip()
		}
		r.took(ok)
		return err
	})
}

// message reads a user's or an assistant's message, its content's words
// joined into j and, where calls is not nil, its tool calls added to it;
// restart starts its content again where it is written again.
func (r *grokReading) message(k jsonscan.Kind, j *textJoin, calls *callList, restart func()) (bool, error) {
	return r.objectField(k, func(name string, k jsonscan.Kind) error {
		if name != "content" {
			return r.scan.Skip()
		}
		restart()
		ok, err := r.content(j, k, calls)
		r.took(ok)
		return err
	})
}

// toolMessage reads a tool's message: its call, its content's words and its
// failure.
func (r *grokReading) toolMessage(k jsonscan.Kind) (bool, error) {
	return r.objectField(k, func(name string, k jsonscan.Kind) error {
		var ok bool
		var err error
		switch name {
		case "toolCallId":
			r.callID, ok, err = r.wordField(k)
		case "toolName":
			ok, err = r.typedField(k, fieldString)
		case "content":
			r.result.start(r.b, TranscriptEntry{Kind: EntryToolResult}, r.b.shapes(EntryToolResult, r.b.seen),
				grokParts)
			ok, err = r.content(&r.result, k, nil)
		case "isError":
			r.failed, ok, err = r.flagField(k)
		default:
			return r.scan.Skip()
		}
		r.took(ok)
		return err
	})
}

// content reads a message's content, a list of parts or null, and reports
// whether its field takes it.
func (r *grokReading) content(j *textJoin, k jsonscan.Kind, calls *callList) (bool, error) {
	return r.listField(k, func(k jsonscan.Kind) error { return r.part(j, k, calls) })
}

// part reads one part of a content, an object or null: its text joined into
// j, and its tool call added to calls where calls is not nil. A text written
// again replaces it; past the bound it loses the join (R2).
func (r *grokReading) part(j *textJoin, k jsonscan.Kind, calls *callList) error {
	j.partStart()
	texts := 0
	var call bool
	var id string
	var tool toolName
	var input *valueText
	ok, err := r.objectField(k, func(name string, k jsonscan.Kind) error {
		var ok bool
		var err error
		switch name {
		case "text":
			if texts++; texts > 1 {
				j.partText()
			}
			ok, err = r.objectField(k, func(name string, k jsonscan.Kind) error {
				if name != "text" {
					return r.scan.Skip()
				}
				j.partText()
				switch k {
				case jsonscan.String:
					return r.read(j)
				case jsonscan.Null:
					return nil
				}
				r.took(false)
				return r.scan.Skip()
			})
		case "toolCall":
			if input != nil {
				input.drop()
			}
			call, id, tool, input = k == jsonscan.ObjectStart, "", toolName{}, nil
			ok, err = r.objectField(k, func(name string, k jsonscan.Kind) error {
				var took bool
				var readErr error
				switch {
				case name != "toolCallId" && name != "toolName" && name != "argsJson":
					return r.scan.Skip()
				case calls == nil:
					took, readErr = r.typedField(k, fieldString)
				case name == "toolCallId":
					id, took, readErr = r.wordField(k)
				case name == "toolName":
					tool, took, readErr = r.toolName(&r.name, k)
				default:
					if input != nil {
						input.drop()
					}
					input, took, readErr = r.args(k, calls)
				}
				r.took(took)
				return readErr
			})
		default:
			return r.scan.Skip()
		}
		r.took(ok)
		return err
	})
	j.partEnd()
	r.took(ok)
	switch {
	case err == nil && call && calls != nil:
		calls.add(r.b, input, tool, id)
	case input != nil:
		input.drop()
	}
	return err
}

// args reads a call's arguments, a string of JSON or null (none), into the
// call's input: compacted within the value bound ([compactJSON]), as written
// past it (R3). It reports whether a string field takes the value.
func (r *grokReading) args(k jsonscan.Kind, calls *callList) (*valueText, bool, error) {
	switch k {
	case jsonscan.Null:
		return nil, true, nil
	case jsonscan.String:
	default:
		return nil, false, r.scan.Skip()
	}
	t := r.input.begin(r.b, TranscriptEntry{Kind: EntryToolCall}, calls.shapes(r.b))
	if err := r.read(t); err != nil {
		t.drop()
		return nil, true, err
	}
	if !t.past {
		t.held = append(t.held[:0], compactJSON(t.held)...)
	}
	return t, true, nil
}

// commit commits the message the line holds, a line of none or one a field
// refused said as no record.
func (r *grokReading) commit() error {
	b, s := r.b, &r.s
	if r.mistyped || !r.user && !r.assistant && !r.tool {
		return r.refused()
	}
	s.reset(b.seen)
	switch {
	case r.user && r.hook:
		// A HOOK'S WORDS ARE THE NOTES, LATE CALLS AND WAKES THEY CARRY, each
		// under an engine heading; past the value bound they carry none.
		if text, held := r.brief.text(); held && opensWithHeading(text) {
			b.proseInto(s, EntryBrief, text)
		}
	case r.user:
		if r.brief.said() {
			s.add(b, textAs(b, &r.brief, s, EntryBrief), time.Time{})
		}
	case r.assistant:
		words := r.words.said()
		if words {
			s.add(b, textAs(b, &r.words, s, EntryModel), time.Time{})
		}
		if err := b.commitThread(s, time.Time{}); err != nil {
			return err
		}
		return r.calls.commitAfter(b, words, time.Time{})
	default:
		// A JOIN OF NO WORDS IS EMPTY, whatever blank part runs past the
		// bound (R2).
		p := b.held(TranscriptEntry{Kind: EntryToolResult}, "", s.next())
		if r.result.said() {
			p = textAs(b, &r.result, s, EntryToolResult)
		}
		if p.entry.Kind == EntryToolResult {
			said, _ := r.result.text()
			p.entry.Failed = r.failed || strings.HasPrefix(said, grokFailedCall)
		}
		s.addEvent(b, p, time.Time{}, claudeEvent{kind: eventResult, id: r.callID})
	}
	return b.commitThread(s, time.Time{})
}
