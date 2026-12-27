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
	return errNone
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
		if dns, own := of.dns.(*net.Resolver); !is || !own || !dns.PreferGo || !dns.StrictErrors {
			t.Errorf("the names are %T over %+v", r, of.dns)
		}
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
func (s server) asked() names {
	return names{resolver(func(context.Context, string, string) (net.Conn, error) {
		near, far := net.Pipe()
		go func() {
			defer func() { _ = far.Close() }()
			for {
				// To Go a pipe is a TCP connection, on which each message has its length ahead.
				var size [2]byte
				if _, err := io.ReadFull(far, size[:]); err != nil {
					return
				}
				text := make([]byte, binary.BigEndian.Uint16(size[:]))
				if _, err := io.ReadFull(far, text); err != nil {
					return
				}
				if reply := s.reply(text); reply != nil {
					if _, err := far.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(reply))), reply...)); err != nil {
						return
					}
				}
			}
		}()
		return near, nil
	})}
}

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
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: head.ID, Response: true, RecursionAvailable: true, RCode: code}, Questions: []dnsmessage.Question{q}}
	switch code {
	case nonsense:
		return []byte("I am no DNS server")
	case elsewhere:
		m.RecursionAvailable, m.RCode = false, dnsmessage.RCodeSuccess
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

// Two answers that have no code of their own: one that is none, and one of a server that does
// not ask others and does not know.
const nonsense, elsewhere = dnsmessage.RCode(1000), dnsmessage.RCode(1001)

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
