// Package pagetokens takes a page apart into its tokens: the tokenizer of golang.org/x/net/html, with
// the end of a script where browsers have it.
//
// A script may hold a comment, and in that a second <script> with an end tag of its own (HTML,
// sections 13.2.5.15 to 13.2.5.31). The library takes the comment for ended at any < that begins no
// tag, as in "a < b", and so ends the outer script with the inner one.
//
// A leaf over the standard library and golang.org/x/net.
package pagetokens

import (
	"bytes"

	"golang.org/x/net/html"
)

// A Tokenizer is the library's, over one page.
type Tokenizer struct {
	*html.Tokenizer
	page     []byte // from the last token's end on
	isScript bool   // whether the text of a script comes next
	behind   []byte // what stands behind the script whose text is read by itself, nil for none
	isInXML  bool   // whether a CDATA section is one ([Tokenizer.AllowCDATA])

	// The library can't begin again. These are its tokenizers as they begin, for a page and for a
	// text that no tag ends, both over source: a copy of one begins in the same 4 KB, which would be
	// gigabytes for a page of nothing but scripts.
	source       *bytes.Reader
	first, plain html.Tokenizer
}

// New reads page, which has to stay as it is.
func New(page []byte) *Tokenizer {
	source := bytes.NewReader(page)
	z := html.NewTokenizer(source)
	return &Tokenizer{Tokenizer: z, page: page, source: source, first: *z, plain: *html.NewTokenizerFragment(source, "plaintext")}
}

// Next reads the next token, as the library's does.
func (t *Tokenizer) Next() html.TokenType {
	kind := t.Tokenizer.Next()
	if kind == html.ErrorToken && t.behind != nil {
		kind = t.nextOf(t.behind, t.first)
		t.behind = nil
	}
	if t.isScript && kind == html.TextToken && bytes.Contains(t.Raw(), []byte("<!--")) {
		if end := scriptEnd(t.page); end > len(t.Raw()) {
			t.behind = t.page[end:]
			kind = t.nextOf(t.page[:end], t.plain)
		}
	}
	raw := t.Raw()
	t.page = t.page[len(raw):]
	t.isScript = (kind == html.StartTagToken || kind == html.SelfClosingTagToken) && isTag(raw, "<script")
	return kind
}

// nextOf reads the first token of page, with the library's tokenizer as it is in z.
func (t *Tokenizer) nextOf(page []byte, z html.Tokenizer) html.TokenType {
	t.source.Reset(page)
	*t.Tokenizer = z
	t.Tokenizer.AllowCDATA(t.isInXML)
	return t.Tokenizer.Next()
}

// AllowCDATA is the library's.
func (t *Tokenizer) AllowCDATA(allow bool) {
	t.isInXML = allow
	t.Tokenizer.AllowCDATA(allow)
}

// NextIsNotRawText is the library's.
func (t *Tokenizer) NextIsNotRawText() {
	t.isScript = false
	t.Tokenizer.NextIsNotRawText()
}

// scriptEnd is how much of a page belongs to the script whose text it begins with: all of it where
// no end tag ends that.
func scriptEnd(page []byte) int {
	inComment, inInner := false, false
	for at, c := range page {
		switch rest := page[at:]; {
		case c == '-' && bytes.HasPrefix(rest, []byte("-->")): // the dashes may be those of the <!--
			inComment, inInner = false, false
		case c != '<':
		case bytes.HasPrefix(rest, []byte("<!--")):
			inComment = true
		case isTag(rest, "<script"):
			inInner = inComment
		case isTag(rest, "</script"):
			if !inInner {
				return at
			}
			inInner = false
		}
	}
	return len(page)
}

// isTag is whether text begins with this tag.
func isTag(text []byte, tag string) bool {
	return len(text) > len(tag) && bytes.EqualFold(text[:len(tag)], []byte(tag)) &&
		bytes.IndexByte([]byte(" \t\n\f\r/>"), text[len(tag)]) >= 0
}
