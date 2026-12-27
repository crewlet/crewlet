package mailserver

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"reflect"
	"slices"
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

// all asks a resolver for name in every way there is one to be asked for.
func all(ctx context.Context, r mailproof.Resolver, name string) []error {
	_, txt := r.LookupTXT(ctx, name)
	_, mx := r.LookupMX(ctx, name)
	_, ip := r.LookupIPAddr(ctx, name)
	return []error{txt, mx, ip}
}

// A NAME WITHOUT A DOT AT ITS END IS TRIED IN THE SEARCH DOMAINS OF THIS MACHINE FIRST, and
// one catch-all entry there would answer for the whole internet.
func TestEveryNameEndsWithADot(t *testing.T) {
	for _, name := range []string{"example.com", "example.com.", "_dmarc.Example.com", "a.b.c.example.com."} {
		n := &noted{}
		all(t.Context(), names{n}, name)
		want := strings.TrimSuffix(name, ".") + "."
		slices.Sort(n.asked)
		if got := strings.Join(n.asked, "\n"); got != fmt.Sprintf("ip4 %[1]s\nip6 %[1]s\nmx %[1]s\ntxt %[1]s", want) {
			t.Errorf("for %q the DNS is asked %q", name, n.asked)
		}
	}
	// And the ones that the engine asks with by itself do so through these names.
	if real, is := Names().(names); !is || real.dns == nil {
		t.Errorf("Names is %T", Names())
	} else if r, is := real.dns.(*net.Resolver); !is || !r.PreferGo || !r.StrictErrors {
		t.Errorf("they are asked for with %+v", real.dns)
	}
	if s := New(Options{}); s.names != Names() && !reflect.DeepEqual(s.names, Names()) {
		t.Errorf("a server asks with %T", s.names)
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

// server is a DNS server that a case plays: what it answers to one question, or nil for one
// that it is silent about.
type server func(q dnsmessage.Question) (dnsmessage.RCode, records, bool)

// asked is Go's own resolver over that server. It is asked over pipes, so that a silence costs
// a case no time.
func (s server) asked() names {
	return names{&net.Resolver{PreferGo: true, StrictErrors: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		near, far := net.Pipe()
		go func() {
			defer func() { _ = far.Close() }()
			for {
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
	}}}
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

// full is a server with a record of each type for any name.
var full = records{
	dnsmessage.TypeA:    {&dnsmessage.AResource{A: netip.MustParseAddr(client).As4()}},
	dnsmessage.TypeAAAA: {&dnsmessage.AAAAResource{AAAA: netip.MustParseAddr("2606:4700::1").As16()}},
	dnsmessage.TypeMX:   {&dnsmessage.MXResource{Pref: 10, MX: dnsmessage.MustNewName("mx.example.com.")}},
	dnsmessage.TypeTXT:  {&dnsmessage.TXTResource{TXT: []string{"v=spf1 ", "-all"}}},
	dnsmessage.TypePTR:  {&dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("server.example.com.")}},
}

// faults are the ways a DNS server has to give no answer, each of them for every question or
// for one type alone.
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

// NO FAULT OF THE DNS IS AN ANSWER: whatever goes wrong there, what comes of it is that nobody
// said, and never that there is no such record.
func TestNoFaultOfDNSBecomesANo(t *testing.T) {
	kinds := map[dnsmessage.Type]func(context.Context, names) (int, error){
		dnsmessage.TypeTXT: func(ctx context.Context, n names) (int, error) {
			r, err := n.LookupTXT(ctx, "example.com")
			return len(r), err
		},
		dnsmessage.TypeMX: func(ctx context.Context, n names) (int, error) {
			r, err := n.LookupMX(ctx, "example.com")
			return len(r), err
		},
		dnsmessage.TypeA: func(ctx context.Context, n names) (int, error) {
			r, err := n.LookupIPAddr(ctx, "example.com")
			return len(r), err
		},
		dnsmessage.TypeAAAA: func(ctx context.Context, n names) (int, error) {
			r, err := n.LookupIPAddr(ctx, "example.com")
			return len(r), err
		},
		dnsmessage.TypePTR: func(ctx context.Context, n names) (int, error) {
			r, err := n.LookupAddr(ctx, client)
			return len(r), err
		},
	}
	silence := func(err error) bool {
		var said *net.DNSError
		return errors.As(err, &said) && said.Temporary() && !said.IsNotFound && said.Name == "" && err == error(said)
	}
	none := func(err error) bool {
		var said *net.DNSError
		return errors.As(err, &said) && said.IsNotFound && !said.Temporary() && err == error(said)
	}
	// Go reads how to ask at the first question of a kind, and keeps that for all bubbles.
	answers := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, full, true })
	for _, err := range all(t.Context(), answers.asked(), "example.com") {
		if err != nil {
			t.Fatal(err)
		}
	}
	for kind, ask := range kinds {
		both := kind == dnsmessage.TypeA || kind == dnsmessage.TypeAAAA
		for name, c := range map[string]struct {
			server server
			many   int
			right  func(error) bool
		}{
			"records": {answers, map[bool]int{false: 1, true: 2}[both], func(err error) bool { return err == nil }},
			"no such name": {func(dnsmessage.Question) (dnsmessage.RCode, records, bool) {
				return dnsmessage.RCodeNameError, nil, true
			}, 0, none},
			"no such record": {func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, nil, true }, 0, none},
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
				if many, err := ask(t.Context(), every.asked()); many != 0 || !silence(err) {
					t.Errorf("%v, %s: %d records and %#v", kind, name, many, err)
				}
				// Half an answer is one of the two families of addresses. The other half
				// is beside the error, for whoever needs no more.
				one := server(func(q dnsmessage.Question) (dnsmessage.RCode, records, bool) {
					if q.Type == kind {
						return fault.code, nil, fault.speaks
					}
					return 0, full, true
				})
				if many, err := ask(t.Context(), one.asked()); both && many != 1 || !both && many != 0 || !silence(err) {
					t.Errorf("%v alone, %s: %d records and %#v", kind, name, many, err)
				}
			})
		}
	}
}

// ONE FAMILY OF ADDRESSES IS A WHOLE ANSWER where there is none of the other.
func TestAHostWithOneFamilyOfAddresses(t *testing.T) {
	for _, has := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		for _, code := range []dnsmessage.RCode{dnsmessage.RCodeSuccess, dnsmessage.RCodeNameError} {
			s := server(func(q dnsmessage.Question) (dnsmessage.RCode, records, bool) {
				if q.Type == has {
					return 0, full, true
				}
				return code, nil, true
			})
			if all, err := s.asked().LookupIPAddr(t.Context(), "example.com"); err != nil || len(all) != 1 || (all[0].IP.To4() != nil) != (has == dnsmessage.TypeA) {
				t.Errorf("with %v alone and %v for the other it is %v, %v", has, code, all, err)
			}
		}
	}
}

// AN ERROR HOLDS NOTHING A STRANGER CHOSE, and says of the DNS server what there is to say.
func TestAnErrorOfTheDNSNamesNobody(t *testing.T) {
	refused := names{&net.Resolver{PreferGo: true, StrictErrors: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("connection refused")
	}}}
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
	for _, name := range []string{"10.0.0.1", client} {
		if all, err := s.asked().LookupIPAddr(t.Context(), name); len(all) > 0 || !errors.Is(err, errNone) {
			t.Errorf("%s has %v, %v", name, all, err)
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
func (s aSlowOne) LookupIPAddr(ctx context.Context, _ string) ([]net.IPAddr, error) {
	return nil, s.wait(ctx)
}
func (s aSlowOne) LookupAddr(ctx context.Context, _ string) ([]string, error) {
	return nil, s.wait(ctx)
}
