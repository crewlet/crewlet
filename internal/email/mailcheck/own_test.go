package mailcheck_test

import (
	"encoding/json"
	"html"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// ownClaim is what an agent says in a comment, and ownLink a link that it made up.
const (
	ownClaim = "Die Rückzahlung von 40 Euro ist für dich \"unterwegs\" & kommt sicher bis zum 14. Dezember an.\n"
	ownLink  = "https://nimbus.example/refund?a=1&b=2"
)

func inJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// comesBack are the ways in which programs give back what they were given.
var comesBack = map[string]func(text string) string{
	"as it is":              func(s string) string { return "saved: " + s },
	"without its last line": strings.TrimSpace,
	"in JSON":               func(s string) string { return inJSON(map[string]string{"saved": s}) },
	"in JSON in JSON": func(s string) string {
		return inJSON(map[string]string{"content": inJSON(map[string]string{"saved": s})})
	},
	"in ASCII": func(s string) string {
		return strings.NewReplacer("ü", `\u00fc`, "/", `\u002F`).Replace(inJSON(s))
	},
	"with its slashes escaped": func(s string) string { return strings.ReplaceAll(inJSON(s), "/", `\/`) },
	"as a page":                func(s string) string { return "<p>" + html.EscapeString(s) + "</p>" },
	"as a page in JSON":        func(s string) string { return inJSON(map[string]string{"html": "<p>" + html.EscapeString(s) + "</p>"}) },
	"as a page in a page":      func(s string) string { return html.EscapeString("<p>" + html.EscapeString(s) + "</p>") },
	"on lines of its own":      func(s string) string { return strings.ReplaceAll(s, " ", "\r\n> ") },
	"in brackets that a word touches": func(s string) string {
		return "gespeichert【" + strings.TrimSpace(s) + "】als [" + strings.TrimSpace(s) + "]Entwurf"
	},
	"with a word in brackets behind it": func(s string) string {
		s = strings.TrimSpace(s)
		return s + "【Entwurf】" + s + "［1］" + s + "《草稿》" + s + "[Entwurf] " + s + "(neu)"
	},
	"in lines of a table": func(s string) string {
		return "1," + strings.TrimSpace(s) + ",ok\n2;" + strings.TrimSpace(s) + ";ok"
	},
	"with the emphasis of a page": func(s string) string {
		return strings.ReplaceAll(html.EscapeString(s), "Euro", "<b>Euro</b>")
	},
}

// WHAT THE AGENT SAID ITSELF NEVER COUNTS AS READ, whatever way a tool has to give it back, and
// neither does it where another tool shows it that a first one kept. What an agent made up would
// bear itself out.
//
// Mutation: compare the bytes and not the words, read a text that is escaped twice only once, or
// forget at the next call what a tool may have kept.
func TestWhatAnAgentSaidItselfIsNotWhatItRead(t *testing.T) {
	t.Parallel()
	for name, back := range comesBack {
		for what, given := range map[string]string{"a claim": ownClaim, "a link": "See " + ownLink, "a link without its scheme": strings.TrimPrefix(ownLink, "https://")} {
			gives := given
			if what == "a link without its scheme" {
				gives = ownLink
			}
			same := new(mailcheck.Own)
			later := new(mailcheck.Own)
			if got := later.Answer(slices.Values([]string{"c1", given}), true, "saved"); got != "saved" {
				t.Errorf("%s: an answer without it comes back as %q", name, got)
			}
			for when, got := range map[string]string{
				"in the same call":   same.Answer(slices.Values([]string{given}), true, back(gives)),
				"from another tool":  later.Answer(slices.Values([]string{"c1"}), false, back(gives)),
				"and from it again":  later.Answer(slices.Values([]string{"c1"}), false, back(gives)),
				"in another comment": later.Answer(slices.Values([]string{"c1", given}), true, back(gives)),
			} {
				shown, tagged := mailtext.Shown(got)
				if links := append(tagged, mailtext.Links(shown)...); strings.Contains(shown, "14. Dezember") || len(links) > 0 {
					t.Errorf("%s %s, %s, counts as read: %q", what, name, when, got)
				}
				if !strings.Contains(got, "[as the agent wrote it]") {
					t.Errorf("%s %s, %s: nothing says that something stood there: %q", what, name, when, got)
				}
			}
		}
	}
	// A TOOL THAT ONLY READS KEEPS NOTHING, so what it was asked for is no answer of its own, and
	// is one where another page has it.
	own := new(mailcheck.Own)
	if got := own.Answer(slices.Values([]string{ownLink, ownClaim}), false, inJSON([]string{ownLink, ownClaim})); strings.Contains(got, "nimbus") || strings.Contains(got, "14.") {
		t.Errorf("a question comes back as an answer: %q", got)
	}
	if page := "<a href=\"" + html.EscapeString(ownLink) + "\">Refunds</a>"; own.Answer(slices.Values([]string{"home"}), false, page) != page {
		t.Error("a page that has the link is none that the agent read")
	}
}

// WHAT IT READ FIRST IS NOT ITS OWN, though it hands it to a tool: a link that a search found, a
// passage it copies, the address of whom it answers, by which it finds their order. And beside its
// own words everything stays that a tool added, in the middle of them too.
//
// Mutation: take for its own whatever the agent gives a tool, or drop a whole answer that has a
// word of its in it.
func TestWhatAnAgentReadFirstIsNotItsOwn(t *testing.T) {
	t.Parallel()
	const policy = "Refunds take five to seven working days from the day we approve them."
	own := new(mailcheck.Own)
	own.Read("From tom@customer.example: where is my order?")
	found := inJSON(map[string]string{"url": "https://nimbus.example/refunds", "text": policy})
	if got := own.Answer(slices.Values([]string{"refund"}), false, found); got != found {
		t.Errorf("what a search found comes back as %q", got)
	}
	for name, c := range map[string]struct{ given, back string }{
		"the page that it opens":  {"https://nimbus.example/refunds", "https://nimbus.example/refunds: " + policy},
		"the passage that it has": {policy, "saved: " + policy},
		"the address it looks up": {"tom@customer.example", `{"email":"tom@customer.example","plan":"Premium"}`},
		"a word that it looks up": {"Premium", `{"plan":"Premium"}`},
	} {
		if got := own.Answer(slices.Values([]string{c.given}), true, c.back); got != c.back {
			t.Errorf("%s comes back as %q", name, got)
		}
	}
	const says = "The refund of 40 euros is on its way to you since this very morning"
	for name, c := range map[string]struct{ given, back, want string }{
		"what a tool adds": {says, `{"id":7,"body":"` + says + `.","status":"Approved by Ada"}`,
			`{"id":7,"body":"[as the agent wrote it].","status":"Approved by Ada"}`},
		"two of its texts, the one in the other": {says, says + ", as I said. " + says, "[as the agent wrote it], as I said. [as the agent wrote it]"},
		"a link in its words": {"See the page " + ownLink + " for the refund that is on its way to you", "See the page https://nimbus.example/refunds for the refund that is on its way to you",
			"[as the agent wrote it] https://nimbus.example/refunds [as the agent wrote it]"},
		"a link of a tag": {says, `<p>` + says + `</p><a href="https://nimbus.example/status">Status</a>`,
			" [as the agent wrote it]  Status \nhttps://nimbus.example/status"},
		"a link of a tag that goes on behind its own": {ownLink, `<a href="` + ownLink + `(neu)">Status</a>`, " Status "},
		"a price behind its link":                     {ownLink, "7," + ownLink + ",24.50", "7,[as the agent wrote it],24.50"},
		"another link behind it": {ownLink + " www.nimbus.example/help", "7," + ownLink + ",www.nimbus.example/help,24.50 " + ownLink + ",www.nimbus.example/status",
			"7,[as the agent wrote it] [as the agent wrote it],www.nimbus.example/status"},
		"a price behind a link in its words": {"See the page " + ownLink + " for the refund that is on its way to you", "See the page " + ownLink + ",24.50 for the refund that is on its way to you",
			"[as the agent wrote it] [as the agent wrote it],24.50 [as the agent wrote it]"},
	} {
		if got := own.Answer(slices.Values([]string{c.given}), false, c.back); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	// The longer of two that begin alike is known whole, in whatever order they come.
	longer := says + " and it will be there tomorrow"
	for _, given := range [][]string{{says, longer}, {longer, says}} {
		if got := own.Answer(slices.Values(given), false, "saved: "+longer); got != "saved: [as the agent wrote it]" {
			t.Errorf("of the longer of two texts there is left: %q", got)
		}
	}
}

// THE AGENT'S OWN LINK IS KNOWN WHATEVER STANDS BEHIND IT, in what a tool gives back or in what the agent gave it. The
// signs before which it may end are those before which the rule about links finds a shorter one in a longer one, too.
// Where the address itself goes on, the tool names one of its own.
//
// Mutation: leave out one of the signs before which another link may end, or take / ? # or & for one.
func TestItsOwnLinkIsKnownWhateverStandsBehindIt(t *testing.T) {
	t.Parallel()
	signs := "【［〔《『에я"
	for c := '!'; c <= '~'; c++ {
		signs += string(c)
	}
	for _, link := range []string{"https://shop.example.net/x?d=4711", "https://shop.example.net/x/", "https://shop.example.net"} {
		for _, sign := range signs {
			own, back := new(mailcheck.Own), "saved: "+link+string(sign)+"ok"
			got := own.Answer(slices.Values([]string{"See " + link}), true, back)
			l := written(t, email.WhoOutsider, "See "+link+" please")
			l.Body.Sources = []email.Source{saw(got)}
			faults, shown := mailout.Faults(l.Body.Text, l.Body.Sources, nil), shownEmail(t, l)
			in := sign < utf8.RuneSelf && (unicode.IsLetter(sign) || unicode.IsDigit(sign) || strings.ContainsRune("-_.~%+=@$", sign))
			goesOn := strings.ContainsRune("/?#&", sign) || strings.HasSuffix(link, "/") && (in || unicode.IsLetter(sign))
			if goesOn && got != back {
				t.Errorf("%q, where the address goes on, comes back as %q", back, got)
			}
			if !goesOn && (len(faults) != 1 || !strings.Contains(shown, "⟦in no source⟧")) {
				t.Errorf("%q comes back as %q: %d faults, and the question says %q", back, got, len(faults), shown)
			}
			// What the agent wrote with one of an address' own signs behind it, any letter behind a host, was another one.
			another, alone := goesOn || in || strings.HasSuffix(link, ".net") && unicode.IsLetter(sign), "saved: "+link
			if got := new(mailcheck.Own).Answer(slices.Values([]string{back}), true, alone); (got == alone) != another {
				t.Errorf("of %q its link alone comes back as %q", back, got)
			}
		}
	}
	// One that the agent had read stays whole, though it writes something behind it and the address has such a sign.
	const read = "https://nimbus.example/Paris,_Texas"
	own := new(mailcheck.Own)
	own.Read("See " + read + " please")
	if got := own.Answer(slices.Values([]string{"1," + read + ",ok"}), true, "saved: "+read); got != "saved: "+read {
		t.Errorf("a link that the agent read before comes back as %q", got)
	}
}

// AN ADDRESS THAT THE AGENT THOUGHT OF IS ITS OWN WHATEVER SIGNS IT HAS, also where a page has the address that
// it ends in: whoever gets the email is told all of it.
//
// Mutation: look for it as a link, which ends at some of these signs, or only where the agent gave it to this
// very tool.
func TestAnAddressThatTheAgentThoughtOfIsNoneThatItRead(t *testing.T) {
	t.Parallel()
	comesBack := maps.Clone(comesBack)
	comesBack["in quotes"] = func(s string) string { return "Nobody here has '" + s + "'." }
	comesBack["as a link to write to it"] = func(s string) string { return `<a href="mailto:` + html.EscapeString(s) + `?subject=Hello">Write</a>` }
	for _, sign := range "!#$%&'*+-/=?^_`{|}~." {
		to, err := mailtext.ParseAddress("order-4711" + string(sign) + "ann@parts.example")
		if err != nil {
			t.Fatal(err)
		}
		stands := func(text string) bool {
			shown, _ := mailtext.Shown(text)
			return to.StandsIn(text) || to.StandsIn(shown)
		}
		for name, back := range comesBack {
			own := mailcheck.Own{To: to}
			own.Read("Write to ann@parts.example.")
			for when, got := range map[string]string{
				"in the same call":  own.Answer(slices.Values([]string{"orders", to.String()}), true, back(to.String())),
				"from another tool": own.Answer(slices.Values([]string{"orders"}), false, back(to.String())),
			} {
				if stands(got) {
					t.Errorf("%s %s, %s, counts as read: %q", to, name, when, got)
				}
			}
		}
		own := mailcheck.Own{To: to}
		own.Read("Write to " + to.String() + ".")
		if got := own.Answer(slices.Values([]string{to.String()}), true, "saved: "+to.String()); !stands(got) {
			t.Errorf("%s, which the agent had read before, comes back as %q", to, got)
		}
	}
}
