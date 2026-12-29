package mailserver

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/jsonwhole"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// asking is the DNS of one proof as the engine has it.
func asking(names mailproof.Resolver) *questions {
	return New(Options{Names: names}).questions(netip.MustParseAddr(client))
}

func asks1(kind kind, name string) proving { return proving{Ask: &question{Kind: kind, Name: name}} }

// THE PROCESS OF A PROOF ASKS WHAT A PROOF ASKS, and what else it asks is a lie: it was
// broken into, and looks around.
func TestWhatAProofMayAsk(t *testing.T) {
	z := dns(map[string][]string{"PTR " + client: {"server.example.com."}})
	for name, said := range map[string]proving{
		"the names of another address": asks1(kindPTR, "10.0.0.5"),
		"the names of no address":      asks1(kindPTR, "example.com."),
		"no name":                      asks1(kindTXT, ""),
		"a name without its dot":       asks1(kindTXT, "example.com"),
		"a name in capitals":           asks1(kindMX, "Example.com."),
		"a name with a part missing":   asks1(kindIP4, "example..com."),
		"a name that begins with one":  asks1(kindIP4, ".example.com."),
		"a dot alone":                  asks1(kindIP4, "."),
		"a name with other signs":      asks1(kindIP4, "a b.example.com."),
		"a name with a line in it":     asks1(kindTXT, "example.com.\nevil."),
		"a name that is too long":      asks1(kindTXT, strings.Repeat("abcdefg.", 32)),
		"a record there is not":        asks1("any", "example.com."),
		"both families at once":        asks1("ip", "example.com."),
		"nothing":                      asks1("", ""),
		"an answer beside it":          {Ask: &question{Kind: kindTXT, Name: "example.com."}, Result: &mailproof.Result{}},
		"a number beside it":           {Ask: &question{Kind: kindTXT, Name: "example.com."}, Received: 1},
	} {
		var bad lie
		if a, err := asking(z).answer(t.Context(), said); !errors.As(err, &bad) {
			t.Errorf("%s: it is answered with %+v, %v", name, a, err)
		}
		if asked := z.questions(); len(asked) > 0 {
			t.Fatalf("%s: the DNS is asked %q", name, asked)
		}
	}

	q := asking(z)
	for n := range mailproof.MaxQuestions {
		if _, err := q.answer(t.Context(), asks1(kindTXT, fmt.Sprintf("a%d.example.com.", n))); err != nil {
			t.Fatalf("question %d is a lie: %v", n+1, err)
		}
	}
	var bad lie
	if _, err := q.answer(t.Context(), asks1(kindTXT, "one-more.example.com.")); !errors.As(err, &bad) {
		t.Errorf("one more than %d is answered: %v", mailproof.MaxQuestions, err)
	}
	if n := len(z.questions()); n != mailproof.MaxQuestions {
		t.Errorf("the DNS is asked %d questions", n)
	}

	// The client's own is asked for in either spelling of it.
	for _, at := range []string{client, "::ffff:" + client} {
		q := New(Options{Names: z}).questions(netip.MustParseAddr(at))
		if a, err := q.answer(t.Context(), asks1(kindPTR, client)); err != nil || !slices.Equal(a.Text, []string{"server.example.com."}) {
			t.Errorf("a client at %s has the names %+v, %v", at, a, err)
		}
	}
}

// NOBODY LEARNS FROM A PROOF WHAT IS IN THE COMPANY'S NETWORK. An SPF record is a stranger's
// text, and says yes or no to him by what an address is or that there is one at all.
func TestAProofShowsNothingOfTheNetwork(t *testing.T) {
	four, six, listed := netip.MustParseAddr(client), netip.MustParseAddr("2606:4700::1"), netip.MustParseAddr("127.0.0.9")
	z := dns(map[string][]string{
		"A inside.example.com.":    {"10.0.0.5", "172.16.3.4", "192.168.1.1", "100.64.0.1", "169.254.169.254", "0.0.0.0", "168.63.129.16"},
		"AAAA inside.example.com.": {"fd00::1", "fe80::1", "fe80::1%eth0", "::ffff:10.0.0.6", "::", "ff02::1"},
		"A both.example.com.":      {"10.0.0.5", client},
		"AAAA both.example.com.":   {"fd00::1", six.String()},
		"A listed.example.com.":    {listed.String()},
		"A silent.example.com.":    {},
	})
	r := recorder(t)
	q := New(Options{Names: z, Metrics: r}).questions(netip.MustParseAddr(client))
	for question, want := range map[question]answer{
		{kindIP4, "inside.example.com."}: {},
		{kindIP6, "inside.example.com."}: {},
		{kindIP4, "both.example.com."}:   {IPs: []netip.Addr{four}},
		{kindIP6, "both.example.com."}:   {IPs: []netip.Addr{six}},
		// What an `exists` is made of, by which Salesforce lists its servers.
		{kindIP4, "listed.example.com."}:  {IPs: []netip.Addr{listed}},
		{kindIP4, "nowhere.example.com."}: {},
		{kindIP4, "silent.example.com."}:  {Silent: true},
	} {
		if got, err := q.answer(t.Context(), proving{Ask: &question}); err != nil || got.Silent != want.Silent || !slices.Equal(got.IPs, want.IPs) {
			t.Errorf("%+v is answered with %+v (%v), want %+v", question, got, err, want)
		}
	}
	// Which tells an admin that it is his DNS servers that keep email out.
	want := []string{"ip4 none 2", "ip4 records 2", "ip4 silence 1", "ip6 none 1", "ip6 records 1"}
	if got := counted(r, metrics.EmailDNSQuestions); !slices.Equal(got, want) {
		t.Errorf("counted are %q, want %q", got, want)
	}
}

// AN ANSWER THAT IS TOO LONG TO HAND ON IS NONE THAT ANYBODY GAVE, and ends no process.
func TestAnAnswerThatIsTooLong(t *testing.T) {
	many := make([]string, 4096) // as many as a DNS message holds
	for i := range many {
		many[i] = strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + ".example.com."
	}
	z := dns(map[string][]string{"MX example.com.": many, "PTR " + client: many, "TXT example.com.": {strings.Repeat("\x01", 64<<10-1)}})
	for kind, name := range map[kind]string{kindMX: "example.com.", kindPTR: client} {
		if a, err := asking(z).answer(t.Context(), asks1(kind, name)); err != nil || !a.Silent || len(a.Text)+len(a.Hosts) > 0 {
			t.Errorf("%s: it is answered with %d records, %v", kind, len(a.Text)+len(a.Hosts), err)
		}
	}
	a, err := asking(z).answer(t.Context(), asks1(kindTXT, "example.com."))
	if text, bad := json.Marshal(a); err != nil || bad != nil || a.Silent || len(text) > 1<<20 {
		t.Errorf("the longest text there can be is %d bytes to hand on, silent %t (%v, %v)", len(text), a.Silent, err, bad)
	}
}

// A STRANGER'S SILENT DNS SERVERS HOLD UP HIS OWN EMAIL ONLY SO LONG, since whoever brought it
// waits, and one that is silent leaves time for the others.
func TestSilentServersHaveTheirTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		silent := server(func(dnsmessage.Question) (dnsmessage.RCode, records, bool) { return 0, nil, false })
		q := asking(oneAfterTheOther(silent, silent))
		began := time.Now()
		for n, want := range []time.Duration{5 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second} {
			a, err := q.answer(t.Context(), asks1(kindTXT, "example.com."))
			if after := time.Since(began); err != nil || !a.Silent || after != want {
				t.Errorf("after question %d it is %v: %+v, %v", n+1, after, a, err)
			}
		}
	})
	synctest.Test(t, func(t *testing.T) {
		// What answers has all the questions there are.
		q := asking(aSlowOne{100 * time.Millisecond})
		for n := range mailproof.MaxQuestions {
			if a, err := q.answer(t.Context(), asks1(kindTXT, "example.com.")); err != nil || a.Silent {
				t.Errorf("question %d: %+v, %v", n+1, a, err)
			}
		}
	})
}

// strictly reads a message as one of a process is read.
func strictly(text []byte, v any) error {
	return jsonv2.Unmarshal(text, v, jsonv2.JoinOptions(jsonwhole.Rule, jsonv2.MatchCaseInsensitiveNames(false),
		jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false)))
}

// Whatever the process of a proof says, one line after the other: the engine asks the DNS
// for no more than a proof may, and what it takes for a result can be one.
func FuzzWhatAProofSays(f *testing.F) {
	f.Add([]byte(`{"ask":{"kind":"txt","name":"example.com."}}` + "\n" + `{"ask":{"kind":"ip4","name":"db.internal."}}` + "\n" + `{"result":{"proven":"no","both":"no","reason":"no_from"},"received":3}`))
	f.Add([]byte(`{"ask":{"kind":"ptr","name":"93.184.215.14"}}` + "\n" + `{"ask":{"kind":"mx","name":"example.com."},"received":1}`))
	f.Add([]byte(`{"result":{"writer":"ada@example.com","proven":"yes","both":"no","spf":{"domain":"example.com","verdict":"pass","aligned":"yes"}},"received":101}`))
	f.Add([]byte(`{"ask":{"kind":"ptr","name":"10.0.0.1"}}`))
	f.Fuzz(func(t *testing.T, text []byte) {
		n := &noted{}
		q := asking(n.dns())
		for line := range bytes.Lines(text) {
			var said proving
			if strictly(line, &said) != nil {
				return
			}
			if said.Ask == nil {
				if said.proves() == nil && !said.Result.Valid() {
					t.Fatalf("%s is taken for a proof", line)
				}
				return
			}
			_, err := q.answer(t.Context(), said)
			var bad lie
			if err != nil && !errors.As(err, &bad) {
				t.Fatalf("%s comes to %v", line, err)
			}
			for _, asked := range n.asked {
				kind, name, _ := strings.Cut(asked, " ")
				if whole, is := absolute(name); !is || whole != name || name != strings.ToLower(name) || kind == "PTR" && name != reverseName(q.client) {
					t.Fatalf("%s has the DNS asked %q", line, asked)
				}
			}
			if n.asked = nil; err != nil {
				return
			}
		}
	})
}

// crowded is a DNS that has something under every name, by what stands in it: records like
// these for most, nothing for some, and silence for others.
type crowded struct {
	record string
	client netip.Addr
}

func (c crowded) says(name string) error {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(name))
	switch sum.Sum32() % 8 {
	case 0:
		return errNone
	case 1:
		return errSilent
	}
	return nil
}

func have[T any](records []T, err error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	return records, nil
}

func (c crowded) LookupTXT(_ context.Context, name string) ([]string, error) {
	if strings.HasPrefix(name, "_dmarc.") {
		return have([]string{"v=DMARC1; p=none"}, c.says(name))
	}
	return have([]string{"something else", c.record}, c.says("txt "+name))
}

func (c crowded) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	return have([]*net.MX{{Host: "a." + name, Pref: 10}, {Host: "b.example.org.", Pref: 20}}, c.says("mx "+name))
}

func (c crowded) LookupAddr(_ context.Context, addr string) ([]string, error) {
	return have([]string{"mail.example.com.", "c.example.org."}, c.says(addr))
}

func (c crowded) LookupNetIP(_ context.Context, network, name string) ([]netip.Addr, error) {
	ips := []netip.Addr{netip.MustParseAddr("127.0.0.2")}
	if c.client.Unmap().Is4() == (network == "ip4") && strings.HasPrefix(name, "b") {
		ips = append(ips, c.client.Unmap())
	}
	return have(ips, c.says(network+" "+name))
}

// A PROOF THAT ASKS THROUGH THE ENGINE COMES TO THE SAME AS ONE THAT ASKS THE DNS, whatever
// stands in a stranger's records, and none of its questions is taken for a lie: the honest
// email of a domain with an odd record would be refused for good.
func FuzzAProofThroughTheEngine(f *testing.F) {
	const letter = "From: ada@example.com\r\nDKIM-Signature: v=1; a=rsa-sha256; d=example.com; s=s; h=from:subject; bh=AAAA; b=AAAA\r\n\r\nHello\r\n"
	four, six := []byte{93, 184, 215, 14}, netip.MustParseAddr("2606:4700::1").AsSlice()
	for _, record := range []string{"v=spf1 a mx ptr exists:%{i}._spf.%{d} include:%{l}.example.net redirect=example.org",
		"v=spf1 a:%{h} mx:%{d2} include:%{ir}.%{v}.example.net ptr:example.org -all", "v=spf1 exists:%{S}.%{L}.%{O}.%{p}.example.com ~all",
		"v=spf1 a:Example.COM a:x_y.example.com. a:a..b a:-.example.com ip4:93.184.215.14 -all", "v=DKIM1; p=AAAA"} {
		f.Add(record, "mail.example.com", "ada@example.com", four, letter)
		f.Add(record, "[93.184.215.14]", "", six, letter)
	}
	f.Fuzz(func(t *testing.T, record, helo, from string, client []byte, letter string) {
		at, is := netip.AddrFromSlice(client)
		if !is || !utf8.ValidString(record+helo) {
			return
		}
		e := mailproof.Envelope{Client: at, Helo: helo}
		e.From, _ = mailtext.ParseAddress(from)
		c := crowded{record, at}
		want, err := mailproof.Check(t.Context(), c, e, []byte(letter))
		if err != nil {
			t.Fatal(err)
		}
		q := New(Options{Names: c}).questions(at)
		got, err := mailproof.Check(t.Context(), asks(func(ctx context.Context, asked question) (heard answer, err error) {
			a, err := q.answer(ctx, proving{Ask: &asked})
			if err != nil {
				t.Errorf("%+v is taken for a lie: %v", asked, err)
			}
			text, err := json.Marshal(a)
			if err == nil {
				err = strictly(text, &heard)
			}
			return heard, err
		}), e, []byte(letter))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("through the engine it is %+v, %v, want %+v", got, err, want)
		}
	})
}
