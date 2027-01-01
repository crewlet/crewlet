package mailtext

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"
)

// Link is an address in a text, on the web or of email, that a program may open for whoever
// clicks on it.
type Link struct {
	// From and To are where it stands in the text, in bytes.
	From, To int
	// Key is what two spellings of one address have in common: the host in lower case and in
	// ASCII, without a scheme or a www. before it, and what stands behind it letter for letter.
	Key string
}

// Links are the addresses in a text, in their order: whatever has a scheme before it, each name
// that ends as a host's does (publicsuffix.org), with its port, its path and the name before its
// @, and an email address WHATEVER IT ENDS IN, since programs make a link of that by its shape.
// Stops and brackets around one are the sentence's, as is a word that touches such a bracket, and
// one inside another is one of its own.
//
// Programs differ in what they make a link of, so this takes what any of them would: rather
// setup.sh, which is a file, than none in "evil.com's page". So a host counts wherever it ends,
// also in evil.com-x and before the :// of a scheme that nobody knows, and so does an IP
// address, as Android has it.
func Links(text string) []Link {
	var found []Link
	for at := 0; at < len(text); {
		n := runLength(text[at:])
		if n == 0 {
			_, n = utf8.DecodeRuneInString(text[at:])
		} else if run := text[at : at+n]; strings.ContainsAny(run, ":"+dots) {
			for _, l := range linksIn(run) {
				found = append(found, Link{at + l.From, at + l.To, l.Key})
			}
		}
		at += n
	}
	return found
}

// Unspaced is whether a sign belongs to a script that puts no space between two words. Thai is
// the first of them in Unicode.
func Unspaced(c rune) bool {
	return c >= 0x0e00 && unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// runLength is how much of a text may belong to one address: up to a sign that stands in none,
// or to where words without spaces between them touch a word in ASCII. Behind a scheme no sign
// ends it before its first word: a program goes on to the next blank there, and whatever it finds
// is a part of the host.
func runLength(text string) int {
	var before rune
	first := false // whether the address behind a scheme has not come to its first word
	for i, c := range text {
		first = c == ':' || first && c > ' ' && !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsSpace(c) && !strings.ContainsRune("\"<>`{}\x7f", c)
		if !first && (endsLink(c) || Unspaced(before) && isAlphanumeric(c) || isAlphanumeric(before) && Unspaced(c)) {
			return i
		}
		before = c
	}
	return len(text)
}

// endsLink is whether a sign stands in no address: those that RFC 3986 leaves out (section 2),
// and the quotes, brackets and stops of every other script, but for what is a dot in a name.
func endsLink(c rune) bool {
	return c <= ' ' || strings.ContainsRune("\"<>\\^`{|}\x7f", c) ||
		c >= utf8.RuneSelf && !unicode.IsLetter(c) && !unicode.IsMark(c) && !unicode.IsDigit(c) && !isWideDot(c)
}

const (
	// wideDots are the full stops of Chinese and Japanese, which are dots in the name of a
	// host (RFC 3490 section 3.1). A browser opens example.com for one with any of them.
	wideDots = "\u3002\uff0e\uff61"
	dots     = "." + wideDots
	// ends are signs that a name has in it, and not where it begins or ends.
	ends = dots + "-_"
)

func isWideDot(c rune) bool { return c >= utf8.RuneSelf && strings.ContainsRune(wideDots, c) }

// linksIn are the links in a run of signs that may all belong to one.
func linksIn(run string) []Link {
	var found []Link
	last := 0                  // how far the links before it went
	isLocal, until := false, 0 // whether the signs up to there are the name before an @
	for at := 0; at < len(run); {
		n := nameLength(run[at:])
		if n == 0 {
			_, n = utf8.DecodeRuneInString(run[at:])
			at += n
			continue
		}
		if at >= until {
			until = at + localLength(run[at:])
			isLocal = strings.HasPrefix(run[until:], "@") && isDomain(run[until+1:])
		}
		from := at + n - len(strings.TrimLeft(run[at:at+n], ends))
		name := strings.TrimRight(run[from:at+n], ends)
		at += n
		behind := run[from+len(name):]
		if part := cmp.Or(fourNumbers(name), knownScheme(name, behind)); part != "" { // whatever touches it
			from, name = from+len(name)-len(part), part
		}
		local := from // where the name before its @ begins
		if from > last && run[from-1] == '@' {
			local = last + len(strings.TrimRightFunc(run[last:from-1], isBeforeAt))
		}
		host := hostIn(name)
		if host == "" && local < from-1 {
			host = mailHostIn(name)
		}
		begin, to := from, from+len(host) // of the address, which stands behind the scheme
		switch scheme := schemeLength(name, behind); {
		case host == "" && scheme > 0:
			begin = from + len(name) + scheme
			to = begin + addressLength(run[begin:])
		case host == "" || isLocal:
			continue
		default:
			if local < from-1 { // of email
				from, begin = local, local
			}
			if host == name {
				to += pathLength(behind)
			}
		}
		address := withoutEnd(run[begin:to])
		if key := keyOf(address); key != "" {
			found = append(found, Link{from, begin + len(address), key})
		}
		at, last = to, to
	}
	return found
}

// schemeLength is how many signs stand between the name of a scheme and its address, or 0 where
// name is none. The slashes may be missing, too many or the wrong way round behind the schemes
// that every program knows, since a browser passes over them.
func schemeLength(name, behind string) int {
	rest, ok := strings.CutPrefix(behind, ":")
	if !ok || name == "" {
		return 0
	}
	slashes := len(rest) - len(strings.TrimLeft(rest, `/\`))
	if slashes < 2 && knownScheme(name, behind) == "" {
		return 0
	}
	return 1 + slashes
}

// knownScheme is the scheme that a name ends in, where it is one that every program knows.
func knownScheme(name, behind string) string {
	if !strings.HasPrefix(behind, ":") {
		return ""
	}
	name = name[len(strings.TrimRightFunc(name, isAlphanumeric)):]
	if slices.ContainsFunc([]string{"http", "https", "ftp", "mailto"}, func(s string) bool { return strings.EqualFold(s, name) }) {
		return name
	}
	return ""
}

// addressLength is how much of a run belongs to the address that begins it. Another one that
// begins in it ends it, and so do the words of a link in Markdown, as in [example.com/a](...),
// and behind the host a full stop of Chinese or Japanese, which is the sentence's there. So does
// a bracket behind the host that shuts and that the address did not open: in (example.com/a)에서
// it is the sentence's, with what touches it. Before an @ there may be one in a password.
func addressLength(run string) int {
	host := len(hostIn(run[:nameLength(run)]))
	begun, isNamed := false, host > 0 // whether its first word has come, and whether its host is over
	round, square := 0, 0             // how many brackets are open
	for i, c := range run {
		switch {
		case c == ':' && strings.HasPrefix(run[i:], "://"):
			return len(strings.TrimRightFunc(run[:i], isAlphanumeric))
		case c == ']' && strings.HasPrefix(run[i:], "]("), begun && i >= host && isWideDot(c):
			return i
		case isNamed && (c == ')' && round == 0 || c == ']' && square == 0):
			return i
		case c == '/' || c == '?' || c == '#':
			isNamed = true
		case c == '(':
			round++
		case c == '[':
			square++
		case c == ')':
			round = max(0, round-1)
		case c == ']':
			square = max(0, square-1)
		}
		begun = begun || unicode.IsLetter(c) || unicode.IsDigit(c)
	}
	return len(run)
}

// pathLength is how many signs a port and a path take that stand behind the name of a host. The
// name may have the dot at its end that it has in the DNS.
func pathLength(behind string) int {
	port := portLength(behind)
	if path := strings.TrimPrefix(behind[port:], "."); path != "" && strings.IndexByte("/?#", path[0]) >= 0 {
		return port + addressLength(behind[port:])
	}
	return port
}

// portLength is how many signs a port takes that stands behind the name of a host.
func portLength(behind string) int {
	if !strings.HasPrefix(behind, ":") {
		return 0
	}
	if port := len(behind) - len(strings.TrimLeft(behind[1:], "0123456789")); port > 1 {
		return port
	}
	return 0
}

// nameLength is how much of a run may be the name of a host, which has no two dots in a row and
// is no longer than a domain can be.
func nameLength(run string) int {
	dot := false
	for i, c := range run {
		isDot := c == '.' || isWideDot(c)
		if i >= maxDomain || isDot && dot || !isDot && c != '-' && c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsMark(c) {
			return i
		}
		dot = isDot
	}
	return len(run)
}

// localLength is how much of a run may be the name before an @, of the signs that programs look
// for there. An address in a text may have more of them ([isBeforeAt]), and so may a path.
func localLength(run string) int {
	for i, c := range run {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsMark(c) && !strings.ContainsRune("+%'"+ends, c) {
			return i
		}
	}
	return len(run)
}

// isDomain is whether a run begins with a name of two labels or more, as a domain of email is,
// of which the last is no number.
func isDomain(run string) bool {
	name := strings.TrimRight(run[:nameLength(run)], ends)
	dot := strings.LastIndexAny(name, dots)
	return dot > 0 && strings.IndexAny(name, ends) != 0 && strings.Trim(name[dot:], dots+"0123456789") != ""
}

// isBeforeAt is whether a sign may stand before the @ of an address, as it is written in a text.
func isBeforeAt(c rune) bool { return !endsLink(c) && (c == '.' || isAtom(c) || c >= utf8.RuneSelf) }

// hostIn is the longest beginning of a name that is the name of a host, or nothing: one with a
// dot in it, and an ending behind the last one that there is. What is behind that may be a word
// that touches it, as in evil.com-x and evil.com.Then. To some program a name that begins with
// www. is a host whatever its ending, and so are the four numbers of an IP address.
func hostIn(name string) string {
	if fourNumbers(name) == name {
		return name
	}
	for rest := name; ; {
		dot := strings.LastIndexAny(rest, dots)
		if dot < 1 {
			break
		}
		_, size := utf8.DecodeRuneInString(rest[dot:])
		label := rest[dot+size:]
		if !isEnding(label) {
			label = label[:wordLength(label)]
		}
		if isEnding(label) {
			return rest[:dot+size+len(label)]
		}
		rest = strings.TrimRight(rest[:dot], ends)
	}
	if dot := strings.IndexAny(name, dots); dot == len("www") && strings.EqualFold(name[:dot], "www") {
		return name
	}
	return ""
}

// mailHostIn is the longest beginning of a name behind an @ that is a domain of email, whatever its
// ending: without a word that touches it.
func mailHostIn(name string) string {
	if dot := strings.LastIndexAny(name, dots); dot >= 0 {
		_, size := utf8.DecodeRuneInString(name[dot:])
		name = name[:dot+size+wordLength(name[dot+size:])]
	}
	if !isDomain(name) {
		return ""
	}
	return name
}

// isEnding is whether a label is the last one of names that somebody can have.
func isEnding(label string) bool {
	_, known := publicsuffix.PublicSuffix(asciiHost(label))
	return known
}

// wordLength is how much of a label is its first word: up to a hyphen, or to where a word of
// another script touches one in ASCII, as where Korean says what is at evil.com.
func wordLength(label string) int {
	for i, c := range label {
		if c == '-' || c == '_' || c >= utf8.RuneSelf && i > 0 && label[i-1] < utf8.RuneSelf {
			return i
		}
	}
	return len(label)
}

// fourNumbers is the IP address that a name ends in, or nothing. Of five numbers no four are one.
func fourNumbers(name string) string {
	from := len(name)
	for groups := 1; ; groups++ {
		digits := from - len(strings.TrimRight(name[:from], "0123456789"))
		if digits == 0 || digits > 3 {
			return ""
		}
		from -= digits
		if groups == 4 {
			break
		}
		if from == 0 || name[from-1] != '.' {
			return ""
		}
		from--
	}
	before := strings.TrimRight(name[:from], dots)
	if from > 0 && (before == name[:from] || strings.TrimRight(before, "0123456789") != before) {
		return ""
	}
	return name[from:]
}

// asciiHost is a host as it is asked for. One that is longer than a name can be keeps its
// letters, since the time to encode one grows with the square of its length.
func asciiHost(name string) string {
	name = strings.ToLower(name)
	if len(name) > maxDomain || strings.IndexFunc(name, func(c rune) bool { return c >= utf8.RuneSelf }) < 0 {
		return name
	}
	name = strings.Map(func(c rune) rune {
		if isWideDot(c) {
			return '.'
		}
		return c
	}, name)
	ascii, _ := idna.Punycode.ToASCII(strings.ToLower(norm.NFKC.String(name)))
	return ascii
}

// keyOf is the [Link].Key of an address without its scheme.
func keyOf(address string) string {
	end := strings.IndexAny(address+"/", "/?#")
	host := strings.TrimSuffix(strings.TrimPrefix(asciiHost(address[:end]), "www."), ".")
	return host + strings.TrimRight(address[end:], "/")
}

// withoutEnd is an address without the stops behind it, which are the sentence's, and without
// a bracket there that it does not open. One that is nothing but signs of another script, as
// behind the scheme in "\u201chttps://\u201d", is none.
func withoutEnd(address string) string {
	round := strings.Count(address, ")") - strings.Count(address, "(")
	square := strings.Count(address, "]") - strings.Count(address, "[")
	for address != "" {
		c, size := utf8.DecodeLastRuneInString(address)
		switch {
		case c == ')' && round > 0:
			round--
		case c == ']' && square > 0:
			square--
		case !strings.ContainsRune(".,:;!?*_~'", c) && (c < utf8.RuneSelf || !endsLink(c)):
			return address
		}
		address = address[:len(address)-size]
	}
	return ""
}
