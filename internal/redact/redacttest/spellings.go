package redacttest

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/crewlet/crewlet/internal/plainjson"
)

// encoders is how the common JSON encoders write a string, without its quotes.
var encoders = map[string]func(string) string{
	"go":        func(s string) string { return unquoted(json.Marshal(s)) },
	"plainjson": func(s string) string { return unquoted(plainjson.Marshal(s, "")) },
	"python": func(s string) string {
		return byRune(s, `\u%04x`, func(r rune) bool { return r < ' ' || r > '~' })
	},
	"php": func(s string) string {
		return strings.ReplaceAll(byRune(s, `\u%04x`, func(r rune) bool { return r < ' ' || r > '~' }), "/", `\/`)
	},
	"dotnet": func(s string) string {
		return byRune(s, `\u%04X`, func(r rune) bool { return r < ' ' || r > '~' || strings.ContainsRune("\"&'+<>`", r) })
	},
}

// Spellings is value as it is, and as every one of the common JSON encoders (Go,
// this engine's plainjson, Python, PHP and .NET) writes it in a string, in one
// inside that and in a third, by any three of them: each spelling once, by its
// text, and which encoders wrote it. A finder of values the engine knows is held
// to them.
func Spellings(value string) map[string]string {
	by := map[string]string{value: "none, as it is"}
	add := func(text, how string) {
		if _, ok := by[text]; !ok {
			by[text] = how
		}
	}
	for one, write := range encoders {
		once := write(value)
		add(once, one)
		for two, again := range encoders {
			twice := again(once)
			add(twice, one+" in "+two)
			for three, more := range encoders {
				add(more(twice), one+" in "+two+" in "+three)
			}
		}
	}
	return by
}

// unquoted is a JSON string's text without its quotes.
func unquoted(raw []byte, err error) string {
	if err != nil {
		panic(err)
	}
	return strings.TrimSuffix(strings.TrimPrefix(string(raw), `"`), `"`)
}

// byRune is s as an encoder that escapes `"` and `\` in two bytes, and each
// character more says in the hex of format, writes it.
func byRune(s, format string, more func(rune) bool) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case more(r):
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, format, u)
			}
		case r == '"', r == '\\':
			b.WriteByte('\\')
			fallthrough
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
