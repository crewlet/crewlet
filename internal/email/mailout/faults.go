package mailout

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/unseen"
)

const (
	// maxFaults is how many places one answer names. An agent that has more to change
	// writes the email anew.
	maxFaults = 10
	// maxLinks is how many links an email may have. Each is looked for in all that the
	// agent read, and a letter has a few of them.
	maxLinks = 50
	// beside is how much of a line is shown before a secret, in bytes: some ten words, by
	// which an agent finds the place in a text of its own.
	beside = 60
	// mark is what an agent is shown in the place of a secret.
	mark = redact.Marker + "secret]"
)

// Faults is what keeps an email from its check, each as a sentence that tells the agent
// what to change: a password, a key or a token, known by its shape or because Crewlet
// holds it, and a link that stands in nothing the agent read. There are none where the
// email may go on.
//
// text is all that the agent wrote as it leaves ([Compose]), the subject on a line of its own among
// it, and given is all that it read, the email it answers among it. held finds the secrets that
// Crewlet holds, and nil is none. A caller that could not read them can't ask.
func Faults(text string, given []email.Source, held *redact.Known) []string {
	if len(text) > MaxText {
		return []string{fmt.Sprintf("The text has %d bytes, and an email holds %d. Shorten it.", len(text), MaxText)}
	}
	// One that Crewlet holds is looked for in every form that the words leave in, since what is
	// left out or put in between can part a secret or make one whole. Of small letters alone it is
	// found in any case: an address or a number to the base 16 is the same one in capitals.
	ours := func(as string) int { return min(heldAt(as, held), heldAt(inSmall(as), held)) }
	for _, faults := range [][]string{
		secretFaults(text, func(as string) int { return min(shapeAt(as), ours(as)) }),
		secretFaults(strings.ReplaceAll(text, "\n", "\r\n"), ours),    // as its lines end on the way
		secretFaults(mailtext.OneLine(unseen.WithoutAny(text)), ours), // as a subject has them, and as a person reads them
	} {
		if len(faults) > 0 {
			return faults
		}
	}
	// Only then, since a link that is shown may have a part of a secret in it.
	faults := linkFaults(text, given)
	return faults[:min(len(faults), maxFaults)]
}

// inSmall is text with small letters for its capitals, byte for byte, those of other alphabets as they are.
func inSmall(text string) string {
	low := []byte(text)
	for i, b := range low {
		if 'A' <= b && b <= 'Z' {
			low[i] += 'a' - 'A'
		}
	}
	return string(low)
}

// secretFaults is a sentence for each line of text that a secret begins in, as firstAt finds
// them. The agent finds the place by what stands before it. NOTHING BEHIND IT IS SHOWN, since a
// rule may know only the beginning of one: of "password: correct horse battery staple" it takes a
// word.
func secretFaults(text string, firstAt func(string) int) (faults []string) {
	for len(faults) < maxFaults {
		at := firstAt(text)
		if at == len(text) {
			break
		}
		// One that begins a line behind another one is most likely the rest of that.
		if line := text[strings.LastIndexByte(text[:at], '\n')+1 : at]; at > 0 || len(faults) == 0 {
			faults = append(faults, "A password, a key or a token stands where the mark is: "+
				textcut.Tail(line, beside)+mark+"\nNobody gets one by email, so take it out. If it is none, say it in other words.")
		}
		_, text, _ = strings.Cut(text[at:], "\n")
	}
	return faults
}

// shapeAt is where the first secret in text begins that is known by its shape, or its end.
func shapeAt(text string) int {
	at := sameUntil(text, redact.Secrets(text))
	for _, l := range mailtext.Links(text) {
		if password := passwordIn(text[l.From:l.To]); password > 0 {
			return min(at, l.From+password)
		}
	}
	return at
}

// heldAt is where the first secret in text begins that Crewlet holds, or its end. It looks at the
// text itself as [shapeAt] does, since what one rule takes out of a secret can hide the rest of
// it from another.
func heldAt(text string, held *redact.Known) int {
	if held == nil {
		return len(text)
	}
	return sameUntil(text, held.Replace(text, mark))
}

// sameUntil is how many bytes two texts begin alike with.
func sameUntil(a, b string) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// passwordIn is where the password stands in an address such as https://tom:password@example.com,
// or 0 where there is none. What stands behind the colon there and is no number is no port, so
// it is one too, also where some sign in it ends the address before the @.
func passwordIn(link string) int {
	_, address, ok := strings.Cut(link, "://")
	if !ok || strings.HasPrefix(address, "[") { // an address of IPv6
		return 0
	}
	host := address[:strings.IndexAny(address+"/", "/?#")]
	_, behind, _ := strings.Cut(host, ":")
	if strings.Trim(behind, "0123456789") == "" || strings.HasPrefix(behind, "@") {
		return 0
	}
	return len(link) - len(address) + len(host) - len(behind)
}

// link is one of a text, which its agent has to have read.
type link struct {
	as, key string // how it is written, and its [mailtext.Link].Key
	// touched is the link with what touches it, where some mail program takes that for a part
	// of it ([touched]).
	touched string
	// read is whether the agent has read the link, and whole the link with what touches it.
	read, whole bool
}

// linkFaults is a sentence for each link in text that stands in nothing given, or that some mail
// program sees another link in.
func linkFaults(text string, given []email.Source) (faults []string) {
	links := linksOf(text)
	if len(links) > maxLinks {
		return []string{fmt.Sprintf("The email has more than %d links. Leave in those that the receiver needs.", maxLinks)}
	}
	for _, from := range given {
		if look(links, from.Text, mailtext.Links(from.Text)) {
			break
		}
		shown, tagged := mailtext.Shown(from.Text)
		if look(links, shown, append(tagged, mailtext.Links(shown)...)) {
			break
		}
	}
	for _, l := range links {
		// What a link opens for whoever has it is not repeated.
		as := textcut.Ellipsis(redact.URL(l.as), 4*beside)
		switch {
		case !l.read:
			faults = append(faults, "The link "+as+" stands in nothing that Crewlet has seen you read since this run began or last waited. "+
				"Take it out, write the one that does, letter for letter, or read what has it again. If Crewlet can't see that, quote the "+
				"place as a source.")
		case !l.whole:
			faults = append(faults, "The link "+as+" is another one to some mail programs, which take what touches it for a part of it. "+
				"Put a space on both sides of it, and nothing else into the quotes or brackets around it.")
		}
	}
	return faults
}

// linksOf are the links in text that a rule is needed for, each once. It stops behind the first
// one that is too many.
func linksOf(text string) (links []*link) {
	seen := map[string]bool{}
	all := mailtext.Links(text)
	for i, found := range all {
		until := len(text)
		if i+1 < len(all) && isInWords(text, found, all[i+1]) {
			until = found.To
		}
		l := &link{as: text[found.From:found.To], key: found.Key, touched: touched(text[:until], found)}
		l.read, l.whole = opensNothing(l.as), l.touched == ""
		if l.read && l.whole || seen[l.key+" "+l.touched] {
			continue
		}
		seen[l.key+" "+l.touched] = true
		if links = append(links, l); len(links) > maxLinks {
			break
		}
	}
	return links
}

// look marks the links that stand in a text that the agent read, whose own links are found. It
// says whether nothing is left to look for.
func look(links []*link, text string, found []mailtext.Link) (all bool) {
	all = true
	for _, l := range links {
		l.read = l.read || slices.ContainsFunc(found, func(f mailtext.Link) bool { return bears(f.Key, l.key) })
		l.whole = l.whole || strings.Contains(text, l.touched)
		all = all && l.read && l.whole
	}
	return all
}

// bears is whether whoever read an address has read another: the same one, or one that is a
// part of it. A shorter one opens the same site, and carries nothing there. It ends where a word
// does, or it would lead nowhere.
func bears(read, asked string) bool {
	rest, ok := strings.CutPrefix(read, asked)
	if !ok {
		return false
	}
	if behind, ok := strings.CutPrefix(rest, ":"); ok { // another port is another site
		return strings.Contains(asked, "/") || behind == "" || behind[0] < '0' || behind[0] > '9'
	}
	next, _ := utf8.DecodeRuneInString(rest)
	if next >= utf8.RuneSelf && asked[len(asked)-1] < utf8.RuneSelf { // a word of another script touches it
		return true
	}
	return rest == "" || !isWord(next) && !strings.ContainsRune("-_.~%+=@$", next)
}

// isWord is whether a sign stands in a word.
func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }

// opensNothing is whether no rule is needed for a link that nothing touches: an address of
// email, which tells nobody anything before somebody writes there; numbers, as of a version, a
// network or a port; the name of a file that could be a host's, as setup.sh, with the line behind
// it or without; and the end of a sentence without a blank behind it, as "here.It". A file has
// two labels: whoever has the site of a longer name reads what stands before them.
func opensNothing(as string) bool {
	if numbers().MatchString(as) {
		return true
	}
	name, _, isLine := strings.Cut(as, ":")
	if strings.ContainsAny(as, "/?#") {
		return false
	}
	if strings.Contains(as, "@") {
		return isMail(as) && !isLine // behind mailto: somebody may stand who gets what the rest of it says
	}
	label, ending, _ := strings.Cut(name, ".")
	low := strings.ToLower(ending)
	return !strings.Contains(ending, ".") && label != "" &&
		(slices.Contains(alsoFiles, low) || ending != low && name != strings.ToUpper(name))
}

// numbers is an IP address with a port or without, the name of a network, and a port alone, as in
// "http:80".
var numbers = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^([0-9]+(\.[0-9]+){3}(:[0-9]+|/[0-9]{1,2})?|(?i:https?|ftp):[0-9]{1,5})$`)
})

// alsoFiles are the endings that a host's name and a file's share.
var alsoFiles = []string{"cc", "md", "mov", "pl", "ps", "pub", "py", "rs", "sh", "tf", "zip"}

// isWeb is whether a link begins as Thunderbird knows a page by, where it has no scheme.
func isWeb(as string) bool { return len(as) > 4 && strings.EqualFold(as[:4], "www.") }

// isMail is whether a link without a scheme is an address of email. One that begins with www. is
// a page to Thunderbird, and all before its @ is told to whoever has that.
func isMail(as string) bool { return strings.Contains(as, "@") && !isWeb(as) }

// around is how much of a text is looked at on each side of a link, in bytes: as much as a line
// of an email may have (RFC 5322 section 2.1.1), which no name of a host comes near. What goes
// on behind a link for longer touches it.
const around = 998

// isInWords is whether the words of a link in Markdown end in l, and its address is next, as in
// [prices: https://example.com](https://example.com). That address is no part of l and is judged by itself,
// unless it is one that no rule is needed for.
func isInWords(text string, l, next mailtext.Link) bool {
	if strings.TrimSuffix(text[l.To:next.From], "<") != "](" || opensNothing(text[next.From:next.To]) {
		return false
	}
	open := strings.LastIndexAny(text[:l.From], "[]<>\"\n")
	return open >= 0 && text[open] == '['
}

// touched is a link with what touches it, or nothing where every mail program sees the link
// alone.
func touched(text string, l mailtext.Link) string {
	as := text[l.From:l.To]
	name, address, hasScheme := strings.Cut(as, ":")
	hasScheme = hasScheme && (strings.HasPrefix(address, "//") || !strings.Contains(name, "."))
	ahead, behind := "", ""
	if hasScheme {
		as = strings.TrimLeft(address, "/")
	} else {
		ahead = touchesAhead(text[max(l.From-around, 0):l.From], isMail(as))
	}
	if hasScheme || isWeb(as) || strings.ContainsAny(as, "/?#") || strings.HasPrefix(text[l.To:], "?") {
		behind = touchesBehind(text[:l.From], text[l.To:])
	}
	if ahead == "" && behind == "" {
		return ""
	}
	return ahead + as + behind
}

// touchesAhead is what stands at the end of a text, right before a name without a scheme, and
// some program takes for a part of that. Thunderbird does with all that stands behind www. in
// the same word, also before an @, and Android with words and signs of any other script. The DNS
// tells whoever has the end of a name what stood there.
func touchesAhead(before string, mail bool) string {
	word := endOf(before, func(r rune) bool { return !endsLink(r) && !strings.ContainsRune("',[](|\\", r) })
	if isWeb(word) {
		return word
	}
	if mail {
		return ""
	}
	ahead := endOf(before, func(r rune) bool {
		return isWord(r) || strings.ContainsRune("-_.", r) || r >= utf8.RuneSelf && !unicode.IsSpace(r)
	})
	if ahead = ahead[strings.LastIndex(ahead, "..")+1:]; !strings.ContainsFunc(ahead, isWord) { // no name has two dots in a row
		return ""
	}
	return ahead
}

// endOf is as much of the end of a text as has only signs that may stand there.
func endOf(text string, may func(rune) bool) string {
	return text[len(strings.TrimRightFunc(text, may)):]
}

// touchesBehind is what stands right behind a link and some program takes for a part of it, or
// nothing where that only closes what is around the link. Android goes on over every sign that
// is not ASCII, and Thunderbird over all but blanks, quotes and some brackets. Where a link
// stands between two quotes, or < and >, Thunderbird takes all that stands there without its
// blanks.
func touchesBehind(before, behind string) string {
	before = strings.TrimSuffix(strings.TrimRight(before, " \t"), "URL:")
	open, shut := `"`, byte('"')
	if strings.HasSuffix(before, "<") {
		open, shut = "<", '>'
	}
	if end := strings.IndexAny(behind, "<>\"\n"); strings.HasSuffix(before, open) && end >= 0 && behind[end] == shut {
		if strings.TrimFunc(behind[:end], func(r rune) bool { return endsLink(r) || isClosing(r) }) == "" {
			return ""
		}
		return behind[:end]
	}
	most := min(len(behind), around)
	end := strings.IndexFunc(behind[:most], endsLink)
	if end < 0 {
		end = most
	}
	if end < around && strings.TrimFunc(behind[:end], isClosing) == "" {
		return ""
	}
	return behind[:end]
}

// endsLink is whether a sign ends a link for every mail program.
func endsLink(r rune) bool {
	return r <= ' ' || strings.ContainsRune("\"<>`{\u00a0\u3000", r)
}

// isClosing is whether a sign closes a sentence, a quote, a bracket or a word in bold, and tells
// nobody anything where it stands behind a link.
func isClosing(r rune) bool {
	return strings.ContainsRune(".,:;!?*_~')]}", r) || r >= utf8.RuneSelf && (unicode.IsPunct(r) || unicode.IsSpace(r))
}
