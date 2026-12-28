package mailserver

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"golang.org/x/net/dns/dnsmessage"
)

// THE DNS SERVERS OF THIS MACHINE ARE ASKED AND NOT SYSTEMD-RESOLVED IN FRONT OF THEM: for a mail
// server that is called as its machine is, that answers by itself, and an entry that is missing
// would look right, and one that is right would look wrong.
func TestTheServersOfThisMachine(t *testing.T) {
	const behind = "# This is /run/systemd/resolve/resolv.conf managed by man:systemd-resolved(8).\nnameserver 192.0.2.7\nnameserver fe80::1%eth0\nsearch .\n"
	for name, c := range map[string]struct {
		own, behind string
		want        []string
	}{
		"nobody named": {"", "", []string{"127.0.0.1:53", "[::1]:53"}},
		"set by hand": {"# by hand\nsearch example.com\nnameserver 192.0.2.53\nnameserver 2001:db8::53\noptions edns0\n", behind,
			[]string{"192.0.2.53:53", "[2001:db8::53]:53"}},
		"what is no server": {"nameserver\nnameserver dns.example.com\nnameserver 192.0.2.1\n", "", []string{"192.0.2.1:53"}},
		"more than three": {"nameserver 192.0.2.1\nnameserver 192.0.2.2\nnameserver 192.0.2.3\nnameserver 192.0.2.4", "",
			[]string{"192.0.2.1:53", "192.0.2.2:53", "192.0.2.3:53"}},
		"systemd-resolved":                {"nameserver 127.0.0.53\noptions edns0 trust-ad\nsearch .\n", behind, []string{"192.0.2.7:53", "[fe80::1%eth0]:53"}},
		"its second address":              {"nameserver 127.0.0.54\n", behind, []string{"192.0.2.7:53", "[fe80::1%eth0]:53"}},
		"it beside another":               {"nameserver 127.0.0.53\nnameserver 192.0.2.1\n", behind, []string{"192.0.2.1:53"}},
		"it alone, which names no others": {"nameserver 127.0.0.53\n", "# No DNS servers known.\n", []string{"127.0.0.53:53"}},
	} {
		if got := serversIn(c.own, c.behind); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// What comes back is what the DNS says, whole and in its order.
func TestWhatTheDNSSays(t *testing.T) {
	mx := func(host string, pref uint16) dnsmessage.ResourceBody {
		return &dnsmessage.MXResource{MX: dnsmessage.MustNewName(host), Pref: pref}
	}
	n := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) {
		return 0, records{
			dnsmessage.TypeTXT: {&dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName("other.example.")},
				&dnsmessage.TXTResource{TXT: []string{"v=spf1 ip4:", "192.0.2.1 -all"}}, &dnsmessage.TXTResource{TXT: []string{"another"}}},
			dnsmessage.TypeMX: {mx("second.example.", 20), mx("first.example.", 10), mx(".", 0)},
		}, true
	}).asked()
	if texts, err := n.LookupTXT(t.Context(), "example.com"); err != nil || !slices.Equal(texts, []string{"v=spf1 ip4:192.0.2.1 -all", "another"}) {
		t.Errorf("the texts are %q, %v", texts, err)
	}
	var hosts []string
	servers, err := n.LookupMX(t.Context(), "example.com")
	for _, r := range servers {
		hosts = append(hosts, r.Host)
	}
	if err != nil || !slices.Equal(hosts, []string{".", "first.example.", "second.example."}) {
		t.Errorf("the mail servers are %q, %v", hosts, err)
	}
	for addr, at := range map[string]string{
		"192.0.2.1": "1.2.0.192.in-addr.arpa.", "::ffff:192.0.2.1": "1.2.0.192.in-addr.arpa.",
		"2001:db8::cdef": "f.e.d.c.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa.",
	} {
		has := serving(map[string][]string{"PTR " + at: {"mx.example.com."}}).asked()
		if names, err := has.LookupAddr(t.Context(), addr); err != nil || !slices.Equal(names, []string{"mx.example.com."}) {
			t.Errorf("the names of %s are %q, %v", addr, names, err)
		}
	}
}

// A PACKET GETS LOST: the one server that there is hears the question again.
func TestALostQuestionIsAskedAgain(t *testing.T) {
	for kind, ask := range ways {
		synctest.Test(t, func(t *testing.T) {
			var times atomic.Int32
			n := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, full, times.Add(1) > 1 }).asked()
			if many, err := ask(t.Context(), n); many != 1 || err != nil {
				t.Errorf("%v: %d records and %v, asked %d times", kind, many, err, times.Load())
			}
		})
	}
}

// altered is a reply that somebody changed.
func altered(reply []byte, change func(m *dnsmessage.Message)) []byte {
	var m dnsmessage.Message
	if err := m.Unpack(reply); err != nil {
		panic(err)
	}
	change(&m)
	reply, err := m.Pack()
	if err != nil {
		panic(err)
	}
	return reply
}

// ANYBODY CAN SEND A DATAGRAM THAT LOOKS LIKE A REPLY. What is none is passed over, and the right
// one behind it is heard.
func TestAForgedReplyIsPassedOver(t *testing.T) {
	for name, change := range map[string]func(m *dnsmessage.Message){
		"with another number": func(m *dnsmessage.Message) { m.ID++ },
		"that is a question":  func(m *dnsmessage.Message) { m.Response = false },
		"without a question":  func(m *dnsmessage.Message) { m.Questions = nil },
		"about another name":  func(m *dnsmessage.Message) { m.Questions[0].Name = dnsmessage.MustNewName("example.org.") },
		"about another type":  func(m *dnsmessage.Message) { m.Questions[0].Type = dnsmessage.TypeSOA },
	} {
		synctest.Test(t, func(t *testing.T) {
			n := dnsServerThat([]string{"192.0.2.1:53"}, func(_, _ string, text []byte) [][]byte {
				forged := altered(answers.reply(text), func(m *dnsmessage.Message) {
					m.Answers = append(m.Answers, m.Answers...)
					change(m)
				})
				return [][]byte{[]byte("I am no DNS server"), forged, answers.reply(text)}
			})
			for kind, ask := range ways {
				if many, err := ask(t.Context(), n); many != 1 || err != nil {
					t.Errorf("%v behind one %s: %d records and %v", kind, name, many, err)
				}
			}
		})
	}
}

// AN ANSWER THAT IS TOO LONG FOR ONE DATAGRAM is asked for again over a connection, and what there
// is of it is not taken for all.
func TestACutAnswerIsAskedForAgain(t *testing.T) {
	for whole, over := range map[bool]string{true: "udp", false: "udp and tcp"} {
		synctest.Test(t, func(t *testing.T) {
			n := dnsServerThat([]string{"192.0.2.1:53"}, func(network, _ string, text []byte) [][]byte {
				return [][]byte{altered(answers.reply(text), func(m *dnsmessage.Message) {
					if strings.Contains(over, network) {
						m.Truncated = true
						return
					}
					m.Answers = append(m.Answers, m.Answers...)
				})}
			})
			for kind, ask := range ways {
				many, err := ask(t.Context(), n)
				if whole && (many != 2 || err != nil) || !whole && (many != 0 || !isSilent(err)) {
					t.Errorf("%v, cut over %s: %d records and %v", kind, over, many, err)
				}
			}
		})
	}
}

// property is a CAA record's data: its flags, the length of its tag, the tag and what it says.
func property(tag, says string) dnsmessage.ResourceBody {
	return &dnsmessage.UnknownResource{Type: caa, Data: append([]byte{0, byte(len(tag))}, tag+says...)}
}

// WHO MAY ISSUE A CERTIFICATE IS SAID BY ONE KIND OF RECORD, and that there is none by a server
// that has looked: whatever goes wrong there, nobody has said.
func TestWhetherARecordSaysWhoMayIssueCertificates(t *testing.T) {
	const name = "agents.example.com"
	says := func(code dnsmessage.RCode, has ...dnsmessage.ResourceBody) names {
		return server(func(q dnsmessage.Question) (dnsmessage.RCode, records, bool) {
			if q.Type != caa || q.Name.String() != name+"." {
				t.Errorf("the DNS is asked for %v", q)
			}
			return code, records{caa: has}, true
		}).asked()
	}
	report := property("iodef", "mailto:security@example.com")
	for what, c := range map[string]struct {
		dns names
		has bool
	}{
		"nobody may":                         {says(0, property("issue", ";")), true},
		"some may, and one hears of it":      {says(0, report, property("ISSUE", "ca.example"), property("issue", "other.example")), true},
		"one hears of it alone":              {says(0, report), false},
		"for a name with a star alone":       {says(0, property("issuewild", ";")), false},
		"a tag that is cut off":              {says(0, &dnsmessage.UnknownResource{Type: caa, Data: []byte("\x00\x05iss")}), false},
		"no such record":                     {says(0), false},
		"no such name":                       {says(dnsmessage.RCodeNameError), false},
		"none, says one that asks no others": {says(hasNone), false},
	} {
		if has, err := c.dns.HasCAA(t.Context(), name); err != nil || has != c.has {
			t.Errorf("%s: it has one: %t, %v", what, has, err)
		}
	}
	for what, fault := range faults {
		synctest.Test(t, func(t *testing.T) {
			every := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return fault.code, nil, fault.speaks })
			if has, err := every.asked().HasCAA(t.Context(), name); has || !isSilent(err) {
				t.Errorf("%s: it has one: %t, %v; want that nobody said", what, has, err)
			}
		})
	}
	for _, inside := range []string{"localhost", "db.internal", strings.Repeat("a", 64) + ".example.com", strings.Repeat("a.", 150) + "example.com"} {
		if has, err := says(0, property("issue", ";")).HasCAA(t.Context(), inside); has || err != nil {
			t.Errorf("%.20s has one: %t, %v", inside, has, err)
		}
	}
	if has, err := (names{&noted{}}).HasCAA(t.Context(), name); has || !isSilent(err) {
		t.Errorf("a resolver that can't be asked says %t, %v", has, err)
	}
}
