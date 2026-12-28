package yamledit_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/yamledit"
)

// Of documents as people write them, in every style YAML has for a value, and any change of them:
// each holds afterwards what the patch makes of it, every entry the patch doesn't reach is there to
// the byte, and every comment that isn't of something removed is there, once and in its place.
func TestMergeOfAnyDocumentLeavesTheRestAlone(t *testing.T) {
	for seed := range uint64(4000) {
		w := &writer{r: rand.New(rand.NewPCG(seed, 0)), step: 2}
		if w.one(4) {
			w.step = 4
		}
		w.mapping(nil, 0)
		src := w.out.String()
		var tree map[string]any
		if err := yaml.Unmarshal([]byte(src), &tree); err != nil {
			t.Fatalf("seed %d wrote no document: %v\n%s", seed, err, src)
		}
		patch := w.patch(tree)
		out, err := yamledit.Merge([]byte(src), patch)
		got := string(out)
		if err != nil {
			t.Fatalf("seed %d, %v: %v\n%s", seed, patch, err, src)
		}
		if is, want := holds(t, got, nil), holds(t, src, patch); is != want {
			t.Errorf("seed %d, %v: holds\n%s\nwant\n%s", seed, patch, is, want)
		}
		var comments []string
		for _, one := range w.pieces {
			switch fate := fateOf(one.path, tree, patch); {
			case one.comment && fate != gone:
				comments = append(comments, one.text)
			case !one.comment && fate == untouched && !strings.Contains(got, one.text):
				t.Errorf("seed %d, %v: %q isn't there as it was", seed, patch, one.text)
			}
		}
		slices.SortFunc(comments, func(a, b string) int { return strings.Index(src, a) - strings.Index(src, b) })
		if is := regexp.MustCompile(`# c\d+\.`).FindAllString(got, -1); !slices.Equal(is, comments) {
			t.Errorf("seed %d, %v: the comments are\n%v\nwant\n%v", seed, patch, is, comments)
		}
		if t.Failed() {
			t.Fatalf("from\n%s\nto\n%s", src, got)
		}
	}
}

// fate is what a patch does to what stands somewhere in a document.
type fate int

const (
	untouched fate = iota
	changed
	gone
)

// inside is the last step of a path to a comment that stands inside what the path leads to.
const inside = "#"

func fateOf(path []string, tree, patch map[string]any) fate {
	for i, name := range path {
		is, named := patch[name]
		into, merges := is.(map[string]any) // In which null says that an entry goes.
		switch {
		case !named, !merges && is != nil && reflect.DeepEqual(tree[name], is):
			return untouched
		case is == nil:
			return gone
		case i == len(path)-1:
			return changed
		}
		switch was := tree[name].(type) {
		case map[string]any:
			if merges && len(was) > 0 {
				tree, patch = was, into
				continue
			}
		case []any:
			if list, ok := is.([]any); ok && (path[i+1] == inside || slices.Contains(list, any(path[i+1]))) {
				return untouched
			}
		}
		return gone
	}
	return untouched
}

// piece is an entry's own text, or a comment, and where it stands.
type piece struct {
	path    []string
	text    string
	comment bool
}

// writer writes a document as a person might, and a patch for it.
type writer struct {
	r      *rand.Rand
	out    strings.Builder
	step   int
	pieces []piece
	names  int
}

// one is true once in n times.
func (w *writer) one(n int) bool { return w.r.IntN(n) == 0 }

func (w *writer) name() string {
	w.names++
	return fmt.Sprintf("n%d", w.names)
}

func (w *writer) write(indent int, text string) {
	w.out.WriteString(strings.Repeat(" ", indent) + text)
}

// comment writes one, set in by indent.
func (w *writer) comment(path []string, indent int) {
	text := fmt.Sprintf("# c%d.", len(w.pieces))
	w.pieces = append(w.pieces, piece{path, text, true})
	w.write(indent, text)
}

// over writes, at times, an empty line, and a comment that stands inside path.
func (w *writer) over(path []string, indent int) {
	if w.one(6) {
		w.write(0, "\n")
	}
	if w.one(3) {
		w.comment(append(slices.Clone(path), inside), indent)
		w.write(0, "\n")
	}
}

// end ends the line of the entry at path, at times with a comment, which at times goes on below.
func (w *writer) end(path []string, indent int) {
	if w.one(3) {
		w.comment(path, 1+w.r.IntN(5))
		line := w.out.String()[strings.LastIndexByte(w.out.String(), '\n')+1:]
		if column := strings.LastIndexByte(line, '#'); w.one(3) && column > indent+w.step {
			w.write(0, "\n")
			w.comment(path, column)
		}
	}
	w.write(0, "\n")
}

func (w *writer) mapping(path []string, indent int) {
	for range 1 + w.r.IntN(4) {
		w.over(path, indent)
		w.entry(append(slices.Clone(path), w.name()), indent)
	}
	if indent > 0 {
		w.over(path, indent)
	}
}

func (w *writer) entry(path []string, indent int) {
	from := w.out.Len()
	w.write(indent, path[len(path)-1]+":")
	deep := indent + w.step
	in := strings.Repeat(" ", deep)
	switch kind := w.r.IntN(12); {
	case kind < 3 && len(path) < 4:
		w.end(path, indent)
		w.mapping(path, deep)
	case kind < 5:
		w.end(path, indent)
		w.list(path, indent+w.r.IntN(2)*w.step)
	case kind == 5:
		w.write(1, w.any("|", ">", "|-", ">-")+"\n"+in+"# no comment\n\n"+in+"  deeper\n"+in+"text\n")
	case kind == 6:
		w.write(1, w.any("words\n"+in+"folded", "\"in\n"+in+"quotes\"", "[a,\n"+in+"b]", "{a: 1,\n"+in+"b: 2}"))
		w.end(path, indent)
	case kind == 7: // On the line under its key.
		w.end(path, indent)
		w.write(deep, w.any("below", "[a, b]", "\"below\""))
		w.end(path, indent)
	default:
		if value := w.any("w", "12", "1.5", "true", "~", "", `"two words"`, `'it''s'`, `"a \"# b"`, "${VAR}", "a#b",
			"http://h:1/p?q=[1]", "日本", "0x10", "2026-01-01", "[]", "{}", "[a, 'b, c', 3, [d]]", "[ a, ]",
			"{a: 1, b: {c: d}}", `{"a":1}`); value != "" {
			w.write(1, value)
		}
		w.end(path, indent)
	}
	w.pieces = append(w.pieces, piece{path, strings.TrimSpace(w.out.String()[from:]), false})
}

func (w *writer) list(path []string, indent int) {
	for range 1 + w.r.IntN(4) {
		w.over(path, indent)
		item := w.name()
		at := append(slices.Clone(path), item)
		switch w.r.IntN(5) {
		case 0:
			w.write(indent, "- id: "+item+"\n"+strings.Repeat(" ", indent)+"  more: [1, 2]\n")
		case 1:
			w.write(indent, "-\n")
			w.write(indent+2, item)
			w.end(at, indent)
		case 2:
			w.write(indent, `- "`+item+`"`)
			w.end(at, indent)
		default:
			w.write(indent, "- "+item)
			w.end(at, indent)
		}
	}
}

func (w *writer) any(texts ...string) string { return texts[w.r.IntN(len(texts))] }

// patch is a change of tree: names it has and names it hasn't.
func (w *writer) patch(tree map[string]any) map[string]any {
	patch := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(tree)) {
		switch w.r.IntN(9) {
		case 0:
			patch[name] = nil
		case 1:
			patch[name] = w.value()
		case 2, 3, 4:
			switch was := tree[name].(type) {
			case map[string]any:
				patch[name] = w.patch(was)
			case []any:
				patch[name] = w.moved(was)
			}
		}
	}
	for range w.r.IntN(3) {
		patch[w.name()] = w.value()
	}
	return patch
}

// moved is a list with some items gone and some new ones, none of which passes another.
func (w *writer) moved(was []any) []any {
	is := []any{}
	for _, item := range was {
		if w.one(4) {
			is = append(is, w.name())
		}
		if !w.one(3) {
			is = append(is, item)
		}
	}
	if w.one(3) {
		is = append(is, w.name(), map[string]any{"id": w.name()})
	}
	return is
}

func (w *writer) value() any {
	values := []any{
		7, 2.5, true, "plain", "yes", "8", "", "it's", `a "b"`, "a: b", "# x", "- y", "two\nlines\n", " led", "${VAR}", "日本",
		[]any{}, []any{"x", 1, nil}, map[string]any{}, map[string]any{"k": "v", "l": []any{map[string]any{"m": 1}, "a, b"}},
	}
	return values[w.r.IntN(len(values))]
}
