package mailserver

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/jsonwhole"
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
		"a name with a part missing":   asks1(kindIP, "example..com."),
		"a name that begins with one":  asks1(kindIP, ".example.com."),
		"a dot alone":                  asks1(kindIP, "."),
		"a name with other signs":      asks1(kindIP, "a b.example.com."),
		"a name with a line in it":     asks1(kindTXT, "example.com.\nevil."),
		"a name that is too long":      asks1(kindTXT, strings.Repeat("abcdefg.", 32)),
		"a record there is not":        asks1("any", "example.com."),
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
	z := dns(map[string][]string{"A inside.example.com.": {"10.0.0.5", "172.16.3.4", "192.168.1.1", "100.64.0.1", "169.254.169.254", "fd00::1", "fe80::1", "::ffff:10.0.0.6"},
		"A both.example.com.": {"10.0.0.5", client, "2606:4700::1"}, "A listed.example.com.": {"127.0.0.9"}, "A silent.example.com.": {}})
	for name, want := range map[string]answer{
		"inside.example.com.": {},
		"both.example.com.":   {IPs: []netip.Addr{netip.MustParseAddr(client), netip.MustParseAddr("2606:4700::1")}},
		// What an `exists` is made of, by which Salesforce lists its servers.
		"listed.example.com.":  {IPs: []netip.Addr{netip.MustParseAddr("127.0.0.9")}},
		"nowhere.example.com.": {},
		"silent.example.com.":  {Silent: true},
	} {
		if got, err := asking(z).answer(t.Context(), asks1(kindIP, name)); err != nil || got.Silent != want.Silent || !slices.Equal(got.IPs, want.IPs) {
			t.Errorf("%s is answered with %+v (%v), want %+v", name, got, err, want)
		}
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

// A STRANGER'S SILENT DNS SERVERS HOLD ONE OF THE TWO PLACES FOR AN EMAIL ONLY SO LONG, and
// one that is silent leaves time for the others.
func TestSilentServersHaveTheirTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := asking(aSlowOne{time.Hour})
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
	f.Add([]byte(`{"ask":{"kind":"txt","name":"example.com."}}` + "\n" + `{"ask":{"kind":"ip","name":"db.internal."}}` + "\n" + `{"result":{"proven":"no","both":"no","reason":"no_from"},"received":3}`))
	f.Add([]byte(`{"ask":{"kind":"ptr","name":"93.184.215.14"}}` + "\n" + `{"ask":{"kind":"mx","name":"example.com."},"received":1}`))
	f.Add([]byte(`{"result":{"writer":"ada@example.com","proven":"yes","domain":"example.com","both":"no","spf":{"domain":"example.com","verdict":"pass","aligned":"yes"}},"received":101}`))
	f.Add([]byte(`{"ask":{"kind":"ptr","name":"10.0.0.1"}}`))
	f.Fuzz(func(t *testing.T, text []byte) {
		n := &noted{}
		q := asking(names{n})
		for line := range bytes.Lines(text) {
			var said proving
			if strictly(line, &said) != nil {
				return
			}
			if said.Ask == nil {
				if r, err := said.proof(); err == nil && !r.Valid() {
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
				if whole, is := absolute(name); kind == "ptr" && name != client || kind != "ptr" && (!is || whole != name || name != strings.ToLower(name)) {
					t.Fatalf("%s has the DNS asked %q", line, asked)
				}
			}
			if n.asked = nil; err != nil {
				return
			}
		}
	})
}

// The type that answers inside the process is what the libraries ask.
var _ mailproof.Resolver = asks{}

// silentFor is a DNS that is silent about one question, and else as another.
type silentFor struct {
	mailproof.Resolver
	what string
}

func (s silentFor) LookupTXT(ctx context.Context, name string) ([]string, error) {
	if s.what == "TXT "+name {
		return nil, errSilent
	}
	return s.Resolver.LookupTXT(ctx, name)
}

func (s silentFor) LookupIPAddr(ctx context.Context, name string) ([]net.IPAddr, error) {
	if s.what == "A "+name {
		return nil, errSilent
	}
	return s.Resolver.LookupIPAddr(ctx, name)
}
