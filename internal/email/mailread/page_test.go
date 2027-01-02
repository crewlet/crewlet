package mailread_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestHowAPageReadsAsText holds that a page reads as a person sees it: the same words on the
// same lines, in the order they stand in, with the signs of lists, tables and quotes.
func TestHowAPageReadsAsText(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, page, text string }{
		{"words that go on over tags", `<b>pay</b>ment <i> of </i>` + "\r\n" + `<u>the</u> bi<wbr>ll`, "payment of the bill"},
		{"blanks that do not break", `<p>a&nbsp;&nbsp; b</p>`, "a b"},
		{"line ends", `one<br>two<br><br>three</br>four`, "one\ntwo\n\nthree\nfour"},
		{"boxes", `one<div>two</div>three<h2>four</h2>five`, "one\ntwo\nthree\n\nfour\n\nfive"},
		{"paragraphs", `<p>one<p>two<p style="margin:0">three<p style="margin:0">four`, "one\n\ntwo\n\nthree\nfour"},
		{"a paragraph with nothing but a blank, as Word has it", `<div>one</div><div>&nbsp;</div><div>two</div>`, "one\n\ntwo"},
		{"a line that is drawn", `one<hr>two`, "one\n\ntwo"},

		{"a list", `<ul><li>one<li>two<ul><li>three</ul></ul>`, "- one\n- two\n  - three"},
		{"a list with numbers", `<ol start=9><li>one<li><p>two</p><li>three</ol>`, "9. one\n\n10. two\n\n11. three"},
		{"a list in one with numbers", `<ol><li>one<ol><li>two</ol><li>three</ol>`, "1. one\n  1. two\n2. three"},
		{"an item without a list", `<li>one`, "- one"},
		{"an item without words", `<ul><li><li>two</ul>`, "- two"},

		{"a table", `<table><tr><th>a<th>b<tr><td>1<td>2</table>`, "a | b\n1 | 2"},
		{"a table with an empty cell", `<table><tr><td>a<td><td>c<tr><td>1<td>2<td></table>`, "a |  | c\n1 | 2"},
		{"a table with a cell of two lines", `<table><tr><td>a<br>b<td>c</table>`, "a\nb\nc"},
		{"a table that only puts things in their place", `<table><tr><td><table><tr><td>a<td>b</table><tr><td>c</table>`, "a | b\nc"},
		{"a row whose cells stand in boxes", `<table><tr><td><p>a</p><td><p>b</p></table>c`, "a | b\n\nc"},
		{"a row with hidden words", `<table><tr><td><i hidden>x</i><td>a<td>b</table>`, "\u27e6hidden, not shown: x\u27e7\n | a | b"},

		{"text that keeps its blanks", "<pre>a   b\r\n  c</pre>d  e", "a   b\n  c\n\nd e"},
		{"a style that keeps them", "<p style='white-space:pre-wrap'>a   b</p><pre><b style='white-space:normal'>c   d</b></pre>", "a   b\n\nc d"},
		{
			"more blanks than any text needs", "<pre>a" + strings.Repeat(" ", 500) + "b" + strings.Repeat(" ", 30) + "c</pre>",
			"a" + strings.Repeat(" ", 40) + "b" + strings.Repeat(" ", 30) + "c",
		},

		{"a quote", `<blockquote>one<blockquote>two</blockquote></blockquote>three`, "> one\n>\n> > two\n\nthree"},

		{"a picture with words", `see<img alt="the plan">here`, "see \u27e6picture: the plan\u27e7 here"},
		{"a picture without", `<img src=x>here`, "\u27e6picture\u27e7 here"},
		{"a picture by its other name", `<image alt="the plan">`, "\u27e6picture: the plan\u27e7"},
		{"a picture that nobody sees", `a<img alt="" width=1 height=1>b`, "ab"},
		{"a picture with a story", `<img alt="` + strings.Repeat("a", 600) + `">`, "\u27e6picture: " + strings.Repeat("a", 499) + "\u2026\u27e7"},

		{
			"a form", `<input value=a><input placeholder=b><input type=image alt=c><input type=checkbox value=d><input type=hidden value=e>` +
				`<button>f</button><select><option>g<option>h</select><textarea>i  j</textarea>`,
			"a b \u27e6picture: c\u27e7 f\ng\nh\ni  j",
		},
		{
			"what is not shown at all", `<title>a</title>1<style>p{}b</style>2<script>c</script>3<!-- d --><noscript>e</noscript><![CDATA[f]]>g`, "123eg",
		},
		{"a script in a script, behind a sign that is no tag's", `a<script><!-- b < c <script></script>d</script>e`, "ae"},
		{
			"other pages in it", `a<iframe src=x></iframe>b<embed src=x>c<object data=" data:text/html,x"></object>d<object data=x>e</object><embed hidden><frame>`,
			"a \u27e6a page in a frame, which was not read\u27e7 b \u27e6a page in a frame, which was not read\u27e7 c \u27e6a page in a frame, which was not read\u27e7 de",
		},
		{"a drawing", `a<svg><title>b</title><text>c</text></svg>d`, "ad \u27e6hidden, not shown: b c\u27e7"},
		{"a drawing that ends in its tag", `a<svg/><math/>b`, "ab"},
		{"a style in a drawing that ends in its tag", `a<svg><style/></svg><math><style/></math>b`, "ab"},
		{"text behind a tag that has no end", `a<textarea>b<p>c`, "a\nb<p>c"},
		{"nothing", ``, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := readPage(t, c.page)
			if c.text == "" {
				if !strings.HasSuffix(m.Text, "\u27e6text, which is empty\u27e7") {
					t.Errorf("reads as\n%s", m.Text)
				}
				return
			}
			if got := textOf(t, m); got != c.text {
				t.Errorf("reads as\n%s\nand not as\n%s", got, c.text)
			}
		})
	}
}

// TestADoctypeCounts holds that a page is read by the rules it asks for: by those of today a
// table ends the paragraph before it, and by the older ones it stands in it.
func TestADoctypeCounts(t *testing.T) {
	t.Parallel()
	const page = `<p style="display:none">x<table><tr><td>the table</table>`
	if got := textOf(t, readPage(t, page)); got != "\u27e6hidden, not shown: x the table\u27e7" {
		t.Errorf("without a doctype it reads as\n%s", got)
	}
	if got := textOf(t, readPage(t, "<!-- x --><!DOCTYPE html>"+page)); got != "\u27e6hidden, not shown: x\u27e7\nthe table" {
		t.Errorf("with one it reads as\n%s", got)
	}
}

// missing is how many KiB of a message its copy says are missing.
func missing(t *testing.T, m mailread.Message) int {
	t.Helper()
	_, end, _ := strings.Cut(m.Text, "\u27e6cut, about ")
	var size float64
	var unit string
	if _, err := fmt.Sscanf(end, "%g %s more\u27e7", &size, &unit); err != nil {
		t.Errorf("the copy ends with %q: %v", m.Text[max(0, len(m.Text)-60):], err)
	}
	return int(size * map[string]float64{"KiB": 1, "MiB": 1024}[unit])
}

// TestWhatIsMissingIsCounted holds that the copy says how much of a text it lacks, wherever
// the text was cut: behind what may be read of a page, or behind what the copy holds.
func TestWhatIsMissingIsCounted(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("some words ", 270_000)    // 2,900 KB, past the 2,000 that are read
	page := strings.Repeat("some words<br>", 110_000) // 1,074 KB in tags and texts past those that are read
	for name, c := range map[string]struct {
		m    mailread.Message
		most int
	}{
		"a text":                 {readText(t, text), 2_900},
		"a page of one text":     {readPage(t, "<p>"+text), 2_900},
		"a page of many":         {readPage(t, page), 1_074},
		"a file":                 {mailread.Read(withFile("a.txt", []byte(text))), 2_900},
		"letters of two bytes":   {readText(t, "x"+strings.Repeat("\u00fc", 1_500_000)), 2_930},
		"a set that is not said": {mailread.Read([]byte("Subject: x\r\n\r\nx" + strings.Repeat("\u00fc", 1_500_000))), 2_930},
	} {
		if got := missing(t, c.m); got > c.most-50 || got < c.most-155 { // it is said to a tenth of a MiB
			t.Errorf("of %s with %d KB it says that %d are missing", name, c.most, got)
		}
		if strings.Contains(c.m.Text, "\u00c3") || strings.Contains(c.m.Text, "\ufffd") {
			t.Errorf("%s is read in another set, or cut in a letter", name)
		}
	}
}

// TestAPageThatIsTooMuchSaysSo holds that what is not read of a page is said in the copy, and
// that its words stand there where only how they look can't be worked out.
func TestAPageThatIsTooMuchSaysSo(t *testing.T) {
	t.Parallel()
	const cut = "\u27e6cut, about "
	deep := strings.Repeat("<div>", 600) + "<p style='display:none'>the words</p>and more"
	if m := readPage(t, deep); !strings.Contains(m.Text, "\u27e6which of these words a person sees could not be worked out\u27e7\nthe words\nand more") ||
		signOf(m, mailread.SignBrokenPart).Count != 1 {
		t.Errorf("a page that is too deep reads as\n%s\nwith the signs %+v", m.Text, m.Signs)
	}
	long := "<p>before</p>" + strings.Repeat("<i></i>", 60_000) + "<p>behind</p>"
	if m := readPage(t, long); !strings.Contains(m.Text, "before") || strings.Contains(m.Text, "behind") || !strings.Contains(m.Text, cut) {
		t.Errorf("a page with too many tags reads as\n%s", m.Text)
	}
	// A tag counts for more where many elements are open, since the parser looks through them.
	for open, whole := range map[int]bool{0: true, 500: false} {
		m := readPage(t, strings.Repeat("<div>", open)+strings.Repeat("<i></i>", 10_000)+"<p>behind</p>")
		if strings.Contains(m.Text, "behind") != whole || strings.Contains(m.Text, cut) == whole {
			t.Errorf("a page with 20,000 tags in %d others reads as\n%s", open, m.Text)
		}
	}
	// Of the source of a page 8 MB are looked at, whatever stands in them.
	if m := readPage(t, "<p>before</p><!--"+strings.Repeat("x ", 4<<20)+"--><p>behind</p>"); strings.Contains(m.Text, "behind") || !strings.Contains(m.Text, cut) {
		t.Errorf("a page with a long remark reads as\n%s", m.Text)
	}
	rules := "<style>" + strings.Repeat("*{color:red}", 10_000) + "</style><p>before</p>" + strings.Repeat("<i>x</i>", 1_000)
	if m := readPage(t, rules); !strings.Contains(m.Text, "before") || !strings.Contains(m.Text, cut) {
		t.Errorf("a page with too many comparisons reads as\n%s", m.Text)
	}
	// Behind the last rule that is read, or the last thing of another kind that a style can have
	// many of, one more hides nothing.
	for name, c := range map[string]struct {
		most   int
		before func(count int) string
		last   string
	}{
		"rules":  {9_999, func(n int) string { return "<style>" + strings.Repeat("b{color:red}", n) }, "p{display:none}"},
		"styles": {999, func(n int) string { return strings.Repeat("<style></style>", n) + "<style>" }, "p{display:none}"},
		// A rule in another one has a selector for each of those of that one.
		"rules in a list of selectors": {4_999, func(n int) string { return "<style>b" + strings.Repeat(",b", n-1) + "{i{color:red}}" }, "p{display:none}"},
		"words of variables": {99_998, func(n int) string { // each variable is one word more, and the last one two
			return "<style>:root{" + strings.Repeat("--a:"+strings.Repeat(",", 999)+";", n/1_000) + "--b:" + strings.Repeat(",", n%1_000-1) + "}"
		}, ":root{--c:none}p{display:var(--c)}"},
		"places with a variable": {9_999, func(n int) string {
			return "<style>:root{--a:a;--c:none}" + strings.Repeat("b{content:"+strings.Repeat("var(--a)", 99)+"}", n/99)
		}, "p{display:var(--c)}"},
	} {
		for count, hides := range map[int]bool{c.most: true, c.most + 1: false} {
			if name == "places with a variable" && !hides {
				count += 98
			}
			m := readPage(t, c.before(count)+c.last+"</style><p>the words</p>")
			if hidden := strings.Contains(m.Text, "\u27e6hidden, not shown: the words\u27e7"); hidden != hides || (signOf(m, mailread.SignBrokenPart).Count == 0) != hides {
				t.Errorf("behind %d %s one more counts: %t, with the signs %+v", count, name, hidden, m.Signs)
			}
		}
	}
	// A layer that is one too many is left out, and what stands in it counts as if it stood in none.
	for names, whole := range map[int]bool{2_000: true, 2_001: false} {
		m := readPage(t, "<style>"+strings.Repeat("@layer a"+strings.Repeat(".a", names-1)+";", 5)+"</style><p>the words</p>")
		if got := signOf(m, mailread.SignBrokenPart).Count == 0; got != whole {
			t.Errorf("a page with %d names of layers has the signs %+v", 5*names, m.Signs)
		}
	}
	// What nobody writes in a selector, a rule or a value is passed over.
	nest := func(depth int, inside string) string {
		return strings.Repeat("@media all{", depth) + inside + strings.Repeat("}", depth)
	}
	for sheet, hides := range map[string]bool{
		strings.Repeat("* ", 15) + "p{display:none}": false, strings.Repeat("p", 1) + strings.Repeat(".a", 8) + "{display:none}": true,
		"p" + strings.Repeat(".a", 9) + "{display:none}": false, nest(7, "p{display:none}"): true, nest(8, "p{display:none}"): false,
		"p{font-size:calc(" + strings.Repeat("(", 7) + "0px" + strings.Repeat(")", 7) + ")}": true,
		"p{font-size:calc(" + strings.Repeat("(", 8) + "0px" + strings.Repeat(")", 8) + ")}": false,
		"p{font-size:calc(0px" + strings.Repeat(" + 0px", 249) + ")}":                        true,
		"p{font-size:calc(0px" + strings.Repeat(" + 0px", 251) + ")}":                        false,
		"@media all" + strings.Repeat(" ", 4_000) + "{p{display:none}}":                      true,
		"@media all" + strings.Repeat(" ", 4_100) + "{p{display:none}}":                      false,
	} {
		m := readPage(t, "<style>"+sheet+"</style><p class=a>the words</p>")
		if hidden := strings.Contains(m.Text, "\u27e6hidden"); hidden != hides {
			t.Errorf("%.60s hides: %t", sheet, hidden)
		}
	}
	div := strings.Repeat("<div>", 15)
	for parts, hides := range map[int]bool{15: true, 16: false} {
		m := readPage(t, "<style>"+strings.Repeat("* ", parts)+"p{display:none}</style>"+div+"<p>the words</p>")
		if hidden := strings.Contains(m.Text, "\u27e6hidden"); hidden != hides {
			t.Errorf("a selector of %d parts hides: %t", parts+1, hidden)
		}
	}
}

// TestAPictureInAPageLeavesRoomForTheText holds that a file which stands in a page, where the
// address of a picture should, takes nothing of what may be read of its text.
func TestAPictureInAPageLeavesRoomForTheText(t *testing.T) {
	t.Parallel()
	picture := `<img alt="a" src="data:image/png;base64,` + strings.Repeat(strings.Repeat("iVBO", 19)+"\r\n", 150_000) + `">`
	if m := readPage(t, "<p>before</p>"+picture+"<p>behind</p>"); textOf(t, m) != "before\n\n\u27e6picture: a\u27e7\n\nbehind" {
		t.Errorf("reads as\n%s", m.Text)
	}
	// Such words that are none of a file are counted, wherever they stand.
	if m := readPage(t, "<p>before "+strings.Repeat("iVBO", 5_000)+" behind</p>"); !strings.Contains(m.Text, "before behind") ||
		!strings.Contains(m.Text, "\u27e6cut, about 19 KiB more\u27e7") {
		t.Errorf("reads as\n%s", m.Text)
	}
}
