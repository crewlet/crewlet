package mailserver

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// Asker asks DNS servers, one question at a time, each of which ends by itself ([anAnswer]).
//
// NOT GO'S OWN RESOLVER, which reads this machine's hosts file first, and tries a name that has no
// dot at its end in the search domains of the machine: what those say of a name is not what other
// mail servers read. Nor can it be asked for a CAA record.
//
//   - NOBODY SAID IS NOT NO. An answer is records, or an error that is a *[net.DNSError]: that there
//     are none ([mailproof.IsNone]), or with IsTemporary where nobody said, which every other
//     failure is.
//   - Only names on the internet are asked for ([absolute]). Of any other there is no record.
//   - No error holds the name that was asked for, since a stranger may have chosen it.
type Asker struct {
	servers func() []string
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
	// last is the server that answered last. It is asked first, so that one that is gone takes
	// its time of one question and not of each.
	last atomic.Pointer[string]
}

// machinesDNS asks the DNS servers of this machine, for all who ask [Names].
var machinesDNS = &Asker{servers: dnsServers, dial: new(net.Dialer).DialContext}

// Where a machine names its DNS servers (resolv.conf(5)), and where systemd-resolved names the
// ones that it asks itself (systemd-resolved.service(8)).
const (
	resolvConf   = "/etc/resolv.conf"
	resolvedConf = "/run/systemd/resolve/resolv.conf"
)

// dnsServers are the DNS servers that this machine is set up with, read each time, since they
// may change while the engine runs.
func dnsServers() []string {
	own, _ := os.ReadFile(resolvConf) // no file names nobody, as an empty one
	behind, _ := os.ReadFile(resolvedConf)
	return serversIn(string(own), string(behind))
}

// serversIn are the servers that own names, or behind where that is systemd-resolved alone:
// three at most, as every resolver takes, and this machine where nobody is named.
//
// SYSTEMD-RESOLVED IS NOT ASKED, since for this machine's own name it answers by itself: with
// the addresses of the network cards and no other record, whatever the DNS has. Most mail
// servers have the name of their machine. Docker gives its containers the same servers.
func serversIn(own, behind string) []string {
	for _, conf := range []string{own, behind} {
		others := slices.DeleteFunc(named(conf), func(s string) bool { return s == "127.0.0.53:53" || s == "127.0.0.54:53" })
		if len(others) > 0 {
			return others[:min(len(others), 3)]
		}
	}
	if servers := named(own); len(servers) > 0 {
		return servers
	}
	return []string{"127.0.0.1:53", "[::1]:53"}
}

// named are the servers in a resolv.conf.
func named(conf string) (servers []string) {
	for line := range strings.Lines(conf) {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		if _, err := netip.ParseAddr(f[1]); err == nil {
			servers = append(servers, net.JoinHostPort(f[1], "53"))
		}
	}
	return servers
}

// LookupTXT has each text at name whole, whose pieces are one (RFC 7208 section 3.3).
func (a *Asker) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return lookup(ctx, a, name, dnsmessage.TypeTXT, func(r *dnsmessage.TXTResource) (string, bool) { return strings.Join(r.TXT, ""), true })
}

// LookupMX has the records in the order to try them: the ones that are equal are shuffled, so
// that each of a domain's servers has its share (RFC 5321 section 5.1).
func (a *Asker) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	records, err := lookup(ctx, a, name, dnsmessage.TypeMX, func(r *dnsmessage.MXResource) (*net.MX, bool) {
		host := r.MX.String()
		return &net.MX{Host: host, Pref: r.Pref}, host == "." || isName(host) // the dot alone is that it takes no email (RFC 7505)
	})
	rand.Shuffle(len(records), func(i, j int) { records[i], records[j] = records[j], records[i] })
	slices.SortStableFunc(records, func(a, b *net.MX) int { return cmp.Compare(a.Pref, b.Pref) })
	return records, err
}

// LookupNetIP asks for one family of addresses, ip4 or ip6. With both at once, what there is of
// one would look like all where nobody said what there is of the other.
func (a *Asker) LookupNetIP(ctx context.Context, network, name string) ([]netip.Addr, error) {
	switch network {
	case "ip4":
		return lookup(ctx, a, name, dnsmessage.TypeA, func(r *dnsmessage.AResource) (netip.Addr, bool) { return netip.AddrFrom4(r.A), true })
	case "ip6":
		return lookup(ctx, a, name, dnsmessage.TypeAAAA, func(r *dnsmessage.AAAAResource) (netip.Addr, bool) { return netip.AddrFrom16(r.AAAA), true })
	}
	return nil, &net.DNSError{Err: "nobody was asked: ask for ip4 or ip6, and never for both at once", IsTemporary: true}
}

// LookupAddr has the names that an address says it has, which only its host can enter.
func (a *Asker) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return nil, errNone
	}
	return lookup(ctx, a, reverseName(ip.Unmap()), dnsmessage.TypePTR, func(r *dnsmessage.PTRResource) (string, bool) {
		name := r.PTR.String()
		return name, isName(name)
	})
}

// reverseName is where the DNS has the names of an address: RFC 1035 section 3.5, and RFC 3596
// section 2.5.
func reverseName(ip netip.Addr) string {
	var name strings.Builder
	for _, b := range slices.Backward(ip.AsSlice()) {
		if ip.Is4() {
			fmt.Fprintf(&name, "%d.", b)
		} else {
			fmt.Fprintf(&name, "%x.%x.", b&15, b>>4)
		}
	}
	if ip.Is4() {
		return name.String() + "in-addr.arpa."
	}
	return name.String() + "ip6.arpa."
}

// caa is the type of a CAA record (RFC 8659), which dnsmessage has no name for.
const caa = dnsmessage.Type(257)

// HasCAA is whether name itself has a CAA record that says who may issue a certificate for it.
// That is one with the tag issue. One with another tag alone, as with iodef, forbids nobody
// anything.
func (a *Asker) HasCAA(ctx context.Context, name string) (bool, error) {
	_, err := lookup(ctx, a, name, caa, func(r *dnsmessage.UnknownResource) (struct{}, bool) {
		// Its flags, the length of the tag, the tag, and what it says.
		return struct{}{}, len(r.Data) > 6 && r.Data[1] == 5 && strings.EqualFold(string(r.Data[2:7]), "issue")
	})
	if err != nil && !mailproof.IsNone(err) {
		return false, err
	}
	return err == nil, nil
}

// lookup has what show makes of each record of a type, without those that it leaves out.
// Nothing is [errNone], and every other error is a silence, as [Asker] says of both.
func lookup[Body dnsmessage.ResourceBody, T any](ctx context.Context, a *Asker, name string, kind dnsmessage.Type, show func(Body) (T, bool)) ([]T, error) {
	name, ok := absolute(name)
	if !ok {
		return nil, errNone
	}
	all, err := a.ask(ctx, name, kind)
	if err != nil {
		return nil, err
	}
	var records []T
	for _, r := range all {
		body, is := r.(Body)
		if !is {
			continue
		}
		if record, is := show(body); is {
			records = append(records, record)
		}
	}
	if len(records) == 0 {
		return nil, errNone
	}
	return records, nil
}

const (
	// anAnswer is the time for one question: two DNS servers of this machine's can be asked,
	// one after the other ([aServer]). It is half of what all questions of a proof have
	// ([mailproof.MaxWait]), so one domain whose servers are silent leaves time for the
	// questions behind it.
	anAnswer = 5 * time.Second

	// aServer is the time that one DNS server has to say something: less than half of what a
	// question has, so that the second one has as much, or the only one is asked again where a
	// packet was lost.
	aServer = 2 * time.Second

	// aDatagram is how long an answer over UDP may be, which no network on the way cuts up:
	// what a packet of IPv6's least size, 1,280 bytes, holds behind its headers. Go's own
	// resolver and most DNS servers say the same of themselves.
	aDatagram = 1232
)

// ask has the records of one type that name has. The servers are asked one after the other
// until one has said something, and all of them once more, since a packet may get lost. An error
// says what came of the last.
func (a *Asker) ask(ctx context.Context, name string, kind dnsmessage.Type) ([]dnsmessage.ResourceBody, error) {
	q, err := newQuery(name, kind)
	if err != nil {
		return nil, errNone // the DNS has no such names
	}
	ctx, over := context.WithTimeout(ctx, anAnswer)
	defer over()
	servers, silence := a.servers(), &net.DNSError{IsTemporary: true}
	if last := a.last.Load(); last != nil {
		at := max(slices.Index(servers, *last), 0)
		servers = slices.Concat(servers[at:], servers[:at])
	}
	for range 2 {
		for _, server := range servers {
			records, err := a.askOne(ctx, server, q)
			if err == nil {
				a.last.Store(&server)
				return records, nil
			}
			silence.Server, silence.Err = server, err.Error()
		}
	}
	return nil, silence
}

// query is one question as it goes to a DNS server.
type query struct {
	id   uint16
	asks dnsmessage.Question
	text []byte
}

func newQuery(name string, kind dnsmessage.Type) (query, error) {
	asked, err := dnsmessage.NewName(name)
	if err != nil {
		return query{}, err
	}
	q := query{id: uint16(rand.Uint32()), asks: dnsmessage.Question{Name: asked, Type: kind, Class: dnsmessage.ClassINET}} //nolint:gosec // it only tells one reply from another
	longer := dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("."), Type: dnsmessage.TypeOPT, Class: aDatagram}, Body: &dnsmessage.OPTResource{}}
	q.text, err = (&dnsmessage.Message{Header: dnsmessage.Header{ID: q.id, RecursionDesired: true}, Questions: []dnsmessage.Question{q.asks}, Additionals: []dnsmessage.Resource{longer}}).Pack()
	return q, err
}

// askOne has what one server says, over UDP, and over TCP where that is too long for a
// datagram.
func (a *Asker) askOne(ctx context.Context, server string, q query) ([]dnsmessage.ResourceBody, error) {
	for _, network := range []string{"udp", "tcp"} {
		head, rest, err := a.exchange(ctx, network, server, q)
		if err != nil {
			return nil, err
		}
		if !head.Truncated {
			return says(head, rest, q.asks.Type)
		}
	}
	return nil, errors.New("its answer is cut off")
}

// exchange sends q and has the reply to it, read up to the answers. Whatever else comes in is
// passed over, since anybody can send a datagram that looks like a reply (RFC 5452).
func (a *Asker) exchange(ctx context.Context, network, server string, q query) (head dnsmessage.Header, rest dnsmessage.Parser, err error) {
	ctx, cancel := context.WithTimeout(ctx, aServer)
	defer cancel()
	c, err := a.dial(ctx, network, server)
	if err != nil {
		return head, rest, err
	}
	defer func() { _ = c.Close() }()
	// Once its time is over, and as soon as nobody waits for the answer any more.
	defer context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })()
	if err = send(c, network, q.text); err != nil {
		return head, rest, err
	}
	for {
		reply, err := receive(c, network)
		if err != nil {
			return head, rest, err
		}
		if head, err = rest.Start(reply); err != nil || !head.Response || head.ID != q.id {
			continue
		}
		to, err := rest.Question()
		if err == nil && to.Type == q.asks.Type && strings.EqualFold(to.Name.String(), q.asks.Name.String()) && rest.SkipAllQuestions() == nil {
			return head, rest, nil
		}
	}
}

// send and receive carry one message. Over TCP each has its length ahead (RFC 1035 section
// 4.2.2).
func send(c net.Conn, network string, text []byte) error {
	if network == "tcp" {
		text = append(binary.BigEndian.AppendUint16(nil, uint16(len(text))), text...) //nolint:gosec // one question
	}
	_, err := c.Write(text)
	return err
}

func receive(c net.Conn, network string) ([]byte, error) {
	if network == "udp" {
		text := make([]byte, aDatagram)
		n, err := c.Read(text)
		return text[:n], err
	}
	var size [2]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return nil, err
	}
	text := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err := io.ReadFull(c, text)
	return text, err
}

// says is what a reply says that there is of one type of records, which may be nothing. An
// error is that it says nothing of it.
func says(head dnsmessage.Header, rest dnsmessage.Parser, kind dnsmessage.Type) (records []dnsmessage.ResourceBody, err error) {
	switch head.RCode {
	case dnsmessage.RCodeSuccess:
	case dnsmessage.RCodeNameError:
		return nil, nil
	default:
		return nil, fmt.Errorf("it says %v", head.RCode)
	}
	some := false
	for {
		about, err := rest.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		one := rest
		if err != nil || rest.SkipAnswer() != nil {
			return nil, errNonsense
		}
		some = true
		if about.Type != kind { // such as the CNAME that leads to the others
			continue
		}
		// One that can't be read has a name in it that is none, and is left out as such.
		if record, err := one.Answer(); err == nil {
			records = append(records, record.Body)
		}
	}
	if some || head.Authoritative || head.RecursionAvailable {
		return records, nil
	}
	// It asks no others, and is not in charge itself. Where it says that there is nothing, the
	// SOA record of the zone is beside that (RFC 2308 section 2.2). Else it only names others.
	for {
		about, err := rest.AuthorityHeader()
		if err != nil {
			return nil, errors.New("it names other servers to ask")
		}
		if about.Type == dnsmessage.TypeSOA {
			return nil, nil
		}
		if rest.SkipAuthority() != nil {
			return nil, errNonsense
		}
	}
}

var errNonsense = errors.New("its answer can't be read")
