package mailproof_test

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/crewlet/crewlet/internal/email/mailproof"
)

// goResolver is a net.Resolver whose DNS server is z, at the other end of a pipe. The
// server fails for a name whose one record is SERVFAIL or REFUSED.
func (z *zone) goResolver(t *testing.T) *net.Resolver {
	dial := func(context.Context, string, string) (net.Conn, error) {
		here, there := net.Pipe()
		go func() {
			defer there.Close()
			// To Go a pipe is a TCP connection, on which each message has its length ahead.
			for {
				var length [2]byte
				if _, err := io.ReadFull(there, length[:]); err != nil {
					return
				}
				question := make([]byte, binary.BigEndian.Uint16(length[:]))
				if _, err := io.ReadFull(there, question); err != nil {
					return
				}
				answer, err := z.serve(question)
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := there.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...)); err != nil {
					return
				}
			}
		}()
		return here, nil
	}
	return &net.Resolver{PreferGo: true, Dial: dial}
}

// serve answers one question as it comes over the wire.
func (z *zone) serve(message []byte) ([]byte, error) {
	var p dnsmessage.Parser
	h, err := p.Start(message)
	if err != nil {
		return nil, err
	}
	q, err := p.Question()
	if err != nil {
		return nil, err
	}
	records, err := z.ask(strings.TrimPrefix(q.Type.String(), "Type"), q.Name.String())
	code := dnsmessage.RCodeSuccess
	switch {
	case err != nil:
		code = dnsmessage.RCodeNameError
	case records[0] == "SERVFAIL":
		code, records = dnsmessage.RCodeServerFailure, nil
	case records[0] == "REFUSED":
		code, records = dnsmessage.RCodeRefused, nil
	}
	answer := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: h.ID, Response: true, RecursionAvailable: true, RCode: code},
		Questions: []dnsmessage.Question{q},
	}
	for _, r := range records {
		var body dnsmessage.ResourceBody
		switch q.Type {
		case dnsmessage.TypeTXT:
			body = &dnsmessage.TXTResource{TXT: []string{r}}
		case dnsmessage.TypeMX:
			body = &dnsmessage.MXResource{MX: dnsmessage.MustNewName(r)}
		case dnsmessage.TypePTR:
			body = &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(r)}
		case dnsmessage.TypeA:
			body = &dnsmessage.AResource{A: netip.MustParseAddr(r).As4()}
		case dnsmessage.TypeAAAA:
			body = &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr(r).As16()}
		}
		answer.Answers = append(answer.Answers, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class}, Body: body})
	}
	return answer.Pack()
}

// Go's own resolver has its ways to say that there is nothing and that nobody answered.
// Each case is a domain that lists the client, or does not, behind an answer that is odd.
func TestNoneAndSilenceStayApartWithGosOwnResolver(t *testing.T) {
	const (
		six     = "2606:4700::1"
		reverse = "PTR 14.215.184.93.in-addr.arpa"
		mail    = "mail.example.com"
	)
	yes, no, unknown := mailproof.Yes, mailproof.No, mailproof.Unknown
	for name, c := range map[string]struct {
		client  string
		record  string // SPF, with -all behind it
		records map[string][]string
		want    mailproof.Answer
	}{
		"no name":                  {client, "a:" + mail, nil, no},
		"no address":               {client, "a:" + mail, map[string][]string{"MX " + mail: {mail + "."}}, no},
		"a server that fails":      {client, "a:" + mail, map[string][]string{"A " + mail: {"SERVFAIL"}}, unknown},
		"a server that refuses":    {client, "a:" + mail, map[string][]string{"A " + mail: {"REFUSED"}}, unknown},
		"an address":               {client, "a:" + mail, map[string][]string{"A " + mail: {client}, "AAAA " + mail: {"SERVFAIL"}}, yes},
		"an IPv6 address":          {six, "a:" + mail, map[string][]string{"AAAA " + mail: {six}, "A " + mail: {client}}, yes},
		"an IPv6 address alone":    {six, "a:" + mail, map[string][]string{"AAAA " + mail: {six}}, yes},
		"half of what IPv6 takes":  {six, "a:" + mail, map[string][]string{"A " + mail: {client}, "AAAA " + mail: {"REFUSED"}}, unknown},
		"half of what refuses it":  {six, "-a:" + mail + " +all", map[string][]string{"A " + mail: {client}, "AAAA " + mail: {"REFUSED"}}, unknown},
		"the other half":           {six, "exists:" + mail, map[string][]string{"A " + mail: {"REFUSED"}, "AAAA " + mail: {six}}, unknown},
		"what exists for IPv6":     {six, "exists:" + mail, map[string][]string{"A " + mail: {"127.0.0.2"}}, yes},
		"a mail server":            {client, "mx", map[string][]string{"MX example.com": {mail + "."}, "A " + mail: {client}}, yes},
		"one of two that is none":  {client, "mx", map[string][]string{"MX example.com": {mail + ":25.", mail + "."}, "A " + mail: {client}}, yes},
		"mail servers that are no": {client, "mx ip4:" + client, map[string][]string{"MX example.com": {mail + ":25."}}, yes},
		"a reverse name":           {client, "ptr", map[string][]string{reverse: {mail + "."}, "A " + mail: {client}}, yes},
		"one that is an address":   {client, "ptr ip4:" + client, map[string][]string{reverse: {client + "."}}, yes},
		"one with a space in it":   {client, "ptr ip4:" + client, map[string][]string{reverse: {"my " + mail + "."}}, yes},
		"a forger's, that is none": {client, "ptr", map[string][]string{reverse: {"my " + mail + "."}}, no},
		"a forger's silent one":    {client, "ptr", map[string][]string{reverse: {"SERVFAIL"}}, unknown},
	} {
		if c.records == nil {
			c.records = map[string][]string{}
		}
		c.records["TXT example.com"] = []string{"v=spf1 " + c.record + " -all"}
		z := dns(c.records)
		r, err := mailproof.Check(t.Context(), z.goResolver(t), envelope(c.client, mail, "ada@example.com"), []byte(letter))
		if err != nil || r.Proven != c.want {
			t.Errorf("%s: proven %q with %+v, %v; want %q after %q", name, r.Proven, r.SPF, err, c.want, z.asked)
		}
	}
}

// RFC 7208 section 5: an address of the other kind can match nobody, so a DNS server that
// fails for it alone must not matter. And each question costs whoever answers it.
func TestOnlyTheKindOfAddressThatCanMatchIsAskedFor(t *testing.T) {
	records := map[string][]string{"TXT example.com": {"v=spf1 a:mail.example.com -all"}, "A mail.example.com": {client}, "AAAA mail.example.com": {"2606:4700::1"}}
	for address, want := range map[string][]string{
		client:             {"A mail.example.com."},
		"::ffff:" + client: {"A mail.example.com."},
		"2606:4700::1":     {"AAAA mail.example.com.", "A mail.example.com."}, // `exists` is about IPv4 (section 5.7)
	} {
		z := dns(records)
		r := check(t, z, envelope(address, "mail.example.com", "ada@example.com"), letter)
		got := slices.DeleteFunc(z.asked, func(q string) bool { return strings.HasPrefix(q, "TXT ") })
		if r.Proven != mailproof.Yes || !slices.Equal(got, want) {
			t.Errorf("from %s: proven %q after %q, want %q", address, r.Proven, got, want)
		}
	}
}

// The hosts file may have a name with the other kind of address alone. Go then says so,
// and asks nobody else.
func TestANameWithTheOtherKindOfAddressAloneHasNone(t *testing.T) {
	z := dns(map[string][]string{"TXT example.com": {"v=spf1 a:mail.example.com ip4:" + client + " -all"}})
	z.answer = func(_ int, question string) ([]string, error, bool) {
		return nil, &net.AddrError{Err: "no suitable address found", Addr: "mail.example.com."}, question == "A mail.example.com"
	}
	if r := check(t, z, from("ada@example.com"), letter); r.Proven != mailproof.Yes {
		t.Errorf("%+v after %q", r, z.asked)
	}
}
