package yamledit

import (
	"cmp"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// edit is one place of the text, and what takes it.
type edit struct {
	start, end int
	text       string
}

// editor gathers the edits a patch comes to. Each is told by where it stands in the text that was
// there, so none moves another.
type editor struct {
	*document
	// step is how much deeper the document sets what stands under a key, and json whether it is
	// written as JSON, which it then stays.
	step  int
	json  bool
	edits []edit
}

func newEditor(doc *document) *editor {
	e := &editor{document: doc, step: 2}
	if doc.root == nil || len(doc.root.Content) == 0 {
		return e
	}
	e.json = flows(doc.root) && doc.root.Content[0].Style&yaml.DoubleQuotedStyle != 0
	for _, value := range doc.root.Content {
		if in := value.Column - doc.root.Column; len(value.Content) > 0 && !flows(value) && in > 0 {
			e.step = in
			break
		}
	}
	return e
}

func (e *editor) replace(start, end int, text string) {
	e.edits = append(e.edits, edit{start, end, text})
}

func (e *editor) insert(at int, text string) { e.replace(at, at, text) }

// written is the text with every edit made. ONE THAT OVERLAPS ANOTHER IS LEFT OUT, and with it the
// document, which then doesn't hold what it has to.
func (e *editor) written() []byte {
	slices.SortStableFunc(e.edits, func(a, b edit) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end))
	})
	var out strings.Builder
	if e.marked {
		out.WriteString(byteOrderMark)
	}
	at := 0
	for _, edit := range e.edits {
		if edit.start < at {
			continue
		}
		out.WriteString(e.src[at:edit.start])
		out.WriteString(edit.text)
		at = edit.end
	}
	out.WriteString(e.src[at:])
	if e.open {
		return []byte(strings.TrimSuffix(out.String(), e.nl))
	}
	return []byte(out.String())
}

// merge has the document hold what patch makes of it.
func (e *editor) merge(patch map[string]any) error {
	if e.root != nil && len(e.root.Content) > 0 {
		return e.mapping(nil, e.root, patch)
	}
	lines, err := e.block(bare(patch), 0)
	if err != nil {
		return err
	}
	at := len(e.src)
	if e.root != nil { // An empty one, `{}`.
		end := e.end(e.root)
		e.replace(e.at(e.root), end, "")
		at = e.under(end, e.step)
	}
	e.insert(at, lines)
	return nil
}

// mapping makes n, the value of key, what patch makes of it. n holds at least one entry.
func (e *editor) mapping(key, n *yaml.Node, patch map[string]any) error {
	fresh := maps.Clone(patch)
	drop := make([]bool, len(n.Content)/2)
	for i := range drop {
		name := n.Content[2*i]
		is, named := patch[name.Value]
		delete(fresh, name.Value)
		switch {
		case !named:
		case is == nil:
			drop[i] = true
		default:
			if err := e.value(name, n.Content[2*i+1], is, flows(n)); err != nil {
				return err
			}
		}
	}
	added := make([][]string, len(drop)+1)
	for _, name := range slices.Sorted(maps.Keys(fresh)) {
		said, err := e.entry(name, bare(fresh[name]), n)
		if err != nil {
			return err
		}
		added[len(drop)] = append(added[len(drop)], said)
	}
	return e.collection(key, n, drop, added)
}

// value makes was, the value of key, what is makes of it. flowing is a key within brackets.
func (e *editor) value(key, was *yaml.Node, is any, flowing bool) error {
	if len(was.Content) > 0 {
		switch is := is.(type) {
		case map[string]any:
			if was.Kind == yaml.MappingNode {
				return e.mapping(key, was, is)
			}
		case []any:
			if was.Kind == yaml.SequenceNode {
				return e.list(key, was, is)
			}
		}
	}
	return e.whole(key, was, bare(is), flowing)
}

// whole puts is in the place of all that key held.
func (e *editor) whole(key, was *yaml.Node, is any, flowing bool) error {
	start, end, inner := e.at(was), e.end(was), key.Column-1+e.step
	if was.Kind != yaml.ScalarNode && !flows(was) {
		// Its own lines go, and what is left is a key nobody gave a value.
		inner = was.Column - 1
		e.replace(e.under(e.colon(key), inner), e.rowEnd(end, key.Column-1), "")
		start, end = e.colon(key), e.colon(key)
	}
	if flowing || !holdsMany(is) {
		said, err := e.inline(is, was, flowing)
		if err != nil {
			return err
		}
		if start == end {
			start, end, said = e.colon(key), e.colon(key), " "+said
		}
		e.put(start, end, said)
		return nil
	}
	lines, err := e.block(is, key.Column-1+e.step)
	if err != nil {
		return err
	}
	below, comment := e.under(end, inner), e.comment(end)
	switch own := e.lineStart(start); {
	case own <= e.at(key):
		e.put(e.colon(key), end, "")
	case comment >= 0: // The value stood under its key, and the comment beside it stays there.
		e.replace(start, comment, "")
	default:
		e.replace(own, below, "")
	}
	e.insert(below, lines)
	return nil
}

// holdsMany reports whether v is written under its key rather than beside it.
func holdsMany(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	}
	return false
}

// colon is just past the colon after key.
func (e *editor) colon(key *yaml.Node) int {
	at := e.end(key)
	return at + strings.IndexByte(e.src[at:], ':') + 1
}

// put has said take the place of the text from start to end, beside its key. A comment after it
// stays in its column, where it stands in one.
func (e *editor) put(start, end int, said string) {
	e.replace(start, end, said)
	comment := e.comment(end)
	if comment < 0 || !e.inColumn(comment) || strings.Contains(e.src[start:end]+said, "\n") {
		return
	}
	grown := utf8.RuneCountInString(said) - utf8.RuneCountInString(e.src[start:end])
	gap := comment - end
	e.replace(end, comment, strings.Repeat(" ", max(gap-grown, min(gap, 2))))
}

// inColumn reports whether the comment at at stands right over or under another one.
func (e *editor) inColumn(at int) bool {
	start := e.lineStart(at)
	column := utf8.RuneCountInString(e.src[start:at])
	for _, other := range []int{e.lineStart(max(start-1, 0)), e.lineEnd(at)} {
		line := []rune(e.rest(other))
		if other != start && column > 0 && column < len(line) && line[column] == '#' && line[column-1] == ' ' {
			return true
		}
	}
	return false
}

// list makes n, the value of key, the list is, touching only the items that move.
func (e *editor) list(key, n *yaml.Node, is []any) error {
	was, err := nodeValue(n)
	if err != nil {
		return err
	}
	stays, err := common(was.([]any), is)
	if err != nil {
		return err
	}
	drop := make([]bool, len(stays))
	added := make([][]string, len(stays)+1)
	next := 0
	for i := range added {
		until := len(is)
		if i < len(stays) {
			if drop[i] = stays[i] < 0; drop[i] {
				continue
			}
			until = stays[i]
		}
		for ; next < until; next++ {
			said, err := e.item(is[next], n)
			if err != nil {
				return err
			}
			added[i] = append(added[i], said)
		}
		next++
	}
	return e.collection(key, n, drop, added)
}

// commonMost bounds the work of comparing two lists item by item: some thousand items in each,
// where the longest list of a settings file has tens.
const commonMost = 1 << 20

// common is, for each item of was, which item of is it stays as, -1 for one that goes: the most
// that can stay without two of them changing places.
func common(was, is []any) ([]int, error) {
	if len(was)*len(is) > commonMost {
		return nil, byHand("it holds a list too long to find what moved in it")
	}
	// shared is how many items was from i on and is from j on have in common.
	shared := make([][]int, len(was)+1)
	for i := range shared {
		shared[i] = make([]int, len(is)+1)
	}
	for i := len(was) - 1; i >= 0; i-- {
		for j := len(is) - 1; j >= 0; j-- {
			if shared[i][j] = max(shared[i+1][j], shared[i][j+1]); reflect.DeepEqual(was[i], is[j]) {
				shared[i][j] = shared[i+1][j+1] + 1
			}
		}
	}
	stays := slices.Repeat([]int{-1}, len(was))
	for i, j := 0, 0; i < len(was) && j < len(is); {
		switch {
		case reflect.DeepEqual(was[i], is[j]):
			stays[i] = j
			i, j = i+1, j+1
		case shared[i+1][j] >= shared[i][j+1]:
			i++
		default:
			j++
		}
	}
	return stays, nil
}

// collection takes the entries or items of n that drop names out of the text, and puts added[i]
// before the i-th of those that were there, or after them all.
func (e *editor) collection(key, n *yaml.Node, drop []bool, added [][]string) error {
	comes := slices.ContainsFunc(added, func(some []string) bool { return len(some) > 0 })
	switch {
	case !comes && !slices.Contains(drop, true):
		return nil
	case flows(n):
		return e.inBrackets(n, drop, added)
	case !comes && !slices.Contains(drop, false) && key != nil:
		none := " {}"
		if n.Kind == yaml.SequenceNode {
			none = " []"
		}
		e.put(e.colon(key), e.colon(key), none)
	}
	e.onLines(key, n, drop, added)
	return nil
}

// inBrackets is [editor.collection] where a comma stands between two.
func (e *editor) inBrackets(n *yaml.Node, drop []bool, added [][]string) error {
	at := e.spans(n)
	open, shut := e.at(n)+1, e.closing(at[len(at)-1].end)
	from := open
	for _, one := range append(slices.Clone(at), span{shut, shut}) {
		if strings.Contains(e.src[from:one.start], "#") {
			return byHand("line %d holds a comment within brackets", n.Line)
		}
		from = one.end
	}
	between := ", "
	if last := e.lineStart(at[len(at)-1].start); last > open { // Each on a line of its own.
		between = "," + e.nl + strings.Repeat(" ", e.indent(last))
	}
	last := -1 // The last one that stays.
	var comes []string
	for i := range added {
		comes = append(comes, added[i]...)
		if i < len(at) && drop[i] {
			continue
		}
		said := strings.Join(comes, between)
		switch {
		case i == last+1 && said == "":
		case last < 0 && i == len(at):
			e.replace(open, shut, said)
		case last < 0 && said == "":
			e.replace(at[0].start, at[i].start, "")
		case last < 0:
			e.replace(at[0].start, at[i].start, said+between)
		case said == "":
			e.replace(at[last].end, at[i-1].end, "")
		default:
			e.replace(at[last].end, at[i-1].end, between+said)
		}
		last, comes = i, nil
	}
	return nil
}

// onLines is [editor.collection] where each entry or item has lines of its own.
func (e *editor) onLines(key, n *yaml.Node, drop []bool, added [][]string) {
	at, indent := e.rows(n), n.Column-1
	for i, comes := range added {
		switch {
		case len(comes) == 0:
		case i == 0:
			e.insert(e.above(at[0].start, indent), strings.Join(comes, ""))
		case i == len(at) && !drop[i-1]:
			apart := ""
			if key == nil {
				apart = e.apart(at)
			}
			e.insert(e.below(at[i-1].end, indent), apart+strings.Join(comes, apart))
		default: // In the place of the one that goes, or right under the one that stays.
			e.insert(at[i-1].end, strings.Join(comes, ""))
		}
	}
	for i, goes := range drop {
		if goes {
			e.replace(at[i].start, at[i].end, "")
		}
	}
}

// rows is the lines each entry or item of n has for itself.
func (e *editor) rows(n *yaml.Node) []span {
	at := e.spans(n)
	for i, one := range at {
		start := e.lineStart(one.start)
		if n.Kind == yaml.SequenceNode { // Its dash may stand on a line above.
			for start > 0 && (e.indent(start) != n.Column-1 || e.src[start+n.Column-1] != '-') {
				start = e.lineStart(start - 1)
			}
		}
		at[i] = span{start, e.rowEnd(one.end, n.Column-1)}
	}
	return at
}

// rowEnd is where the lines end of an entry set in by indent, whose value ends at at: with the last
// comment after it that stands deeper than it does, and so inside it.
func (e *editor) rowEnd(at, indent int) int {
	end := e.lineEnd(at)
	for next := end; next < len(e.src); next = e.lineEnd(next) {
		if e.comment(next) > next+indent {
			end = e.lineEnd(next)
		} else if strings.Trim(e.rest(next), blank) != "" {
			break
		}
	}
	return end
}

// under is where the first line goes under the one at is on, set in by indent: under those too that
// only carry on the comment beside at, which stand deeper.
func (e *editor) under(at, indent int) int {
	end := e.lineEnd(at)
	if e.comment(at) >= 0 {
		for e.comment(end) > end+indent {
			end = e.lineEnd(end)
		}
	}
	return end
}

// below is where a new entry goes after the last one, whose lines end at at: under the comments
// that follow at once and are set as deep as the entries are, which speak of them.
func (e *editor) below(at, indent int) int {
	for e.comment(at) >= at+indent {
		at = e.lineEnd(at)
	}
	return at
}

// above is where a new item goes before the first one, whose lines start at at: over the comments
// that stand above it, no deeper than it does.
func (e *editor) above(at, indent int) int {
	for at > 0 {
		over := e.lineStart(at - 1)
		if comment := e.comment(over); comment < 0 || comment > over+indent {
			break
		}
		at = over
	}
	return at
}

// apart is the empty line that sets a new entry of the document itself apart from the one above it,
// where one does so for the last of those that were there.
func (e *editor) apart(at []span) string {
	last := e.above(at[len(at)-1].start, 0)
	if len(at) > 1 && strings.Trim(e.rest(e.lineStart(last-1)), blank) == "" {
		return e.nl
	}
	return ""
}
