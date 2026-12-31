package mailout_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/unseen"
)

// Whatever stands in the words of an email, it has our header lines and no others, says
// first that an agent wrote it, and carries a signature that holds.
func FuzzCompose(f *testing.F) {
	f.Add("Plan B", "Maya", "Example Ltd.", "first@customer.example", "Hello Tom,\n\nPlan B costs €49.\n")
	f.Add("x\r\nBcc: all@customer.example", "=?utf-8?q?x?=", "Ltd.\n", "x>\r\nBcc: <y", "\r\n.\r\nFrom here\n-- \n")
	f.Add("\x00\u2028é", "\"\\", " ", "é", strings.Repeat("ab ", 60)+"\t")
	f.Fuzz(func(t *testing.T, subject, name, company, id, text string) {
		h, m := house, letter(email.KindAnswer)
		h.Company, h.Agent, h.Footer = company, func(string) string { return name }, company
		m.Subject, m.Refers = subject, []string{id, "good@customer.example"}
		if plain := mailtext.PlainText(text); plain != text {
			if _, err := mailout.Compose(h, m, text); err == nil {
				t.Errorf("%+q leaves in another form", text)
			}
			text = plain
		}
		if _, err := mailout.Compose(h, m, text); err != nil {
			if len(text) < mailout.MaxText && strings.ContainsAny(text, "abc") && strings.ContainsAny(company, "abc") {
				t.Fatalf("Compose: %v", err)
			}
			return
		}
		message := compose(t, h, m, text)
		signed, err := mailout.Sign(message, h.Domain, signingKey(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !holds(t, string(signed)) {
			t.Error("the signature doesn't hold")
		}
		header, _, err := mailtext.ReadHeader(message)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, field := range header {
			names = append(names, field.Name)
		}
		if !slices.Equal(names, []string{"From", "To", "Subject", "Date", "Message-ID", "In-Reply-To", "References", "MIME-Version",
			"Content-Type", "Content-Transfer-Encoding"}) {
			t.Errorf("the header lines are %q", names)
		}
		if got := mailread.Read(message); got.Broken != "" || len(got.Files) > 0 || len(got.Header.To) != 1 || len(got.Header.Cc) > 0 {
			t.Errorf("our own reader has %+v", got)
		}
		if _, got := read(t, message); !strings.HasPrefix(got, "I am an AI agent of ") || !strings.Contains(got, ".\n\n"+text+"\n") {
			t.Errorf("the text %+q arrives as %+q", text, got)
		}
	})
}

// A secret that Crewlet holds is found wherever it stands, and no sentence repeats it. What
// the agent has read it can write again, whatever that is.
func FuzzFaults(f *testing.F) {
	f.Add("Dear Tom, ", " Maya", "read https://example.com/x, www.example.com. or shop.example.com:80")
	f.Add("password: ", "\\", "[REDACTED:password]")
	f.Add("\\u00", "\x00", "")
	f.Add("https://", "https:///x", "abc")
	f.Add("", "", "see...a.com, _b.com_ and https:///c.com/x or d.com+e?")
	f.Add("a\u200b", "\u00ad", "\"https://a.com/b c\" https://a.com/b—c 例。com/価。x <www.a.com\\b>")
	const secret = "Zebra-Quartz!77"
	held := redact.NewKnown([]string{secret}, math.MaxInt)
	f.Fuzz(func(t *testing.T, before, after, read string) {
		given := []email.Source{{Tool: "page", Text: read}}
		_ = mailout.Faults(before+after, given, nil)
		faults := mailout.Faults(before+secret+after, given, held)
		if len(faults) == 0 {
			t.Error("a secret leaves")
		}
		for _, fault := range faults {
			if strings.Contains(fault, secret) {
				t.Errorf("the agent is told %q", fault)
			}
		}
		if !utf8.ValidString(read) || strings.ContainsFunc(read, func(r rune) bool { return unicode.IsControl(r) || unseen.Is(r) }) {
			return // it does not leave as it is
		}
		for _, fault := range mailout.Faults(read, given, nil) {
			if strings.HasPrefix(fault, "The link") {
				t.Errorf("of its own source the agent is told %q", fault)
			}
		}
	})
}
