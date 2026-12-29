package mailready

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/httpx"
)

// standIn is an address on the public internet that is none of the company's: for a proof that needs
// one, whosever it is, and for what a stranger may do.
var standIn = netip.MustParseAddr("1.1.1.1")

// sample is an email that nobody gets.
func sample(domain string) []byte {
	return []byte("From: postmaster@" + domain + "\r\nSubject: A sample\r\n\r\nNobody gets this email.\r\n")
}

// check is what mailproof says of a message from address in the domain's name. The zero
// result is that nobody said in time.
func check(ctx context.Context, dns mailproof.Resolver, domain string, address netip.Addr, message []byte) mailproof.Result {
	from, err := mailtext.ParseAddress("postmaster@" + domain)
	if err != nil {
		return mailproof.Result{}
	}
	ctx, cancel := context.WithTimeout(ctx, aProof)
	defer cancel()
	r, err := mailproof.Check(ctx, dns, mailproof.Envelope{Client: address, Helo: domain, From: from}, message)
	if err != nil {
		return mailproof.Result{}
	}
	return r
}

// listed is what the SPF entry of domain says of address, empty where nobody said in time.
func listed(ctx context.Context, dns mailproof.Resolver, domain string, address netip.Addr) mailproof.Verdict {
	return check(ctx, dns, domain, address, sample(domain)).SPF.Verdict
}

// policy is the DMARC entry that others go by for domain.
func policy(ctx context.Context, dns mailproof.Resolver, domain string) (mailproof.DMARC, error) {
	ctx, cancel := context.WithTimeout(ctx, aProof)
	defer cancel()
	return mailproof.Published(ctx, dns, domain)
}

// Passes is whether an email that nobody signed passes for one of domain's where it comes from one
// of these addresses. IT IS NO ONLY WHERE NOTHING LETS IT: the SPF entry lists none of them, and
// the DMARC entry takes no other domain's word (`aspf=s`), since one of the same owner may list
// them, and nobody here knows which there are.
func Passes(ctx context.Context, domain string, from []netip.Addr, dns mailproof.Resolver) mailproof.Answer {
	passes := mailproof.No
	if dmarc, err := policy(ctx, dns, domain); err != nil || !dmarc.StrictSPF {
		passes = mailproof.Unknown
	}
	for _, address := range from {
		switch listed(ctx, dns, domain, address) {
		case mailproof.VerdictPass:
			return mailproof.Yes
		case "", mailproof.VerdictTempError:
			passes = mailproof.Unknown
		}
	}
	return passes
}

// spf is whether the domain's SPF entry lists each address, and not everybody's. Behind a relay it
// has to list that one instead, and an address that others may send from too as one that proves nothing.
func (j judge) spf(ctx context.Context) coord.MailTest {
	ours, enter := j.sends(), j.enter(TestSPF)
	refusesNobody := false
	if j.Relay != "" {
		ours, enter = nil, fmt.Sprintf("`TXT %s v=spf1 include:NAME -all`, with the NAME that the pages of your relay, %s, give",
			j.Domain, j.Relay)
	}
	for _, address := range slices.Concat(ours, []netip.Addr{standIn}) {
		verdict, stranger := listed(ctx, j.dns, j.Domain, address), address == standIn
		switch {
		case verdict == "" || verdict == mailproof.VerdictTempError:
			return silent(TestSPF, "the SPF entry of "+j.Domain)
		case verdict == mailproof.VerdictNone || verdict == mailproof.VerdictPermError:
			switch there, err := j.meant(ctx, TestSPF, "v=spf1"); {
			case err != nil:
				return silent(TestSPF, "the SPF entry of "+j.Domain)
			case there:
				return no(TestSPF, "The SPF entry of %s can't be used: it is broken, asks too much, has quotation marks around it, or "+
					"there are two, and only one counts. Leave one alone there: %s", j.Domain, enter)
			}
			return no(TestSPF, "%s has no SPF entry, so others can't tell your agents' email from a forgery. Enter: %s",
				j.Domain, enter)
		case !stranger && j.apart():
			switch verdict {
			case mailproof.VerdictNeutral:
			case mailproof.VerdictPass:
				return no(TestSPF, "The SPF entry of %s lists %s, so whoever else sends from there passes for your agents, and Crewlet "+
					"can't see who does. The signature proves your agents' email without it: write `?ip4:%s` in its place.",
					j.Domain, address, address)
			default:
				return no(TestSPF, "%s has an SPF entry, and it refuses %s, which your agents' email comes from. Write `?ip4:%s` "+
					"into it, before its last word, and make no second one.", j.Domain, address, address)
			}
		case !stranger && verdict != mailproof.VerdictPass:
			return no(TestSPF, "%s has an SPF entry, and it doesn't list %s, which your agents' email comes from. Write "+
				"`ip4:%s` into it, before its last word, and make no second one.", j.Domain, address, address)
		case stranger && verdict == mailproof.VerdictPass:
			return no(TestSPF, "The SPF entry of %s lets everybody send as your agents. Put this in its place: %s", j.Domain, enter)
		case stranger:
			refusesNobody = verdict == mailproof.VerdictNeutral
		}
	}
	switch {
	case j.Relay != "":
		return j.relayed(ctx, enter)
	case len(ours) == 0:
		return cantTell(TestSPF, "%s has an SPF entry. Whether it lists this server can be said once Crewlet knows the "+
			"address it sends from.", j.Domain)
	case j.apart() && refusesNobody: // so nobody can say whether it means this server
		return yes(TestSPF, "The SPF entry of %s refuses nobody: it says of every address that nothing is proven by it. Your agents' email "+
			"is proven by its signature all the same. This one refuses whoever sends from elsewhere: %s", j.Domain, enter)
	case j.apart():
		return yes(TestSPF, "The SPF entry of %s names %s and says that nothing is proven by it (`?`): others can send from there too, and "+
			"the signature proves your agents' email.", j.Domain, said(ours))
	}
	return yes(TestSPF, "The SPF entry of %s lists %s.", j.Domain, said(ours))
}

// relayed is whether the SPF entry, which can be used, can list the relay. WHICH SERVERS A RELAY
// SENDS FROM ONLY ITS OWNER KNOWS, so an entry that lists anybody but the company's own mail servers
// is taken for one that lists it. One that was entered before there was a relay is found: it has
// others refuse every email, however well it is signed.
func (j judge) relayed(ctx context.Context, enter string) coord.MailTest {
	ctx, cancel := context.WithTimeout(ctx, aProof)
	defer cancel()
	others, err := j.listsOthers(ctx)
	beside := false
	if err == nil && !others {
		beside, err = j.relayBeside(ctx)
	}
	switch {
	case err != nil:
		return silent(TestSPF, "the SPF entry of "+j.Domain)
	case others:
		return yes(TestSPF, "%s has an SPF entry that lists others than this server. Whether your relay, %s, is among them its own "+
			"pages tell you.", j.Domain, j.Relay)
	case beside:
		return yes(TestSPF, "The SPF entry of %s lists nobody but this server. That is right while your relay, %s, sends from the "+
			"same address.", j.Domain, j.Relay)
	}
	return no(TestSPF, "The SPF entry of %s lists nobody but this server, and your agents' email leaves from your relay. "+
		"Put this in its place: %s", j.Domain, enter)
}

// relayBeside is whether the relay may send from an address of the company's mail servers: it has one of
// them, or none on the internet, as a server on the company's own network.
func (j judge) relayBeside(ctx context.Context) (bool, error) {
	at, err := j.points(ctx, j.Relay)
	return err == nil && !slices.ContainsFunc(at, func(a netip.Addr) bool {
		return httpx.Public(a) && !slices.Contains(j.Addresses, a)
	}), err
}

// listsOthers is whether the SPF entry has anybody in it but the company's own mail servers (RFC
// 7208 section 5), whom it may name by their addresses, by a name that leads to them, or as the ones
// that take the domain's email. A term with a minus lists nobody, "all" is about nobody by name, and
// nothing behind it counts. A NETWORK IS OTHERS', the one around this server too: a relay of the
// company's own can stand in it, and a no would hold back every email.
func (j judge) listsOthers(ctx context.Context) (bool, error) {
	found, err := j.dns.LookupTXT(ctx, j.at(TestSPF)+".")
	if err != nil {
		return false, err
	}
	var terms []string
	for _, text := range found {
		if all := strings.Fields(strings.ToLower(text)); len(all) > 0 && all[0] == "v=spf1" {
			terms = all[1:] // the only one, or it couldn't be used
		}
	}
	end := slices.IndexFunc(terms, func(term string) bool { return strings.TrimLeft(term, "+-?~") == "all" })
	if end >= 0 {
		terms = terms[:end]
	}
	for _, term := range terms {
		what, whom, _ := strings.Cut(strings.TrimLeft(term, "+?~"), ":")
		modifier, _, modifies := strings.Cut(what, "=")
		switch {
		case strings.HasPrefix(what, "-"), modifies && (modifier != "redirect" || end >= 0):
		case what == "mx" && whom == "", what == "a" && (j.is(whom, j.Server) || j.is(whom, j.Outgoing)):
		case what == "ip4" && slices.ContainsFunc(j.Addresses, func(a netip.Addr) bool { return strings.TrimSuffix(whom, "/32") == a.String() }):
		case what == "a" && !strings.ContainsAny(whom, "%/"): // a name, and nothing to be worked out
			at, err := j.points(ctx, cmp.Or(whom, j.Domain))
			if err != nil || slices.ContainsFunc(at, func(a netip.Addr) bool { return !slices.Contains(j.Addresses, a) }) {
				return true, err
			}
		default:
			return true, nil
		}
	}
	return false, nil
}

// meant is whether a text at the name of a test's entry was to be that entry, though nobody takes
// it for one: whoever entered it sees it there, and must not hear that it is missing. begins is
// what such an entry begins with, in lower case.
func (j judge) meant(ctx context.Context, test, begins string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	texts, err := j.dns.LookupTXT(ctx, j.at(test)+".")
	if err != nil && !mailproof.IsNone(err) {
		return false, err
	}
	return slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(strings.ToLower(s), begins) }), nil
}

// dkim is whether the domain publishes the key that signs its email, by a sample that is signed.
func (j judge) dkim(ctx context.Context) coord.MailTest {
	at, silence := j.at(TestDKIM), silent(TestDKIM, "the DKIM entry of "+j.Domain)
	var r mailproof.Result
	if signed, err := mailout.Sign(sample(j.Domain), j.Domain, j.Key, time.Now()); err == nil {
		r = check(ctx, j.dns, j.Domain, standIn, signed)
	}
	switch {
	case len(r.Signatures) == 0, r.Signatures[0].Verdict == mailproof.VerdictTempError:
		return silence
	case r.Signatures[0].Verdict == mailproof.VerdictPass:
		return yes(TestDKIM, "The DKIM entry holds the key that your agents' email is signed with.")
	}
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	switch _, err := j.dns.LookupTXT(ctx, at+"."); {
	case mailproof.IsNone(err):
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
func (j judge) dmarc(ctx context.Context) coord.MailTest {
	found, err := policy(ctx, j.dns, j.Domain)
	there := false
	if err == nil && found.Policy == "" {
		there, err = j.meant(ctx, TestDMARC, "v=dmarc1")
	}
	switch {
	case err != nil:
		return silent(TestDMARC, "the DMARC entry of "+j.Domain)
	case there:
		return no(TestDMARC, "The DMARC entry of %s can't be used: it is broken, has quotation marks around it, or there are two. Leave "+
			"one alone there: %s", j.Domain, j.enter(TestDMARC))
	case found.Policy == "":
		return no(TestDMARC, "%s has no DMARC entry, so other mail servers may let through what only claims to be from your agents, and "+
			"some refuse your own. Enter: %s", j.Domain, j.enter(TestDMARC))
	case found.Policy == mailproof.PolicyNone:
		return yes(TestDMARC, "The DMARC entry of %s asks for nothing (p=none). With p=reject other mail servers refuse what "+
			"only claims to be from your agents.", found.Domain)
	}
	return yes(TestDMARC, "The DMARC entry of %s has other mail servers hold back what only claims to be from your agents.", found.Domain)
}
