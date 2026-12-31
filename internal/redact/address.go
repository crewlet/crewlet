package redact

import (
	"regexp"
	"strings"
	"sync"
)

// AN ADDRESS NAMES ITS PASSWORD BY WHERE IT STANDS (`scheme://user:password@host`): between the
// `:` that ends its user ([addressUser]) and the last `@` before the address ends ([addressEnd]).
// Digits alone are one too: a port stands after the host, never before an `@`. Four things there
// are none ([addressPassword]): an image's tag, a driver's settings after a port, a variable's
// name, and what a password's key names.
//
// READ BEFORE THE PASSWORD'S RULE, which stays the last ([rules]): it reads on over what this one
// took ([valueStop]), and what it finds in an address is left to it.

// addressOpens is what an address's user, password and host stand after.
const addressOpens = "://"

// addressMarker is what an address's password reads as once it is redacted. A name of its own: the
// password's rule reads [passwordMarker] as a value it took itself, and decides by it.
const addressMarker = Marker + "url-password]"

// addressUser is what an address's user is written in: anything but a `:` and what ends the
// address. The `:` in a marker ends none, since a token can be the user, nor does the one in a place
// that a program fills in ([inPlace]). A user opens with no `[`, which a host written as a number
// of IPv6 does.
const (
	addressMarked = `(?-i:\[REDACTED:[a-z-]+\])`
	placeOpens    = `(?:\$[{(]|\{` + refScheme + `:)`
	addressPlace  = placeOpens + `[^\s/?#"'\x60@})]*[})]`
	addressUser   = `(?:(?:` + addressMarked + `|` + addressPlace + `|[^\s/?#"'\x60:\[])` +
		`(?:` + addressMarked + `|` + addressPlace + `|[^\s/?#"'\x60:])*)?`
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

// addressEnds reports whether c ends an address: what opens its path, its query or its fragment, or
// what ends the text it stands in ([addressCuts]).
func addressEnds(c byte) bool { return c == '/' || c == '?' || c == '#' || addressCuts(c) }

// addressCuts reports whether c, a quote or a blank, ends the text that an address stands in.
func addressCuts(c byte) bool { return c == '"' || c == '\'' || c == '`' || valueSpace(c) }

// addressEnd is where the address ends whose user begins at user and password at from, and path
// where the first sign that ends it stands ([addressEnds]).
//
// THAT SIGN IS THE PASSWORD'S OWN WHERE NO PORT AND NO HOST STAND BEFORE IT (`https://tom:ab/cd@h`):
// a password is to be written with it escaped (`%2F`), and a program that finds it as it is refuses
// the address and quotes it whole. So the address runs on, to a quote, a blank or the next `://`:
// every byte of a text is read for one address at most.
func addressEnd[T textual](text T, user, from int) (path, end int) {
	for end = from; end < len(text) && !addressEnds(text[end]) && escapedBreakAt(text, end) == 0; {
		end++
	}
	if path = end; addressPortAlone(text[from:end]) || tIndexByte(text[user:end], '@') >= 0 || tHasPrefix(text[end-1:], addressOpens) {
		return path, end
	}
	for end < len(text) && !addressCuts(text[end]) && escapedBreakAt(text, end) == 0 && !tHasPrefix(text[end:], addressOpens) {
		end++
	}
	return path, end
}

// addressPortAlone reports whether s stands for a port: digits, nothing, or what a sign opens that
// a program fills one in by (`$PORT`, `{port}`, `<port>`, `%d`).
func addressPortAlone[T textual](s T) bool {
	if len(s) > 0 && strings.IndexByte("${<%", s[0]) >= 0 {
		return true
	}
	return tIndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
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
			closes := placeEnd(text[:limit], user, j, addressEnds)
			if closes < 0 {
				return j + 1
			}
			j = closes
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
// rule hides what follows, so a second pass could not tell. One in the user names all this would, as
// does one past a place the user leaves open: its rule may have taken the end of it. One after a port
// ([addressPort]) stands in a driver's settings. ONE IN A PLACE IS A VARIABLE'S NAME, and the place
// the password (`${DB_PASSWORD:-x}`), where an `@` follows and no pass took a value in it.
func addressPassword[T textual](text T, i, from int) int {
	text, user := text[:min(len(text), i+MaxReach)], i+len(addressOpens)
	path, end := addressEnd(text, user, from)
	at := end - 1
	for at > from && (text[at] != '@' || tHasPrefix(text[at+1:], "sha256:")) {
		at-- // `docker://alpine:3.19@sha256:…` names an image by its tag and digest
	}
	at = max(at, from)
	k := passwordRule()
	var next int
	for j := keyedBeginsBefore(k, text, i, end); j >= 0; j = keyedBeginsBefore(k, text, next, end) {
		next = beyond(text, j)
		if !keyedMatchesAt(k, text, j) {
			continue
		}
		if j <= from {
			return from
		}
		if closes := placeEnd(text[:end], from, j, addressCuts); closes >= 0 && closes < at && !tContains(text[j:closes], passwordMarker) {
			next, path = closes, end // what follows is the password's, wherever its path begins
			continue
		}
		if addressPort(text[from:end], j-from) || addressVariables(text[from:j], true) || inPlace(text, user, from-1) ||
			j > path && tIndexByte(text[path:j], '@') < 0 {
			return from
		}
		return j
	}
	if addressPort(text[from:end], -1) || addressVariables(text[from:at], false) {
		return from
	}
	return at
}

// addressOpenAt is where the address begins that is still being read where text ends, so that what
// follows decides it, or -1: from its `://` on nothing has ended it, within [stageReach].
func addressOpenAt[T textual](text T) int {
	for user := len(text); user > max(0, len(text)-stageReach) && !addressCuts(text[user-1]); user-- {
		if text[user-1] != '/' || !tHasSuffix(text[:user], addressOpens) {
			continue
		}
		i := user - len(addressOpens)
		if from := addressKeyEnd(text, i); from >= 0 {
			if _, end := addressEnd(text, user, from); end < len(text) {
				return -1
			}
		} else if tContainsAny(text[user:], "/?#") {
			return -1
		}
		return i
	}
	return -1
}

// inPlace reports whether the `:` or the key at j, in an address read from from on, stands in a
// place that a program fills in: `${USER:-app}`, `$($env:USER)`, `{env:USER}`. The first sign that
// closes one does, whatever opens in it. A brace alone opens none, since a user can hold one.
func inPlace[T textual](text T, from, j int) bool {
	opens := j
	for opens > from && text[opens-1] != '}' && text[opens-1] != ')' && text[opens-1] != '@' {
		opens--
	}
	return tContainsAny(text[opens:j], "{(") && reMatch(placeOpening(), text[opens:j+1])
}

var placeOpening = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(placeOpens) })

// placeEnd is where the place that j stands in closes ([inPlace]) before an `@` or what ends does,
// or -1.
func placeEnd[T textual](text T, from, j int, ends func(byte) bool) int {
	if !inPlace(text, from, j) {
		return -1
	}
	for ; j < len(text) && text[j] != '@' && !ends(text[j]); j++ {
		if text[j] == '}' || text[j] == ')' {
			return j
		}
	}
	return -1
}

// addressPort reports whether s opens with a port, the sign that parts it from a connection's
// settings, and the name of one (`1433;user=sa`), or as much of a name as stands before key, a
// password's.
func addressPort[T textual](s T, key int) bool {
	n := 0
	for n < len(s) && '0' <= s[n] && s[n] <= '9' {
		n++
	}
	if n == 0 || n == len(s) || s[n] != ';' && s[n] != ',' {
		return false
	}
	name := n + 1
	for n = name; n < len(s) && (s[n] == '_' || isAlnum(rune(s[n]))); {
		n++
	}
	return name <= key && key <= n || n > name && n < len(s) && s[n] == '='
}

// addressVariables reports whether s is `${NAME}` alone, once or more: it says where the password
// is, as a configuration does (internal/envref), and holds none. One with a default holds that. With
// cut, whether s ends within the name of the last.
func addressVariables[T textual](s T, cut bool) bool {
	for i := 0; i < len(s); {
		n := 2
		if !tHasPrefix(s[i:], "${") {
			return false
		}
		for i+n < len(s) && (s[i+n] == '_' || isAlnum(rune(s[i+n])) && (n > 2 || s[i+n] > '9')) {
			n++
		}
		if i+n == len(s) {
			return cut
		}
		if n == 2 || s[i+n] != '}' {
			return false
		}
		i += n + 1
	}
	return !cut
}
