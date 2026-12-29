package mailproof_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// RFC 9989 sections 4.7, 4.8 and 4.10.1. The return address and the signature are of names
// below the writer's, so they count only by a record, and only by one that is not strict.
func TestADMARCRecordIsReadAsTheStandardSays(t *testing.T) {
	const wants = "; rua=mailto:dmarc@example.com"
	record := func(policy mailproof.Policy) mailproof.DMARC {
		return mailproof.DMARC{Domain: "example.com", Policy: policy}
	}
	strict := func(policy mailproof.Policy, spf, dkim bool) mailproof.DMARC {
		return mailproof.DMARC{Domain: "example.com", Policy: policy, StrictSPF: spf, StrictDKIM: dkim}
	}
	none := mailproof.DMARC{}
	for _, c := range []struct {
		texts   []string
		want    mailproof.DMARC
		applies bool
	}{
		{[]string{"v=DMARC1; p=none"}, record(mailproof.PolicyNone), true},
		{[]string{"v=DMARC1;p=reject"}, record(mailproof.PolicyReject), true},
		{[]string{"V = DMARC1 ; P = Quarantine ; ASPF = R ;"}, record(mailproof.PolicyQuarantine), true},
		{[]string{"v\t=\tDMARC1\t;\tp\t=\tquarantine\t;\taspf\t=\tr"}, record(mailproof.PolicyQuarantine), true},
		{[]string{"v=DMARC1; p=reject; sp=none; pct=20; x=1; nonsense; fo=1:d"}, record(mailproof.PolicyReject), true},
		{[]string{"v=DMARC1; p=reject; aspf=s"}, strict(mailproof.PolicyReject, true, false), true},
		{[]string{"v=DMARC1; p=reject; ASPF=S; ADKIM=r"}, strict(mailproof.PolicyReject, true, false), true},
		{[]string{"v=DMARC1; p=reject; aspf=strict"}, record(mailproof.PolicyReject), true},
		{[]string{"v=DMARC1; p=reject; adkim=s"}, strict(mailproof.PolicyReject, false, true), true},
		{[]string{"v=DMARC1; p=reject; adkim=s; aspf=s"}, strict(mailproof.PolicyReject, true, true), true},
		{[]string{"v=DMARC1; p=reject; t=y"}, record(mailproof.PolicyQuarantine), true},
		{[]string{"v=DMARC1; p=quarantine; t=y"}, record(mailproof.PolicyNone), true},
		{[]string{"v=DMARC1; p=none; t=y"}, record(mailproof.PolicyNone), true},
		{[]string{"something else", "v=DMARC1; p=reject"}, record(mailproof.PolicyReject), true},
		{[]string{"v=DMARC1; p=reject; rua=mailto:a@example.com; rua=mailto:b@example.com"}, record(mailproof.PolicyReject), true},
		{[]string{"v=DMARC1; p=reject; aspf=s; P=none; aspf=r"}, strict(mailproof.PolicyReject, true, false), true},
		// One that asks for nothing that there is, but for reports.
		{[]string{"v=DMARC1" + wants}, record(mailproof.PolicyNone), true},
		{[]string{"v=DMARC1; p=rejct" + wants}, record(mailproof.PolicyNone), true},
		{[]string{"v=DMARC1; p=reject; sp=rejct" + wants}, record(mailproof.PolicyNone), true},
		{[]string{"v=DMARC1; p=reject; np=rejct; aspf=s; rua=nowhere,https://example.com/dmarc"}, strict(mailproof.PolicyNone, true, false), true},
		// And not even for those.
		{[]string{"v=DMARC1"}, none, false},
		{[]string{"v=DMARC1; p=rejct"}, none, false},
		{[]string{"v=DMARC1; sp=reject"}, none, false},
		{[]string{"v=DMARC1; p=reject; sp=rejct"}, none, false},
		{[]string{"v=DMARC1; p=reject; np="}, none, false},
		{[]string{"v=DMARC1; p=rejct; rua=nowhere"}, none, false},
		{[]string{"v=DMARC1; p=rejct; rua=://nowhere"}, none, false},
		// None at all.
		{nil, none, false},
		{[]string{"v=DMARC1; p=none", "v=DMARC1; p=none"}, none, false},
		{[]string{"v=dmarc1; p=none"}, none, false},
		{[]string{"v=DMARC2; p=none"}, none, false},
		{[]string{"v=DMARC1 p=none"}, none, false},
		{[]string{"p=none; v=DMARC1"}, none, false},
		{[]string{" v=DMARC1; p=none"}, none, false},
	} {
		z := dns(map[string][]string{"TXT mail.example.com": {"v=spf1 +all"}, "TXT s1._domainkey.mail.example.com": {edKey().record}, "TXT _dmarc.example.com": c.texts})
		r := check(t, z, from("x@mail.example.com"), signature{domain: "mail.example.com"}.on(letter))
		answer := map[bool]mailproof.Answer{true: mailproof.Yes, false: mailproof.No}
		spf, dkim := answer[c.applies && !c.want.StrictSPF], answer[c.applies && !c.want.StrictDKIM]
		if r.DMARC != c.want || r.SPF.Aligned != spf || r.Signatures[0].Aligned != dkim {
			t.Errorf("%q: %+v, SPF aligned %q and DKIM %q, want %+v, %q and %q", c.texts, r.DMARC, r.SPF.Aligned, r.Signatures[0].Aligned, c.want, spf, dkim)
		}
	}
}

// WHOEVER ASKS FOR THE RECORD ALONE HEARS WHAT A PROOF GOES BY, and that nobody said is never that
// there is none: neither where the domain's own is meant nor where one above it would speak.
func TestTheRecordOfADomainAlone(t *testing.T) {
	own, above := []string{"v=DMARC1; p=reject; aspf=s"}, []string{"v=DMARC1; p=none; sp=quarantine"}
	for name, c := range map[string]struct {
		own, above []string
		silent     string
		want       mailproof.DMARC
	}{
		"its own":                            {own, above, "", mailproof.DMARC{Domain: "mail.example.com", Policy: mailproof.PolicyReject, StrictSPF: true}},
		"the one above it":                   {nil, above, "", mailproof.DMARC{Domain: "example.com", Policy: mailproof.PolicyQuarantine}},
		"none":                               {nil, nil, "", mailproof.DMARC{}},
		"its own, and nobody says of above":  {own, above, "TXT _dmarc.example.com", mailproof.DMARC{Domain: "mail.example.com", Policy: mailproof.PolicyReject, StrictSPF: true}},
		"nobody says of its own":             {own, above, "TXT _dmarc.mail.example.com", mailproof.DMARC{}},
		"nobody says whether there is above": {nil, above, "TXT _dmarc.example.com", mailproof.DMARC{}},
	} {
		z := dns(map[string][]string{"TXT _dmarc.mail.example.com": c.own, "TXT _dmarc.example.com": c.above})
		z.answer = func(_ int, question string) ([]string, error, bool) { return nil, errTimeout, question == c.silent }
		got, err := mailproof.Published(t.Context(), z, "mail.example.com")
		if got != c.want || (err != nil) != (c.silent != "" && c.want == mailproof.DMARC{}) {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, c.want)
		}
	}
}

// The policy is the one for the writer's domain, and whose it is depends on where it stands.
func TestThePolicyThatIsReportedIsTheOneForTheWritersDomain(t *testing.T) {
	const writer = "a.mail.example.com"
	for name, c := range map[string]struct {
		records map[string]string
		domain  string
		policy  mailproof.Policy
	}{
		"its own":                      {map[string]string{writer: "v=DMARC1; p=reject; sp=none", "example.com": "v=DMARC1; p=none"}, writer, mailproof.PolicyReject},
		"its owner's, for those below": {map[string]string{"example.com": "v=DMARC1; p=reject; sp=quarantine"}, "example.com", mailproof.PolicyQuarantine},
		"its owner's, for all":         {map[string]string{"example.com": "v=DMARC1; p=reject"}, "example.com", mailproof.PolicyReject},
		"its owner's, on trial":        {map[string]string{"example.com": "v=DMARC1; p=none; sp=reject; t=y"}, "example.com", mailproof.PolicyQuarantine},
		"its owner's, not one between": {map[string]string{"mail.example.com": "v=DMARC1; p=reject", "example.com": "v=DMARC1; p=none"}, "example.com", mailproof.PolicyNone},
		"its owner's, that is broken":  {map[string]string{"example.com": "v=DMARC1; p=rejct; rua=mailto:dmarc@example.com"}, "example.com", mailproof.PolicyNone},
		"its owner's, below their own suffix": {map[string]string{"mail.example.com": "v=DMARC1; p=reject; sp=quarantine", "example.com": "v=DMARC1; p=none; psd=y"},
			"mail.example.com", mailproof.PolicyQuarantine},
		"a part that is its own owner":   {map[string]string{"mail.example.com": "v=DMARC1; p=reject; psd=n", "example.com": "v=DMARC1; p=none"}, "mail.example.com", mailproof.PolicyReject},
		"the suffix's, over one between": {map[string]string{"mail.example.com": "v=DMARC1; p=reject", "com": "v=DMARC1; p=none; sp=quarantine; psd=y"}, "com", mailproof.PolicyQuarantine},
	} {
		records := map[string][]string{}
		for domain, record := range c.records {
			records["TXT _dmarc."+domain] = []string{record}
		}
		r := check(t, dns(records), from(""), strings.Replace(letter, "example.com", writer, 1))
		if want := (mailproof.DMARC{Domain: c.domain, Policy: c.policy}); r.DMARC != want || r.Proven != mailproof.No {
			t.Errorf("%s: proven %q with %+v, want %+v", name, r.Proven, r.DMARC, want)
		}
	}
}

// RFC 9989 section 4.10.2, whose three examples come first.
func TestTheOwnersDomainIsTheOneTheStandardFinds(t *testing.T) {
	const plain, suffix, owner = "v=DMARC1; p=none", "v=DMARC1; p=none; psd=y", "v=DMARC1; p=none; psd=n"
	for _, c := range []struct {
		domain  string
		records map[string]string
		want    string
	}{
		{"a.mail.example.com", map[string]string{"mail.example.com": plain, "example.com": plain}, "example.com"},
		{"a.mail.example.com", map[string]string{"mail.example.com": owner, "example.com": plain}, "mail.example.com"},
		{"a.mail.example.com", map[string]string{"com": suffix}, "example.com"},
		{"a.mail.example.com", nil, "a.mail.example.com"},
		{"a.mail.example.com", map[string]string{"mail.example.com": suffix, "example.com": plain}, "a.mail.example.com"},
		{"a.b.mail.example.com", map[string]string{"mail.example.com": suffix}, "b.mail.example.com"},
		{"mail.example.com", map[string]string{"mail.example.com": suffix, "example.com": plain}, "mail.example.com"},
		{"mail.example.com", map[string]string{"mail.example.com": owner, "example.com": plain}, "mail.example.com"},
		{"a.mail.example.com", map[string]string{"mail.example.com": owner + "; p=none; nonsense", "example.com": plain}, "mail.example.com"},
		{"example.com", map[string]string{"example.com": plain, "com": suffix}, "example.com"},
		{"giant.bank.example", map[string]string{"giant.bank.example": plain, "bank.example": suffix}, "giant.bank.example"},
	} {
		z := dns(map[string][]string{})
		for domain, record := range c.records {
			z.records["TXT _dmarc."+domain] = []string{record}
		}
		if got := mailproof.Organization(t.Context(), z, c.domain); got != c.want {
			t.Errorf("%s with %v belongs to %s, want %s", c.domain, c.records, got, c.want)
		}
	}
}

// Whoever may register a name below a public suffix would speak for all the others there.
// The records are ones that DMARC alone takes for an owner's.
func TestTwoCustomersOfAPublicSuffixAreNeverOne(t *testing.T) {
	yes, no := mailproof.Yes, mailproof.No
	for _, record := range []string{"v=DMARC1; p=none", "v=DMARC1; p=none; psd=n", "v=DMARC1; p=none; psd=y"} {
		for _, c := range []struct {
			suffix, writer, other string
			want                  mailproof.Answer
		}{
			{"com", "example.com", "example-pay.com", no},
			{"co.uk", "ada.co.uk", "eve.co.uk", no},
			{"co.uk", "mail.ada.co.uk", "mail.eve.co.uk", no},
			{"co.uk", "co.uk", "eve.co.uk", no},
			{"co.uk", "ada.co.uk", "co.uk", no},
			{"github.io", "ada.github.io", "eve.github.io", no},
			{"github.io", "github.io", "eve.github.io", no},
			{"example", "ada.example", "eve.example", no},             // no such suffix is on the list
			{"kawasaki.jp", "ada.kawasaki.jp", "eve.kawasaki.jp", no}, // all names there are suffixes themselves
			// And one customer is one.
			{"co.uk", "ada.co.uk", "mail.ada.co.uk", yes},
			{"co.uk", "news.ada.co.uk", "mail.ada.co.uk", yes},
			{"github.io", "ada.github.io", "mail.ada.github.io", yes},
		} {
			z := dns(map[string][]string{"TXT _dmarc." + c.suffix: {record}, "TXT " + c.other: {"v=spf1 +all"}, "TXT s1._domainkey." + c.other: {edKey().record}})
			r := check(t, z, from("x@"+c.other), signature{domain: c.other}.on(strings.Replace(letter, "example.com", c.writer, 1)))
			if r.SPF.Verdict != mailproof.VerdictPass || r.Signatures[0].Verdict != mailproof.VerdictPass || r.Proven != c.want {
				t.Errorf("%s at %s: %s proves %s: %q, want %q: %+v", record, c.suffix, c.other, c.writer, r.Proven, c.want, r)
			}
		}
	}
}

// So it is where a service shares one domain out among its customers, with one record above all
// of them: no help desk has a word for the next one, nor for the service. THE SERVICE HAS ONE FOR
// EACH, since it signs what they send with its own name, unless the record is strict.
//
// Mutation: leave [mailtext.Owner] out of related, and Eve is Ada; leave the service out of it, and
// an honest email of Ada's is nobody's.
func TestTwoCustomersOfAServiceAreNeverOne(t *testing.T) {
	yes, no := mailproof.Yes, mailproof.No
	const relaxed, strict = "v=DMARC1; p=reject", "v=DMARC1; p=reject; aspf=s; adkim=s"
	for _, service := range []string{"zendesk.com", "onmicrosoft.com", "mail.onmicrosoft.com", "fastmail.com", "e.telefonica.net"} {
		for _, c := range []struct {
			writer, other, record string
			want                  mailproof.Answer
		}{
			{"ada.", "eve.", relaxed, no},
			{"mail.ada.", "mail.eve.", relaxed, no},
			{"", "eve.", relaxed, no},
			{"ada.", "", relaxed, yes},
			{"mail.ada.", "", relaxed, yes},
			{"ada.", "mail.ada.", relaxed, yes},
			{"ada.", "", strict, no},
		} {
			writer, other := c.writer+service, c.other+service
			z := dns(map[string][]string{"TXT _dmarc." + service: {c.record}, "TXT " + other: {"v=spf1 +all"}, "TXT s1._domainkey." + other: {edKey().record}})
			r := check(t, z, from("x@"+other), signature{domain: other}.on(strings.Replace(letter, "example.com", writer, 1)))
			if r.SPF.Verdict != mailproof.VerdictPass || r.Signatures[0].Verdict != mailproof.VerdictPass || r.Proven != c.want || !r.Valid() {
				t.Errorf("%s: %s proves %s: %q, want %q: %+v", c.record, other, writer, r.Proven, c.want, r)
			}
		}
	}
}

// A SERVICE THAT SHARES OUT A NAME BELOW ITS OWN DOMAIN HAS A WORD FOR EACH CUSTOMER WITH ANY NAME
// OF ITS OWN, and no customer has one for the service.
//
// Mutation: ask in related whether domain itself is shared out.
func TestAServiceSpeaksForItsCustomersWithItsOwnDomain(t *testing.T) {
	yes, no := mailproof.Yes, mailproof.No
	for _, c := range []struct {
		writer, other string
		want          mailproof.Answer
	}{
		{"ada.e.telefonica.net", "telefonica.net", yes},
		{"ada.e.telefonica.net", "mail.telefonica.net", yes},
		{"telefonica.net", "ada.e.telefonica.net", no},
		{"mail.telefonica.net", "ada.e.telefonica.net", no},
	} {
		z := dns(map[string][]string{"TXT _dmarc.telefonica.net": {"v=DMARC1; p=reject"}, "TXT " + c.other: {"v=spf1 +all"},
			"TXT s1._domainkey." + c.other: {edKey().record}})
		r := check(t, z, from("x@"+c.other), signature{domain: c.other}.on(strings.Replace(letter, "example.com", c.writer, 1)))
		if r.SPF.Verdict != mailproof.VerdictPass || r.Signatures[0].Verdict != mailproof.VerdictPass || r.Proven != c.want || !r.Valid() {
			t.Errorf("%s proves %s: %q, want %q: %+v", c.other, c.writer, r.Proven, c.want, r)
		}
	}
}
