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

// A note of no project holds everywhere; one of the run's; one of another's.
const (
	NoteGeneral NoteStanding = iota
	NoteOfRun
	NoteOfAnother
)

// IndexedNote is what an index's order reads of the note a line names: its
// standing, and when it was last written, zero where the set holds no such note.
type IndexedNote struct {
	Standing NoteStanding
	Written  time.Time
}

// OrderClaudeIndex is content, an index, with its lines ordered for a run: the
// notes of no project, the run's, then the others', each the newest first, one
// with no time last. Where they do not fit `MEMORY.md` ([CutClaudeIndex]), THE
// RUN'S PROJECT HAS HALF THE ROOM and the notes of no project the other half,
// each taking what the other leaves: in a seat whose many notes carry no label,
// a new note of its project would otherwise never be loaded.
//
// Sorted is false, and content as it was, for an index with text between its
// lines, a heading say, which belongs to the lines around it and would follow
// the one before it elsewhere; one whose lines are not of one depth; and one
// naming a file twice.
func OrderClaudeIndex(content string, about func(file string) IndexedNote) (ordered string, sorted bool) {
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
		if looseText(e.Text) != "" || indent(e.Text) != indent(entries[0].Text) {
			return content, false
		}
		n := about(e.Key)
		notes[e.Key] = n
		groups[n.Standing] = append(groups[n.Standing], e)
	}
	for _, g := range groups {
		slices.SortStableFunc(g, func(a, b Entry) int { return notes[b.Key].Written.Compare(notes[a.Key].Written) })
	}
	general, own := groups[NoteGeneral], groups[NoteOfRun]
	out := slices.Clone(head)
	if !sizeOf(entries...).plus(sizeOf(head...)).within(indexRoom) {
		room := indexRoom.less(sizeOf(claudeIndexPointer(len(entries)))).less(sizeOf(head...))
		var ahead, runs int
		ahead = fitting(general, room.half().most(room.less(sizeOf(own...))))
		runs = fitting(own, room.less(sizeOf(general[:ahead]...)))
		out = slices.Concat(out, general[:ahead], own[:runs])
		general, own = general[ahead:], own[runs:]
	}
	return ClaudeMemoryIndex.Join(slices.Concat(out, general, own, groups[NoteOfAnother])), true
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
	lines := strings.SplitAfter(content, "\n")
	notes := 0
	for _, line := range lines {
		if _, ok := claudeMemoryTarget(line); ok {
			notes++
		}
	}
	room := indexRoom.less(sizeOf(claudeIndexPointer(notes)))
	var laid indexSize
	at, cut, before, seen := 0, 0, 0, 0
	for _, line := range lines {
		if _, ok := claudeMemoryTarget(line); ok {
			if !laid.within(room) {
				break
			}
			cut, before = at, seen
			seen++
		}
		laid, at = laid.plus(sizeOf(Entry{Text: line})), at+len(line)
	}
	if cut == 0 {
		return content, ""
	}
	return content[:cut] + claudeIndexPointer(notes-before).Text, content[cut:]
}

// claudeIndexPointer is the last line of a cut `MEMORY.md`, for n lines elsewhere.
func claudeIndexPointer(n int) Entry {
	return Entry{Key: ClaudeIndexMore, Text: fmt.Sprintf("- [More notes](%s) — %d more, one line each: search it too. "+
		"To shorten this file, move lines there instead of dropping them.\n", ClaudeIndexMore, n)}
}

// JoinClaudeIndex is the one index a run left in the two files: first is its
// `MEMORY.md` and more its [ClaudeIndexMore], nil where the box holds none, and
// laid what the launch put there. The pointer's line is in neither, however the
// run left it.
//
// A SECOND FILE THAT IS GONE SAYS NOTHING OF ITS LINES, so they stand as laid,
// where a line gone from a file that is there was removed. A note both files name is
// one line, the one in the file the launch did not put it in: the run wrote that
// one, moving it.
func JoinClaudeIndex(first string, more *string, laid string) string {
	if more == nil {
		more = &laid
	}
	was := map[string]bool{}
	for _, e := range indexChunks(laid) {
		was[e.Key] = true
	}
	ahead, behind := indexChunks(first), indexChunks(*more)
	names := func(entries []Entry) map[string]bool {
		out := map[string]bool{}
		for _, e := range entries {
			out[e.Key] = e.Key != ""
		}
		return out
	}
	inFirst, inMore := names(ahead), names(behind)
	var b strings.Builder
	write := func(entries []Entry, drop func(key string) bool) {
		for _, e := range entries {
			text := e.Text
			if e.Key == ClaudeIndexMore || drop(e.Key) {
				text = looseText(text)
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

// A RUN STOPPED AS IT WROTE AN INDEX leaves it emptied, or cut anywhere, and
// nothing in the file tells that from one the run meant so. So of a run that did
// not end by itself, [WholeIndexLines] is what each file is read as before the
// two are joined, and [KeepClaudeIndex] the index they make: what the run added
// or changed is in it, and a laid line it lacks is gone only where its note is.

// WholeIndexLines is content, a file of an index as laid, without a last line it
// stops inside: the beginning of a laid line, or of one naming no note yet.
func WholeIndexLines(content, laid string) string {
	at := strings.LastIndexByte(content, '\n') + 1
	last := content[at:]
	if last == "" {
		return content
	}
	_, whole := claudeMemoryTarget(last)
	begun := slices.ContainsFunc(strings.SplitAfter(laid, "\n"), func(l string) bool { return strings.HasPrefix(l, last) })
	if begun || !whole && strings.HasPrefix(strings.TrimLeft(last, " \t"), "-") {
		return content[:at]
	}
	return content
}

// KeepClaudeIndex is left, the index a run's files join to, with each line of
// laid it lacks whose note stands put back, and with what stood before laid's
// first line where nothing is left. Where a line is put back decides nothing:
// the merge leaves an unchanged one where it is stored.
func KeepClaudeIndex(left, laid string, stands func(note string) bool) string {
	has := map[string]bool{"": left != ""}
	for _, e := range indexChunks(left) {
		has[e.Key] = true
	}
	var head, tail strings.Builder
	for _, e := range indexChunks(laid) {
		to := &tail
		switch {
		case has[e.Key] || e.Key != "" && !stands(e.Key):
			continue
		case e.Key == "":
			to = &head
		}
		if to.WriteString(e.Text); !strings.HasSuffix(e.Text, "\n") {
			to.WriteByte('\n')
		}
	}
	if left != "" && tail.Len() > 0 && !strings.HasSuffix(left, "\n") {
		left += "\n"
	}
	return head.String() + left + tail.String()
}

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
		if name = strings.Trim(strings.TrimSpace(name), `"'`); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	metadata, listing := false, false
	for _, line := range lines[1:] {
		word := strings.TrimSpace(line)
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

// indexChunks is an index's entries as [splitMemoryIndex] parts them, a file
// named twice included.
func indexChunks(content string) []Entry {
	var out []Entry
	for _, line := range strings.SplitAfter(content, "\n") {
		target, ok := claudeMemoryTarget(line)
		switch {
		case line == "":
		case ok, len(out) == 0:
			out = append(out, Entry{Key: target, Text: line})
		default:
			out[len(out)-1].Text += line
		}
	}
	return out
}

// looseText is what of an entry's text is not its own, which is its line with
// the indented and blank ones after it: all from the first that is neither, a
// heading or text of no line's.
func looseText(text string) string {
	at := 0
	for i, line := range strings.SplitAfter(text, "\n") {
		if i > 0 && strings.TrimSpace(line) != "" && indent(line) == 0 {
			return text[at:]
		}
		at += len(line)
	}
	return ""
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

// fitting is how many of entries, from the first, room holds.
func fitting(entries []Entry, room indexSize) int {
	var s indexSize
	for i, e := range entries {
		if s = s.plus(sizeOf(e)); !s.within(room) {
			return i
		}
	}
	return len(entries)
}
