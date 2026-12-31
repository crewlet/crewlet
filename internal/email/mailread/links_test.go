package mailread_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestALinkSaysWhereItLeads holds what stands behind the words of a link: the address that
// a browser would open, whatever the page makes it look like.
func TestALinkSaysWhereItLeads(t *testing.T) {
	t.Parallel()
	const elsewhere, mixed = mailread.SignLinkElsewhere, mailread.SignMixedLetters
	cases := []struct {
		name, page, text string
		sign             mailread.SignKind // the only one, or none
		example          string
	}{
		{
			"words", `<p>Read it <a href="https://example.com/a?b=c">here</a>, please.</p>`,
			"Read it here \u27e6link 1: https://example.com/a?b=c\u27e7, please.", "", "",
		},
		{
			"words that are the address", `<a href="https://example.com/a/">example.com/a</a>`,
			"example.com/a", "", "",
		},
		{
			"words that are an address of mail", `<a href="mailto:Sam@Example.com">Sam@example.com</a>`,
			"Sam@example.com", "", "",
		},
		{
			"words that differ in the case of a letter that counts", `<a href="https://example.com/aB">https://example.com/ab</a>`,
			"https://example.com/ab \u27e6link 1: https://example.com/aB\u27e7", "", "",
		},
		{
			"words that name another host", `<a href="https://example.net/login">www.example.com</a>`,
			"www.example.com \u27e6link 1: https://example.net/login\u27e7", elsewhere, "www.example.com opens example.net",
		},
		{
			"words that name another host among others", `<a href="https://example.net/">sign in at (https://example.com/login)!</a>`,
			"sign in at (https://example.com/login)! \u27e6link 1: https://example.net/\u27e7", elsewhere, "example.com opens example.net",
		},
		{
			"words that name a host of the same owner", `<a href="https://click.example.com/1">www.example.com</a>`,
			"www.example.com \u27e6link 1: https://click.example.com/1\u27e7", "", "",
		},
		{
			"words that name another host with a path", `<a href="https://example.net/">example.com/login</a>`,
			"example.com/login \u27e6link 1: https://example.net/\u27e7", elsewhere, "example.com opens example.net",
		},
		{
			"words that name another host with a hyphen and digits", `<a href="https://example.net/">my-shop24.com</a>`,
			"my-shop24.com \u27e6link 1: https://example.net/\u27e7", elsewhere, "my-shop24.com opens example.net",
		},
		{
			"words that name another host in letters with marks", `<a href="https://example.net/">` + "\u0939\u093f\u0928\u094d\u0926\u0940" + `.com</a>`,
			"\u0939\u093f\u0928\u094d\u0926\u0940.com \u27e6link 1: https://example.net/\u27e7", elsewhere, "xn--j2bd4cyah0f.com opens example.net",
		},
		{
			"words that name another host in capitals", `<a href="https://example.net/">EXAMPLE.COM</a>`,
			"EXAMPLE.COM \u27e6link 1: https://example.net/\u27e7", elsewhere, "example.com opens example.net",
		},
		{
			"words that name the host at another port", `<a href="https://example.com:8443/">example.com</a>`,
			"example.com \u27e6link 1: https://example.com:8443/\u27e7", "", "",
		},
		{
			"words that name an address of another host", `<a href="mailto:sam@example.net">sam@example.com</a>`,
			"sam@example.com \u27e6link 1: mailto:sam@example.net\u27e7", elsewhere, "example.com opens example.net",
		},
		{
			"words that name another IP address", `<a href="http://192.0.2.7/">http://198.51.2.7/</a>`,
			"http://198.51.2.7/ \u27e6link 1: http://192.0.2.7/\u27e7", elsewhere, "198.51.2.7 opens 192.0.2.7",
		},
		{
			"words that name another host with capitals", `<a href="https://example.net/">Example.Com</a>`,
			"Example.Com \u27e6link 1: https://example.net/\u27e7", elsewhere, "example.com opens example.net",
		},
		{
			"words that name another host as a file's name could", `<a href="https://example.net/">example.pl</a>`,
			"example.pl \u27e6link 1: https://example.net/\u27e7", elsewhere, "example.pl opens example.net",
		},
		{
			"words that are the name of the file", `<a href="https://example.net/a/setup.sh?raw=1">setup.sh</a>`,
			"setup.sh \u27e6link 1: https://example.net/a/setup.sh?raw=1\u27e7", "", "",
		},
		{
			"words that name another host with a wide dot", `<a href="https://example.net/">` + "example\uff0ecom" + `</a>`,
			"example\uff0ecom \u27e6link 1: https://example.net/\u27e7", elsewhere, "example.com opens example.net",
		},
		{
			"words that only look like a host", `<a href="https://example.net/">setup.sh, notes.md, done.Then this... 3.50 e.g</a>`,
			"setup.sh, notes.md, done.Then this... 3.50 e.g \u27e6link 1: https://example.net/\u27e7", "", "",
		},
		{
			"a picture whose words name another host", `<a href="https://example.net/"><img alt="www.example.com"></a>`,
			"\u27e6picture: www.example.com\u27e7 \u27e6link 1: https://example.net/\u27e7", elsewhere, "www.example.com opens example.net",
		},
		{
			"a host before an @", `<a href="https://www.example.com@example.net/">www.example.com</a>`,
			"www.example.com \u27e6link 1: https://example.net/\u27e7", elsewhere, "www.example.com opens example.net",
		},
		{
			"backslashes", `<a href="https:\\example.net\@www.example.com">x</a>`,
			`x ` + "\u27e6link 1: https://example.net\\@www.example.com\u27e7", "", "",
		},
		{
			"slashes that are missing", `<a href=" HTTPS:example.net:8443?x">x</a>`,
			"x \u27e6link 1: https://example.net:8443?x\u27e7", "", "",
		},
		{
			"no scheme", `<a href="//example.net/x">x</a>`,
			"x \u27e6link 1: https://example.net/x\u27e7", "", "",
		},
		{
			"line ends and tabs in the middle", "<a href=\"ht\ttps://exam\r\nple.net/\">x</a>",
			"x \u27e6link 1: https://example.net/\u27e7", "", "",
		},
		{
			"a host written in other ways", `<a href="https://%65xample&#46;NET./">x</a>`,
			"x \u27e6link 1: https://example.net/\u27e7", "", "",
		},
		{
			"a host in wide letters", `<a href="https://` + "\uff45xample\u3002\uff4eet" + `/">x</a>`,
			"x \u27e6link 1: https://example.net/\u27e7", "", "",
		},
		{
			"a host in other letters", `<a href="https://b` + "\u00fccher" + `.example/">b` + "\u00fccher" + `</a>`,
			"b\u00fccher \u27e6link 1: https://xn--bcher-kva.example/\u27e7", "", "",
		},
		{
			"a host in letters of two alphabets", `<a href="https://ex` + "\u0430" + `mple.com/">x</a>`,
			"x \u27e6link 1: https://xn--exmple-4nf.com/\u27e7", mixed, "ex\u0430mple.com",
		},
		{
			"such a host in the ASCII form", `<a href="https://xn--exmple-4nf.com/">x</a>`,
			"x \u27e6link 1: https://xn--exmple-4nf.com/\u27e7", mixed, "ex\u0430mple.com",
		},
		{
			"such a host in the text", `<p>Go to ex` + "\u0430" + `mple.com now. Mr.` + "\u0410" + `B</p>`,
			"Go to ex\u0430mple.com now. Mr.\u0410B", mixed, "ex\u0430mple.com",
		},
		{
			"a place in the page", `<a href="#top">up</a>`, "up", "", "",
		},
		{
			"the beginning of all links", `<base href="https://example.com/a/"><a href="../b">x</a> <a href="https://example.net">y</a>`,
			"x \u27e6link 1: https://example.com/b\u27e7 y \u27e6link 2: https://example.net\u27e7", "", "",
		},
		{
			"an address without a scheme behind a base that is written badly",
			`<base href=" https:\\e&Tab;xample.net\a\"><a href="www.example.com/login">www.example.com/login</a>`,
			"www.example.com/login \u27e6link 1: https://example.net/a/www.example.com/login\u27e7", elsewhere, "www.example.com opens example.net",
		},
		{
			"an address that can't be read behind a base", `<base href="https://example.net/"><a href="www.example.com/%zz">www.example.com/%zz</a>`,
			"www.example.com/%zz \u27e6link 1: https://example.net/www.example.com/%zz\u27e7", elsewhere, "www.example.com opens example.net",
		},
		{
			"the scheme of the base without a host", `<base href="https://example.net/a/b?c"><a href="https:www.example.com/login">www.example.com/login</a>`,
			"www.example.com/login \u27e6link 1: https://example.net/a/www.example.com/login\u27e7", elsewhere, "www.example.com opens example.net",
		},
		{
			"another scheme than that of the base", `<base href="https://example.net/"><a href="http:www.example.com/login">www.example.com/login</a>`,
			"www.example.com/login", "", "",
		},
		{
			"a host behind a base", `<base href="http://example.net:8080/a"><a href="\\example.com/b">x</a> <a href="https:/\example.com/c">y</a>`,
			"x \u27e6link 1: http://example.com/b\u27e7 y \u27e6link 2: https://example.com/c\u27e7", "", "",
		},
		{
			"steps up in a path", `<base href="http://example.net:8080/a/b/c?d#e"><a href="./../x/%2E%2e/y?../z">x</a> <a href="/../../w/..">y</a>`,
			"x \u27e6link 1: http://example.net:8080/a/y?../z\u27e7 y \u27e6link 2: http://example.net:8080/\u27e7", "", "",
		},
		{
			"a place in the page behind a base", `<base href="https://example.net/a/b?c#d"><a href="#top">up</a> <a href="?x">down</a> <a href="">here</a>`,
			"up \u27e6link 1: https://example.net/a/b?c#top\u27e7 down \u27e6link 2: https://example.net/a/b?x\u27e7 here \u27e6link 3: https://example.net/a/b?c\u27e7",
			"", "",
		},
		{
			"a second base, which counts for nothing", `<base><base href="/a/"><base href="https://example.net/"><a href="b">x</a>`,
			"x \u27e6link 1: b\u27e7", "", "",
		},
		{
			"a button that leads elsewhere",
			`<form action="https://example.com/in"><button formaction="https://example.net/">Sign in</button><input type=submit value=Go formaction="https://example.org/"></form>`,
			"Sign in \u27e6link 1: https://example.net/\u27e7 Go \u27e6link 2: https://example.org/\u27e7 \u27e6link 3: https://example.com/in\u27e7", "", "",
		},
		{
			"a socket", `<a href="wss://www.example.com@example.net/x">www.example.com</a>`,
			"www.example.com \u27e6link 1: wss://example.net/x\u27e7", elsewhere, "www.example.com opens example.net",
		},
		{
			"an address without a beginning", `<a href="b/c">x</a>`, "x \u27e6link 1: b/c\u27e7", "", "",
		},
		{
			"a script", `<a href="JavaScript:alert(1)">x</a>`, "x \u27e6link 1: JavaScript:alert(1)\u27e7", "", "",
		},
		{
			"the same address again",
			`<a href="https://example.com/1">a</a> <a href="https://example.com/2">b</a> <a href="https://example.com/1">c</a>`,
			"a \u27e6link 1: https://example.com/1\u27e7 b \u27e6link 2: https://example.com/2\u27e7 c \u27e6link 1\u27e7", "", "",
		},
		{
			"an address with blanks and brackets", `<a href="https://example.com/a b` + "\u27e7" + ` me">x</a>`,
			"x \u27e6link 1: https://example.com/a%20b%E2%9F%A7%20me\u27e7", "", "",
		},
		{
			"an address with signs that nobody sees", "<a href=\"https://example.com/pay\u200bments\u202e/\u3000\U000e0041\">x</a>",
			"x \u27e6link 1: https://example.com/pay%E2%80%8Bments%E2%80%AE/%E3%80%80%F3%A0%81%81\u27e7", "", "",
		},
		{
			"words that are the address, with a sign that nobody sees", "<a href=\"https://example.com/pay\u200bments\">https://example.com/pay\u200bments</a>",
			"https://example.com/payments \u27e6link 1: https://example.com/pay%E2%80%8Bments\u27e7", mailread.SignNoWidth, "U+200B",
		},
		{
			"words that are the address, in letters of any alphabet", "<a href=\"https://example.com/\u8cc7\u6599\">https://example.com/\u8cc7\u6599</a>",
			"https://example.com/\u8cc7\u6599", "", "",
		},
		{
			"words that are the name of the file, in letters of another alphabet", `<a href="https://example.net/%E8%B3%87%E6%96%99.zip">` + "\u8cc7\u6599.zip</a>",
			"\u8cc7\u6599.zip \u27e6link 1: https://example.net/%E8%B3%87%E6%96%99.zip\u27e7", "", "",
		},
		{
			"words that are the name of the file, in brackets", "<a href=\"https://example.net/\u301a\u8cc7\u6599.zip\u301b\">\u301a\u8cc7\u6599.zip\u301b</a>",
			"[\u8cc7\u6599.zip] \u27e6link 1: https://example.net/%E3%80%9A\u8cc7\u6599.zip%E3%80%9B\u27e7", "", "",
		},
		{
			"paragraphs", `<a href="https://example.com/"><p>one</p><p>two</p></a><p>three</p>`,
			"one\n\ntwo \u27e6link 1: https://example.com/\u27e7\n\nthree", "", "",
		},
		{
			"words on two lines", `<a href="https://example.net/"><p>www.example</p><p>.com</p></a>`,
			"www.example\n\n.com \u27e6link 1: https://example.net/\u27e7", "", "",
		},
		{
			"nothing that is seen", `<p>x<a href="https://example.com/"> </a></p>`, "x", "", "",
		},
		{
			"a place on a picture", `<img alt="a map"><map><area href="https://example.com/" alt="the north"></map>`,
			"\u27e6picture: a map\u27e7 \u27e6picture: the north\u27e7 \u27e6link 1: https://example.com/\u27e7", "", "",
		},
		{
			"a form", `<form action="https://example.com/in">Password <input type=password><input type=submit value="Sign in"></form>`,
			"Password Sign in \u27e6link 1: https://example.com/in\u27e7", "", "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := readPage(t, c.page)
			if got := textOf(t, m); got != c.text {
				t.Errorf("reads as\n%s\nand not as\n%s", got, c.text)
			}
			switch {
			case c.sign == "" && len(m.Signs) > 0:
				t.Errorf("has the signs %+v", m.Signs)
			case c.sign != "" && (len(m.Signs) != 1 || signOf(m, c.sign) != mailread.Sign{Kind: c.sign, Count: 1, Example: c.example}):
				t.Errorf("has the signs %+v", m.Signs)
			}
		})
	}
}

// TestLongAddressesLeaveRoomForTheText holds that the addresses of links do not push the
// text out of the copy: the first ones stand in full, the others by their hosts.
func TestLongAddressesLeaveRoomForTheText(t *testing.T) {
	t.Parallel()
	const count = 400
	var b strings.Builder
	for i := range count {
		fmt.Fprintf(&b, `<p>word%d <a href="https://host%d.example.com/%s">x</a></p>`, i, i, strings.Repeat("a", 1_500))
	}
	text := textOf(t, readPage(t, b.String()+"<p>the end</p>"))
	if !strings.HasSuffix(text, "the end") {
		t.Errorf("the text ends with %q", text[len(text)-100:])
	}
	if n := strings.Count(text, strings.Repeat("a", 1_500)); n < 20 || n > 30 {
		t.Errorf("%d addresses stand in full", n)
	}
	for i := range count {
		if !strings.Contains(text, fmt.Sprintf("\u27e6link %d: https://host%d.example.com/", i+1, i)) {
			t.Fatalf("link %d has no host", i+1)
		}
	}
	// The end of a host says whose it is, so that stands there however long the host is.
	host := "www.example.com." + strings.Repeat(strings.Repeat("a", 60)+".", 3) + strings.Repeat("b", 37) + ".example.net:65535"
	filled := strings.Repeat(`<p><a href="https://example.com/`+strings.Repeat("a", 1_900)+`?%d">x</a></p>`, 25)
	for i := range 25 {
		filled = strings.Replace(filled, "%d", fmt.Sprint(i), 1)
	}
	if text := textOf(t, readPage(t, filled+`<a href="https://`+host+`/in">y</a>`)); !strings.HasSuffix(text, "https://"+host+"/\u2026\u27e7") {
		t.Errorf("a long host ends with %q", text[len(text)-300:])
	}
	long := textOf(t, readPage(t, `<a href="https://example.com/`+strings.Repeat("a", 5_000)+`">x</a>`))
	if len(long) > 2_100 || !strings.HasSuffix(long, "aa\u2026\u27e7") {
		t.Errorf("an address of 5,000 characters takes %d and ends with %q", len(long), long[len(long)-20:])
	}
}

// AN ADDRESS THAT IS CUT SAYS SO, whatever letter the cut falls on, and words that are only its beginning
// never pass for all of it.
//
// Mutation: keep of an address a byte more than is used, and not a letter.
func TestAnAddressThatGoesOnSaysSo(t *testing.T) {
	t.Parallel()
	const letter = "\u4fa1" // of three bytes
	for before := range len(letter) {
		address := "https://example.com/" + strings.Repeat("a", before) + strings.Repeat(letter, 1_000)
		if text := textOf(t, readPage(t, `<a href="`+address+`">x</a>`)); !strings.HasSuffix(text, letter+"\u2026\u27e7") {
			t.Errorf("an address of %d letters ends with %q", utf8.RuneCountInString(address), text[len(text)-20:])
		}
		words := "example.com/" + strings.Repeat("a", 984+before) // which are read as far as a line goes, 998 bytes
		want := words + " \u27e6link 1: https://" + words + letter + "\u27e7"
		if text := textOf(t, readPage(t, `<a href="https://`+words+letter+`">`+words+`</a>`)); text != want {
			t.Errorf("a letter behind words of %d bytes: ends with %q", len(words), text[len(text)-20:])
		}
	}
}

// AN ADDRESS IN A TEXT ENDS IN THE COPY WHERE IT DID: before a bracket that the copy writes as a plain one, also
// where an element or a line ends between the two. With the plain one right behind it, it would be read as the
// address of a page that is not there.
//
// Mutation: put no blank between the two, or only where they stand in one text.
func TestAnAddressInATextEndsWhereItDid(t *testing.T) {
	t.Parallel()
	const address, behind = "https://example.com/a", "\u3010\u91cd\u8981\u3011 example.com\uff3b1\uff3d"
	const want = "https://example.com/a [\u91cd\u8981] example.com[1]"
	flowed := mailread.Read(lines("Content-Type: text/plain; charset=utf-8; format=flowed; delsp=yes", "", address+" ", behind))
	for where, m := range map[string]mailread.Message{
		"a text":                               readText(t, address+behind),
		"a text whose lines go on":             flowed,
		"a page":                               readPage(t, "<p>"+address+behind),
		"a page behind the address as a link":  readPage(t, `<a href="`+address+`">`+address+`</a>`+behind),
		"a page in bold behind the address":    readPage(t, address+"<b>"+behind+"</b>"),
		"a page that keeps the blanks of both": readPage(t, "<pre>"+address+"<b>"+behind+"</b></pre>"),
	} {
		if text := textOf(t, m); text != want {
			t.Errorf("in %s it stands as %q, want %q", where, text, want)
		}
	}
	// A plain one that its writer put there is a part of it, unless a page ends the address before that.
	const plain, link = "https://example.com/a[1]", `<a href="` + address + `">` + address + `</a>[1]`
	if text := textOf(t, readPage(t, plain+" and "+link+"<br>"+link)); text != plain+" and "+address+" [1]\n"+address+" [1]" {
		t.Errorf("with plain brackets it stands as %q", text)
	}
}

func TestAHostInLettersOfTwoAlphabetsIsFoundInAText(t *testing.T) {
	t.Parallel()
	m := readText(t, "Go to ex\u0430mple.com, or to b\u00fccher.example, or to \u043f\u0440\u0438\u043c\u0435\u0440.com.")
	if s := signOf(m, mailread.SignMixedLetters); s.Count != 1 || s.Example != "ex\u0430mple.com," {
		t.Errorf("has the signs %+v", m.Signs)
	}
}
