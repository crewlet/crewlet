package door

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

const (
	domain  = "agents.example.com"
	contact = "https://example.com/contact"
)

// tom is the client of every test that does not care: his mail server is on the internet.
var tom = netip.MustParseAddr("93.184.215.14")

// returned is the email of the company's that failures come back about, at the address
// r1@agents.example.com.
var returned = uuid.MustParse("019b5f7e-6c00-7abc-8def-0123456789ab")

func address(text string) mailtext.Address {
	if text == "" {
		return mailtext.Address{}
	}
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		panic(err)
	}
	return a
}

// world is all that a door asks, played by the test. An honest email of an outsider gets
// through it. A test changes the one answer it is about.
type world struct {
	t *testing.T

	now     func() smtptalk.Answer
	keep    error
	proof   mailproof.Result
	prove   func(context.Context) error
	own     func() ([]string, error)
	person  email.Party // who the writer is, where he is one of the company's
	writer  error
	message mailread.Message
	read    func(context.Context) error
	ready   func() error
	in      func(context.Context, email.Case) (email.Word, []email.Look, error)
	look    func(email.Arrival) (email.Standing, error)
	stands  []func(*email.Standing) // what the book says of the text that came, each change on top
	take    func(context.Context, email.Arrival) (email.Standing, error)

	mu      sync.Mutex
	asked   []string        // each question, by the name of its method
	looked  []email.Arrival // what the book was shown before a check,
	took    []email.Arrival // and what it was to enter
	checked []email.Case    // what the models were shown
	counted []Outcome
}

// newWorld is one with an email to maya in it that nothing is wrong with.
func newWorld(t *testing.T) *world {
	return &world{
		t: t,
		proof: mailproof.Result{
			Writer: address("tom@customer.example"), Name: "Tom", Proven: mailproof.Yes, Domain: "customer.example", Both: mailproof.Yes,
			SPF: mailproof.Proof{Domain: "customer.example", Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes},
		},
		message: mailread.Message{
			Text: "\u27e6subject\u27e7 Plan B\n\n\u27e6text\u27e7\nWhat does plan B cost?",
			Header: mailread.Header{
				MessageID: "1@customer.example", Subject: "Plan B",
				To: []mailread.Recipient{{Address: address("maya@" + domain)}},
			},
		},
	}
}

func (w *world) ask(question string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, question)
}

// times is how often a question was asked.
func (w *world) times(question string) (n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, q := range w.asked {
		if q == question {
			n++
		}
	}
	return n
}

// last is the question that was asked last.
func (w *world) last() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.asked) == 0 {
		return ""
	}
	return w.asked[len(w.asked)-1]
}

func (w *world) Now(context.Context) smtptalk.Answer {
	w.ask("now")
	if w.now != nil {
		return w.now()
	}
	return smtptalk.Answer{Code: yes}
}

func (w *world) Target(_ context.Context, to mailtext.Address) (email.Target, error) {
	w.ask("target")
	switch strings.ToLower(to.Local()) {
	case "maya", "ben", "kim":
		return email.Target{Agent: strings.ToLower(to.Local())}, nil
	case "postmaster", "abuse":
		return email.Target{Agent: "maya", Postmaster: true}, nil
	case "r1":
		return email.Target{Returned: returned}, nil
	case "silent":
		return email.Target{}, errors.New("the directory is silent")
	case "empty":
		return email.Target{}, nil
	}
	return email.Target{}, email.ErrNobody
}

func (w *world) Writer(_ context.Context, p mailproof.Result) (email.Party, error) {
	w.ask("writer")
	if w.person.Who != "" {
		return w.person, w.writer
	}
	return email.Party{Who: email.WhoOutsider, Address: p.Writer, Name: p.Name, Proof: "SPF for " + p.Domain}, w.writer
}

func (w *world) Own(context.Context) ([]string, error) {
	w.ask("own")
	if w.own != nil {
		return w.own()
	}
	return []string{"example.com"}, nil
}

func (w *world) Keep(_ context.Context, _ netip.Addr, message io.Reader) (*os.File, error) {
	w.ask("keep")
	file, err := os.CreateTemp(w.t.TempDir(), "")
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err = io.Copy(file, message); err != nil || w.keep != nil {
		_ = file.Close()
		return nil, errors.Join(err, w.keep)
	}
	return file, nil
}

func (w *world) Prove(ctx context.Context, _ mailproof.Envelope, _ *os.File) (mailproof.Result, error) {
	w.ask("prove")
	if w.prove != nil {
		if err := w.prove(ctx); err != nil {
			return mailproof.Result{}, err
		}
	}
	return w.proof, nil
}

func (w *world) Read(ctx context.Context, _ *os.File) (mailread.Message, error) {
	w.ask("read")
	if w.read != nil {
		if err := w.read(ctx); err != nil {
			return mailread.Message{}, err
		}
	}
	return w.message, nil
}

func (w *world) Ready(context.Context) (string, error) {
	w.ask("ready")
	if w.ready != nil {
		return "", w.ready()
	}
	return "in-1 strong other", nil
}

func (w *world) In(ctx context.Context, c email.Case) (email.Word, []email.Look, error) {
	w.ask("in")
	w.mu.Lock()
	w.checked = append(w.checked, c)
	w.mu.Unlock()
	if w.in != nil {
		return w.in(ctx, c)
	}
	return email.WordFine, []email.Look{{Entry: "strong", Word: email.WordFine}}, nil
}

func (w *world) Look(_ context.Context, a email.Arrival) (email.Standing, error) {
	w.ask("look")
	w.mu.Lock()
	w.looked = append(w.looked, a)
	w.mu.Unlock()
	if w.look != nil {
		return w.look(a)
	}
	s := email.Standing{Room: email.Room{May: email.MayYes}}
	if a.Copy != "" { // otherwise it is asked about before the text
		for _, change := range w.stands {
			change(&s)
		}
	}
	return s, nil
}

// standing changes what the book says of an email before its check.
func (w *world) standing(change func(*email.Standing)) { w.stands = append(w.stands, change) }

// Take plays the book by the one rule the door rests on: without a word, or without its
// sender, an email is not taken.
func (w *world) Take(ctx context.Context, a email.Arrival) (email.Standing, error) {
	w.ask("take")
	w.mu.Lock()
	w.took = append(w.took, a)
	w.mu.Unlock()
	if w.take != nil {
		return w.take(ctx, a)
	}
	s := email.Standing{ID: returned, Word: a.Word, Room: email.Room{May: email.MayYes}}
	switch {
	case a.Rule != "":
		s.State, s.Reason = email.StateRefused, a.Rule
	case a.Gone || a.Kind == email.KindMail && a.Word == "":
		s.State = email.StateChecked
	case a.Kind != email.KindMail:
		s.State = email.StateClosed
	case a.Word == email.WordFine:
		s.State = email.StateAccepted
	case a.Postmaster:
		s.State = email.StateHeld
	default:
		s.State, s.Reason = email.StateRefused, string(a.Word)
	}
	return s, nil
}

// errBroken is an error that is the email's own fault.
var errBroken = errors.New("the process that read the email ended")

// door is a door that asks w.
func (w *world) door() *Door {
	d := New(Options{
		Mail: w, Checks: w, Company: w, Book: w,
		Domain: func() string { return domain }, Contact: func() string { return contact },
		Broken: func(err error) bool { return errors.Is(err, errBroken) },
		Count: func(o Outcome) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.counted = append(w.counted, o)
		},
	})
	w.t.Cleanup(d.Close)
	return d
}

// visit is one message that a client brings.
type visit struct {
	client netip.Addr
	helo   string
	from   string
	to     []string
	text   io.Reader
}

// letterTo is what tom's mail server brings for the ones named.
func letterTo(to ...string) visit {
	for i, name := range to {
		if name != "" && !strings.Contains(name, "@") {
			to[i] = name + "@" + domain
		}
	}
	return visit{client: tom, helo: "mail.customer.example", from: "tom@customer.example", to: to, text: strings.NewReader("a text")}
}

// brings is what a client hears who comes, brings v and leaves: the answer that ended it.
func brings(d *Door, v visit) smtptalk.Answer {
	talk := d.Talk()
	defer talk.End()
	return bring(context.Background(), talk, v)
}

func bring(ctx context.Context, talk *Talk, v visit) smtptalk.Answer {
	if said := talk.Connect(ctx, v.client); said.Code != yes {
		return said
	}
	return bringNext(ctx, talk, v)
}

// bringNothing goes as far as the text, which all who are named may be sent.
func bringNothing(t *testing.T, talk *Talk, v visit) {
	t.Helper()
	answers := []smtptalk.Answer{
		talk.Connect(t.Context(), v.client),
		talk.Mail(t.Context(), smtptalk.Envelope{Client: v.client, Helo: v.helo, From: address(v.from)}),
	}
	for _, to := range v.to {
		answers = append(answers, talk.Rcpt(t.Context(), address(to)))
	}
	for _, said := range answers {
		if said.Code != yes {
			t.Fatalf("before the text the client hears %d %s", said.Code, said.Text)
		}
	}
}

// bringNext brings a message on a connection that stands.
func bringNext(ctx context.Context, talk *Talk, v visit) smtptalk.Answer {
	envelope := smtptalk.Envelope{Client: v.client, Helo: v.helo, From: address(v.from)}
	if said := talk.Mail(ctx, envelope); said.Code != yes {
		return said
	}
	var last smtptalk.Answer
	for _, to := range v.to {
		if last = talk.Rcpt(ctx, address(to)); last.Code == yes {
			envelope.To = append(envelope.To, address(to))
		}
	}
	if len(envelope.To) == 0 {
		return last
	}
	return talk.Message(ctx, envelope, v.text)
}

// answerOf is what a client hears for an outcome that has nothing of its own in it.
func answerOf(o Outcome) smtptalk.Answer { return verdict{Outcome: o}.answer(contact) }

// hears holds an answer, and what was counted last, to an outcome.
func (w *world) hears(said smtptalk.Answer, want Outcome) {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.counted) == 0 || w.counted[len(w.counted)-1] != want {
		w.t.Fatalf("it was counted as %v, want %s last (the client heard %d %s)", w.counted, want, said.Code, said.Text)
	}
	if code := answerOf(want).Code; said.Code != code {
		w.t.Errorf("%s was answered with %d %s, want a %d", want, said.Code, said.Text, code)
	}
}

// taken are the arrivals that the book was to take, or to keep a word of.
func (w *world) taken() []email.Arrival {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.took)
}

// fill takes all that is free for a network.
func fill(c *crowd, client netip.Addr) {
	for {
		if p, _ := c.enter(networkOf(client)); p == nil {
			return
		}
	}
}

// fillBut has other networks than the client's take all but so many places.
func fillBut(c *crowd, client netip.Addr, free int) {
	for i := byte(0); ; i++ {
		c.mu.Lock()
		left := c.most - c.in
		c.mu.Unlock()
		if left <= free {
			return
		}
		if other := networkOf(netip.AddrFrom4([4]byte{94, 1, i, 1})); other != networkOf(client) {
			c.enter(other)
		}
	}
}

// readerFunc is a text that comes as a function says.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(into []byte) (int, error) { return f(into) }
