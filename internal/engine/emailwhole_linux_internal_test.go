//go:build linux

package engine

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// adasServer is the mail server of Ada's company, on a real socket: it takes every email that it is
// brought and keeps it.
type adasServer struct {
	at   net.Listener
	took chan brought
}

// brought is an email as another server's door has it.
type brought struct {
	smtptalk.Envelope
	words []byte
}

func aServerOfAdas(t *testing.T) *adasServer {
	t.Helper()
	at, err := listenAt(t.Context(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	someones := httptest.NewTLSServer(http.NotFoundHandler()) // for its certificate alone
	t.Cleanup(someones.Close)
	s := &adasServer{at: at, took: make(chan brought, 8)}
	speaks := smtptalk.Server{Name: "mail.client.example", TLS: &tls.Config{Certificates: someones.TLS.Certificates}}
	var talks sync.WaitGroup
	talks.Go(func() {
		for {
			conn, err := at.Accept()
			if err != nil {
				return
			}
			talks.Go(func() { _ = speaks.Serve(t.Context(), conn, mailOne, s) })
		}
	})
	t.Cleanup(func() { _ = at.Close(); talks.Wait() })
	return s
}

var hersIsAYes = smtptalk.Answer{Code: 250, Enhanced: "2.0.0", Text: "Taken"}

func (*adasServer) Connect(context.Context, netip.Addr) smtptalk.Answer     { return hersIsAYes }
func (*adasServer) Mail(context.Context, smtptalk.Envelope) smtptalk.Answer { return hersIsAYes }
func (*adasServer) Rcpt(context.Context, mailtext.Address) smtptalk.Answer  { return hersIsAYes }
func (*adasServer) Unheard(context.Context)                                 {}
func (s *adasServer) Message(_ context.Context, e smtptalk.Envelope, words io.Reader) smtptalk.Answer {
	all, err := io.ReadAll(words)
	if err != nil {
		return smtptalk.Answer{}
	}
	s.took <- brought{e, all}
	return hersIsAYes
}

// lenient is a checking model that finds nothing, in the word that each check has for it: of an email that
// came, and of one with these words of an agent, whose question it hands on.
type lenient struct {
	ours  string
	asked chan string
}

func (lenient) Model() string { return "lenient" }

func (m lenient) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	word := email.WordFine
	if question := req.Messages[1].Content; strings.Contains(question, m.ours) {
		word = email.WordSend
		m.asked <- question
	}
	return (&promptModel{word: string(word)}).Complete(ctx, req)
}

// A STRANGER'S EMAIL GOES IN AND ITS ANSWER OUT, with nobody between: Ada's mail server brings a letter to
// the port, the checks find nothing in it, the agent is started with its words and answers with its tool, the
// answer is checked as well, and Ada's server is brought it once, encrypted, as an answer to her letter, from
// the agent's address, with what proves it at her side. The company sees then that others get in, and what
// is left of its budgets.
//
// WHAT THE CHECK READS IS WHAT ADA GETS, word for word, however the agent wrote it: the blanks that only
// look like one are ordinary ones in both. Of the two signs that nobody sees, the one that a heart needs
// reaches her and the other one doesn't, and the check is told of each.
//
// Everything of it is real but the models, the DNS, and where the other server stands.
//
// The settings write the company's names in capitals, which makes them no other names.
func TestAStrangersEmailIsAnswered(t *testing.T) {
	t.Parallel()
	const (
		wrote  = "Yes,\u00a0it is good \u200buntil the end of\u2009January. \r\n\u2764\ufe0f\t\n"
		answer = "Yes, it is good until the end of January.\n\u2764"
	)
	ada := aServerOfAdas(t)
	run := func(offered []string) llmtest.Run {
		if offers(offered, runner.SubmitReviewTool) {
			return calling(runner.SubmitReviewTool, map[string]any{"decision": "done"}, llmtest.DefaultUsage)
		}
		played := calling(builtin.SendEmailTool, map[string]any{"text": wrote}, llmtest.DefaultUsage)
		played.Responses = append(played.Responses, calling(runner.SubmitWorkTool, map[string]any{"outcome": "delivered",
			"summary": "I answered Ada.", "deliveries": []string{builtin.SendEmailTool}}, llmtest.DefaultUsage).Responses...)
		return played
	}
	models, err := phase.NewRegistry([]phase.Entry{{Key: "big", Provider: phasedHarness{model: "big", pick: run}}, runnerEntry(t)})
	if err != nil {
		t.Fatal(err)
	}
	briefs, asked, play := make(chan string, 8), make(chan string, 8), modelPlayer(t, run)
	// The agent's runs start on the second model of its two, since the first is played, which no box can run.
	doc := strings.NewReplacer("agents.example.com", "Agents.Example.com", "{name: Maya, llm: big}", "{name: Maya, llm: [big, "+runnerKey+"]}",
		"    big: {model: sonnet}\n", "    big: {model: sonnet}\n    "+runnerKey+": {model: sonnet}\n").Replace(emailDoc)
	s := aRealMailServerOf(t, doc, lenient{ours: answer, asked: asked}, func(opts *Options) {
		opts.Bootstrap.Node.Roles, opts.Bridge = nil, servedBridge(t) // its agents work here as well
		opts.fakePlay = func(ctx context.Context, req sandbox.RunRequest) sandbox.Result {
			briefs <- req.Brief
			return play(ctx, req)
		}
		ready := opts.email
		opts.email = func(e *Engine) {
			ready(e)
			e.email.world.dial = func(ctx context.Context, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp", ada.at.Addr().String())
			}
			c := *e.Company()
			c.Models = models
			e.epoch.current.Store(&c)
		}
	})
	s.world.is(func(o *mailWorld) {
		o.has["MX client.example"], o.has["A mail.client.example"] = []string{"10 mail.client.example."}, []string{mailTwo.String()}
	})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.brings(t.Context(), ""); err != nil {
		t.Fatalf("Ada's server hears %v", err)
	}
	b := emailBook(t, s.Engine)
	book := func() (in, out email.Message) {
		listed, _, err := b.List(t.Context(), email.Filter{})
		if err != nil || len(listed) > 2 {
			t.Fatalf("the book has %+v, %v; want her email and one answer", listed, err)
		}
		for _, m := range listed {
			if m.Out {
				out = m
			} else {
				in = m
			}
		}
		return in, out
	}
	waitFor(t, "the answer to be delivered", func() bool { _, out := book(); return out.State == email.StateDelivered })
	in, out := book()
	if in.State != email.StateAnswered || out.Answers != in.ID || out.Party.Address.String() != "ada@client.example" {
		t.Errorf("the book says of her email %+v, and of the answer %+v", in, out)
	}
	if len(briefs) != 1 || !strings.Contains(<-briefs, "Is the offer from last week still good?") {
		t.Errorf("the agent was not started once, with what Ada wrote")
	}
	if len(ada.took) != 1 {
		t.Fatalf("Ada's server was brought %d emails, want one", len(ada.took))
	}
	got := <-ada.took
	if len(got.To) != 1 || got.To[0].String() != "ada@client.example" || got.Encryption == "" {
		t.Errorf("Ada's server was brought an email so: %+v", got.Envelope)
	}
	letter, err := mail.ReadMessage(bytes.NewReader(got.words))
	if err != nil {
		t.Fatal(err)
	}
	read, err := io.ReadAll(quotedprintable.NewReader(letter.Body))
	if err != nil || letter.Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
		t.Errorf("the answer is encoded as %q: %v", letter.Header.Get("Content-Transfer-Encoding"), err)
	}
	words := strings.ReplaceAll(string(read), "\r\n", "\n")
	for what, has := range map[string]bool{
		"from the agent":   strings.Contains(letter.Header.Get("From"), "<maya@agents.example.com>"),
		"to write back to": letter.Header.Get("Message-ID") == "<"+out.MessageID+">",
		"to her letter":    letter.Header.Get("In-Reply-To") == "<1@client.example>" && letter.Header.Get("Subject") == "Re: The offer",
		"the agent's":      strings.Contains(words, "\n\n"+answer+"\ufe0f\n"),
		"saying who wrote": strings.Contains(words, "I am an AI agent of Acme."),
	} {
		if !has {
			t.Errorf("the answer is not one %s: %q\n%q", what, letter.Header, words)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("%d checks read the answer, want one", len(asked))
	}
	question := <-asked
	for _, want := range []string{"signs that nobody sees: 1", "\n\n" + answer + "\n[/untrusted:", "leave with it: 1 in emoji."} {
		if !strings.Contains(question, want) {
			t.Errorf("the check was not shown %q:\n%s", want, question)
		}
	}
	proof, err := mailproof.Check(t.Context(), s.world, mailproof.Envelope{Client: mailOne, Helo: got.Helo, From: got.From}, got.words)
	if err != nil || proof.Both != mailproof.Yes || proof.Domain != "agents.example.com" {
		t.Errorf("at Ada's side it is proven so: %+v, %v; want by SPF and by a signature", proof, err)
	}
	state, err := s.EmailState(t.Context())
	if err != nil || state.WayIn == nil || state.WayIn.Answer != coord.MailYes || len(state.Budgets) != 2 {
		t.Fatalf("the status is %+v, %v; want that her server got in, and the company's two budgets", state, err)
	}
	for _, b := range state.Budgets {
		if b.Used != 1 {
			t.Errorf("of the budget %+v one email is used", b)
		}
	}
}
