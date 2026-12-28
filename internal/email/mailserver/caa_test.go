package mailserver

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"golang.org/x/net/dns/dnsmessage"
)

// issue is a CAA record's data: its flags, the length of its tag, the tag and what it says.
func issue(who string) dnsmessage.ResourceBody {
	return &dnsmessage.UnknownResource{Type: caa, Data: append([]byte{0, byte(len("issue"))}, "issue"+who...)}
}

// THAT NOBODY MAY ISSUE A CERTIFICATE IS SAID BY A RECORD, and that there is none by a server
// that has looked: whatever goes wrong there, nobody has said.
//
// Mutation: read a failure or a cut answer as "there is none", or any record as a CAA one.
func TestWhetherThereIsACAARecord(t *testing.T) {
	askOnce(t)
	says := func(code dnsmessage.RCode, has records) server {
		return func(q dnsmessage.Question) (dnsmessage.RCode, records, bool) {
			if q.Type != caa || q.Name.String() != "agents.example.com." {
				t.Errorf("the DNS is asked for %v", q)
			}
			return code, has, true
		}
	}
	for name, c := range map[string]struct {
		server server
		has    bool
	}{
		"a record":                           {says(0, records{caa: {issue(";")}}), true},
		"several":                            {says(0, records{caa: {issue("ca.example"), issue("other.example")}}), true},
		"no such record":                     {says(0, nil), false},
		"no such name":                       {says(dnsmessage.RCodeNameError, nil), false},
		"none, says one that asks no others": {says(hasNone, nil), false},
	} {
		if has, err := c.server.asked().HasCAA(t.Context(), "agents.example.com"); err != nil || has != c.has {
			t.Errorf("%s: it has one: %t, %v", name, has, err)
		}
	}
	for name, fault := range faults {
		synctest.Test(t, func(t *testing.T) {
			every := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return fault.code, nil, fault.speaks })
			if has, err := every.asked().HasCAA(t.Context(), "agents.example.com"); has || !isSilent(err) {
				t.Errorf("%s: it has one: %t, %v; want that nobody said", name, has, err)
			}
		})
	}
	for _, name := range []string{"localhost", "db.internal", strings.Repeat("a", 300) + ".example.com"} {
		if has, err := says(0, nil).asked().HasCAA(t.Context(), name); has || err != nil {
			t.Errorf("%.20s has one: %t, %v", name, has, err)
		}
	}
	if has, err := (names{&noted{}}).HasCAA(t.Context(), "agents.example.com"); has || !isSilent(err) {
		t.Errorf("a resolver that can't be asked says %t, %v", has, err)
	}
}

// AN ANSWER THAT IS TOO LONG FOR ONE DATAGRAM is asked for again over a connection, and a reply
// to another question is no answer.
//
// Mutation: read what is there of a cut answer, or leave out the reply's id or its question.
func TestACutAnswerIsAskedForAgain(t *testing.T) {
	question := dnsmessage.Question{Name: dnsmessage.MustNewName("agents.example.com."), Type: caa, Class: dnsmessage.ClassINET}
	pack := func(change func(m *dnsmessage.Message)) []byte {
		m := dnsmessage.Message{Header: dnsmessage.Header{ID: 7, Response: true, RecursionAvailable: true}, Questions: []dnsmessage.Question{question}}
		change(&m)
		text, err := m.Pack()
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	other := question
	other.Name = dnsmessage.MustNewName("example.org.")
	for name, c := range map[string]struct {
		change func(m *dnsmessage.Message)
		whole  bool
		wrong  bool
	}{
		"an answer":        {func(*dnsmessage.Message) {}, true, false},
		"a cut one":        {func(m *dnsmessage.Message) { m.Truncated = true }, false, false},
		"another's":        {func(m *dnsmessage.Message) { m.ID = 8 }, false, true},
		"a question":       {func(m *dnsmessage.Message) { m.Response = false }, false, true},
		"to another one":   {func(m *dnsmessage.Message) { m.Questions = []dnsmessage.Question{other} }, false, true},
		"without question": {func(m *dnsmessage.Message) { m.Questions = nil }, false, true},
	} {
		if has, whole, err := readCAA(pack(c.change), 7, question); has || whole != c.whole || (err != nil) != c.wrong {
			t.Errorf("%s: whole %t, %v", name, whole, err)
		}
	}

	var networks []string
	r := resolver(func(ctx context.Context, network, _ string) (net.Conn, error) {
		networks = append(networks, network)
		return aCAAServer(network == "udp"), nil
	})
	has, err := askCAA(t.Context(), r.Dial, "192.0.2.53:53", question.Name)
	if err != nil || !has || !slices.Equal(networks, []string{"udp", "tcp"}) {
		t.Errorf("after a cut answer it says %t, %v, asked over %q", has, err, networks)
	}
}

// aCAAServer is a connection to a server that has one CAA record, and says so over TCP alone.
func aCAAServer(short bool) net.Conn {
	near, far := net.Pipe()
	go func() {
		defer func() { _ = far.Close() }()
		text, err := readFramed(far)
		if err != nil {
			return
		}
		var m dnsmessage.Message
		if m.Unpack(text) != nil {
			return
		}
		m.Response, m.RecursionAvailable, m.Truncated, m.Additionals = true, true, short, nil
		if !short {
			m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: m.Questions[0].Name, Type: caa, Class: dnsmessage.ClassINET}, Body: issue(";")}}
		}
		if text, err = m.Pack(); err == nil {
			_, _ = far.Write(framed(text))
		}
	}()
	return near
}

// The servers are Go's own choice, or an answer about certificates would come from elsewhere
// than all the others.
func TestTheServersOfThisMachine(t *testing.T) {
	for conf, want := range map[string][]string{
		"": {"127.0.0.1:53", "[::1]:53"},
		"# set by hand\nsearch example.com\nnameserver 192.0.2.53\nnameserver 2001:db8::53\noptions edns0\n": {"192.0.2.53:53", "[2001:db8::53]:53"},
		"nameserver\nnameserver dns.example.com\nnameserver 192.0.2.1\nnameserver 192.0.2.2\nnameserver 192.0.2.3\nnameserver 192.0.2.4": {
			"192.0.2.1:53", "192.0.2.2:53", "192.0.2.3:53"},
	} {
		if got := serversIn(conf); !slices.Equal(got, want) {
			t.Errorf("%q names %q, want %q", conf, got, want)
		}
	}
}
