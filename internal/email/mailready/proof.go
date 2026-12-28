package mailready

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// standIn is an address on the public internet, for a proof that is asked for while nobody
// knows our own. Whose it is decides SPF alone, which nobody is told of then.
var standIn = netip.MustParseAddr("1.1.1.1")

// proven is what a sample of the company's email comes to, from each address it may be sent
// from. A result of the zero value is one that nobody had time for.
type proven struct {
	judge
	from    []netip.Addr
	results []mailproof.Result
}

// prove proves a sample from each address.
func (j judge) prove(ctx context.Context) proven {
	p := proven{judge: j, from: j.sends()}
	if len(p.from) == 0 {
		p.from = []netip.Addr{standIn}
	}
	signed, err := mailout.Sign(sample(j.Domain), j.Domain, j.Key, time.Now())
	for _, address := range p.from {
		var r mailproof.Result
		if err == nil {
			r = check(ctx, j.dns, j.Domain, j.Outgoing, address, signed)
		}
		p.results = append(p.results, r)
	}
	return p
}

// sample is an email that nobody gets.
func sample(domain string) []byte {
	return []byte("From: postmaster@" + domain + "\r\nSubject: A sample\r\n\r\nNobody gets this email.\r\n")
}

// check is what mailproof says of a message from address in the domain's name. The zero
// result is that nobody said in time.
func check(ctx context.Context, dns mailproof.Resolver, domain, helo string, address netip.Addr, message []byte) mailproof.Result {
	from, err := mailtext.ParseAddress("postmaster@" + domain)
	if err != nil {
		return mailproof.Result{}
	}
	ctx, cancel := context.WithTimeout(ctx, aProof)
	defer cancel()
	r, err := mailproof.Check(ctx, dns, mailproof.Envelope{Client: address, Helo: helo, From: from}, message)
	if err != nil {
		return mailproof.Result{}
	}
	return r
}

// Lists is whether the SPF entry of domain lists address, so that others take an email from
// there for the domain's own.
func Lists(ctx context.Context, domain string, address netip.Addr, dns mailproof.Resolver) mailproof.Answer {
	switch check(ctx, dns, domain, domain, address, sample(domain)).SPF.Verdict {
	case mailproof.VerdictPass:
		return mailproof.Yes
	case "", mailproof.VerdictTempError:
		return mailproof.Unknown
	}
	return mailproof.No
}

// spf is whether the domain's SPF entry lists each address, or can list the relay.
func (p proven) spf(ctx context.Context) coord.MailTest {
	if p.Relay != "" {
		return p.relayed(ctx)
	}
	unsaid := false
	for i, r := range p.results {
		switch r.SPF.Verdict {
		case "", mailproof.VerdictTempError:
			unsaid = true
		case mailproof.VerdictNone:
			return no(TestSPF, "%s has no SPF entry, so others can't tell your agents' email from a forgery. Enter: %s",
				p.Domain, p.enter(TestSPF))
		case mailproof.VerdictPermError:
			return no(TestSPF, "The SPF entry of %s can't be used: it is broken, asks too much, or there are two, and only one "+
				"counts. Leave one alone there: %s", p.Domain, p.enter(TestSPF))
		case mailproof.VerdictPass:
		default:
			if len(p.sends()) > 0 {
				return no(TestSPF, "%s has an SPF entry, and it doesn't list %s, which your agents' email comes from. Write "+
					"`ip4:%s` into it, before its last word, and make no second one.", p.Domain, p.from[i], p.from[i])
			}
		}
	}
	switch {
	case unsaid:
		return silent(TestSPF, "the SPF entry of "+p.Domain)
	case len(p.sends()) == 0:
		return cantTell(TestSPF, "%s has an SPF entry. Whether it lists this server can be said once Crewlet knows the "+
			"address it sends from.", p.Domain)
	}
	return yes(TestSPF, "The SPF entry of %s lists %s.", p.Domain, said(p.from))
}

// relayed is whether the domain's SPF entry can list the relay. WHICH SERVERS A RELAY SENDS FROM
// ONLY ITS OWNER KNOWS, so an entry that lists anybody but the company's own servers is taken for
// one that lists it. One that was entered before there was a relay is found: it has others
// refuse every email, however well it is signed.
func (p proven) relayed(ctx context.Context) coord.MailTest {
	const enter = "The relay's own pages say what an SPF entry needs, mostly a name behind `include:`, as in " +
		"`TXT %s v=spf1 include:NAME -all`."
	switch p.results[0].SPF.Verdict {
	case "", mailproof.VerdictTempError:
		return silent(TestSPF, "the SPF entry of "+p.Domain)
	case mailproof.VerdictNone:
		return no(TestSPF, "%s has no SPF entry, so others can't tell your agents' email from a forgery. It leaves from your "+
			"relay, %s, which the entry has to list. "+enter, p.Domain, p.Relay, p.Domain)
	case mailproof.VerdictPermError:
		return no(TestSPF, "The SPF entry of %s can't be used: it is broken, asks too much, or there are two, and only one "+
			"counts. Leave one alone there, which lists your relay, %s. "+enter, p.Domain, p.Relay, p.Domain)
	}
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	found, err := p.dns.LookupTXT(ctx, p.Domain+".")
	switch {
	case err != nil:
		return silent(TestSPF, "the SPF entry of "+p.Domain)
	case !slices.ContainsFunc(found, p.listsOthers):
		return no(TestSPF, "The SPF entry of %s lists nobody but this server, and your agents' email leaves from your relay, %s. "+
			"Put the relay in its place. "+enter, p.Domain, p.Relay, p.Domain)
	}
	return yes(TestSPF, "%s has an SPF entry that lists others than this server. Whether your relay, %s, is among them its own "+
		"pages tell you.", p.Domain, p.Relay)
}

// listsOthers is whether text is an SPF entry with anybody in it but the company's own mail
// servers (RFC 7208 section 5), whom it may name by their addresses, by their name, or as the
// ones that take the domain's email.
func (j judge) listsOthers(text string) bool {
	terms := strings.Fields(strings.ToLower(text))
	if len(terms) == 0 || terms[0] != "v=spf1" {
		return false
	}
	return slices.ContainsFunc(terms[1:], func(term string) bool {
		what, whom, _ := strings.Cut(strings.TrimLeft(term, "+-?~"), ":")
		switch what {
		case "all": // everybody, where it is a yes
			return term == "all" || term == "+all"
		case "mx":
			return whom != ""
		case "a":
			return !j.is(whom, j.Server)
		case "ip4":
			return !slices.ContainsFunc(j.Addresses, func(a netip.Addr) bool { return strings.TrimSuffix(whom, "/32") == a.String() })
		}
		return true
	})
}

// dkim is whether the domain publishes the key that signed the sample.
func (p proven) dkim(ctx context.Context) coord.MailTest {
	at, silence := p.at(TestDKIM), silent(TestDKIM, "the DKIM entry of "+p.Domain)
	i := slices.IndexFunc(p.results, func(r mailproof.Result) bool {
		return len(r.Signatures) > 0 && r.Signatures[0].Verdict != mailproof.VerdictTempError
	})
	switch {
	case i < 0:
		return silence
	case p.results[i].Signatures[0].Verdict == mailproof.VerdictPass:
		return yes(TestDKIM, "The DKIM entry holds the key that your agents' email is signed with.")
	}
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	switch _, err := p.dns.LookupTXT(ctx, at+"."); {
	case isNone(err):
		return no(TestDKIM, "%s has no entry, so nobody can check the signature of your agents' email. Enter the TXT entry for "+
			"that name: `crewlet email status` prints its value, whole and in two pieces.", at)
	case err != nil:
		return silence
	}
	return no(TestDKIM, "The entry at %s isn't the key that your agents' email is signed with. Often a form has cut it after 255 "+
		"characters. Enter it again as `crewlet email status` prints it, in two pieces where the form takes no more.", at)
}

// dmarc is whether an entry says what others do with a forgery. One of the domain above counts,
// as it does for them, and so does one that asks for nothing.
func (p proven) dmarc(ctx context.Context) coord.MailTest {
	for _, r := range p.results {
		switch r.DMARC.Policy {
		case "":
		case mailproof.PolicyNone:
			return yes(TestDMARC, "The DMARC entry of %s asks for nothing (p=none). With p=reject other mail servers refuse what "+
				"only claims to be from your agents.", r.DMARC.Domain)
		default:
			return yes(TestDMARC, "The DMARC entry of %s has other mail servers hold back what only claims to be from your agents.",
				r.DMARC.Domain)
		}
	}
	at := p.at(TestDMARC)
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	found, err := p.dns.LookupTXT(ctx, at+".")
	switch {
	case err != nil && !isNone(err):
		return silent(TestDMARC, "the DMARC entry of "+p.Domain)
	case slices.ContainsFunc(found, func(s string) bool { return strings.HasPrefix(s, "v=DMARC1") }):
		return no(TestDMARC, "The DMARC entry of %s can't be used: it is broken, or there are two. Leave one alone there: %s",
			p.Domain, p.enter(TestDMARC))
	}
	return no(TestDMARC, "%s has no DMARC entry, so other mail servers may let through what only claims to be from your agents, and "+
		"some refuse your own. Enter: %s", p.Domain, p.enter(TestDMARC))
}
