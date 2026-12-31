package mailread

import (
	"cmp"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/unseen"
)

// maxHost is how long the name of a host may be (RFC 1035, section 2.3.4). A longer one
// names none, and working out how it is written takes time that grows with its square.
const maxHost = 253

// target is where a link leads.
type target struct {
	address string // empty where it leads nowhere, or to another place in the page
	host    string // in ASCII, or empty where there is none
}

// origin is what the links of a page may leave out: the parts of the address in its <base>
// element, or nothing where it has none.
type origin struct {
	scheme string
	start  string // the address to the end of its host and port
	host   string
	path   string // these two at most as long as an address may be in the copy
	query  string
}

// originOf reads the address of a <base> element. One without a host is none: a message has
// no address of its own that would complete it.
func originOf(link string) origin {
	t := targetOf(origin{}, link)
	scheme, rest, ok := strings.Cut(t.address, "://")
	if !ok || t.host == "" {
		return origin{}
	}
	end := strings.IndexAny(rest+"/", `/\?#`)
	o := origin{scheme: scheme, start: scheme + "://" + rest[:end], host: t.host}
	rest, _, _ = strings.Cut(textcut.Bytes(rest[end:], maxLink), "#")
	path, query, asked := strings.Cut(rest, "?")
	if o.path = cmp.Or(path, "/"); asked {
		o.query = "?" + query
	}
	return o
}

// targetOf reads the address of a link as a browser does, which forgives much (the URL
// standard, section 4.4): \ for /, slashes that are missing or too many, line ends in the
// middle. What stands before an @ in it is not a host, whatever it looks like. What it
// leaves out is taken from base.
func targetOf(base origin, link string) target {
	link = strings.TrimFunc(link, func(c rune) bool { return c <= ' ' })
	link = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(link)
	scheme, rest, ok := cutScheme(link)
	if !ok {
		scheme, rest = cmp.Or(base.scheme, "https"), link
	}
	switch scheme {
	case "ftp", "http", "https", "ws", "wss":
	case "mailto":
		to, _, _ := strings.Cut(unescaped(rest), "?")
		return target{link, hostOf(to[strings.LastIndexByte(to, '@')+1:])}
	case "blob", "data", "javascript", "vbscript": // it holds what it opens
		return target{address: cut(link, maxExample)}
	default:
		return target{address: link}
	}
	// Two slashes begin a host. Without them it is a path, also behind the scheme that the
	// page has itself: https:example.com there is a file, and not a host.
	if (!ok || scheme == base.scheme) && (len(rest) < 2 || strings.Trim(rest[:2], `/\`) != "") {
		switch {
		case base.host != "":
			return target{base.start + base.join(rest), base.host}
		case rest == "" || rest[0] == '#':
			return target{}
		}
		return target{address: link}
	}
	rest = strings.TrimLeft(rest, `/\`)
	end := strings.IndexAny(rest+"/", `/\?#`)
	host, port := rest[:end], ""
	host = host[strings.LastIndexByte(host, '@')+1:]
	if at := strings.LastIndexByte(host, ':'); at >= 0 && strings.Trim(host[at+1:], "0123456789") == "" {
		host, port = host[:at], host[at:]
	}
	name := hostOf(host)
	return target{scheme + "://" + cmp.Or(name, host) + port + rest[end:], name}
}

// join is what stands behind the host in the address of a link that names none.
func (o *origin) join(link string) string {
	end := strings.IndexAny(link+"?", "?#")
	path, rest := link[:end], link[end:]
	switch {
	case path == "" && strings.HasPrefix(rest, "?"):
		return o.path + rest
	case path == "":
		return o.path + o.query + rest
	case path[0] != '/' && path[0] != '\\':
		path = o.path[:strings.LastIndexAny(o.path, `/\`)+1] + path
	}
	var parts []string
	last := ""
	for part := range strings.SplitSeq(strings.ReplaceAll(path, `\`, "/"), "/") {
		switch last = strings.ReplaceAll(strings.ToLower(part), "%2e", "."); last {
		case ".":
		case "..":
			parts = parts[:max(1, len(parts)-1)]
		default:
			parts = append(parts, part)
		}
	}
	if last == "." || last == ".." {
		parts = append(parts, "")
	}
	return strings.Join(parts, "/") + rest
}

// cutScheme cuts an address behind its scheme, which is returned in lower case.
func cutScheme(link string) (scheme, rest string, ok bool) {
	scheme, rest, ok = strings.Cut(link, ":")
	scheme = strings.ToLower(scheme)
	return scheme, rest, ok && scheme != "" && 'a' <= scheme[0] && scheme[0] <= 'z' &&
		strings.Trim(scheme, "abcdefghijklmnopqrstuvwxyz0123456789+-.") == ""
}

// hostOf is the name of a host as it is asked for, in ASCII and in lower case, or nothing
// where it is longer than any.
func hostOf(name string) string {
	name = strings.TrimSuffix(strings.ToLower(strings.ToValidUTF8(unescaped(name), "\ufffd")), ".")
	if len(name) > maxHost {
		return ""
	}
	if plainASCII(name) {
		return name
	}
	if ascii, err := idna.Lookup.ToASCII(name); err == nil {
		return ascii
	}
	ascii, _ := idna.Punycode.ToASCII(name)
	return ascii
}

// site is the part of a host that one owner has: example.com of www.example.com, and all of
// an IP address.
func site(host string) string {
	if own, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil && strings.Trim(host, "0123456789.") != "" {
		return own
	}
	return host
}

// hostNamed is the host that a word names, or nothing. Among other words one such as
// setup.sh is the name of a file, and one such as here.It the end of a sentence without a
// blank behind it. The only word of a link names a host with either.
func hostNamed(word string, only bool) string {
	word = strings.ReplaceAll(norm.NFKC.String(textcut.Bytes(word, maxLink)), "\u3002", ".")
	word = strings.TrimFunc(word, func(c rune) bool { return unicode.IsPunct(c) || unicode.IsSymbol(c) })
	low := strings.ToLower(word)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return targetOf(origin{}, word).host
	}
	name := word[strings.LastIndexByte(word, '@')+1:]
	name = name[:strings.IndexAny(name+"/", "/?#:")]
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 || strings.Contains(name, "..") || strings.ContainsFunc(name, func(c rune) bool {
		return c != '.' && c != '-' && !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsMark(c)
	}) {
		return ""
	}
	end := strings.ToLower(name[dot+1:])
	if !only && !strings.HasPrefix(low, "www.") && (end != name[dot+1:] && name != strings.ToUpper(name) || isFileToo(end)) {
		return ""
	}
	host := hostOf(name)
	suffix, known := publicsuffix.PublicSuffix(host)
	if !known && !strings.Contains(suffix, ".") || suffix == host {
		return ""
	}
	return host
}

// isFileToo is whether a file's name can end as a host's does.
func isFileToo(end string) bool {
	switch end {
	case "cc", "md", "mov", "pl", "ps", "py", "rs", "sh", "zip":
		return true
	}
	return false
}

// alphabets are those with letters that look like ones of another. No word is written in
// two of them.
var alphabets = []*unicode.RangeTable{
	unicode.Latin, unicode.Cyrillic, unicode.Greek, unicode.Armenian, unicode.Cherokee, unicode.Coptic, unicode.Georgian,
	unicode.Hebrew, unicode.Arabic,
}

// isMixed is whether one of the words between the dots of a host has letters of two
// alphabets.
func isMixed(host string) bool {
	for word := range strings.SplitSeq(host, ".") {
		var found *unicode.RangeTable
		for _, c := range word {
			for _, table := range alphabets {
				if !unicode.Is(table, c) {
					continue
				}
				if found != nil && found != table {
					return true
				}
				found = table
			}
		}
	}
	return false
}

// checkHosts counts the hosts with letters of several alphabets in a text that is seen.
func (s *sheet) checkHosts(text string) {
	if plainASCII(text) || !strings.Contains(text, ".") {
		return
	}
	for word := range strings.FieldsSeq(text) {
		if !plainASCII(word) && isMixed(word) {
			if hostNamed(word, false) != "" {
				s.r.sign(SignMixedLetters, 1, s.r.name(word, maxExample))
			}
		}
	}
}

// link is where a start tag leads. All of it is worked out once: the parser may open one
// element anew in every paragraph.
type link struct {
	place int    // of its address in those of the message, or -1 where it leads nowhere
	bare  string // the address as it is compared with the words of the link
	read  string // and as a person reads it, with the name of a file that it leads to
	host  string
	site  string // the part of the host that one owner has
	mixed string // the host, where it has letters of several alphabets
}

// linkOf is where the address in an attribute of e leads.
func (w *walk) linkOf(e *start, attribute string) *link {
	if e.leads == nil {
		address, _ := e.get(attribute)
		e.leads = w.r.linkTo(targetOf(w.page.base, address))
	}
	return e.leads
}

// linkTo notes where a link of the message leads.
func (r *reader) linkTo(to target) *link {
	l := &link{place: -1, host: to.host, site: site(to.host)}
	if to.address == "" {
		return l
	}
	// Of both a letter more is kept than is used, by which it shows that something is
	// missing: of the words of a link a line's length, and in the copy an address of maxLink.
	const most = maxLink + utf8.UTFMax
	address := strings.Clone(textcut.Bytes(asked(textcut.Bytes(to.address, most)), most))
	l.bare = strings.Clone(textcut.Bytes(bare(address), maxLine+utf8.UTFMax))
	if l.read = l.bare; strings.Contains(l.bare, "%") {
		l.read, _ = cleaned(unescaped(l.bare))
	}
	if name, err := idna.Punycode.ToUnicode(l.host); err == nil && isMixed(name) {
		l.mixed = r.name(name, maxExample)
	}
	var known bool
	if l.place, known = r.places[address]; !known {
		l.place = len(r.addresses)
		r.places[address] = l.place
		r.addresses = append(r.addresses, address)
	}
	return l
}

// leads writes where a link leads, behind the words of it that are seen. line is how many
// lines there were before them.
func (s *sheet) leads(to *link, words string, line int) {
	mark := s.linkMark(to, words)
	if mark == "" {
		return
	}
	if len(s.now) == 0 && len(s.lines) > line { // its words were a paragraph
		s.lines[len(s.lines)-1].text += " " + mark
		return
	}
	s.blank = true
	s.put(mark)
	s.blank = false
}

// linkMark is the remark about a link with these words, or nothing where it leads nowhere or
// its words are its address. What is odd about it is counted.
func (s *sheet) linkMark(to *link, words string) string {
	if to.place < 0 {
		return ""
	}
	if to.mixed != "" {
		s.r.sign(SignMixedLetters, 1, to.mixed)
	}
	all := strings.Fields(words)
	for _, word := range all {
		named := hostNamed(word, false)
		if named == "" && len(all) == 1 && !strings.Contains(to.read, word) { // or it is a file there
			named = hostNamed(word, true)
		}
		if named != "" && to.host != "" && site(named) != to.site {
			s.r.sign(SignLinkElsewhere, 1, s.r.name(named+" opens "+to.host, maxExample))
			break
		}
	}
	if bare(strings.Join(all, "")) == to.bare {
		return ""
	}
	return linkMark + strconv.Itoa(to.place) + markShut
}

// asked is an address as it stands in the copy. A sign that [cleaned] may take out, or shows as
// another one, is written there as a browser asks for it (the URL standard, section 1.3), or the
// copy would name an address that the link does not open.
func asked(address string) string {
	if plainASCII(address) {
		return strings.ReplaceAll(address, " ", "%20")
	}
	var b strings.Builder
	for _, c := range address {
		if c != ' ' && unicode.IsPrint(c) && c != '\u2800' && !unseen.Is(c) && mailtext.Unmarked(c) == c {
			b.WriteRune(c)
		} else {
			b.WriteString(url.PathEscape(string(c)))
		}
	}
	return b.String()
}

// bare is an address without what does not change where it leads: how it begins, the case
// of its host, and a slash at its end. The case of what stands behind the host does.
func bare(address string) string {
	for _, scheme := range []string{"https://", "http://", "mailto:"} {
		if len(address) >= len(scheme) && strings.EqualFold(address[:len(scheme)], scheme) {
			address = address[len(scheme):]
			break
		}
	}
	host := strings.IndexAny(address+"/", "/?#")
	return strings.TrimSuffix(strings.ToLower(address[:host])+address[host:], "/")
}
