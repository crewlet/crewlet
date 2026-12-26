package mergepatch

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

// Every example of RFC 7396's appendix A.
func TestApplyIsTheRFCs(t *testing.T) {
	for _, tc := range []struct{ target, patch, want string }{
		{`{"a":"b"}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"b"}`, `{"b":"c"}`, `{"a":"b","b":"c"}`},
		{`{"a":"b"}`, `{"a":null}`, `{}`},
		{`{"a":"b","b":"c"}`, `{"a":null}`, `{"b":"c"}`},
		{`{"a":["b"]}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"c"}`, `{"a":["b"]}`, `{"a":["b"]}`},
		{`{"a":{"b":"c"}}`, `{"a":{"b":"d","c":null}}`, `{"a":{"b":"d"}}`},
		{`{"a":[{"b":"c"}]}`, `{"a":[1]}`, `{"a":[1]}`},
		{`["a","b"]`, `["c","d"]`, `["c","d"]`},
		{`{"a":"b"}`, `["c"]`, `["c"]`},
		{`{"a":"foo"}`, `null`, `null`},
		{`{"a":"foo"}`, `"bar"`, `"bar"`},
		{`{"e":null}`, `{"a":1}`, `{"e":null,"a":1}`},
		{`[1,2]`, `{"a":"b","c":null}`, `{"a":"b"}`},
		{`{}`, `{"a":{"bb":{"ccc":null}}}`, `{"a":{"bb":{}}}`},
	} {
		if got, want := Apply(decoded(t, tc.target), decoded(t, tc.patch)), decoded(t, tc.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s with %s applied is %v, want %v", tc.target, tc.patch, got, want)
		}
	}
}

// A patch is applied to a document and then shown, sent or applied again, so applying it leaves it
// as it was, its nested objects too.
func TestApplyLeavesThePatchAsItWas(t *testing.T) {
	const text = `{"a":{"b":{"c":1,"d":null}},"e":[{"f":2}]}`
	patch := decoded(t, text)
	first := Apply(nil, patch)
	Apply(first, decoded(t, `{"a":{"b":{"c":9}}}`))
	if want := decoded(t, text); !reflect.DeepEqual(patch, want) {
		t.Errorf("the patch became %v, want %v", patch, want)
	}
}

func decoded(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	return v
}

// ONE VALUE HAS ONE FORM, whichever decoder read it and however its number was written, so two of them can be
// told apart by whether they are equal; and what JSON can't carry is refused rather than carried on.
func TestEqualValuesHaveOneForm(t *testing.T) {
	for name, tc := range map[string]struct {
		same []any
		want any
	}{
		"a whole number": {[]any{8, int64(8), uint64(8), 8.0, json.Number("8"), json.Number("8.0"), json.Number("0.8e1")}, int64(8)},
		"a fraction":     {[]any{0.5, json.Number("0.5"), json.Number("5e-1")}, 0.5},
		"past int64":     {[]any{uint64(1 << 63), json.Number("9223372036854775808")}, uint64(1 << 63)},
		"nothing in it":  {[]any{map[string]any(nil), map[string]any{}}, map[string]any{}},
		"deeper":         {[]any{[]any{map[string]any{"a": 1}}, []any{map[string]any{"a": json.Number("1")}}}, []any{map[string]any{"a": int64(1)}}},
	} {
		for _, v := range tc.same {
			if got, err := Canonical(v); err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: %#v is held as %#v (%v), want %#v", name, v, got, err, tc.want)
			}
		}
	}
	for _, v := range []any{math.NaN(), math.Inf(-1), json.Number("1e999"), struct{}{}, []any{map[string]any{"a": math.Inf(1)}}} {
		if got, err := Canonical(v); err == nil {
			t.Errorf("%v is held as %#v, and JSON has no form for it", v, got)
		}
	}
}
