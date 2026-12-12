package notify

import (
	"regexp"
	"strings"
)

// A backend that REWRITES a mention into markup before delivery (Slack turns
// every one into `<@U123>` / `<!channel>`) declares a [MarkupGrammar]: its
// matching is data-driven, so a third-party app's package declares its
// constants rather than writing a matcher. A backend whose names are seat
// handles reads them out of the text with [Mentions].

// MarkupGrammar matches a backend that rewrites mentions into structured
// tokens before delivery.
//
// Matching is a pair of patterns over that markup rather than a search for a
// literal name, which is what makes it exact: the backend has already
// resolved who was meant, so there is no ambiguity left to guess at.
type MarkupGrammar struct {
	// Name is the backend namespace follows are stored under.
	Name string

	// User captures the mentioned identity in its first submatch, so a
	// mention of somebody else cannot be mistaken for one of this seat.
	User *regexp.Regexp

	// Collective matches an everyone-in-the-room address.
	Collective *regexp.Regexp
}

// Backend implements [MentionGrammar].
func (g MarkupGrammar) Backend() string { return g.Name }

// Detect implements [MentionGrammar].
//
// A DIRECT MENTION OUTRANKS A COLLECTIVE ADDRESS: being
// named personally is a stronger signal than being in the room when somebody
// shouted, and the reason is what an operator reads to understand why a seat
// answered.
func (g MarkupGrammar) Detect(text, selfIdentity string) (FollowReason, bool) {
	if selfIdentity != "" && g.User != nil {
		for _, m := range g.User.FindAllStringSubmatch(text, -1) {
			if len(m) > 1 && m[1] == selfIdentity {
				return FollowMention, true
			}
		}
	}
	if g.Collective != nil && g.Collective.MatchString(text) {
		return FollowCollective, true
	}
	return "", false
}

// Mentions are the names an `@` addresses in a body, lowercased,
// deduplicated, in the order they appear.
//
// THE SPINE'S OWN GRAMMAR, for backends whose names are seat handles, so
// Worklet and Doclet read a mention as chat does. A vendor with its own
// username rule brings its own ([gitlab.Mentions], [github.Mentions]); an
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

// isNameByte reports whether b may appear in a chat username.
//
// ASCII only, and that is the backends' own rule rather than a shortcut:
// Slack ids and chat usernames are both drawn from this set, so a
// multi-byte rune can only ever END a token — which the loop handles by
// treating it as a non-name byte.
func isNameByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_', b == '.', b == '-':
		return true
	}
	return false
}
