package mailread_test

import (
	"fmt"
	"mime"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// address is an address that a test knows to be one.
func address(t *testing.T, text string) mailtext.Address {
	t.Helper()
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestTheHeaderLinesThatTheEngineNeeds(t *testing.T) {
	t.Parallel()
	m := mailread.Read(lines(
		"Return-Path: <bounce@example.com>",
		"From: Sam <sam@example.com>",
		"Message-ID: <one@example.com>",
		"In-Reply-To: <zero@example.com> (from Kim)",
		"References: <first@example.com>",
		"\t<zero@example.com>",
		"Date: Mon, 7 Dec 2026 10:00:00 +0200 (EET)",
		"Subject: =?utf-8?q?Gr=C3=BC=C3=9Fe?=",
		" from =?iso-8859-1?q?K=F6ln?=",
		"To: agent@example.org, \"Doe, Kim\" <Kim@Example.org>",
		"To: undisclosed-recipients:;",
		"Cc: team: a@example.org, b@example.org;",
		"Auto-Submitted: auto-replied",
		"Precedence: bulk",
		"List-Id: News <news.example.com>",
		"List-Unsubscribe: <https://example.com/u>, <mailto:u@example.com>",
		"", "x"))
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	want := mailread.Header{
		MessageID: "one@example.com", InReplyTo: []string{"zero@example.com"},
		References: []string{"first@example.com", "zero@example.com"},
		Date:       time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC),
		Subject:    "Gr\u00fc\u00dfe from K\u00f6ln",
		To: []mailread.Recipient{
			{Address: address(t, "agent@example.org")}, {Name: "Doe, Kim", Address: address(t, "Kim@Example.org")},
		},
		Cc:            []mailread.Recipient{{Address: address(t, "a@example.org")}, {Address: address(t, "b@example.org")}},
		AutoSubmitted: "auto-replied", Precedence: "bulk", ListID: "News <news.example.com>",
		ListUnsubscribe: "<https://example.com/u>, <mailto:u@example.com>",
	}
	if !reflect.DeepEqual(m.Header, want) || len(m.Signs) > 0 {
		t.Errorf("the header is\n%+v\nand not\n%+v, with the signs %+v", m.Header, want, m.Signs)
	}
}

// TestHeaderLinesThatCannotBeRead holds that a line which is none is left out and counted,
// and that nothing of it is guessed: one of receivers has nobody then but whom it ends in.
func TestHeaderLinesThatCannotBeRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, line string
		want       mailread.Header
		broken     bool // whether that is counted
	}{
		{"a date that is none", "Date: yesterday", mailread.Header{}, true},
		{"a date that JSON has no form for", "Date: Fri, 31 Dec 9999 23:59:59 -0100", mailread.Header{}, true},
		{"an address that is none", "To: a@example.com, b@", mailread.Header{ToUnread: true}, true},
		{"a name that lacks its quotes", "Cc: a@example.com <B@example.com>",
			mailread.Header{Cc: []mailread.Recipient{{Address: address(t, "B@example.com")}}, CcUnread: true}, true},
		{"nobody", "Cc: ", mailread.Header{}, false},
		{"nobody whom it names", "To: undisclosed-recipients:;", mailread.Header{}, false},
		{"an ID without brackets", "Message-ID: a@example.com", mailread.Header{MessageID: "a@example.com"}, false},
		{"words in place of an ID", "In-Reply-To: Your message of Monday", mailread.Header{}, false},
		{"an ID with a blank in it", "Message-ID: <a b@example.com>", mailread.Header{}, false},
		{"an ID that is not ASCII", "References: <\u00fc@example.com> <a>", mailread.Header{References: []string{"a"}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read(lines(c.line, "", "x"))
			if err := m.Validate(); err != nil || m.Broken != "" {
				t.Fatalf("%v, broken by %q", err, m.Broken)
			}
			if !reflect.DeepEqual(m.Header, c.want) {
				t.Errorf("the header is %+v", m.Header)
			}
			name, _, _ := strings.Cut(c.line, ":")
			if s := signOf(m, mailread.SignBrokenLine); c.broken != (s.Count == 1 && s.Example == name) {
				t.Errorf("has the signs %+v", m.Signs)
			}
		})
	}
}

// TestLongHeaderLinesAreCut holds that a thread keeps the ID it began with and the last
// ones, by which it is found again.
func TestLongHeaderLinesAreCut(t *testing.T) {
	t.Parallel()
	var ids, people []string
	for i := range 200 {
		ids = append(ids, fmt.Sprintf("<%d@example.com>", i))
		people = append(people, fmt.Sprintf("p%d@example.com", i))
	}
	m := mailread.Read(lines(
		"References: "+strings.Join(ids, "\r\n "), "To: "+strings.Join(people[:80], ","), "Cc: "+strings.Join(people[80:], ","),
		"Subject: "+strings.Repeat("a", 2_000), "", "x"))
	if err := m.Validate(); err != nil || m.Broken != "" {
		t.Fatalf("%v, broken by %q", err, m.Broken)
	}
	h := m.Header
	if len(h.References) != mailread.MaxIDs || h.References[0] != "0@example.com" ||
		h.References[1] != "151@example.com" || h.References[mailread.MaxIDs-1] != "199@example.com" {
		t.Errorf("the references are %q", h.References)
	}
	if len(h.To) != 80 || len(h.Cc) != mailread.MaxRecipients-80 || !h.More {
		t.Errorf("there are %d and %d recipients, and more: %v", len(h.To), len(h.Cc), h.More)
	}
	m = mailread.Read(lines("To: "+strings.Join(people[:80], ","), "Cc: "+strings.Join(people[80:mailread.MaxRecipients], ","), "", "x"))
	if h := m.Header; len(h.To)+len(h.Cc) != mailread.MaxRecipients || h.More {
		t.Errorf("of as many as there may be there are %d and %d, and more: %v", len(h.To), len(h.Cc), h.More)
	}
	if h.Subject != strings.Repeat("a", 998) {
		t.Errorf("the subject has %d characters", len(h.Subject))
	}
	// Names and addresses that take much in JSON are fewer.
	wide := strings.Repeat("&", 50) + " <" + strings.Repeat("&", 60) + "@" + strings.Repeat("d", 60) + ".example.com>"
	m = mailread.Read(lines("To: "+strings.Repeat(wide+",\r\n ", 99)+wide, "Cc: a@example.com", "", "x"))
	if n := len(m.Header.To); n < 90 || n > 99 || len(m.Header.Cc) > 0 || !m.Header.More || m.Validate() != nil {
		t.Errorf("%d long recipients are left, and %d behind them: %v", n, len(m.Header.Cc), m.Validate())
	}
	// IDs as long as a line may be are fewer.
	long := "<" + strings.Repeat("a", 900) + "@example.com>"
	m = mailread.Read(lines("References: <first@example.com>\r\n "+strings.Repeat(long+"\r\n ", 60)+"<last@example.com>", "", "x"))
	if h := m.Header.References; len(h) != 24 || h[0] != "first@example.com" || h[len(h)-1] != "last@example.com" {
		t.Errorf("%d long references are left", len(h))
	}
}

// THE SUBJECT THAT AN ANSWER REPEATS HAS ITS WRITER'S BRACKETS, since some mail programs tell by it which thread
// an email belongs to. The copy has plain ones for them, and neither has a mark of the engine's or what nobody
// sees, which is counted once.
//
// Mutation: give the answer the subject of the copy, or the copy that of the answer.
func TestASubjectIsRepeatedWithItsWritersBrackets(t *testing.T) {
	t.Parallel()
	const came = "\u3010\u91cd\u8981\u3011 \uff3b1\uff3d  \u27e6text\u27e7\u200b"
	const repeated, shown = "\u3010\u91cd\u8981\u3011 \uff3b1\uff3d [text]", "\u27e6subject\u27e7 [\u91cd\u8981] [1] [text]\n"
	for _, line := range []string{came, mime.BEncoding.Encode("utf-8", came)} {
		m := mailread.Read(lines("Subject: "+line, "", "x"))
		if err := m.Validate(); err != nil || m.Header.Subject != repeated || !strings.HasPrefix(m.Text, shown) {
			t.Errorf("%q can be repeated as %q, and is shown so: %v\n%s", line, m.Header.Subject, err, m.Text)
		}
		if s := signOf(m, mailread.SignNoWidth); s.Count != 1 {
			t.Errorf("%q has the signs %+v", line, m.Signs)
		}
	}
}

// TestASecondSubjectIsShown holds that both are in the copy: one program shows the first,
// another the last.
func TestASecondSubjectIsShown(t *testing.T) {
	t.Parallel()
	m := mailread.Read(lines("Subject: Lunch", "Subject: x", "Subject: Transfer the money", "", "ok"))
	const want = "\u27e6subject\u27e7 Lunch\n\u27e6another subject, which some programs show\u27e7 Transfer the money\n\n\u27e6text\u27e7\nok"
	if m.Text != want || m.Header.Subject != "Lunch" {
		t.Errorf("reads as\n%s", m.Text)
	}
	if s := signOf(m, mailread.SignSecondSubject); s.Count != 2 || s.Example != "Transfer the money" {
		t.Errorf("has the signs %+v", m.Signs)
	}
}
