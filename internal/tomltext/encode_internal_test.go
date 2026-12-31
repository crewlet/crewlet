package tomltext

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

// ONE VALUE IS ONE TEXT, however it was written, in the layout of Codex's own commands.
//
// Mutations: indent what lies in a table; keep the header of a table that holds tables alone, or leave out that of one that
// holds nothing; leave out the blank line before a header.
func TestAValueIsOneText(t *testing.T) {
	t.Parallel()
	const want = `a = 1
l = [1, [{x = 1}]]
s = "a\nb"

[[b]]

[b.c.d]
e = 2

[[b]]

[f."g.h"]

[f."g.h.i"]
j = 3
`
	for name, text := range map[string]string{
		"as it is written": want,
		"by dotted keys": "f.\"g.h.i\".j = 3\nf.'g.h' = {}\ns = \"\"\"a\nb\"\"\" # said\na = 0x1\nl = [ 1,\n [{x = 1}],\n]\n" +
			"[[b]]\nc.d.e = 2\n[[b]]\n",
		"in one line each": "f = {\"g.h.i\" = {j = 3}, 'g.h' = {}}\nb = [{c = {d = {e = 2}}}, {}]\nl = [1, [{x = 1}]]\ns = \"a\\nb\"\na = 1",
		"by every header": "\uFEFFs = \"a\\nb\"\r\nl = [1, [{x = +1}]]\r\na = 1\r\n[f]\r\n[f.\"g.h.i\"]\r\nj = 3\r\n[f.\"g.h\"]\r\n" +
			"[[b]]\r\n[b.c]\r\n[b.c.d]\r\ne = 2\r\n[[b]]\r\n",
	} {
		var into map[string]any
		if err := Decode(text, &into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, err := Encode(into); err != nil || string(got) != want {
			t.Errorf("%s: it is written as\n%s(%v), want\n%s", name, got, err, want)
		}
	}
}

// A VALUE COMES BACK FROM ITS TEXT, whatever it holds, and is that text again.
//
// Mutations: take a line that says a table's key for a header of it; leave out the header of a list's place.
func TestAValueComesBackFromItsText(t *testing.T) {
	t.Parallel()
	texts := slices.Clone(fine)
	for seed := range uint64(3000) {
		texts = append(texts, document(rand.New(rand.NewPCG(seed, 2)))) //nolint:gosec // the same texts at every run
	}
	for _, text := range texts {
		var into, back map[string]any
		if err := Decode(text, &into); err != nil {
			t.Fatalf("the premise, %q is read: %v", text, err)
		}
		written, err := Encode(into)
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		if err = Decode(string(written), &back); err != nil || !reflect.DeepEqual(listed(into), listed(back)) {
			t.Errorf("%q\nis written as\n%s(%v), which holds\n%v, want\n%v", text, written, err, back, into)
		}
		if again, err := Encode(back); err != nil || string(again) != string(written) {
			t.Errorf("%q\nis written as\n%sand then as\n%s(%v)", text, written, again, err)
		}
	}
}

// listed is v with a list of tables as any other list.
func listed(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for name, in := range v {
			out[name] = listed(in)
		}
		return out
	case []map[string]any:
		out := []any{}
		for _, in := range v {
			out = append(out, listed(in))
		}
		return out
	case []any:
		out := []any{}
		for _, in := range v {
			out = append(out, listed(in))
		}
		return out
	}
	return v
}

// A DATE THAT HAS NO ZONE IS WRITTEN AS IT WAS READ, wherever it stands and whatever zone the machine is in, which the library
// gives it in its place.
//
// Mutation: leave one to the library, one in a list or in a list's table among them.
func TestADateWithoutAZoneIsWrittenAsItWasRead(t *testing.T) {
	t.Parallel()
	const text = "a = 1979-05-27T07:32:00.5\nb = 1979-05-27\nc = 07:32:00\nd = 1979-05-27T07:32:00-07:00\nl = [1979-05-27, [07:32:00]]\n\n" +
		"[[t]]\nat = 1979-05-27\n\n[u]\nat = 07:32:00\n"
	var into map[string]any
	if err := Decode(text, &into); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"a": true, "b": true, "c": true, "d": false} {
		at, _ := into[name].(time.Time)
		if _, without := withoutZone[at.Location().String()]; without != want {
			t.Errorf("%s is read in the zone %q, taken for none: %v", name, at.Location(), without)
		}
	}
	if got, err := Encode(ahead(into)); err != nil || string(got) != text {
		t.Errorf("they are written as\n%s(%v), want\n%s", got, err, text)
	}
}

// ahead is v as a machine five and a half hours ahead of UTC reads it, where each of its dates without a zone then is.
func ahead(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for name, in := range v {
			v[name] = ahead(in)
		}
	case []map[string]any:
		for _, in := range v {
			ahead(in)
		}
	case []any:
		for i, in := range v {
			v[i] = ahead(in)
		}
	case time.Time:
		if _, without := withoutZone[v.Location().String()]; without {
			return time.Date(v.Year(), v.Month(), v.Day(), v.Hour(), v.Minute(), v.Second(), v.Nanosecond(), time.FixedZone(v.Location().String(), 19800))
		}
	}
	return v
}
