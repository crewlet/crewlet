package advisor

import (
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/config"
)

// WHAT LEADS SOMEWHERE IS KNOWN BY WHAT ELSE IT CANNOT BE, never by what a host looks like:
// one can be written in any script, with any of several dots, and end in most of the words a
// sentence holds. So a name with a dot in it is an address, unless the engine's own words say
// it, or it is a setting, a file, a version or an abbreviation; and what stands behind a slash
// is one whoever's name stands before it, since that is where anybody can put a page.

// asRead is text as whoever follows an address in it reads it: each letter, digit, dot, slash
// and hyphen as the plain one, however it was written, a dot in brackets as the dot it stands
// for, and dots in a row, which no name has, as the space they leave.
func asRead(text string) string {
	plain := plainMarks.Replace(strings.Map(asSeen, norm.NFKC.String(text)))
	return strings.ReplaceAll(dotInBrackets().ReplaceAllString(plain, "."), "..", " ")
}

// asSeen is r as it is read: a digit of any script as the plain one, and as none a mark that
// shows nothing, or only frames what stands before it. Each script's digits stand in a row,
// a zero first.
func asSeen(r rune) rune {
	if unicode.In(r, unicode.Cf, unicode.Me, unicode.Variation_Selector) {
		return -1
	}
	if r <= unicode.MaxASCII || !unicode.IsDigit(r) {
		return r
	}
	first := r
	for unicode.IsDigit(first - 1) {
		first--
	}
	return '0' + (r-first)%10
}

// plainMarks are the dots, slashes and hyphens a browser or a person reads as plain ones that
// NFKC leaves alone.
var plainMarks = strings.NewReplacer("。", ".", "·", ".", "‧", ".", "∙", ".", "⋅", ".", "•", ".", "۔", ".", "ꓸ", ".",
	"⁄", "/", "∕", "/", `\`, "/", "‐", "-")

// dotInBrackets is a dot as a name is written to be read and not followed: evil(.)example,
// evil (dot) example. Compiled at first use, as [recordShaped] is, and so is every other here.
var dotInBrackets = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)\s*[(\[{<]\s*(?:\.|dot)\s*[)\]}>]\s*`)
})

// parting are the marks that part two names with no space between them. None stands in a
// host's name or before its path.
const parting = ",;=()[]{}<>|+&!*~^$`\"'“”„‘’‚«»‹›—–"

// pieces is what stands between text's spaces and parting marks.
func pieces(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(parting, r) })
}

// behind are the marks that end a host's name with more of the address after them.
const behind = "/:?#%"

// unmarked is piece without the marks a sentence puts around it, or the IPv6 address it is,
// some of whose own marks those are. A slash at its end is a path's.
func unmarked(piece string) (name, ip string) {
	host, _, _ := strings.Cut(piece, "/")
	for _, each := range []string{host, strings.TrimRight(host, "."), strings.TrimRight(host, ".:")} {
		if addr, err := netip.ParseAddr(each); err == nil && addr.Is6() {
			return "", each
		}
	}
	return strings.TrimRightFunc(strings.TrimLeftFunc(piece, unicode.IsPunct),
		func(r rune) bool { return r != '/' && unicode.IsPunct(r) }), ""
}

// vouch lets text name again every address, file and other dotted name that words of the
// engine's own say: whole, and each host or file of a path by itself. So it does what they
// hold as a telephone number is written, a server's name of its address (ip-172-31-45-210).
func (s *Shown) vouch(words string) {
	words = asRead(words)
	for _, run := range groupShaped().FindAllString(words, -1) {
		if digitsIn(run) >= minDialled {
			s.names[run] = true
		}
	}
	for _, piece := range pieces(words) {
		name, ip := unmarked(piece)
		if ip != "" {
			s.names[strings.ToLower(ip)] = true
			continue
		}
		if _, address, link := strings.Cut(name, "://"); link {
			name = address
		}
		if !strings.ContainsAny(name, ".:") {
			continue
		}
		name = strings.ToLower(name)
		s.names[name] = true
		for _, part := range strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune(behind, r) }) {
			if strings.Contains(part, ".") {
				s.names[part] = true
			}
		}
	}
}

// address is the first thing in text, as [asRead] reads it, that leads somewhere: a link, a
// mail address or a login, an IP address, or a host with what is behind it; "" where nothing
// does. A day is none, and a name with a day in it is asked about as any other.
func (s *Shown) address(text string) string {
	for _, piece := range pieces(text) {
		name, ip := unmarked(piece)
		switch {
		case strings.Contains(piece, "@") || strings.Contains(piece, "://") || escaped().MatchString(piece):
			return piece
		case ip != "":
			if !s.names[strings.ToLower(ip)] {
				return ip
			}
		case name != "" && instantShaped().FindString(name) == name:
		case !s.names[strings.ToLower(name)] && s.leads(name):
			return name
		}
	}
	return ""
}

// escaped is a mark as a link hides it, and portBehind a port with nothing or a path behind
// it.
var (
	escaped    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`%[0-9A-Fa-f]{2}`) })
	portBehind = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^:\d{1,5}(?:/|$)`) })
)

// leads reports whether name leads somewhere, by any part of it.
func (s *Shown) leads(name string) bool {
	for {
		end := strings.IndexAny(name, behind)
		if end < 0 {
			return s.host(strings.TrimFunc(name, unicode.IsPunct), "")
		}
		if s.host(strings.TrimFunc(name[:end], unicode.IsPunct), name[end:]) {
			return true
		}
		name = name[end+1:]
	}
}

// host reports whether part, a name with more of its address right behind it, is a host's. An
// address in numbers that the engine's own words have is a server's, and so is what is behind
// it: it is nobody's name.
func (s *Shown) host(part, more string) bool {
	lower := strings.ToLower(part)
	labels, port := strings.Split(lower, "."), portBehind().MatchString(more)
	last := labels[len(labels)-1]
	switch vouched := s.names[lower]; {
	case numericHost(labels, more):
		return !vouched
	case len(labels) == 1:
		return port && !vouched && strings.ContainsFunc(part, unicode.IsLetter)
	case endsNoHost(labels):
		return false
	case strings.ContainsAny(more, "/?#%"):
		return true
	case vouched || slices.Contains(fileEndings, last):
		return false
	}
	return port || !config.NamesSetting(part, s.company) && !config.NamesSetting(lower, s.company)
}

// numericHost reports whether labels, with more behind them, are an IPv4 address as a browser
// takes one: four numbers, any of them in octal behind a zero, one of them in hexadecimal,
// which no version is written in, or one number with a port or a path.
func numericHost(labels []string, more string) bool {
	hex, small := false, true
	for _, label := range labels {
		digits, isHex := strings.CutPrefix(label, "0x")
		base := 10
		if isHex {
			base = 16
		}
		n, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return false
		}
		if octal, none := strconv.ParseUint(digits, 8, 32); none == nil && !isHex && digits[0] == '0' {
			n = octal
		}
		hex, small = hex || isHex, small && n < 256
	}
	if len(labels) == 1 {
		return more != "" && (hex || len(labels[0]) >= 8)
	}
	return hex || len(labels) == 4 && small
}

// endsNoHost reports whether labels, in lower case and more than one, end as no host's name
// does. Every one ends in two letters or more and nothing else, or in those of another script
// as DNS writes them, under a name somebody could register, which has no underscore. So none
// is a version, a size (3.4GB), an abbreviation (e.g), a database's own log (db-wal) or a part
// of a setting's name (token_budget.day).
func endsNoHost(labels []string) bool {
	last := labels[len(labels)-1]
	return len(last) == 1 && last[0] < unicode.MaxASCII ||
		strings.ContainsAny(last, "0123456789_-") && !strings.HasPrefix(last, "xn--") ||
		strings.Contains(labels[len(labels)-2], "_")
}

// fileEndings end the names of files the engine, its host and its source keep. None ends a
// host's name ([TestNoFileEndingIsAHostsEnd]), so a page's, a script's and a process id's
// (.md, .py, .sh, .pid) are not here.
var fileEndings = []string{"bak", "blk", "cfg", "conf", "crt", "csr", "css", "csv", "db", "env", "go", "gz", "html",
	"idx", "ini", "js", "json", "jsonl", "key", "lock", "log", "mjs", "mod", "pack", "patch", "pem", "service", "sock",
	"socket", "sql", "tar", "tgz", "timer", "tmp", "toml", "ts", "tsx", "txt", "wal", "xml", "yaml", "yml", "zst"}

// telephone is the first telephone number in text, as [asRead] reads it, "" where it has none.
// Digits behind a plus, or with a prefix in parentheses, are one whatever else they could be,
// and others where their groups are a telephone's ([inGroups]) once the days, the times, the
// uuids and the numbers in names are out of the way. What the engine's own words hold is none.
func (s *Shown) telephone(text string) string {
	for _, run := range groupShaped().FindAllString(text, -1) {
		if prefixed(run) && digitsIn(run) >= minDialled && !s.names[run] {
			return run
		}
	}
	for _, run := range groupShaped().FindAllString(inNames().ReplaceAllString(undated(text), " , "), -1) {
		if number := inGroups(run); number != "" && !s.names[run] {
			return number
		}
	}
	return ""
}

// minDialled is how many digits a telephone number has at the least, and longDigits how many
// make one of a run with no mark in it: past what a count or a port has, and a size says
// itself in fewer.
const (
	minDialled = 7
	longDigits = 10
)

// groupShaped is digits in groups, parted as a telephone number's are, by up to four marks: a
// space, a dot, a slash, a parenthesis, a hyphen or a longer dash.
var groupShaped = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`[+(]{0,2}\d+(?:[ ./()\x{2012}-\x{2015}\x{2212}-]{0,4}\d+)*\)?`)
})

// inNames is a number of one or two digits that is part of a name or has a unit behind it
// (data-2, 5xx), which is no group of a telephone number's.
var inNames = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[A-Za-z]-?\d{1,2}\b|\b\d{1,2}[A-Za-z]`) })

// prefixed reports whether run, which [groupShaped] matched, has a plus or, with more behind
// it, a prefix in parentheses.
func prefixed(run string) bool {
	in, behind, _ := strings.Cut(run, ")")
	return strings.Contains(run, "+") || strings.Contains(in, "(") && digitsIn(behind) > 0
}

// inGroups is the part of run, which [groupShaped] matched, whose groups are a telephone
// number's, "" where none is. A SPACE OR A HYPHEN between two groups is how one is written, so
// seven digits with nothing else between them are one, unless they are two counts. A DOT OR A
// SLASH is a version's, a decimal's or a ratio's as well, which has a single digit past its
// first or no more than two groups; so there it takes three groups, or every digit apart. A
// number behind a zero is one either way.
func inGroups(run string) string {
	if digitsIn(run) < minDialled {
		return ""
	}
	groups := digitGroups().FindAllStringIndex(run, -1)
	row := func(from, to int) string { return run[groups[from][0]:groups[to][1]] }
	single := func(i int) bool { return len(row(i, i)) == 1 }
	if len(groups) >= minDialled || !single(0) && row(0, 0)[0] == '0' {
		return run
	}
	for from := 0; from < len(groups); {
		to := from
		for to+1 < len(groups) && !strings.ContainsAny(run[groups[to][1]:groups[to+1][0]], "./()") {
			to++
		}
		if part := row(from, to); to > from && digitsIn(part) >= minDialled && (to > from+1 || !twoCounts(part)) {
			return part
		}
		from = to + 1
	}
	for from := 0; from < len(groups); {
		to := from
		for to+1 < len(groups) && !single(to+1) {
			to++
		}
		if part := row(from, to); to > from+1 && digitsIn(part) >= minDialled {
			return part
		}
		for from = to + 1; from < len(groups) && single(from); {
			from++
		}
	}
	return ""
}

// digitGroups is each group of a run's digits.
var digitGroups = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\d+`) })

// twoCounts reports whether row, two groups with spaces and hyphens between, is two counts: a
// span from the one to the other (8080-8090), or a dash between two parts of a sentence. As
// short as those are, a telephone number has a zero ahead of a group or lacks what is dialled
// first.
func twoCounts(row string) bool {
	m := countsShaped().FindStringSubmatch(row)
	if m == nil || digitsIn(row) > minDialled+1 {
		return false
	}
	return m[2] != "" || len(m[1]) < len(m[3]) || len(m[1]) == len(m[3]) && m[1] < m[3]
}

// countsShaped is two counts with one dash between them.
var countsShaped = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^([1-9]\d*)( ?)[\x{2012}-\x{2015}\x{2212}-] ?([1-9]\d*)$`)
})

// long is the first number in text, as [asRead] reads it, of as many digits as a telephone has
// that no words and no numbers of the engine's own hold; "" where there is none. One in groups
// of three behind commas is a count.
func (s *Shown) long(text string) string {
	for _, n := range numberShaped().FindAllString(undated(text), -1) {
		n = strings.TrimRight(n, ",")
		if digitsIn(n) >= longDigits && !s.saysNumber(n) && !thousands().MatchString(n) {
			return n
		}
	}
	return ""
}

// thousands is a count of a million and more as it is written to be read.
var thousands = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\d{1,3}(?:,\d{3})+(?:\.\d+)?$`) })

// undated is text with a gap where a day, a time or a uuid stood.
func undated(text string) string {
	return recordShaped().ReplaceAllStringFunc(instantShaped().ReplaceAllString(text, " , "), func(id string) string {
		if isUUID(id) {
			return " , "
		}
		return id
	})
}

// instantShaped is a day of this century, with the time where it says one, in either form an
// engine or a person writes them, or a time by itself.
var instantShaped = sync.OnceValue(func() *regexp.Regexp {
	const (
		month, day = `(?:0[1-9]|1[0-2])`, `(?:0[1-9]|[12]\d|3[01])`
		loose      = `(?:0?[1-9]|[12]\d|3[01])`
		clock      = `[0-2]\d:[0-5]\d(?::[0-5]\d(?:\.\d+)?)?(?:[Zz]|[+-]\d\d:?\d\d)?`
	)
	return regexp.MustCompile(`\b(?:(?:20\d\d[-./]` + month + `[-./]` + day + `|` + loose + `[-./]` + loose + `[-./]20\d\d)` +
		`(?:[Tt ]` + clock + `|[Zz])?|20\d\d` + month + day + `(?:[Tt]?\d{4}(?:\d\d)?[Zz]?)?|` + clock + `)\b`)
})

// isUUID reports whether id, which [recordShaped] matched, is a uuid rather than a name with
// a number behind it.
func isUUID(id string) bool { return strings.Count(id, "-") == 4 }

// dialled reports whether id, which [recordShaped] matched, may hide a telephone number.
func dialled(id string) bool { return !isUUID(id) && digitsIn(id) >= minDialled }

// digitsIn is how many digits text holds.
func digitsIn(text string) int {
	n := 0
	for _, r := range text {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}
