package mailready

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/words"
)

const (
	// aQuestion is the time for one question to the DNS, in which two servers can be asked
	// one after the other, and aProof for the questions of one proof, as for the proof of
	// anybody's email (internal/email/mailserver).
	aQuestion = 5 * time.Second
	aProof    = 10 * time.Second

	// named is how many names or addresses that somebody has there one sentence says.
	named = 3
)

// authorities is a resolver that can also say whether a name has a CAA entry, as
// internal/email/mailserver's can.
type authorities interface {
	HasCAA(ctx context.Context, name string) (bool, error)
}

// Judge asks the DNS how each kind of [Entries] stands, and answers by its name in their
// order: yes, no, or that nobody can tell now. It asks one question after another, and once ctx
// has ended the rest is that nobody can tell. The advice comes last, since a DNS server may drop
// a question for a CAA entry and answer every other.
//
// dns is one that keeps to mailproof.Resolver, and asks for a CAA entry where it has a HasCAA.
func Judge(ctx context.Context, w Want, dns mailproof.Resolver) []coord.MailTest {
	j := judge{Want: w.whole(), dns: dns}
	if j.entries = Entries(w); len(j.entries) == 0 {
		return nil
	}
	out := []coord.MailTest{j.mx(ctx), j.a(ctx), j.spf(ctx), j.dkim(ctx), j.dmarc(ctx)}
	reverse := j.reverse(ctx)
	return append(out, j.caa(ctx), reverse)
}

type judge struct {
	Want
	dns     mailproof.Resolver
	entries []Entry
}

// enter is the entries of a test as somebody is told to enter them.
func (j judge) enter(test string) string {
	var lines []words.Said
	for _, e := range j.entries {
		if e.Test == test {
			lines = append(lines, words.Said("`"+e.String()+"`"))
		}
	}
	return words.Or(lines)
}

// at is the name of a test's entry.
func (j judge) at(test string) string {
	return j.entries[slices.IndexFunc(j.entries, func(e Entry) bool { return e.Test == test })].Name
}

func yes(test, format string, args ...any) coord.MailTest {
	return coord.MailTest{Name: test, Answer: coord.MailYes, Said: fmt.Sprintf(format, args...)}
}

func no(test, format string, args ...any) coord.MailTest {
	return coord.MailTest{Name: test, Answer: coord.MailNo, Said: fmt.Sprintf(format, args...)}
}

func cantTell(test, format string, args ...any) coord.MailTest {
	return coord.MailTest{Name: test, Answer: coord.MailCantTell, Said: fmt.Sprintf(format, args...)}
}

func silent(test, about string) coord.MailTest {
	return cantTell(test, "No DNS server answered about %s, so nobody can say. Crewlet asks again.", about)
}

// isNone is whether err says that there is no such record, and not that nobody said.
func isNone(err error) bool {
	dns, is := errors.AsType[*net.DNSError](err)
	return is && dns.IsNotFound && !dns.Temporary()
}

// mx is whether email to the domain comes here, and nowhere else.
func (j judge) mx(ctx context.Context) coord.MailTest {
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	records, err := j.dns.LookupMX(ctx, j.Domain+".")
	if err != nil && !isNone(err) {
		return silent(TestMX, "the MX entry of "+j.Domain)
	}
	if len(records) == 0 {
		return no(TestMX, "%s has no MX entry, so nobody's email finds your agents. Enter: %s", j.Domain, j.enter(TestMX))
	}
	if len(records) == 1 && strings.Trim(records[0].Host, ".") == "" {
		return no(TestMX, "%s has an MX entry which says that it takes no email (a null MX). Put this in its place: %s",
			j.Domain, j.enter(TestMX))
	}
	here, others := false, []words.Said(nil)
	for _, r := range records {
		if j.is(r.Host, j.Server) {
			here = true
			continue
		}
		others = append(others, shown(r.Host))
	}
	switch {
	case here && len(others) == 0:
		return yes(TestMX, "The MX entry of %s names %s.", j.Domain, j.Server)
	case here:
		return no(TestMX, "The MX entries of %s name %s as well, and what goes there never reaches your agents. Delete "+
			"every one but %s.", j.Domain, words.AndMore(others, named), j.enter(TestMX))
	}
	return no(TestMX, "The MX entry of %s names %s, so its email goes there. If people have addresses there, keep it and "+
		"give your agents another domain as `email.domain`. If not, put this in its place: %s", j.Domain,
		words.AndMore(others, named), j.enter(TestMX))
}

// is reports whether name, as the DNS has it, is host.
func (judge) is(name, host string) bool {
	return strings.EqualFold(strings.TrimSuffix(name, "."), host)
}

// shown is a name off the DNS as a sentence repeats it.
func shown(name string) words.Said {
	domain, err := mailtext.ParseDomain(strings.TrimSuffix(name, "."))
	if err != nil {
		return "something that is no name"
	}
	return words.Said(domain)
}

// Named is w with only those of its addresses that Server points to, or Outgoing where that is
// another one, if it points to any of them. Of several servers that can take email it leaves the
// ones that somebody chose, and the entries then list no other.
func Named(ctx context.Context, w Want, dns mailproof.Resolver) Want {
	j := judge{Want: w.whole(), dns: dns}
	if at, err := j.points(ctx, j.Outgoing); err == nil {
		if ours := both(w.Addresses, at); len(ours) > 0 {
			w.Addresses = ours
		}
	}
	return w
}

func both(some, others []netip.Addr) (in []netip.Addr) {
	for _, a := range some {
		if slices.Contains(others, a) {
			in = append(in, a)
		}
	}
	return in
}

// points is the IPv4 addresses that name points to, none where it has none.
func (j judge) points(ctx context.Context, name string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	found, err := j.dns.LookupNetIP(ctx, "ip4", strings.TrimSuffix(name, ".")+".")
	if err != nil && !isNone(err) {
		return nil, err
	}
	at := make([]netip.Addr, 0, len(found))
	for _, a := range found {
		at = append(at, a.Unmap())
	}
	return at, nil
}

// lead is where name points to. Where that says nothing of who is there, it is settled by the
// answer to [TestA].
func (j judge) lead(ctx context.Context, name string) (at []netip.Addr, settled *Led) {
	at, err := j.points(ctx, name)
	inside := slices.IndexFunc(at, func(a netip.Addr) bool { return !httpx.Public(a) })
	switch {
	case err != nil:
		return nil, &Led{MailTest: silent(TestA, "the address of "+name), Unheard: true}
	case inside >= 0:
		return nil, &Led{At: at, MailTest: cantTell(TestA, "The DNS servers that this server asks say that %s points to %s, an address "+
			"inside a network, where nobody outside finds it. If the entry says so, enter the public address in its place. If only a DNS "+
			"server of your own does, have it say what the world is told.", name, at[inside])}
	}
	return at, nil
}

// behindAProxy is for whoever has made the very entry that is asked for. Some providers of DNS
// put a proxy for web pages before each address by themselves, which takes no email.
const behindAProxy = "If it is there already, a proxy hides it, which your DNS provider puts before addresses: turn that off for this name."

// behindABalancer is for whoever has a load balancer there. THE ENTRY THAT IS ASKED FOR WOULD LEAD THE COMPANY'S
// EMAIL PAST IT, and nobody here can tell such a balancer from somebody else's server.
const behindABalancer = "If a load balancer is there that brings the email here, leave that entry as it is, and write the name of " +
	"the address that this server sends from as `email.outgoing_name`."

// a is whether the mail server's name leads to it.
func (j judge) a(ctx context.Context) coord.MailTest {
	if j.apart() {
		return j.bothNames(ctx)
	}
	at, settled := j.lead(ctx, j.Server)
	ours := both(j.Addresses, at)
	others := slices.DeleteFunc(slices.Clone(at), func(a netip.Addr) bool { return slices.Contains(ours, a) })
	switch {
	case settled != nil:
		return settled.MailTest
	case len(at) == 0 && len(j.Addresses) == 0:
		return no(TestA, "%s has no A entry, so nobody finds your mail server. Enter one with this server's public IPv4 "+
			"address, which its host shows you: `A %s ADDRESS`", j.Server, j.Server)
	case len(at) == 0:
		return no(TestA, "%s has no A entry, so nobody finds your mail server. Enter: %s", j.Server, j.enter(TestA))
	case len(j.Addresses) == 0:
		return cantTell(TestA, "%s points to %s. Whether that is your mail server can be said once Crewlet knows the "+
			"address it has.", j.Server, said(at))
	case len(ours) == 0 && j.Relay != "":
		return no(TestA, "%s points to %s, and your mail server is at %s, so nobody's email finds your agents. Put this in its "+
			"place: %s. %s %s", j.Server, said(at), said(j.Addresses), j.enter(TestA), behindAProxy, behindABalancer)
	case len(ours) == 0:
		return no(TestA, "%s points to %s, and your agents' email is sent from %s. Large mail servers want the two to be "+
			"one. Put this in its place: %s. %s %s", j.Server, said(at), said(j.Addresses), j.enter(TestA), behindAProxy, behindABalancer)
	case len(others) > 0:
		// NO FAULT FOR CERTAIN: another mail server of the company's may be down.
		return yes(TestA, "%s points to %s. It points to %s too, where a share of the email to your agents goes. Delete that "+
			"entry unless a mail server of yours is there.", j.Server, said(ours), said(others))
	}
	return yes(TestA, "%s points to %s.", j.Server, said(ours))
}

// bothNames is whether the name that email comes in at leads anywhere, and the one that it leaves by to
// each address it leaves from. THAT ONE HAS TO LEAD BACK: large mail servers look up the name of
// an address, and then the address of that name (RFC 1912, section 2.1).
func (j judge) bothNames(ctx context.Context) coord.MailTest {
	at, settled := j.lead(ctx, j.Server)
	switch {
	case settled != nil:
		return settled.MailTest
	case len(at) == 0:
		return no(TestA, noLoadBalancer, j.Server, j.Server)
	case j.Relay != "":
		return yes(TestA, "%s points to %s.", j.Server, said(at))
	}
	from := j.sends()
	back, settled := j.lead(ctx, j.Outgoing)
	missing := slices.DeleteFunc(slices.Clone(from), func(a netip.Addr) bool { return slices.Contains(back, a) })
	switch {
	case settled != nil:
		return settled.MailTest
	case len(from) == 0:
		return cantTell(TestA, "%s points to %s. Whether %s points to where your agents' email leaves from can be said once Crewlet "+
			"knows that address.", j.Server, said(at), j.Outgoing)
	case len(missing) > 0:
		return no(TestA, "Your agents' email is sent from %s by the name %s, which doesn't point there, and large mail servers look "+
			"whether it does. Enter: `A %s %s`. %s", said(from), j.Outgoing, j.Outgoing, missing[0], behindAProxy)
	}
	return yes(TestA, "%s points to %s, and %s to %s, which your agents' email is sent from.", j.Server, said(at), j.Outgoing, said(from))
}

// noLoadBalancer is what somebody hears whose mail server's name leads nowhere, and whose load balancer
// alone knows where it should.
const noLoadBalancer = "%s has no A entry, so nobody finds your mail server. Enter one with the public IPv4 address that email comes " +
	"in at, which your load balancer or the host of it shows you: `A %s ADDRESS`"

// Led is whether Server points to the server that asks, and what a DNS server said of that.
type Led struct {
	coord.MailTest
	// At is where it points to, none where it points nowhere or no DNS server answered, which
	// is Unheard.
	At      []netip.Addr
	Unheard bool
}

// Here is whether Server points to the server that asks, which is at the Addresses of w. Of
// several servers each asks it for itself, and most of them may be no mail server. Where email
// leaves by another name nobody here knows the address that it comes in at, and then it is
// whether Server points anywhere on the internet. It takes no Key.
func Here(ctx context.Context, w Want, dns mailproof.Resolver) Led {
	j := judge{Want: w.whole(), dns: dns, entries: leads(w.whole())}
	at, settled := j.lead(ctx, j.Server)
	if settled != nil {
		return *settled
	}
	return Led{MailTest: j.here(at), At: at}
}

// here is that answer where Server points to at.
func (j judge) here(at []netip.Addr) coord.MailTest {
	switch ours := both(j.Addresses, at); {
	case j.apart() && len(at) == 0:
		return no(TestA, noLoadBalancer, j.Server, j.Server)
	case j.apart():
		return yes(TestA, "%s points to %s. Whether email comes from there to this server only one that arrives shows, since it leaves "+
			"from another address (`email.outgoing_name`).", j.Server, said(at))
	case len(at) == 0 && len(j.Addresses) == 0:
		return no(TestA, "%s has no A entry, so nobody finds a mail server. If this server is to be it, enter one with its "+
			"public IPv4 address, which its host shows you: `A %s ADDRESS`", j.Server, j.Server)
	case len(at) == 0:
		return no(TestA, "%s has no A entry, so nobody finds a mail server. If this server is to be it, enter: %s",
			j.Server, j.enter(TestA))
	case len(j.Addresses) == 0:
		return cantTell(TestA, "%s points to %s. Whether that is this server can't be said: none of its network cards has a "+
			"public address, and no mail server outside has told it which one it is seen at. %s", j.Server, said(at), behindABalancer)
	case len(ours) == 0:
		return no(TestA, "%s points to %s, and this server is %s, so your agents' email goes there and not here. If this server "+
			"is to be the mail server, put this in its place: %s. %s %s", j.Server, said(at), said(j.Addresses), j.enter(TestA),
			behindAProxy, behindABalancer)
	default:
		return yes(TestA, "%s points to this server, %s.", j.Server, said(ours))
	}
}

// said is addresses as a sentence says them.
func said(addresses []netip.Addr) string {
	out := make([]words.Said, 0, len(addresses))
	for _, a := range addresses {
		out = append(out, words.Said(a.String()))
	}
	return words.AndMore(out, named)
}

// reverse is whether each address has the name that the server says of itself.
func (j judge) reverse(ctx context.Context) coord.MailTest {
	const where = "Set it to %s where you rent the server: its console calls it reverse DNS, rDNS or PTR."
	if j.Relay != "" {
		return yes(TestReverse, "Your agents' email leaves from your relay, %s, so nobody looks at the reverse name of this server.",
			j.Relay)
	}
	from := j.sends()
	if len(from) == 0 {
		return cantTell(TestReverse, "The reverse name belongs to the address that this server sends from, which Crewlet "+
			"doesn't know yet.")
	}
	unsaid := ""
	for _, address := range from {
		names, err := j.names(ctx, address)
		switch {
		case err != nil && !isNone(err):
			unsaid = address.String()
		case len(names) == 0:
			return no(TestReverse, "%s has no reverse name, and large mail servers take no email from such an address. "+where,
				address, j.Outgoing)
		case !slices.ContainsFunc(names, func(name string) bool { return j.is(name, j.Outgoing) }):
			has := make([]words.Said, 0, len(names))
			for _, name := range names {
				has = append(has, shown(name))
			}
			return no(TestReverse, "The reverse name of %s is %s, and the server says that it is %s: large mail servers take "+
				"that for a sign of spam. "+where, address, words.AndMore(has, named), j.Outgoing, j.Outgoing)
		}
	}
	if unsaid != "" {
		return silent(TestReverse, "the reverse name of "+unsaid)
	}
	return yes(TestReverse, "The reverse name of %s is %s.", said(from), j.Outgoing)
}

func (j judge) names(ctx context.Context, address netip.Addr) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	return j.dns.LookupAddr(ctx, address.String())
}

// caa is whether anything says who may issue a certificate for the domain. WHAT SOMEBODY HAS
// THERE IS RIGHT: a company with a web page at the domain names its own authority.
func (j judge) caa(ctx context.Context) coord.MailTest {
	dns, asks := j.dns.(authorities)
	if !asks {
		return cantTell(TestCAA, "Nobody was asked about the CAA entry of %s.", j.Domain)
	}
	ctx, cancel := context.WithTimeout(ctx, aQuestion)
	defer cancel()
	switch has, err := dns.HasCAA(ctx, j.Domain+"."); {
	case err != nil:
		return silent(TestCAA, "the CAA entry of "+j.Domain)
	case has:
		return yes(TestCAA, "A CAA entry says who may issue certificates for %s.", j.Domain)
	}
	return no(TestCAA, "This is advice, and nothing waits for it. An agent reads postmaster@%s, where a certificate authority may "+
		"send the code that proves whose the domain is, until March 2028. Whoever talks the agent into passing it on gets a "+
		"certificate in your name. Forbid them all: %s. If you have a web page there, name your own authority instead.",
		j.Domain, j.enter(TestCAA))
}
