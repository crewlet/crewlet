package mailproof_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// spfZone is the DNS of RFC 7208 appendix A, whose names are all in it.
func spfZone(record string) map[string][]string {
	return map[string][]string{
		"TXT example.com":      {record},
		"MX example.com":       {"mail-a.example.com", "mail-b.example.com"},
		"A example.com":        {"192.0.2.10", "192.0.2.11"},
		"A amy.example.com":    {"192.0.2.65"},
		"A bob.example.com":    {"192.0.2.66"},
		"A mail-a.example.com": {"192.0.2.129"},
		"A mail-b.example.com": {"192.0.2.130"},
		"MX example.org":       {"mail-c.example.org"},
		"A mail-c.example.org": {"192.0.2.140"},
		"PTR 192.0.2.10":       {"example.com."},
		"PTR 192.0.2.11":       {"example.com."},
		"PTR 192.0.2.65":       {"amy.example.com."},
		"PTR 192.0.2.66":       {"bob.example.com."},
		"PTR 192.0.2.129":      {"mail-a.example.com."},
		"PTR 192.0.2.130":      {"mail-b.example.com."},
		"PTR 192.0.2.140":      {"mail-c.example.org."},
		"PTR 198.51.100.4":     {"bob.example.com."}, // the rogue one, which is 10.0.0.4 there
		"TXT example.net":      {"v=spf1 ip4:192.0.2.200 -all"},
		"TXT example.org":      {"v=spf1 include:example.com include:example.net -all"},
		"TXT la.example.org":   {"v=spf1 redirect=example.org"},
	}
}

func TestTheExamplesOfTheSPFStandardComeOutAsItSays(t *testing.T) {
	const every = -1
	for _, c := range []struct {
		record, sender string
		passes         []int // the last numbers of the addresses in 192.0.2.0/24
	}{
		// Appendix A.1.
		{"v=spf1 +all", "ada@example.com", []int{every}},
		{"v=spf1 a -all", "ada@example.com", []int{10, 11}},
		{"v=spf1 a:example.org -all", "ada@example.com", nil},
		{"v=spf1 mx -all", "ada@example.com", []int{129, 130}},
		{"v=spf1 mx:example.org -all", "ada@example.com", []int{140}},
		{"v=spf1 mx mx:example.org -all", "ada@example.com", []int{129, 130, 140}},
		{"v=spf1 mx/30 mx:example.org/30 -all", "ada@example.com", []int{128, 129, 130, 131, 140, 141, 142, 143}},
		{"v=spf1 ptr -all", "ada@example.com", []int{10, 11, 65, 66, 129, 130}},
		{"v=spf1 ip4:192.0.2.128/28 -all", "ada@example.com", []int{128, 129, 130, 131, 132, 133, 134, 135, 136, 137, 138, 139, 140, 141, 142, 143}},
		// Appendix A.2.
		{"v=spf1 a -all", "ada@example.org", []int{10, 11, 200}},
		{"v=spf1 a -all", "ada@la.example.org", []int{10, 11, 200}},
	} {
		z := dns(spfZone(c.record))
		for last := range 256 {
			want := mailproof.VerdictFail
			if slices.Contains(c.passes, every) || slices.Contains(c.passes, last) {
				want = mailproof.VerdictPass
			}
			e := envelope(fmt.Sprintf("192.0.2.%d", last), "mail.example.com", c.sender)
			if r := check(t, z, e, letter); r.SPF.Verdict != want {
				t.Errorf("%s for %s from 192.0.2.%d: %q, want %q", c.record, c.sender, last, r.SPF.Verdict, want)
			}
		}
		if e := envelope("198.51.100.4", "mail.example.com", c.sender); !slices.Contains(c.passes, every) {
			if r := check(t, z, e, letter); r.SPF.Verdict != mailproof.VerdictFail {
				t.Errorf("%s for %s from the server that only says it is bob: %q", c.record, c.sender, r.SPF.Verdict)
			}
		}
	}

	// Appendix A.3. Its remote user mails from 192.168.15.15, which is 203.0.113.15 here.
	records := spfZone("v=spf1 mx include:mobile-users._spf.%{d} include:remote-users._spf.%{d} -all")
	records["TXT mobile-users._spf.example.com"] = []string{"v=spf1 exists:%{l1r+}.%{d}"}
	records["TXT remote-users._spf.example.com"] = []string{"v=spf1 exists:%{ir}.%{l1r+}.%{d}"}
	records["A mary.mobile-users._spf.example.com"] = []string{"127.0.0.2"}
	records["A 15.113.0.203.joel.remote-users._spf.example.com"] = []string{"127.0.0.2"}
	z := dns(records)
	for _, c := range []struct {
		client, sender string
		want           mailproof.Verdict
	}{
		{"192.0.2.129", "ada@example.com", mailproof.VerdictPass},
		{"203.0.113.15", "ada@example.com", mailproof.VerdictFail},
		{"203.0.113.15", "mary@example.com", mailproof.VerdictPass},
		{"203.0.113.15", "mary+news@example.com", mailproof.VerdictPass},
		{"203.0.113.15", "joel@example.com", mailproof.VerdictPass},
		{"203.0.113.17", "joel@example.com", mailproof.VerdictFail},
	} {
		if r := check(t, z, envelope(c.client, "mail.example.com", c.sender), letter); r.SPF.Verdict != c.want {
			t.Errorf("%s from %s: %q, want %q", c.sender, c.client, r.SPF.Verdict, c.want)
		}
	}
}

// RFC 7208 section 7.4, each macro where it makes a name to ask for.
func TestTheMacrosOfTheSPFStandardMakeItsNames(t *testing.T) {
	const six = "2001:db8::cb01"
	for _, c := range []struct{ client, macro, name string }{
		{"192.0.2.3", "%{o}", "email.example.com"},
		{"192.0.2.3", "%{d}", "email.example.com"},
		{"192.0.2.3", "%{d4}", "email.example.com"},
		{"192.0.2.3", "%{d3}", "email.example.com"},
		{"192.0.2.3", "%{d2}", "example.com"},
		{"192.0.2.3", "%{d1}", "com"},
		{"192.0.2.3", "%{dr}", "com.example.email"},
		{"192.0.2.3", "%{d2r}", "example.email"},
		{"192.0.2.3", "%{l}", "strong-bad"},
		{"192.0.2.3", "%{l-}", "strong.bad"},
		{"192.0.2.3", "%{lr}", "strong-bad"},
		{"192.0.2.3", "%{lr-}", "bad.strong"},
		{"192.0.2.3", "%{l1r-}", "strong"},
		{"192.0.2.3", "%{ir}.%{v}._spf.%{d2}", "3.2.0.192.in-addr._spf.example.com"},
		{"192.0.2.3", "%{lr-}.lp._spf.%{d2}", "bad.strong.lp._spf.example.com"},
		{"192.0.2.3", "%{lr-}.lp.%{ir}.%{v}._spf.%{d2}", "bad.strong.lp.3.2.0.192.in-addr._spf.example.com"},
		{"192.0.2.3", "%{ir}.%{v}.%{l1r-}.lp._spf.%{d2}", "3.2.0.192.in-addr.strong.lp._spf.example.com"},
		{"192.0.2.3", "%{d2}.trusted-domains.example.net", "example.com.trusted-domains.example.net"},
		{six, "%{ir}.%{v}._spf.%{d2}", "1.0.b.c.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6._spf.example.com"},
	} {
		z := dns(map[string][]string{"TXT email.example.com": {"v=spf1 exists:" + c.macro + ".x -all"}, "A " + c.name + ".x": {"127.0.0.2"}})
		r := check(t, z, envelope(c.client, "mx.example.org", "strong-bad@email.example.com"), letter)
		if r.SPF.Verdict != mailproof.VerdictPass || !slices.Contains(z.asked, "A "+c.name+".x.") {
			t.Errorf("%s: %q after %q, want one about %s", c.macro, r.SPF.Verdict, z.asked, c.name)
		}
	}
}

const (
	// The message of RFC 6376 appendix A.2, with one space before "Are", as it was signed.
	signed2011 = `DKIM-Signature: v=1; a=rsa-sha256; s=brisbane; d=example.com;
      c=simple/simple; q=dns/txt; i=joe@football.example.com;
      h=Received : From : To : Subject : Date : Message-ID;
      bh=2jUSOH9NhtVGCQWNr9BrIAPreKQjO6Sn7XIkfJVOzv8=;
      b=AuUoFEfDxTDkHlLXSZEpZj79LICEps6eda7W3deTVFOk4yAUoqOB
      4nujc7YopdG5dWLSdNg6xNAZpOPr+kHxt1IrE+NahM6L/LbvaHut
      KVdkLLkpVaVVQPzeRDI009SO2Il5Lu7rDNH6mZckBdrIx0orEtZV
      4bmp/YzhwvcubU4=;
Received: from client1.football.example.com  [192.0.2.1]
      by submitserver.example.com with SUBMISSION;
      Fri, 11 Jul 2003 21:01:54 -0700 (PDT)
`
	// The two signatures of RFC 8463 appendix A.3, on the same message.
	signed2018 = `DKIM-Signature: v=1; a=ed25519-sha256; c=relaxed/relaxed;
 d=football.example.com; i=@football.example.com;
 q=dns/txt; s=brisbane; t=1528637909; h=from : to :
 subject : date : message-id : from : subject : date;
 bh=2jUSOH9NhtVGCQWNr9BrIAPreKQjO6Sn7XIkfJVOzv8=;
 b=/gCrinpcQOoIfuHNQIbq4pgh9kyIK3AQUdt9OdqQehSwhEIug4D11Bus
 Fa3bT3FY5OsU7ZbnKELq+eXdp1Q1Dw==
DKIM-Signature: v=1; a=rsa-sha256; c=relaxed/relaxed;
 d=football.example.com; i=@football.example.com;
 q=dns/txt; s=test; t=1528637909; h=from : to : subject :
 date : message-id : from : subject : date;
 bh=2jUSOH9NhtVGCQWNr9BrIAPreKQjO6Sn7XIkfJVOzv8=;
 b=F45dVWDfMbQDGHJFlXUNB2HKfbCeLRyhDXgFpEL8GwpsRe0IeIixNTe3
 DhCVlUrSjV4BwcVcOF6+FF3Zo9Rpo1tFOeS9mPYQTnGdaSGsgeefOsk2Jz
 dA+L10TeYt9BgDfQNZtKdN1WO//KgIqXP7OdEFE4LjFYNcUxZQ4FADY+8=
`
	dinner = `From: Joe SixPack <joe@football.example.com>
To: Suzie Q <suzie@shopping.example.net>
Subject: Is dinner ready?
Date: Fri, 11 Jul 2003 21:00:37 -0700 (PDT)
Message-ID: <20030712040037.46341.5F8J@football.example.com>

Hi.

We lost the game. Are you hungry yet?

Joe.
`
)

// dkimZone is the keys of RFC 6376 appendix C and RFC 8463 appendix A.2.
func dkimZone() map[string][]string {
	return map[string][]string{
		"TXT brisbane._domainkey.example.com": {"v=DKIM1; p=MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQ" +
			"KBgQDwIRP/UC3SBsEmGqZ9ZJW3/DkMoGeLnQg1fWn7/zYt" +
			"IxN2SnFCjxOCKG9v3b4jYfcTNh5ijSsq631uBItLa7od+v" +
			"/RtdC2UzJ1lWT947qR+Rcac2gbto/NMqJ0fzfVjH4OuKhi" +
			"tdY9tf6mcwGjaNBcWToIMmPSPDdQPNUYckcQ2QIDAQAB"},
		"TXT brisbane._domainkey.football.example.com": {"v=DKIM1; k=ed25519; p=11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo="},
		"TXT test._domainkey.football.example.com": {"v=DKIM1; k=rsa; p=MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDkHlOQoBTzWR" +
			"iGs5V6NpP3idY6Wk08a5qhdR6wy5bdOKb2jLQiY/J16JYi0Qvx/byYzCNb3W91y3FutAC" +
			"DfzwQ/BC/e/8uBsCR+yz1Lxj+PL6lHvqMKrM3rG4hstT5QjvHO9PzoxZyVYLzBfO2EeC3" +
			"Ip3G+2kryOTIKT+l/K4w3QIDAQAB"},
		"TXT _dmarc.example.com": {"v=DMARC1; p=none"},
	}
}

func TestTheSignedExamplesOfTheDKIMStandardsHold(t *testing.T) {
	crlf := strings.NewReplacer("\n", "\r\n")
	pass := func(domain string) mailproof.Proof {
		return mailproof.Proof{Domain: domain, Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}
	}
	for name, c := range map[string]struct {
		message string
		want    []mailproof.Proof
	}{
		"RFC 6376": {signed2011 + dinner, []mailproof.Proof{pass("example.com")}},
		"RFC 8463": {signed2018 + dinner, []mailproof.Proof{pass("football.example.com"), pass("football.example.com")}},
	} {
		r := check(t, dns(dkimZone()), from(""), crlf.Replace(c.message))
		if r.Proven != mailproof.Yes || !slices.Equal(r.Signatures, c.want) {
			t.Errorf("%s: proven %q by %+v", name, r.Proven, r.Signatures)
		}
		for _, change := range []string{"Joe SixPack|Joe Sixpack", "ready?|ready!", "Suzie Q|Suzie", "hungry|angry", "Joe.|Joe"} {
			old, new, _ := strings.Cut(change, "|")
			at := strings.LastIndex(c.message, old)
			r := check(t, dns(dkimZone()), from(""), crlf.Replace(c.message[:at]+new+c.message[at+len(old):]))
			if r.Proven != mailproof.No {
				t.Errorf("%s with %s: %+v", name, change, r)
			}
		}
	}
}

// The examples of RFC 9989, each with an SPF that passes and a signature that holds.
func TestTheExamplesOfTheDMARCStandardComeOutAsItSays(t *testing.T) {
	const (
		plain  = "v=DMARC1; p=none"
		strict = "v=DMARC1; p=none; aspf=s; adkim=s"
		long   = "a.b.c.d.e.f.g.h.i.j.k.example.com"
	)
	yes, no := mailproof.Yes, mailproof.No
	for _, c := range []struct {
		example               string
		records               map[string]string // by domain
		writer, spf, dkim     string            // domains, dkim is spf where it is empty
		spfAligned, dkAligned mailproof.Answer
		policy                string // whose record is used
	}{
		{"B.1.1 and B.1.2, example 1", map[string]string{"example.com": strict}, "example.com", "example.com", "", yes, yes, "example.com"},
		{"B.1.1, example 2", map[string]string{"example.com": plain}, "example.com", "child.example.com", "", yes, yes, "example.com"},
		{"B.1.1, example 2, strict", map[string]string{"example.com": strict}, "example.com", "child.example.com", "", no, no, "example.com"},
		{"B.1.2, example 2", map[string]string{"example.com": plain}, "child.example.com", "example.com", "", yes, yes, "example.com"},
		{"B.1.2, example 2, strict", map[string]string{"example.com": strict}, "child.example.com", "example.com", "", no, no, "example.com"},
		{"B.1.1 and B.1.2, example 3", map[string]string{"example.com": plain, "example.net": plain}, "child.example.com", "example.net", "", no, no, "example.com"},
		{"B.4.1", map[string]string{"example.com": plain, "signing.example.com": plain}, "example.com", "example.com", "signing.example.com", yes, yes, "example.com"},
		{"B.4.2", map[string]string{"example.com": plain, "signing.example.com": plain}, long, "example.com", "signing.example.com", yes, yes, "example.com"},
		{"B.4.3", map[string]string{"giant.bank.example": plain, "bank.example": plain + "; psd=y"}, "giant.bank.example", "mail.giant.bank.example",
			"mail.mega.bank.example", yes, no, "giant.bank.example"},
		{"4.10.2, the first", map[string]string{"mail.example.com": plain, "example.com": plain}, "a.mail.example.com", "example.com", "b.example.com", yes, yes, "example.com"},
		{"4.10.2, the second", map[string]string{"mail.example.com": plain + "; psd=n", "example.com": plain}, "a.mail.example.com", "b.mail.example.com", "example.com",
			yes, no, "mail.example.com"},
		{"4.10.2, the last", map[string]string{"com": plain + "; psd=y"}, "a.mail.example.com", "example.com", "example.net", yes, no, "com"},
		{"5.1.8", map[string]string{"example.com": plain, "b.c.d.e.f.g.example.com": plain + "; psd=n"}, "mail.a.b.c.d.e.f.g.example.com", "example.com", "g.example.com",
			yes, yes, "example.com"},
		{"11.8", map[string]string{"mail.example.com": plain, "example.com": plain}, "evil.example.com", "mail.example.com", "", yes, yes, "example.com"},
		{"11.8, with psd=n", map[string]string{"mail.example.com": plain + "; psd=n", "example.com": plain}, "evil.example.com", "mail.example.com", "", no, no, "example.com"},
	} {
		if c.dkim == "" {
			c.dkim = c.spf
		}
		records := map[string][]string{"TXT " + c.spf: {"v=spf1 +all"}, "TXT s1._domainkey." + c.dkim: {edKey().record}}
		for domain, record := range c.records {
			records["TXT _dmarc."+domain] = []string{record}
		}
		message := signature{domain: c.dkim}.on(strings.Replace(letter, "example.com", c.writer, 1))
		r := check(t, dns(records), from("ada@"+c.spf), message)
		if r.SPF.Verdict != mailproof.VerdictPass || r.Signatures[0].Verdict != mailproof.VerdictPass || r.Writer.Domain() != c.writer {
			t.Fatalf("%s: the case is none: %+v", c.example, r)
		}
		if r.SPF.Aligned != c.spfAligned || r.Signatures[0].Aligned != c.dkAligned || r.DMARC.Domain != c.policy {
			t.Errorf("%s: SPF is aligned: %q, DKIM: %q, by the record at %q; want %q, %q, %q", c.example,
				r.SPF.Aligned, r.Signatures[0].Aligned, r.DMARC.Domain, c.spfAligned, c.dkAligned, c.policy)
		}
	}
}

// RFC 9989 section 4.10: however long a name is, eight questions find its record.
func TestAWalkUpAVeryLongNameTakesEightQuestions(t *testing.T) {
	// The standard's own example, which finds nothing.
	const name = "a.b.c.d.e.f.g.h.i.j.mail.example.com"
	z := dns(nil)
	check(t, z, from("eve@example.net"), strings.Replace(letter, "example.com", name, 1))
	want := []string{"TXT _dmarc." + name + ".", "TXT _dmarc.g.h.i.j.mail.example.com.", "TXT _dmarc.h.i.j.mail.example.com.",
		"TXT _dmarc.i.j.mail.example.com.", "TXT _dmarc.j.mail.example.com.", "TXT _dmarc.mail.example.com.", "TXT _dmarc.example.com.", "TXT _dmarc.com."}
	if got := slices.DeleteFunc(z.asked, func(q string) bool { return !strings.HasPrefix(q, "TXT _dmarc.") }); !slices.Equal(got, want) {
		t.Errorf("asked %q, want %q", got, want)
	}

	// As long as a name with a key below it can be, and one it shares all but the first
	// label with.
	long := strings.Repeat("a.", 114) + "example.com"
	z = dns(map[string][]string{"TXT _dmarc.example.com": {"v=DMARC1; p=none"}, "TXT s1._domainkey." + long[2:]: {edKey().record}})
	r := check(t, z, from(""), signature{domain: long[2:]}.on("From: ada@"+long+"\r\n\r\n"))
	if walked := len(z.asked) - 1; r.Proven != mailproof.Yes || walked > 9 {
		t.Errorf("proven %q after %d questions for two names", r.Proven, walked)
	}
}
