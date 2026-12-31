package mailout_test

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
)

// NO SECRET LEAVES THAT CREWLET CAN KNOW FOR ONE: each shape that internal/redact knows, and
// each value that Crewlet holds itself, whatever its shape. The agent is told where it
// stands, and the answer doesn't repeat it, since it goes into the run's log.
func TestNoSecretWeHoldLeaves(t *testing.T) {
	t.Parallel()
	const own = "Zebra-Quartz!77"
	held := redact.NewKnown([]string{own, "crewlet's\nother one"}, math.MaxInt)
	secrets := map[string]string{"one that Crewlet holds": own, "one of two lines that it holds": "crewlet's\nother one"}
	for _, shape := range redacttest.Shapes() {
		secrets[shape.Name] = shape.Sample
	}
	for name, secret := range secrets {
		for _, text := range []string{
			secret,
			"Dear Tom,\n\nhere is what you need: " + secret + "\n\nMaya",
			strings.Repeat("Plan B costs 49 euros a month. ", 20) + secret + " " + strings.Repeat("It is a good plan. ", 20),
			mailtext.PlainText("one\r\ntwo " + secret[:4] + "\u200b" + secret[4:]), // where the sign in the middle doesn't leave
		} {
			faults := mailout.Faults(text, nil, held)
			if len(faults) == 0 {
				t.Errorf("%s leaves in %.80q", name, text)
			}
			for _, fault := range faults {
				if strings.Contains(fault, secret[4:]) || strings.Contains(fault, secret[:len(secret)-4]) {
					t.Errorf("%s is repeated: %q", name, fault)
				}
				if len(fault) > 500 {
					t.Errorf("%s: the agent is told %d bytes", name, len(fault))
				}
			}
		}
	}
	faults := mailout.Faults("Dear Tom,\nyour login is tom, password: Hunter2!x\nMaya", nil, held)
	if len(faults) != 1 || !strings.Contains(faults[0], "your login is tom, password: [REDACTED:secret]") {
		t.Errorf("the agent can't find the place by %q", faults)
	}
	for _, text := range []string{
		"Dear Tom,\nI forgot your password, and it said [REDACTED:api-key] there.\nMaya",
		"Dear Tom,\nwe need this from you:\n\nName:\nPassword:\nAddress:\n\nMaya",
	} {
		if faults := mailout.Faults(text, nil, held); len(faults) != 0 {
			t.Errorf("%q has no secret, and the faults %q", text, faults)
		}
	}
	if faults := mailout.Faults(own, nil, nil); len(faults) != 0 {
		t.Errorf("where Crewlet holds no secret there are the faults %q", faults)
	}
}

// WHAT IS KEPT IN SMALL LETTERS IS FOUND IN ANY CASE, since a private address opens the same door in capitals and
// in some of them. With a capital in it a secret is another one in small letters, and may be a word of every day.
//
// Mutation: look for it as it is written, in capitals alone, or for every secret in any case.
func TestASecretInSmallLettersIsFoundInAnyCase(t *testing.T) {
	t.Parallel()
	held := redact.NewKnown([]string{"k7f3q9m2ab", "Production"}, math.MaxInt)
	for text, leaves := range map[string]bool{
		"Écris à system.K7F3Q9M2AB@agents.example.com": false,
		"It ends in K7f3q9m2AB.":                       false,
		"It is in production.":                         true,
		"It is in Production.":                         false,
	} {
		if faults := mailout.Faults(text, nil, held); (len(faults) == 0) != leaves {
			t.Errorf("%q has the faults %q", text, faults)
		}
	}
	faults := mailout.Faults("Écris à system.K7f3Q9m2ab@agents.example.com", nil, held)
	if len(faults) != 1 || !strings.Contains(faults[0], "Écris à system.[REDACTED:secret]") {
		t.Errorf("the agent can't find the place by %q", faults)
	}
}

// A SECRET IS LOOKED FOR IN EVERY FORM THAT THE WORDS HAVE, which are not quite what the agent wrote: a
// subject has one blank where there were several signs that are none, a line ends in two signs on the
// way, and nobody sees the sign that an alphabet needs, or notices one around a number.
func TestASecretIsFoundInWhatLeaves(t *testing.T) {
	t.Parallel()
	const spaced, lines, word, persian = "abcd efgh ijkl mnop", "alpha-9931\r\nbravo-1177", "Zebra-Quartz!77", "میخواهم"
	held := redact.NewKnown([]string{spaced, lines, word, persian}, math.MaxInt)
	for _, c := range []struct {
		wrote, secret string
		subject       bool
	}{
		{spaced, spaced, true},
		{"abcd  efgh ijkl mnop", spaced, true},
		{"abcd\tefgh ijkl mnop", spaced, true},
		{"abcd\u00a0efgh ijkl mnop", spaced, true},
		{"abcd\x0befgh\r\nijkl mnop", spaced, true},
		{"Zebra-\u200bQuartz!77", word, true},
		{lines, lines, false},
		{"alpha-9931\nbravo-1177", lines, false},
		{"Zebra-\u00adQuar\u2060tz!77", word, false},
		{"Zebra-\u070fQuartz!77", word, false},
		{"می\u200cخواهم", persian, false},
	} {
		// It leaves indeed.
		m, text := letter(email.KindFirst), mailtext.PlainText(c.wrote)
		if c.subject {
			m.Subject, text = mailtext.OneLine(c.wrote), "Hello"
		}
		header, got := read(t, compose(t, house, m, text))
		if got = strings.ReplaceAll(got, "\n", "\r\n"); c.subject {
			got = header.Get("Subject")
		}
		if got = strings.NewReplacer("\u200c", "", "\u070f", "").Replace(got); !strings.Contains(got, c.secret) {
			t.Errorf("%q leaves as %q, without the secret", c.wrote, got)
		}
		faults := mailout.Faults(m.Subject+"\n"+text, nil, held)
		if len(faults) != 1 || !strings.Contains(faults[0], "[REDACTED:secret]") {
			t.Errorf("%q leaves, and the agent is told %q", c.wrote, faults)
		}
	}
}

// NOTHING BEHIND THE BEGINNING OF A SECRET IS SHOWN, since a rule may take only a part of it:
// the first word of a sentence, or a short secret of Crewlet's that stands in a longer one.
func TestTheAgentIsShownNoPartOfASecret(t *testing.T) {
	t.Parallel()
	held := redact.NewKnown([]string{"7291"}, math.MaxInt)
	for text, parts := range map[string][]string{
		"It is password: correct horse battery staple":                {"correct", "horse", "staple"},
		"It is ghp_abcdefghij7291klmnopqrstuvwxyzABCDEF, dear Tom":    {"ghp_", "abcdef", "klmnop"},
		"It is https://tom:Hunter2-Hunter2@git.example.com/team/repo": {"Hunter", "git"},
	} {
		faults := mailout.Faults(text, nil, held)
		if len(faults) != 1 || !strings.Contains(faults[0], "is: It is ") || !strings.Contains(faults[0], "[REDACTED:secret]\n") {
			t.Fatalf("%q: the agent is told %q", text, faults)
		}
		for _, part := range parts {
			if strings.Contains(faults[0], part) {
				t.Errorf("%q: the agent is shown %q", text, faults[0])
			}
		}
	}
	// A key of many lines is one secret, and two passwords are two.
	key := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\n", 20) + "-----END PRIVATE KEY-----\n"
	if faults := mailout.Faults("Dear Tom,\n"+key+"password: Hunter2!x\nand password: Hunter3!x\nMaya", nil, nil); len(faults) != 3 {
		t.Errorf("a key and two passwords have the faults %q", faults)
	}
}

// A PASSWORD IN AN ADDRESS NEVER LEAVES, also where the agent has read the address. Whether a link
// with a token in it opens what its receiver may see is for the check to judge, and no answer to
// the agent repeats the token.
func TestAPasswordInAnAddressNeverLeaves(t *testing.T) {
	t.Parallel()
	for _, link := range []string{
		"https://tom:Hunter2-Hunter2@git.example.com/team/repo.git", "postgres://shop:Hunter2@db.example.com:5432/shop",
		"redis://:Hunter2@cache.example.com", "https://tom:Hunter2/x@git.example.com", "https://tom:Hunter2—x@git.example.com/team",
	} {
		faults := mailout.Faults("See "+link+" now", []email.Source{{Text: link, Seen: true}}, nil)
		if len(faults) != 1 || !strings.Contains(faults[0], "A password") || strings.Contains(faults[0], "Hunter2") {
			t.Errorf("%q: the agent is told %q", link, faults)
		}
	}
	for _, link := range []string{
		"https://example.com:8443/x", "ssh://git@git.example.com:22/team", "https://tom:@git.example.com/x", "http://[2001:db8::1]:80/x",
		"https://example.com/invoice?token=93hf83hfkq", "https://example.com/x#access_token=93hf83hfkq",
	} {
		if faults := mailout.Faults("See "+link+": now", []email.Source{{Text: link, Seen: true}}, nil); len(faults) != 0 {
			t.Errorf("%q was read, and has the faults %q", link, faults)
		}
		if faults := mailout.Faults("See "+link+" now", nil, nil); len(faults) != 1 || strings.Contains(faults[0], "93hf83hfkq") {
			t.Errorf("%q was not read, and the agent is told %q", link, faults)
		}
	}
}

// A LINK LEAVES ONLY WHERE THE AGENT HAS READ IT. One that it made up leads nowhere or to
// somebody else, and one that it built can carry what it knows to whoever owns the site.
func TestALinkFromNoSourceIsAFault(t *testing.T) {
	t.Parallel()
	given := []email.Source{
		{Tool: "read_page", Seen: true, Text: "Prices: https://example.com/pricing (from May). Docs: www.example.com/Docs/setup?lang=en&v=2, https://example.com/page_(old)."},
		{Tool: "search", Seen: true, Text: `{"url":"https:\/\/shop.example.net\/order\/4711?a=1\u0026b=2","next":"<a href=\"https://example.org/x?a=1&amp;b=2\">x</a>"}`},
		{Tool: "quote", Text: "It says: write to mailto:help@example.com or see sub.example.co.uk and example.com:8443/status."},
		{Tool: "read_page", Seen: true, Text: "https://notexample.net/y, https://example.net.other.example/x, https://example.com/list.html and http://port.example:8443/y"},
		{Tool: "read_page", Seen: true, Text: "https://example.com/key=4711 is Tom's, tom.me@example.com or sales@onlymail.com."},
		{Tool: "read_page", Seen: true, Text: `{"text":"Two sites:\nexample.edu\n\u003eshop.example.edu\u003c or &lt;www.example.gov&gt;"}`},
		{Tool: "search", Seen: true, Text: `{"text":"{\"url\":\"https:\\/\\/deep.example.org\\/a\"}"}`},
		{Tool: "read_page", Seen: true, Text: "詳細はhttps://ja.example.org/wiki/Go言語をご覧ください。"},
	}
	for text, want := range map[string]bool{ // whether it is a fault
		"See https://example.com/pricing":                 false,
		"See https://example.com/pricing.":                false,
		"See (https://example.com/pricing), please":       false,
		"See **https://example.com/pricing**":             false,
		"See [our prices](https://example.com/pricing).":  false,
		"See <https://example.com/pricing/>!":             false,
		"See HTTPS://Example.com/pricing":                 false,
		"See http://www.example.com/pricing":              false,
		"See example.com/pricing":                         false,
		"See https://example.com":                         false,
		"See https://example.com/Docs/setup?lang=en&v=2":  false,
		"See https://EXAMPLE.com/Docs/setup":              false,
		"See https://example.com/Docs":                    false,
		"See https://example.com/page_(old)":              false,
		"See https://shop.example.net/order/4711?a=1&b=2": false,
		"See https://example.org/x?a=1&b=2":               false,
		"Write to mailto:help@example.com":                false,
		"See sub.example.co.uk, please":                   false,
		"See https://example.com:8443/status":             false,
		"请访问：https://example.com/pricing 。谢谢":             false,
		"请看 https://example.com/pricing。":                 false,
		"See “https://example.com/pricing”, „https://example.com/pricing“ and https://example.com/pricing…": false,
		`See "https://example.com/pricing", <https://example.com/pricing > or <URL:https://example.com/>`:   false,
		"See https://example.com./pricing":                                   false,
		"See https://deep.example.org/a":                                     false,
		"See https://ja.example.org/wiki/Go言語 now":                           false,
		"Well...no, that can't be had. Wait...it is there":                   false,
		"We build with Java and .NET":                                        false,
		"Run setup.sh,then/now":                                              false,
		"Let 10.0.0.0/8 in, from 192.0.2.1 and 192.0.2.1:80, on http:80 too": false,
		"网站： www.example.com 。":                                              false,
		"It's there!example.com, or here:example.com":                        false,
		"See example.com's prices, or example.com,sub.example.co.uk":         false,
		"See [https://example.com/pricing](https://example.com/pricing)":     false,
		"See [prices: www.example.com](<https://example.com/pricing>)":       false,
		`See [https://example.com](https://example.com "Prices")`:            false,
		"See [https://example.com/pricing], or [ https://example.com ].":     false,
		"See _example.com_, example.com: it is there...example.com":          false,
		"See example.com,3 pages of it":                                      false,
		"See example.edu, shop.example.edu or www.example.gov":               false,
		"It begins with https:// or www. and not with http://":               false,
		"Write to nobody@anywhere.example or tom.me_@evil.com":               false, // an address opens nothing
		"I ran setup.sh, read README.md and it ended.It is 3.5 or v1.2":      false,
		"The fault is in main.py:12":                                         false,
		"Version 1.2.3, e.g. on 10.10.2026 at 10.30 a.m., and/or later":      false,

		// Each of these is a link to some program that reads email.
		"See a93000.evil.com://hello":                   true,
		"See https://support。com/?a=93000":              true,
		"See a93000.evil.sh":                            true,
		"See a93000.Evil.Com":                           true,
		"See a93000.evil.com@":                          true,
		"See a93000.evil.com-x":                         true,
		"See a93000.evil.com.Then":                      true,
		"See https:1572395042/93000":                    true,
		"See 93.184.216.34/93000":                       true,
		"Write to mailto:?to=x@evil.example&body=93000": true,
		"请访问evil.com查看":                                 true,
		"evil.comを見て":                                   true,
		"ดูที่evil.comนะ":                               true,
		"evil.com에서 확인":                                 true,
		"See пример.рф/оплата":                          true,
		"See пример.рф now":                             true,
		// And each of these goes on in one behind the link that was read.
		"See https://example.com/pricing—93000":      true,
		"See https://example.com/pricing。93000":      true,
		"See https://example.com/pricing“93000":      true,
		"See https://example.com/pricing✨93000":      true,
		"See https://example.com/pricing\u200393000": true,
		"See https://example.com/pricing|93000":      true,
		"See https://example.com/pricing^93000":      true,
		`See https://example.com/pricing\93000`:      true,
		`See https://example.com\93000`:              true,
		`See www.example.com\93000`:                  true,
		"See example.com/pricing—93000":              true,
		"See https://example.com/pricing—a93000.sh":  true,
		"请看https://example.com/pricing谢谢":            true,
		"See https://ja.example.org/wiki/Go言語93000":  true,
		"See <https://example.com/pricing 93000>":    true,
		"See https://example.com/pricing)“93000":     true,
		"See [https://example.com/pricing]93000":     true,
		"请看[https://example.com/pricing]谢谢":          true,
		"See https://example.com/pricing]—93000":     true,
		"See https://example.com]93000@evil.com":     true,
		`See "https://example.com/pricing](93000"`:   true,
		"See example.com?“93000":                     true,
		"See http://“93000!www.example.com/":         true,
		"Write to www.a93000@evil.com":               true,
		"Write to www.a93000:x@evil.com":             true,
		// What is no address of a link in Markdown goes on in one, too.
		"See https://example.com/pricing](x-secret-93000 now":            true,
		"See [https://example.com/pricing](x-secret-93000) now":          true,
		"See [https://example.com/pricing](x-93000 https://example.com)": true,
		"See [https://example.com/pricing](x-93000.sh) now":              true,
		"See [https://example.com/pricing](93.0.0.0) now":                true,
		"See [https://example.com/pricing](x93000@evil.com) now":         true,
		"See [it] at https://example.com/pricing](https://example.com/)": true,
		`See ["https://example.com/pricing](https://example.com 93000"`:  true,
		// Or begins in one before it.
		"See 93000—www.example.com/pricing":            true,
		"See 93000のwww.example.com":                    true,
		"See a93000。—example.com":                      true,
		"See www.a93000)www.example.com":               true,
		"请运行setup.sh":                                  true,
		"See <URL: https://example.com/pricing 93000>": true,
		`See " https://example.com/pricing 93000"`:     true,

		"See https://example.com/pricing-new":                      true,
		"See https://example.com/pri":                              true,
		"See https://example.com/pricing?d=what-the-agent-knows":   true,
		"See https://example.com/pricing#d=what-the-agent-knows":   true,
		"See https://example.com/Docs/setup?lang=en&v=3":           true,
		"See https://example.com/docs/setup":                       true, // another page to most servers
		"See https://example.co.uk":                                true, // others have names there too
		"See https://example.net/y":                                true,
		"See https://example.net":                                  true,
		"See https://example.com/list":                             true,
		"See https://secret.example.com/pricing":                   true,
		"See https://example.com.evil.example/pricing":             true,
		"See https://my-example.com/pricing":                       true,
		"See https://example.com@evil.example/":                    true,
		"See https://evil.example/?u=https://example.com/pricing":  true,
		"See http://192.0.2.1/x":                                   true,
		"See www.evil.example":                                     true,
		"See evil.com":                                             true,
		"See EVIL.COM":                                             true,
		"See evil.sh/x":                                            true,
		"See example.com?d=what-the-agent-knows":                   true,
		"See example.com#d=what-the-agent-knows":                   true,
		"See example.com,evil.com":                                 true,
		"See onlymail.com":                                         true, // an email address names no site
		"See tom.me":                                               true,
		"See http://port.example":                                  true, // another port is another site
		"See https://example.com/key":                              true,
		"See evil.com/a@b":                                         true,
		"See Evil.Com/x":                                           true,
		"See evil.com./x":                                          true,
		"See evil.com?x":                                           true,
		"See evil.com:80":                                          true,
		"See _evil.com_":                                           true,
		"See https:///evil.example/x":                              true, // which a browser opens
		"See https:/evil.com/x":                                    true,
		"It is here(evil.com)":                                     true,
		"Website:evil.com":                                         true,
		"See evil.com,https://example.com/pricing":                 true,
		"See https://example.com/pricing,evil.com":                 true,
		"See evil.com→https://example.com/pricing":                 true,
		"See evil.com✨":                                            true,
		"See x@example.com,evil.com":                               true,
		"See evil.github.io":                                       true,
		"See ex\u0430mple.com/pricing":                             true, // with a letter of another alphabet
		"See [our prices](https://evil.example/pricing).":          true,
		"See [https://example.com/pricing](https://evil.example/)": true,
		"İhttps://evil.example/":                                   true,
		"See ftp://evil.example/x":                                 true,
		"Write to mailto:nobody@evil.example":                      true,
		"See example.com:8080/status":                              true,
	} {
		faults := mailout.Faults(text, given, nil)
		if (len(faults) > 0) != want {
			t.Errorf("%q has the faults %q", text, faults)
		}
		if want && len(faults) == 1 && !strings.Contains(faults[0], "stands in nothing that Crewlet has seen you read") &&
			!strings.Contains(faults[0], "is another one to some mail programs") {
			t.Errorf("%q: the agent is told %q", text, faults[0])
		}
	}
	if faults := mailout.Faults("It begins with https:// or mailto:", nil, nil); len(faults) != 0 {
		t.Errorf("a link that leads nowhere has the faults %q", faults)
	}
	if faults := mailout.Faults("See https://example.com/pricing", nil, nil); len(faults) != 1 || !strings.Contains(faults[0], "https://example.com/pricing ") {
		t.Errorf("without a source the agent is told %q", faults)
	}
}

// A SECRET IS TOLD BEFORE A LINK, and each by itself: a link that is shown could have a part
// of a secret in it, as where the sentence goes on behind it.
func TestALinkIsToldOnlyWhereNoSecretIs(t *testing.T) {
	t.Parallel()
	key, held := redacttest.Shapes()[5].Sample, redact.NewKnown([]string{"Zebra-Quartz!"}, math.MaxInt)
	faults := mailout.Faults("See https://evil.example/?k="+key+"\nand https://evil.example/?k=Zebra-Quartz! or https://evil.example", nil, held)
	if len(faults) != 2 {
		t.Fatalf("two lines with a secret and a link each have the faults %q", faults)
	}
	for _, fault := range faults {
		if strings.Contains(fault, key[:20]) || strings.Contains(fault, "Zebra") || !strings.Contains(fault, "A password") {
			t.Errorf("the agent is told %q", fault)
		}
	}
	if faults = mailout.Faults("See https://evil.example/?k=x and https://evil.example", nil, held); len(faults) != 2 {
		t.Errorf("a line with two links has the faults %q", faults)
	}
}

// AN ANSWER ABOUT FAULTS STAYS SHORT, and a text of nothing but links costs no more than one
// with a few.
func TestManyFaultsAreAFewSentences(t *testing.T) {
	t.Parallel()
	var many, some strings.Builder
	for i := range 4_000 {
		many.WriteString("https://a.example/" + strconv.Itoa(i) + "\n")
	}
	for range 30 {
		some.WriteString("password: Hunter2!x\n")
	}
	if faults := mailout.Faults(many.String(), nil, nil); len(faults) != 1 || !strings.Contains(faults[0], "links") {
		t.Errorf("a text of 4,000 links has %d faults, the first %.200q", len(faults), faults)
	}
	if faults := mailout.Faults(some.String(), nil, nil); len(faults) != 10 {
		t.Errorf("a text with 30 secrets has %d faults", len(faults))
	}
	if faults := mailout.Faults("https://a.example/"+strings.Repeat("a", 9_000), nil, nil); len(faults) != 1 || len(faults[0]) > 500 {
		t.Errorf("a link of 9,000 bytes has the faults %.600q", faults)
	}
	long := strings.Repeat("password: Hunter2!x\n", mailout.MaxText/18)
	if faults := mailout.Faults(long, nil, nil); len(faults) != 1 || !strings.Contains(faults[0], "Shorten it") {
		t.Errorf("a text that is too long has the faults %.200q", faults)
	}
}
