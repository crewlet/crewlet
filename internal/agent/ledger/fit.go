package ledger

import (
	"fmt"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/textcut"
)

// shownPayload is what a render shows for a payload past limit: its size and a
// digest ([textcut.Omitted]), never a fragment, since a fragment reads as the
// payload; and the payload itself within it. Judged in runes, so a multi-byte
// identifier is never omitted for its bytes. A limit of 0 or less is unbounded,
// the verbatim contract Review's evidence log depends on.
func shownPayload(text string, limit int) string {
	if over(text, limit) {
		return textcut.Omitted(text)
	}
	return text
}

// over reports whether text exceeds a rune budget.
func over(text string, limit int) bool {
	return limit > 0 && utf8.RuneCountInString(text) > limit
}

// valueOver reports whether an argument value is past limit, and the text it
// was judged by.
//
// A NON-STRING VALUE is judged by its JSON, and only omitted when that JSON is
// over the budget — so a number or a short object keeps its native type, and
// the rendered arguments still read as what was sent. The JSON is the line's
// own ([marshal]'s, through [plainjson.Marshal], unescaped): an object holding
// markup weighed as `\u003c` escapes — six bytes for each `<` — would be
// omitted where the line carries it whole.
func valueOver(value any, limit int) (string, bool) {
	if s, ok := value.(string); ok {
		return s, over(s, limit)
	}
	encoded, err := plainjson.Marshal(value, "")
	text := string(encoded)
	if err != nil {
		// Unmarshalable (a channel, a func, a NaN) — there is nothing to
		// preserve the type of, so it is judged by its Go rendering.
		text = goString(value)
	}
	return text, over(text, limit)
}

// ShowsWhole reports whether a call's line rendered under opts shows the
// argument value as itself, not omitted by size and digest.
//
// It is [valueOver]'s answer, never a second rule: a value is shown whole
// exactly where [renderArgs] carries it as itself, judged in runes and, for a
// non-string, by the line's own JSON. A stricter rule would take a shown value
// for anything; a looser one would compare an omission as the value.
func ShowsWhole(value any, opts FormatOptions) bool {
	_, omitted := valueOver(value, opts.ValueLimit)
	return !omitted
}

// renderArgs serialises one call's arguments, each value as itself or, past
// opts.ValueLimit, by its size and digest.
//
// Output key order is json.Marshal's — which for a map is sorted.
// Deterministic rather than dependent on the order the model happened to emit
// its arguments in, so two identical calls render identically and a diff of
// two ledger blocks is readable.
func renderArgs(args map[string]any, opts FormatOptions) string {
	if len(args) == 0 {
		return ""
	}
	shown := make(map[string]any, len(args))
	for k, v := range args {
		if text, omitted := valueOver(v, opts.ValueLimit); omitted {
			shown[k] = textcut.Omitted(text)
			continue
		}
		shown[k] = v
	}
	return marshal(shown)
}

// marshal renders a map as compact JSON, degrading to a Go rendering rather
// than to an error: a ledger line is evidence, and evidence that vanished
// because one argument held an unmarshalable value is the worst outcome
// available.
//
// WITHOUT HTML ESCAPING, through [plainjson.Marshal], whose package doc says
// why that is not `json.Marshal`. A ledger line has two audiences and the
// escaping is wrong for both: a model re-reads it every round, where `&` costs
// six bytes and `<` reads as noise; and a person reads it on the dashboard, in
// the prompt the round was sent. Neither is an HTML document.
func marshal(v map[string]any) string {
	text, err := plainjson.Marshal(v, "")
	if err != nil {
		return goString(v)
	}
	return string(text)
}

// goString renders a value that JSON refuses. Only reached for arguments a
// tool surface should never have produced (a NaN, a cyclic structure); it
// exists so such a value costs a scruffy line rather than the whole record.
func goString(v any) string { return fmt.Sprintf("%v", v) }
