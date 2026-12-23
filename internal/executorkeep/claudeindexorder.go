package executorkeep

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// A LAUNCH LAYS CLAUDE CODE'S INDEX IN ITS RUN'S ORDER, AND IN TWO FILES WHERE
// ONE WOULD PASS WHAT THE HARNESS READS OF IT. Stored is one index, in its own
// order: [OrderClaudeIndex] and [CutClaudeIndex] make what the box is given,
// [JoinClaudeIndex] makes one index of what the run left, and the merge, which
// goes by the file each line names ([ClaudeMemoryIndex]), keeps the stored
// order. Nothing here changes a line's words.

// ClaudeIndexMore is the file beside a `MEMORY.md` holding the lines it had no
// room for. The engine's: never stored, its lines are the index's.
const ClaudeIndexMore = "MEMORY-more.md"

// What a launch puts in `MEMORY.md` at most, the line pointing to
// [ClaudeIndexMore] included. MEASURED ON 2.1.357: a write leaving the index at
// 160 lines or past 20,000 characters is answered with a reminder to compact
// it to under 140 lines or 17,500 characters by dropping stale entries, and one
// past 200 lines or 25,000 with an error saying so. So it starts at the size
// the harness itself asks for, and a run adds 19 lines before it hears of one.
const (
	ClaudeIndexLines = 140
	ClaudeIndexChars = 17_500
)

// NoteStanding is what a run's work makes of a note, in the order an index
// lists them.
type NoteStanding int

// A note of no project holds everywhere; one of the run's; one of a project nobody
// is known to have, by a name misspelled or since changed perhaps; one of another's.
const (
	NoteGeneral NoteStanding = iota
	NoteOfRun
	NoteUnclaimed
	NoteOfAnother
)

// IndexedNote is what an index's order reads of the note a line names: its
// standing, and when it was last written, zero where the set holds no such note.
type IndexedNote struct {
	Standing NoteStanding
	Written  time.Time
}

// OrderClaudeIndex is content, an index, with its lines ordered for a run: the
// notes of no project, the run's, nobody's, then the others', each the newest
// first, one with no time last. Where they do not fit `MEMORY.md` ([CutClaudeIndex]), THE
// RUN'S PROJECT HAS HALF THE ROOM and the notes of no project the other half,
// each taking what the other leaves: in a seat whose many notes carry no label,
// a new note of its project would otherwise never be loaded. A line too long for
// what is left is passed over, never the end of what is loaded.
//
// Sorted is false, and content in its own order, for an index with text between
// its lines, a heading say, which belongs to the lines around it and would follow
// the one before it elsewhere; and one whose lines are not of one depth. Two
// lines for one file are one note's either way ([gathered]).
func OrderClaudeIndex(content string, about func(file string) IndexedNote) (ordered string, sorted bool) {
	content = textOf(gathered(content))
	entries, err := ClaudeMemoryIndex.Split(content)
	if err != nil {
		return content, false
	}
	var head []Entry
	if len(entries) > 0 && entries[0].Key == "" {
		head, entries = entries[:1], entries[1:]
	}
	var groups [NoteOfAnother + 1][]Entry
	notes := make(map[string]IndexedNote, len(entries))
	for _, e := range entries {
		if _, loose := cutLoose(e.Text); loose != "" || indent(e.Text) != indent(entries[0].Text) {
			return content, false
		}
		n := about(e.Key)
		notes[e.Key] = n
		groups[n.Standing] = append(groups[n.Standing], e)
	}
	for _, g := range groups {
		slices.SortStableFunc(g, func(a, b Entry) int { return notes[b.Key].Written.Compare(notes[a.Key].Written) })
	}
	general, own, others := groups[NoteGeneral], groups[NoteOfRun], slices.Concat(groups[NoteUnclaimed], groups[NoteOfAnother])
	out := slices.Clone(head)
	if !sizeOf(entries...).plus(sizeOf(head...)).within(indexRoom) {
		room := indexRoom.less(sizeOf(claudeIndexPointer(len(entries)))).less(sizeOf(head...))
		var ahead, runs, last, rest []Entry
		ahead, general = fitting(general, room.half().most(room.less(sizeOf(own...))))
		room = room.less(sizeOf(ahead...))
		runs, own = fitting(own, room)
		last, rest = fitting(slices.Concat(general, own, others), room.less(sizeOf(runs...)))
		return ClaudeMemoryIndex.Join(slices.Concat(out, ahead, runs, last, rest)), true
	}
	return ClaudeMemoryIndex.Join(slices.Concat(out, general, own, others)), true
}

// CutClaudeIndex is content, an index, as a launch lays it: what `MEMORY.md`
// has room for, with a last line pointing to [ClaudeIndexMore], and what that
// file holds; content alone, and "", where it fits. Cut before a line naming a
// note, so an index whose order stands is cut as well: past the harness's limit
// a run is told to drop lines whatever their order.
func CutClaudeIndex(content string) (first, more string) {
	if sizeOf(Entry{Text: content}).within(indexRoom) {
		return content, ""
	}
	entries := indexEntries(content)
	notes := len(entries)
	if entries[0].Key == "" {
		notes--
	}
	room := indexRoom.less(sizeOf(claudeIndexPointer(notes)))
	var laid indexSize
	for i, e := range entries {
		if laid = laid.plus(sizeOf(e)); laid.within(room) || i == 0 {
			continue
		}
		if !laid.less(sizeOf(e)).within(room) || i == 1 && entries[0].Key == "" {
			break // no note fits before a cut here
		}
		return textOf(entries[:i]) + claudeIndexPointer(len(entries)-i).Text, textOf(entries[i:])
	}
	return content, ""
}

// IndexNotes is each file an index names, in its order.
func IndexNotes(content string) []string {
	var out []string
	for _, e := range indexEntries(content) {
		if e.Key != "" && e.Key != ClaudeIndexMore {
			out = append(out, e.Key)
		}
	}
	return out
}

// claudeIndexPointer is the last line of a cut `MEMORY.md`, for n notes elsewhere.
func claudeIndexPointer(n int) Entry {
	return Entry{Key: ClaudeIndexMore, Text: fmt.Sprintf("- [More notes](%s) — %d more, one line each: search it too. "+
		"To shorten this file, move lines there instead of dropping them; the next launch sorts both anew.\n", ClaudeIndexMore, n)}
}

// JoinClaudeIndex is the one index a run left in the two files: first is its
// `MEMORY.md` and more its [ClaudeIndexMore], "" where the box holds none, and
// laid what the launch put there. The pointer's line is in neither, however the
// run left it. A note both files name is one line, the one in the file the
// launch did not put it in: the run wrote that one, moving it.
func JoinClaudeIndex(first, more, laid string) string {
	ahead, behind := gathered(withoutPointer(first)), gathered(withoutPointer(more))
	was, inFirst, inMore := namedIn(indexEntries(laid)), namedIn(ahead), namedIn(behind)
	var b strings.Builder
	write := func(entries []Entry, drop func(key string) bool) {
		for _, e := range entries {
			text := e.Text
			if drop(e.Key) {
				_, text = cutLoose(text)
			}
			if text != "" && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			b.WriteString(text)
		}
	}
	write(ahead, func(key string) bool { return inMore[key] && !was[key] })
	write(behind, func(key string) bool { return inFirst[key] && was[key] })
	return b.String()
}

// A FILE OF AN INDEX THAT IS GONE OR EMPTY SAYS NOTHING OF ITS LINES, and one a
// stopped run was writing says nothing of those it lacks: nothing in it tells a
// line the run took out from one it had not written again. So before the two are
// joined, [KeepClaudeIndex] puts back what such a file lacks of what it was laid,
// and [WholeIndexLines] is what a stopped run's file is first read as.

// WholeIndexLines is content, a file of an index as laid, without a last line it
// stops inside: the beginning of a laid line, one that stops inside a
// character, or one naming no note, which nothing says is whole.
func WholeIndexLines(content, laid string) string {
	at := strings.LastIndexByte(content, '\n') + 1
	last := content[at:]
	if last == "" {
		return content
	}
	_, names := claudeMemoryTarget(last)
	begun := false
	for line := range strings.Lines(laid) {
		if strings.TrimSuffix(line, "\n") == last {
			return content
		}
		begun = begun || strings.HasPrefix(line, last)
	}
	if begun || !names || !utf8.ValidString(last) {
		return content[:at]
	}
	return content
}

// KeepClaudeIndex is left, a file of an index, with each line of laid it lacks
// put back whose note stands and which other, the index's other file, does not
// name: moved is not lost. What stood before laid's first line is back where left
// is empty. Back says a line was; where in the file decides nothing, since the
// merge leaves an unchanged line where it is stored.
func KeepClaudeIndex(left, laid, other string, stands func(note string) bool) (kept string, back bool) {
	if strings.TrimSpace(left) == "" {
		left = ""
	}
	here, there := namedIn(indexEntries(left)), namedIn(indexEntries(other))
	var head, tail []Entry
	for _, e := range gathered(withoutPointer(laid)) {
		switch {
		case e.Key == "" && left == "":
			head = append(head, e)
		case e.Key != "" && !here[e.Key] && !there[e.Key] && stands(e.Key):
			tail = append(tail, e)
		}
	}
	if len(tail) > 0 && left != "" && !strings.HasSuffix(left, "\n") {
		left += "\n"
	}
	return textOf(head) + left + textOf(tail), len(tail) > 0
}

// noProject is what a note about no project may say for its name, YAML's own
// words for nothing among them.
var noProject = []string{"", "~", "null", "none"}

// NoteProjects is the projects a Claude Code note's header says it is about:
// `project` under `metadata`, where Claude Code 2.1.357 moves an unknown key of
// the header's own as it writes the note, or at the top, where a shell left it;
// one name, or a list in either of YAML's forms. None is a note of no project.
//
// READ LINE BY LINE, never as YAML: a description with a colon in it is no YAML,
// and Claude Code reads such a header all the same.
func NoteProjects(content string) []string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	var out []string
	add := func(name string) {
		name = strings.Trim(strings.TrimSpace(name), `"'`)
		if !slices.Contains(noProject, strings.ToLower(name)) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	metadata, listing := false, false
	for _, line := range lines[1:] {
		word, _, _ := strings.Cut(line, " #") // a comment
		word = strings.TrimSpace(word)
		if word == "---" {
			return out
		}
		if item, ok := strings.CutPrefix(word, "- "); ok && listing {
			add(item)
			continue
		}
		listing = false
		top := word != "" && indent(line) == 0
		if top {
			metadata = word == "metadata:"
		}
		value, ok := strings.CutPrefix(word, "project:")
		if !ok || !top && !metadata {
			continue
		}
		value = strings.TrimSpace(value)
		listing = value == ""
		if list, isList := strings.CutPrefix(value, "["); isList {
			value = strings.TrimSuffix(list, "]")
		}
		for name := range strings.SplitSeq(value, ",") {
			add(name)
		}
	}
	return nil // a header that never ends is none
}

// indexEntries is an index's entries as [splitMemoryIndex] parts them, whatever
// they name.
func indexEntries(content string) []Entry {
	var out []Entry
	for _, e := range indexChunks(content) {
		if n := len(out) - 1; n >= 0 && e.Key == out[n].Key {
			out[n].Text += e.Text
			continue
		}
		out = append(out, e)
	}
	return out
}

// indexChunks is an index's lines naming a file, each with what stands under it,
// after what stands before the first.
func indexChunks(content string) []Entry {
	var out []Entry
	for line := range strings.Lines(content) {
		target, ok := claudeMemoryTarget(line)
		if len(out) == 0 || ok {
			out = append(out, Entry{Key: target})
		}
		out[len(out)-1].Text += line
	}
	return out
}

// gathered is an index's entries with one to a file: a second line naming it
// goes under the first, and an identical one goes. Left apart the two are a copy
// the format cannot key ([ErrUnsplit]), whose every change is held against every
// other run's.
func gathered(content string) []Entry {
	var out []Entry
	at := map[string]int{}
	for _, e := range indexChunks(content) {
		i, again := at[e.Key]
		if !again {
			at[e.Key] = len(out)
			out = append(out, e)
			continue
		}
		own, loose := cutLoose(e.Text)
		out[len(out)-1].Text += loose
		if own = strings.TrimSuffix(own, "\n") + "\n"; !strings.Contains("\n"+out[i].Text, "\n"+own) {
			first, rest := cutLoose(out[i].Text)
			out[i].Text = first + own + rest
		}
	}
	return out
}

// withoutPointer is content without the pointer's line; what a run left under it
// is the run's.
func withoutPointer(content string) string {
	if !strings.Contains(content, ClaudeIndexMore) {
		return content
	}
	var b strings.Builder
	for line := range strings.Lines(content) {
		if target, _ := claudeMemoryTarget(line); target != ClaudeIndexMore {
			b.WriteString(line)
		}
	}
	return b.String()
}

// namedIn is the files entries name.
func namedIn(entries []Entry) map[string]bool {
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		out[e.Key] = e.Key != ""
	}
	return out
}

// textOf is entries as they stand, one after another.
func textOf(entries []Entry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Text)
	}
	return b.String()
}

// cutLoose parts an entry's text into its own, which is its lines naming the
// file with the indented and blank ones after them, and the rest: all from the
// first that is neither, a heading or text of no line's.
func cutLoose(text string) (own, loose string) {
	at, first := 0, ""
	for line := range strings.Lines(text) {
		target, ok := claudeMemoryTarget(line)
		if at == 0 {
			first = target
		} else if strings.TrimSpace(line) != "" && indent(line) == 0 && (!ok || target != first) {
			return text[:at], text[at:]
		}
		at += len(line)
	}
	return text, ""
}

// indent is how many spaces and tabs text opens with.
func indent(text string) int { return len(text) - len(strings.TrimLeft(text, " \t")) }

// indexSize is what an index's text counts for against the harness's limits.
type indexSize struct{ lines, chars int }

var indexRoom = indexSize{lines: ClaudeIndexLines, chars: ClaudeIndexChars}

func sizeOf(entries ...Entry) indexSize {
	var s indexSize
	for _, e := range entries {
		s.lines += strings.Count(e.Text, "\n")
		if e.Text != "" && !strings.HasSuffix(e.Text, "\n") {
			s.lines++
		}
		s.chars += utf8.RuneCountInString(e.Text)
	}
	return s
}

func (s indexSize) plus(o indexSize) indexSize {
	return indexSize{s.lines + o.lines, s.chars + o.chars}
}
func (s indexSize) less(o indexSize) indexSize {
	return indexSize{s.lines - o.lines, s.chars - o.chars}
}
func (s indexSize) half() indexSize         { return indexSize{s.lines / 2, s.chars / 2} }
func (s indexSize) within(o indexSize) bool { return s.lines <= o.lines && s.chars <= o.chars }

// most is the larger of s and o, each measure for itself.
func (s indexSize) most(o indexSize) indexSize {
	return indexSize{max(s.lines, o.lines), max(s.chars, o.chars)}
}

// fitting parts entries into those room holds, one after another, each that does
// not fit passed over, and the rest.
func fitting(entries []Entry, room indexSize) (in, rest []Entry) {
	var s indexSize
	for _, e := range entries {
		if with := s.plus(sizeOf(e)); with.within(room) {
			s, in = with, append(in, e)
		} else {
			rest = append(rest, e)
		}
	}
	return in, rest
}
