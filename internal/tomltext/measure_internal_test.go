package tomltext

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// deep is a text whose deepest value lies n levels down, by each way that TOML has to nest.
var deep = map[string]func(n int) string{
	"lists":            func(n int) string { return "a = " + strings.Repeat("[", n-1) + strings.Repeat("]", n-1) + "\n" },
	"inline tables":    func(n int) string { return strings.Repeat("a = {", n-1) + "a = 1" + strings.Repeat("}", n-1) + "\n" },
	"a dotted key":     func(n int) string { return strings.Repeat("a.", n-1) + "a = 1\n" },
	"a quoted key":     func(n int) string { return strings.Repeat(`"a.b" . `, n-1) + "'a' = 1\n" },
	"a header":         func(n int) string { return "[" + strings.Repeat("a.", n-1) + "a]\n" },
	"an array's table": func(n int) string { return "[[" + strings.Repeat("a.", n-1) + "a]]\n" },
	// Codex 0.180.0 reads a third of n of each, to n = 240.
	"a header, a key and lists": func(n int) string {
		return "[" + strings.Repeat("a.", n/3-1) + "a]\n" + strings.Repeat("b.", n/3-1) + "b = " +
			strings.Repeat("[", n-n/3*2) + strings.Repeat("]", n-n/3*2) + "\n"
	},
}

// TWO MILLION LISTS IN ONE ANOTHER END THE PROCESS THAT READS THEM, which no recover stops, and a few thousand tables take
// minutes. Neither is read, wherever in a text it stands and whether or not it is ever closed, and the refusal says where.
//
// Mutations: read a text before it is measured, and this test's own process ends; or leave a text's lines out of the count.
func TestATextPastALimitIsRefusedBeforeItIsRead(t *testing.T) {
	t.Parallel()
	const levels = "nested more than 240 levels deep"
	const fine = "# [[[[\na = \"[[[[\"\n"
	for name, c := range map[string]struct{ text, says string }{
		"lists":                      {deep["lists"](2_000_000), "line 1: " + levels},
		"lists that never close":     {fine + "b = " + strings.Repeat("[", 2_000_000), "line 3: " + levels},
		"lists over many lines":      {"a = " + strings.Repeat("[\n", 2_000_000), "line 240: " + levels},
		"lists after a long text":    {"a = \"\"\"\n\n\"\"\"\nb = " + strings.Repeat("[", 2_000_000), "line 4: " + levels},
		"inline tables":              {fine + deep["inline tables"](300_000), "line 3: " + levels},
		"inline tables left open":    {strings.Repeat("a={", 1_000_000), "line 1: " + levels},
		"a dotted key":               {fine + "\n\n" + deep["a dotted key"](1_000_000), "line 5: " + levels},
		"a header":                   {deep["a header"](1_000_000), "line 1: " + levels},
		"an array's table":           {deep["an array's table"](1_000_000), "line 1: " + levels},
		"a key's lists":              {strings.Repeat("a.", 200) + "a = " + strings.Repeat("[", 40), "line 1: " + levels},
		"a header's keys":            {"[" + strings.Repeat("a.", 199) + "a]\n" + strings.Repeat("b.", 40) + "b = 1", "line 2: " + levels},
		"many keys":                  {strings.Repeat("k = 1\n", 600_000), "too many keys, tables and lists for one file"},
		"many lists":                 {"a = [" + strings.Repeat("[],", 1_000_000), "line 1: too many keys, tables and lists for one file"},
		"many values":                {"a = [" + strings.Repeat("1,", 1_000_000) + "]", "line 1: too many keys, tables and lists for one file"},
		"many tables":                {"a = [" + strings.Repeat("{},", 1_000_000) + "]", "line 1: too many keys, tables and lists for one file"},
		"many keys of one deep name": {"[" + strings.Repeat("a.", 199) + "a]\n" + strings.Repeat("k = 1\n", 10_000), "too many keys, tables and lists for one file"},
		"many keys of one long name": {"[" + strings.Repeat("a", 1<<20) + "]\n" + strings.Repeat("k = 1\n", 100), "too many keys, tables and lists for one file"},
		"a long text":                {"a = '" + strings.Repeat("a", 4<<20) + "'\n", "longer than 4 MiB"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var into map[string]any
			err := Decode(c.text, &into)
			var large *TooLarge
			if !errors.As(err, &large) || !strings.HasSuffix(err.Error(), c.says) || into != nil {
				t.Errorf("it is refused as %.200v, reading %d keys; want it too large, %q, and none read", err, len(into), c.says)
			}
		})
	}
}

// WHAT CODEX READS IS NOT REFUSED FOR ITS DEPTH, and one level more is no matter of how the text nests.
//
// Mutations: count a list, a header's name or an inline table's key as no level; count an inline table as one of its own.
func TestATextIsReadToTheLastLevel(t *testing.T) {
	t.Parallel()
	for name, of := range deep {
		var into map[string]any
		if err := Decode(of(maxLevels), &into); err != nil {
			t.Errorf("%s, %d levels deep: %.200v", name, maxLevels, err)
		}
		var large *TooLarge
		if err := Decode(of(maxLevels+1), &into); !errors.As(err, &large) {
			t.Errorf("%s, %d levels deep: %.200v, want it refused", name, maxLevels+1, err)
		}
	}
}

// fine is texts in the ways to write TOML that a measure could take for something else.
var fine = []string{
	"", "\n", "# [[[[ {{{{ \"", "a = 1", "a = 1 # [[[", "\uFEFFa.b = 1", "a = 1\r\n[b]\r\nc.d = [1]\r\n",
	// names
	`a.b.c = 1`, `"a.b".'c.d' = 1`, `"" = 1`, `'' = 1`, `"".'' = 1`, `a . "b" . 'c' = 1`, `-_- = 1`, `1 = 1`, `3.14159 = "pi"`, `true = true`,
	`"a\"b".c = 1`, `"a\\".c = 1`, `'a"b\'.c = 1`, `"a=b".c = 1`, `"a#b".c = 1`, "a.b = 1\na.c.d = 1",
	// headers
	"[a]", "[a]\nb = 1\n[a.c]\nd.e = 1", "[ a . \"b.c\" ]\nd = 1", `["a]b"]`, "['a[b'.c]\nd = 1", "[\"a#b\"]\nc = 1", "  [a] # ]\n  b = 1",
	"[[a]]", "[[a]]\nb = 1\n[[a]]\n[a.c]\nd = 1\n[[a.e]]\nf = 1", "[[ a . b ]]\nc.d = [[1]]", "[a]\n[b]\nc = 1",
	// strings
	`a = "[[["`, `a = '[[['`, `a = "\\"`, `a = "\""`, `a = '\'`, `a = ""`, `a = ''`, `a = """"""`, `a = ''''''`, `a = [""]`, `a = ["",""]`,
	`a = """"b""""`, `a = """""b"""""`, `a = ''''b''''`, `a = '''''b'''''`, `a = """\""""`, `a = """\\"""`, `a = '''\'''`, `a = """a""b"""`,
	"a = \"\"\"\nb = [\n[[[\n\"\"\"\nc.d = 1", "a = '''\nb = [\n'''\nc.d = 1", "a = \"\"\"b \\\n   c\"\"\"\nd.e.f = 1", "a = ['''\n]''', 1]\nb.c.d = 1",
	// values
	"a = 1979-05-27 07:32:00Z", "a = 1979-05-27T07:32:00-07:00", "a = 07:32:00", "a = 1979-05-27", "a = 1e3", "a = -0.5", "a = 0xDEAD_BEEF", "a = false",
	// lists
	"a = []", "a = [[[[]]]]", "a = [[1], [[2]], 3]", `a = ["]", ']', 1] # [`, "a = [\n # [ ]\n 1, # , [\n 2,\n]\nb.c.d.e = 1", "a = [\n[\n1\n]\n]\nb = 1",
	// inline tables
	"a = {}", "a = {b = 1}", "a = {b = {c = {}}}", `a = {"b.c".d = 1, e = [1, {f = 2}], g = {h.i = 3}}`, "a = [{}, {}, {b = []}]", "a = {b = '}', c.d = \"}\"}\ne.f = 1",
	"a = { b = 1, # }\n c.d = 2,\n}\ne.f.g.h = 1", "a = [{b = 1}, {b.c.d = 2}]\n[e]\nf = {g = [\n{h = 1}]}",
}

// THE MEASURE COUNTS THE LEVELS THAT A TEXT HAS, or a text that nests past the limit would be read after all, and one that
// doesn't refused. It leaves out the places of arrays of tables, each of which follows a name of its own: a text has twice what
// it is measured at, at most.
//
// Mutations: take a string of three quotes for one of one; read an escape in a literal string; end a multi-line string before
// the quotes of its own at its end; begin a header at a list on a line of its own; keep a key's place past its line, or the
// header's names from the last header.
func TestTheMeasureCountsTheLevelsThatATextHas(t *testing.T) {
	t.Parallel()
	texts := fine
	for seed := range uint64(3000) {
		texts = append(texts, document(rand.New(rand.NewPCG(seed, 1)))) //nolint:gosec // the same texts at every run
	}
	for _, text := range texts {
		var into map[string]any
		if _, err := toml.Decode(text, &into); err != nil {
			t.Errorf("the premise, %q is TOML: %v", text, err)
			continue
		}
		got, err := measure(text)
		if err != nil {
			t.Errorf("%q is refused: %v", text, err)
			continue
		}
		if has := levels(into); got.levels != has {
			t.Errorf("%q has %d levels, measured at %d", text, has, got.levels)
		}
	}
}

// levels is how many names and list places lead to the deepest of v's values, no place of an array of tables among them.
func levels(v any) int {
	most := 0
	switch v := v.(type) {
	case map[string]any:
		for _, in := range v {
			most = max(most, 1+levels(in))
		}
	case []map[string]any:
		for _, in := range v {
			most = max(most, levels(in))
		}
	case []any:
		most = 1
		for _, in := range v {
			most = max(most, 1+levels(in))
		}
	}
	return most
}

// document is a text of r's choosing in the many ways TOML has to write one.
func document(r *rand.Rand) string {
	w := &writer{r: r}
	w.statements()
	for range r.IntN(4) {
		if name := w.key(1 + r.IntN(4)); r.IntN(3) == 0 {
			w.b.WriteString("[[" + name + "]]" + w.rest())
		} else {
			w.b.WriteString("[" + name + "]" + w.rest())
		}
		w.statements()
	}
	return w.b.String()
}

type writer struct {
	r     *rand.Rand
	b     strings.Builder
	names int
}

// one is one of its words, chosen by w's source.
func (w *writer) one(of ...string) string { return of[w.r.IntN(len(of))] }

// rest is what may follow a statement on its line.
func (w *writer) rest() string {
	return w.one("\n", "\r\n", " # [ { \" '''\n", "\t\n\n", "\n# \"\"\"\n  \n")
}

func (w *writer) statements() {
	for range w.r.IntN(4) {
		w.b.WriteString(w.one("", "  ", "\t") + w.key(1+w.r.IntN(3)) + w.one("=", " = ") + w.value(4) + w.rest())
	}
}

// key is a key of n names, the first its text's own.
func (w *writer) key(n int) string {
	w.names++
	names := []string{fmt.Sprintf(w.one("k%d", `"k%d"`, "'k%d'", `"[k%d\"]"`, `'"""k%d'`, `"k%d # ="`), w.names)}
	for range n - 1 {
		names = append(names, w.one("a", "-", "7", `""`, `"."`, `'\'`, `"\\"`, `"{"`, "']'"))
	}
	if names[len(names)-1] == `""` {
		names = append(names, "z") // the library loses a list with a table in it under a key whose last name is empty
	}
	return strings.Join(names, w.one(".", " . "))
}

func (w *writer) value(deepest int) string {
	if deepest == 0 || w.r.IntN(2) == 0 {
		return w.one("1", "-1.5e3", "true", "inf", "1979-05-27 07:32:00", `""`, "''", `"]"`, `'}'`, `"\\"`, `'\'`, `"\"["`, `"# {"`, `""""""`, `"""""a"""""`,
			`''''a''''`, "\"\"\"\n[a]\nb = {\\\"\"\"\"", "'''\n[[\n'''", `"""a\\"""`)
	}
	gap := func() string { return w.one("", " ", "\n", " # ] }\n\t", "\n\n") }
	var in []string
	list := w.r.IntN(2) == 0
	for range w.r.IntN(4) {
		if list {
			in = append(in, gap()+w.value(deepest-1)+gap())
		} else {
			in = append(in, gap()+w.key(1+w.r.IntN(3))+" = "+w.value(deepest-1)+gap())
		}
	}
	text := strings.Join(in, ",")
	if len(in) > 0 {
		text += w.one("", ","+gap())
	}
	if list {
		return "[" + text + "]"
	}
	return "{" + text + "}"
}

// WHAT A TEXT IS COUNTED AT IS WHAT THE LIBRARY TAKES FOR IT AT MOST, so the limit bounds that: for the worst of each shape, and
// for texts cut and changed anywhere, which the library reads up to its first fault. Alone, as the count is of the whole
// process.
//
// Mutations: count a name, a list or an inline table as nothing; leave out what its levels or its path add; count a list's
// places as nothing.
func TestATextWithinTheLimitsCostsWhatItIsCountedAt(t *testing.T) {
	worst := map[string]string{
		"keys":                 numbered("k%d = 1\n", 6000),
		"headers":              numbered("[t%d]\n", 6000),
		"arrays' tables":       strings.Repeat("[[a]]\n", 6000),
		"dotted keys":          numbered("k%d"+strings.Repeat(".a", 200)+" = 1\n", 25),
		"keys of a deep name":  "[" + strings.Repeat("a.", 200) + "a]\n" + numbered("k%d = 1\n", 400),
		"keys of a long name":  "[" + strings.Repeat("a", 100_000) + "]\n" + numbered("k%d = 1\n", 20),
		"lists":                "a = [" + strings.Repeat("[],", 6000) + "]",
		"inline tables":        "a = [" + strings.Repeat("{a=1},", 3000) + "]",
		"empty inline tables":  "a = [" + strings.Repeat("{},", 6000) + "]",
		"tables in a deep one": strings.Repeat("a = {", 200) + "a = [" + strings.Repeat("{},", 300) + "]" + strings.Repeat("}", 200),
		"values":               "a = [" + strings.Repeat("1,", 50_000) + "]",
		"texts":                "a = [" + strings.Repeat(`"",`, 50_000) + "]",
		"a long text":          "a = \"" + strings.Repeat(`\n`, 500_000) + "\"",
	}
	for name, text := range worst {
		costsNoMore(t, name, text)
	}
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same texts at every run
	for range 1500 {
		var b strings.Builder
		for b.Len() < 1500 {
			b.WriteString(document(r))
		}
		text := []byte(b.String())
		for range 1 + r.IntN(3) {
			text[r.IntN(len(text))] = "[]{}\"'=.,#\n\\a "[r.IntN(14)]
		}
		costsNoMore(t, "a changed text", string(text))
	}
}

// numbered is line n times, each with its number in it.
func numbered(line string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, line, i)
	}
	return b.String()
}

// costsNoMore reads text by the library alone and holds what that allocated to what text is counted at, beside some copies of
// text itself and what reading nothing takes.
func costsNoMore(t *testing.T, name, text string) {
	t.Helper()
	counted, err := measure(text)
	if err != nil {
		t.Errorf("the premise, %s is within the limits: %v", name, err)
		return
	}
	var before, after runtime.MemStats
	var into map[string]any
	runtime.ReadMemStats(&before)
	_, _ = toml.Decode(text, &into) // one with a fault is read up to it
	runtime.ReadMemStats(&after)
	if took, most := int(after.TotalAlloc-before.TotalAlloc), counted.cost+16*len(text)+16<<10; took > most { //nolint:gosec // some MiB
		t.Errorf("%s, %d bytes: reading it allocated %d bytes, counted at %d and held to %d; it is %.300q", name, len(text), took, counted.cost, most, text)
	}
}

// WHATEVER THE LIBRARY READS HAS NO MORE LEVELS THAN IT IS MEASURED AT, and what it doesn't read it answers with an error, never
// a panic.
func FuzzDecode(f *testing.F) {
	for _, text := range fine {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		var into map[string]any
		if Decode(text, &into) != nil {
			return
		}
		if got, err := measure(text); err != nil || got.levels < levels(into) {
			t.Errorf("%q has %d levels, measured at %d (%v)", text, levels(into), got.levels, err)
		}
	})
}
