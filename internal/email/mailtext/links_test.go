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
		// Nor is a word that touches a bracket around it, while the brackets in it are its own.
		{"(|https://example.com/a|)에서 [|https://example.com/a|]查看 (|example.com/|)x [|https://example.com|]查看", []string{"example.com/a", "example.com/a", "example.com", "example.com"}},
		{"|https://example.com/a_(b)|]x |https://example.com/a[1]c|)x |http://localhost/a|)x", []string{"example.com/a_(b)", "example.com/a[1]c", "localhost/a"}},
		{"|https://tom:1)2]3@example.com/a|]x", []string{"tom:1)2]3@example.com/a"}},
		// One address in another is one as well, or it would hide in it.
		{"|https://example.com/a|,|https://example.com/b|", []string{"example.com/a", "example.com/b"}},
		{"|https://example.com/?to=||https://example.net/x|", []string{"example.com/?to=", "example.net/x"}},
		// Of email.
		{"Write to |Billing@Example.com|.", []string{"billing@example.com"}},
		{"Write to <|mailto:first.last+tag@example.com|>", []string{"first.last+tag@example.com"}},
		{"Write to |mailto:?to=x@evil.example&body=a%20b|, please", []string{"?to=x@evil.example&body=a%20b"}},
		{"Write to |first.me+tag@example.com| or |first.me_@example.com|", []string{"first.me+tag@example.com", "first.me_@example.com"}},
		{"john@localhost is none, |@example.com| is a host", []string{"example.com"}},
		// A program makes a link of it without a look at its ending.
		{"Write to |Noor@Studio.example|, (|kim@branch.internal|) or |kim@branch.internal/a|, not at branch.internal", []string{"noor@studio.example", "kim@branch.internal", "kim@branch.internal/a"}},
		{`{"buyer":"|noor@studio.example|","seller":"|noor@studio。example|"}`, []string{"noor@studio.example", "noor@studio.example"}},
		{"|noor@studio.example|에게, |noor@studio.example|-Team", []string{"noor@studio.example", "noor@studio.example"}},
		{"|https://example.com@evil.example/|", []string{"example.com@evil.example"}},
		// A host with a word at its end that is none of it, as a program that knows endings finds it.
		{"See |a.example.com|-x, |a.example.com|_x, |a.example.com|.Then and |a.example.com|.x.y", []string{"a.example.com", "a.example.com", "a.example.com", "a.example.com"}},
		{"See |a.example.com|://hello, |a.example.com|@, |first.me|@localhost, |first.me|@.x.y or |first.me|@1.2", []string{"a.example.com", "a.example.com", "first.me", "first.me", "first.me"}},
		{"|a.example.com|에서 확인", []string{"a.example.com"}},
		{"See |example.com./a|, or |example.com|. It is there", []string{"example.com/a", "example.com"}},
		// Any name behind www., and an IP address, which Android opens.
		{"See |www.evil.example| or |www.a5|, but not www. alone", []string{"evil.example", "a5"}},
		{"See |192.0.2.1/a|, |192.0.2.1:80/a?b|, |192.0.2.1/200|", []string{"192.0.2.1/a", "192.0.2.1:80/a?b", "192.0.2.1/200"}},
		{"Is it |192.0.2.1|? Or |192.0.2.035:80|, |10.0.0.0/8|, but not 1.2.3/a, 1.2.3.4.5/a or 1.2.3.2026, and x.|192.0.2.1/a| or x。|192.0.2.1/b|", []string{"192.0.2.1", "192.0.2.035:80", "10.0.0.0/8", "192.0.2.1/a", "192.0.2.1/b"}},
		// A browser wants two slashes behind the schemes it knows, and takes fewer and more.
		{"See |https:/evil.example/a|, |https:evil.example| or |https:///evil.example/a|", []string{"evil.example/a", "evil.example", "evil.example/a"}},
		{"See |HTTP:1572395042/a| and |http:80|, but not foo:bar/a", []string{"1572395042/a", "80"}},
		// It goes on to a host behind signs that stand in none.
		{"See |https://“a!www.example.com/b| or |https:/·a@example.com|, and “https://”.", []string{"xn--a!www-hw3b.example.com/b", "xn--a@example-zpa.com"}},
		{"See |http://。a@example.com|, a_|https:evil.example/a| or в|http:evil.example/b|", []string{".a@example.com", "evil.example/a", "evil.example/b"}},
		{`See |https:\\a@example.com| or |http://'*a!www.example.com|, and (http://).`, []string{"a@example.com", "'*a!www.example.com"}},
		// The words of a link in Markdown are one, and end before its address.
		{"[|https://example.com/a|](|https://example.net/|) and [|example.com/a|](|example.net|)", []string{"example.com/a", "example.net", "example.com/a", "example.net"}},
		// In other scripts, with a space beside it or without, and in the letters it is asked for by.
		{"See |пример.рф/оплата| now", []string{"xn--e1afmkfd.xn--p1ai/оплата"}},
		{"See |ПРИМЕР.РФ| or |xn--e1afmkfd.xn--p1ai|", []string{"xn--e1afmkfd.xn--p1ai", "xn--e1afmkfd.xn--p1ai"}},
		{"请看 |https://example.com/价格|。", []string{"example.com/价格"}},
		{"请访问|example.com|查看", []string{"example.com"}},
		{"|例え.jp|", []string{"xn--r8jz45g.jp"}},
		// The full stop of Chinese and Japanese is a dot in a host, and ends a sentence elsewhere.
		{"|https://example。com/a| or |www．example｡com|", []string{"example.com/a", "example.com"}},
		{"请访问|example.com|。谢谢", []string{"example.com"}},
		{"请看|https://example.com|。请看|https://example.com/价格|。谢谢", []string{"example.com", "example.com/价格"}},
		{"请看|https://localhost|。谢谢", []string{"localhost"}},
		// What only looks like one, and a file whose name ends as a host's does.
		{"e.g. 3.50 or 1.299,00, z.B. v.2, a.m. and/or Mr.X, node.js: http:// :// ... .com 10.12.2026", nil},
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
// the engine with it. Each of these would take many minutes if a sign were looked at for each
// other.
func TestLinksTakeTimeByTheLengthOfTheText(t *testing.T) {
	t.Parallel()
	for name, part := range map[string]string{
		"names without an ending": "a.b/", "links in links": "https://a/", "local parts": "a@", "dots": ".a", "brackets": "a.com/)",
		"another script": "例え.", "hosts": "example.com,", "ports": "a.b:1", "one word": "a", "stops behind one": "!",
		"wide dots": "例。", "hosts that end early": "a.com-", "links in Markdown": "a.com/](", "schemes": "http:", "servers": "1.2.3.4/a](",
	} {
		const size = 1 << 19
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
	f.Add("a.com://b a.com-x a.com@ a.me+b@c.com 例。com/价。x mailto:?to=a https:1.2.3.4/x](a.com/y www.a a.com에서")
	f.Add("见https://a.com/b【x】c a.com【y】z https://a.com/b[1】c mailto:a@b.com《x》 https://【a.com】/b")
	f.Fuzz(func(t *testing.T, text string) {
		at := 0
		links, marked := mailtext.Links(text), false
		for _, l := range links {
			if l.From < at || l.To <= l.From || l.To > len(text) || l.Key == "" {
				t.Fatalf("a link from %d to %d with the key %q, behind one to %d", l.From, l.To, l.Key, at)
			}
			at = l.To
			if again := mailtext.Links(text[l.From:l.To]); len(again) != 1 || again[0].Key != l.Key {
				t.Errorf("%q has the key %q, and by itself the links %+v", text[l.From:l.To], l.Key, again)
			}
			marked = marked || mailtext.WithoutMarks(text[l.From:l.To]) != text[l.From:l.To]
		}
		// None ends elsewhere without the marks, unless one of their kind stands right behind its scheme.
		plain := mailtext.WithoutMarks(text)
		if !marked && !slices.EqualFunc(links, mailtext.Links(plain), func(a, b mailtext.Link) bool { return a.Key == b.Key }) {
			t.Errorf("%q has the links %+v, and as a stranger's text, %q, %+v", text, links, plain, mailtext.Links(plain))
		}
	})
}
