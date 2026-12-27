package mailread_test

import (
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
		{"a row whose cells stand in boxes", `<table><tr><td><p>a</p><td><p>b</p></table>`, "a | b"},

		{"text that keeps its blanks", "<pre>a   b\r\n  c</pre>d  e", "a   b\n  c\n\nd e"},
		{"a style that keeps them", "<p style='white-space:pre-wrap'>a   b</p><pre><b style='white-space:normal'>c   d</b></pre>", "a   b\n\nc d"},
		{"more blanks than any text needs", "<pre>a" + strings.Repeat(" ", 500) + "b</pre>", "a" + strings.Repeat(" ", 40) + "b"},

		{"a quote", `<blockquote>one<blockquote>two</blockquote></blockquote>three`, "> one\n>\n> > two\n\nthree"},

		{"a picture with words", `see <img alt="the plan"> here`, "see \u27e6picture: the plan\u27e7 here"},
		{"a picture without", `<img src=x>`, "\u27e6picture\u27e7"},
		{"a picture by its other name", `<image alt="the plan">`, "\u27e6picture: the plan\u27e7"},
		{"a picture that nobody sees", `a<img alt="" width=1 height=1>b`, "ab"},
		{"a picture with a story", `<img alt="` + strings.Repeat("a", 600) + `">`, "\u27e6picture: " + strings.Repeat("a", 499) + "\u2026\u27e7"},

		{
			"a form", `<input value=a><input placeholder=b><input type=image alt=c><input type=checkbox value=d><input type=hidden value=e>` +
				`<button>f</button><select><option>g<option>h</select><textarea>i  j</textarea>`,
			"a b \u27e6picture: c\u27e7 f\ng\nh\ni  j",
		},
		{
			"what is not shown at all", `<title>a</title><style>p{}b</style><script>c</script><!-- d --><noscript>e</noscript><![CDATA[f]]>g`, "eg",
		},
		{"a drawing", `a<svg><title>b</title><text>c</text></svg>d`, "ad \u27e6hidden, not shown: b c\u27e7"},
		{"a drawing that ends in its tag", `a<svg/><math/>b`, "ab"},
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

// TestAPageThatIsTooMuchSaysSo holds that what is not read of a page is said in the copy, and
// that its words stand there where only how they look can't be worked out.
func TestAPageThatIsTooMuchSaysSo(t *testing.T) {
	t.Parallel()
	const cut = "\u27e6cut, about "
	deep := strings.Repeat("<div>", 600) + "<p style='display:none'>the words</p>"
	if m := readPage(t, deep); !strings.Contains(m.Text, "\u27e6which of these words a person sees could not be worked out\u27e7\nthe words") ||
		signOf(m, mailread.SignBrokenPart).Count != 1 {
		t.Errorf("a page that is too deep reads as\n%s\nwith the signs %+v", m.Text, m.Signs)
	}
	long := "<p>before</p>" + strings.Repeat("<i></i>", 60_000) + "<p>behind</p>"
	if m := readPage(t, long); !strings.Contains(m.Text, "before") || strings.Contains(m.Text, "behind") || !strings.Contains(m.Text, cut) {
		t.Errorf("a page with too many tags reads as\n%s", m.Text)
	}
	rules := "<style>" + strings.Repeat("*{color:red}", 10_000) + "</style><p>before</p>" + strings.Repeat("<i>x</i>", 1_000)
	if m := readPage(t, rules); !strings.Contains(m.Text, "before") || !strings.Contains(m.Text, cut) {
		t.Errorf("a page with too many comparisons reads as\n%s", m.Text)
	}
	if m := readPage(t, rules+"<style>"+strings.Repeat("b{color:red}", 10)+"</style>"); signOf(m, mailread.SignBrokenPart).Count != 1 {
		t.Errorf("a page with too many rules has the signs %+v", m.Signs)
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
		!strings.Contains(m.Text, "\u27e6cut, about 20 KB more\u27e7") {
		t.Errorf("reads as\n%s", m.Text)
	}
}
