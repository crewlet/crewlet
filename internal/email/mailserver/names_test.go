package mailserver

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// noted is a resolver that only writes down what it is asked, and has nothing.
type noted struct {
	mu    sync.Mutex
	asked []string
}

func (n *noted) note(what, name string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = append(n.asked, what+" "+name)
	return errNowhere
}

func (n *noted) LookupTXT(_ context.Context, name string) ([]string, error) {
	return nil, n.note("txt", name)
}
func (n *noted) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	return nil, n.note("mx", name)
}
func (n *noted) LookupNetIP(_ context.Context, network, name string) ([]netip.Addr, error) {
	return nil, n.note(network, name)
}
func (n *noted) LookupAddr(_ context.Context, a string) ([]string, error) {
	return nil, n.note("ptr", a)
}

// ways are the ones there are to ask a resolver, by the type of what it is asked for. Each
// says how many records came.
var ways = map[dnsmessage.Type]func(context.Context, mailproof.Resolver) (int, error){
	dnsmessage.TypeTXT: func(ctx context.Context, r mailproof.Resolver) (int, error) {
		records, err := r.LookupTXT(ctx, "example.com")
		return len(records), err
	},
	dnsmessage.TypeMX: func(ctx context.Context, r mailproof.Resolver) (int, error) {
		records, err := r.LookupMX(ctx, "example.com")
		return len(records), err
	},
	dnsmessage.TypeA: func(ctx context.Context, r mailproof.Resolver) (int, error) {
		records, err := r.LookupNetIP(ctx, "ip4", "example.com")
		return len(records), err
	},
	dnsmessage.TypeAAAA: func(ctx context.Context, r mailproof.Resolver) (int, error) {
		records, err := r.LookupNetIP(ctx, "ip6", "example.com")
		return len(records), err
	},
	dnsmessage.TypePTR: func(ctx context.Context, r mailproof.Resolver) (int, error) {
		records, err := r.LookupAddr(ctx, client)
		return len(records), err
	},
}

// all asks a resolver for name in every way there is one to be asked for.
func all(ctx context.Context, r mailproof.Resolver, name string) []error {
	_, txt := r.LookupTXT(ctx, name)
	_, mx := r.LookupMX(ctx, name)
	_, four := r.LookupNetIP(ctx, "ip4", name)
	_, six := r.LookupNetIP(ctx, "ip6", name)
	return []error{txt, mx, four, six}
}

// A NAME WITHOUT A DOT AT ITS END IS TRIED IN THE SEARCH DOMAINS OF THIS MACHINE FIRST, and
// one catch-all entry there would answer for the whole internet.
func TestEveryNameEndsWithADot(t *testing.T) {
	for _, name := range []string{"example.com", "example.com.", "_dmarc.Example.com", "a.b.c.example.com."} {
		n := &noted{}
		all(t.Context(), names{n}, name)
		want := strings.TrimSuffix(name, ".") + "."
		if got := strings.Join(n.asked, "\n"); got != fmt.Sprintf("txt %[1]s\nmx %[1]s\nip4 %[1]s\nip6 %[1]s", want) {
			t.Errorf("for %q the DNS is asked %q", name, n.asked)
		}
	}
	// And a server asks through these names where nobody says otherwise, which are Go's own.
	for _, r := range []mailproof.Resolver{Names(), New(Options{}).names} {
		of, is := r.(names)
		if dns, own := of.dns.(*net.Resolver); !is || !own || !dns.PreferGo {
			t.Errorf("the names are %T over %+v", r, of.dns)
		}
	}
}

// WHOEVER ANSWERS FOR A SERVER IS HELD TO THE SAME: that there is no such record can be said in
// other words than this package's, and taken for a silence it would put off every email that
// nothing proves, for ever.
func TestAServerHoldsItsResolverToTheNames(t *testing.T) {
	n := &noted{}
	s := New(Options{Names: n})
	for kind, name := range map[kind]string{kindTXT: "example.com.", kindMX: "example.com.", kindIP4: "example.com.", kindIP6: "example.com.", kindPTR: client} {
		if a, err := s.questions(netip.MustParseAddr(client)).answer(t.Context(), asks1(kind, name)); err != nil || a.Silent {
			t.Errorf("%s: that there is none is taken for %+v, %v", kind, a, err)
		}
	}
	n.asked = nil
	if a, err := s.questions(netip.MustParseAddr(client)).answer(t.Context(), asks1(kindTXT, "db.internal.")); err != nil || a.Silent || len(n.asked) > 0 {
		t.Errorf("a name inside a network is answered with %+v, %v, after %q", a, err, n.asked)
	}
}

// TO ASK FOR A NAME INSIDE THE COMPANY'S NETWORK IS TO TELL A STRANGER WHAT IS THERE, so none
// is asked for, and all that is heard of it is that there is no such name.
func TestANameInsideANetworkIsNotAskedFor(t *testing.T) {
	for _, name := range []string{
		"localhost", "db", "com.", "", ".", "db.internal", "db.prod.internal.", "DB.Internal", "printer.local", "x.localhost", "x.lan",
		"x.corp", "x.home", "x.mail", "x.private", "x.intranet", "router.home.arpa", "x.test", "x.invalid", "x.onion", "x.alt",
		"metadata.google.internal.", "api.default.svc.cluster.local.",
	} {
		n := &noted{}
		for _, err := range all(t.Context(), names{n}, name) {
			if !errors.Is(err, errNone) {
				t.Errorf("%q is answered with %v, want that there is none", name, err)
			}
		}
		if len(n.asked) > 0 {
			t.Errorf("for %q the DNS is asked %q", name, n.asked)
		}
	}
	for _, name := range []string{"example.com", "internal.example.com", "xlocal.example", "notlocal.io", "mail.example.org", "local.example.net"} {
		n := &noted{}
		if all(t.Context(), names{n}, name); len(n.asked) != 4 {
			t.Errorf("for %q the DNS is asked %q", name, n.asked)
		}
	}
}

// records are what a DNS server of these cases has, by type.
type records map[dnsmessage.Type][]dnsmessage.ResourceBody

// server is a DNS server that a case plays: what it answers to one question, or that it is
// silent.
type server func(q dnsmessage.Question) (code dnsmessage.RCode, has records, speaks bool)

// asked is who [Names] asks, over that server. It is asked over pipes, so that a silence costs
// a case no time.
func (s server) asked() names { return oneAfterTheOther(s) }

// oneAfterTheOther is that over several servers, of which Go asks each after the one before it
// said nothing, and the last one from then on.
func oneAfterTheOther(all ...server) names {
	return names{resolver(func(context.Context, string, string) (net.Conn, error) {
		s := all[0]
		if len(all) > 1 {
			all = all[1:]
		}
		near, far := net.Pipe()
		go func() {
			defer func() { _ = far.Close() }()
			for {
				text, err := readFramed(far)
				if err != nil {
					return
				}
				if reply := s.reply(text); reply != nil {
					if _, err := far.Write(framed(reply)); err != nil {
						return
					}
				}
			}
		}()
		return near, nil
	})}
}

// readFramed is the next message on a pipe. To Go that is a TCP connection, on which each
// message has its length ahead, as framed puts it there.
func readFramed(c net.Conn) ([]byte, error) {
	var size [2]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return nil, err
	}
	text := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err := io.ReadFull(c, text)
	return text, err
}

func framed(text []byte) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(text))), text...)
}

// reply is what it says to a question, with an OPT record, as each server of today has one for
// whoever sends one, which Go does.
func (s server) reply(text []byte) []byte {
	var p dnsmessage.Parser
	head, err := p.Start(text)
	if err != nil {
		panic(err)
	}
	q, err := p.Question()
	if err != nil {
		panic(err)
	}
	code, has, speaks := s(q)
	if !speaks {
		return nil
	}
	var opt dnsmessage.ResourceHeader
	if err = opt.SetEDNS0(1232, dnsmessage.RCodeSuccess, false); err != nil {
		panic(err)
	}
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: head.ID, Response: true, RecursionAvailable: true, RCode: code}, Questions: []dnsmessage.Question{q},
		Additionals: []dnsmessage.Resource{{Header: opt, Body: &dnsmessage.OPTResource{}}}}
	zone := dnsmessage.MustNewName("example.com.")
	says := func(kind dnsmessage.Type, body dnsmessage.ResourceBody) {
		m.RecursionAvailable, m.RCode = false, dnsmessage.RCodeSuccess
		m.Authorities = append(m.Authorities, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: zone, Type: kind, Class: q.Class}, Body: body})
	}
	switch code {
	case nonsense:
		return []byte("I am no DNS server")
	case elsewhere:
		says(dnsmessage.TypeNS, &dnsmessage.NSResource{NS: zone})
	case hasNone:
		says(dnsmessage.TypeNS, &dnsmessage.NSResource{NS: zone})
		says(dnsmessage.TypeSOA, &dnsmessage.SOAResource{NS: zone, MBox: zone})
	}
	for _, body := range has[q.Type] {
		m.Answers = append(m.Answers, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class}, Body: body})
	}
	reply, err := m.Pack()
	if err != nil {
		panic(err)
	}
	return reply
}

// full is a server's records, one of each type for any name.
var full = records{
	dnsmessage.TypeA:    {&dnsmessage.AResource{A: netip.MustParseAddr(client).As4()}},
	dnsmessage.TypeAAAA: {&dnsmessage.AAAAResource{AAAA: netip.MustParseAddr("2606:4700::1").As16()}},
	dnsmessage.TypeMX:   {&dnsmessage.MXResource{Pref: 10, MX: dnsmessage.MustNewName("mx.example.com.")}},
	dnsmessage.TypeTXT:  {&dnsmessage.TXTResource{TXT: []string{"v=spf1 ", "-all"}}},
	dnsmessage.TypePTR:  {&dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("server.example.com.")}},
}

// answers is a server that has them all. Go reads how to ask at its first question, and
// keeps that for whoever asks next: so each case that has a clock of its own asks once before.
var answers = server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, full, true })

func askOnce(t *testing.T) {
	t.Helper()
	for _, err := range all(t.Context(), answers.asked(), "example.com") {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// faults are the ways a DNS server has to give no answer.
var faults = map[string]struct {
	code   dnsmessage.RCode
	speaks bool
}{
	"it is silent":          {speaks: false},
	"it failed":             {dnsmessage.RCodeServerFailure, true},
	"it refuses":            {dnsmessage.RCodeRefused, true},
	"it does not know how":  {dnsmessage.RCodeNotImplemented, true},
	"it did not understand": {dnsmessage.RCodeFormatError, true},
	"it talks nonsense":     {nonsense, true},
	"it sends us elsewhere": {elsewhere, true},
}

// Three answers that have no code of their own: one that is none, one of a server that asks no
// others and names them, and one of such a server that says itself that there is no record.
const nonsense, elsewhere, hasNone = dnsmessage.RCode(1000), dnsmessage.RCode(1001), dnsmessage.RCode(1002)

// Every error of the names is one of two, and nothing is wrapped around it: the libraries that
// ask through them look at the error's own type, and take any other for a no.
func isSilent(err error) bool {
	said, is := err.(*net.DNSError) //nolint:errorlint // that nothing is around it is what is asked
	return is && said.IsTemporary && !said.IsNotFound && said.Name == ""
}

func isNone(err error) bool {
	said, is := err.(*net.DNSError) //nolint:errorlint // as above
	return is && said.IsNotFound && !said.Temporary() && said.Name == ""
}

// NO FAULT OF THE DNS IS AN ANSWER: whatever goes wrong there, what comes of it is that nobody
// said, and never that there is no such record.
func TestNoFaultOfDNSBecomesANo(t *testing.T) {
	askOnce(t)
	for kind, ask := range ways {
		for name, c := range map[string]struct {
			server server
			many   int
			right  func(error) bool
		}{
			"records": {answers, 1, func(err error) bool { return err == nil }},
			"no such name": {func(dnsmessage.Question) (dnsmessage.RCode, records, bool) {
				return dnsmessage.RCodeNameError, nil, true
			}, 0, isNone},
			"no such record": {func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, nil, true }, 0, isNone},
			"no such record, says one that asks no others": {func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return hasNone, nil, true }, 0, isNone},
		} {
			synctest.Test(t, func(t *testing.T) {
				if many, err := ask(t.Context(), c.server.asked()); many != c.many || !c.right(err) {
					t.Errorf("%v, %s: %d records and %v", kind, name, many, err)
				}
			})
		}
		for name, fault := range faults {
			synctest.Test(t, func(t *testing.T) {
				every := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return fault.code, nil, fault.speaks })
				if many, err := ask(t.Context(), every.asked()); many != 0 || !isSilent(err) {
					t.Errorf("%v, %s: %d records and %#v", kind, name, many, err)
				}
			})
		}
	}
}

// UDP is how each server is asked first, and Go speaks another way over it than over all else.
func TestTheSameOverUDP(t *testing.T) {
	for name, c := range map[string]struct {
		server server
		many   int
		right  func(error) bool
	}{
		"records":               {answers, 1, func(err error) bool { return err == nil }},
		"it sends us elsewhere": {func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return elsewhere, nil, true }, 0, isSilent},
	} {
		l, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		go func() {
			text := make([]byte, 1232)
			for {
				n, from, err := l.ReadFrom(text)
				if err != nil {
					return
				}
				_, _ = l.WriteTo(c.server.reply(text[:n]), from)
			}
		}()
		over := names{resolver(func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "udp", l.LocalAddr().String())
		})}
		for kind, ask := range ways {
			if many, err := ask(t.Context(), over); many != c.many || !c.right(err) {
				t.Errorf("%v, %s: %d records and %v", kind, name, many, err)
			}
		}
	}
}

// A DNS SERVER THAT IS GONE FAILS NOTHING, IT SAYS NOTHING. So the next one is asked while
// somebody still waits, or all email would be put off until the first is back.
func TestASilentServerLeavesTimeForTheNext(t *testing.T) {
	askOnce(t)
	silent := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, nil, false })
	for kind, name := range map[kind]string{kindTXT: "example.com.", kindMX: "example.com.", kindIP4: "example.com.", kindIP6: "example.com.", kindPTR: client} {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			q := New(Options{Names: oneAfterTheOther(silent, answers)}).questions(netip.MustParseAddr(client))
			a, err := q.answer(t.Context(), asks1(kind, name))
			if took := time.Since(began); err != nil || len(a.Text)+len(a.Hosts)+len(a.IPs) != 1 || took > 2*time.Second {
				t.Errorf("%s: behind a server that is gone it is %+v, %v, after %v", kind, a, err, took)
			}
		})
	}
}

// HALF AN ANSWER LOOKS LIKE A WHOLE ONE: of a name's two families of addresses Go shows the
// one there is, though a server refused to say what there is of the other. So nobody asks for
// both at once, and what is wrong with one is nothing to the other.
func TestOneFamilyOfAddressesAtATime(t *testing.T) {
	askOnce(t)
	n := &noted{}
	for _, network := range []string{"ip", "", "tcp4", "IP4"} {
		if ips, err := (names{n}).LookupNetIP(t.Context(), network, "example.com"); len(ips) > 0 || !isSilent(err) || len(n.asked) > 0 {
			t.Errorf("asked for %q it says %v, %v, and asks %q", network, ips, err, n.asked)
		}
	}
	for has, other := range map[dnsmessage.Type]dnsmessage.Type{dnsmessage.TypeA: dnsmessage.TypeAAAA, dnsmessage.TypeAAAA: dnsmessage.TypeA} {
		for name, fault := range faults {
			synctest.Test(t, func(t *testing.T) {
				half := server(func(q dnsmessage.Question) (dnsmessage.RCode, records, bool) {
					if q.Type == has {
						return 0, full, true
					}
					return fault.code, nil, fault.speaks
				}).asked()
				if many, err := ways[has](t.Context(), half); many != 1 || err != nil {
					t.Errorf("%v, and of the other %s: %d records and %v", has, name, many, err)
				}
				if many, err := ways[other](t.Context(), half); many != 0 || !isSilent(err) {
					t.Errorf("%v, of which %s: %d records and %v", other, name, many, err)
				}
			})
		}
	}
}

// A NAME THAT IS NONE IS ITS OWNER'S DOING AND NO SILENCE: a server whose reverse name is
// broken would else be asked to come back for ever.
func TestANameThatIsNoneIsLeftOut(t *testing.T) {
	const good, bad = "mx.example.com.", "my server.example.com."
	mx := func(host string) dnsmessage.ResourceBody {
		return &dnsmessage.MXResource{MX: dnsmessage.MustNewName(host)}
	}
	ptr := func(name string) dnsmessage.ResourceBody {
		return &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(name)}
	}
	for kind, of := range map[dnsmessage.Type]func(string) dnsmessage.ResourceBody{dnsmessage.TypeMX: mx, dnsmessage.TypePTR: ptr} {
		has := func(names ...string) server {
			var bodies []dnsmessage.ResourceBody
			for _, name := range names {
				bodies = append(bodies, of(name))
			}
			return func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, records{kind: bodies}, true }
		}
		if many, err := ways[kind](t.Context(), has(bad, good).asked()); many != 1 || err != nil {
			t.Errorf("%v: beside a good one it comes to %d records and %v", kind, many, err)
		}
		if many, err := ways[kind](t.Context(), has(bad).asked()); many != 0 || !isNone(err) {
			t.Errorf("%v: alone it comes to %d records and %v", kind, many, err)
		}
	}
}

// NOBODY WAITS FOR AN ANSWER THAT NOBODY WANTS ANY MORE. Go would, for as long as a DNS server
// may take, and an email whose sender has left would keep the place of another.
func TestACallerThatHasGoneWaitsForNoDNSServer(t *testing.T) {
	askOnce(t)
	silent := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, nil, false })
	for kind, ask := range ways {
		synctest.Test(t, func(t *testing.T) {
			ctx, leave := context.WithCancel(t.Context())
			came := make(chan error, 1)
			go func() {
				_, err := ask(ctx, silent.asked())
				came <- err
			}()
			synctest.Wait()
			leave()
			synctest.Wait()
			select {
			case err := <-came:
				if !isSilent(err) {
					t.Errorf("%v: it comes to %v", kind, err)
				}
			default:
				t.Errorf("%v: the question goes on", kind)
			}
		})
	}
}

// serving is a DNS server with these records, by kind and name as a [zone] has them. For a
// name that is there without one it fails.
func serving(all map[string][]string) server {
	return func(q dnsmessage.Question) (dnsmessage.RCode, records, bool) {
		has, is := all[strings.TrimPrefix(q.Type.String(), "Type")+" "+q.Name.String()]
		switch {
		case !is:
			return dnsmessage.RCodeNameError, nil, true
		case len(has) == 0:
			return dnsmessage.RCodeServerFailure, nil, true
		}
		var bodies []dnsmessage.ResourceBody
		for _, r := range has {
			switch q.Type {
			case dnsmessage.TypeTXT:
				bodies = append(bodies, &dnsmessage.TXTResource{TXT: []string{r}})
			case dnsmessage.TypeMX:
				bodies = append(bodies, &dnsmessage.MXResource{MX: dnsmessage.MustNewName(r)})
			case dnsmessage.TypePTR:
				bodies = append(bodies, &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(r)})
			case dnsmessage.TypeA:
				bodies = append(bodies, &dnsmessage.AResource{A: netip.MustParseAddr(r).As4()})
			case dnsmessage.TypeAAAA:
				bodies = append(bodies, &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr(r).As16()})
			}
		}
		return 0, records{q.Type: bodies}, true
	}
}

// NONE AND SILENCE STAY APART ALL THE WAY FROM THE DNS TO A PROOF: Go's own resolver has words of
// its own for either, and a proof knows two. Each case is a domain that lists the client, or
// does not, behind an answer that is odd.
func TestAProofThroughGosOwnResolver(t *testing.T) {
	const (
		six     = "2606:4700::1"
		mail    = "mail.example.com."
		noName  = "mail.example.com:25."
		servers = "MX example.com."
		reverse = "PTR 14.215.184.93.in-addr.arpa."
	)
	yes, no, unknown := mailproof.Yes, mailproof.No, mailproof.Unknown
	for name, c := range map[string]struct {
		client  string
		record  string // SPF, with -all behind it
		records map[string][]string
		want    mailproof.Answer
	}{
		"no name":                  {client, "a:" + mail, map[string][]string{}, no},
		"a server that fails":      {client, "a:" + mail, map[string][]string{"A " + mail: {}}, unknown},
		"an address":               {client, "a:" + mail, map[string][]string{"A " + mail: {client}, "AAAA " + mail: {}}, yes},
		"an IPv6 address":          {six, "a:" + mail, map[string][]string{"AAAA " + mail: {six}, "A " + mail: {client}}, yes},
		"half of what IPv6 takes":  {six, "a:" + mail, map[string][]string{"A " + mail: {client}, "AAAA " + mail: {}}, unknown},
		"half of what refuses it":  {six, "-a:" + mail + " +all", map[string][]string{"A " + mail: {client}, "AAAA " + mail: {}}, unknown},
		"the other half":           {six, "exists:" + mail, map[string][]string{"A " + mail: {}, "AAAA " + mail: {six}}, unknown},
		"what exists for IPv6":     {six, "exists:" + mail, map[string][]string{"A " + mail: {"127.0.0.2"}}, yes},
		"a mail server":            {client, "mx", map[string][]string{servers: {mail}, "A " + mail: {client}}, yes},
		"one of two that is none":  {client, "mx", map[string][]string{servers: {noName, mail}, "A " + mail: {client}}, yes},
		"mail servers that are no": {client, "mx ip4:" + client, map[string][]string{servers: {noName}}, yes},
		"a reverse name":           {client, "ptr", map[string][]string{reverse: {mail}, "A " + mail: {client}}, yes},
		"one that is an address":   {client, "ptr ip4:" + client, map[string][]string{reverse: {client + "."}}, yes},
		"one with a space in it":   {client, "ptr ip4:" + client, map[string][]string{reverse: {"my " + mail}}, yes},
		"a forger's, that is none": {client, "ptr", map[string][]string{reverse: {"my " + mail}}, no},
		"a forger's silent one":    {client, "ptr", map[string][]string{reverse: {}}, unknown},
	} {
		c.records["TXT example.com."] = []string{"v=spf1 " + c.record + " -all"}
		e := mailproof.Envelope{Client: netip.MustParseAddr(c.client), Helo: "mail.example.com", From: address(t, "ada@example.com")}
		r, err := mailproof.Check(t.Context(), serving(c.records).asked(), e, []byte("From: ada@example.com\r\n\r\nHello\r\n"))
		if err != nil || r.Proven != c.want {
			t.Errorf("%s: proven %q with %+v, %v; want %q", name, r.Proven, r.SPF, err, c.want)
		}
	}
}

// The hosts file may have a name with addresses of the other family alone, which Go says in
// words of its own.
func TestANameWithTheOtherFamilyOfAddressesAloneHasNone(t *testing.T) {
	other := &net.AddrError{Err: "no suitable address found", Addr: "mail.example.com."}
	if records, err := settled[netip.Addr](nil, &net.OpError{Op: "lookup", Err: other}); len(records) > 0 || !isNone(err) {
		t.Errorf("it comes to %v, %v", records, err)
	}
}

// AN ERROR HOLDS NOTHING A STRANGER CHOSE, and says of the DNS server what there is to say.
func TestAnErrorOfTheDNSNamesNobody(t *testing.T) {
	refused := names{resolver(func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("connection refused") })}
	for _, err := range all(t.Context(), refused, "a-stranger-chose-this.example.com") {
		if err == nil || strings.Contains(err.Error(), "stranger") || !strings.Contains(err.Error(), "connection refused") {
			t.Errorf("it is %v", err)
		}
	}
}

// An address where a name belongs is a name that nobody has.
func TestAnAddressIsNoName(t *testing.T) {
	s := server(func(q dnsmessage.Question) (dnsmessage.RCode, records, bool) {
		t.Errorf("the DNS is asked for %v", q)
		return 0, full, true
	})
	for _, name := range []string{"10.0.0.1", client, "2606:4700::1", "::ffff:10.0.0.1"} {
		for _, err := range all(t.Context(), s.asked(), name) {
			if !isNone(err) {
				t.Errorf("%s comes to %v", name, err)
			}
		}
	}
}

// aSlowOne is a DNS that takes its time over each question.
type aSlowOne struct{ takes time.Duration }

func (s aSlowOne) wait(ctx context.Context) error {
	select {
	case <-time.After(s.takes): //fixedwait:simulated a DNS server that takes as long
		return errNone
	case <-ctx.Done():
		return errSilent
	}
}

func (s aSlowOne) LookupTXT(ctx context.Context, _ string) ([]string, error) { return nil, s.wait(ctx) }
func (s aSlowOne) LookupMX(ctx context.Context, _ string) ([]*net.MX, error) { return nil, s.wait(ctx) }
func (s aSlowOne) LookupAddr(ctx context.Context, _ string) ([]string, error) {
	return nil, s.wait(ctx)
}
func (s aSlowOne) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	return nil, s.wait(ctx)
}
