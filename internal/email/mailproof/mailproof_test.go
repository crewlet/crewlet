package mailproof_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

func TestTheWriterIsTheOneAddressOnTheOneFromLine(t *testing.T) {
	z := dns(map[string][]string{"TXT example.com": {"v=spf1 +all"}, "TXT example.org": {"v=spf1 +all"}})
	for name, c := range map[string]struct {
		header string
		writer string
		reason mailproof.Reason
	}{
		"one address":                    {"From: ada@example.com\r\n", "ada@example.com", ""},
		"a name beside it":               {"from: \"Lovelace, Ada\" <Ada@Example.com>\r\n", "Ada@example.com", ""},
		"a line in two":                  {"From: Ada\r\n <ada@example.com>\r\n", "ada@example.com", ""},
		"alone in a group":               {"From: Team: ada@example.com;\r\n", "ada@example.com", ""},
		"no line":                        {"Sender: ada@example.com\r\n", "", mailproof.ReasonNoFrom},
		"an empty line":                  {"From:\r\n", "", mailproof.ReasonNoFrom},
		"an empty group":                 {"From: undisclosed:;\r\n", "", mailproof.ReasonNoFrom},
		"two lines":                      {"From: ada@example.com\r\nFrom: bob@example.org\r\n", "", mailproof.ReasonSeveralFrom},
		"the same line twice":            {"From: ada@example.com\r\nFrom: ada@example.com\r\n", "", mailproof.ReasonSeveralFrom},
		"two lines in different letters": {"From: ada@example.com\r\nSubject: x\r\nfROM: bob@example.org\r\n", "", mailproof.ReasonSeveralFrom},
		"two addresses":                  {"From: ada@example.com, bob@example.org\r\n", "", mailproof.ReasonSeveralWriters},
		"two in a group":                 {"From: Team: ada@example.com, bob@example.org;\r\n", "", mailproof.ReasonSeveralWriters},
		"no address":                     {"From: Ada\r\n", "", mailproof.ReasonBrokenFrom},
		"an address and something else":  {"From: ada@example.com, nonsense\r\n", "", mailproof.ReasonBrokenFrom},
		"an address in no domain":        {"From: ada@localhost\r\n", "", mailproof.ReasonBrokenFrom},
		"an address that looks like one": {"From: ada@ex\u0430mple.com\r\n", "", mailproof.ReasonBrokenFrom},
		"a line that is none":            {"From: ada@example.com\r\nnonsense\r\n", "", mailproof.ReasonBrokenHeader},
		"a space before the colon":       {"From : ada@example.com\r\n", "", mailproof.ReasonBrokenHeader},
		"a line end that is none":        {"Subject: x\nFrom: ada@example.com\r\n", "", mailproof.ReasonBrokenHeader},
		"more lines than are read":       {strings.Repeat("X: y\r\n", mailtext.MaxHeader/6+1) + "From: ada@example.com\r\n", "", mailproof.ReasonBrokenHeader},
	} {
		// The return address is one that would prove ada@example.com.
		r := check(t, z, from("ada@example.com"), c.header+"\r\nHello\r\n")
		if r.Writer.String() != c.writer || r.Reason != c.reason {
			t.Errorf("%s: the writer is %q, for the reason %q; want %q, %q", name, r.Writer, r.Reason, c.writer, c.reason)
		}
		if want := map[bool]mailproof.Answer{true: mailproof.Yes, false: mailproof.No}[c.writer != ""]; r.Proven != want {
			t.Errorf("%s: proven %q, want %q", name, r.Proven, want)
		}
		if c.reason != "" && len(z.asked) > 0 {
			t.Errorf("%s: the DNS was asked %q about nobody", name, z.asked)
		}
	}
}

// Whoever sets From to another's address sets the others to his own, and proves himself.
func TestAProofForAnotherDomainProvesNothing(t *testing.T) {
	z := dns(map[string][]string{
		"TXT example.net":               {"v=spf1 ip4:" + client + " -all"},
		"TXT s1._domainkey.example.net": {edKey().record},
		"TXT _dmarc.example.net":        {"v=DMARC1; p=none"},
		"TXT example.com":               {"v=spf1 -all"},
		"TXT _dmarc.example.com":        {"v=DMARC1; p=reject"},
	})
	forged := signature{domain: "example.net"}.on("Sender: eve@example.net\r\nReply-To: eve@example.net\r\n" + letter)
	r := check(t, z, from("eve@example.net"), forged)
	if r.SPF.Verdict != mailproof.VerdictPass || r.Signatures[0].Verdict != mailproof.VerdictPass {
		t.Fatalf("the case is none, its own proofs do not hold: %+v", r)
	}
	if r.Proven != mailproof.No || r.Both != mailproof.No || r.Reason != mailproof.ReasonOtherDomain ||
		r.SPF.Aligned != mailproof.No || r.Signatures[0].Aligned != mailproof.No {
		t.Errorf("a forged From came out as %+v", r)
	}
	if r.Writer.String() != "ada@example.com" || r.Sender.String() != "eve@example.net" || r.ReplyTo.String() != "eve@example.net" {
		t.Errorf("the writer is %q, the sender %q, answers go to %q", r.Writer, r.Sender, r.ReplyTo)
	}
	for name, r := range map[string]mailproof.Result{
		"SPF alone":                       check(t, z, from("eve@example.net"), letter),
		"a signature alone":               check(t, z, from(""), forged),
		"SPF, and a signature that fails": check(t, z, from("eve@example.net"), strings.Replace(forged, "Hello M", "Hello, M", 1)),
	} {
		if r.Proven != mailproof.No || r.Reason != mailproof.ReasonOtherDomain {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestOneProofIsEnoughAndBothAreToldApart(t *testing.T) {
	key, list := edKey().record, "v=spf1 ip4:"+client+" -all"
	signed := signature{}.on(letter)
	for name, c := range map[string]struct {
		records      map[string][]string
		message      string
		proven, both mailproof.Answer
	}{
		"both":           {map[string][]string{"TXT example.com": {list}, "TXT s1._domainkey.example.com": {key}}, signed, mailproof.Yes, mailproof.Yes},
		"SPF alone":      {map[string][]string{"TXT example.com": {list}}, letter, mailproof.Yes, mailproof.No},
		"DKIM alone":     {map[string][]string{"TXT s1._domainkey.example.com": {key}}, signed, mailproof.Yes, mailproof.No},
		"neither":        {nil, signed, mailproof.No, mailproof.No},
		"no record":      {nil, letter, mailproof.No, mailproof.No},
		"another server": {map[string][]string{"TXT example.com": {"v=spf1 ip4:192.0.2.99 -all"}}, letter, mailproof.No, mailproof.No},
	} {
		if r := check(t, dns(c.records), from("ada@example.com"), c.message); r.Proven != c.proven || r.Both != c.both {
			t.Errorf("%s: proven %q and both %q, want %q and %q: %+v", name, r.Proven, r.Both, c.proven, c.both, r)
		}
	}
}

func TestASignatureThatHoldsProvesItsDomain(t *testing.T) {
	for name, k := range map[string]key{"Ed25519": edKey(), "RSA": rsaKey()} {
		for _, form := range []string{"simple", "relaxed"} {
			s := signature{key: k, form: form, names: "from:To:SUBJECT:Date:Message-ID:Subject:X-Missing", more: "t=1; x=99999999999; i=ada@mail.example.com;"}
			z := dns(map[string][]string{"TXT s1._domainkey.example.com": {k.record}})
			r := check(t, z, from(""), s.on(letter))
			if want := (mailproof.Proof{Domain: "example.com", Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}); len(r.Signatures) != 1 ||
				r.Signatures[0] != want || r.Proven != mailproof.Yes || r.Writer.Domain() != "example.com" {
				t.Errorf("%s, %s: %+v", name, form, r)
			}
		}
	}
}

// RFC 6376 section 3.2 lets spaces, tabs and folds stand around each part of a tag, and a
// header line's name is the same in any case. Signers use both.
func TestASignatureIsReadHoweverItIsWritten(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}})
	for name, change := range map[string][]string{
		"folded with tabs":      {"\r\n ", "\r\n\t"},
		"tabs in it":            {"d=example.com;", "\td\t=\texample.com\t;", "h=From:To:", "h=\r\n\tFrom\t:\tTo :"},
		"its name in small":     {"DKIM-Signature", "dkim-signature"},
		"its name as Go has it": {"DKIM-Signature", "Dkim-Signature"},
	} {
		for _, form := range []string{"simple", "relaxed"} {
			message := signature{form: form, write: func(line string) string {
				changed := strings.NewReplacer(change...).Replace(line)
				if changed == line {
					t.Fatalf("%s: there is nothing to change in %q", name, line)
				}
				return changed
			}}.on(letter)
			if r := check(t, z, from(""), message); r.Proven != mailproof.Yes {
				t.Errorf("%s, %s: %+v", name, form, r.Signatures)
			}
		}
	}
}

// Each of these is a message that was signed with the domain's own key, or says so, and
// that no longer is what was signed, or was never signed whole.
func TestASignatureHoldsOnlyOverWhatIsRead(t *testing.T) {
	k, r := edKey(), rsaKey()
	altered := func(old, new string) string {
		signed := signature{names: "From:To:Subject:Date:Subject"}.on(letter)
		if !strings.Contains(signed, old) {
			t.Fatalf("there is no %q to change", old)
		}
		return strings.Replace(signed, old, new, 1)
	}
	written := func(old, new string) string {
		return signature{write: func(line string) string {
			if !strings.Contains(line, old) {
				t.Fatalf("there is no %q to change in %q", old, line)
			}
			return strings.Replace(line, old, new, 1)
		}}.on(letter)
	}
	for name, c := range map[string]struct {
		message string
		record  string // of the key, the right one where it is empty
		want    mailproof.Verdict
	}{
		"nothing was changed": {signature{}.on(letter), "", mailproof.VerdictPass},
		"another word":        {altered("how  are", "who  are"), "", mailproof.VerdictFail},
		"a word more":         {altered("you?\r\n", "you?\r\nPay now.\r\n"), "", mailproof.VerdictFail},
		"another subject":     {altered("Subject: Hello", "Subject: Goodbye"), "", mailproof.VerdictFail},
		"another writer":      {altered("Ada <ada@", "Bob <bob@"), "", mailproof.VerdictFail},
		// The signature holds: it is over the lower line, and says it is over one.
		"a subject on top":        {"Subject: Pay now\r\n" + signature{}.on(letter), "", mailproof.VerdictPolicy},
		"a subject below":         {strings.Replace(signature{}.on(letter), "Message-ID:", "Subject: Pay now\r\nMessage-ID:", 1), "", mailproof.VerdictPolicy},
		"a subject on top of two": {"Subject: Pay now\r\n" + signature{names: "From:Subject:Subject"}.on(letter), "", mailproof.VerdictFail},
		"half a line end":         {altered("Maya,\r\n", "Maya,\n"), "", mailproof.VerdictPolicy},
		"the other half":          {altered("Maya,\r\n", "Maya,\r"), "", mailproof.VerdictPolicy},
		"one at the end":          {altered("you?\r\n", "you?\r\n\r"), "", mailproof.VerdictPolicy},
		"one at the beginning": {strings.Replace(signature{}.on(strings.Replace(letter, "\r\nHello M", "\r\n\r\nHello M", 1)), "\r\n\r\nHello M", "\r\n\nHello M", 1),
			"", mailproof.VerdictPolicy},
		"a subject nobody signed": {signature{names: "From:To:Date"}.on(letter), "", mailproof.VerdictPolicy},
		"a writer nobody signed":  {signature{names: "To:Subject:Date"}.on(letter), "", mailproof.VerdictPolicy},
		"a name that begins so":   {signature{names: "From:Subject-X:Subjec"}.on(letter), "", mailproof.VerdictPolicy},
		"a writer's like that":    {signature{names: "From-X:Fro:Subject"}.on(letter), "", mailproof.VerdictPolicy},
		"a part of the body":      {signature{more: "l=12;"}.on(letter), "", mailproof.VerdictPolicy},
		"all of the body for now": {signature{more: "l=32;"}.on(letter), "", mailproof.VerdictPolicy},
		"SHA-1":                   {signature{key: r, hash: "sha1"}.on(letter), r.record, mailproof.VerdictPolicy},
		"more names than any":     {signature{names: "From:Subject" + strings.Repeat(":X", 199)}.on(letter), "", mailproof.VerdictPolicy},
		"as many as there may be": {signature{names: "From:Subject" + strings.Repeat(":X", 198)}.on(letter), "", mailproof.VerdictPass},
		"past its time":           {signature{more: "t=1; x=2;"}.on(letter), "", mailproof.VerdictPermError},
		"for somebody else":       {signature{more: "i=ada@example.org;"}.on(letter), "", mailproof.VerdictPermError},
		"another version":         {written("v=1", "v=2"), "", mailproof.VerdictPermError},
		"a tag twice":             {written("s=s1;", "s=s1; d=example.com;"), "", mailproof.VerdictNeutral},
		"a tag that is none":      {written("s=s1;", "s=s1; nonsense;"), "", mailproof.VerdictNeutral},
		"a tag without a name":    {written("s=s1;", "s=s1; =x;"), "", mailproof.VerdictNeutral},
		"no selector":             {written("s=s1;", ""), "", mailproof.VerdictNeutral},
		"a letter outside ASCII":  {written("s=s1;", "s=s1; n=\u00e4;;"), "", mailproof.VerdictNeutral},
		"a sign nobody sees":      {written("s=s1;", "s=s1; n=\x01;"), "", mailproof.VerdictNeutral},
		"the last of them":        {written("s=s1;", "s=s1; n=\x7f;"), "", mailproof.VerdictNeutral},
		"the one ahead of it":     {written("s=s1;", "s=s1; n=~;"), "", mailproof.VerdictPass},
		"no domain":               {signature{domain: "localhost"}.on(letter), "", mailproof.VerdictNeutral},
		"no key":                  {signature{}.on(letter), "-", mailproof.VerdictPermError},
		"a key taken back":        {signature{}.on(letter), "v=DKIM1; k=ed25519; p=", mailproof.VerdictPermError},
		"a broken key":            {signature{}.on(letter), k.record[:len(k.record)-8], mailproof.VerdictPermError},
		"no key on it":            {signature{}.on(letter), "v=DKIM1; k=ed25519", mailproof.VerdictPermError},
		"a key of another kind":   {signature{}.on(letter), r.record, mailproof.VerdictPermError},
		"a key for other things":  {signature{}.on(letter), k.record + "; s=other", mailproof.VerdictPermError},
		"somebody else's key":     {signature{key: newRSAKey(1024)}.on(letter), r.record, mailproof.VerdictFail},
		"a key that is tried out": {signature{}.on(letter), k.record + "; t=y", mailproof.VerdictPass},
		// It holds, and the library cannot say so: the package's doc has it.
		"another b= than its own": {signature{more: "z=Date:=20Mon,=2002=20Feb=202026;"}.on(letter), "", mailproof.VerdictFail},
	} {
		record := c.record
		if record == "" {
			record = k.record
		}
		got := check(t, dns(map[string][]string{"TXT s1._domainkey.example.com": {record}, "TXT s1._domainkey.localhost": {record}}), from(""), c.message)
		proven := map[bool]mailproof.Answer{true: mailproof.Yes, false: mailproof.No}[c.want == mailproof.VerdictPass]
		if len(got.Signatures) != 1 || got.Signatures[0].Verdict != c.want || got.Proven != proven {
			t.Errorf("%s: proven %q by %+v, want %q", name, got.Proven, got.Signatures, c.want)
		}
	}

	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {k.record, k.record}})
	if got := check(t, z, from(""), signature{}.on(letter)); got.Proven != mailproof.No {
		t.Errorf("one of two keys was picked: %+v", got)
	}
}

// Whoever holds one signed message can put a line on top of it. A reader goes by the one on
// top, so an old message would be new each time he sends it, and answer what he likes.
func TestNoLineOnTopOfASignedOneGoesUnseen(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}})
	verdict := func(message string) mailproof.Verdict {
		r := check(t, z, from(""), message)
		if want := map[bool]mailproof.Answer{true: mailproof.Yes, false: mailproof.No}[r.Signatures[0].Verdict == mailproof.VerdictPass]; r.Proven != want {
			t.Errorf("proven %q by %+v", r.Proven, r.Signatures)
		}
		return r.Signatures[0].Verdict
	}
	for _, line := range mailproof.Lines {
		one, another := string(line)+": <1@example.com>\r\n", strings.ToUpper(string(line))+": <2@example.com>\r\n"
		message := "From: ada@example.com\r\n" + one + "Subject: x\r\n\r\nHello\r\n"
		once, twice := signature{names: "From:Subject:" + string(line)}, signature{names: "From:Subject:" + string(line) + ":" + string(line)}
		for what, c := range map[string]struct {
			message string
			want    mailproof.Verdict
		}{
			"signed":                    {once.on(message), mailproof.VerdictPass},
			"another on top":            {another + once.on(message), mailproof.VerdictPolicy},
			"two of the other on top":   {another + another + once.on(message), mailproof.VerdictPolicy},
			"two that nobody signed":    {signature{names: "From:Subject"}.on(another + message), mailproof.VerdictPass},
			"the same on top":           {strings.ToUpper(string(line)) + ":  <1@example.com> \r\n" + once.on(message), mailproof.VerdictPass},
			"another below":             {strings.Replace(once.on(message), "Subject: x\r\n", "Subject: x\r\n"+another, 1), mailproof.VerdictPolicy},
			"two that are both signed":  {twice.on(another + message), mailproof.VerdictPass},
			"a third on top of two":     {one + twice.on(another+message), mailproof.VerdictPolicy},
			"another, and it says none": {another + twice.on(message), mailproof.VerdictFail},
		} {
			if got := verdict(c.message); got != c.want {
				t.Errorf("%s, %s: %q, want %q", line, what, got, c.want)
			}
		}
	}
}

// A signature need not be over any line but From. Which ones may be somebody else's is said,
// since nothing in the message shows it: a Content-Type that is not signed can be changed
// into one with which a reader finds only the words that the writer quoted.
func TestTheLinesThatNothingProvesAreNamed(t *testing.T) {
	all := "From: ada@example.com\r\nSubject: x\r\n"
	for _, line := range mailproof.Lines {
		all += string(line) + ": x\r\n"
	}
	all += "X-Other: x\r\n\r\nHello\r\n"
	key, list := edKey().record, "v=spf1 ip4:"+client+" -all"
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {key}, "TXT s1._domainkey.example.net": {key}, "TXT example.com": {list}, "TXT example.net": {list}})
	but := func(lines ...mailproof.Line) []mailproof.Line {
		return slices.DeleteFunc(slices.Clone(mailproof.Lines), func(l mailproof.Line) bool { return slices.Contains(lines, l) })
	}
	for name, c := range map[string]struct {
		returns, message string
		want             []mailproof.Line
	}{
		"a signature over no other line": {"", signature{names: "From:Subject"}.on(all), mailproof.Lines},
		"one over some": {"", signature{names: "From:Subject:Date:MESSAGE-ID:content-type"}.on(all),
			but(mailproof.LineDate, mailproof.LineMessageID, mailproof.LineContentType)},
		"two over some each": {"", signature{names: "From:Subject:Date"}.on(signature{names: "From:Subject:To"}.on(all)), but(mailproof.LineDate, mailproof.LineTo)},
		"another domain's": {"", signature{domain: "example.net", names: "From:Subject:Date"}.on(signature{names: "From:Subject:To"}.on(all)),
			but(mailproof.LineTo)},
		"one that does not hold": {"", strings.Replace(signature{names: "From:Subject:Date"}.on(signature{names: "From:Subject:To"}.on(all)), "b=", "b=AAAA", 1),
			but(mailproof.LineTo)},
		"only what is there":             {"", signature{names: "From:Subject"}.on(letter), []mailproof.Line{mailproof.LineDate, mailproof.LineMessageID, mailproof.LineTo}},
		"from its server, too":           {"ada@example.com", signature{names: "From:Subject"}.on(all), mailproof.Lines}, // which can be sending it on
		"from another domain's, too":     {"eve@example.net", signature{names: "From:Subject"}.on(all), mailproof.Lines},
		"from its server alone":          {"ada@example.com", all, nil},
		"proven by nothing whatsoever":   {"", all, nil},
		"signed, and changed since then": {"", strings.Replace(signature{names: "From:Subject"}.on(all), "Hello", "Goodbye", 1), nil},
	} {
		if r := check(t, z, from(c.returns), c.message); !slices.Equal(r.Unproven, c.want) {
			t.Errorf("%s: %q is not proven, want %q: %+v", name, r.Unproven, c.want, r)
		}
	}
}

func TestAMessageOfHeaderLinesAloneCanBeSigned(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}})
	for _, form := range []string{"simple", "relaxed"} {
		for _, end := range []string{"", "\r\n", "\r\n\r\n\r\n"} {
			if r := check(t, z, from(""), signature{form: form}.on("From: ada@example.com\r\nSubject: x\r\n"+end)); r.Proven != mailproof.Yes {
				t.Errorf("%s, with %q behind the lines: %+v", form, end, r.Signatures)
			}
		}
	}
}

// RFC 8301: a key under 1,024 bits proves nothing, though the signature holds.
func TestASignatureWithAShortKeyProvesNothing(t *testing.T) {
	t.Setenv("GODEBUG", "rsa1024min=0") // makes and uses the short one
	for bits, want := range map[int]mailproof.Answer{1016: mailproof.No, 1024: mailproof.Yes} {
		k := newRSAKey(bits)
		z := dns(map[string][]string{"TXT s1._domainkey.example.com": {k.record}})
		if r := check(t, z, from(""), signature{key: k}.on(letter)); r.Proven != want {
			t.Errorf("%d bits: proven %q, want %q: %+v", bits, r.Proven, want, r.Signatures)
		}
	}
}

func TestOnlyTheFirstSignaturesAreLookedAt(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}})
	message := signature{}.on(letter)
	for i := range mailproof.MaxSignatures {
		if r := check(t, z, from(""), message); r.Proven != mailproof.Yes || len(r.Signatures) != i+1 {
			t.Fatalf("with %d on top of it, the good one was not found: %+v", i, r)
		}
		message = signature{domain: fmt.Sprintf("d%d.example.net", i)}.on(message)
	}
	r := check(t, z, from(""), message)
	if r.Proven != mailproof.No || len(r.Signatures) != mailproof.MaxSignatures || r.Signatures[0].Domain != "d4.example.net" {
		t.Errorf("one too far down was looked at: %+v", r)
	}
	if slices.Contains(z.asked, "TXT s1._domainkey.example.com.") {
		t.Errorf("its key was asked for: %q", z.asked)
	}
}

// A signature over the ones below it (as a mail service may add) holds as the lines stand.
func TestASignatureMayBeOverAnotherOne(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}, "TXT s1._domainkey.example.net": {edKey().record}})
	below := signature{}.on(letter)
	r := check(t, z, from(""), signature{domain: "example.net", names: "From:Subject:DKIM-Signature"}.on(below))
	if len(r.Signatures) != 2 || r.Signatures[0].Verdict != mailproof.VerdictPass || r.Signatures[1].Verdict != mailproof.VerdictPass {
		t.Errorf("%+v", r.Signatures)
	}
}

func TestANoticeIsProvenByTheNameOfItsServer(t *testing.T) {
	z := dns(map[string][]string{"TXT mail.example.com": {"v=spf1 exists:%{l}.%{o}.%{h}.example.org -all"},
		"A postmaster.mail.example.com.mail.example.com.example.org": {"127.0.0.2"}, "TXT _dmarc.example.com": {"v=DMARC1; p=none"}})
	r := check(t, z, envelope(client, "Mail.Example.com", ""), letter)
	if want := (mailproof.Proof{Domain: "mail.example.com", Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}); r.SPF != want || r.Proven != mailproof.Yes {
		t.Errorf("%+v", r)
	}
	// A return address counts, and then the name does not.
	if r := check(t, z, envelope(client, "mail.example.com", "bounce@example.net"), letter); r.Proven != mailproof.No || r.SPF.Domain != "example.net" {
		t.Errorf("the server's name proved a message that has a return address: %+v", r)
	}
	for _, helo := range []string{"", "localhost", "[" + client + "]", client, "mail.example.com evil", "mail.example.com."} {
		r := check(t, z, envelope(client, helo, ""), letter)
		if want := (mailproof.Proof{Verdict: mailproof.VerdictNone, Aligned: mailproof.No}); r.SPF != want || r.Proven != mailproof.No {
			t.Errorf("hello from %q: %+v", helo, r)
		}
	}
}

// The address of a load balancer is in place of the other server's. It is on this side's
// networks, which a domain may well list, and the message is lost if the answer is no.
func TestAClientFromInsideANetworkIsNeitherProvenNorRefused(t *testing.T) {
	z := dns(map[string][]string{"TXT example.com": {"v=spf1 +all"}, "TXT s1._domainkey.example.com": {edKey().record}})
	for _, address := range []string{
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", // RFC 1918
		"100.64.0.1", "100.127.255.255", // RFC 6598
		"127.0.0.1", "::1", "169.254.1.1", "fe80::1", "fe80::1%eth0", "fc00::1", "fdff::1",
		"::ffff:10.0.0.1", "::ffff:100.64.0.1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "255.255.255.255",
		"64:ff9b::a00:5",         // 10.0.0.5 behind a translator
		"192.0.2.1", "240.0.0.1", // for documentation, and for nothing yet
	} {
		for what, message := range map[string]string{"a proven message": signature{}.on(letter), "a broken one": "nonsense"} {
			r := check(t, z, envelope(address, "mail.example.com", "ada@example.com"), message)
			if r.Proven != mailproof.Unknown || r.Both != mailproof.Unknown || r.Reason != mailproof.ReasonPrivateClient || len(z.asked) > 0 {
				t.Errorf("%s from %s: %+v after %q", what, address, r, z.asked)
			}
		}
	}
	for _, address := range []string{client, "::ffff:" + client, "2606:4700::1", "100.63.255.255", "100.128.0.0", "172.32.0.1", "11.0.0.1"} {
		if r := check(t, z, envelope(address, "mail.example.com", "ada@example.com"), letter); r.Proven != mailproof.Yes {
			t.Errorf("from %s: %+v", address, r)
		}
	}
	if r, err := mailproof.Check(t.Context(), z, mailproof.Envelope{}, []byte(letter)); err != nil || r.Reason != mailproof.ReasonPrivateClient {
		t.Errorf("from nowhere: %+v, %v", r, err)
	}
}

func TestSPFEndsAfterTenLookups(t *testing.T) {
	chain := func(n int) map[string][]string {
		// The first record takes no lookup, and each of the others one.
		records := map[string][]string{"TXT example.com": {"v=spf1 include:i1.example.com -all"}}
		for i := 1; i < n; i++ {
			records[fmt.Sprintf("TXT i%d.example.com", i)] = []string{fmt.Sprintf("v=spf1 include:i%d.example.com -all", i+1)}
		}
		records[fmt.Sprintf("TXT i%d.example.com", n)] = []string{"v=spf1 +all"}
		return records
	}
	for name, c := range map[string]struct {
		records map[string][]string
		want    mailproof.Verdict
	}{
		"ten":      {chain(10), mailproof.VerdictPass},
		"eleven":   {chain(11), mailproof.VerdictPermError},
		"for ever": {map[string][]string{"TXT example.com": {"v=spf1 include:example.com +all"}}, mailproof.VerdictPermError},
		"round and round": {map[string][]string{"TXT example.com": {"v=spf1 redirect=a.example.com"},
			"TXT a.example.com": {"v=spf1 redirect=example.com"}}, mailproof.VerdictPermError},
		"ten empty ones": {map[string][]string{"TXT example.com": {"v=spf1" + strings.Repeat(" a:a.example.com", 10) + " +all"}}, mailproof.VerdictPass},
		"eleven of them": {map[string][]string{"TXT example.com": {"v=spf1" + strings.Repeat(" a:a.example.com", 11) + " +all"}}, mailproof.VerdictPermError},
		"two records":    {map[string][]string{"TXT example.com": {"v=spf1 +all", "v=spf1 +all"}}, mailproof.VerdictPermError},
		"a broken one":   {map[string][]string{"TXT example.com": {"v=spf1 ip4:nonsense +all"}}, mailproof.VerdictPermError},
	} {
		r := check(t, dns(c.records), from("ada@example.com"), letter)
		if proven := map[bool]mailproof.Answer{true: mailproof.Yes, false: mailproof.No}[c.want == mailproof.VerdictPass]; r.SPF.Verdict != c.want || r.Proven != proven {
			t.Errorf("%s: proven %q with %+v, want %q", name, r.Proven, r.SPF, c.want)
		}
	}
}

// RFC 7208 section 5.5: a client whose reverse name nobody can say has none, and the terms
// behind `ptr` go on. Each record lists the client. But a name that a term refuses may
// have been there, and then it is no pass.
func TestASilentReverseNameHidesNoOtherTerm(t *testing.T) {
	for record, want := range map[string]mailproof.Answer{
		"ptr": mailproof.Yes, "+PTR": mailproof.Yes, "+ptr:example.org ptr": mailproof.Yes, "+include:i.example.com": mailproof.Yes,
		"-ptr": mailproof.Unknown, "~ptr": mailproof.Unknown, "?ptr": mailproof.Unknown, "ptr -PTR:example.org": mailproof.Unknown,
		"-include:i.example.com": mailproof.Unknown, "~Include:i.example.com": mailproof.Unknown, "?include:i.example.com": mailproof.Unknown,
	} {
		z := dns(map[string][]string{"TXT example.com": {"v=spf1 " + record + " ip4:" + client + " -all"}, "TXT i.example.com": {"v=spf1 ptr -all"}})
		z.answer = func(_ int, question string) ([]string, error, bool) {
			return nil, errTimeout, question == "PTR "+client
		}
		if r := check(t, z, from("ada@example.com"), letter); r.Proven != want {
			t.Errorf("%s: proven %q with %+v, want %q", record, r.Proven, r.SPF, want)
		}
	}
}

// The library's words are the verdicts, so one that nobody knows here would be no result.
func TestEachResultOfSPFIsAVerdict(t *testing.T) {
	for record, want := range map[string]mailproof.Verdict{
		"v=spf1 +all": mailproof.VerdictPass, "v=spf1 -all": mailproof.VerdictFail, "v=spf1 ~all": mailproof.VerdictSoftFail,
		"v=spf1 ?all": mailproof.VerdictNeutral, "v=spf1": mailproof.VerdictNeutral, "v=spf2 +all": mailproof.VerdictNone, "v=spf1 all+": mailproof.VerdictPermError,
	} {
		if r := check(t, dns(map[string][]string{"TXT example.com": {record}}), from("ada@example.com"), letter); r.SPF.Verdict != want {
			t.Errorf("%s: %q, want %q", record, r.SPF.Verdict, want)
		}
	}
}

// "- all" is a common slip for "-all". Read as an "all" of its own, it would let everybody
// write for the domain.
func TestAMistakeInAnSPFRecordOpensItToNobody(t *testing.T) {
	const listed = "93.184.215.99"
	for _, mistake := range []string{"- all", "~ all", "-all. all", "-all; all", "\u2013all all", "--all all", "a: all", "include: all", "ip4: all", "ip4 all", "all/24 all"} {
		z := dns(map[string][]string{"TXT example.com": {"v=spf1 ip4:" + listed + " " + mistake}})
		if r := check(t, z, from("ada@example.com"), letter); r.Proven != mailproof.No || r.SPF.Verdict != mailproof.VerdictPermError {
			t.Errorf("%s, another server: proven %q with %+v", mistake, r.Proven, r.SPF)
		}
		if r := check(t, z, envelope(listed, "mail.example.com", "ada@example.com"), letter); r.Proven != mailproof.Yes {
			t.Errorf("%s, the server listed ahead of it: proven %q with %+v", mistake, r.Proven, r.SPF)
		}
	}
}

// Names go to the DNS as they come out of a record and of a stranger's words.
func TestOnlyWhatCanBeANameIsAskedFor(t *testing.T) {
	long := strings.Repeat("a", 63)
	longest := strings.Repeat(long+".", 3) + strings.Repeat("a", 61) // 253 characters
	for spec, asked := range map[string]string{
		"a:Mail.Example.COM":      "A mail.example.com.",
		"a:mail.example.com.":     "A mail.example.com.",
		"a:_spf.example.com":      "A _spf.example.com.",
		"a:%{h}":                  "", // the HELO is an IP address in brackets
		"a:" + client:             "", // which a resolver would hand back without asking
		"a:a..example.com":        "",
		"a:a%_b.example.com":      "",
		"a:Az09-_aZ.example.com":  "A az09-_az.example.com.",
		"a:a[b.example.com":       "",
		"a:a{b.example.com":       "",
		"a:a:b.example.com":       "",
		"a:\u212aelvin.example":   "", // in lower case it is an ASCII k
		"a:a" + long + ".example": "",
		"a:" + longest:            "A " + longest + ".",
		"a:" + longest + "a":      "",
	} {
		z := dns(map[string][]string{"TXT example.com": {"v=spf1 " + spec + " -all"}, "A " + client: {client}})
		check(t, z, envelope(client, "["+client+"]", "ada@example.com"), letter)
		if got := strings.Join(slices.DeleteFunc(slices.Clone(z.asked), func(q string) bool { return !strings.HasPrefix(q, "A ") }), " "); got != asked {
			t.Errorf("%s asked %q, want %q", spec, got, asked)
		}
	}
}

func TestARecordTooLongForOneIsNone(t *testing.T) {
	for length, want := range map[int]mailproof.Verdict{8192: mailproof.VerdictPass, 8193: mailproof.VerdictNone} {
		record := "v=spf1 " + strings.Repeat(" ", length-11) + "+all"
		if r := check(t, dns(map[string][]string{"TXT example.com": {"something else", record}}), from("ada@example.com"), letter); len(record) != length || r.SPF.Verdict != want {
			t.Errorf("%d bytes: %+v, want %q", len(record), r.SPF, want)
		}
	}
}

func TestAnAddressThatMayPassForTheWritersIsReported(t *testing.T) {
	for line, want := range map[string]string{
		"From: ada@example.com":                                                     "",
		"From: \"ada@example.com\" <ada@example.com>":                               "",
		"From: \"'ADA@example.com'\" <ada@example.com>":                             "",
		"From: \"at @home\" <ada@example.com>":                                      "",
		"From: \"boss@example.org\" <ada@example.com>":                              "boss@example.org",
		"From: \"The boss (boss@example.org)\" <ada@example.com>":                   "boss@example.org",
		"From: \"'boss@example.org' via x\" <ada@example.com>":                      "boss@example.org",
		"From: \"<boss@example.org>\" <ada@example.com>":                            "boss@example.org",
		"From: ada@example.com (boss@example.org)":                                  "boss@example.org",
		"From: \"boss@example.org\": ada@example.com;":                              "boss@example.org",
		"From: =?utf-8?q?boss=40exam?= =?utf-8?q?ple.org?= <ada@example.com>":       "boss@example.org",
		"From: \"\uff42oss\uff20example\uff0eorg\" <ada@example.com>":               "boss@example.org", // wide letters
		"From: \"bo\u200bss@exam\u2060ple.o\u00adrg\" <ada@example.com>":            "boss@example.org", // characters without width
		"From: \"bo\u200dss@exam\u200cple.o\ufe0frg\" <ada@example.com>":            "boss@example.org", // and those that a name can need
		"From: \"\u06cc\u200c\u062e bo\u200css@example.org\" <ada@example.com>":     "boss@example.org", // as this one does ahead of it
		"From: \"bo\u070fss\u0600@example.org\" <ada@example.com>":                  "boss@example.org", // and those around a number, one of them a hair's breadth
		"From: \"mail boss@example.org or eve@example.net now.\" <ada@example.com>": "boss@example.org",
		"From: \"write to boss@example.org!\" <ada@example.com>":                    "boss@example.org",
		"From: \"{boss@example.org}\" <ada@example.com>":                            "boss@example.org",
		"From: \"bo\\ss@example.org\" <ada@example.com>":                            "boss@example.org", // as it is without the \\
		"From: \"ada@example.com\u2028boss@example.org\" <ada@example.com>":         "boss@example.org", // a line's end
		// Whatever has grown onto it, a person reads it all the same.
		"From: \"boss@example.org's office\" <ada@example.com>":          "boss@example.org",
		"From: \"boss@example.org/CEO\" <ada@example.com>":               "boss@example.org",
		"From: \"boss@example.org|CEO\" <ada@example.com>":               "boss@example.org",
		"From: \"boss@example.org&co\" <ada@example.com>":                "boss@example.org",
		"From: \"boss@example.org_CEO\" <ada@example.com>":               "boss@example.org",
		"From: \"boss@example.org..CEO\" <ada@example.com>":              "boss@example.org",
		"From: \"boss@example.org.25\" <ada@example.com>":                "boss@example.org",
		"From: \"The CEO...boss@example.org...\" <ada@example.com>":      "boss@example.org",
		"From: \"\u00bbboss@example.org\u00ab\" <ada@example.com>":       "boss@example.org",
		"From: \"ada@example.com|boss@example.org\" <ada@example.com>":   "boss@example.org",
		"From: \"at@boss@example.org\" <ada@example.com>":                "boss@example.org",
		"From: \"the.boss@example.org\" <ada@example.com>":               "the.boss@example.org",
		"From: \"007@example.org\" <ada@example.com>":                    "007@example.org",
		"From: \"'ada@example.com' boss@example.org\" <ada@example.com>": "boss@example.org",
		"From: \"'@example.org boss@example.org\" <ada@example.com>":     "boss@example.org",
		// Also if with that it is too long for an address.
		"From: \"CEO" + strings.Repeat("-", 62) + "boss@example.org\" <ada@example.com>": "boss@example.org",
		"From: \"boss@example.org" + strings.Repeat("-", 60) + "CEO\" <ada@example.com>": "boss@example.org",
		"From: \"boss@example.org" + strings.Repeat(".C", 130) + "\" <ada@example.com>":  "boss@example.org" + strings.Repeat(".c", 119),
		// The writer's own is no other, whatever stands around it.
		"From: \"ada@example.com's office\" <ada@example.com>":       "",
		"From: \"(*ada@example.com*)\" <ada@example.com>":            "",
		"From: \"ada@example.com.\" <ada@example.com>":               "",
		"From: \"ada@example @example.org boss@\" <ada@example.com>": "",
	} {
		r := check(t, dns(nil), from("ada@example.com"), line+"\r\nSubject: x\r\n\r\n")
		if r.Shown.String() != want || r.Writer.String() != "ada@example.com" {
			t.Errorf("%s: shows %q beside %q, want %q", line, r.Shown, r.Writer, want)
		}
	}
	// Mail programs decode this one, and show two addresses in one.
	if r := check(t, dns(nil), from(""), "From: =?utf-8?b?Ym9zc0BleGFtcGxlLm9yZw==?=@example.net\r\n\r\n"); r.Shown.String() != "boss@example.org" {
		t.Errorf("shows %q beside %q", r.Shown, r.Writer)
	}
	// A sign that may stand in an address belongs to it where the writer's has it.
	for line, want := range map[string]string{
		"From: \"o'brien@example.com\" <O'Brien@example.com>": "",
		"From: \"_ada@example.com\" <_ada@example.com>":       "",
		"From: \"brien@example.com\" <o'brien@example.com>":   "brien@example.com",
	} {
		if r := check(t, dns(nil), from(""), line+"\r\n\r\n"); r.Shown.String() != want {
			t.Errorf("%s: shows %q beside %q, want %q", line, r.Shown, r.Writer, want)
		}
	}
	for lines, want := range map[string]string{
		"Reply-To: Ada@example.com":                                             "",
		"Reply-To: ada@example.com, Eve <eve@example.net>":                      "eve@example.net",
		"Reply-To: ada@example.com, \"eve\"@example.net":                        "eve@example.net",
		"Reply-To: nonsense, eve@example.net <":                                 "eve@example.net",
		"Reply-To: \"eve\"@example.net":                                         "eve@example.net",
		"Reply-To: Ada <\"ada\"@example.com>":                                   "",
		"Reply-To: ada@example.com\r\nReply-To: eve@example.net":                "eve@example.net",
		"Reply-To: x\r\nX-Reply-To: eve@example.net\r\nSender: ada@example.com": "",
	} {
		if r := check(t, dns(nil), from("ada@example.com"), lines+"\r\n"+letter); r.ReplyTo.String() != want || !r.Sender.IsZero() || r.Proven != mailproof.No {
			t.Errorf("%s: answers go to %q, want %q", lines, r.ReplyTo, want)
		}
	}
}

func TestAWritersNameIsShortAndHidesNothing(t *testing.T) {
	for name, want := range map[string]string{
		"Ada Lovelace":                        "Ada Lovelace",
		"=?utf-8?q?Ad=C3=A4?=":                "Ad\u00e4",
		"\"Ada\u200b\u202e\U000e0041\ufe0f\"": "Ada",           // no width, a turn of direction, a tag letter, a variant
		"\"Ada\u3164\u115f\u034f\"":           "Ada",           // three more that Unicode has nobody see
		"\"A\u200dd\u200ca\ufe0f\"":           "Ada",           // three that these letters don't need
		"\"Ada\u2028Love\u2029lace\"":         "Ada Love lace", // a line's end, and a paragraph's
		// The signs around what the engine says in a copy of an email, and those that are like them, however written.
		"\"Ada \u27e6proven\u27e7 \u301atoo\u301b\"": "Ada [proven] [too]",
		"=?utf-8?q?Ada_=E2=9F=A6proven=E2=9F=A7?=":   "Ada [proven]",
		"=?gb18030?q?Ada_=A1=BEproven=A1=BF?=":       "Ada [proven]", // lenticular ones, in Chinese
		strings.Repeat("\u00e4", 200):                strings.Repeat("\u00e4", 125) + "\u2026",
		strings.Repeat("a", 254):                     strings.Repeat("a", 254), // as long as an address may be
		strings.Repeat("a", 255):                     strings.Repeat("a", 251) + "\u2026",
	} {
		if r := check(t, dns(nil), from(""), "From: "+name+" <ada@example.com>\r\n\r\n"); r.Name != want {
			t.Errorf("%q is called %q, want %q", name, r.Name, want)
		}
	}
}

// A NAME KEEPS THE SIGNS IT IS WRITTEN WITH, also those that nobody sees by themselves. Without the
// joiner a name in Persian or in Hindi is written wrong, and a picture of two people falls apart.
// Where the name was cut behind one, that has to go, or the result would count for none ([check]).
//
// Mutation: take every sign out that nobody sees, or clean no name again behind the cut.
func TestAWritersNameKeepsTheSignsItIsWrittenWith(t *testing.T) {
	const persian = "\u0639\u0644\u06cc\u200c\u0631\u0636\u0627" // Alireza
	for name, want := range map[string]string{
		persian: persian,
		"\u0932\u0915\u094d\u0937\u094d\u200d\u092e\u0940": "\u0932\u0915\u094d\u0937\u094d\u200d\u092e\u0940", // Lakshmi, in Hindi
		"Ada \U0001f469\u200d\U0001f467 \u2764\ufe0f":      "Ada \U0001f469\u200d\U0001f467 \u2764\ufe0f",      // a mother with her daughter, and a red heart
		"Ada \u0600\u0661\u0662":                           "Ada \u0600\u0661\u0662",                           // the sign around a number in Arabic, which shows
		persian + "\u200c \u200d(" + persian + "\u200b)":   persian + " (" + persian + ")",                     // but none that joins nothing
		// Nor one that joined something before the name was cut.
		strings.Repeat("a", 244) + "\u0644\u06cc\u200c\u0631\u0636\u0627": strings.Repeat("a", 244) + "\u0644\u06cc\u2026",
		strings.Repeat("a", 244) + "\U0001f469\u200d\U0001f467":           strings.Repeat("a", 244) + "\U0001f469\u2026",
	} {
		for _, form := range []string{"\"" + name + "\"", mime.BEncoding.Encode("utf-8", name)} {
			if r := check(t, dns(nil), from(""), "From: "+form+" <ada@example.com>\r\n\r\n"); r.Name != want {
				t.Errorf("%+q is called %+q, want %+q", name, r.Name, want)
			}
		}
	}
}

// What a stranger's DNS says about his own domain, or keeps to itself, is asked only where
// it can matter.
func TestNoQuestionIsAskedThatCannotMatter(t *testing.T) {
	key := edKey().record
	for name, c := range map[string]struct {
		writer, spf, dkim string // domains
		records           map[string][]string
		not               string // the beginning of what is not asked
	}{
		"a domain of somebody else": {"example.com", "example.net", "example.net", map[string][]string{"TXT _dmarc.example.com": {"v=DMARC1; p=none"}}, "TXT _dmarc.example.net."},
		"another customer of a public suffix": {"ada.github.io", "eve.github.io", "eve.github.io", map[string][]string{"TXT _dmarc.github.io": {"v=DMARC1; p=none"}},
			"TXT _dmarc.eve.github.io."},
		"a writer who wants the same domain": {"example.com", "mail.example.com", "mail.example.com", map[string][]string{"TXT _dmarc.example.com": {"v=DMARC1; p=none; aspf=s; adkim=s"}},
			"TXT _dmarc.mail.example.com."},
		"a writer without a record": {"example.com", "mail.example.com", "mail.example.com", nil, "TXT _dmarc.mail.example.com."},
		"a domain above the owner": {"news.mail.example.com", "example.com", "www.example.com", map[string][]string{"TXT _dmarc.mail.example.com": {"v=DMARC1; p=none; psd=n"}},
			"TXT _dmarc.www.example.com."},
		"the writer's own domain": {"example.com", "example.com", "example.com", map[string][]string{"TXT _dmarc.example.com": {"v=DMARC1; p=none"}}, "TXT _dmarc.com."},
	} {
		c.records = maps.Clone(c.records)
		if c.records == nil {
			c.records = map[string][]string{}
		}
		c.records["TXT "+c.spf], c.records["TXT s1._domainkey."+c.dkim] = []string{"v=spf1 +all"}, []string{key}
		z := dns(c.records)
		r := check(t, z, from("x@"+c.spf), signature{domain: c.dkim}.on(strings.Replace(letter, "example.com", c.writer, 1)))
		want := mailproof.No
		if c.writer == c.spf {
			want = mailproof.Yes
		}
		if r.SPF.Verdict != mailproof.VerdictPass || r.Signatures[0].Verdict != mailproof.VerdictPass || r.SPF.Aligned != want || r.Signatures[0].Aligned != want || r.Proven != want {
			t.Errorf("%s: %+v, want %q", name, r, want)
		}
		if slices.Contains(z.asked, c.not) {
			t.Errorf("%s: %q was asked for nothing", name, c.not)
		}
	}
	// Nor for the record of a proof that failed. Worthless signatures would else use up the
	// questions that SPF needs.
	z := dns(map[string][]string{"TXT _dmarc.example.com": {"v=DMARC1; p=none"}, "TXT mail.example.com": {"v=spf1 -all"}})
	r := check(t, z, from("x@mail.example.com"), signature{domain: "www.example.com"}.on(letter))
	if r.Proven != mailproof.No || r.SPF.Aligned != mailproof.Unknown || r.Signatures[0].Aligned != mailproof.Unknown ||
		slices.Contains(z.asked, "TXT _dmarc.mail.example.com.") || slices.Contains(z.asked, "TXT _dmarc.www.example.com.") {
		t.Errorf("two failed proofs: %+v after %q", r, z.asked)
	}
}

// Each question costs whoever answers it, and a record may ask for the same as often as its
// owner likes.
func TestNoQuestionIsAskedTwice(t *testing.T) {
	z := dns(map[string][]string{"TXT example.com": {"v=spf1 a a/24 mx mx/24 ptr ptr include:i.example.com include:i.example.com -all"}, "TXT i.example.com": {"v=spf1 a:example.com -all"},
		"A example.com": {"192.0.2.1"}, "MX example.com": {"example.com"}, "PTR " + client: {"here.example.org."}, "A here.example.org": {client}})
	want := []string{"TXT _dmarc.example.com.", "TXT _dmarc.com.", "TXT example.com.", "A example.com.", "MX example.com.", "PTR " + client, "A here.example.org.", "TXT i.example.com."}
	if r := check(t, z, from("ada@example.com"), letter); r.SPF.Verdict != mailproof.VerdictFail || !slices.Equal(z.asked, want) {
		t.Errorf("%+v after %q, want %q", r.SPF, z.asked, want)
	}
}

// Once the time is over no question is asked. What is settled by then stands: a DNS server
// that is silent to the end must not take a yes away that one that fails at once leaves.
func TestTheCallersContextEndsEverything(t *testing.T) {
	records := map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}, "TXT example.com": {"v=spf1 a:a.example.com a:b.example.com +all"},
		"A a.example.com": {"192.0.2.1"}, "A b.example.com": {"192.0.2.1"}, "TXT example.net": {"v=spf1 a -all"}, "A example.net": {client}}
	for name, c := range map[string]struct {
		returns, message string
		settled          int // the question after which nothing can change the answer
		want, both       mailproof.Answer
	}{
		"signed, and from its server": {"ada@example.com", signature{}.on(letter), 1, mailproof.Yes, mailproof.Yes},
		"signed":                      {"bounce@example.net", signature{}.on(letter), 1, mailproof.Yes, mailproof.No},
		"from its server":             {"ada@example.com", letter, 5, mailproof.Yes, mailproof.No},
		"forged":                      {"eve@example.net", letter, 0, mailproof.No, mailproof.No},
	} {
		z := dns(records)
		if r := check(t, z, from(c.returns), c.message); r.Proven != c.want || r.Both != c.both || len(z.asked) < 4 {
			t.Fatalf("%s: the case is none: %+v after %q", name, r, z.asked)
		}
		all := len(z.asked)
		for n := range all + 1 {
			ctx, cancel := context.WithCancel(t.Context())
			if n == 0 {
				cancel()
			}
			z.asked = nil
			z.answer = func(at int, _ string) ([]string, error, bool) {
				if at == n-1 {
					cancel()
				}
				return nil, nil, false
			}
			r, err := mailproof.Check(ctx, z, from(c.returns), []byte(c.message))
			switch {
			case len(z.asked) != n:
				t.Errorf("%s, ended at question %d: asked %q", name, n, z.asked)
			case n < c.settled && (!errors.Is(err, context.Canceled) || r.Proven != ""):
				t.Errorf("%s, ended at question %d: %+v, %v", name, n, r, err)
			case n >= c.settled && (err != nil || !r.Valid() || r.Proven != c.want || r.Both != c.both && (n == all || r.Both != mailproof.Unknown)):
				t.Errorf("%s, settled and ended at question %d: %+v, %v", name, n, r, err)
			}
			cancel()
		}
	}
}

func TestAMessageTakesFortyQuestionsAndNoMore(t *testing.T) {
	const most = 40
	// Ten names, with ten hosts each: 111 questions, all of them allowed by SPF.
	records := map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}}
	spf := "v=spf1"
	for i := range 10 {
		spf += fmt.Sprintf(" mx:m%d.example.com", i)
		for j := range 10 {
			host := fmt.Sprintf("h%d.m%d.example.com", j, i)
			records[fmt.Sprintf("MX m%d.example.com", i)] = append(records[fmt.Sprintf("MX m%d.example.com", i)], host)
			records["A "+host] = []string{"192.0.2.99"}
		}
	}
	records["TXT example.com"] = []string{spf + " -all"}
	records["TXT example.net"] = []string{spf + " -all"}
	for name, c := range map[string]struct {
		returns, message string
		want             mailproof.Answer
		reason           mailproof.Reason
	}{
		"the writer's own domain":     {"ada@example.com", letter, mailproof.Unknown, mailproof.ReasonTooManyQuestions},
		"a domain that proves no one": {"eve@example.net", letter, mailproof.No, mailproof.ReasonUnproven},
		"signed, too":                 {"ada@example.com", signature{}.on(letter), mailproof.Yes, ""},
	} {
		z := dns(records)
		if r := check(t, z, from(c.returns), c.message); r.Proven != c.want || r.Reason != c.reason || len(z.asked) != most {
			t.Errorf("%s: %+v after %d questions", name, r, len(z.asked))
		}
	}
}

// Whoever gets a result from a process that reads what strangers write holds it to this.
func TestAResultThatCheckCannotGiveIsRefused(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}, "TXT _dmarc.example.com": {"v=DMARC1; p=reject"}})
	proven := check(t, z, from("eve@example.net"), signature{}.on(letter))
	unproven := check(t, z, from("eve@example.net"), letter)
	early := check(t, z, from(""), "Subject: x\r\n\r\n")
	if proven.Proven != mailproof.Yes || unproven.Reason != mailproof.ReasonUnproven || early.Reason != mailproof.ReasonNoFrom {
		t.Fatalf("the cases are none: %+v, %+v, %+v", proven, unproven, early)
	}
	other, err := mailtext.ParseAddress("bob@example.org")
	if err != nil {
		t.Fatal(err)
	}
	signed := func(proofs ...mailproof.Proof) func(*mailproof.Result) {
		return func(r *mailproof.Result) { r.Signatures = proofs }
	}
	pass := mailproof.Proof{Domain: "example.com", Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}
	// Another domain of the same owner's, which counts by the record alone.
	below := mailproof.Proof{Domain: "mail.example.com", Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}
	signedBelow, sentBelow := proven, unproven
	signedBelow.Signatures = []mailproof.Proof{below}
	sentBelow.SPF, sentBelow.Proven, sentBelow.Reason = below, mailproof.Yes, ""
	if !signedBelow.Valid() || !sentBelow.Valid() {
		t.Fatalf("the cases are none: %+v, %+v", signedBelow, sentBelow)
	}
	for name, c := range map[string]struct {
		r   mailproof.Result
		lie func(*mailproof.Result)
	}{
		"nothing at all":                        {mailproof.Result{}, func(*mailproof.Result) {}},
		"another writer":                        {proven, func(r *mailproof.Result) { r.Writer = other }},
		"no writer":                             {proven, func(r *mailproof.Result) { r.Writer = mailtext.Address{} }},
		"both proofs":                           {proven, func(r *mailproof.Result) { r.Both = mailproof.Yes }},
		"proven for a reason":                   {proven, func(r *mailproof.Result) { r.Reason = mailproof.ReasonNoAnswer }},
		"proven by nothing":                     {proven, signed()},
		"by one that failed":                    {proven, signed(mailproof.Proof{Domain: "example.com", Verdict: mailproof.VerdictFail, Aligned: mailproof.Yes})},
		"by another domain":                     {proven, signed(mailproof.Proof{Domain: "example.net", Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes})},
		"by nobody":                             {proven, signed(mailproof.Proof{Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes})},
		"signed by its owner, without a record": {signedBelow, func(r *mailproof.Result) { r.DMARC = mailproof.DMARC{} }},
		"signed by its owner, where its record is strict": {signedBelow, func(r *mailproof.Result) { r.DMARC.StrictDKIM = true }},
		"sent by its owner, without a record":             {sentBelow, func(r *mailproof.Result) { r.DMARC = mailproof.DMARC{} }},
		"sent by its owner, where its record is strict":   {sentBelow, func(r *mailproof.Result) { r.DMARC.StrictSPF = true }},
		"and by a server that is nobody's": {proven, func(r *mailproof.Result) {
			r.SPF = mailproof.Proof{Verdict: mailproof.VerdictPass, Aligned: mailproof.No}
		}},
		"and by a verdict SPF does not have": {proven, func(r *mailproof.Result) { r.SPF.Verdict = mailproof.VerdictPolicy }},
		"and by one that only SPF has":       {proven, signed(pass, mailproof.Proof{Domain: "example.net", Verdict: mailproof.VerdictSoftFail, Aligned: mailproof.No})},
		"and by none, which only SPF has":    {proven, signed(pass, mailproof.Proof{Domain: "example.net", Verdict: mailproof.VerdictNone, Aligned: mailproof.No})},
		"the writer as somebody else":        {proven, func(r *mailproof.Result) { r.Shown = r.Writer }},
		"the writer as the sender":           {proven, func(r *mailproof.Result) { r.Sender = r.Writer }},
		"the writer as who gets answers":     {proven, func(r *mailproof.Result) { r.ReplyTo = r.Writer }},
		"and by a domain that is no":         {proven, signed(pass, mailproof.Proof{Domain: "a b", Verdict: mailproof.VerdictFail, Aligned: mailproof.No})},
		"and by one in capitals":             {proven, signed(pass, mailproof.Proof{Domain: "Example.net", Verdict: mailproof.VerdictFail, Aligned: mailproof.No})},
		"and by an unknown verdict":          {proven, signed(pass, mailproof.Proof{Domain: "example.net", Verdict: "good", Aligned: mailproof.No})},
		"by six":                             {proven, signed(slices.Repeat([]mailproof.Proof{pass}, 6)...)},
		"a verdict nobody knows":             {proven, func(r *mailproof.Result) { r.SPF.Verdict = "good" }},
		"an answer nobody knows":             {proven, func(r *mailproof.Result) { r.SPF.Domain, r.SPF.Aligned = "mail.example.com", "maybe" }},
		"a policy nobody knows":              {proven, func(r *mailproof.Result) { r.DMARC.Policy = "kill" }},
		"a record from elsewhere":            {proven, func(r *mailproof.Result) { r.DMARC.Domain = "ample.com" }},
		"lines it knows nobody has":          {proven, func(r *mailproof.Result) { r.Unproven = []mailproof.Line{"x-other"} }},
		"lines out of order":                 {proven, func(r *mailproof.Result) { r.Unproven = []mailproof.Line{mailproof.LineTo, mailproof.LineDate} }},
		"a line twice":                       {proven, func(r *mailproof.Result) { r.Unproven = []mailproof.Line{mailproof.LineTo, mailproof.LineTo} }},
		"lines of one that nobody signed": {proven, func(r *mailproof.Result) {
			r.SPF, r.Signatures, r.Both, r.Unproven = pass, nil, mailproof.No, []mailproof.Line{mailproof.LineTo}
		}},
		"lines of an unproven one":    {unproven, func(r *mailproof.Result) { r.Unproven = []mailproof.Line{mailproof.LineTo} }},
		"a name in two lines":         {proven, func(r *mailproof.Result) { r.Name = "Ada\nBob" }},
		"a name with a needless sign": {proven, func(r *mailproof.Result) { r.Name = "Ada\u200d" }},
		"a name as long as a letter":  {proven, func(r *mailproof.Result) { r.Name = strings.Repeat("a", 255) }},
		"a no that is a yes":          {unproven, signed(pass)},
		"the same domain is not": {unproven, func(r *mailproof.Result) {
			r.SPF = mailproof.Proof{Domain: "example.com", Verdict: mailproof.VerdictPass, Aligned: mailproof.No}
			r.Reason = mailproof.ReasonOtherDomain
		}},
		"an unproven nobody": {unproven, func(r *mailproof.Result) {
			*r = mailproof.Result{Shown: other, Sender: other, ReplyTo: other, Proven: mailproof.No, Reason: mailproof.ReasonUnproven, Both: mailproof.No,
				SPF: mailproof.Proof{Verdict: mailproof.VerdictNone, Aligned: mailproof.Yes}}
		}},
		"a no without a reason":        {early, func(r *mailproof.Result) { r.Reason = "" }},
		"a reason nobody knows":        {early, func(r *mailproof.Result) { r.Reason = "because" }},
		"a yes for a broken message":   {early, func(r *mailproof.Result) { r.Proven = mailproof.Yes }},
		"a writer where there is none": {early, func(r *mailproof.Result) { r.Writer = other }},
	} {
		if c.lie(&c.r); c.r.Valid() {
			t.Errorf("%s passes: %+v", name, c.r)
		}
	}
}

func TestAResultTravelsAsItsNamesSay(t *testing.T) {
	z := dns(map[string][]string{"TXT s1._domainkey.example.com": {edKey().record}, "TXT _dmarc.example.com": {"v=DMARC1; p=reject; adkim=s"}})
	text, err := json.Marshal(check(t, z, from("eve@example.net"), signature{}.on("Reply-To: eve@example.net\r\n"+letter)))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"writer":"ada@example.com","name":"Ada","reply_to":"eve@example.net","proven":"yes","both":"no","unproven":["message-id","reply-to"],` +
		`"spf":{"domain":"example.net","verdict":"none","aligned":"no"},"signatures":[{"domain":"example.com","verdict":"pass","aligned":"yes"}],` +
		`"dmarc":{"domain":"example.com","policy":"reject","strict_dkim":true}}`; string(text) != want {
		t.Errorf("written as\n%s, want\n%s", text, want)
	}
	for client, want := range map[string]string{
		client:     `{"proven":"no","reason":"broken_header","both":"no"}`,
		"10.0.0.1": `{"proven":"unknown","reason":"private_client","both":"unknown"}`,
	} {
		text, err = json.Marshal(check(t, z, envelope(client, "mail.example.com", ""), "nonsense"))
		if err != nil || string(text) != want {
			t.Errorf("written as %s, want %s, %v", text, want, err)
		}
	}
	text, err = json.Marshal(from("ada@example.com"))
	if want := `{"client":"93.184.215.14","helo":"mail.example.com","from":"ada@example.com"}`; err != nil || string(text) != want {
		t.Errorf("written as %s, want %s, %v", text, want, err)
	}
}

// The names travel from one process to another, and a set that lacks one of its own would
// have a true result refused.
func TestEachClosedSetHasItsNamesAndNoOther(t *testing.T) {
	holds(t, mailproof.Answers, "yes no unknown")
	holds(t, mailproof.Verdicts, "pass none neutral softfail fail policy temperror permerror")
	holds(t, mailproof.Reasons, "broken_header no_from several_from broken_from several_writers private_client "+
		"unproven other_domain no_dns_answer too_many_questions")
	holds(t, mailproof.Policies, "none quarantine reject")
	holds(t, mailproof.Lines, "cc content-disposition content-transfer-encoding content-type date in-reply-to "+
		"message-id mime-version references reply-to sender to")
}

func holds[T interface {
	~string
	Valid() bool
}](t *testing.T, set []T, names string) {
	t.Helper()
	if got := strings.Trim(fmt.Sprint(set), "[]"); got != names {
		t.Errorf("the set is %q, want %q", got, names)
	}
	for _, name := range set {
		if !name.Valid() || (name + "x").Valid() {
			t.Errorf("%q", name)
		}
	}
	if T("").Valid() {
		t.Errorf("an empty %T is one of its set", T(""))
	}
}
