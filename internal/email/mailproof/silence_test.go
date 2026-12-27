package mailproof_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// silences are the ways a resolver has to say that nobody answered. Half an answer is one.
var silences = map[string]struct {
	records []string
	err     error
}{
	"a timeout":              {nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true}},
	"a server that failed":   {nil, &net.DNSError{Err: "server misbehaving", IsTemporary: true}},
	"a server that is wrong": {nil, &net.DNSError{Err: "lame referral"}},
	"a deadline of its own":  {nil, context.DeadlineExceeded},
	"a line that broke":      {nil, fmt.Errorf("asking the engine: %w", errors.New("broken pipe"))},
	"half an answer":         {[]string{"v=spf1 +all"}, &net.DNSError{Err: "i/o timeout", IsTimeout: true}},
	"a no, for the moment":   {nil, &net.DNSError{Err: "no such host", IsNotFound: true, IsTemporary: true}},
	// A net.Resolver's own words, which nobody here is to know.
	"names that were left out": {[]string{"v=spf1 +all"}, &net.DNSError{Err: "DNS response contained records which contain invalid names"}},
	"no address of that kind":  {nil, &net.AddrError{Err: "no suitable address found", Addr: "mail.example.com."}},
}

// others are answers that a question could have had, too. The addresses of what they name
// are in every zone below.
func others(question string) [][]string {
	kind, name, _ := strings.Cut(question, " ")
	switch {
	case kind == "A":
		return [][]string{{client}, {"192.0.2.99"}, {"192.0.2.99", client}}
	case kind == "MX":
		return [][]string{{"here.example.org"}, {"elsewhere.example.org"}}
	case kind == "PTR":
		return [][]string{{"server.example.com."}, {"here.example.org."}, {"elsewhere.example.org."}}
	case strings.HasPrefix(name, "_dmarc."):
		return [][]string{{"v=DMARC1; p=none"}, {"v=DMARC1; p=none; aspf=s; adkim=s"}, {"v=DMARC1; p=none; psd=n"}, {"v=DMARC1; p=none; psd=y"},
			{"v=DMARC1; p=none", "v=DMARC1; p=none"}, {"v=DMARC1"}}
	case strings.Contains(name, "._domainkey."):
		return [][]string{{edKey().record}, {"v=DKIM1; k=ed25519; p="}, {rsaKey().record}}
	}
	return [][]string{{"v=spf1 +all"}, {"v=spf1 -all"}, {"v=spf1 ?all"}, {"v=spf1 nonsense"}, {"v=spf1 +all", "v=spf1 +all"}, {"something else"}}
}

var (
	// goesOn are the questions past which a check goes on without an answer. Where another
	// term of SPF has none, the standard ends there, whatever the terms behind it say (RFC
	// 7208 section 5). Only `ptr` goes on (section 5.5): the names are the ones it finds.
	goesOn = regexp.MustCompile(`_dmarc\.|\._domainkey\.|^PTR |^A (server\.example\.com|(here|elsewhere)\.example\.org)\.$`)
	// refuses are the terms for which a name can be a no. Which name is not looked at, so
	// there each silence about one counts as a doubt.
	refuses = regexp.MustCompile(` [-?](ptr|include:)`)
)

// A DNS server that does not answer hides what is so, and never changes it. This goes
// through each question of each case. What is found without its answer is held against what
// every answer to it leads to: a yes and a no have to be one whatever the answer is, and
// "nobody can tell" is right only where the answers differ.
func TestSilenceNeverMakesAYesOrANo(t *testing.T) {
	const relaxed = "v=DMARC1; p=reject"
	key := edKey().record
	signed := func(domains ...string) string {
		message := letter
		for _, d := range domains {
			message = signature{domain: d}.on(message)
		}
		return message
	}
	below := strings.Replace(letter, "example.com", "news.mail.example.com", 1)
	for name, c := range map[string]struct {
		e       mailproof.Envelope
		message string
		records map[string][]string
	}{
		"SPF alone": {from("ada@example.com"), letter, map[string][]string{"TXT example.com": {"v=spf1 ip4:" + client + " -all"}}},
		"every term of SPF": {from("ada@example.com"), letter, map[string][]string{
			"TXT example.com":   {"v=spf1 include:i.example.com a:a.example.com mx:m.example.com exists:%{l}.e.example.com redirect=r.example.com"},
			"TXT i.example.com": {"v=spf1 a -all"}, "A i.example.com": {"192.0.2.1"}, "A a.example.com": {"192.0.2.2"},
			"MX m.example.com": {"one.example.com", "two.example.com"}, "A one.example.com": {"192.0.2.3"}, "A two.example.com": {"192.0.2.4"},
			"TXT r.example.com": {"v=spf1 ip4:" + client + " -all"},
		}},
		"the name of the server": {from("ada@example.com"), letter, map[string][]string{"TXT example.com": {"v=spf1 ptr -all"}, "PTR " + client: {"server.example.com."}}},
		"another server's name": {from("ada@example.com"), letter, map[string][]string{"TXT example.com": {"v=spf1 -ptr:example.org +all"},
			"PTR " + client: {"elsewhere.example.org.", "server.example.com."}}},
		"two demands (RFC 7208 appendix A.4)": {from("ada@example.com"), letter, map[string][]string{
			"TXT example.com":          {"v=spf1 -include:ip4._spf.%{d} -include:ptr._spf.%{d} +all"},
			"TXT ip4._spf.example.com": {"v=spf1 -ip4:93.184.215.0/24 +all"},
			"TXT ptr._spf.example.com": {"v=spf1 -ptr:example.com +all"}, "PTR " + client: {"server.example.com."},
		}},
		"a name, or the address": {from("ada@example.com"), letter, map[string][]string{"TXT example.com": {"v=spf1 ptr ip4:" + client + " -all"},
			"PTR " + client: {"server.example.com."}}},
		"a name in another record, or the address": {from("ada@example.com"), letter, map[string][]string{"TXT example.com": {"v=spf1 include:i.example.com ip4:" + client + " -all"},
			"TXT i.example.com": {"v=spf1 ptr:example.com -all"}, "PTR " + client: {"elsewhere.example.org."}}},
		"a name in a record nobody vouches for": {from("ada@example.com"), letter, map[string][]string{"TXT example.com": {"v=spf1 ?include:i.example.com ip4:" + client + " -all"},
			"TXT i.example.com": {"v=spf1 ptr:example.org -all"}, "PTR " + client: {"server.example.com."}}},
		"as many empty answers as may be": {from("ada@example.com"), letter, map[string][]string{"TXT example.com": {"v=spf1 ptr a:a.example.com a:b.example.com ip4:" + client + " -all"},
			"PTR " + client: {"elsewhere.example.org."}}},
		"a server that says hello": {envelope(client, "mail.example.com", ""), letter, map[string][]string{"TXT mail.example.com": {"v=spf1 a -all"},
			"A mail.example.com": {client}, "TXT _dmarc.example.com": {relaxed}}},
		"DKIM alone":           {from(""), signed("example.com"), map[string][]string{"TXT s1._domainkey.example.com": {key}}},
		"DKIM, the second one": {from(""), signed("example.com", "example.net"), map[string][]string{"TXT s1._domainkey.example.com": {key}, "TXT s1._domainkey.example.net": {key}}},
		"both, of the domain":  {from("ada@example.com"), signed("example.com"), map[string][]string{"TXT s1._domainkey.example.com": {key}, "TXT example.com": {"v=spf1 +all"}}},
		"both, of its owner":   {from("x@bounce.example.com"), signed("mail.example.com"), map[string][]string{"TXT s1._domainkey.mail.example.com": {key}, "TXT bounce.example.com": {"v=spf1 +all"}, "TXT _dmarc.example.com": {relaxed}}},
		"a name far below": {from("x@bounce.mail.example.com"), signature{domain: "mail.example.com"}.on(below), map[string][]string{"TXT s1._domainkey.mail.example.com": {key},
			"TXT bounce.mail.example.com": {"v=spf1 +all"}, "TXT _dmarc.mail.example.com": {relaxed + "; psd=n"}, "TXT _dmarc.example.com": {relaxed}}},
		"an owner of two records": {from("x@bounce.example.com"), signature{domain: "mail.example.com"}.on(strings.Replace(letter, "example.com", "news.example.com", 1)), map[string][]string{
			"TXT s1._domainkey.mail.example.com": {key}, "TXT bounce.example.com": {"v=spf1 +all"}, "TXT _dmarc.news.example.com": {relaxed}, "TXT _dmarc.example.com": {relaxed}}},
		"an owner without DMARC": {from("x@bounce.example.com"), signed("mail.example.com"), map[string][]string{"TXT s1._domainkey.mail.example.com": {key}, "TXT bounce.example.com": {"v=spf1 +all"}}},
		"a suffix that has it":   {from("x@bounce.example.com"), letter, map[string][]string{"TXT bounce.example.com": {"v=spf1 +all"}, "TXT _dmarc.com": {relaxed + "; psd=y"}}},
		"a forged writer":        {from("eve@example.net"), signed("example.net"), map[string][]string{"TXT example.net": {"v=spf1 a ptr mx +all"}, "A example.net": {"192.0.2.1"}, "MX example.net": {"elsewhere.example.org"}, "TXT s1._domainkey.example.net": {key}, "TXT _dmarc.example.com": {relaxed}}},
	} {
		c.records["A here.example.org"], c.records["A elsewhere.example.org"] = []string{client}, []string{"192.0.2.99"}
		c.records["A server.example.com"] = []string{client}
		doubted := false
		for _, texts := range c.records {
			doubted = doubted || refuses.MatchString(texts[0])
		}
		z := dns(c.records)
		truth := check(t, z, c.e, c.message)
		questions := z.asked
		if len(questions) == 0 {
			t.Fatalf("%s: no question at all", name)
		}
		for n, question := range questions {
			// with is the result where the nth question gets this answer.
			with := func(records []string, err error) mailproof.Result {
				z.answer = func(at int, _ string) ([]string, error, bool) { return records, err, at == n }
				defer func() { z.answer = nil }()
				return check(t, z, c.e, c.message)
			}
			could := []mailproof.Result{truth, with(nil, nil), with(nil, errNotFound), with(nil, fmt.Errorf("the engine: %w", errNotFound))}
			for _, records := range others(strings.TrimSuffix(question, ".")) {
				could = append(could, with(records, nil))
			}
			for how, s := range silences {
				r := with(s.records, s.err)
				for sum, of := range map[string]func(mailproof.Result) mailproof.Answer{
					"proven": func(r mailproof.Result) mailproof.Answer { return r.Proven }, "both": func(r mailproof.Result) mailproof.Answer { return r.Both },
				} {
					yes, no := 0, 0
					for _, c := range could {
						switch of(c) {
						case mailproof.Yes:
							yes++
						case mailproof.No:
							no++
						default:
							t.Fatalf("%s: nobody can tell though all were answered: %+v", name, c)
						}
					}
					if got := of(r); got == mailproof.Yes && no > 0 || got == mailproof.No && yes > 0 || got == mailproof.Unknown && (yes == 0 || no == 0 && goesOn.MatchString(question) && !doubted) {
						t.Errorf("%s: %s is %q after %s for %q, where %d answers make it a yes and %d a no: %+v", name, sum, got, how, question, yes, no, r)
					}
				}
				if (r.Proven == mailproof.Unknown) != (r.Reason == mailproof.ReasonNoAnswer) {
					t.Errorf("%s: %q for the reason %q after %s for %q", name, r.Proven, r.Reason, how, question)
				}
			}

			// The server that is gone from here on.
			z.answer = func(at int, _ string) ([]string, error, bool) { return nil, errTimeout, at >= n }
			if r := check(t, z, c.e, c.message); r.Proven != truth.Proven && r.Proven != mailproof.Unknown || r.Both != truth.Both && r.Both != mailproof.Unknown {
				t.Errorf("%s: silence from %q on made %+v of %+v", name, question, r, truth)
			}
			z.answer = nil
		}
	}
}
