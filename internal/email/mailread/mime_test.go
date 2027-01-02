package mailread_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// lines is a message by its lines.
func lines(lines ...string) []byte { return []byte(strings.Join(lines, "\r\n") + "\r\n") }

// textOf is the text of the copy, without the remarks and the subject before it.
func textOf(t *testing.T, m mailread.Message) string {
	t.Helper()
	if err := m.Validate(); err != nil {
		t.Error(err)
	}
	if m.Broken != "" {
		t.Fatalf("it is broken: %s", m.Broken)
	}
	_, text, ok := strings.Cut(m.Text, "\u27e6text\u27e7\n")
	if !ok {
		t.Fatalf("there is no text in\n%s", m.Text)
	}
	return text
}

// TestMailThatProgramsReadAlikeIsRead holds what is forgiven: mail that is written wrongly
// and that every program reads in the same way.
func TestMailThatProgramsReadAlikeIsRead(t *testing.T) {
	t.Parallel()
	mixed := "Content-Type: multipart/mixed; boundary=b"
	far := "<!--" + strings.Repeat("x", 1_024) + "-->" // as much as browsers look through before they read a page
	cases := []struct {
		name    string
		message []byte
		text    string
		signs   []mailread.SignKind
	}{
		{
			name: "no header line about the type", message: lines("Subject: x", "", "hello"),
			text: "hello",
		},
		{
			name: "a last boundary that is missing", message: lines(mixed, "", "--b", "", "one", "--b", "", "two"),
			text: "one\n\ntwo", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name: "no boundary at all", message: lines(mixed, "", "one", "two"),
			text: "one\ntwo", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name: "an inner last boundary that is missing",
			message: lines(mixed, "", "--b", "Content-Type: multipart/mixed; boundary=c", "", "--c", "", "one", "--b", "",
				"two", "--b--"),
			text: "one\n\ntwo", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name:    "text before the first part and behind the last",
			message: lines(mixed, "", "before", "--b", "", "one", "--b--", "behind"),
			text:    "one",
		},
		{
			name:    "an end that comes twice",
			message: lines(mixed, "", "--b", "", "one", "--b--", "", "--b--"),
			text:    "one",
		},
		{
			name: "a boundary with characters that ask for quotes",
			message: lines("Content-Type: multipart/mixed; boundary==_(a b)/?=:,c", "", "--=_(a b)/?=:,c", "", "one",
				"--=_(a b)/?=:,c--"),
			text: "one",
		},
		{
			name:    "a boundary with blanks behind it",
			message: lines("Content-Type: multipart/mixed; boundary=\"b \"", "", "--b  ", "", "one", "--b-- \t"),
			text:    "one",
		},
		{
			name: "a boundary that another one begins with",
			message: lines(mixed, "", "--b", "Content-Type: multipart/mixed; boundary=bb", "", "--bb", "", "one", "--bb",
				"", "two", "--bb--", "--b", "", "three", "--b--"),
			text: "one\n\ntwo\n\nthree",
		},
		{
			name:    "a part without an empty line before its text",
			message: lines(mixed, "", "--b", "one", "--b--"),
			text:    "one", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name:    "a part of header lines alone",
			message: lines(mixed, "", "--b", "Content-Type: text/html", "--b", "", "two", "--b--"),
			text:    "two",
		},
		{
			name: "a line that was a boundary further in",
			message: lines(mixed, "", "--b", "Content-Type: multipart/mixed; boundary=c", "", "--c", "", "one", "--c--", "--b", "",
				"--c", "two", "--b--"),
			text: "one\n\n--c\ntwo",
		},
		{
			name:    "a type that is none",
			message: lines("Content-Type: text", "", "one"),
			text:    "one",
		},
		{
			name:    "the same type twice",
			message: lines("Content-Type: text/plain; charset=utf-8", "Content-type: TEXT/PLAIN; Charset=\"utf-8\"", "", "one"),
			text:    "one",
		},
		{
			name:    "the same set twice",
			message: lines("Content-Type: text/plain; charset=UTF-8 (x); charset=utf-8", "", "one"),
			text:    "one",
		},
		{
			name:    "an encoding that nobody knows",
			message: lines("Content-Transfer-Encoding: 8bits", "", "one=3D"),
			text:    "one=3D", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name:    "a type with semicolons that part nothing",
			message: lines("Content-Type: text/plain;; charset=utf-8 ;", "", "gr\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a boundary with a comment, which no line but its own names",
			message: lines("Content-Type: multipart/mixed; boundary=a (c)", "", "--a (c)", "", "one", "-- a", "--ab", "--a (c)--"),
			text:    "one\n-- a\n--ab",
		},
		{
			name:    "a boundary with a character that is quoted",
			message: lines(`Content-Type: multipart/mixed; boundary="a\\b"`, "", `--a\b`, "", "one", `--a\b--`),
			text:    "one",
		},
		{
			name:    "a multipart that says it is encoded",
			message: lines(mixed, "Content-Transfer-Encoding: base64", "", "--b", "", "one", "--b--"),
			text:    "one", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name:    "base64 with other characters in it",
			message: lines("Content-Transfer-Encoding: BASE64", "", "b2!5", "l ", "IGFuZCB0d28="),
			text:    "one and two", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name:    "base64 with blanks between its lines",
			message: lines("Content-Transfer-Encoding: base64", "", "b25l ", "\tIHR3bw=="),
			text:    "one two",
		},
		{
			name:    "base64 of two texts",
			message: lines("Content-Transfer-Encoding: base64", "", "b25lIA==", "dHdv"),
			text:    "one two", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name:    "base64 without its padding",
			message: lines("Content-Transfer-Encoding: base64", "", "b25lIHR3bw"),
			text:    "one two", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name: "quoted-printable with an = that begins nothing",
			message: lines("Content-Transfer-Encoding: quoted-printable", "", "a=b =3d =  ", "c=20", "d  ", "e=",
				"f"),
			text: "a=b = c\nd\nef", signs: []mailread.SignKind{mailread.SignBrokenPart},
		},
		{
			name:    "a set that nobody knows, with text in UTF-8",
			message: lines("Content-Type: text/plain; charset=x-nonsense", "", "gr\u00fcn"),
			text:    "gr\u00fcn", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a set that nobody knows, with text in another",
			message: lines("Content-Type: text/plain; charset=x-nonsense", "", "gr\xfcn"),
			text:    "gr\ufffdn", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "no set, with text in an old one",
			message: lines("Content-Type: text/plain", "", "gr\xfcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says its set itself",
			message: lines("Content-Type: text/html", "", `<meta http-equiv="Content-Type" content="text/html; charset=windows-1251"><p>`+"\xcf\xf0\xe8\xe2\xe5\xf2"),
			text:    "\u041f\u0440\u0438\u0432\u0435\u0442",
		},
		{
			name:    "a page that says it in a line of its own",
			message: lines("Content-Type: text/html", "", `<META CHARSET="Windows-1251"><p>`+"\xcf\xf0\xe8\xe2\xe5\xf2"),
			text:    "\u041f\u0440\u0438\u0432\u0435\u0442",
		},
		{
			name:    "a page with a set in a comment",
			message: lines("Content-Type: text/html", "", `<!-- charset=koi8-r --><p>gr`+"\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page with a set in its description",
			message: lines("Content-Type: text/html", "", `<meta name=description content="charset=ibm037"><p>gr`+"\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says a set that no browser knows",
			message: lines("Content-Type: text/html", "", `<meta charset=ibm037><p>gr`+"\u00fcn"),
			text:    "gr\u00fcn", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a page that says such a set as its type",
			message: lines("Content-Type: text/html", "", `<meta content="text/html; Charset = 'UTF-7'" http-equiv=Content-Type><p>gr+APw-n`),
			text:    "gr+APw-n", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a page that says such a set and then one that they know",
			message: lines("Content-Type: text/html", "", `<meta charset=utf-7><meta charset=windows-1251><p>`+"\xcf\xf0\xe8\xe2\xe5\xf2"),
			text:    "\u041f\u0440\u0438\u0432\u0435\u0442", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a page that says such a set far behind where it begins",
			message: lines("Content-Type: text/html", "", "<!--"+strings.Repeat("x", 2_000)+"--><meta charset=utf-7><p>gr\u00fcn"),
			text:    "gr\u00fcn", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a page that says such a set below a header that says another",
			message: lines("Content-Type: text/html; charset=utf-8", "", `<meta charset=utf-7><p>gr`+"\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that names no set where it should",
			message: lines("Content-Type: text/html", "", `<meta charset=" "><meta http-equiv=content-type content="text/html; charset='utf-7"><p>gr`+"\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says a set it can't be in",
			message: lines("Content-Type: text/html", "", `<meta charset=utf-16><p>gr`+"\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says its set far behind its first words",
			message: lines("Content-Type: text/html", "", "<p>\xcf\xf0\xe8\xe2\xe5\xf2"+far+"<meta charset=windows-1251><p>\xcf\xf0\xe8\xe2\xe5\xf2"),
			text:    "\u041f\u0440\u0438\u0432\u0435\u0442\n\n\u041f\u0440\u0438\u0432\u0435\u0442", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a page that says a set that no browser knows, and far behind one that they know",
			message: lines("Content-Type: text/html", "", "<meta charset=utf-7>"+far+"<meta charset=windows-1251><p>\xcf\xf0\xe8\xe2\xe5\xf2"),
			text:    "\u041f\u0440\u0438\u0432\u0435\u0442", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a page that says its set, and another far behind",
			message: lines("Content-Type: text/html", "", "<meta charset=windows-1251>"+far+"<meta charset=koi8-r><p>\xcf\xf0\xe8\xe2\xe5\xf2"),
			text:    "\u041f\u0440\u0438\u0432\u0435\u0442", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a page that says its set far behind a header that says another",
			message: lines("Content-Type: text/html; charset=utf-8", "", far+"<meta charset=windows-1251><p>gr\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page with a mark of the byte order that says another set",
			message: lines("Content-Type: text/html", "", "\xef\xbb\xbf<meta charset=windows-1251><p>gr\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says far behind a set it can't be in",
			message: lines("Content-Type: text/html", "", far+"<meta charset=utf-16be><p>gr\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says an old set, with text in UTF-8", // whose letters a browser garbles
			message: lines("Content-Type: text/html", "", "<meta charset=iso-8859-1><p>gr\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says a set without letters",
			message: lines("Content-Type: text/html", "", "<meta charset=x-user-defined><p>gr\xfcn"),
			text:    "gr\u00fcn",
		},
		{
			name:    "a page that says a set of which browsers show nothing",
			message: lines("Content-Type: text/html", "", far+"<meta charset=hz-gb-2312><p>gr\u00fcn"),
			text:    "gr\u00fcn", signs: []mailread.SignKind{mailread.SignUnknownSet},
		},
		{
			name:    "a mark of the byte order counts for more than the set",
			message: lines("Content-Type: text/plain; charset=windows-1252", "", "\xef\xbb\xbfgr\u00fcn"),
			text:    "gr\u00fcn",
		},
		{
			name: "text whose lines are to be joined",
			message: lines("Content-Type: text/plain; format=flowed; delsp=yes", "", "one wo ", "rd", " > not quoted", "> quo ",
				"> ted ", ">> dee ", "> > per", "-- ", "me"),
			text: "one word\n> not quoted\n> quoted\n> > deeper\n--\nme",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read(c.message)
			if got := textOf(t, m); got != c.text {
				t.Errorf("reads as\n%s\nand not as\n%s", got, c.text)
			}
			var signs []mailread.SignKind
			for _, s := range m.Signs {
				signs = append(signs, s.Kind)
			}
			if !slices.Equal(signs, c.signs) {
				t.Errorf("has the signs %q, and not %q", signs, c.signs)
			}
		})
	}
}

// TestInWhichSetAPageIsRead holds that a page is read in the set that browsers read it in
// ([pagecharset.Find]), and that the checks are told once of each that another program may read in
// another one.
func TestInWhichSetAPageIsRead(t *testing.T) {
	t.Parallel()
	const none = "no sign"
	far := "<style>/*" + strings.Repeat("x", 1_024) + "*/</style>"
	for name, c := range map[string]struct{ header, page, text, sign string }{
		"the one that it says far behind":                                   {"", far + "<meta charset=koi8-r><p>gr\xfcn", "gr\u042dn", none},
		"the one that its header says":                                      {"; charset=koi8-r", "<meta charset=big5><p>gr\xfcn", "gr\u042dn", none},
		"one that only mail programs know":                                  {"; charset=ibm437", "<p>gr\x81n", "gr\u00fcn", "ibm437"},
		"the one that it says, below a header that only mail programs know": {"; charset=ibm437", "<meta charset=koi8-r><p>gr\xfcn", "gr\u042dn", "ibm437"},
		"the one that it says, below a header that nobody knows":            {"; charset=unknown-8bit", "<meta charset=koi8-r><p>gr\xfcn", "gr\u042dn", "unknown-8bit"},
		"the one of its XML declaration":                                    {"", `<?xml version="1.0" encoding="koi8-r"?><p>gr` + "\xfcn", "gr\u042dn", none},
		"the one of its mark, below a header that says another":             {"; charset=koi8-r", "\xef\xbb\xbf<p>gr\u00fcn", "gr\u00fcn", "koi8-r"},

		"one that names two":                  {"", "<meta charset=koi8-r><meta charset=big5><p>gr\xfcn", "gr\u042dn", "big5"},
		"one that names two, in ASCII":        {"", "<meta charset=koi8-r><meta charset=big5><p>green", "green", none},
		"one that names it too late":          {"", "<p>" + strings.Repeat("x", 1_024) + "<br><meta charset=koi8-r>gr\xfcn", strings.Repeat("x", 1_024) + "\ngr\u042dn", ""},
		"one that names none":                 {"", "<p>gr\xfcn", "gr\u00fcn", ""},
		"one that names none, in UTF-8":       {"", "<p>gr\u00fcn", "gr\u00fcn", none},
		"one in ASCII by its header, and not": {"; charset=us-ascii", "<p>gr\u00fcn", "gr\u00fcn", none},
		"one that says ten names":             {"", strings.Repeat("<meta charset=utf-7>", 9) + "<meta charset=x-none><p>green", "green", "utf-7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read(lines("Content-Type: text/html"+c.header, "", c.page))
			if got := textOf(t, m); got != c.text {
				t.Errorf("it reads as %q, and not as %q", got, c.text)
			}
			sign := none
			if s := signOf(m, mailread.SignUnknownSet); s.Count > 0 {
				sign = s.Example
			}
			if s := signOf(m, mailread.SignUnknownSet); sign != c.sign || s.Count > 1 {
				t.Errorf("it gives the sign %+v, and not %q once", s, c.sign)
			}
		})
	}
}

// TestALongWordIsNoFileWhereItIsText holds that what is taken out of a page for a file in base64
// changes neither where its set is looked for nor the letter beside it, and that nothing is taken out
// in a set in which signs of ASCII are letters.
func TestALongWordIsNoFileWhereItIsText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("A", 9_000)
	for name, c := range map[string]struct{ page, text, hidden string }{
		"a set is named too late behind it": {"<p title='data:image/png;base64," + long + "'>a</p><meta charset=koi8-r>gr\u00fcn", "a\n\ngr\u00fcn", ""},
		// Without it the next letter would take the backslash, and the style would go on behind the quote.
		"its first sign is half a letter": {"<meta charset=shift_jis><style>p{content:'\x81" + long + "\x81\\'}b{display:none}/*'}*/</style><p>a<b>b</b>", "", "b"},
		"it is a text in iso-2022-jp":     {"<meta charset=iso-2022-jp><p>\x1b$B" + strings.Repeat("FK", 4_500) + "\x1b(B", strings.Repeat("\u6a61", 4_500), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read(lines("Content-Type: text/html", "", c.page))
			if got := textOf(t, m); got != c.text && c.text != "" {
				t.Errorf("it reads as %.200q, and not as %.200q", got, c.text)
			}
			if got := signOf(m, mailread.SignNotShown).Example; got != c.hidden {
				t.Errorf("it hides %q, and not %q", got, c.hidden)
			}
		})
	}
}

// TestMailThatTwoProgramsReadApartIsBroken holds what is not forgiven: each of these is one
// message to one program and another one to the next.
func TestMailThatTwoProgramsReadApartIsBroken(t *testing.T) {
	t.Parallel()
	mixed := "Content-Type: multipart/mixed; boundary=b"
	cases := []struct {
		name    string
		message []byte
		reason  mailread.Reason
	}{
		{"a line end that is only half", []byte("Subject: x\r\n\r\none\ntwo\r\n"), mailread.BrokenAmbiguous},
		{"the other half", []byte("Subject: x\r\n\r\none\rtwo\r\n"), mailread.BrokenAmbiguous},
		{"a type given twice", lines("Content-Type: text/plain", "Content-Type: text/html", "", "x"), mailread.BrokenAmbiguous},
		{"a set given twice", lines("Content-Type: text/plain; charset=utf-8", "Content-Type: text/plain; charset=utf-7", "", "x"), mailread.BrokenAmbiguous},
		{
			"an encoding given twice",
			lines("Content-Transfer-Encoding: base64", "Content-Transfer-Encoding: 7bit", "", "x"),
			mailread.BrokenAmbiguous,
		},
		{"two sets in one line", lines("Content-Type: text/plain; charset=utf-8; charset=ibm037", "", "x"), mailread.BrokenAmbiguous},
		{"no boundary", lines("Content-Type: multipart/mixed", "", "--b", "", "x", "--b--"), mailread.BrokenAmbiguous},
		{"an empty boundary", lines("Content-Type: multipart/mixed; boundary=\"\"", "", "--", "", "x", "----"), mailread.BrokenAmbiguous},
		{
			"two boundaries", lines("Content-Type: multipart/mixed; boundary=a; boundary=b", "", "--b", "", "x", "--b--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary in pieces",
			lines("Content-Type: multipart/mixed; boundary*0=a; boundary*1=b", "", "--ab", "", "x", "--ab--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary said in two ways",
			lines("Content-Type: multipart/mixed; boundary*=us-ascii''a; boundary=b", "", "--b", "", "x", "--b--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary that begins with one further in",
			lines("Content-Type: multipart/mixed; boundary=bb", "", "--bb", mixed, "", "--b", "", "x", "--bb", "", "y", "--bb--"),
			mailread.BrokenAmbiguous,
		},
		{"a line that begins with a boundary and goes on", lines(mixed, "", "--b", "", "x", "--bc", "", "y", "--b--"), mailread.BrokenAmbiguous},
		{"a part behind the end", lines(mixed, "", "--b", "", "x", "--b--", "--b", "", "y", "--b--"), mailread.BrokenAmbiguous},
		{
			"one boundary for two that stand in one another",
			lines(mixed, "", "--b", mixed, "", "--b", "", "x", "--b--", "--b--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary that is the end of another",
			lines(mixed, "", "--b", "Content-Type: multipart/mixed; boundary=b--", "", "--b--", "", "x", "--b--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary with a blank and without quotes", lines("Content-Type: multipart/mixed; boundary=a b", "", "--a b", "", "x", "--a b--", "--a", "", "y", "--a--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary with a comment behind it", lines("Content-Type: multipart/mixed; boundary=a (c)", "", "--a (c)", "", "x", "--a (c)--", "--a", "", "y", "--a--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary with a comment right behind it", lines("Content-Type: multipart/mixed; boundary=a(c)", "", "--a", "", "x", "--a--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary that goes on behind its quotes", lines(`Content-Type: multipart/mixed; boundary="a"b`, "", "--a", "", "x", "--a--", `--"a"b`, "", "y", `--"a"b--`),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary with a backslash that changes nothing", lines(`Content-Type: multipart/mixed; boundary="a\b"`, "", `--a\b`, "", "x", `--a\b--`, "--ab", "", "y", "--ab--"),
			mailread.BrokenAmbiguous,
		},
		{
			"a boundary that is the end of one further in",
			lines("Content-Type: multipart/mixed; boundary=b--", "", "--b--", mixed, "", "--b", "", "x", "--b--"),
			mailread.BrokenAmbiguous,
		},
		{"a header line that is none", lines("Subject: x", "nonsense", "", "x"), mailread.BrokenHeader},
		{"half a header in a part", lines(mixed, "", "--b", "Content-Type: text/html", "nonsense", "", "x", "--b--"), mailread.BrokenHeader},
		{"no message", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read(c.message)
			if m.Broken != c.reason {
				t.Errorf("it is broken by %q, and not by %q:\n%s", m.Broken, c.reason, m.Text)
			}
			if err := m.Validate(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestTextsShareWhatIsRead holds that the pages and texts of a message, and its files that are
// texts, together get what one of them does.
func TestTextsShareWhatIsRead(t *testing.T) {
	t.Parallel()
	of := func(head, text string) mailread.Message {
		part := "--b\r\n" + head + "\r\n\r\n\u200b" + strings.Repeat(text+"\r\n", 200_000/(len(text)+2)) + "\r\n"
		return mailread.Read([]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n" + strings.Repeat(part, 100) + "--b--\r\n"))
	}
	for name, m := range map[string]mailread.Message{
		"texts": of("Content-Type: text/plain", "some words"), "pages": of("Content-Type: text/html", "<p>some words and some more, so that it is not the tags that end first"),
		"files": of("Content-Type: text/csv; name=a.csv", "some,words"),
	} {
		// Of 100 times 200 KB two megabytes are read, so eleven are begun. The character that each
		// begins with is counted where it is read.
		if n := signOf(m, mailread.SignNoWidth).Count; n != 11 {
			t.Errorf("%d of the %s are read", n, name)
		}
		// All but what the copy has is missing.
		if got := missing(t, m); got < 13_000 || got > 19_500 {
			t.Errorf("of the %s %d KiB are missing", name, got)
		}
		if n := strings.Count(m.Text, "text of file"); name == "files" && n > 1 {
			t.Errorf("%d files have a place in the copy", n)
		}
	}
}

// nested is a message whose parts stand levels deep in one another.
func nested(levels int) []byte {
	var b strings.Builder
	for i := range levels {
		fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=x%dx\r\n\r\n--x%dx\r\n", i, i)
	}
	b.WriteString("\r\nthe text\r\n")
	for i := levels - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "--x%dx--\r\n", i)
	}
	return []byte(b.String())
}

func TestAMessagePastALimitIsBroken(t *testing.T) {
	t.Parallel()
	parts := func(count int, part string) []byte {
		return []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n" + strings.Repeat("--b\r\n"+part+"\r\n", count) + "--b--\r\n")
	}
	// message is a message that is sent in base64 in another.
	message := func(text []byte) []byte {
		return []byte("Content-Type: message/rfc822\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" + string(text))
	}
	long := lines("Subject: x", "", strings.Repeat("a", mailread.MaxMessage/2))
	cases := []struct {
		name       string
		fits, past []byte
		reason     mailread.Reason
	}{
		{"levels", nested(mailread.MaxLevels), nested(mailread.MaxLevels + 1), mailread.BrokenTooDeep},
		{"parts", parts(mailread.MaxParts-1, "\r\nx"), parts(mailread.MaxParts, "\r\nx"), mailread.BrokenTooManyParts},
		{
			"files", parts(mailread.MaxFiles, "Content-Type: image/png\r\n\r\nx"),
			parts(mailread.MaxFiles+1, "Content-Type: image/png\r\n\r\nx"), mailread.BrokenTooManyFiles,
		},
		{
			"bytes", append([]byte("\r\n"), make([]byte, mailread.MaxMessage-2)...),
			append([]byte("\r\n"), make([]byte, mailread.MaxMessage-1)...), mailread.BrokenTooLong,
		},
		{"bytes of messages in one another", message(message(message(long))), message(message(message(message(long)))), mailread.BrokenTooLong},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if m := mailread.Read(c.fits); m.Broken != "" {
				t.Errorf("one within the limit is broken by %q", m.Broken)
			}
			if m := mailread.Read(c.past); m.Broken != c.reason {
				t.Errorf("one past the limit is broken by %q, and not by %q", m.Broken, c.reason)
			}
		})
	}
}

// TestTheLongestMessageHasRoomForOurOwnLine holds that a message as long as the server takes
// one is read with the line that the server puts on top of it.
func TestTheLongestMessageHasRoomForOurOwnLine(t *testing.T) {
	t.Parallel()
	const head = "Subject: x\r\n\r\n"
	ours := "Received: " + strings.Repeat("a", 987) + "\r\n"
	m := mailread.Read([]byte(ours + head + strings.Repeat("x", smtptalk.MaxMessage-len(head))))
	if m.Broken != "" || m.Header.Subject != "x" {
		t.Errorf("behind a line of %d bytes it is broken by %q", len(ours), m.Broken)
	}
}

// TestWhatAPersonSeesOfSeveralParts holds which of the parts of a message are its text.
func TestWhatAPersonSeesOfSeveralParts(t *testing.T) {
	t.Parallel()
	const plain, page = "Content-Type: text/plain\r\n\r\nplain", "Content-Type: text/html\r\n\r\n<p>page</p>"
	of := func(kind string, parts ...string) string {
		b := strings.Trim(strings.Map(func(c rune) rune {
			if c == '/' || c == ';' || c == ' ' || c == '=' || c == '"' {
				return -1
			}
			return c
		}, kind), "\r\n") + fmt.Sprint(len(parts))
		return "Content-Type: multipart/" + kind + "; boundary=" + b + "\r\n\r\n--" + b + "\r\n" +
			strings.Join(parts, "\r\n--"+b+"\r\n") + "\r\n--" + b + "--"
	}
	picture := "Content-Type: image/png\r\nContent-ID: <p>\r\nContent-Transfer-Encoding: base64\r\n\r\niVBORw0KGgo="
	named := "Content-Type: text/plain; name=notes.txt\r\n\r\nnotes"
	cases := []struct {
		name, message, text string
		files               []mailread.Kind
	}{
		{"the page of two ways to say it", of("alternative", plain, page), "page", nil},
		{"the page wherever it stands", of("alternative", page, plain), "page", nil},
		{"the last page of several", of("alternative", page, strings.Replace(page, "page", "last", 1)), "last", nil},
		{"the plain text where there is no page", of("alternative", plain, picture), "plain", []mailread.Kind{mailread.KindPicture}},
		{"the page with its pictures", of("alternative", plain, of("related", page, picture)), "page", []mailread.Kind{mailread.KindPicture}},
		{"the page behind its pictures", of("related", picture, page), "page", []mailread.Kind{mailread.KindPicture}},
		{"all of several texts", of("mixed", plain, picture, page), "plain\n\npage", []mailread.Kind{mailread.KindPicture}},
		{
			"a quote ends with its text", of("mixed", "\r\n> old", page),
			"page\n\n\u27e6quoted, which the writer says are earlier messages\u27e7\n> old", nil,
		},
		{
			"a page in a form that few programs show", of("alternative", page, "Content-Type: text/x-amp-html\r\n\r\n<p>page</p>"), "page", nil,
		},
		{
			"such a page that is attached", of("alternative", page, "Content-Disposition: attachment\r\nContent-Type: text/x-amp-html\r\n\r\n<html>"),
			"page", []mailread.Kind{mailread.KindDocument},
		},
		{
			"a named text is a file", of("mixed", plain, named), "plain\n\n\u27e6text of file 1\u27e7\nnotes",
			[]mailread.Kind{mailread.KindText},
		},
		{"a named text that is the only one is both", named, "notes", []mailread.Kind{mailread.KindText}},
		{
			"an attached page is a file", of("mixed", plain, "Content-Disposition: attachment\r\n"+page), "plain",
			[]mailread.Kind{mailread.KindDocument},
		},
		{
			"a disposition that nobody knows is a file", of("mixed", plain, "Content-Disposition: x\r\n"+page), "plain",
			[]mailread.Kind{mailread.KindDocument},
		},
		{
			"a disposition that is given twice", of("mixed", plain, "Content-Disposition: inline\r\nContent-Disposition: attachment; filename=a.js\r\n"+page),
			"plain", []mailread.Kind{mailread.KindScript},
		},
		{
			"the plain text beside a page without words", of("alternative", plain, "Content-Type: text/html\r\n\r\n<img src=x>"),
			"\u27e6picture\u27e7\n\n\u27e6the page has no words, this is the text beside it\u27e7\nplain", nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read([]byte("Subject: x\r\n" + c.message + "\r\n"))
			if got := textOf(t, m); got != c.text {
				t.Errorf("reads as\n%s\nand not as\n%s", got, c.text)
			}
			var kinds []mailread.Kind
			for _, f := range m.Files {
				kinds = append(kinds, f.Kind)
			}
			if !slices.Equal(kinds, c.files) {
				t.Errorf("has the files %q, and not %q", kinds, c.files)
			}
		})
	}
}

// TestTextsThatContradict holds when a plain text counts as one that says other things than
// the page beside it.
func TestTextsThatContradict(t *testing.T) {
	t.Parallel()
	read := func(plain, page string) mailread.Sign {
		m := mailread.Read(lines("Content-Type: multipart/alternative; boundary=b", "", "--b", "", plain, "--b",
			"Content-Type: text/html; charset=utf-8", "", page, "--b--"))
		return signOf(m, mailread.SignContradiction)
	}
	const page = `<p style="display:none">A preview</p><p>Dear Sam,</p><p>your parcel left our <b>ware</b>house on Monday. ` +
		`You can follow it <a href="https://parcels.example.com/1">here</a>.</p><img alt="Example Parcels">`
	same := []string{
		"Dear Sam,\r\n\r\nyour parcel left our warehouse on Monday. You can follow it here: https://click.example.com/aaa/bbb/ccc/ddd/eee",
		"DEAR SAM, your parcel left our warehouse. Example Parcels, a preview",
		"Dear Sam, your parcel left our warehouse on Monday. You can follow it here. Unsubscribe from this list",
		strings.Repeat("Unsubscribe ", 20),
		"",
	}
	for _, plain := range same {
		if s := read(plain, page); s.Count != 0 {
			t.Errorf("%q counts as another text: %+v", plain, s)
		}
	}
	other := "Dear Sam, please transfer the missing amount to our new account today."
	if s := read(other, page); s.Count != 1 || s.Example != "please transfer the missing amount new account today" {
		t.Errorf("%q gives the sign %+v", other, s)
	}
	// Five words, and more than a quarter of all of them, are what makes it another text.
	four, five := "Dear Sam, alpha beta gamma delta", "Dear Sam, alpha beta gamma delta epsilon"
	if a, b := read(four, page), read(five, page); a.Count != 0 || b.Count != 1 {
		t.Errorf("four other words give the sign %+v, and five %+v", a, b)
	}
	known := " Your parcel left our warehouse on Monday. You can follow it here. Example Parcels, a preview"
	if a, b := read(five+known+strings.Repeat(" parcel", 9), page), read(five+" zeta"+known, page); a.Count != 0 || b.Count != 1 {
		t.Errorf("a quarter of the words gives the sign %+v, and more %+v", a, b)
	}
	// Words that are none, and more hidden ones than the copy holds, do not end the comparison.
	for name, more := range map[string]string{
		"a word of nine thousand letters": "<p>" + strings.Repeat("Abcd1234", 1_100) + "</p>",
		"many hidden words":               strings.Repeat("<p hidden>"+strings.Repeat("hide ", 390)+"</p>x", 20),
	} {
		if s := read(other, page+more); s.Count != 1 {
			t.Errorf("beside %s another text gives the sign %+v", name, s)
		}
	}
	if s := read("\u8bf7\u628a\u94b1\u6c47\u5230\u65b0\u8d26\u6237", "<p>\u4f60\u597d\u4e16\u754c</p>"); s.Count != 1 {
		t.Errorf("a text without blanks gives the sign %+v", s)
	}
	// All of them together get no more of the reader's time than one page does.
	var b strings.Builder
	b.WriteString("Content-Type: multipart/alternative; boundary=b\r\n\r\n--b\r\nContent-Type: text/html\r\n\r\n<p>page\r\n")
	for range 100 {
		b.WriteString("--b\r\nContent-Type: text/x-amp-html\r\n\r\n" + strings.Repeat("<p>one two three four five", 2_000) + "\r\n")
	}
	if s := signOf(mailread.Read([]byte(b.String()+"--b--\r\n")), mailread.SignContradiction); s.Count < 20 || s.Count > 26 {
		t.Errorf("of 100 long texts %d were read to the end", s.Count)
	}
}
