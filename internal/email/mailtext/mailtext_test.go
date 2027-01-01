package mailtext_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

func TestHeaderLinesAreReadOneWay(t *testing.T) {
	message := "From: Ada <ada@example.com>\r\nSubject:\tone\r\n  two \r\n\tthree\r\nX-Empty:\r\nfrom: b@example.org\r\n\r\nbody\r\n"
	h, body, err := mailtext.ReadHeader([]byte(message))
	if err != nil {
		t.Fatal(err)
	}
	want := mailtext.Header{{Name: "From", Value: "Ada <ada@example.com>"}, {Name: "Subject", Value: "one  two \tthree"},
		{Name: "X-Empty"}, {Name: "from", Value: "b@example.org"}}
	if !slices.Equal(h, want) {
		t.Errorf("read %q, want %q", h, want)
	}
	if message[body:] != "body\r\n" {
		t.Errorf("the body is %q", message[body:])
	}
	if got := h.All("FROM"); !slices.Equal(got, []string{"Ada <ada@example.com>", "b@example.org"}) {
		t.Errorf("the lines called From are %q: a second one must show whatever its case", got)
	}
	if v, ok := h.First("x-empty"); v != "" || !ok {
		t.Errorf("an empty line is %q, %v", v, ok)
	}
	if v, ok := h.First("Date"); v != "" || ok {
		t.Errorf("a missing line is %q, %v", v, ok)
	}
}

// A signature is over the bytes of a line, so a reader that tidied them would have a good
// one fail, and one that found other lines would check a signature over lines nobody reads.
func TestALineIsHandedOutAsItCame(t *testing.T) {
	const text = "From: Ada <ada@example.com>\r\nSubject:\tone\r\n  two \r\n\tthree\r\nX-Empty:\r\n\r\nbody\r\n"
	message := []byte(text)
	lines, body, err := mailtext.SplitHeader(message)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range lines {
		got = append(got, string(line))
		_ = append(line, "written behind it"...)
	}
	if want := []string{"From: Ada <ada@example.com>\r\n", "Subject:\tone\r\n  two \r\n\tthree\r\n", "X-Empty:\r\n"}; !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
	if text[body:] != "body\r\n" {
		t.Errorf("the body is %q", text[body:])
	}
	if string(message) != text {
		t.Errorf("who writes behind a line writes into the message: %q", message)
	}
}

func TestAMessageMayHaveNoBody(t *testing.T) {
	for _, message := range []string{"", "A: b\r\n", "A: b\r\n\r\n"} {
		if _, body, err := mailtext.ReadHeader([]byte(message)); err != nil || body != len(message) {
			t.Errorf("%q: the body begins at %d of %d, %v", message, body, len(message), err)
		}
	}
}

// Each of these is read one way by one mail program and another way by the next, which is
// how a message shows one sender to whoever checks it and another to whoever reads it.
func TestALineTwoProgramsWouldReadDifferentlyIsRefused(t *testing.T) {
	for name, message := range map[string]string{
		"a space before the colon":  "From : a@example.com\r\n\r\n",
		"no colon":                  "From: a@example.com\r\nnonsense\r\n\r\n",
		"no name":                   ": a\r\n\r\n",
		"a name outside ASCII":      "Fr\u043em: a@example.com\r\n\r\n",
		"a lone LF":                 "Subject: a\nFrom: b@example.com\r\n\r\n",
		"a lone CR":                 "Subject: a\rFrom: b@example.com\r\n\r\n",
		"a NUL":                     "Subject: a\x00b\r\n\r\n",
		"a first line that goes on": " a\r\nFrom: b@example.com\r\n\r\n",
		"a last line without end":   "From: a@example.com",
		"an mbox envelope":          "From a@example.com Sun Dec 27 12:00:00 2026\r\nFrom: b@example.com\r\n\r\n",
	} {
		if h, _, err := mailtext.ReadHeader([]byte(message)); !errors.Is(err, mailtext.ErrHeader) {
			t.Errorf("%s was read as %q, %v", name, h, err)
		}
	}
}

func TestHeaderLinesPastTheLimitAreRefused(t *testing.T) {
	line := "X: " + strings.Repeat("a", 95) + "\r\n"
	fits := strings.Repeat(line, (mailtext.MaxHeader-2)/len(line))
	last := "Y: " + strings.Repeat("b", mailtext.MaxHeader-2-len(fits)-5) + "\r\n"
	message := fits + last + "\r\n" + "body"
	if _, body, err := mailtext.ReadHeader([]byte(message)); err != nil || body != mailtext.MaxHeader {
		t.Fatalf("lines of %d bytes: the body begins at %d, %v", mailtext.MaxHeader, body, err)
	}
	if _, _, err := mailtext.ReadHeader([]byte("Z" + message)); !errors.Is(err, mailtext.ErrHeader) {
		t.Errorf("one byte more was read: %v", err)
	}
}

func TestAnAddressIsReadOneWay(t *testing.T) {
	for text, want := range map[string]string{
		"ada@example.com":                   "ada@example.com",
		"Ada.Lovelace+x@Mail.EXAMPLE.com":   "Ada.Lovelace+x@mail.example.com",
		"o'brien_{a}@xn--bcher-kva.example": "o'brien_{a}@xn--bcher-kva.example",
		// 254 characters, as many as a path holds: some have a recipient's address in them.
		strings.Repeat("a", 242) + "@example.com": strings.Repeat("a", 242) + "@example.com",
	} {
		a, err := mailtext.ParseAddress(text)
		if err != nil || a.String() != want {
			t.Errorf("%q was read as %q, %v", text, a, err)
			continue
		}
		if again, err := mailtext.ParseAddress(a.String()); err != nil || again != a {
			t.Errorf("%q reads as %q the second time, %v", a, again, err)
		}
		if local, domain, _ := strings.Cut(want, "@"); a.Local() != local || a.Domain() != domain {
			t.Errorf("%q is %q at %q", text, a.Local(), a.Domain())
		}
	}
}

func TestAnAddressThatCouldPassForAnotherIsRefused(t *testing.T) {
	for _, text := range []string{
		"", "@", "ada", "ada@", "@example.com", "ada@@example.com", "ada@example.com@evil.example",
		`"ada@example.com"@evil.example`, `"a b"@example.com`, "a b@example.com", "ada@example.com ", " ada@example.com",
		"<ada@example.com>", "ada@example.com>", ".ada@example.com", "ada.@example.com", "a..b@example.com",
		"ad\u0430@example.com", "ada@ex\u0430mple.com", "ada\x00@example.com", "ada\r\n@example.com",
		"ada@localhost", "ada@example.com.", "ada@.example.com", "ada@-example.com", "ada@example-.com", "ada@exa_mple.com",
		"ada@[192.0.2.1]", "ada@192.0.2.1", "ada@example.123", "ada%example.com@", "ada(comment)@example.com",
		strings.Repeat("a", 243) + "@example.com", "ada@" + strings.Repeat("a", 64) + ".com",
		"ada@" + strings.Repeat("a.", 127) + "com",
	} {
		if a, err := mailtext.ParseAddress(text); !errors.Is(err, mailtext.ErrAddress) || !a.IsZero() {
			t.Errorf("%q was read as %q, %v", text, a, err)
		}
	}
}

func TestTwoSpellingsOfOneAddressShareAKey(t *testing.T) {
	a, errA := mailtext.ParseAddress("Ada@Example.com")
	b, errB := mailtext.ParseAddress("aDA@example.COM")
	if errA != nil || errB != nil || a == b || a.Key() != b.Key() || a.Key() != "ada@example.com" {
		t.Errorf("the keys are %q and %q (%v, %v)", a.Key(), b.Key(), errA, errB)
	}
}

// Whoever has a domain has every name below it, and nobody has an ending that many share.
func TestTheRegisteredDomainIsItsOwners(t *testing.T) {
	for domain, want := range map[string]string{
		"example.com":                 "example.com",
		"a.mail.example.com":          "example.com",
		"mail.example.co.uk":          "example.co.uk",
		"co.uk":                       "co.uk",
		"shop.somebody.github.io":     "somebody.github.io",
		"nobody.knows.this-ending":    "knows.this-ending",
		"agents.xn--80ak6aa92e.com":   "xn--80ak6aa92e.com",
		"somebody.xn--55qx5d.cn":      "somebody.xn--55qx5d.cn",
		"mail.somebody.xn--55qx5d.cn": "somebody.xn--55qx5d.cn",
	} {
		if got := mailtext.Registered(domain); got != want {
			t.Errorf("%s is registered as %s, want %s", domain, got, want)
		}
	}
}

// AN ADDRESS STANDS IN A TEXT WHOLE OR NOT AT ALL, and letter for letter: whoever reads o'neil@example.org has
// not read neil@example.org, nor tOm@example.org where tom's stands. A domain has no case, and may stand in
// its own alphabet.
//
// Mutation: look for it as a part of the text, or compare it without its case.
func TestAnAddressStandsInATextWhole(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		address, text string
		stands        bool
	}{
		{"tom@parts.example", "tom@parts.example", true},
		{"tom@parts.example", "Ask tom@parts.example for forty rungs.", true},
		{"tom@parts.example", "See tom@parts.example.\nThen call.", true},
		{"tom@parts.example", "Write to Tom <tom@parts.example>, or (tom@parts.example).", true},
		{"tom@parts.example", "'tom@parts.example'", true},
		{"tom@parts.example", "_tom@parts.example_", true},
		{"tom@parts.example", "mailto:tom@parts.example?subject=x", true},
		{"tom@parts.example", "请写信给tom@parts.example谢谢", true},
		{"tom@parts.example", "x-tom@parts.example, tom@parts.example", true},
		{"tom@parts.example", "Tom@Parts.Example", true},
		{"Tom@parts.example", "Tom@Parts.Example", true},
		{"o'neil@parts.example", "o'neil@parts.example", true},
		{"tom+rungs@parts.example", "tom+rungs@parts.example", true},
		{"tom@xn--mller-kva.example", "tom@müller.example", true},
		{"tom@xn--mller-kva.example", "TOM@MÜLLER.example.", true},
		{"tom@xn--mller-kva.example", "tom@xn--mller-kva.example", true},

		{"tom@parts.example", "", false},
		{"tom@parts.example", "@", false},
		{"tom@parts.example", "tom@parts.exampl", false},
		{"tom@parts.example", "tom of parts.example, and tom at parts.example", false},
		{"tom@parts.example", "big.tom@parts.example", false},
		{"tom@parts.example", "big-tom@parts.example", false},
		{"tom@parts.example", "big_tom@parts.example", false},
		{"tom@parts.example", "big+tom@parts.example", false},
		{"tom@parts.example", "7tom@parts.example", false},
		{"neil@parts.example", "o'neil@parts.example", false},
		{"tom@parts.example", "tom@parts.example.com", false},
		{"tom@parts.example", "tom@parts.example-shop.com", false},
		{"tom@parts.example", "tom@parts.examples", false},
		{"tom@parts.example", "tom@shop.parts.example", false},
		{"tOm@parts.example", "tom@parts.example", false},
		{"tOm@parts.example", "Tom@parts.example", false},
		{"tom+rungs@parts.example", "tom@parts.example", false},
		{"tom@parts.example", "tom+rungs@parts.example", false},
		{"o'neil@parts.example", "neil@parts.example", false},
		{"tom@xn--mller-kva.example", "tom@muller.example", false},
		{"rgen@parts.example", "jürgen@parts.example", false},
		{"rgen@parts.example", "jürgen@parts.example", false},
		{"tom@parts.example", "big%tom@parts.example", false},
		{"tom@parts.example", "tom@parts.exampleü.evil.example", false},
		{"tom@parts.example", "tom@parts.example_.evil.example", false},
		{"tom@parts.example.com", "tom@parts.example.com.evil.example", false},

		// What a list, a table or another language puts right beside one is no part of it.
		{"tom@parts.example", "7|tom@parts.example|Berlin", true},
		{"tom@parts.example", "user.email=tom@parts.example", true},
		{"tom@parts.example", "{tom@parts.example}, `tom@parts.example`", true},
		{"tom@parts.example", "tom@parts.example에게 보내세요", true},
		{"tom@parts.example", "שלח ל-tom@parts.example", true},
	} {
		a, err := mailtext.ParseAddress(c.address)
		if err != nil {
			t.Fatal(err)
		}
		if a.StandsIn(c.text) != c.stands {
			t.Errorf("%s stands in %q: %t", c.address, c.text, !c.stands)
		}
	}
	if (mailtext.Address{}).StandsIn("@") {
		t.Error("no address stands in a text")
	}
}

// Whoever takes an address out of a text takes it out wherever it stands there, and nothing else: none of it
// is read there afterwards.
//
// Mutation: take the first one alone, or a part of a longer one.
func TestAnAddressIsTakenOutWhereverItStands(t *testing.T) {
	t.Parallel()
	a, err := mailtext.ParseAddress("tom@parts.example")
	if err != nil {
		t.Fatal(err)
	}
	const text = "<tom@parts.example>, big.tom@parts.example, mailto:tom@parts.example?subject=x and Tom@Parts.Example."
	const want = "<[..]>, big.tom@parts.example, mailto:[..]?subject=x and [..]."
	if got := a.Without(text, "[..]"); got != want || a.StandsIn(got) {
		t.Errorf("%q, want %q", got, want)
	}
	if got := (mailtext.Address{}).Without(text, "[..]"); got != text {
		t.Errorf("no address was taken out of it: %q", got)
	}
}

func TestAnAddressSurvivesBeingHandedOn(t *testing.T) {
	type envelope struct{ From, None mailtext.Address }
	a, err := mailtext.ParseAddress("Ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(envelope{From: a})
	if err != nil || string(body) != `{"From":"Ada@example.com","None":""}` {
		t.Fatalf("written as %s, %v", body, err)
	}
	var back envelope
	if err := json.Unmarshal(body, &back); err != nil || back != (envelope{From: a}) {
		t.Errorf("read back as %v, %v", back, err)
	}
	if err := json.Unmarshal([]byte(`{"From":"\"a b\"@example.com"}`), &back); !errors.Is(err, mailtext.ErrAddress) {
		t.Errorf("an address that is refused was taken from the other side: %v, %v", back.From, err)
	}
}

func TestTheAddressesOfALine(t *testing.T) {
	for line, want := range map[string][]string{
		"":                               nil,
		"ada@example.com":                {"|ada@example.com"},
		"Ada Lovelace <ada@example.com>": {"Ada Lovelace|ada@example.com"},
		`"Lovelace, Ada" <ada@example.com>, b@example.org`: {"Lovelace, Ada|ada@example.com", "|b@example.org"},
		"=?utf-8?q?Ad=C3=A4?= <ada@example.com>":           {"Ad\u00e4|ada@example.com"},
		"=?gb2312?b?1tDOxA==?= <ada@example.com>":          {"\u4e2d\u6587|ada@example.com"},
		"=?nobody-knows?q?Ad=E4?= <ada@example.com>":       {"Ad\ufffd|ada@example.com"},
		"\"Ad\xe4\" <ada@example.com>":                     {"Ad\u00e4|ada@example.com"},
		"undisclosed-recipients:;":                         {},
		"Team: a@example.com, B <b@example.org>;":          {"|a@example.com", "B|b@example.org"},
		`"boss@example.com" <evil@example.org>`:            {"boss@example.com|evil@example.org"},
	} {
		list, err := mailtext.ParseAddresses(line)
		if err != nil {
			t.Errorf("%q: %v", line, err)
			continue
		}
		var got []string
		for _, n := range list {
			got = append(got, n.Name+"|"+n.Address.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q was read as %q, want %q", line, got, want)
		}
	}
	for _, line := range []string{
		"a@example.com, nonsense", "a@example.com, b@localhost", `"a b"@example.com`, "a@example.com b@example.org",
		"<@relay.example:a@example.com>", "a@[192.0.2.1]",
	} {
		if list, err := mailtext.ParseAddresses(line); !errors.Is(err, mailtext.ErrAddress) || list != nil {
			t.Errorf("%q was read as %v, %v", line, list, err)
		}
	}
}

// TestABrokenLineEndsInOneAddress holds that whoever is written to can choose his name, and none of the
// addresses that a broken line is taken to name.
func TestABrokenLineEndsInOneAddress(t *testing.T) {
	for line, want := range map[string]string{
		"help@example.com <help@example.com>": "help@example.com",
		"Doe, Kim <Kim@Example.com>":          "Kim@example.com",
		"Caf\xe9 (Kim) <kim@example.com>":     "kim@example.com",
		"help@example.com <eve@evil.example>": "eve@evil.example",

		"<help@example.com> <eve@evil.example>":           "",
		"<help@example.com>, x <eve@evil.example>":        "",
		"Eve <eve@evil.example>; Help <help@example.com>": "",
		`"a <help@example.com" <eve@evil.example>`:        "",
		"eve@evil_1.example (<help@example.com>)":         "",
		"eve@evil_1.example <help@example.com> x":         "",
		"help@example.com, scanner@fileserver":            "",
		"<Undisclosed-Recipient:;>":                       "",
		"<@help.example.com:eve@evil.example>":            "",
		"Help <help@example.com":                          "",
		"Help help@example.com>":                          "",
		"":                                                "",
	} {
		if a := mailtext.LastAddress(line); a.String() != want {
			t.Errorf("%q ends in %q, want %q", line, a, want)
		}
	}
}

func TestFreeTextIsReadAsAPersonSeesIt(t *testing.T) {
	for line, want := range map[string]string{
		"plain":                             "plain",
		"=?iso-8859-1?q?caf=E9?= today":     "caf\u00e9 today",
		"=?utf-8?b?w6Q=?= =?utf-8?b?w7Y=?=": "\u00e4\u00f6",
		"caf\xe9":                           "caf\u00e9",
		"caf\u00e9":                         "caf\u00e9",
		"=?utf-8?q?a=0D=0AFrom:_b?=":        "a  From: b",
		"=?utf-8?b?!!!?=":                   "=?utf-8?b?!!!?=",
		"=?shift_jis?b?k/qWew==?=":          "\u65e5\u672c",
		"=?utf-7?q?+ADw-script+AD4-?=":      "+ADw-script+AD4-",
	} {
		if got := mailtext.Words(line); got != want {
			t.Errorf("%q was read as %q, want %q", line, got, want)
		}
	}
}

// TestANameKeepsTheSignThatEndsIt holds that a NUL in an encoded word is there for whoever
// has to know what other programs make of a file's name, and gone from what a person reads.
func TestANameKeepsTheSignThatEndsIt(t *testing.T) {
	const line = "=?utf-8?q?invoice.js=00.txt?="
	if got := mailtext.Decoded(line); got != "invoice.js\x00.txt" {
		t.Errorf("Decoded gives %q", got)
	}
	if got := mailtext.Words(line); got != "invoice.js .txt" {
		t.Errorf("Words gives %q", got)
	}
}

func TestACharacterSetNobodyKnowsLosesOnlyWhatItAloneCouldRead(t *testing.T) {
	for _, c := range []struct{ set, text, want string }{
		{"", "caf\xc3\xa9", "caf\u00e9"},
		{"us-ascii", "caf\xe9", "caf\u00e9"},
		{" US-ASCII ", "caf\xc3\xa9", "caf\u00e9"},
		{"UTF-8", "a\xffb", "a\ufffdb"},
		{" Windows-1252 ", "\x80", "\u20ac"},
		{"ibm850", "\x84", "\u00e4"},
		{"gb18030", "\xd6\xd0", "\u4e2d"},
		{"x-nobody", "a\xe9b", "a\ufffdb"},
		{"utf-7", "+ADw-", "+ADw-"},
		{"iso-2022-kr", "plain", "plain"},
		{"gb2312", "\xd6<b>", "\ufffd<b>"}, // half a letter takes no sign of the markup with it
		{"iso-2022-jp", "a\x1b$BF|\x1b(Bb", "a\u65e5b"},
		{"Shift_JIS", "\x93\xfa", "\u65e5"},
	} {
		if got := mailtext.Decode(c.set, []byte(c.text)); got != c.want {
			t.Errorf("%q in %q was read as %q, want %q", c.text, c.set, got, c.want)
		}
	}
}

// Whoever reads a text wants to say that part of it is missing, and a replacement
// character does not tell: the writer may have sent one.
func TestWhetherACharacterSetIsKnown(t *testing.T) {
	for set, want := range map[string]bool{
		"": true, "us-ascii": true, " UTF-8 ": true, "windows-1252": true, "ibm850": true, "gb18030": true,
		"x-nobody": false, "utf-7": false, "iso-2022-kr": false, "replacement": false,
	} {
		if got := mailtext.Knows(set); got != want {
			t.Errorf("%q is known: %v, want %v", set, got, want)
		}
	}
}

func FuzzReadHeader(f *testing.F) {
	for _, seed := range []string{"From: a@example.com\r\n\r\nx", "A:b\r\n c\r\n", "\r\n", " a\r\n", "A: b\nc\r\n"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, message []byte) {
		h, body, err := mailtext.ReadHeader(message)
		lines, end, errSplit := mailtext.SplitHeader(message)
		if err != nil {
			if !errors.Is(err, mailtext.ErrHeader) || h != nil || lines != nil || errSplit.Error() != err.Error() {
				t.Errorf("%q, %v, and split %q, %v", h, err, lines, errSplit)
			}
			return
		}
		// Put together, the lines are the message up to its empty line.
		header := bytes.Join(lines, nil)
		rest, ok := bytes.CutPrefix(message[:body], header)
		if errSplit != nil || end != body || len(lines) != len(h) || !ok || len(rest) > 0 && string(rest) != "\r\n" {
			t.Errorf("%q was split into %q up to %d of %d, %v", message, lines, end, body, errSplit)
		}
		// Written out again, the lines read as the same ones: nothing in a name
		// or a value begins or ends a line.
		var b strings.Builder
		for _, line := range h {
			b.WriteString(line.Name + ": " + line.Value + "\r\n")
		}
		if b.Len() > mailtext.MaxHeader-2 {
			return
		}
		again, _, err := mailtext.ReadHeader([]byte(b.String() + "\r\n"))
		if err != nil || !slices.Equal(again, h) || body > len(message) {
			t.Errorf("%q reads as %q the second time, %v", h, again, err)
		}
	})
}

func FuzzParseAddresses(f *testing.F) {
	for _, seed := range []string{"a@example.com", `"A, B" <a@example.com>, c@example.org`, "g: a@example.com;", "=?utf-8?q?=00?= <a@example.com>"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, line string) {
		list, err := mailtext.ParseAddresses(line)
		if err != nil && (!errors.Is(err, mailtext.ErrAddress) || list != nil) {
			t.Errorf("%v, %v", list, err)
		}
		for _, n := range list {
			again, err := mailtext.ParseAddress(n.Address.String())
			if err != nil || again != n.Address {
				t.Errorf("%q reads as %q the second time, %v", n.Address, again, err)
			}
			if !utf8.ValidString(n.Name) || strings.ContainsAny(n.Name, "\r\n\x00") {
				t.Errorf("the name %q can end a line", n.Name)
			}
		}
	})
}

func FuzzDecode(f *testing.F) {
	f.Add("utf-8", []byte("a\xff"))
	f.Add("iso-2022-jp", []byte("\x1b$B"))
	f.Add("utf-16", []byte("a"))
	f.Fuzz(func(t *testing.T, set string, text []byte) {
		if got := mailtext.Decode(set, text); !utf8.ValidString(got) {
			t.Errorf("%q in %q was read as %q", text, set, got)
		}
	})
}
