package mailread_test

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// notice is a mail server's notice with this report in it, between its words for people and
// the message that came back.
func notice(kind, report string) []byte {
	return lines("Subject: Undelivered Mail Returned to Sender", "Auto-Submitted: auto-replied",
		"Content-Type: multipart/report; report-type=delivery-status; boundary=b", "",
		"--b", "", "Your message to nobody@example.org could not be delivered: 550 5.1.1 User unknown.",
		"--b", "Content-Type: "+kind, "", report,
		"--b", "Content-Type: message/rfc822", "", "Subject: Our offer", "", "Our price is 40.", "--b--")
}

// reportOn is a report on one address, whose lines these are.
func reportOn(lines ...string) string {
	return "Reporting-MTA: dns; mx.example.org\r\nArrival-Date: Wed, 9 Dec 2026 08:29:58 +0000\r\n\r\n" + strings.Join(lines, "\r\n") + "\r\n"
}

// TestAReturnedEmailSaysWhy has notices as mail servers write them: of a missing address, of a
// full inbox, of one refused as spam, and of those that say no reason in a code.
func TestAReturnedEmailSaysWhy(t *testing.T) {
	t.Parallel()
	const to, failed = "Final-Recipient: rfc822; nobody@example.org", "Action: failed"
	for what, c := range map[string]struct {
		report string
		want   mailtext.Failure
	}{
		"no such address, by Postfix": {reportOn(to, "Original-Recipient: rfc822;nobody@example.org", failed, "Status: 5.1.1",
			"Remote-MTA: dns; mail.example.org", "Diagnostic-Code: smtp; 550 5.1.1 <nobody@example.org>: Recipient address", "    rejected: User unknown"),
			mailtext.NoSuchAddress},
		"no such address, by Exim, whose status is always the same": {reportOn(failed, "Final-Recipient: rfc822;nobody@example.org", "Status: 5.0.0",
			"Remote-MTA: dns; mail.example.org", "Diagnostic-Code: smtp; 550-5.1.1 The email account that you tried to reach does not exist.", " 550 5.1.1 Please try again"),
			mailtext.NoSuchAddress},
		"no such address, by Exchange": {reportOn("Final-Recipient: rfc822;nobody@example.org", failed, "Status: 5.1.10",
			"Diagnostic-Code: smtp;550 5.1.10 RESOLVER.ADR.RecipientNotFound; Recipient not found by SMTP address lookup"), mailtext.NoSuchAddress},
		"no such address, without a status": {reportOn(to, failed, "Diagnostic-Code: SMTP; 550 5.1.1 User unknown"), mailtext.NoSuchAddress},
		"no such address, with a remark":    {reportOn(to, "ACTION: Failed (for good)", "status: 5.1.1 (bad destination mailbox address)"), mailtext.NoSuchAddress},

		"a full inbox":                       {reportOn(to, failed, "Status: 5.2.2", "Diagnostic-Code: smtp; 552 5.2.2 Mailbox full"), mailtext.InboxFull},
		"a full inbox, after days of trying": {reportOn(to, failed, "Status: 4.2.2", "Diagnostic-Code: smtp; 452-4.2.2 The recipient's inbox is out of storage space."), mailtext.InboxFull},
		"a full inbox, by Exim":              {reportOn(failed, to, "Status: 5.0.0", "Diagnostic-Code: smtp; 552 5.2.2 Over quota"), mailtext.InboxFull},

		"spam":           {reportOn(to, failed, "Status: 5.7.1", "Diagnostic-Code: smtp; 550-5.7.1 Our system has detected that this message is likely unsolicited mail."), mailtext.RefusedAsSpam},
		"spam, by Exim":  {reportOn(failed, to, "Status: 5.0.0", "Diagnostic-Code: smtp; 554 5.7.1 Message rejected as spam"), mailtext.RefusedAsSpam},
		"another policy": {reportOn(to, failed, "Status: 5.7.509", "Diagnostic-Code: smtp;550 5.7.509 Access denied"), mailtext.RefusedAsSpam},

		// THE WORDS OF A SERVER COUNT FOR NOTHING, whatever they say.
		"words alone":                    {reportOn(to, failed, "Status: 5.0.0", "Diagnostic-Code: smtp; 550 no such user, mailbox full, spam"), mailtext.Unsaid},
		"a code within the words":        {reportOn(to, failed, "Status: 5.0.0", "Diagnostic-Code: smtp; 550 no user, 5.1.1"), mailtext.Unsaid},
		"a program's own code":           {reportOn(to, failed, "Status: 5.0.0", "Diagnostic-Code: X-Unix; 550 5.1.1"), mailtext.Unsaid},
		"no answer in days":              {reportOn(to, failed, "Status: 4.4.1", "Diagnostic-Code: X-Postfix; connect to mail.example.org[192.0.2.25]:25: Connection timed out"), mailtext.Unsaid},
		"a status that can't be read":    {reportOn(to, failed, "Status: none", "Diagnostic-Code: smtp;"), mailtext.Unsaid},
		"neither a status nor an answer": {reportOn(to, failed), mailtext.Unsaid},
		"an action that nobody knows":    {reportOn(to, "Action: expired", "Status: 4.4.7"), mailtext.Unsaid},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			for _, kind := range []string{"message/delivery-status", "Message/Global-Delivery-Status; charset=utf-8"} {
				m := mailread.Read(notice(kind, c.report))
				if err := m.Validate(); err != nil {
					t.Error(err)
				}
				if m.Notice == nil || *m.Notice != (mailread.Notice{Why: c.want, To: address(t, "nobody@example.org")}) {
					t.Errorf("as %s: it says %+v, want %s about nobody@example.org", kind, m.Notice, c.want)
				}
			}
		})
	}
}

// A NOTICE IS NOT ALWAYS ONE OF FAILURE. A server sends one as well when it has tried for some
// hours and goes on, and whoever is told then that the email came back writes it a second time.
func TestOnlyAFailureIsAReturnedEmail(t *testing.T) {
	t.Parallel()
	const to, other = "Final-Recipient: rfc822; nobody@example.org", "Final-Recipient: rfc822; ann@example.org"
	nobody, unsaid := address(t, "nobody@example.org"), &mailread.Notice{Why: mailtext.Unsaid}
	report := func(report string) []byte { return notice("message/delivery-status", report) }
	inside := "Content-Type: message/rfc822\r\n\r\n" + string(report(reportOn(to, "Action: failed", "Status: 5.1.1")))
	for what, c := range map[string]struct {
		message []byte
		want    *mailread.Notice
	}{
		"still tried":           {report(reportOn(to, "Action: delayed", "Status: 4.4.1", "Diagnostic-Code: smtp; 550 5.1.1 no")), nil},
		"still tried, in words": {report(reportOn(to, "Action: Delayed (will be retried)", "Status: 4.4.1")), nil},
		"arrived":               {report(reportOn(to, "Action: delivered", "Status: 2.0.0")), nil},
		"passed on":             {report(reportOn(to, "Action: relayed")), nil},
		"passed on to a list":   {report(reportOn(to, "Action: expanded")), nil},
		"no report":             {lines("Subject: Undelivered", "", "Hi. This is the qmail-send program at example.org.", "<nobody@example.org>: 5.1.1"), nil},
		"a report in what it has": {lines("Subject: Look at this", "Content-Type: multipart/mixed; boundary=c", "", "--c", "", "What is this?",
			"--c", inside, "--c--"), nil},

		"the second of two addresses": {report(reportOn(other, "Action: delivered", "Status: 2.0.0", "", to, "Action: failed", "Status: 5.2.2")),
			&mailread.Notice{Why: mailtext.InboxFull, To: nobody}},
		"no empty line before the address": {report("Reporting-MTA: dns; mx.example.org\r\n" + to + "\r\nAction: failed\r\nStatus: 5.1.1"),
			&mailread.Notice{Why: mailtext.NoSuchAddress, To: nobody}},
		"three empty lines before it": {report("\r\nReporting-MTA: dns; mx.example.org\r\n\r\n\r\n\r\n" + to + "\r\nAction: failed\r\nStatus: 5.1.1"),
			&mailread.Notice{Why: mailtext.NoSuchAddress, To: nobody}},
		"no action":                  {report(reportOn(to, "Status: 5.1.1")), &mailread.Notice{Why: mailtext.NoSuchAddress, To: nobody}},
		"no address":                 {report(reportOn("Action: failed", "Status: 5.1.1")), &mailread.Notice{Why: mailtext.NoSuchAddress}},
		"an address that is none":    {report(reportOn("Final-Recipient: x400; /CN=nobody/", "Action: failed", "Status: 5.1.1")), &mailread.Notice{Why: mailtext.NoSuchAddress}},
		"an address in brackets":     {report(reportOn("Final-Recipient: rfc822;<nobody@example.org>", "Action: failed")), &mailread.Notice{Why: mailtext.Unsaid, To: nobody}},
		"an address without a kind":  {report(reportOn("Final-Recipient: nobody@example.org", "Action: failed")), &mailread.Notice{Why: mailtext.Unsaid, To: nobody}},
		"nothing about an address":   {report("Reporting-MTA: dns; mx.example.org\r\n"), unsaid},
		"lines that are none":        {report(reportOn(to, "Action: failed", "Status: 5.1.1", "and more words")), unsaid},
		"nothing":                    {report(""), unsaid},
		"what it says behind 100 KB": {report("X-Fill: a\r\n" + strings.Repeat(" "+strings.Repeat("a", 97)+"\r\n", 1024) + "\r\n" + to + "\r\nAction: failed"), unsaid},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read(c.message)
			if err := m.Validate(); err != nil || m.Broken != "" {
				t.Fatalf("it is broken by %q, and passes with %v", m.Broken, err)
			}
			if (m.Notice == nil) != (c.want == nil) || c.want != nil && *m.Notice != *c.want {
				t.Errorf("it says %+v, want %+v", m.Notice, c.want)
			}
		})
	}
}

// A REPORT SAYS THE SAME HOWEVER IT WAS SENT. In base64 its lines may end with a line feed alone, and
// read as one line it would be a failure without a reason, also where the server still tries.
//
// Mutation: go by CRLF alone.
func TestAReportSaysTheSameHoweverItWasSent(t *testing.T) {
	t.Parallel()
	const to = "Final-Recipient: rfc822; nobody@example.org"
	full := &mailread.Notice{Why: mailtext.InboxFull, To: address(t, "nobody@example.org")}
	for said, want := range map[string]*mailread.Notice{
		reportOn(to, "Action: delayed", "Status: 4.4.1"): nil,
		reportOn(to, "Action: failed", "Status: 5.2.2"):  full,
	} {
		for sent, report := range map[string]string{
			"7bit":                     said,
			"quoted-printable":         strings.ReplaceAll(said, "o", "=6F"),
			"base64":                   base64.StdEncoding.EncodeToString([]byte(said)),
			"base64\r\nX-Lines: by LF": base64.StdEncoding.EncodeToString([]byte(strings.ReplaceAll(said, "\r\n", "\n"))),
		} {
			m := mailread.Read(notice("message/global-delivery-status\r\nContent-Transfer-Encoding: "+sent, report))
			if err := m.Validate(); err != nil || (m.Notice == nil) != (want == nil) || want != nil && *m.Notice != *want {
				t.Errorf("as %q %q says %+v (%v), want %+v", sent, said, m.Notice, err, want)
			}
		}
	}
}

// codes are the ways to write one that says that an address does not exist.
var codes = regexp.MustCompile(`5\.1\.(1|2|3|6|10)( |\r|$)`)

// FuzzReport holds that no report says of an address that nobody has it, unless a code that says
// so stands in it, and that no word of a server's comes through.
func FuzzReport(f *testing.F) {
	f.Add(reportOn("Final-Recipient: rfc822; nobody@example.org", "Action: failed", "Status: 5.0.0", "Diagnostic-Code: smtp; 550-5.1.1 no"))
	f.Add(reportOn("Final-Recipient: rfc822;<a@example.org>", "Action: delayed", "Status: 4.2.2", "", "Action: failed (x)", "Status: 5.7.1 (y)"))
	f.Add("\r\n\r\nAction:\r\n\tfailed\r\nDiagnostic-Code: smtp;")
	f.Fuzz(func(t *testing.T, report string) {
		m := holds(t, overSMTP(notice("message/delivery-status", report)))
		if m.Notice == nil {
			return
		}
		if m.Notice.Why == mailtext.NoSuchAddress && !codes.MatchString(report) {
			t.Errorf("it says that nobody has %s, and no code does", m.Notice.To)
		}
		said, err := json.Marshal(m.Notice)
		if err != nil || strings.Contains(strings.Replace(string(said), m.Notice.To.String(), "", 1), " ") {
			t.Errorf("it says %s (%v)", said, err)
		}
	})
}
