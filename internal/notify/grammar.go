package notify

import "strings"

// Mentions are the names an `@` addresses in a body, lowercased,
// deduplicated, in the order they appear.
//
// THE SPINE'S OWN GRAMMAR, for backends whose names are seat handles, so
// Worklet and Doclet read a mention as chat does. A vendor with its own
// username rule brings its own (a module's `webhook`); an
// engine-hosted backend must not, or one surface would wake a seat another
// does not. DELIBERATELY PERMISSIVE (`@here`, a handle nobody has): the
// caller intersects with routable seats, so filtering here would need the
// company. Trailing `.`/`-` is trimmed ("thanks @agent-swe."); a handle cannot
// end in either ([org.ValidHandle]).
func Mentions(text string) []string {
	var (
		out  []string
		seen = map[string]bool{}
	)
	for token := range mentionTokens(text) {
		name := strings.TrimRight(token, ".-")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// mentionTokens yields the lowercased name after each `@` that begins a
// mention.
//
// A token is the maximal run of name characters, so a mention is compared
// WHOLE. Matching a prefix instead is how `@ana` fires on `@anabel` — and on
// a backend where a seat is addressed by handle, that is one seat reading
// another's mail.
//
// A SCAN, NOT A REGULAR EXPRESSION: the `@` must not follow a word character
// or another `@` (`email@example.com` and `@@all` are not mentions), which
// needs the lookbehind RE2 lacks; a regex without it encodes the rule in
// alternations that are unreadable and subtly wrong.
func mentionTokens(text string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for i := 0; i < len(text); i++ {
			if text[i] != '@' {
				continue
			}
			// The `@` must start a mention: a word character before
			// it means an address or an identifier, and another `@`
			// means the first one already consumed the mention.
			if i > 0 && (isNameByte(text[i-1]) || text[i-1] == '@') {
				continue
			}
			j := i + 1
			for j < len(text) && isNameByte(text[j]) {
				j++
			}
			if j == i+1 {
				continue // a bare `@`
			}
			if !yield(strings.ToLower(text[i+1 : j])) {
				return
			}
			i = j - 1
		}
	}
}

// isNameByte reports whether b may appear in a name an `@` addresses.
//
// ASCII only, as a seat's handle is ([org.ValidHandle]), so a multi-byte rune can
// only ever END a token — which the loop handles by treating it as a non-name
// byte.
func isNameByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_', b == '.', b == '-':
		return true
	}
	return false
}
