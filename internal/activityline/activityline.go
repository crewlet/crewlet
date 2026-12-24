// Package activityline is the grammar of an executor's activity transcript: a
// tagged line per tool call, input line and result, and per line of what the run
// heard in a meet, the agent's words untagged.
// A call's last result is its result: a harness may show a command as gone well
// whose record says, once the run is over, that it failed.
// The executor writes it and every reader parses it here; the dashboard copies [Tags].
package activityline

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Tag opens a line of the grammar; the agent's own words carry none ([Say]).
type Tag string

const (
	// Say is a line of what the agent or its harness wrote: no tag.
	Say Tag = ""
	// TagCall is a tool call: its number in the run, its tool and a preview
	// of its subject (a command, a path, a pattern).
	TagCall Tag = "tool"
	// TagInput is one line of a call's whole subject, written where the
	// preview does not hold it.
	TagInput Tag = "input"
	// TagOK is a call's result where it succeeded, with how long it ran where
	// the harness says.
	TagOK Tag = "ok"
	// TagFailed is a call's result where it failed, with the first line of why.
	TagFailed Tag = "failed"
	// TagSteer is what its harness says as it hands the run a person's note or a
	// message while it works.
	TagSteer Tag = "steer"
	// TagHeard is one line of a message the run was given in a meet: its number
	// among those the run heard, and the key of who wrote it, none for Crewlet's.
	TagHeard Tag = "heard"
	// TagError is how a run that did not succeed ended.
	TagError Tag = "error"
	// TagNote is the engine's own word about the transcript: lines it did
	// not read, or a middle the record's bound left out.
	TagNote Tag = "note"
)

// Tags is every tag, in the order the dashboard's ACTIVITY_TAGS lists them.
var Tags = []Tag{TagCall, TagInput, TagOK, TagFailed, TagSteer, TagHeard, TagError, TagNote}

// Valid reports whether this build writes t.
func (t Tag) Valid() bool {
	for _, known := range Tags {
		if t == known {
			return true
		}
	}
	return t == Say
}

// DetailLimit bounds a call's preview and a failure's line, in bytes, markers
// included: a readable command line.
const DetailLimit = 160

// InputLimit bounds a call's whole subject as [TagInput] lines carry it, in
// bytes: a script of some two hundred lines, so the record's 256 KiB still
// holds dozens of such calls besides the rest. A message's words are held to it
// too, twice the most one said in a meet weighs.
const InputLimit = 8 << 10

// Took is how long a call ran, where its harness says.
type Took struct {
	D     time.Duration
	Known bool
}

// Line is one line of the grammar, read by [Parse].
type Line struct {
	Tag Tag
	// Seq is the call's number in its run, from 1, on a call, an input and
	// a result, 0 on a result whose call is not known; and a message's among
	// those the run heard, from 1.
	Seq int
	// Tool is a call's tool, as its harness names it.
	Tool string
	// Who is the key of a heard message's writer, "" for Crewlet.
	Who string
	// Text is a call's preview, an input line, a failure's first line, or
	// the words of any other line.
	Text string
	// More is a call's count of subject lines past its first.
	More int
	// Took is a result's duration.
	Took Took
}

// Redacted is a call's subject, or why it failed, with no secret left in it and
// trimmed. A TYPE, so every text is redacted ONCE and WHOLE before any part of
// it is cut or digested, and all its parts say the same: a token cut first
// survives as a fragment no rule recognises.
type Redacted string

// Redact is s as [Redacted] holds it.
func Redact(s string) Redacted { return Redacted(strings.TrimSpace(redact.Secrets(s))) }

// First is the text's first line within limit bytes, markers included: "…"
// where the line is cut, a count of the lines after it.
func (r Redacted) First(limit int) string { return cut(string(r), limit) }

// Call is a call's lines: its header and, where the preview does not hold the
// subject whole, the subject a line at a time within [InputLimit].
func Call(seq int, tool string, given Redacted) []string {
	subject := string(given)
	head := tag(TagCall, seq, Took{}) + " " + tool
	if subject == "" {
		return []string{head}
	}
	preview := given.First(DetailLimit)
	lines := []string{head + ": " + preview}
	if !strings.Contains(subject, "\n") && preview == subject {
		return lines
	}
	return append(lines, Input(seq, given)...)
}

// Input is the lines of a call's whole subject, within [InputLimit]: the
// call's own where its header holds it cut ([Call]), and by themselves where a
// harness says what a call was given only once it is over.
func Input(seq int, given Redacted) []string {
	return under(tag(TagInput, seq, Took{}), given)
}

// Heard is the lines of the seq-th message the run heard in a meet, whole within
// [InputLimit]: who is its writer's key, "" for Crewlet's own word.
func Heard(seq int, who string, said Redacted) []string {
	opening := "[" + string(TagHeard) + " " + strconv.Itoa(seq)
	if who != "" {
		opening += " " + strings.Map(func(r rune) rune {
			if r == ']' || unicode.IsSpace(r) {
				return '_'
			}
			return r
		}, who)
	}
	return under(opening+"]", said)
}

// under is text's lines within [InputLimit], each opened by opening; none for no
// text.
func under(opening string, text Redacted) []string {
	whole := string(text)
	if whole == "" {
		return nil
	}
	held := whole
	if len(held) > InputLimit {
		// WHOLE LINES: a line cut part way would read as all of it.
		held = textcut.Bytes(whole, InputLimit)
		if end := strings.LastIndexByte(held, '\n'); end > 0 {
			held = held[:end]
		} else {
			held = textcut.Within(whole, InputLimit)
		}
	}
	var lines []string
	for _, l := range strings.Split(held, "\n") {
		lines = append(lines, opening+" "+l)
	}
	return lines
}

// OK is a call's result line for a call that succeeded.
func OK(seq int, took Took) string { return tag(TagOK, seq, took) }

// Failed is a call's result line for a call that failed, with the first line
// of why, bounded as a preview is.
func Failed(seq int, why Redacted, took Took) string {
	line := tag(TagFailed, seq, took)
	if first := why.First(DetailLimit); first != "" {
		line += " " + first
	}
	return line
}

// Words is a line of tag t and text: a steer, an error or a note.
func Words(t Tag, text string) string { return "[" + string(t) + "] " + text }

// Preview is the first line of s, redacted, within limit bytes
// ([Redacted.First]).
func Preview(s string, limit int) string { return Redact(s).First(limit) }

func cut(s string, limit int) string {
	line, rest, more := strings.Cut(s, "\n")
	suffix := ""
	if more {
		suffix = fmt.Sprintf(" (+%d more line(s))", strings.Count(rest, "\n")+1)
	}
	if limit <= 0 || len(line)+len(suffix) <= limit {
		return line + suffix
	}
	return textcut.Within(line, max(limit-len(suffix), 0)) + suffix
}

func tag(t Tag, seq int, took Took) string {
	var b strings.Builder
	b.WriteString("[" + string(t))
	if seq > 0 {
		b.WriteString(" " + strconv.Itoa(seq))
	}
	if took.Known {
		b.WriteString(" " + strconv.FormatInt(max(took.D.Milliseconds(), 0), 10) + "ms")
	}
	b.WriteString("]")
	return b.String()
}

// Parse reads one line. A line that does not open with a known tag, well
// formed, is the agent's words, whole.
func Parse(line string) Line {
	words := Line{Tag: Say, Text: line}
	end := strings.IndexByte(line, ']')
	if !strings.HasPrefix(line, "[") || end < 0 {
		return words
	}
	fields := strings.Fields(line[1:end])
	if len(fields) == 0 || Tag(fields[0]) == Say || !Tag(fields[0]).Valid() {
		return words
	}
	out := Line{Tag: Tag(fields[0]), Text: strings.TrimPrefix(line[end+1:], " ")}
	args := fields[1:]
	// A HEARD LINE NAMES ITS WRITER where another says how long it took, and a key
	// may end in "ms" as a duration does.
	if out.Tag == TagHeard && len(args) == 2 {
		out.Who, args = args[1], args[:1]
	}
	if len(args) > 0 && !strings.HasSuffix(args[0], "ms") {
		n, err := strconv.Atoi(args[0])
		if err != nil || n <= 0 {
			return words
		}
		out.Seq, args = n, args[1:]
	}
	if len(args) > 0 {
		ms, err := strconv.ParseInt(strings.TrimSuffix(args[0], "ms"), 10, 64)
		if err != nil || ms < 0 {
			return words
		}
		out.Took, args = Took{D: time.Duration(ms) * time.Millisecond, Known: true}, args[1:]
	}
	if len(args) > 0 {
		return words
	}
	switch out.Tag {
	case TagSteer, TagError, TagNote:
		if out.Seq != 0 || out.Took.Known {
			return words
		}
	case TagInput, TagHeard:
		if out.Seq == 0 || out.Took.Known {
			return words
		}
	case TagCall:
		if out.Seq == 0 || out.Took.Known || out.Text == "" {
			return words
		}
		name, detail, _ := strings.Cut(out.Text, ": ")
		out.Tool = name
		out.Text, out.More = moreOf(detail)
	}
	return out
}

// moreOf is a preview without its "(+N more line(s))" suffix, and N.
func moreOf(detail string) (string, int) {
	const open, closing = " (+", " more line(s))"
	if !strings.HasSuffix(detail, closing) {
		return detail, 0
	}
	at := strings.LastIndex(detail, open)
	if at < 0 {
		return detail, 0
	}
	n, err := strconv.Atoi(detail[at+len(open) : len(detail)-len(closing)])
	if err != nil || n <= 0 {
		return detail, 0
	}
	return detail[:at], n
}
