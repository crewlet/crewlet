package redact

import "sync"

// AN ADDRESS NAMES ITS PASSWORD BY WHERE IT STANDS (`scheme://user:password@host`): between the
// first `:` after its `://` and the last `@` before the address ends ([addressEnds]). Digits
// alone are one too: a port stands after the host, never before an `@`. Three things there are
// none ([addressPassword]): an image's tag, a variable's name, and what a password's key names.
//
// READ BEFORE THE PASSWORD'S RULE, which stays the last ([rules]): it reads on over what this one
// took ([valueStop]), and what it finds in an address is left to it.

// addressOpens is what an address's user, password and host stand after.
const addressOpens = "://"

// addressMarker is what an address's password reads as once it is redacted. A name of its own: the
// password's rule reads [passwordMarker] as a value it took itself, and decides by it.
const addressMarker = Marker + "url-password]"

// addressUser is what an address's user is written in: anything but a `:` and what ends the
// address, a marker read as one, since a token can be the user, and its `:` ends none. A user
// opens with no `[`, which a host written as a number of IPv6 does.
const (
	addressMarked = `(?-i:\[REDACTED:[a-z-]+\])`
	addressUser   = `(?:(?:` + addressMarked + `|[^\s/?#"'\x60:\[])(?:` + addressMarked + `|[^\s/?#"'\x60:])*)?`
)

// addressRule finds what names an address's password: its `://`, the user, which may be empty,
// and the `:` after it. IT REFUSES ONE THAT NO PASSWORD FOLLOWS, which no regular expression says:
// `http://host:8080/` names a port.
var addressRule = sync.OnceValue(func() *keyed {
	k := keyedOn([]string{addressOpens}, addressUser+`:`)
	k.end = &endFunc{addressKeyEnd[string], addressKeyEnd[[]byte]}
	k.refuses = &refusesFunc{addressNamesNone[string], addressNamesNone[[]byte]}
	return k
})

// addressEnds reports whether c ends an address: what opens its path, its query or its fragment,
// a quote, or a blank. A password that holds one is written with it escaped (`%2F`). A `://` holds
// one, so every byte of a text is read for one address at most.
func addressEnds(c byte) bool {
	switch c {
	case '/', '?', '#', '"', '\'', '`':
		return true
	}
	return valueSpace(c)
}

// addressKeyEnd is where [addressRule]'s match at i ends, past the `:` after the user, or -1. An
// address is read [MaxReach] from where it begins, as though the text ended there.
func addressKeyEnd[T textual](text T, i int) int {
	if !tHasPrefix(text[i:], addressOpens) {
		return -1
	}
	user, limit := i+len(addressOpens), min(len(text), i+MaxReach)
	for j := user; j < limit; j++ {
		switch c := text[j]; {
		case c == ':':
			return j + 1
		case c == '[':
			if n := writtenMarkerLen(text[j:limit]); n > 0 {
				j += n - 1
			} else if j == user {
				return -1
			}
		case addressEnds(c):
			return -1
		}
	}
	return -1
}

// addressNamesNone reports whether the address at i has no password ([addressRule]).
func addressNamesNone[T textual](text T, i int) bool {
	from := addressKeyEnd(text, i)
	return from < 0 || addressPassword(text, i, from) <= from
}

// addressValue is the password that the match of [addressRule] from start to end names, or end
// twice where only markers stand there: a pass took it.
func addressValue[T textual](text T, start, end int, _ [][2]int) (int, int) {
	to := addressPassword(text, start, end)
	for i := end; i < to; {
		n := writtenMarkerLen(text[i:to])
		if n == 0 {
			return end, to
		}
		i += n
	}
	return end, end
}

// addressPassword is where the password ends that begins at from in the address at i, or from
// where none does.
//
// AN ESCAPED LINE BREAK ENDS THE ADDRESS AS A REAL ONE DOES: taken into a marker, it would join two
// lines of a string, and a second pass would read a password's key across lines the first read
// apart ([rule.next]). A PASSWORD'S KEY IN THE ADDRESS ENDS IT, with an `@` after it or none: its
// rule hides what follows, so a second pass could not tell. A key in the user names all this would,
// and one after a port ([addressPort]) stands in a driver's settings.
func addressPassword[T textual](text T, i, from int) int {
	at, end, limit := from, from, min(len(text), i+MaxReach)
	for ; end < limit && !addressEnds(text[end]) && escapedBreakAt(text, end) == 0; end++ {
		if text[end] == '@' {
			at = end
		}
	}
	k := passwordRule()
	for j := keyedBeginsBefore(k, text, i, end); j >= 0; j = keyedBeginsBefore(k, text, beyond(text, j), end) {
		if !keyedMatchesAt(k, text[:limit], j) {
			continue
		}
		if j <= from || addressPort(text[from:j]) {
			return from
		}
		return j
	}
	if at == from || tHasPrefix(text[at+1:], "sha256:") || addressVariables(text[from:at]) {
		// `docker://alpine:3.19@sha256:…` names an image by its tag and digest.
		return from
	}
	return at
}

// addressOpenAt is where the address begins that is still being read where text ends, so that what
// follows decides it, or -1: from its `://` on nothing has ended it, within [stageReach].
func addressOpenAt[T textual](text T) int {
	for i := len(text); i > max(0, len(text)-stageReach); i-- {
		if c := text[i-1]; addressEnds(c) {
			if c == '/' && tHasSuffix(text[:i], addressOpens) {
				return i - len(addressOpens)
			}
			return -1
		}
	}
	return -1
}

// addressPort reports whether s opens with a port and the sign that parts it from a connection's
// settings (`sqlserver://host:1433;user=sa;password=P@ss`).
func addressPort[T textual](s T) bool {
	n := 0
	for n < len(s) && '0' <= s[n] && s[n] <= '9' {
		n++
	}
	return n > 0 && n < len(s) && (s[n] == ';' || s[n] == ',')
}

// addressVariables reports whether s is `${NAME}` alone, once or more: it says where the password
// is, as a configuration does (internal/envref), and holds none. One with a default holds that.
func addressVariables[T textual](s T) bool {
	for i := 0; i < len(s); {
		n := 2
		if !tHasPrefix(s[i:], "${") {
			return false
		}
		for i+n < len(s) && (s[i+n] == '_' || isAlnum(rune(s[i+n])) && (n > 2 || s[i+n] > '9')) {
			n++
		}
		if n == 2 || i+n == len(s) || s[i+n] != '}' {
			return false
		}
		i += n + 1
	}
	return true
}
