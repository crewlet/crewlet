package deliver

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/module"
)

// Finding a mention, by one rule for every app.
//
// A MENTION HAS EDGES. `@ana` is not in `@anabel` or `@ana-maria`, and
// `deploy@example.com` and `docs/@internal` name nobody. It does have its end
// where a sentence does: `@ana.` and `@ana, please` name her. Case does not
// count, since a vendor finds the account either way.
//
// The edges matter only where the mention begins or ends in a name. One that
// brings its own, such as `<@U123>`, is found wherever it stands.

// MentionsOf is each way g is mentioned where as is written: one, or one for each
// id of its account where as holds the id. None for an agent that cannot be:
// without that refusal an agent with no name there would be mentioned by every `@`. In
// small letters, as they are compared.
func MentionsOf(as module.Template, g Agent, value func(place string) (string, bool)) []string {
	ids := g.IDs
	if !slices.Contains(as.Places(), "id") {
		ids = []string{""}
	}
	var ways []string
	for _, id := range ids {
		s, err := as.Fill(func(place string) (string, error) {
			var v string
			switch place {
			case "account":
				v = g.Name
			case "id":
				v = id
			case "handle":
				v = g.Handle
			default:
				if value != nil {
					v, _ = value(place)
				}
			}
			if v == "" {
				return "", errors.New("there is no value")
			}
			return v, nil
		})
		if err == nil && s != "" {
			ways = append(ways, fold(s))
		}
	}
	return ways
}

// fold is s as mentions are compared.
func fold(s string) string { return strings.ToLower(s) }

// mentions reports whether text holds the mention as, both folded.
func mentions(text, as string) bool {
	first, _ := utf8.DecodeRuneInString(as)
	last, _ := utf8.DecodeLastRuneInString(as)
	for at := 0; ; {
		i := strings.Index(text[at:], as)
		if i < 0 {
			return false
		}
		start := at + i
		end := start + len(as)
		if beginsHere(text[:start], first) && (!inName(last) || endsHere(text[end:])) {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		at = start + size
	}
}

// beginsHere reports that before does not run on into a mention that begins
// with first: not the middle of a word, an address or a file's path. A mark
// that opens a mention begins one wherever it stands, and a mention that
// begins with a word (`agent:ana`) is not the end of a longer one.
func beginsHere(before string, first rune) bool {
	r, _ := utf8.DecodeLastRuneInString(before)
	switch {
	case before == "" || strings.ContainsRune("<[({", first):
		return true
	case inName(first) && (r == '-' || r == '.'):
		return false
	}
	return !inName(r) && r != '/'
}

// endsHere reports that a name ends before after. A dot, a dash or an
// underscore goes on with it only where more of a name follows.
func endsHere(after string) bool {
	rest := strings.TrimLeft(after, "._-")
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !inName(r)
}

// inName reports a letter or digit that a name could go on with. Letters of
// a script that is written without spaces, or that puts its particles
// straight after a name, do not: `请@ana看` names her.
func inName(r rune) bool {
	return r == '_' || unicode.IsDigit(r) || unicode.In(r, unicode.Latin, unicode.Greek, unicode.Cyrillic)
}
