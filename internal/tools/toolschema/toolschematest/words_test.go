package toolschematest

import (
	"slices"
	"strings"
	"testing"
)

// EVERY TEXT OF A TOOL IS HELD TO ITS BOUND, wherever in the schema it sits: the
// description, an argument, a part of one, a list's entry and a map's value,
// counted in characters and named by its path.
//
// Mutation: stop walking an object's parts, a list's entries or a map's values,
// or count bytes, and a case goes red.
func TestWordyNamesEachTextOverItsBound(t *testing.T) {
	t.Parallel()
	long := func(n int) string { return strings.Repeat("é", n) }
	text := func(n int) map[string]any { return map[string]any{"type": "string", "description": long(n)} }
	object := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	for name, tc := range map[string]struct {
		description string
		schema      map[string]any
		want        []string
	}{
		"at both bounds": {long(MaxDescription), object(map[string]any{"a": text(MaxArgument)}), nil},
		"no arguments":   {"Say it.", nil, nil},
		"a description":  {long(MaxDescription + 1), nil, []string{"description is 401 characters, over 400"}},
		"an argument": {"", object(map[string]any{"b": text(MaxArgument + 1), "a": text(MaxArgument + 2)}),
			[]string{"a is 242 characters, over 240", "b is 241 characters, over 240"}},
		"a part of one": {"", object(map[string]any{"a": object(map[string]any{"b": text(MaxArgument + 1)})}),
			[]string{"a.b is 241 characters, over 240"}},
		"a list's entry and its part": {"", object(map[string]any{"a": map[string]any{"type": "array",
			"items": map[string]any{"type": "object", "description": long(MaxArgument + 1),
				"properties": map[string]any{"b": text(MaxArgument + 1)}}}}),
			[]string{"a[] is 241 characters, over 240", "a[].b is 241 characters, over 240"}},
		"a map's value": {"", object(map[string]any{"a": map[string]any{"type": "object",
			"additionalProperties": text(MaxArgument + 1)}}),
			[]string{"a{} is 241 characters, over 240"}},
	} {
		if got := Wordy(tc.description, tc.schema); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
