package pagecharset_test

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding/htmlindex"

	"github.com/crewlet/crewlet/internal/pagecharset"
)

// first are more bytes than those in which browsers look for a <meta> whatever stands there.
var first = strings.Repeat("x", 1_024)

// holds that a page is in set by its name for it, or has none where set is nothing.
func holds(t *testing.T, page, set string) {
	t.Helper()
	got := pagecharset.Find("", []byte(page))
	if set == "" {
		if got.Named {
			t.Errorf("%.90q is in %s, want no name for a set", page, got.Set)
		}
		return
	}
	if got.Set != set || !got.Named {
		t.Errorf("%.90q is in %s (by its name %v), want %s", page, got.Set, got.Named, set)
	}
}

// A META NAMES THE SET OF ITS PAGE IN EACH WAY THAT BROWSERS READ, and in no other. Many a page has
// one of the loose ways, which no reader of header lines takes. Every row is what Chromium 160 says.
//
// Mutation: read a content as a header line is read, or take it without its http-equiv; let the
// first of two attributes count, or the content beside a charset that names nothing; leave out a
// character reference, or one of the signs that browsers pass over.
func TestAMetaNamesTheSetOfItsPage(t *testing.T) {
	t.Parallel()
	for meta, want := range map[string]string{
		"charset=koi8-r":          "koi8-r",
		"CharSet=\" KOI8-R\r\n\"": "koi8-r",
		"charset = 'koi8-r'/":     "koi8-r",
		"/charset=koi8-r":         "koi8-r",
		"x'charset=koi8-r":        "",
		"charset=koi8-r/":         "",
		"charset=koi8\x00-r":      "",
		"charset":                 "",
		"name=charset":            "",
		"charset=&#107;oi8&#45r":  "koi8-r",
		"charset=koi8&hyphen;r":   "",

		// The last of two counts, and one that names nothing does too.
		"charset=big5 charset=koi8-r":                                             "koi8-r",
		"charset=koi8-r charset=x-none":                                           "",
		"charset='' http-equiv=content-type content='charset=koi8-r'":             "",
		"http-equiv=content-type content='charset=koi8-r' charset=x-none":         "",
		"http-equiv=content-type content='charset=big5' charset=koi8-r":           "koi8-r",
		"http-equiv=content-type content='charset=big5' content='charset=koi8-r'": "koi8-r",
		"http-equiv=content-type content='charset=big5' content=text/html":        "",

		"content='charset=koi8-r'":                                          "",
		"content='charset=koi8-r' http-equiv=refresh":                       "",
		"content='charset=koi8-r' http-equiv=Content-Type":                  "koi8-r",
		"content='charset=koi8-r' http-equiv='content-type '":               "",
		"http-equiv=content-type http-equiv=refresh content=charset=koi8-r": "koi8-r",
	} {
		holds(t, "<meta "+meta+">", want)
	}
	for content, want := range map[string]string{
		"text/html; charset=koi8-r":                 "koi8-r",
		"text/html charset=koi8-r":                  "koi8-r",
		"text/html, charset=koi8-r":                 "koi8-r",
		"text/html;; charset=koi8-r":                "koi8-r",
		"text/html;charset=koi8-r; foo":             "koi8-r",
		"text/html;CharSet\t=\n'koi8-r' utf-8":      "koi8-r",
		"text/html;charset\x01=\x0b\x1fkoi8-r\x02x": "koi8-r",
		"text/html;charset=koi8-r'":                 "koi8-r",
		"text/html;charset='koi8-r":                 "",
		"text/html;charset=' koi8-r '":              "koi8-r",
		"text/html;charset=&quot;koi8-r&quot;":      "koi8-r",
		"text/html;charset=&quotkoi8-r&quot":        "",
		"text/html;charset=koi8-r&quot=x":           "",
		"text/html;charset=koi8-r&quot x":           "koi8-r",
		"text/html;charset=;koi8-r":                 "",
		"a charset of; charset charset=koi8-r bar":  "koi8-r",
		"text/html;charset=":                        "",
		"text/html;char\u017fet=koi8-r":             "", // whose long s is no s
		"text/html;charset=koi8-r\u00a0":            "",
		"text/html":                                 "",
	} {
		holds(t, `<meta http-equiv=content-type content="`+content+`">`, want)
	}
}

// A NAME COUNTS WHERE BROWSERS FIND ONE, which is not wherever a page has it: they look before they
// read the page, and stop. Every row is what Chromium 160 says.
//
// Mutation: look through the first bytes alone, or past a tag behind them that no head holds; take
// what stands in a comment or a text, or leave out what stands in a <template> or a <noscript>; stop
// at a name that stands for no set.
func TestANameCountsWhereBrowsersFindIt(t *testing.T) {
	t.Parallel()
	const meta, other = "<meta charset=koi8-r>", "<meta charset=big5>"
	for page, want := range map[string]string{
		"<p>" + meta + other:                                            "koi8-r",
		"<meta charset=x-none>" + meta:                                  "koi8-r",
		"<!--" + other + "-->" + meta:                                   "koi8-r",
		"<!-->" + meta + "-->":                                          "koi8-r",
		"<script>'" + other + "'</script>" + meta:                       "koi8-r",
		"<script><!-- < <script></script>" + other + "</script>" + meta: "koi8-r",
		"<title>" + other + "</title>" + meta:                           "koi8-r",
		"<style>" + other + "</style>" + meta:                           "koi8-r",
		"<svg><title>" + other + "</title></svg>" + meta:                "koi8-r",
		"<p title='" + other + "'>" + meta:                              "koi8-r",
		"</meta charset=big5><metadata charset=big5>" + meta:            "koi8-r",
		"<noscript>" + meta + "</noscript>" + other:                     "koi8-r",
		"<template>" + meta + "</template>" + other:                     "koi8-r",
		"<plaintext>" + meta:                                            "",

		first + meta:                "koi8-r",
		first + "<p>" + meta:        "",
		first + "</head>" + meta:    "",
		first + "<template>" + meta: "",
		first + "<head><link><base><object></object><noscript></noscript>" + meta:     "koi8-r",
		"<html><head><style>" + first + "</style><title>" + first + "</title>" + meta: "koi8-r",
		"<p>" + first[:1_020] + meta: "koi8-r",
		"<p>" + first[:1_021] + meta: "",
		"<svg></svg>" + first + meta: "",
	} {
		holds(t, page, want)
	}
}

// AN XML DECLARATION COUNTS WHERE NO META DOES, and only at the first byte of its page. Every row is
// what Chromium 160 says.
//
// Mutation: pass over it, take it behind a blank, or let it count for more than a <meta>.
func TestAnXMLDeclarationNamesTheSetOfItsPage(t *testing.T) {
	t.Parallel()
	for page, want := range map[string]string{
		`<?xml version="1.0" encoding="koi8-r"?><p>`:                   "koi8-r",
		"<?xml encoding\n= 'KOI8-R' standalone='yes'?>":                "koi8-r",
		`<?xml encoding="koi8-r">`:                                     "koi8-r",
		`<?xml encoding="koi8-r"?>` + "<meta charset=x-none>":          "koi8-r",
		`<?xml encoding="koi8-r"?>` + "<meta charset=big5>":            "big5",
		`<?xml encoding="koi8-r"?><p>` + first + "<meta charset=big5>": "koi8-r",
		` <?xml encoding="koi8-r"?>`:                                   "",
		`<?XML encoding="koi8-r"?>`:                                    "",
		`<?xml encoding=koi8-r?>`:                                      "",
		`<?xml encoding=" koi8-r"?>`:                                   "",
		`<?xml encoding="koi8-r?>`:                                     "",
		`<?xml encoding="koi8-r"`:                                      "",
		`<?xml encoding="x-none"?>`:                                    "",
	} {
		holds(t, page, want)
	}
}

// A NAME STANDS FOR THE SET THAT BROWSERS READ IT AS, which is another one for some, and for none
// where they would show nothing of the page.
//
// Mutation: take a name as the library does, which forgives a sign that no browser does, or hand out
// a set that nobody reads; read a page in UTF-16 that says so in ASCII.
func TestANameStandsForASet(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"koi8-r": "koi8-r", " KOI8-R\t": "koi8-r", "latin1": "windows-1252", "us-ascii": "windows-1252", "utf8": "utf-8", "sjis": "shift_jis",
		"utf-16": "utf-16le", "UTF-16BE": "utf-16be", "x-user-defined": "x-user-defined",
		"hz-gb-2312": "", "iso-2022-kr": "", "replacement": "", "utf-7": "", "ibm437": "", "x-none": "", "": "", "koi8 r": "",
		"\u212aoi8-r": "", "\u00a0koi8-r": "", "koi8-r\v": "",
	} {
		set := pagecharset.Known(name)
		if set != want {
			t.Errorf("%q stands for %q, want %q", name, set, want)
		}
		if _, err := htmlindex.Get(set); set != "" && err != nil {
			t.Errorf("%q stands for %q, which no library reads: %v", name, set, err)
		}
	}
	for name, want := range map[string]string{"utf-16": "utf-8", "utf-16be": "utf-8", "x-user-defined": "windows-1252"} {
		if got := pagecharset.Find("", []byte("<meta charset="+name+">\xe9")); got.Set != want || !got.Named {
			t.Errorf("a page that says %s is in %s, want %s", name, got.Set, want)
		}
	}
}

// WHAT IS BESIDE A PAGE COUNTS FOR MORE THAN WHAT IT SAYS ITSELF, and a mark of the byte order for
// more than its header. A name that is not gone by is told.
//
// Mutation: go by a header that no browser knows, or by the markup in spite of one; look at no mark,
// or at none beside a header; tell no other name.
func TestWhatIsBesideAPageCountsForMore(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ header, page, set, other string }{
		{"koi8-r", "<meta charset=big5>\xc1", "koi8-r", ""},
		{" KOI8-R ", "\xc1", "koi8-r", ""},
		{" ", "<meta charset=big5>\xc1", "big5", ""},
		{"x-none", "<meta charset=big5>\xc1", "big5", "x-none"},
		{"ibm037", "plain", "utf-8", "ibm037"},
		{"us-ascii", "gr\u00fcn", "windows-1252", ""},

		{"", "\xef\xbb\xbf<meta charset=big5>", "utf-8", ""},
		{"big5", "\xef\xbb\xbfx", "utf-8", "big5"},
		{"iso-8859-1", "\xef\xbb\xbfx", "utf-8", ""},
		{"utf-8", "\xff\xfex\x00", "utf-16le", "utf-8"},
		{"", "\xfe\xff\x00x", "utf-16be", ""},
		{"", "<\x00?\x00x\x00m\x00l\x00", "utf-16le", ""},
		{"", "\x00<\x00?\x00x\x00m\x00l", "utf-16be", ""},
		{"koi8-r", "<\x00?\x00x\x00m\x00l\x00", "koi8-r", ""},
	} {
		got := pagecharset.Find(c.header, []byte(c.page))
		if got.Set != c.set || got.Other != c.other {
			t.Errorf("%q with the header %q is in %s beside %q, want %s beside %q", c.page, c.header, got.Set, got.Other, c.set, c.other)
		}
	}
}

// WHERE ANOTHER PROGRAM MAY READ A PAGE OTHERWISE IS TOLD: one may go by a name that browsers don't.
//
// Mutation: tell of each name, tell of none that stands for no set, or of none that stands too late.
func TestANameThatIsNotGoneByIsTold(t *testing.T) {
	t.Parallel()
	for page, want := range map[string]string{
		"<meta charset=koi8-r><meta charset=big5>\xc1":              "big5",
		"<meta charset=koi8-r><meta charset=big5>":                  "", // since it reads alike in both
		"<meta charset=koi8-r><meta charset=iso-2022-jp>\x1b$B":     "iso-2022-jp",
		"<meta charset=koi8-r><meta charset=' KOI8-R'>\xc1":         "",
		"<meta charset=koi8-r><meta charset=utf-7>":                 "utf-7",
		"<meta charset=x-none><meta charset=koi8-r>":                "x-none",
		"<meta charset=iso-2022-kr><meta charset=koi8-r>":           "iso-2022-kr", // of which browsers show nothing
		"<meta charset=utf-8><meta charset=latin1>gr\u00fcn":        "",
		"<meta charset=latin1><meta charset=utf-8>gr\xfcn":          "",
		`<?xml encoding="koi8-r"?><meta charset=big5>` + "\xc1":     "koi8-r",
		"<p>" + first + "<meta charset=iso-2022-jp>\x1b$B":          "iso-2022-jp",
		"<p>" + first + "<meta charset=koi8-r>":                     "",
		"<svg><![CDATA[><meta charset=big5>]]><meta charset=utf-8>": "<![CDATA[",
	} {
		if got := pagecharset.Find("", []byte(page)).Other; got != want {
			t.Errorf("%.90q may be read by the name %q, want %q", page, got, want)
		}
	}
}

// A PAGE THAT NAMES NO SET IS TAKEN FOR THE ONE IT IS MOST LIKELY IN, and said to be: browsers guess
// too, each in its own way.
//
// Mutation: go by the first letter alone, or by no name that stands too late; let one in iso-2022-jp
// count there, in which the page's tags could be letters; garble UTF-8 that says windows-1252.
func TestWhatAPageIsTakenFor(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		page, set string
		named     bool
	}{
		{"", "utf-8", false},
		{"caf\u00e9", "utf-8", false},
		{"caf\xe9", "windows-1252", false},
		{"\xe9 caf\u00e9 caf\u00e9", "utf-8", false},
		{"caf\u00e9 \xe9\xe9", "windows-1252", false},
		{"<p>" + first + "<meta charset=koi8-r>\xc1", "koi8-r", false},
		{"<p>" + first + "<meta charset=koi8-r>caf\u00e9", "utf-8", false},
		{"<p>" + first + "<meta charset=iso-2022-jp>\xe9", "windows-1252", false},
		{"<meta charset=latin1>caf\u00e9", "utf-8", true},
		{"<meta charset=latin1>caf\xe9", "windows-1252", true},
	} {
		if got := pagecharset.Find("", []byte(c.page)); got.Set != c.set || got.Named != c.named {
			t.Errorf("%.90q is taken for %s (by its name %v), want %s (%v)", c.page, got.Set, got.Named, c.set, c.named)
		}
	}
}

// A TEXT THAT IS NO PAGE SAYS ITS SET BY NO META, which is a quote of a page's.
//
// Mutation: read one as a page, or pass over its XML declaration.
func TestInWhichSetATextIs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ header, text, want string }{
		{"koi8-r", `<?xml encoding="big5"?>` + "\xc1", "koi8-r"},
		{"", `<?xml encoding="koi8-r"?>` + "\xc1", "koi8-r"},
		{"x-none", "<meta charset=koi8-r>\xc1", "windows-1252"},
		{"", "<meta charset=koi8-r>\u00c1", "utf-8"},
		{"koi8-r", "\xff\xfex\x00", "utf-16le"},
	} {
		if got := pagecharset.FindText(c.header, []byte(c.text)); got != c.want {
			t.Errorf("%q with the header %q is in %s, want %s", c.text, c.header, got, c.want)
		}
	}
}
