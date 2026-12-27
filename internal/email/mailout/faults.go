package mailout

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

const (
	// maxFaults is how many places one answer names. An agent that has more to change
	// writes the email anew.
	maxFaults = 10
	// maxLinks is how many links an email may have. Each is looked for in all that the
	// agent read, and a letter has a few of them.
	maxLinks = 50
	// beside is how much of a line is shown on each side of a secret, in bytes: some ten
	// words, by which an agent finds the place in a text of its own.
	beside = 60
)

// Faults is what keeps an email from its check, each as a sentence that tells the agent
// what to change: a password, a key or a token, known by its shape or because Crewlet
// holds it, and a link that stands in nothing the agent read. There are none where the
// email may go on.
//
// text is all that the agent wrote, the subject on a line of its own among it, and given is
// all that it read, the email it answers among it. held finds the secrets that Crewlet
// holds, and nil is none. A caller that could not read them can't ask.
func Faults(text string, given []email.Source, held *redact.Known) []string {
	text = plainText(text) // as it leaves: what is left out may cut a secret in two
	if len(text) > MaxText {
		return []string{fmt.Sprintf("The text has %d bytes, and an email holds %d. Shorten it.", len(text), MaxText)}
	}
	faults := secretFaults(text, held)
	if len(faults) == 0 {
		// Only then, since a link that is shown may have a part of a secret in it.
		faults = linkFaults(text, given)
	}
	return faults[:min(len(faults), maxFaults)]
}

// secretFaults is a sentence for each secret in text. The agent finds the place by what
// stands around it, and nobody who reads the sentence gets the secret.
func secretFaults(text string, held *redact.Known) (faults []string) {
	// The engine's own mark, where the agent copied one, stands for no secret of this text.
	text = strings.ReplaceAll(text, redact.Marker, "[")
	for line := range strings.SplitSeq(hidden(text, held), "\n") {
		for at, next := 0, strings.Index(line, redact.Marker); next >= 0; next = strings.Index(line[at:], redact.Marker) {
			at += next + 1
			faults = append(faults, "A password, a key or a token stands where the mark is in this line: "+
				strings.ToValidUTF8(line[max(at-beside, 0):min(at+2*beside, len(line))], "")+
				"\nNobody gets one by email, so take it out. If it is none, say it in other words.")
		}
	}
	return faults
}

// hidden is text with a mark in the place of each secret.
func hidden(text string, held *redact.Known) string {
	if held != nil {
		text = held.Replace(text, redact.Marker+"secret]")
	}
	return redact.Secrets(text)
}

// linkFaults is a sentence for each link in text that stands in nothing given.
func linkFaults(text string, given []email.Source) (faults []string) {
	found := links(text)
	switch {
	case len(found) == 0:
		return nil
	case len(found) > maxLinks:
		return []string{fmt.Sprintf("The email has more than %d links. Leave in those that the receiver needs.", maxLinks)}
	}
	var read []source
	for _, from := range given {
		read = append(read, source{from.Text, lower(from.Text)})
		if text := unescaped.Replace(from.Text); text != from.Text {
			read = append(read, source{text, lower(text)})
		}
	}
	for _, link := range found {
		host, path := opens(link)
		if host != "" && !slices.ContainsFunc(read, func(s source) bool { return s.has(host, path) }) {
			faults = append(faults, "The link "+textcut.Ellipsis(link, 4*beside)+" stands in nothing that you have read. "+
				"Take it out, or write the one that does, letter for letter. If you read it where Crewlet can't see, quote that place as a source.")
		}
	}
	return faults
}

// links is what a mail program may make a link of in text, each once and as it is written.
// It stops behind the first one that is too many.
func links(text string) (found []string) {
	text = strings.ReplaceAll(text, "](", "] (") // of a link in Markdown, whose words may be one too
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("<>\"\\^`{|}", r) || r > '~' && unicode.IsPunct(r)
	}) {
		for word != "" && len(found) <= maxLinks {
			var link string
			if link, word = nextLink(word); link != "" && !slices.Contains(found, link) {
				found = append(found, link)
			}
		}
	}
	return found
}

// ends are the signs that the name of a host has in it, and not where it begins or ends.
const ends = ".-_"

// nextLink is the first link in a word, or nothing, and what of the word stands behind it: an
// address with its scheme, or the name of a host. What follows a name is a part of the link
// where it is a path, and else has a link of its own, as in "example.com,example.net".
func nextLink(word string) (link, rest string) {
	for at := 0; at < len(word); {
		over := at + nameLength(word[at:])
		if over == at {
			_, size := utf8.DecodeRuneInString(word[at:])
			at += size
			continue
		}
		name := strings.TrimRight(word[at:over], ends)
		behind := word[at+len(name):]
		path := strings.TrimLeft(behind, ends)
		switch {
		case strings.HasPrefix(behind, "://"):
			return withoutEnd(word[at:]), ""
		case strings.EqualFold(name, "mailto") && strings.HasPrefix(behind, ":"):
			return name + ":" + withoutEnd(behind[1:]), ""
		case strings.HasPrefix(path, "@"), strings.HasSuffix(strings.TrimRight(word[:at], ends), "@"), !namesHost(name, path):
			at = over // one of an email address opens nothing
		case hasPort(path), path != "" && strings.IndexByte("/?#", path[0]) >= 0:
			return withoutEnd(word[at:]), ""
		default:
			return name, behind
		}
	}
	return "", ""
}

// nameLength is how much of word may be the name of a host, which has no two dots in a row.
func nameLength(word string) int {
	dot := false
	for i, r := range word {
		if !inName(r) && (r != '.' || dot) {
			return i
		}
		dot = r == '.'
	}
	return len(word)
}

// hasPort is whether a port stands at the beginning of what is behind a name.
func hasPort(behind string) bool {
	return len(behind) > 1 && behind[0] == ':' && '0' <= behind[1] && behind[1] <= '9'
}

// inName is whether r can stand in the name of a host, beside the dots.
func inName(r rune) bool {
	return r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// withoutEnd is a link without the signs behind it that belong to the sentence around it. A
// bracket is one of them where it was opened before the link.
func withoutEnd(link string) string {
	open := map[byte]int{
		')': strings.Count(link, ")") - strings.Count(link, "("),
		']': strings.Count(link, "]") - strings.Count(link, "["),
	}
	for {
		link = strings.TrimRight(link, ".,:;!?'*")
		if link == "" || open[link[len(link)-1]] <= 0 {
			return link
		}
		open[link[len(link)-1]]--
		link = link[:len(link)-1]
	}
}

// namesHost is whether name is that of a host, by the ending it has. Without a path behind it
// one such as setup.sh names a file, and one such as here.It is the end of a sentence without
// a blank behind it.
func namesHost(name, behind string) bool {
	low := strings.ToLower(name)
	if strings.HasPrefix(low, "www.") {
		return true
	}
	ending := name[strings.LastIndexByte(name, '.')+1:]
	if !strings.ContainsAny(behind, "/?#") &&
		(slices.Contains(alsoFiles, ending) || ending != strings.ToLower(ending) && name != strings.ToUpper(name)) {
		return false
	}
	suffix, known := publicsuffix.PublicSuffix(low)
	return known && suffix != low || !known && strings.Contains(suffix, ".")
}

// alsoFiles are the endings that a host's name and a file's share.
var alsoFiles = []string{"cc", "md", "mov", "pl", "ps", "pub", "py", "rs", "sh", "tf", "zip"}

// unescaped undoes what JSON and HTML write in the place of a sign that a link has in it or
// beside it. What a tool answered is often one of them.
var unescaped = strings.NewReplacer(`\/`, "/", `\"`, `"`, `\n`, "\n", `\r`, "\r", `\t`, "\t",
	`\u0026`, "&", `\u003c`, "<", `\u003C`, "<", `\u003d`, "=", `\u003D`, "=", `\u003e`, ">", `\u003E`, ">",
	"&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&nbsp;", " ", "&#47;", "/", "&#x2F;", "/", "&#x2f;", "/")

// opens is where a link leads: the host, in lower case and without a www. before it, which may
// be nothing, and what of the link stands behind that.
func opens(link string) (host, path string) {
	if at := strings.Index(link, "://"); at >= 0 {
		link = strings.TrimLeft(link[at:], ":/") // a browser passes over a third slash
	}
	for _, prefix := range []string{"mailto:", "www."} {
		if strings.HasPrefix(lower(link), prefix) {
			link = link[len(prefix):]
		}
	}
	link = strings.TrimSuffix(strings.TrimLeft(link, ends), "/")
	end := strings.IndexAny(link+"/", "/?#")
	return lower(link[:end]), link[end:]
}

// source is a text that the agent read, and the same with its ASCII letters in lower case,
// which is as long.
type source struct{ text, low string }

// has is whether a link to that host and path stands in s. The host may be written in capitals,
// and the path stands letter for letter. The text may go on behind the link, but not in the
// middle of a word: a shorter one opens the same site, and carries nothing there.
func (s source) has(host, path string) bool {
	for at := 0; ; at++ {
		next := strings.Index(s.low[at:], host)
		if next < 0 {
			return false
		}
		at += next
		if rest, whole := strings.CutPrefix(s.text[at+len(host):], path); whole && begins(s.low[:at]) && !goesOn(rest, path) {
			return true
		}
	}
}

// begins is whether the name of a host can begin behind before: not in the middle of a longer
// one, and not in an email address. One with www. before it is not another.
func begins(before string) bool {
	before = strings.TrimSuffix(before, "www.")
	name := strings.TrimRight(before, ends)
	last, _ := utf8.DecodeLastRuneInString(name)
	return strings.Contains(before[len(name):], "..") || last != '@' && !inName(last)
}

// goesOn is whether a link with that path is only a part of one, where rest stands behind it.
func goesOn(rest, path string) bool {
	word := rest[:nameLength(rest)]
	rest = rest[len(word):]
	switch {
	case strings.Trim(word, ends) != "":
		return true
	case path == "":
		return strings.HasPrefix(rest, "@") || hasPort(rest)
	}
	return rest != "" && strings.IndexByte("~%+=@$", rest[0]) >= 0
}

// lower is text with its ASCII letters in lower case.
func lower(text string) string {
	low := []byte(text)
	for i, c := range low {
		if 'A' <= c && c <= 'Z' {
			low[i] = c + 'a' - 'A'
		}
	}
	return string(low)
}
