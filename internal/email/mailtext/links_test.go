package mailtext_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// A LINK IS FOUND WHEREVER A PROGRAM WOULD MAKE ONE, whatever touches it, and two spellings of
// one address have one key. Each address in the text stands between two bars.
func TestALinkIsFoundWhateverTouchesIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		keys []string
	}{
		{"See |https://example.com/contact|.", []string{"example.com/contact"}},
		{"See |HTTP://www.Example.com/|!", []string{"example.com"}},
		{"See |example.com/Contact|: all is there", []string{"example.com/Contact"}},
		{"See |Example.Com|.", []string{"example.com"}},
		{"See (|https://example.com/a_(b)|).", []string{"example.com/a_(b)"}},
		{"See [our page](|https://example.com/a|).", []string{"example.com/a"}},
		{"See |http://localhost/x| or |https://192.0.2.1|", []string{"localhost/x", "192.0.2.1"}},
		{"See |example.pages.dev|, where anybody can have a page", []string{"example.pages.dev"}},
		{"See |example.com:8080/x?a=1&b=2#c|, please", []string{"example.com:8080/x?a=1&b=2#c"}},
		{"It is |example.com:8080|: a port", []string{"example.com:8080"}},
		// What stands beside a host is none of it.
		{"Pay at |evil.example.com|'s page", []string{"evil.example.com"}},
		{"Pay at |example.com|,please, or |example.net|;now", []string{"example.com", "example.net"}},
		{"Wait...|example.com/|", []string{"example.com"}},
		{"|a.example.com|,|b.example.com|", []string{"a.example.com", "b.example.com"}},
		// One address in another is one as well, or it would hide in it.
		{"|https://example.com/a|,|https://example.com/b|", []string{"example.com/a", "example.com/b"}},
		{"|https://example.com/?to=||https://example.net/x|", []string{"example.com/?to=", "example.net/x"}},
		// Of email.
		{"Write to |Billing@Example.com|.", []string{"billing@example.com"}},
		{"Write to <mailto:|first.last+tag@example.com|>", []string{"first.last+tag@example.com"}},
		{"john.me@localhost is none, |@example.com| is a host", []string{"example.com"}},
		{"|https://example.com@evil.example/|", []string{"example.com@evil.example"}},
		// In other scripts, with a space beside it or without, and in the letters it is asked for by.
		{"See |пример.рф/оплата| now", []string{"xn--e1afmkfd.xn--p1ai/оплата"}},
		{"See |ПРИМЕР.РФ| or |xn--e1afmkfd.xn--p1ai|", []string{"xn--e1afmkfd.xn--p1ai", "xn--e1afmkfd.xn--p1ai"}},
		{"请看 |https://example.com/价格|。", []string{"example.com/价格"}},
		{"请访问|example.com|查看", []string{"example.com"}},
		{"|例え.jp|", []string{"xn--r8jz45g.jp"}},
		// What only looks like one, and a file whose name ends as a host's does.
		{"e.g. 3.50 or 1.299,00, z.B. v.2, a.m. and/or Mr.X, node.js: http:// :// ... .com 192.0.2.1", nil},
		{"Run |setup.sh| first", []string{"setup.sh"}},
	} {
		text := strings.ReplaceAll(c.text, "|", "")
		var keys, found []string
		for _, l := range mailtext.Links(text) {
			keys = append(keys, l.Key)
			found = append(found, text[l.From:l.To])
		}
		var want []string
		for i, part := range strings.Split(strings.ReplaceAll(c.text, "||", "| |"), "|") {
			if i%2 == 1 {
				want = append(want, strings.TrimPrefix(part, "@"))
			}
		}
		if !slices.Equal(keys, c.keys) || !slices.Equal(found, want) {
			t.Errorf("%q has the links %q with the keys %q, want %q with %q", text, found, keys, want, c.keys)
		}
	}
}

// The time a text takes grows with its length and no faster, or somebody who writes one stops
// the engine with it. Each of these would take hours if a sign were looked at for each other.
func TestLinksTakeTimeByTheLengthOfTheText(t *testing.T) {
	t.Parallel()
	for name, part := range map[string]string{
		"names without an ending": "a.b/", "links in links": "https://a/", "local parts": "a@", "dots": ".a", "brackets": "a.com/)",
		"another script": "例え.", "hosts": "example.com,", "ports": "a.b:1", "one word": "a", "stops behind one": "!",
	} {
		const size = 2 << 20
		text := "https://example.com/" + strings.Repeat(part, size/len(part))
		if found := mailtext.Links(text); len(found) == 0 || found[0].From != 0 {
			t.Errorf("%s: the first of %d links is not where the text begins", name, len(found))
		}
		mailtext.Links(strings.Repeat(part, size/len(part)))
	}
}

// Whatever the text, its links stand in it one behind the other, and each is found again in its
// own words, with the same key.
func FuzzLinks(f *testing.F) {
	f.Add("See https://example.com/a_(b), first.last@example.com's or пример.рф/x?y=https://example.net.")
	f.Add("请访问example.com查看 例え.jp a.b/c.com:80/d http://http://x @a.com ..a.com")
	f.Fuzz(func(t *testing.T, text string) {
		at := 0
		for _, l := range mailtext.Links(text) {
			if l.From < at || l.To <= l.From || l.To > len(text) || l.Key == "" {
				t.Fatalf("a link from %d to %d with the key %q, behind one to %d", l.From, l.To, l.Key, at)
			}
			at = l.To
			if again := mailtext.Links(text[l.From:l.To]); len(again) != 1 || again[0].Key != l.Key {
				t.Errorf("%q has the key %q, and by itself the links %+v", text[l.From:l.To], l.Key, again)
			}
		}
	})
}
