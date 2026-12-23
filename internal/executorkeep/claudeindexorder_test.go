package executorkeep_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// indexLines is n index lines of notes named prefix-000.md on, the oldest first.
func indexLines(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "- [%s %03d](%s-%03d.md) — says %d\n", prefix, i, prefix, i, i)
	}
	return b.String()
}

// aboutByName is a note's standing by its name's prefix, and its time by its
// number: a higher one was written later.
func aboutByName(file string) executorkeep.IndexedNote {
	var at int
	name, number, _ := strings.Cut(strings.TrimSuffix(file, ".md"), "-")
	_, _ = fmt.Sscanf(number, "%d", &at)
	standing := map[string]executorkeep.NoteStanding{"own": executorkeep.NoteOfRun, "other": executorkeep.NoteOfAnother}
	return executorkeep.IndexedNote{Standing: standing[name], Written: time.Unix(int64(1000+at), 0)}
}

// sortedLines is content's lines in one order, so two indexes compare by what
// they list.
func sortedLines(content string) []string {
	return slices.Sorted(strings.SplitSeq(strings.TrimSuffix(content, "\n"), "\n"))
}

// AN INDEX IS LAID FOR ITS RUN: the notes of no project, the run's, nobody's, then the
// others', each the newest first, two of one instant in the stored order and one
// the set does not hold last of its group; what stands before the first line
// stays there, and a line keeps what is wrapped under it.
//
// Mutations, each red: sort a group oldest first; put the others before the
// run's; sort a note with no time first; drop the header.
func TestAnIndexIsLaidInItsRunsOrder(t *testing.T) {
	t.Parallel()
	notes := map[string]executorkeep.IndexedNote{
		"a.md":    {Written: time.Unix(10, 0)},
		"b.md":    {Written: time.Unix(30, 0)},
		"gone.md": {},
		"o1.md":   {Standing: executorkeep.NoteOfAnother, Written: time.Unix(99, 0)},
		"u1.md":   {Standing: executorkeep.NoteUnclaimed, Written: time.Unix(5, 0)},
		"r1.md":   {Standing: executorkeep.NoteOfRun, Written: time.Unix(20, 0)},
		"r2.md":   {Standing: executorkeep.NoteOfRun, Written: time.Unix(20, 0)},
	}
	got, stop := executorkeep.OrderClaudeIndex("# Memory\n\n- [O](o1.md) — o\n- [U](u1.md) — u\n- [Gone](gone.md) — g\n- [R1](r1.md) — r\n"+
		"  wrapped\n- [A](a.md) — a\n- [R2](r2.md) — r\n- [B](b.md) — b", func(f string) executorkeep.IndexedNote { return notes[f] })
	want := "# Memory\n\n- [B](b.md) — b\n- [A](a.md) — a\n- [Gone](gone.md) — g\n- [R1](r1.md) — r\n  wrapped\n" +
		"- [R2](r2.md) — r\n- [U](u1.md) — u\n- [O](o1.md) — o\n"
	if stop != "" || got != want {
		t.Errorf("the index is laid (stopped by %q) as\n%s\nwant\n%s", stop, got, want)
	}
}

// WHAT A RUN NEEDS IS LOADED HOWEVER LONG THE INDEX IS: past the room, the
// newest note of no project and the newest of the run's are both in `MEMORY.md`,
// which stays within what the harness takes without a word, the run's project
// has its half of the room and either group what the other leaves, and every
// line is in one of the two files, the pointer saying how many are elsewhere.
//
// Mutations, each red: give the notes of no project all the room; the run's no
// more than half; cut past the room; count the pointer's lines wrong.
func TestALongIndexLoadsWhatTheRunNeeds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		general, own, other int
		wantOwn             int
	}{
		"both past their half":       {general: 200, own: 100, other: 40, wantOwn: 70},
		"many of no project":         {general: 300, own: 3, other: 0, wantOwn: 3},
		"few of no project":          {general: 10, own: 200, other: 0, wantOwn: 129},
		"none of the run's":          {general: 100, own: 0, other: 200, wantOwn: 0},
		"the first line of the rest": {general: 139, own: 1, other: 1, wantOwn: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stored := indexLines("other", c.other) + indexLines("own", c.own) + indexLines("general", c.general)
			ordered, stop := executorkeep.OrderClaudeIndex(stored, aboutByName)
			if stop != "" || !slices.Equal(sortedLines(ordered), sortedLines(stored)) {
				t.Fatalf("the order changed what the index lists (stopped by %q)", stop)
			}
			first, more := executorkeep.CutClaudeIndex(ordered)
			lines := strings.Split(strings.TrimSuffix(first, "\n"), "\n")
			if len(lines) != executorkeep.ClaudeIndexLines {
				t.Errorf("MEMORY.md holds %d lines, want its whole room, %d", len(lines), executorkeep.ClaudeIndexLines)
			}
			if got := strings.Count(first, "(own-"); got != c.wantOwn {
				t.Errorf("MEMORY.md holds %d lines of the run's project, want %d", got, c.wantOwn)
			}
			for group, n := range map[string]int{"general": c.general, "own": c.own} {
				if newest := fmt.Sprintf("(%s-%03d.md)", group, n-1); n > 0 && !strings.Contains(first, newest) {
					t.Errorf("the newest line of %s, %s, is not loaded", group, newest)
				}
			}
			if last := lines[len(lines)-1]; !strings.Contains(last, "("+executorkeep.ClaudeIndexMore+")") ||
				!strings.Contains(last, fmt.Sprintf(" %d more", strings.Count(more, "\n"))) {
				t.Errorf("MEMORY.md ends on %q, want the way to the other %d lines", last, strings.Count(more, "\n"))
			}
			if joined := executorkeep.JoinClaudeIndex(first, more, more); joined != ordered {
				t.Error("the two files untouched do not join as the index laid")
			}
		})
	}
}

// A FILE NAMED TWICE IS SORTED AS ONE NOTE, both its lines together, and the two
// are never cut apart. Mutations, each red: refuse to sort such an index; read the
// second line as text of nobody's; cut between the two.
func TestAFileNamedTwiceIsSortedAsOneNote(t *testing.T) {
	t.Parallel()
	const again = "- [Again](own-003.md) — says it again\n"
	ordered, stop := executorkeep.OrderClaudeIndex(indexLines("own", 5)+indexLines("general", 3)+again, aboutByName)
	want := "- [own 003](own-003.md) — says 3\n" + again + "- [own 002](own-002.md) — says 2\n"
	if stop != "" || !strings.Contains(ordered, want) {
		t.Errorf("the index is laid (stopped by %q) as\n%s", stop, ordered)
	}
	for n := range 3 { // the pair at, before and past the last line there is room for
		lines := strings.SplitAfter(indexLines("general", 200), "\n")
		at := executorkeep.ClaudeIndexLines - 3 + n
		lines[at] += "- [Again](general-" + fmt.Sprintf("%03d", at) + ".md) — says it again\n"
		laid := strings.Join(lines, "")
		first, more := executorkeep.CutClaudeIndex(laid)
		if got := strings.Count(first, "\n"); got < executorkeep.ClaudeIndexLines-1 || got > executorkeep.ClaudeIndexLines {
			t.Errorf("MEMORY.md is laid %d lines, want its room", got)
		}
		if joined := executorkeep.JoinClaudeIndex(first, more, more); joined != laid {
			t.Errorf("with the pair at line %d, the files untouched do not join as the index laid", at)
		}
	}
}

// ONE LINE TOO LONG FOR THE ROOM KEEPS NO OTHER OUT: it is passed over, and what
// comes after it is loaded. Mutation, red: stop at the first that does not fit, in
// any of the groups.
func TestALineTooLongForTheRoomIsPassedOver(t *testing.T) {
	t.Parallel()
	long := func(name string, chars int) string {
		return "- [Long](" + name + "-999.md) — " + strings.Repeat("w", chars) + "\n"
	}
	for name, c := range map[string]struct{ general, own, other string }{
		"the newest of no project":   {general: long("general", 18_000)},
		"the newest of the run's":    {own: long("own", 9_000)},
		"the newest of all":          {long("general", 18_000), long("own", 18_000), long("other", 18_000)},
		"a line longer than the lot": {other: long("other", 60_000)},
	} {
		stored := indexLines("general", 100) + c.general + indexLines("own", 5) + c.own + indexLines("other", 200) + c.other
		ordered, stop := executorkeep.OrderClaudeIndex(stored, aboutByName)
		first, more := executorkeep.CutClaudeIndex(ordered)
		if stop != "" || !slices.Equal(sortedLines(ordered), sortedLines(stored)) || more == "" {
			t.Fatalf("%s: the index is laid (stopped by %q), %d lines elsewhere", name, stop, strings.Count(more, "\n"))
		}
		general, own, other := strings.Count(first, "(general-"), strings.Count(first, "(own-"), strings.Count(first, "(other-")
		if general < 100 || own < 5 || other < 20 || len([]rune(first)) > executorkeep.ClaudeIndexChars {
			t.Errorf("%s: MEMORY.md holds %d, %d and %d lines in %d characters, want all 100 and 5 and some others",
				name, general, own, other, len([]rune(first)))
		}
	}
}

// AN INDEX IS CUT BY ITS LENGTH IN CHARACTERS TOO, and one that fits is one
// file with no pointer. Mutation, red: judge the lines alone.
func TestAnIndexIsCutByItsCharactersToo(t *testing.T) {
	t.Parallel()
	wide := strings.ReplaceAll(indexLines("general", 100), "says", "says "+strings.Repeat("w", 200))
	first, more := executorkeep.CutClaudeIndex(wide)
	if n := len([]rune(first)); more == "" || n > executorkeep.ClaudeIndexChars || n < executorkeep.ClaudeIndexChars-500 {
		t.Errorf("a hundred wide lines leave %d characters in MEMORY.md and %d elsewhere, want just under %d and the rest",
			n, len(more), executorkeep.ClaudeIndexChars)
	}
	if joined := executorkeep.JoinClaudeIndex(first, more, more); joined != wide {
		t.Error("the two files untouched do not join as the index laid")
	}
	whole := indexLines("general", executorkeep.ClaudeIndexLines)
	if first, more = executorkeep.CutClaudeIndex(whole); first != whole || more != "" {
		t.Errorf("an index that fits is cut, %d lines elsewhere", strings.Count(more, "\n"))
	}
}

// AN INDEX WITH MORE THAN ITS LINES KEEPS ITS ORDER, and is cut all the same: a
// heading belongs to the lines under it, a nested line to the one above it, and one
// naming a file by no key merges with the whole. THE LINE THAT STOPS IT IS NAMED, or
// nobody could mend it.
// Mutations, each red: sort past a heading; sort nested lines; leave such an index
// whole; name another line, or none.
func TestAnIndexWithMoreThanItsLinesKeepsItsOrder(t *testing.T) {
	t.Parallel()
	for name, odd := range map[string]string{
		"a heading":       "## Later\n",
		"a line of prose": "See also the wiki.\n",
		"a nested line":   "  - [Sub](sub.md) — under it\n",
		"a long name":     "- [Long](" + strings.Repeat("n", executorkeep.EntryKeyMaxBytes) + ".md) — long\n",
		"a name in Greek": "- [Alpha](α.md) — a\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stored := indexLines("other", 5) + indexLines("general", 5) + odd + indexLines("own", 300)
			ordered, stop := executorkeep.OrderClaudeIndex(stored, aboutByName)
			if stop != strings.TrimSuffix(odd, "\n") || ordered != stored {
				t.Fatalf("the index is stopped by %q, want %q, or is not laid as stored", stop, odd)
			}
			first, more := executorkeep.CutClaudeIndex(ordered)
			if n := strings.Count(first, "\n"); more == "" || n > executorkeep.ClaudeIndexLines {
				t.Errorf("MEMORY.md is laid %d lines, want it cut", n)
			}
			if !strings.HasPrefix(stored, strings.Join(strings.SplitAfter(first, "\n")[:100], "")) {
				t.Error("the cut index does not open as the stored one")
			}
		})
	}
}

// WHAT A RUN LEAVES IN TWO FILES IS ONE INDEX: each change to either is that
// change alone, a line moved is none, one copied and rewritten is the copy, and
// the pointer is nobody's line, whatever the run did to it. A FILE NAMED AGAIN IS ONE
// ENTRY, in one file or across the two: the same line goes, another stands under
// the first.
//
// Mutations, each red: keep the laid copy of a line copied to the other file; keep
// the pointer; drop what is under it with it; run a new line into one that ended
// without a newline; leave a second line for a file where it is; keep an identical
// one, or drop another.
func TestWhatARunLeavesInTwoFilesIsOneIndex(t *testing.T) {
	t.Parallel()
	const pointer = "- [More notes](" + executorkeep.ClaudeIndexMore + ") — 2 more\n"
	const a, b, c, d = "- [A](a.md) — a\n", "- [B](b.md) — b\n", "- [C](c.md) — c\n", "- [D](d.md) — d\n"
	const n = "- [N](n.md) — new\n"
	for name, tc := range map[string]struct {
		first string
		more  string
		want  string
	}{
		"untouched":                          {a + b + pointer, c + d, a + b + c + d},
		"a line added after the pointer":     {a + b + pointer + n, c + d, a + b + n + c + d},
		"a line added to the other file":     {a + b + pointer, c + d + n, a + b + c + d + n},
		"a line removed from each":           {b + pointer, d, b + d},
		"the other file emptied":             {a + b + pointer, "", a + b},
		"a line moved up":                    {a + b + d + pointer, c, a + b + d + c},
		"a line moved down":                  {a + pointer, c + d + b, a + c + d + b},
		"a line copied up and rewritten":     {a + b + "- [D](d.md) — d now\n" + pointer, c + d, a + b + "- [D](d.md) — d now\n" + c},
		"a line copied down and reworded":    {a + b + pointer, c + d + "- [A](a.md) — a now\n", b + c + d + "- [A](a.md) — a now\n"},
		"the pointer dropped":                {a + b, c + d, a + b + c + d},
		"the pointer reworded":               {a + "- [Rest](./" + executorkeep.ClaudeIndexMore + ") — x\n" + b, c + d, a + b + c + d},
		"text left under the pointer":        {a + b + pointer + "Mine.\n", c + d, a + b + "Mine.\n" + c + d},
		"no newline at either end":           {a + b + pointer + strings.TrimSpace(n), c + strings.TrimSpace(d), a + b + n + c + strings.TrimSpace(d)},
		"MEMORY.md gone":                     {"", c + d, c + d},
		"an indented line under the pointer": {a + pointer + "  mine\n" + b, c, a + "  mine\n" + b + c},
		"a line written twice":               {a + b + a + pointer, c + d + c, a + b + c + d},
		"two lines for one file":             {a + b + "- [A](a.md) — more of a\n" + pointer, c + d, a + "- [A](a.md) — more of a\n" + b + c + d},
		"two lines for one file, a heading between": {a + "## B\n" + b + "- [A](a.md) — more of a", "",
			a + "- [A](a.md) — more of a\n" + "## B\n" + b},
	} {
		if got := executorkeep.JoinClaudeIndex(tc.first, tc.more, c+d); got != tc.want {
			t.Errorf("%s: joined as\n%s\nwant\n%s", name, got, tc.want)
		}
	}
	twice := a + b + "- [A](a.md) — more of a\n"
	if _, err := executorkeep.ClaudeMemoryIndex.Split(executorkeep.JoinClaudeIndex(twice, "", "")); err != nil {
		t.Errorf("an index naming a file twice does not merge by line: %v", err)
	}
}

// AN UNTOUCHED INDEX STAYS AS STORED, AND A CHANGE LANDS ALONE, however the run
// was laid it: the merge goes by the file a line names. Two runs of different
// projects, each with its own order, both land.
//
// Mutations, each red: merge the laid order in; key a line by its label.
func TestARunsOrderIsNeverStored(t *testing.T) {
	t.Parallel()
	stored := indexLines("own", 120) + indexLines("general", 100) + indexLines("other", 80)
	// swapped is the other run's view: its project is this one's other.
	swapped := func(file string) executorkeep.IndexedNote {
		n := aboutByName(file)
		n.Standing = map[executorkeep.NoteStanding]executorkeep.NoteStanding{executorkeep.NoteOfRun: executorkeep.NoteOfAnother,
			executorkeep.NoteOfAnother: executorkeep.NoteOfRun}[n.Standing]
		return n
	}
	type run struct {
		laid, first, more string
	}
	lay := func(about func(string) executorkeep.IndexedNote) run {
		laid, stop := executorkeep.OrderClaudeIndex(stored, about)
		if stop != "" {
			t.Fatal("the index is not sorted")
		}
		first, more := executorkeep.CutClaudeIndex(laid)
		return run{laid, first, more}
	}
	apply := func(onto string, r run, first, more string) string {
		t.Helper()
		left := executorkeep.JoinClaudeIndex(first, more, r.more)
		m, err := executorkeep.Merge(executorkeep.ClaudeMemoryIndex, &onto, &r.laid, &left)
		if err != nil || m.Content == nil {
			t.Fatalf("the merge answered %+v, %v", m, err)
		}
		return *m.Content
	}
	one, two := lay(aboutByName), lay(swapped)
	if one.first == two.first {
		t.Fatal("two runs of different projects are laid one order")
	}
	if got := apply(stored, one, one.first, one.more); got != stored {
		t.Error("an untouched index was stored in its run's order")
	}
	changed := "- [own 119](own-119.md) — says 119"
	got := apply(stored, one, strings.Replace(one.first, changed, changed+" now", 1), one.more)
	if want := strings.Replace(stored, changed, changed+" now", 1); got != want {
		t.Error("a line changed did not land alone")
	}
	gone := "- [other 079](other-079.md) — says 79\n"
	got = apply(got, two, strings.Replace(two.first, gone, "", 1)+"- [New](new.md) — [OPS] new\n", two.more)
	switch {
	case strings.Contains(got, gone) || !strings.Contains(got, "(new.md)") || !strings.Contains(got, changed+" now\n"):
		t.Error("the second run's changes, or the first's, are not all in the index")
	case strings.Count(got, "\n") != 300:
		t.Errorf("the index holds %d lines, want the 300 with one removed and one added", strings.Count(got, "\n"))
	case strings.Contains(got, executorkeep.ClaudeIndexMore):
		t.Error("the pointer's line was stored")
	}
}

// A NOTE'S PROJECTS ARE ITS HEADER'S, in every form Claude Code 2.1.357 was
// measured to leave them in, and in the forms a shell may write; nothing else in
// a note names one, and a description no YAML reader takes hides none.
//
// Mutations, each red: read `project:` in the body; under another key; stop at a
// colon in a description; read `type: project`, a comment or `none` as a name.
func TestANotesProjectsAreItsHeaders(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		note string
		want []string
	}{
		"as the harness leaves it": {"---\nname: a\ndescription: ENG: says a\nmetadata:\n  node_type: memory\n  project: ENG\n  type: project\n---\n\nx\n",
			[]string{"ENG"}},
		"a list as the harness leaves it": {"---\nname: a\nmetadata:\n  project:\n    - ENG\n    - acme/api\n  type: project\n---\n", []string{"ENG", "acme/api"}},
		"a list in one line":              {"---\nmetadata:\n  project: [ENG, \"acme/api\"]\n---\n", []string{"ENG", "acme/api"}},
		"at the top":                      {"---\r\nproject: 'ENG'\r\n---\r\n", []string{"ENG"}},
		"none":                            {"---\nname: a\nmetadata:\n  type: project\n---\n\nproject: ENG\n", nil},
		"empty":                           {"---\nmetadata:\n  project:\n  type: feedback\n---\n", nil},
		"under another key":               {"---\nsource:\n  project: ENG\n---\n", nil},
		"no header":                       {"project: ENG\n", nil},
		"a header that never ends":        {"---\nproject: ENG\n", nil},
		"no text":                         {"", nil},
		"no project, said so":             {"---\nmetadata:\n  project: none\n---\n", nil},
		"YAML's words for nothing":        {"---\nmetadata:\n  project: [~, null, Null, \"\"]\n---\n", nil},
		"a comment behind it":             {"---\nmetadata:\n  project: ENG # the api's\n---\n", []string{"ENG"}},
		"a comment alone":                 {"---\nmetadata:\n  project: # none yet\n---\n", nil},
	} {
		if got := executorkeep.NoteProjects(tc.note); !slices.Equal(got, tc.want) {
			t.Errorf("%s: the note names %q, want %q", name, got, tc.want)
		}
	}
}

// OF A RUN STOPPED AS IT WROTE, A FILE IS READ WITHOUT THE LINE IT STOPS INSIDE,
// inside a character even, which would leave the whole index out as no text; a
// whole last line that ends without a newline is a line all the same. Mutations,
// each red: keep a half line; keep half a character, or text of no note; drop
// every line with no newline, or a laid one.
func TestAFileIsReadWithoutTheLineItStopsInside(t *testing.T) {
	t.Parallel()
	const laid = "# Memory\n- [A](a.md) — a\n- [B](b.md) — b\n"
	for left, want := range map[string]string{
		"":                                   "",
		laid:                                 laid,
		"# Me":                               "",
		"# Memory\n- [A](a.md) — a\n- [B](b": "# Memory\n- [A](a.md) — a\n",
		"# Memory\n- [A](a.md) — a\n- [B](b.md) — ":     "# Memory\n- [A](a.md) — a\n",
		"- [A](a.md) — a\n- [New](ne":                   "- [A](a.md) — a\n",
		"- [A](a.md) — a\n- [New](new.md) — new":        "- [A](a.md) — a\n- [New](new.md) — new",
		"- [A](a.md) — a\n- [B](b.md) — said otherwise": "- [A](a.md) — a\n- [B](b.md) — said otherwise",
		"- [A](a.md) — a\n- [B](b.md) — b":              "- [A](a.md) — a\n- [B](b.md) — b",
		"- [A](a.md) — a\n- [New](new.md) \xe2\x80":     "- [A](a.md) — a\n",
		"- [A](a.md) — a\nSome wo":                      "- [A](a.md) — a\n",
	} {
		if got := executorkeep.WholeIndexLines(left, laid); got != want {
			t.Errorf("%q is read as %q, want %q", left, got, want)
		}
	}
}

// WHAT A FILE OF AN INDEX LACKS IS PUT BACK, each line of it whose note stands,
// but for one the other file names, which the run moved; what the run changed is
// left as it is, and the head of an emptied file is back with its lines.
//
// Mutations, each red: put back a line whose note is gone, or one that moved;
// say a line was put back where none was; lose the head; put the pointer back.
func TestWhatAFileLacksIsPutBack(t *testing.T) {
	t.Parallel()
	const head, a, b, c = "# Memory\n", "- [A](a.md) — a\n", "- [B](b.md) — b\n", "- [C](c.md) — c\n"
	const pointer = "- [More notes](" + executorkeep.ClaudeIndexMore + ") — 2 more\n"
	stands := func(note string) bool { return note != "c.md" }
	for name, tc := range map[string]struct {
		left, laid, other string
		want              string
		back              bool
	}{
		"emptied":                 {"", head + a + b + c + pointer, "", head + a + b, true},
		"a blank line left":       {"\n", a, "", a, true},
		"a line missing":          {b, a + b, "", b + a, true},
		"no newline at its end":   {"- [New](new.md) — n", a, "", "- [New](new.md) — n\n" + a, true},
		"nothing missing":         {"- [A](a.md) — now\n", a, "", "- [A](a.md) — now\n", false},
		"moved to the other file": {"", a + b, a, b, true},
		"every note gone":         {"", head + c, "", head, false},
	} {
		if kept, back := executorkeep.KeepClaudeIndex(tc.left, tc.laid, tc.other, stands); kept != tc.want || back != tc.back {
			t.Errorf("%s: kept as\n%s(back %v)\nwant\n%s(%v)", name, kept, back, tc.want, tc.back)
		}
	}
}
