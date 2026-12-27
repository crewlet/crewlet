package door

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// real is a world in which emails are proven and read by the packages that do it in the
// engine, with a DNS of TXT records alone.
type real struct {
	*world
	txt map[string]string
}

func (r real) Prove(ctx context.Context, e mailproof.Envelope, file *os.File) (mailproof.Result, error) {
	_ = r.ask(ctx, "prove")
	text, err := os.ReadFile(file.Name())
	if err != nil {
		return mailproof.Result{}, err
	}
	return mailproof.Check(ctx, r, e, text)
}

func (r real) Read(ctx context.Context, file *os.File) (mailread.Message, error) {
	_ = r.ask(ctx, "read")
	text, err := os.ReadFile(file.Name())
	return mailread.Read(text), err
}

func (r real) LookupTXT(_ context.Context, name string) ([]string, error) {
	if record := r.txt[name]; record != "" {
		return []string{record}, nil
	}
	return nil, &net.DNSError{Err: "no such record", IsNotFound: true}
}

func (real) LookupMX(context.Context, string) ([]*net.MX, error)               { return nil, nil }
func (real) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) { return nil, nil }
func (real) LookupAddr(context.Context, string) ([]string, error)              { return nil, nil }

// letter is an email as Tom's mail program writes it, with these lines on top.
func letterText(lines ...string) string {
	return strings.Join(append(lines, "From: Tom <tom@customer.example>", "To: Maya <maya@"+domain+">", "Subject: Plan B",
		"Date: Sun, 27 Dec 2026 12:00:00 +0000", "Message-ID: <1@customer.example>", "", "What does plan B cost?", ""), "\r\n")
}

// TestOverTheWire brings emails as other mail servers do: over TCP, with a real client and
// server on both ends, a real proof, the real reader and the real book.
func TestOverTheWire(t *testing.T) {
	t.Parallel()
	bounce, err := os.ReadFile("../mailread/testdata/messages/bounce.eml")
	if err != nil {
		t.Fatal(err)
	}
	const program = "MIME-Version: 1.0\r\nContent-Type: application/octet-stream; name=offer.exe"
	eve := netip.MustParseAddr("94.1.2.3") // whom no SPF record lists
	for _, c := range []struct {
		what         string
		client       netip.Addr
		from, to     string
		text         string
		word         email.Word
		want         Outcome
		step         smtptalk.Step
		noSuch       bool
		kind         email.Kind
		stateOfFirst email.State
	}{
		{"an honest email", tom, "tom@customer.example", "maya", letterText(), email.WordFine,
			Accepted, smtptalk.StepMessage, false, email.KindMail, email.StateAccepted},
		{"a forged one", eve, "tom@customer.example", "maya", letterText(), email.WordFine,
			Unproven, smtptalk.StepMessage, false, email.KindMail, email.StateRefused},
		{"one with a return address of the forger's", eve, "eve@evil.example", "maya", letterText(), email.WordFine,
			OtherDomain, smtptalk.StepMessage, false, email.KindMail, email.StateRefused},
		{"one with a program", tom, "tom@customer.example", "maya", letterText(program), email.WordFine,
			Program, smtptalk.StepMessage, false, email.KindMail, email.StateRefused},
		{"two writers", tom, "tom@customer.example", "maya", letterText("From: Eve <eve@evil.example>"), email.WordFine,
			NoWriter, smtptalk.StepMessage, false, email.KindMail, email.StateRefused},
		{"spam", tom, "tom@customer.example", "maya", letterText(), email.WordSpam,
			Stopped, smtptalk.StepMessage, false, email.KindMail, email.StateRefused},
		{"to an address that isn't there", tom, "tom@customer.example", "nobody", letterText(), email.WordFine,
			NoSuchAddress, smtptalk.StepRcpt, true, "", ""},
		{"from behind a load balancer", netip.MustParseAddr("10.0.0.5"), "tom@customer.example", "maya", letterText(), email.WordFine,
			PrivateClient, smtptalk.StepGreeting, false, "", ""},
		{"a holiday reply", tom, "", "maya", letterText("Auto-Submitted: auto-replied"), email.WordFine,
			Automatic, smtptalk.StepMessage, false, email.KindAutomatic, email.StateClosed},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.book = books(200)
			w.word(c.word)
			r := real{w, map[string]string{
				"customer.example.": "v=spf1 ip4:" + tom.String() + " -all", "mail.customer.example.": "v=spf1 ip4:" + tom.String() + " -all",
				"_dmarc.customer.example.": "v=DMARC1; p=reject", "evil.example.": "v=spf1 ip4:" + eve.String() + " -all",
			}}
			result := deliver(t, w, r, c.client, smtptalk.Delivery{
				Name: "mail.customer.example", From: address(c.from), To: address(c.to + "@" + domain), Message: strings.NewReader(c.text),
			})
			w.hears(smtptalk.Answer{Code: result.Code}, c.want)
			if said := answerOf(c.want); result.Step != c.step || result.NoSuchAddress() != c.noSuch || result.Enhanced != said.Enhanced {
				t.Errorf("the other server has %+v, want the step %s and the code %s", result, c.step, said.Enhanced)
			}
			has := w.has()
			if c.kind == "" {
				if len(has) != 0 {
					t.Errorf("the book has %+v", has)
				}
				return
			}
			if len(has) != 1 || has[0].Kind != c.kind || has[0].State != c.stateOfFirst {
				t.Fatalf("the book has %+v, want one of the kind %s that is %s", has, c.kind, c.stateOfFirst)
			}
			body, err := w.book.Body(t.Context(), has[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if taken := c.want == Accepted; strings.Contains(body.Text, "What does plan B cost?") != taken {
				t.Errorf("the book has the text %q", body.Text)
			}
		})
	}
	t.Run("a notice that an email did not arrive", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		result := deliver(t, w, real{w, nil}, eve, smtptalk.Delivery{
			Name: "mx.example.org", To: address("r1@" + domain), Message: strings.NewReader(strings.ReplaceAll(string(bounce), "\n", "\r\n")),
		})
		w.hears(smtptalk.Answer{Code: result.Code}, Returned)
	})
}

// deliver has a real client deliver to the door, over TCP.
func deliver(t *testing.T, w *world, mail Mail, client netip.Addr, d smtptalk.Delivery) smtptalk.Result {
	t.Helper()
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var dial net.Dialer
	near, err := dial.DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	door := w.door()
	door.mail = mail
	ended := make(chan error, 1)
	go func() {
		talk := door.Talk()
		defer talk.End()
		ended <- (&smtptalk.Server{Name: "mx." + domain}).Serve(t.Context(), far, client, talk)
	}()
	result, err := smtptalk.Deliver(t.Context(), near, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Errorf("the talk ended with %v", err)
	}
	return result
}

var (
	_ smtptalk.Door      = (*Talk)(nil)
	_ mailproof.Resolver = real{}
)
