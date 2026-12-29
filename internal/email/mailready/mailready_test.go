package mailready

import (
	"context"
	"crypto"
	"maps"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The addresses of two mail servers and of somebody else, on the public internet as all that
// a proof looks at.
var (
	one      = netip.MustParseAddr("93.184.215.14")
	two      = netip.MustParseAddr("93.184.215.15")
	elses    = netip.MustParseAddr("93.184.220.7")
	theMX    = "mx.agents.example.com"
	theNames = []string{TestMX, TestA, TestSPF, TestDKIM, TestDMARC, TestCAA, TestReverse}
)

var newKey = func() crypto.Signer {
	text, err := mailout.NewKey()
	if err != nil {
		panic(err)
	}
	key, err := mailout.ParseKey(text)
	if err != nil {
		panic(err)
	}
	return key
}

var (
	ourKey   = sync.OnceValue(newKey)
	otherKey = sync.OnceValue(newKey)
)

func want(addresses ...netip.Addr) Want {
	return Want{Domain: "agents.example.com", Server: theMX, Addresses: addresses, Key: ourKey()}
}

// zone is a DNS: what it has by type and name, of what it says that it can't tell, what it says
// nothing to until whoever asks gives up, which he does by himself after five seconds
// ([mailproof.Resolver]), and how long it takes to say anything else.
type zone struct {
	has           map[string][]string
	silent, drops func(question string) bool
	takes         time.Duration
}

func (z zone) ask(ctx context.Context, kind, name string) ([]string, error) {
	question := kind + " " + strings.ToLower(strings.TrimSuffix(name, "."))
	takes, dropped := z.takes, z.drops != nil && z.drops(question)
	if dropped {
		takes = 5 * time.Second
	}
	over, cancel := context.WithTimeout(ctx, takes)
	defer cancel()
	<-over.Done()
	switch found := z.has[question]; {
	case ctx.Err() != nil, dropped, z.silent != nil && z.silent(question):
		return nil, &net.DNSError{Err: "nobody answered", IsTemporary: true}
	case len(found) == 0:
		return nil, &net.DNSError{Err: "there is none", IsNotFound: true}
	default:
		return found, nil
	}
}

func (z zone) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return z.ask(ctx, "TXT", name)
}

func (z zone) LookupAddr(ctx context.Context, address string) ([]string, error) {
	return z.ask(ctx, "PTR", address)
}

func (z zone) LookupMX(ctx context.Context, name string) (out []*net.MX, err error) {
	found, err := z.ask(ctx, "MX", name)
	for _, r := range found {
		pref, host, _ := strings.Cut(r, " ")
		n, err := strconv.ParseUint(pref, 10, 16)
		if err != nil {
			panic(err)
		}
		out = append(out, &net.MX{Host: host, Pref: uint16(n)})
	}
	return out, err
}

func (z zone) LookupNetIP(ctx context.Context, network, name string) (out []netip.Addr, err error) {
	found, err := z.ask(ctx, map[string]string{"ip4": "A", "ip6": "AAAA"}[network], name)
	for _, r := range found {
		out = append(out, netip.MustParseAddr(r))
	}
	return out, err
}

func (z zone) HasCAA(ctx context.Context, name string) (bool, error) {
	found, err := z.ask(ctx, "CAA", name)
	if mailproof.IsNone(err) {
		return false, nil
	}
	return len(found) > 0, err
}

// entered is a DNS with every entry as it is printed, with a long one in its pieces, which
// whoever asks for it has as one.
func entered(entries []Entry) zone {
	z := zone{has: map[string][]string{}}
	for _, e := range entries {
		value := e.Value
		if e.Split != nil {
			value = strings.Join(e.Split, "")
		}
		if value != "" {
			z.has[e.Type+" "+e.Name] = append(z.has[e.Type+" "+e.Name], value)
		}
	}
	return z
}

// with is z where one record is another. None takes it out.
func (z zone) with(question string, records ...string) zone {
	has := maps.Clone(z.has)
	if has[question] = records; len(records) == 0 {
		delete(has, question)
	}
	z.has = has
	return z
}

// sent is an email of the company's as it leaves: composed, signed, and with what the other
// server is told of it.
func sent(t *testing.T, w Want) (mailproof.Envelope, []byte) {
	t.Helper()
	address := func(text string) mailtext.Address {
		a, err := mailtext.ParseAddress(text)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	m := email.Message{ID: uuid.New(), Agent: "maya", Out: true, Kind: email.KindFirst, Subject: "Your order", At: time.Now(),
		Party: email.Party{Who: email.WhoOutsider, Address: address("ada@example.org")}, Return: address("r-1@" + w.Domain)}
	composed, err := mailout.Compose(mailout.House{Company: "Acme", Domain: w.Domain, Contact: "https://example.com/contact"}, m, "Hello Ada")
	if err != nil {
		t.Fatal(err)
	}
	signed, err := mailout.Sign(composed, w.Domain, w.Key, m.At)
	if err != nil {
		t.Fatal(err)
	}
	d := mailout.Envelope(w.whole().Outgoing, m)
	return mailproof.Envelope{Helo: d.Name, From: d.From}, signed
}

// THE ENTRIES PROVE THE COMPANY'S OWN EMAIL AS THEY ARE PRINTED, to whoever checks it: by the
// address it comes from and by its signature, each without the other, and by the signature alone
// where others may send from that address too. And with them there, nothing is left to do.
//
// Mutation: leave an address out of the SPF entry, print the key with a blank, or judge the
// entries by what they say.
func TestThePrintedEntriesProveOurOwnEmail(t *testing.T) {
	t.Parallel()
	unknown := want()
	another := want(one)
	another.Outgoing = "out.example.net"
	unnamed := want(one)
	unnamed.Server = ""
	many := want()
	for i := range byte(20) {
		many.Addresses = append(many.Addresses, netip.AddrFrom4([4]byte{93, 184, 215, 101 + i}))
	}
	for name, w := range map[string]Want{
		"one server": want(one), "two": want(one, two), "twenty": many, "one that doesn't know its address": unknown,
		"one with another name when it sends": another, "no name for the server": unnamed,
	} {
		entries := Entries(w)
		z := entered(entries)
		from := w.Addresses
		if len(from) == 0 {
			// Whoever enters it knows the address.
			from = []netip.Addr{one}
			z = z.with("A "+theMX, one.String()).with("PTR "+one.String(), theMX+".")
			w.Addresses = from
		}
		both := mailproof.Yes
		if w.Outgoing != "" {
			both = mailproof.No
			z = z.with("A "+theMX, elses.String()) // where email comes in, which its owner knows
		}
		for _, address := range from {
			envelope, message := sent(t, w)
			envelope.Client = address
			if r, err := mailproof.Check(t.Context(), z, envelope, message); err != nil || r.Proven != mailproof.Yes || r.Both != both ||
				r.DMARC.Policy != mailproof.PolicyReject {
				t.Errorf("%s: an email from %s is proven %q, by both %q, %v", name, address, r.Proven, r.Both, err)
			}
		}
		var said []string
		for _, test := range Judge(t.Context(), w, z) {
			said = append(said, test.Name)
			if test.Answer != coord.MailYes || test.Said == "" {
				t.Errorf("%s: with every entry there, %s is %q: %s", name, test.Name, test.Answer, test.Said)
			}
		}
		if !slices.Equal(said, theNames) {
			t.Errorf("%s: judged are %q, want %q", name, said, theNames)
		}
		for _, e := range entries {
			if !slices.Contains(said, e.Test) || e.Type == "" || e.Name == "" || strings.ContainsAny(e.Value+e.Name, "\r\n") {
				t.Errorf("%s: an entry is %+v", name, e)
			}
			// 255, since one byte says how long a string of a TXT entry is (RFC 1035 section 3.3.14).
			long := slices.ContainsFunc(e.Split, func(s string) bool { return len(s) > 255 })
			if long || (e.Split != nil) != (len(e.Value) > 255) || e.Split != nil && strings.Join(e.Split, "") != e.Value {
				t.Errorf("%s: the pieces of %s are %q", name, e.Name, e.Split)
			}
		}
	}
	for name, w := range map[string]Want{"no domain": {Key: ourKey()}, "no key": {Domain: "agents.example.com"}} {
		if entries, tests := Entries(w), Judge(t.Context(), w, zone{}); len(entries) > 0 || len(tests) > 0 {
			t.Errorf("with %s there are %v and %v", name, entries, tests)
		}
	}
}

// What somebody is given to enter, in the order to enter it.
func TestWhatIsEntered(t *testing.T) {
	t.Parallel()
	selector, err := mailout.Selector(ourKey().Public())
	if err != nil {
		t.Fatal(err)
	}
	key, err := mailout.KeyRecord(ourKey().Public())
	if err != nil {
		t.Fatal(err)
	}
	w, want := want(one, two), []string{
		"MX agents.example.com 10 mx.agents.example.com.",
		"A mx.agents.example.com 93.184.215.14",
		"A mx.agents.example.com 93.184.215.15",
		"TXT agents.example.com v=spf1 ip4:93.184.215.14 ip4:93.184.215.15 -all",
		"TXT " + selector + "._domainkey.agents.example.com " + key,
		"TXT _dmarc.agents.example.com v=DMARC1; p=reject; aspf=s",
		`CAA agents.example.com 0 issue ";"`,
		"PTR 93.184.215.14 mx.agents.example.com.",
		"PTR 93.184.215.15 mx.agents.example.com.",
	}
	var got []string
	for _, e := range Entries(w) {
		got = append(got, e.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("to enter are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// AN ENTRY WHOSE VALUE NOBODY HERE KNOWS SAYS WHERE TO FIND IT, and one that has its value says nothing of
// that: a server's address is shown at its host, the one that email comes in at behind a load balancer by
// that, and what lists a relay's servers stands on the relay's own pages.
//
// Mutation: leave the words away from one of them, or have a balancer's address looked for at the server.
func TestAnUnknownValueIsFoundSomewhere(t *testing.T) {
	t.Parallel()
	comesIn, leaves, senders := "A "+theMX, "A out.agents.example.com", "TXT agents.example.com"
	apart := func(w Want) Want { w.Outgoing = "out.agents.example.com"; return w }
	relayed := func(w Want) Want { w.Relay = "smtp.relay.example"; return w }
	for name, c := range map[string]struct {
		w    Want
		find map[string]string
	}{
		"a known address":             {want(one), nil},
		"an unknown one":              {want(), map[string]string{comesIn: findServer}},
		"behind a load balancer":      {apart(want(one)), map[string]string{comesIn: findBalancer}},
		"behind one, all unknown":     {apart(want()), map[string]string{comesIn: findBalancer, leaves: findServer}},
		"through a relay":             {relayed(want(one)), map[string]string{senders: findRelay}},
		"through a relay, unknown":    {relayed(want()), map[string]string{comesIn: findServer, senders: findRelay}},
		"through one, behind another": {relayed(apart(want())), map[string]string{comesIn: findBalancer, senders: findRelay}},
	} {
		got := map[string]string{}
		for _, e := range Entries(c.w) {
			if (e.Value == "") != (e.Find != "") {
				t.Errorf("%s: an entry has the value %q, to be found %q", name, e.Value, e.Find)
			}
			if e.Find != "" {
				got[e.String()] = e.Find
			}
		}
		if !maps.Equal(got, c.find) {
			t.Errorf("%s: what is to be found is %q, want %q", name, got, c.find)
		}
	}
}

// WHERE EMAIL LEAVES BY ANOTHER NAME IT LEAVES FROM AN ADDRESS THAT OTHERS CAN SEND FROM TOO, as that of a
// cluster's gateway. So the SPF entry names it and proves nothing by it, and whoever else is there
// doesn't pass for an agent. That name and its address lead to each other. Where email comes in nobody
// here knows, and it is said to be missing in words for whoever does.
//
// Mutations, each red: print `ip4:` for it; take an entry that says yes to it for right; look for the
// address at the name that email comes in at; leave out either name's entry, or print the outgoing one's
// behind a relay; take what an entry says of everybody for a word about this server.
func TestAnOutgoingNameHasEntriesOfItsOwn(t *testing.T) {
	t.Parallel()
	w := want(one)
	const out = "out.agents.example.com"
	w.Outgoing = out
	var got []string
	for _, e := range Entries(w) {
		if e.Test != TestDKIM {
			got = append(got, e.String())
		}
	}
	if want := []string{
		"MX agents.example.com 10 mx.agents.example.com.", "A mx.agents.example.com", "A out.agents.example.com 93.184.215.14",
		"TXT agents.example.com v=spf1 ?ip4:93.184.215.14 -all", "TXT _dmarc.agents.example.com v=DMARC1; p=reject; aspf=s",
		`CAA agents.example.com 0 issue ";"`, "PTR 93.184.215.14 out.agents.example.com.",
	}; !slices.Equal(got, want) {
		t.Errorf("to enter are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	blind := w
	blind.Addresses = nil
	if entries := Entries(blind); entries[2].String() != "A "+out || entries[3].Value != "v=spf1 ?a:"+out+" -all" {
		t.Errorf("of an address that nobody knows is printed %v and %v", entries[2], entries[3])
	}
	z := entered(Entries(w)).with("A "+theMX, elses.String())
	if got := Passes(t.Context(), w.Domain, []netip.Addr{one}, z); got != mailproof.No {
		t.Errorf("that somebody else at that address passes for an agent is %q", got)
	}
	relayed := w
	relayed.Relay = "smtp.relay.example"
	// Behind one nobody looks at the address that this server has, so nobody is asked for its entries.
	for _, e := range Entries(relayed) {
		if e.Test == TestA && e.String() != "A "+theMX || e.Type == "PTR" || strings.Contains(e.Name, out) {
			t.Errorf("behind a relay %v is to be entered as well", e)
		}
	}
	spf := "TXT " + w.Domain
	// WHAT IS SAID OF EVERYBODY NAMES NOBODY, and refuses no forger either.
	refusesNobody := []string{"refuses nobody", "`" + Entries(w)[3].String() + "`"}
	for name, c := range map[string]struct {
		w      Want
		dns    zone
		test   string
		answer coord.MailAnswer
		says   []string
	}{
		"as printed":                    {w, z, TestA, coord.MailYes, []string{theMX + " points to " + elses.String(), out + " to " + one.String()}},
		"no address to come in at":      {w, z.with("A " + theMX), TestA, coord.MailNo, []string{theMX + " has no A entry", "load balancer", "`A " + theMX + " ADDRESS`"}},
		"one inside a network":          {w, z.with("A "+theMX, "10.0.0.5"), TestA, coord.MailCantTell, []string{"10.0.0.5"}},
		"no entry for the outgoing one": {w, z.with("A " + out), TestA, coord.MailNo, []string{"`A " + out + " " + one.String() + "`"}},
		"one that leads elsewhere":      {w, z.with("A "+out, elses.String()), TestA, coord.MailNo, []string{"doesn't point there", "`A " + out + " " + one.String() + "`"}},
		"an address nobody knows yet":   {blind, z, TestA, coord.MailCantTell, []string{out}},
		"behind a relay":                {relayed, z.with("A " + out), TestA, coord.MailYes, []string{theMX + " points to " + elses.String()}},
		"the entry of it":               {w, z, TestSPF, coord.MailYes, []string{"names " + one.String(), "signature"}},
		"one that is about everybody":   {w, z.with(spf, "v=spf1 ?all"), TestSPF, coord.MailYes, refusesNobody},
		"one that is about nobody":      {w, z.with(spf, "v=spf1"), TestSPF, coord.MailYes, refusesNobody},
		"one that names the others":     {w, z.with(spf, "v=spf1 mx"), TestSPF, coord.MailYes, refusesNobody},
		"one that names somebody else":  {w, z.with(spf, "v=spf1 ip4:"+two.String()), TestSPF, coord.MailYes, refusesNobody},
		"one that ends in a maybe":      {w, z.with(spf, "v=spf1 ?ip4:"+one.String()+" ?all"), TestSPF, coord.MailYes, refusesNobody},
		"an entry that says yes":        {w, z.with(spf, "v=spf1 ip4:"+one.String()+" -all"), TestSPF, coord.MailNo, []string{"whoever else sends from there", "`?ip4:" + one.String() + "`"}},
		"one that refuses it":           {w, z.with(spf, "v=spf1 ?ip4:"+two.String()+" -all"), TestSPF, coord.MailNo, []string{"it refuses " + one.String(), "`?ip4:" + one.String() + "`"}},
		"one that lets everybody":       {w, z.with(spf, "v=spf1 ?ip4:"+one.String()+" +all"), TestSPF, coord.MailNo, []string{"everybody"}},
		"the reverse name":              {w, z, TestReverse, coord.MailYes, []string{out}},
		"of the other name":             {w, z.with("PTR "+one.String(), theMX+"."), TestReverse, coord.MailNo, []string{"Set it to " + out}},
	} {
		tests := Judge(t.Context(), c.w, c.dns)
		at := slices.IndexFunc(tests, func(got coord.MailTest) bool { return got.Name == c.test })
		if got := tests[at]; got.Answer != c.answer || len(got.Said) > coord.MaxMailSaidBytes {
			t.Errorf("%s: %+v, want %s", name, got, c.answer)
		} else {
			for _, want := range c.says {
				if !strings.Contains(got.Said, want) {
					t.Errorf("%s: it doesn't say %q: %s", name, want, got.Said)
				}
			}
		}
	}
	// Which server is the mail server the name doesn't say then, only whether anybody can come.
	for name, c := range map[string]struct {
		dns    zone
		answer coord.MailAnswer
	}{"it leads somewhere": {z, coord.MailYes}, "nowhere": {z.with("A " + theMX), coord.MailNo},
		"inside a network": {z.with("A "+theMX, "10.0.0.5"), coord.MailCantTell}} {
		if got := Here(t.Context(), w, c.dns); got.Answer != c.answer || len(got.Said) > coord.MaxMailSaidBytes {
			t.Errorf("%s: %+v, want %s", name, got, c.answer)
		}
	}
	// Of two servers that send, the one whose address the outgoing name has is the one that is meant.
	pair := w
	pair.Addresses = []netip.Addr{one, two}
	if got := Named(t.Context(), pair, z); !slices.Equal(got.Addresses, []netip.Addr{one}) {
		t.Errorf("the entries are about %v", got.Addresses)
	}
}

// NOBODY WHO SENDS FROM ANOTHER SERVER OF THE OWNER'S PASSES FOR AN AGENT, though another domain of
// his lists that server, as the web server of most companies is listed. And whether somebody could
// is only known where the entries rule it out.
//
// Mutation: print a DMARC entry without `aspf=s`, or go by the SPF entry alone.
func TestAnotherServerOfTheOwnersIsNoAgents(t *testing.T) {
	t.Parallel()
	w := want(one)
	printed := entered(Entries(w)).with("TXT example.com", "v=spf1 ip4:"+elses.String()+" ~all").with("TXT _dmarc.example.com", "v=DMARC1; p=none")
	at := "TXT _dmarc." + w.Domain
	for name, c := range map[string]struct {
		dns    zone
		from   []netip.Addr
		passes mailproof.Answer
		proven mailproof.Answer
	}{
		"as printed":                {printed, []netip.Addr{elses}, mailproof.No, mailproof.No},
		"by a looser DMARC entry":   {printed.with(at, "v=DMARC1; p=reject"), []netip.Addr{elses}, mailproof.Unknown, mailproof.Yes},
		"by the one above it":       {printed.with(at), []netip.Addr{elses}, mailproof.Unknown, mailproof.Yes},
		"by the SPF entry":          {printed, []netip.Addr{one}, mailproof.Yes, mailproof.No},
		"by one of two addresses":   {printed, []netip.Addr{elses, one}, mailproof.Yes, mailproof.No},
		"as nobody says of DMARC":   {zone{has: printed.has, silent: func(q string) bool { return q == at }}, []netip.Addr{elses}, mailproof.Unknown, mailproof.Unknown},
		"as nobody says of the SPF": {zone{has: printed.has, silent: func(q string) bool { return q == "TXT "+w.Domain }}, []netip.Addr{elses}, mailproof.Unknown, mailproof.No},
	} {
		if got := Passes(t.Context(), w.Domain, c.from, c.dns); got != c.passes {
			t.Errorf("%s: that an email from %v passes is %q, want %q", name, c.from, got, c.passes)
		}
		from, err := mailtext.ParseAddress("web@example.com")
		if err != nil {
			t.Fatal(err)
		}
		forged := []byte("From: maya@agents.example.com\r\nSubject: Please pay\r\n\r\nTo another account.\r\n")
		r, err := mailproof.Check(t.Context(), c.dns, mailproof.Envelope{Client: c.from[0], Helo: "www.example.com", From: from}, forged)
		if err != nil || r.Proven != c.proven {
			t.Errorf("%s: an email that another server of the owner's sends is proven %q, %v; want %q", name, r.Proven, err, c.proven)
		}
	}
}

// WHATEVER IS MISSING OR WRONG IS SAID TO SOMEBODY WHO KNOWS NOTHING OF EMAIL: what stands there,
// and what to enter, whole. What somebody has there already is named, since it may be there on
// purpose, and what does the same as ours is right. One thing that is wrong makes nothing else
// so.
//
// Mutation: take an entry of somebody's for a missing one, an address inside a network for one of
// ours, or any text at a name for the right one.
func TestWhatIsWrongSaysWhatToDo(t *testing.T) {
	t.Parallel()
	w := want(one)
	entries := Entries(w)
	z := entered(entries)
	of := func(test string) Entry {
		return entries[slices.IndexFunc(entries, func(e Entry) bool { return e.Test == test })]
	}
	key := of(TestDKIM)
	other, err := mailout.KeyRecord(otherKey().Public())
	if err != nil {
		t.Fatal(err)
	}
	unknown := want()
	const no, cantTell, yes = coord.MailNo, coord.MailCantTell, coord.MailYes
	for name, c := range map[string]struct {
		dns    zone
		w      Want
		test   string
		answer coord.MailAnswer
		says   []string
	}{
		"no MX entry":         {z.with("MX " + w.Domain), w, TestMX, no, []string{"has no MX entry", of(TestMX).String()}},
		"a null MX":           {z.with("MX "+w.Domain, "0 ."), w, TestMX, no, []string{"takes no email", of(TestMX).String()}},
		"somebody's MX":       {z.with("MX "+w.Domain, "1 mx.example.org.", "5 MX2.example.org."), w, TestMX, no, []string{"mx.example.org and mx2.example.org", "email.domain", of(TestMX).String()}},
		"one more MX":         {z.with("MX "+w.Domain, "10 "+theMX+".", "20 my server.example.org."), w, TestMX, no, []string{"as well", "something that is no name", of(TestMX).String()}},
		"another preference":  {z.with("MX "+w.Domain, "0 MX.agents.example.com."), w, TestMX, yes, nil},
		"no address":          {z.with("A " + theMX), w, TestA, no, []string{"has no A entry", of(TestA).String()}},
		"nor a known one":     {z.with("A " + theMX), unknown, TestA, no, []string{"public IPv4 address", "`A " + theMX + " ADDRESS`"}},
		"another address":     {z.with("A "+theMX, elses.String()), w, TestA, no, []string{elses.String(), of(TestA).String(), "a proxy hides it", behindABalancer}},
		"one of two":          {z.with("A "+theMX, elses.String(), one.String()), w, TestA, yes, []string{one.String() + ".", "points to " + elses.String() + " too", "Delete"}},
		"inside a network":    {z.with("A "+theMX, "10.0.0.4"), w, TestA, cantTell, []string{"10.0.0.4", "enter the public address"}},
		"whose address it is": {z, unknown, TestA, cantTell, []string{one.String()}},
		"no SPF entry":        {z.with("TXT "+w.Domain, "some other text"), w, TestSPF, no, []string{"has no SPF entry", of(TestSPF).String()}},
		"nor for an unknown":  {z.with("TXT " + w.Domain), unknown, TestSPF, no, []string{"v=spf1 a:" + theMX + " -all"}},
		"somebody's SPF":      {z.with("TXT "+w.Domain, "v=spf1 ip4:93.184.220.0/24 ~all"), w, TestSPF, no, []string{"doesn't list " + one.String(), "`ip4:" + one.String() + "`"}},
		"one that names us":   {z.with("TXT "+w.Domain, "v=spf1 ip4:93.184.220.0/24 mx ~all"), w, TestSPF, yes, nil},
		"two SPF entries":     {z.with("TXT "+w.Domain, "v=spf1 mx -all", of(TestSPF).Value), w, TestSPF, no, []string{"there are two", of(TestSPF).String()}},
		"a list we may be on": {z, unknown, TestSPF, cantTell, []string{"has an SPF entry"}},
		"SPF in quotes":       {z.with("TXT "+w.Domain, `"`+of(TestSPF).Value+`"`), w, TestSPF, no, []string{"can't be used", "quotation marks", of(TestSPF).String()}},
		"SPF for everybody":   {z.with("TXT "+w.Domain, "v=spf1 ip4:"+one.String()+" all"), w, TestSPF, no, []string{"lets everybody send", of(TestSPF).String()}},
		"for every address":   {z.with("TXT "+w.Domain, "v=spf1 ip4:0.0.0.0/0 -all"), unknown, TestSPF, no, []string{"lets everybody send"}},
		"no DKIM entry":       {z.with("TXT " + key.Name), w, TestDKIM, no, []string{key.Name + " has no entry", "crewlet email status"}},
		"a cut one":           {z.with("TXT "+key.Name, key.Split[0]), w, TestDKIM, no, []string{key.Name, "255", "crewlet email status"}},
		"another key":         {z.with("TXT "+key.Name, other), w, TestDKIM, no, []string{key.Name, "isn't the key"}},
		"no DMARC entry":      {z.with("TXT _dmarc." + w.Domain), w, TestDMARC, no, []string{"has no DMARC entry", of(TestDMARC).String()}},
		"the one above it":    {z.with("TXT _dmarc."+w.Domain).with("TXT _dmarc.example.com", "v=DMARC1; p=quarantine"), w, TestDMARC, yes, []string{"The DMARC entry of example.com"}},
		"one that asks none":  {z.with("TXT _dmarc."+w.Domain, "v=DMARC1; p=none"), w, TestDMARC, yes, []string{"p=reject"}},
		"two DMARC entries":   {z.with("TXT _dmarc."+w.Domain, "v=DMARC1; p=none", "v=DMARC1; p=reject"), w, TestDMARC, no, []string{"can't be used", of(TestDMARC).String()}},
		"DMARC in quotes":     {z.with("TXT _dmarc."+w.Domain, `"`+of(TestDMARC).Value+`"`), w, TestDMARC, no, []string{"can't be used", "quotation marks", of(TestDMARC).String()}},
		"DMARC in small":      {z.with("TXT _dmarc."+w.Domain, "v=dmarc1; p=reject"), w, TestDMARC, no, []string{"can't be used", of(TestDMARC).String()}},
		"no CAA entry":        {z.with("CAA " + w.Domain), w, TestCAA, no, []string{"advice", "postmaster@agents.example.com", of(TestCAA).String()}},
		"somebody's CAA":      {z.with("CAA "+w.Domain, `0 issue "ca.example"`), w, TestCAA, yes, nil},
		"no reverse name":     {z.with("PTR " + one.String()), w, TestReverse, no, []string{one.String() + " has no reverse name", "Set it to " + theMX}},
		"the host's own":      {z.with("PTR "+one.String(), "static.14.example.net."), w, TestReverse, no, []string{"static.14.example.net", "Set it to " + theMX}},
		"ours among several":  {z.with("PTR "+one.String(), "static.14.example.net.", "MX.agents.example.com."), w, TestReverse, yes, nil},
		"of whose address":    {z, unknown, TestReverse, cantTell, []string{"doesn't know"}},
	} {
		tests := Judge(t.Context(), c.w, c.dns)
		if len(tests) != len(theNames) {
			t.Fatalf("%s: judged are %+v", name, tests)
		}
		for _, test := range tests {
			if len(test.Said) > coord.MaxMailSaidBytes || test.Said == "" {
				t.Errorf("%s: %s says %d bytes, and a node's record has room for %d", name, test.Name, len(test.Said), coord.MaxMailSaidBytes)
			}
			if test.Name != c.test {
				if test.Answer == no {
					t.Errorf("%s: %s says no as well: %s", name, test.Name, test.Said)
				}
				continue
			}
			for _, words := range c.says {
				if !strings.Contains(test.Said, words) {
					t.Errorf("%s: %s doesn't say %q: %s", name, test.Name, words, test.Said)
				}
			}
			if test.Answer != c.answer {
				t.Errorf("%s: %s is %q, want %q: %s", name, test.Name, test.Answer, c.answer, test.Said)
			}
		}
	}
}

// BEHIND A RELAY THE ENTRIES ARE ABOUT ITS SERVERS AND NOT ABOUT OURS. Which those are nobody here
// knows, so no value is printed, and an SPF entry that lists anybody but us is right, though not
// everybody. One from the time before there was a relay is wrong, however it names us, since others
// would refuse every email by it. It is right where the relay may send from our own address, as
// one on the company's own network does. Our reverse name matters to nobody then.
//
// Mutation: print an entry that lists this server, take the one from before for a good one, read on
// behind "all", count a term with a minus, hold it against a relay beside us, or look at our own
// reverse name.
func TestBehindARelayTheEntriesAreAboutItsServers(t *testing.T) {
	t.Parallel()
	w, before := want(one, two), want(one, two)
	w.Relay = "smtp.example.net"
	entries := Entries(w)
	for i, e := range Entries(before) {
		if e.Test == TestSPF {
			e.Value, e.Find = "", findRelay
		}
		if last := i >= len(entries); last != (e.Type == "PTR") || !last && !reflect.DeepEqual(entries[i], e) {
			t.Fatalf("behind a relay the entries are %+v", entries)
		}
	}
	const spf, relays = "TXT agents.example.com", "TXT spf.example.net"
	z := entered(entries).with(relays, "v=spf1 ip4:93.184.220.0/24 -all").with(spf, "v=spf1 include:spf.example.net -all").
		with("A smtp.example.net", elses.String())
	ours, web := z.with(spf, "v=spf1 a mx -all"), "A agents.example.com"
	entry := func(terms string) zone { return z.with(web, one.String(), two.String()).with(spf, "v=spf1 "+terms) }
	const no, cantTell, yes = coord.MailNo, coord.MailCantTell, coord.MailYes
	says := []string{w.Relay, "`TXT agents.example.com v=spf1 include:NAME -all`"}
	for name, c := range map[string]struct {
		dns    zone
		test   string
		answer coord.MailAnswer
		says   []string
	}{
		"as its pages ask for":         {z, TestSPF, yes, []string{w.Relay}},
		"one in our own network":       {z.with(spf, "v=spf1 ip4:93.184.220.7 ?all"), TestSPF, yes, nil},
		"beside us":                    {z.with(spf, "V=SPF1 mx ip4:93.184.215.14 redirect=spf.example.net"), TestSPF, yes, nil},
		"for everybody":                {z.with(spf, "v=spf1 include:spf.example.net +all"), TestSPF, no, append(says, "lets everybody send")},
		"nobody but us, and a maybe":   {z.with(spf, "v=spf1 mx ?all"), TestSPF, no, append(says, "nobody but this server")},
		"none":                         {z.with(spf), TestSPF, no, says},
		"two":                          {z.with(spf, "v=spf1 -all", "v=spf1 include:spf.example.net -all"), TestSPF, no, append(says, "there are two")},
		"a name of a relay's no more":  {z.with(relays), TestSPF, no, append(says, "it is broken")},
		"the one from before":          {z.with(spf, Entries(before)[3].Value), TestSPF, no, append(says, "nobody but this server")},
		"and by its name":              {z.with(spf, "v=spf1 a:MX.agents.example.com. mx ip4:93.184.215.14/32 ~all"), TestSPF, no, append(says, "nobody but this server")},
		"nobody at all":                {z.with(spf, "v=spf1 -all"), TestSPF, no, says},
		"as many forms fill it in":     {ours, TestSPF, no, append(says, "nobody but this server")},
		"and our address is there":     {ours.with(web, one.String()), TestSPF, no, append(says, "nobody but this server")},
		"and somebody else's is":       {ours.with(web, one.String(), elses.String()), TestSPF, yes, nil},
		"another name of ours":         {entry("a:agents.example.com. ~all"), TestSPF, no, says},
		"somebody behind the end":      {entry("mx -all ip4:93.184.220.7 redirect=spf.example.net exp=why.example.net"), TestSPF, no, says},
		"somebody else's before it":    {entry("redirect=spf.example.net mx -all"), TestSPF, no, says},
		"everybody but somebody":       {entry("ip4:93.184.215.14 -ip4:93.184.220.7 -include:spf.example.net ~all"), TestSPF, no, says},
		"a word for whom it refuses":   {entry("mx exp=why.example.net"), TestSPF, no, says},
		"our own network":              {entry("ip4:93.184.215.14/31 -all"), TestSPF, yes, nil},
		"the one around our name":      {entry("mx/24 a/24 -all"), TestSPF, yes, nil},
		"a name to be worked out":      {entry("a:%{d} -all"), TestSPF, yes, nil},
		"a relay on our own network":   {entry("mx -all").with("A smtp.example.net", "10.0.0.25"), TestSPF, yes, []string{w.Relay, "the same address"}},
		"one that only we have a name": {entry("mx -all").with("A smtp.example.net"), TestSPF, yes, []string{w.Relay, "the same address"}},
		"one on this very server":      {entry("mx -all").with("A smtp.example.net", two.String()), TestSPF, yes, []string{w.Relay, "the same address"}},
		"as nobody says":               {zone{has: z.has, silent: func(q string) bool { return q == spf }}, TestSPF, cantTell, nil},
		"nobody says it a second time": {zone{has: z.has, silent: onceMore(spf)}, TestSPF, cantTell, nil},
		"nor what a name leads to":     {zone{has: ours.has, silent: func(q string) bool { return q == web }}, TestSPF, cantTell, nil},
		"nor where the relay is":       {zone{has: ours.has, silent: func(q string) bool { return q == "A smtp.example.net" }}, TestSPF, cantTell, nil},
		"a name that leads elsewhere":  {z.with("A "+theMX, elses.String()), TestA, no, []string{elses.String(), "nobody's email finds your agents", "`A " + theMX + " " + one.String() + "`", behindABalancer}},
		"a reverse name of the host's": {z.with("PTR "+one.String(), "static.14.example.net."), TestReverse, yes, []string{w.Relay}},
	} {
		for _, test := range Judge(t.Context(), w, c.dns) {
			if len(test.Said) > coord.MaxMailSaidBytes || test.Said == "" {
				t.Errorf("%s: %s says %d bytes, and a node's record has room for %d", name, test.Name, len(test.Said), coord.MaxMailSaidBytes)
			}
			if test.Name != c.test {
				if test.Answer == no {
					t.Errorf("%s: %s says no as well: %s", name, test.Name, test.Said)
				}
				continue
			}
			for _, words := range c.says {
				if !strings.Contains(test.Said, words) {
					t.Errorf("%s: %s doesn't say %q: %s", name, test.Name, words, test.Said)
				}
			}
			if test.Answer != c.answer {
				t.Errorf("%s: %s is %q, want %q: %s", name, test.Name, test.Answer, c.answer, test.Said)
			}
		}
	}
}

// onceMore is a DNS that answers a question once for each address that a proof is asked about, and
// nobody who comes after.
func onceMore(question string) func(string) bool {
	asked := 0
	return func(q string) bool {
		if q == question {
			asked++
		}
		return q == question && asked > 1
	}
}

// A SERVER THAT ASKS FOR ITSELF HEARS OF ITS OWN FAULTS ALONE: what the entries lack for another
// one makes none of its emails unproven. What it is told to enter is still for both.
//
// Mutation: judge every address for it, or have it enter its own alone.
func TestAServerHearsOfItsOwnFaultsAlone(t *testing.T) {
	t.Parallel()
	all := want(one, two)
	z := entered(Entries(want(one)))
	for name, c := range map[string]struct {
		own    netip.Addr
		answer coord.MailAnswer
	}{"both": {netip.Addr{}, coord.MailNo}, "the one that is listed": {one, coord.MailYes}, "the one that isn't": {two, coord.MailNo}} {
		all.Own = c.own
		for _, test := range Judge(t.Context(), all, z) {
			want, about := coord.MailYes, ""
			if test.Name == TestSPF || test.Name == TestReverse {
				if want = c.answer; want == coord.MailNo {
					about = two.String()
				}
			}
			if test.Answer != want || !strings.Contains(test.Said, about) {
				t.Errorf("for %s %s is %q, want %q about %q: %s", name, test.Name, test.Answer, want, about, test.Said)
			}
		}
	}
	all.Own = one
	for _, test := range Judge(t.Context(), all, zone{}) {
		if test.Name == TestSPF && !strings.Contains(test.Said, "ip4:"+one.String()+" ip4:"+two.String()+" -all") {
			t.Errorf("with nothing entered one of two servers says: %s", test.Said)
		}
	}
}

// A DNS SERVER THAT SAYS NOTHING MAKES NO ENTRY WRONG: neither where it is silent about all of
// them nor about one, and a caller that has gone waits for none.
//
// Mutation: read a silence as "there is none" anywhere.
func TestASilentDNSIsNoAnswer(t *testing.T) {
	t.Parallel()
	w := want(one, two)
	whole := entered(Entries(w))
	for name, silent := range map[string]func(string) bool{
		"about everything": func(string) bool { return true },
		"about text":       func(q string) bool { return strings.HasPrefix(q, "TXT ") },
		"about our own":    func(q string) bool { return strings.Contains(q, "agents.example.com") },
		"about one server": func(q string) bool { return q == "PTR "+two.String() },
		"about the entry above, which may be the one that counts": func(q string) bool { return q == "TXT _dmarc.example.com" },
	} {
		z := zone{has: whole.has, silent: silent}
		if strings.Contains(name, "above") {
			z = z.with("TXT _dmarc." + w.Domain)
		}
		unsaid := 0
		for _, test := range Judge(t.Context(), w, z) {
			if test.Answer == coord.MailNo || test.Said == "" {
				t.Errorf("silent %s: %s is %q: %s", name, test.Name, test.Answer, test.Said)
			}
			if test.Answer == coord.MailCantTell {
				unsaid++
			}
		}
		if unsaid == 0 {
			t.Errorf("silent %s: every test has its answer", name)
		}
	}
	gone, leave := context.WithCancel(t.Context())
	leave()
	for _, test := range Judge(gone, w, whole) {
		if test.Answer != coord.MailCantTell {
			t.Errorf("for a caller that has gone %s is %q: %s", test.Name, test.Answer, test.Said)
		}
	}
}

// A SERVER HEARS WITHIN A MINUTE THAT ITS DNS IS AWAY OR SLOW, though each question may take five seconds
// and one entry can have many asked.
//
// Mutations, each red: have a proof, the look for the DMARC entry or the one for a relay go on for as long
// as its questions take.
func TestABadDNSIsHeardOfWithinAMinute(t *testing.T) {
	t.Parallel()
	w, far, relayed := want(one), want(one), want(one)
	far.Domain, relayed.Relay = "a.b.c.d.agents.example.com", "smtp.relay.example"
	slow := func(takes time.Duration, w Want, question string, records ...string) zone {
		z := entered(Entries(w)).with(question, records...).with("A old.example.com", one.String())
		z.takes = takes
		return z
	}
	for name, c := range map[string]struct {
		w      Want
		dns    zone
		unsaid []string
	}{
		"hangs": {w, zone{drops: func(string) bool { return true }}, theNames},
		"is slow about an entry of six names": {w, slow(4*time.Second, w, "TXT "+w.Domain, "v=spf1 a:1.example.com a:2.example.com "+
			"a:3.example.com a:4.example.com a:5.example.com a:6.example.com ip4:"+one.String()+" -all"), []string{TestSPF}},
		// It is looked for at every name above.
		"is slow about an entry that is missing": {far, slow(2*time.Second, far, "TXT _dmarc."+far.Domain), []string{TestSPF, TestDMARC}},
		// A proof asks for a name once, however often an entry has it.
		"is slow about a name that an entry has six times": {relayed, slow(2*time.Second, relayed, "TXT "+relayed.Domain,
			"v=spf1"+strings.Repeat(" a:old.example.com", 6)+" -all"), []string{TestSPF}},
	} {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			for _, test := range Judge(t.Context(), c.w, c.dns) {
				want := coord.MailYes
				if slices.Contains(c.unsaid, test.Name) {
					want = coord.MailCantTell
				}
				if test.Answer != want {
					t.Errorf("behind a DNS that %s %s is %q, want %q: %s", name, test.Name, test.Answer, want, test.Said)
				}
			}
			if took := time.Since(began); took > time.Minute {
				t.Errorf("behind a DNS that %s it took %v", name, took)
			}
		})
	}
}

// A QUESTION THAT NOBODY ANSWERS TAKES NO OTHER ITS ANSWER, however long it is waited for. A server
// that knows no CAA entry may drop that one, and a firewall the long answer about the key.
//
// Mutation: go by one proof for the key and the rest, or ask for the advice before the rest.
func TestADroppedQuestionIsNobodyElses(t *testing.T) {
	t.Parallel()
	w := want(one)
	for name, c := range map[string]struct {
		drops, unsaid string
		within        time.Duration
	}{
		"the advice": {"CAA ", TestCAA, 5 * time.Second}, // as long as somebody waits who looks at the entries
		"the key":    {"TXT crewlet-", TestDKIM, time.Minute},
	} {
		synctest.Test(t, func(t *testing.T) {
			z := entered(Entries(w))
			z.drops = func(question string) bool { return strings.HasPrefix(question, c.drops) }
			ctx, cancel := context.WithTimeout(t.Context(), c.within)
			defer cancel()
			for _, test := range Judge(ctx, w, z) {
				want := coord.MailYes
				if test.Name == c.unsaid {
					want = coord.MailCantTell
				}
				if test.Answer != want {
					t.Errorf("without an answer about %s, %s is %q, want %q: %s", name, test.Name, test.Answer, want, test.Said)
				}
			}
		})
	}
}

// OF SEVERAL SERVERS THE ENTRIES MEAN THE ONES SOMEBODY CHOSE, by the A entry they made: the SPF
// entry then lists no other, from which nobody sends. Until there is one, all of them may be
// meant.
//
// Mutation: keep every address, or drop them all where the name leads elsewhere.
func TestTheEntriesMeanTheServersThatWereChosen(t *testing.T) {
	t.Parallel()
	w := want(one, two)
	for name, c := range map[string]struct {
		dns  zone
		want []netip.Addr
	}{
		"nothing entered": {zone{}, []netip.Addr{one, two}},
		"one of them":     {zone{has: map[string][]string{"A " + theMX: {two.String(), elses.String()}}}, []netip.Addr{two}},
		"elsewhere":       {zone{has: map[string][]string{"A " + theMX: {elses.String()}}}, []netip.Addr{one, two}},
		"nobody says":     {zone{silent: func(string) bool { return true }}, []netip.Addr{one, two}},
	} {
		if got := Named(t.Context(), w, c.dns).Addresses; !slices.Equal(got, c.want) {
			t.Errorf("%s: the entries mean %v, want %v", name, got, c.want)
		}
	}
}

// A SERVER KNOWS WHETHER THE NAME LEADS TO IT, before the company has a key, and one it doesn't
// lead to hears where email goes instead, which is no fault: another one may be the mail server.
// Where its own address isn't known, nor what the world is told, nobody can tell. Whoever has a load
// balancer hears that the entry may stand, which leads there: the one that is asked for would lead the
// company's email past it. Whatever the answer is it has where the name points to, and says where nobody
// answered: what was heard before may still be so.
//
// Mutation: ask for the key, take an address that isn't known for another one, leave the load balancer out, or
// say of any "can't tell" that nobody answered.
func TestAServerKnowsWhetherTheNameLeadsToIt(t *testing.T) {
	t.Parallel()
	const no, cantTell, yes = coord.MailNo, coord.MailCantTell, coord.MailYes
	at := func(addresses ...string) zone { return zone{has: map[string][]string{"A " + theMX: addresses}} }
	enter := "`A " + theMX + " " + one.String() + "`"
	for name, c := range map[string]struct {
		dns    zone
		own    []netip.Addr
		answer coord.MailAnswer
		says   []string
	}{
		"to it":                    {at(one.String()), []netip.Addr{one}, yes, []string{theMX, one.String()}},
		"to its second address":    {at(two.String()), []netip.Addr{one, two}, yes, []string{two.String()}},
		"to it and another":        {at(elses.String(), one.String()), []netip.Addr{one}, yes, nil},
		"to another":               {at(elses.String()), []netip.Addr{one}, no, []string{elses.String(), "goes there and not here", enter, "a proxy hides it", behindABalancer}},
		"to nobody":                {at(), []netip.Addr{one}, no, []string{"no A entry", "If this server is to be it", enter}},
		"to nobody, and who is it": {at(), nil, no, []string{"`A " + theMX + " ADDRESS`"}},
		"and who is it":            {at(one.String()), nil, cantTell, []string{one.String(), behindABalancer}},
		"inside a network":         {at("192.168.0.4"), []netip.Addr{one}, cantTell, []string{"192.168.0.4", "enter the public address"}},
		"as nobody says":           {zone{silent: func(string) bool { return true }}, []netip.Addr{one}, cantTell, []string{"No DNS server"}},
	} {
		got := Here(t.Context(), Want{Domain: "agents.example.com", Server: theMX, Addresses: c.own}, c.dns)
		if got.Answer != c.answer || len(got.Said) > coord.MaxMailSaidBytes {
			t.Errorf("%s: it is %q: %s", name, got.Answer, got.Said)
		}
		for _, words := range c.says {
			if !strings.Contains(got.Said, words) {
				t.Errorf("%s: it doesn't say %q: %s", name, words, got.Said)
			}
		}
		var points []string
		for _, a := range got.At {
			points = append(points, a.String())
		}
		if !slices.Equal(points, c.dns.has["A "+theMX]) || got.Unheard != (c.dns.silent != nil) {
			t.Errorf("%s: it points to %q, and nobody answered: %t", name, points, got.Unheard)
		}
	}
}
