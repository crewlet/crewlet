package mailtext

import (
	"net/netip"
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

// Links are the addresses in a text, in their order: whatever has a scheme before it, and each
// name that ends as a host's does (publicsuffix.org), with its port, its path and the name
// before its @. Stops and brackets around one are the sentence's, and one inside another is
// one of its own.
//
// Programs differ in what they make a link of, so this takes what any of them would: rather
// setup.sh, which is a file, than none in "evil.com's page". So a host counts wherever it ends,
// also in evil.com-x and before the :// of a scheme that nobody knows, as Android has it.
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
// or to where words without spaces between them touch a word in ASCII.
func runLength(text string) int {
	var before rune
	for i, c := range text {
		if endsLink(c) || Unspaced(before) && isAlphanumeric(c) || isAlphanumeric(before) && Unspaced(c) {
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
			isLocal = strings.HasPrefix(run[until:], "@") && hasDot(run[until+1:])
		}
		from := at + n - len(strings.TrimLeft(run[at:at+n], ends))
		name := strings.TrimRight(run[from:at+n], ends)
		at += n
		host, behind := hostIn(name), run[from+len(name):]
		if host == "" && isServer(name, behind) {
			host = name
		}
		begin, to := from, from+len(host) // of the address, which stands behind the scheme
		switch scheme := schemeLength(name, behind); {
		case host == "" && scheme > 0:
			begin = from + len(name) + scheme
			to = begin + addressLength(run[begin:])
		case host == "" || isLocal:
			continue
		default:
			if from > last && run[from-1] == '@' { // of email, with the name before it
				if local := last + len(strings.TrimRightFunc(run[last:from-1], isBeforeAt)); local < from-1 {
					from, begin = local, local
				}
			}
			if host == name {
				to += pathLength(behind)
			}
		}
		address := withoutEnd(run[begin:to])
		if begin > from && begin < from+len(name+"://") && !strings.ContainsAny(address, inAddress) {
			continue
		}
		if key := keyOf(address); key != "" {
			found = append(found, Link{from, begin + len(address), key})
		}
		at, last = to, to
	}
	return found
}

// inAddress are the signs of which one stands in every address, but not in "http:80".
const inAddress = "/?#@" + dots

// schemeLength is how many signs stand between the name of a scheme and its address, or 0 where
// name is none. The slashes may be missing or too many behind the schemes that every program
// knows, since a browser passes over them. Without them the address has to look like one.
func schemeLength(name, behind string) int {
	rest, ok := strings.CutPrefix(behind, ":")
	if !ok || name == "" {
		return 0
	}
	slashes := len(rest) - len(strings.TrimLeft(rest, "/"))
	known := slices.ContainsFunc([]string{"http", "https", "ftp", "mailto"}, func(s string) bool { return strings.EqualFold(s, name) })
	if slashes < 2 && (!known || !strings.ContainsAny(rest[:min(len(rest), maxDomain+1)], inAddress)) {
		return 0
	}
	return 1 + slashes
}

// addressLength is how much of a run belongs to the address that begins it. Another one that
// begins in it ends it, and so do the words of a link in Markdown, as in [example.com/a](...),
// and behind the host a full stop of Chinese or Japanese, which is the sentence's there.
func addressLength(run string) int {
	host := len(hostIn(run[:nameLength(run)]))
	for i, c := range run {
		switch {
		case c == ':' && strings.HasPrefix(run[i:], "://"):
			return len(strings.TrimRightFunc(run[:i], isAlphanumeric))
		case c == ']' && strings.HasPrefix(run[i:], "]("), i >= host && isWideDot(c):
			return i
		}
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

// hasDot is whether a run begins with a name that has a dot in it, as a domain of email does.
func hasDot(run string) bool {
	return strings.ContainsAny(strings.Trim(run[:nameLength(run)], ends), dots)
}

// isBeforeAt is whether a sign may stand before the @ of an address, as it is written in a text.
func isBeforeAt(c rune) bool { return c == '.' || isAtom(c) || c >= utf8.RuneSelf }

// hostIn is the longest beginning of a name that is the name of a host, or nothing: one with a
// dot in it, and an ending behind the last one that there is. What is behind that may be a word
// that touches it, as in evil.com-x and evil.com.Then. A name that begins with www. is a host to
// many a program, whatever its ending.
func hostIn(name string) string {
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
	if dot := strings.IndexAny(name, dots); dot == len("www") && strings.EqualFold(name[:dot], "www") && strings.TrimRight(name, "0123456789") == name {
		return name
	}
	return ""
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

// isServer is whether a name is an IP address with a path behind it, which Android opens
// without a scheme too. One without a path is a number to a reader, or the version of
// something, and 10.0.0.0/8 is a network.
func isServer(name, behind string) bool {
	path := behind[portLength(behind):]
	if ip, err := netip.ParseAddr(name); err != nil || !ip.Is4() || path == "" || strings.IndexByte("/?#", path[0]) < 0 {
		return false
	}
	path = withoutEnd(path[:addressLength(path)])
	return len(path) > len("/32") || strings.Trim(path, "/0123456789") != ""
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
// a bracket there that it does not open.
func withoutEnd(address string) string {
	round := strings.Count(address, ")") - strings.Count(address, "(")
	square := strings.Count(address, "]") - strings.Count(address, "[")
	for ; address != ""; address = address[:len(address)-1] {
		switch c := address[len(address)-1]; {
		case c == ')' && round > 0:
			round--
		case c == ']' && square > 0:
			square--
		case strings.IndexByte(".,:;!?*_~'", c) < 0:
			return address
		}
	}
	return ""
}
