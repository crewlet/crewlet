package door

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// proofs is a result as mailproof gives it for one writer.
func proofs(from string, proven, both mailproof.Answer, reason mailproof.Reason) mailproof.Result {
	return mailproof.Result{Writer: address(from), Proven: proven, Both: both, Reason: reason}
}

// TestAWriterIsProvenOrNobodyIsAsked holds each answer of a proof to what becomes of the
// email. What nobody can tell is later, and never a no.
func TestAWriterIsProvenOrNobodyIsAsked(t *testing.T) {
	t.Parallel()
	const yes, no, unknown = mailproof.Yes, mailproof.No, mailproof.Unknown
	own := []string{"example.com", "Example.ORG", ""} // one that is none is nobody's
	for _, c := range []struct {
		what  string
		proof mailproof.Result
		want  Outcome
	}{
		{"one proof", proofs("tom@customer.example", yes, no, ""), ""},
		{"both", proofs("tom@customer.example", yes, yes, ""), ""},
		{"nothing proves it", proofs("tom@customer.example", no, no, mailproof.ReasonUnproven), Unproven},
		{"another domain is proven", proofs("tom@customer.example", no, no, mailproof.ReasonOtherDomain), OtherDomain},
		{"a silent DNS server", proofs("tom@customer.example", unknown, unknown, mailproof.ReasonNoAnswer), LaterDNS},
		{"too many questions", proofs("tom@customer.example", unknown, unknown, mailproof.ReasonTooManyQuestions), LaterDNS},
		{"no answer at all", proofs("tom@customer.example", "", "", ""), LaterDNS},

		{"no From line", mailproof.Result{Proven: no, Both: no, Reason: mailproof.ReasonNoFrom}, NoWriter},
		{"two From lines", mailproof.Result{Proven: no, Both: no, Reason: mailproof.ReasonSeveralFrom}, NoWriter},
		{"two addresses in From", mailproof.Result{Proven: no, Both: no, Reason: mailproof.ReasonSeveralWriters}, NoWriter},
		{"odd signs in the address", mailproof.Result{Proven: no, Both: no, Reason: mailproof.ReasonBrokenFrom}, NoWriter},
		{"broken header lines", mailproof.Result{Proven: no, Both: no, Reason: mailproof.ReasonBrokenHeader}, Broken},
		{"a client from inside a network", mailproof.Result{Proven: unknown, Both: unknown, Reason: mailproof.ReasonPrivateClient}, PrivateClient},

		{"a colleague with both proofs", proofs("jane@example.com", yes, yes, ""), ""},
		{"a colleague with one", proofs("jane@example.com", yes, no, ""), OwnDomain},
		{"a colleague with one, the other nobody can tell", proofs("jane@example.com", yes, unknown, ""), LaterDNS},
		{"a colleague with one, and no answer to the other", proofs("jane@example.com", yes, "", ""), LaterDNS},
		{"a colleague with none", proofs("jane@example.com", no, no, mailproof.ReasonUnproven), Unproven},
		{"below a domain of the company's", proofs("jane@mail.example.org", yes, no, ""), OwnDomain},
		{"beside it", proofs("jane@notexample.com", yes, no, ""), ""},

		{"an agent, replayed", proofs("maya@"+domain, yes, no, ""), FromHere},
		{"an agent, replayed through a server that SPF lists", proofs("maya@"+domain, yes, yes, ""), FromHere},
		{"an agent, while the DNS is silent", proofs("maya@"+domain, unknown, unknown, mailproof.ReasonNoAnswer), FromHere},
		{"below the agents' domain", proofs("maya@x."+domain, yes, yes, ""), FromHere},
	} {
		if got := writer(c.proof, "Agents.Example.com", own); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
	// Every reason there is has been thought of: none lets an email pass.
	for _, reason := range mailproof.Reasons {
		for _, answer := range []mailproof.Answer{no, unknown} {
			if got := writer(proofs("tom@customer.example", answer, answer, reason), domain, own); got == "" {
				t.Errorf("an email whose proof ended with %s, %s goes on", answer, reason)
			}
		}
	}
}

// TestNoFileThatRunsGetsIn: the four kinds that do something when they are opened, also
// where an honest file stands before them, and none of the others.
func TestNoFileThatRunsGetsIn(t *testing.T) {
	t.Parallel()
	bad := map[mailread.Kind]Outcome{
		mailread.KindProgram: Program, mailread.KindScript: Script,
		mailread.KindMacros: Macros, mailread.KindLockedArchive: LockedArchive,
	}
	for _, kind := range []mailread.Kind{
		mailread.KindText, mailread.KindPicture, mailread.KindDocument, mailread.KindArchive, mailread.KindProgram,
		mailread.KindScript, mailread.KindMacros, mailread.KindLockedArchive, mailread.KindLockedDocument,
		mailread.KindMessage, mailread.KindUnknown,
	} {
		list := []mailread.File{{Kind: mailread.KindDocument}, {Kind: kind}, {Kind: mailread.KindPicture}}
		if got := files(list); got != bad[kind] {
			t.Errorf("a file of the kind %s: %q, want %q", kind, got, bad[kind])
		}
	}
}

// TestAnArchiveThatMayBeLockedIsRefused: a RAR and a 7z may have a password, which the text beside
// it names, and mailread can't look into either. Neither can it into a file that is an archive by
// its name alone, since what opens a RAR looks for its beginning further in. A zip around either
// changes nothing. What can have none is named and goes on, such as the winmail.dat that Outlook
// adds to an honest email.
func TestAnArchiveThatMayBeLockedIsRefused(t *testing.T) {
	t.Parallel()
	const rar = "Rar!\x1a\x07\x01\x00\x21\x04\x00\x00"
	for _, c := range []struct {
		name, begins string
		want         Outcome
	}{
		{"invoice.rar", rar, SealedArchive}, // whose first header is the one of an encrypted one
		{"invoice.rar", "Rar!\x1a\x07\x00", SealedArchive},
		{"invoice.txt", "7z\xbc\xaf\x27\x1c\x00\x04", SealedArchive},
		{"invoice.rar", "one line on top\n" + rar, SealedArchive},
		{"offer.zip", zipOf(t, "invoice.rar", rar), SealedArchive},
		{"offer.zip", zipOf(t, "more.zip", zipOf(t, "invoice.7z", "7z\xbc\xaf\x27\x1c\x00\x04")), SealedArchive},
		{"offer.zip", zipOf(t, "log.gz", "\x1f\x8b\x08\x00"), ""},
		{"disk.vhdx", "vhdxfile", SealedArchive}, // BitLocker locks one
		{"winmail.dat", "\x78\x9f\x3e\x22", ""},
		{"offer.zip", "PK\x03\x04", ""}, // which is damaged
		{"log.gz", "\x1f\x8b\x08\x00", ""},
		{"log.bz2", "BZh91AY&SY", ""},
		{"log.xz", "\xfd7zXZ\x00", ""},
		{"log.zst", "\x28\xb5\x2f\xfd", ""},
		{"log.tar", strings.Repeat("a", 257) + "ustar", ""},
		{"log.lzh", "\x20\x00-lh5-", ""},
		{"log.cab", "MSCF", ""},
		{"disk.iso", strings.Repeat("\x00", 0x8001) + "CD001", ""},
	} {
		m := mailread.Read([]byte(strings.Join([]string{"From: tom@customer.example", "MIME-Version: 1.0",
			`Content-Type: multipart/mixed; boundary="b"`, "", "--b", "", "The password is 1234.", "--b",
			`Content-Type: application/octet-stream; name="` + c.name + `"`, "Content-Transfer-Encoding: base64", "",
			base64.StdEncoding.EncodeToString([]byte(c.begins + strings.Repeat("\x00\xff", 50))), "--b--", ""}, "\r\n")))
		if len(m.Files) != 1 || m.Files[0].Kind != mailread.KindArchive || !m.Files[0].Closed {
			t.Fatalf("%s: the email is broken: %q, or has no archive that nobody can look into: %+v", c.name, m.Broken, m.Files)
		}
		if got := files(m.Files); got != c.want {
			t.Errorf("%s that begins with %q is a %+v: %q, want %q", c.name, c.begins, m.Files[0], got, c.want)
		}
	}
}

// zipOf is a zip with one file in it.
func zipOf(t *testing.T, name, holds string) string {
	t.Helper()
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	w, err := z.Create(name)
	if err == nil {
		_, err = w.Write([]byte(holds + strings.Repeat("\x00\xff", 50)))
	}
	if err == nil {
		err = z.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// TestWhatAProgramWroteIsKnown tells an automatic reply, which nobody is woken for, from a
// notice or mass mail, which is refused, and both from what a person wrote.
func TestWhatAProgramWroteIsKnown(t *testing.T) {
	t.Parallel()
	person := address("tom@customer.example")
	for _, c := range []struct {
		what        string
		header      mailread.Header
		from        mailtext.Address
		reply, bulk bool
	}{
		{"a person", mailread.Header{}, person, false, false},
		{"a person whose program says so", mailread.Header{AutoSubmitted: "no"}, person, false, false},
		{"a holiday reply", mailread.Header{AutoSubmitted: "auto-replied"}, person, true, true},
		{"Gmail's holiday reply", mailread.Header{AutoSubmitted: "auto-replied", Precedence: "bulk"}, person, true, true},
		{"with a parameter", mailread.Header{AutoSubmitted: "Auto-Replied; owner-email=\"tom@customer.example\""}, person, true, true},
		{"with a comment", mailread.Header{AutoSubmitted: "auto-replied(vacation)"}, person, true, true},
		{"an older holiday program", mailread.Header{Precedence: "auto_reply"}, person, true, false},
		{"Exchange's holiday reply", mailread.Header{AutoSubmitted: "auto-generated"}, mailtext.Address{}, true, true},
		{"an empty return address alone", mailread.Header{}, mailtext.Address{}, true, false},
		{"a system's notice", mailread.Header{AutoSubmitted: "auto-generated"}, person, false, true},
		{"a word nobody knows", mailread.Header{AutoSubmitted: "auto-something"}, person, false, true},
		{"a mailing list", mailread.Header{ListID: "News <news.customer.example>"}, person, false, true},
		{"a newsletter", mailread.Header{ListUnsubscribe: "<https://customer.example/off>"}, person, false, true},
		{"bulk", mailread.Header{Precedence: "Bulk"}, person, false, true},
		{"list", mailread.Header{Precedence: "list"}, person, false, true},
		{"junk", mailread.Header{Precedence: "junk"}, person, false, true},
		{"another precedence", mailread.Header{Precedence: "first-class"}, person, false, false},
	} {
		if got := isAutomatic(c.header, c.from); got != c.reply {
			t.Errorf("%s is an automatic reply: %v, want %v", c.what, got, c.reply)
		}
		if got := isBulk(c.header); got != c.bulk {
			t.Errorf("%s is bulk: %v, want %v", c.what, got, c.bulk)
		}
	}
}

// TestTheFirstOneNamedAnswers has our agents stand in an email in each way there is: the
// first in To answers it, then the first in Cc, then the first that their server named.
func TestTheFirstOneNamedAnswers(t *testing.T) {
	t.Parallel()
	agent := func(handle string) email.Target { return email.Target{Agent: handle} }
	took := func(names ...string) (list []recipient) {
		for _, name := range names {
			list = append(list, recipient{address: address(name + "@" + domain), target: agent(name)})
		}
		return list
	}
	line := func(names ...string) (list []mailread.Recipient) {
		for _, name := range names {
			if !strings.Contains(name, "@") {
				name += "@" + domain
			}
			list = append(list, mailread.Recipient{Address: address(name)})
		}
		return list
	}
	for _, c := range []struct {
		what string
		to   []recipient
		h    mailread.Header
		want []email.Target
	}{
		{"in To", took("ben", "maya"), mailread.Header{To: line("tom@customer.example", "maya", "ben")}, []email.Target{agent("maya"), agent("ben")}},
		{"in Cc", took("ben", "maya"), mailread.Header{To: line("tom@customer.example"), Cc: line("maya", "ben")}, []email.Target{agent("maya"), agent("ben")}},
		{"one in each", took("ben", "maya"), mailread.Header{To: line("maya"), Cc: line("ben")}, []email.Target{agent("maya"), agent("ben")}},
		{"in neither", took("ben", "maya"), mailread.Header{To: line("tom@customer.example")}, []email.Target{agent("ben"), agent("maya")}},
		{"in capitals", took("ben", "maya"), mailread.Header{To: line("MAYA")}, []email.Target{agent("maya"), agent("ben")}},
		{"named and not brought", took("ben"), mailread.Header{To: line("maya", "ben")}, []email.Target{agent("ben")}},
		{"brought twice", took("ben", "ben"), mailread.Header{To: line("ben", "ben")}, []email.Target{agent("ben")}},
	} {
		if got := inOrder(c.to, c.h); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}

// TestAReportIsToldFromAReply: whoever takes a holiday reply for a report tells the agent
// that its email never arrived.
func TestAReportIsToldFromAReply(t *testing.T) {
	t.Parallel()
	for stated, want := range map[string]bool{
		"message/delivery-status": true, "message/global-delivery-status": true,
		"message/rfc822": false, "text/plain": false, "message/disposition-notification": false, "": false,
	} {
		if got := isReport([]mailread.File{{Stated: "text/plain"}, {Stated: stated}}); got != want {
			t.Errorf("a message with a part of the type %q is a report: %v, want %v", stated, got, want)
		}
	}
	if isReport(nil) {
		t.Error("a message without any part of its own is a report")
	}
}
