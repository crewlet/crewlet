package pagecharset

import (
	"bytes"
	"iter"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/crewlet/crewlet/internal/pagetokens"
)

// ahead is how many bytes of a page browsers look through for a <meta>, whatever stands there.
const ahead = 1_024

// names are what the <meta> elements of a page call its character set, each with whether browsers
// find it. They scan a page before they read it, and know in that scan a comment and a text in which
// no tag is one, but not what stands in which: a <meta> in a <template> counts. Behind the first
// bytes ([ahead]) the scan ends at the first tag that no <head> holds.
//
// A CDATA section in a drawing is handed out as a name that stands for no set. Newer browsers read
// it as text, as it is here. Others take it for a comment that ends at the first >, and may find a
// <meta> in it.
func names(page []byte) iter.Seq2[string, bool] {
	return func(yield func(name string, early bool) bool) {
		z := pagetokens.New(page)
		read, inHead, early, drawings := 0, true, true, 0
		for {
			z.AllowCDATA(drawings > 0)
			kind, name := z.Next(), ""
			raw := z.Raw()
			read += len(raw)
			switch kind {
			case html.ErrorToken:
				return
			case html.TextToken, html.CommentToken:
				if len(bytes.Trim(raw, "\x00")) == 0 || string(raw) == "</>" {
					continue // which is nothing to a browser, so its scan doesn't end here
				}
				if section := "<![CDATA["; kind == html.TextToken && bytes.HasPrefix(raw, []byte(section)) {
					name = section
				}
			case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
				starts := kind != html.EndTagToken
				word, _ := z.TagName()
				switch string(word) {
				case "meta":
					if starts {
						name = nameIn(raw)
					}
				case "noscript":
					z.NextIsNotRawText() // in a scan that runs no scripts
				case "base", "link", "object", "script", "style", "title":
				case "head", "html":
					inHead = inHead && starts
				case "math", "svg":
					if inHead = false; starts {
						drawings++
					} else {
						drawings = max(0, drawings-1)
					}
				default:
					inHead = false
				}
			}
			if name != "" && !yield(name, early) {
				return
			}
			early = early && (inHead || read < ahead)
		}
	}
}

// nameIn is what a <meta> calls the character set of its page, or nothing. All its attributes
// count, in their order: the last charset, and where it has none the last content, if one of them
// says that this is the type of the page.
func nameIn(tag []byte) string {
	name, isSaid, isTyped := "", false, false
	for key, value := range attributes(tag) {
		is := func(name string) bool { return len(key) == len(name) && strings.EqualFold(key, name) }
		switch {
		case is("charset"):
			name, isSaid = unescaped(value), true
		case is("content") && !isSaid:
			name = inType(unescaped(value))
		case is("http-equiv"):
			isTyped = isTyped || strings.EqualFold(unescaped(value), "content-type")
		}
	}
	if !isSaid && !isTyped {
		return ""
	}
	return strings.Trim(name, blanks)
}

// attributes are those of a tag, as they are written (HTML, sections 13.2.5.32 to 13.2.5.40). The
// library drops one that a tag has twice, and browsers don't in that scan.
func attributes(tag []byte) iter.Seq2[string, string] {
	return func(yield func(key, value string) bool) {
		// Browsers read a NUL as the sign for an unknown letter, which is no blank.
		rest := strings.ReplaceAll(string(tag), "\x00", unknown)
		rest = rest[strings.IndexAny(rest, blanks+"/>"):]
		for {
			if rest = strings.TrimLeft(rest, blanks+"/"); rest == "" || rest == ">" {
				return
			}
			end := 1 + strings.IndexAny(rest[1:], blanks+"/>=") // since an = may begin a name
			key, value := rest[:end], ""
			if rest = strings.TrimLeft(rest[end:], blanks); rest[0] == '=' {
				switch rest = strings.TrimLeft(rest[1:], blanks); {
				case isQuoted(rest):
					value, rest, _ = strings.Cut(rest[1:], rest[:1])
				default:
					end = strings.IndexAny(rest, blanks+">")
					value, rest = rest[:end], rest[end:]
				}
			}
			if !yield(key, value) {
				return
			}
		}
	}
}

// unescaped is the value of an attribute without its character references. There a name without a ;
// is one only where the word ends with it (HTML, section 13.2.5.73). The library offers the rule for
// a text alone, in which a word may begin with a name.
func unescaped(value string) string {
	isWord := func(c rune) bool { return '0' <= c && c <= '9' || 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' }
	var out strings.Builder
	text, rest, more := strings.Cut(value, "&")
	for out.WriteString(text); more; {
		text, rest, more = strings.Cut(rest, "&")
		behind := strings.TrimLeftFunc(text, isWord)
		name, isEnded := text[:len(text)-len(behind)], strings.HasPrefix(behind, ";")
		letters := 1 // that a name without a ; stands for
		if isEnded {
			name, letters = name+";", 2
		}
		if isNumber := strings.HasPrefix(text, "#"); isNumber ||
			utf8.RuneCountInString(html.UnescapeString("&"+name)) <= letters && (isEnded || !strings.HasPrefix(behind, "=")) {
			out.WriteString(html.UnescapeString("&" + text))
			continue
		}
		out.WriteString("&" + text)
	}
	return out.String()
}

// inType is the character set in the type that a <meta> gives its page, or nothing. The name ends
// at a quote even where none stands before it, as in many an old page.
func inType(content string) string {
	const word = "charset"
	for at := 0; at+len(word) <= len(content); at++ {
		if !strings.EqualFold(content[at:at+len(word)], word) {
			continue
		}
		value, ok := valueIn(content[at+len(word):])
		if !ok {
			continue
		}
		if isQuoted(value) {
			return inQuotes(value)
		}
		return value[:strings.IndexFunc(value+";", func(c rune) bool { return c <= ' ' || strings.ContainsRune(`"';`, c) })]
	}
	return ""
}

// valueIn is what stands behind an equals sign at the start of text, and whether one does. Browsers
// pass over every character up to a blank on both of its sides.
func valueIn(text string) (value string, ok bool) {
	isLow := func(c rune) bool { return c <= ' ' }
	value, ok = strings.CutPrefix(strings.TrimLeftFunc(text, isLow), "=")
	return strings.TrimLeftFunc(value, isLow), ok
}

func isQuoted(value string) bool { return value != "" && (value[0] == '"' || value[0] == '\'') }

// inQuotes is a value up to the quote that it begins with, or nothing where that stands but once.
func inQuotes(value string) string {
	name, _, ends := strings.Cut(value[1:], value[:1])
	if !ends {
		return ""
	}
	return name
}
