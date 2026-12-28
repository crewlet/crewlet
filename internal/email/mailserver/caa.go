package mailserver

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

// caa is the type of a CAA record (RFC 8659), which dnsmessage has no name for.
const caa = dnsmessage.Type(257)

// resolvConf is where a machine keeps its DNS servers (resolv.conf(5)), on each system
// Crewlet runs on.
const resolvConf = "/etc/resolv.conf"

// HasCAA is whether name itself has a CAA record, which says who may issue a certificate for
// it. Go's resolver can't be asked that, so this asks the same servers, over the same
// connections, one after the other until one has said. An error is that nobody did, as
// [Names] says it.
func (n names) HasCAA(ctx context.Context, name string) (bool, error) {
	name, ok := absolute(name)
	if !ok {
		return false, nil
	}
	asked, err := dnsmessage.NewName(name)
	if err != nil {
		return false, nil //nolint:nilerr // a name that is none has no record
	}
	r, is := n.dns.(*net.Resolver)
	if !is {
		return false, errUnasked
	}
	silence := errUnasked
	for _, server := range dnsServers() {
		has, err := askCAA(ctx, r.Dial, server, asked)
		if err == nil {
			return has, nil
		}
		silence = &net.DNSError{Err: "no DNS server answered", Server: server, IsTemporary: true}
	}
	return false, silence
}

// errUnasked is that there is no DNS server to ask.
var errUnasked error = &net.DNSError{Err: "there is no DNS server to ask", IsTemporary: true}

// dnsServers are the ones this machine is set up with, as Go reads them for [Names]: three
// at most, and one on this machine where none is named.
func dnsServers() []string {
	text, _ := os.ReadFile(resolvConf) // where there is none, Go takes the machine itself too
	return serversIn(string(text))
}

func serversIn(conf string) (servers []string) {
	for line := range strings.Lines(conf) {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" || len(servers) == 3 {
			continue
		}
		if _, err := netip.ParseAddr(f[1]); err == nil {
			servers = append(servers, net.JoinHostPort(f[1], "53"))
		}
	}
	if len(servers) == 0 {
		return []string{"127.0.0.1:53", "[::1]:53"}
	}
	return servers
}

// errNoReply is a DNS server that said something else than an answer.
var errNoReply = errors.New("no answer to the question")

// askCAA asks one server, over UDP, and over TCP where the answer is too long for that.
func askCAA(ctx context.Context, dial func(ctx context.Context, network, address string) (net.Conn, error), server string, name dnsmessage.Name) (bool, error) {
	id := uint16(rand.Uint32()) //nolint:gosec // it only tells one reply from another
	var opt dnsmessage.ResourceHeader
	if err := opt.SetEDNS0(aDatagram, dnsmessage.RCodeSuccess, false); err != nil {
		return false, err
	}
	question := dnsmessage.Question{Name: name, Type: caa, Class: dnsmessage.ClassINET}
	text, err := (&dnsmessage.Message{Header: dnsmessage.Header{ID: id, RecursionDesired: true}, Questions: []dnsmessage.Question{question},
		Additionals: []dnsmessage.Resource{{Header: opt, Body: &dnsmessage.OPTResource{}}}}).Pack()
	if err != nil {
		return false, err
	}
	for _, network := range []string{"udp", "tcp"} {
		reply, err := exchange(ctx, dial, network, server, text)
		if err != nil {
			return false, err
		}
		has, whole, err := readCAA(reply, id, question)
		if whole || err != nil {
			return has, err
		}
	}
	return false, errNoReply
}

// aDatagram is how long an answer over UDP may be, which no network on the way cuts up. Go
// says as much of itself.
const aDatagram = 1232

// exchange sends a question and has the reply. As in Go's own resolver a connection that is no
// UDP one has the length of each message before it.
func exchange(ctx context.Context, dial func(ctx context.Context, network, address string) (net.Conn, error), network, server string, text []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, aServer)
	defer cancel()
	c, err := dial(ctx, network, server)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	if by, has := ctx.Deadline(); has {
		if err = c.SetDeadline(by); err != nil {
			return nil, err
		}
	}
	if _, datagrams := c.(net.PacketConn); datagrams {
		if _, err = c.Write(text); err != nil {
			return nil, err
		}
		reply := make([]byte, aDatagram)
		var n int
		n, err = c.Read(reply)
		return reply[:n], err
	}
	if _, err = c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(text))), text...)); err != nil { //nolint:gosec // one question
		return nil, err
	}
	var size [2]byte
	if _, err = io.ReadFull(c, size[:]); err != nil {
		return nil, err
	}
	reply := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err = io.ReadFull(c, reply)
	return reply, err
}

// readCAA is what a reply says to question. It is not whole where the server had more to say
// than it could, and an error is that it said nothing: what failed, or another's reply.
func readCAA(reply []byte, id uint16, question dnsmessage.Question) (has, whole bool, err error) {
	var p dnsmessage.Parser
	head, err := p.Start(reply)
	if err != nil {
		return false, false, err
	}
	if q, err := p.Question(); err != nil || !head.Response || head.ID != id || q.Type != question.Type || !strings.EqualFold(q.Name.String(), question.Name.String()) {
		return false, false, errNoReply
	}
	switch {
	case head.RCode == dnsmessage.RCodeNameError:
		return false, true, nil
	case head.RCode != dnsmessage.RCodeSuccess, p.SkipAllQuestions() != nil:
		return false, false, errNoReply
	case head.Truncated:
		return false, false, nil
	}
	for {
		about, err := p.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			return has, true, nil
		}
		if err != nil {
			return false, false, err
		}
		has = has || about.Type == caa
		if err = p.SkipAnswer(); err != nil {
			return false, false, err
		}
	}
}
