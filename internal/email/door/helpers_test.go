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
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/period"
)

const (
	domain   = "agents.example.com"
	contact  = "https://example.com/contact"
	question = "What does it cost?" // the text of every email whose text does not matter

	// bills and signup are the private addresses of a system and of a site, both at listed.
	bills, signup = "system.k7f3q9m2ab", "maya.k7f3q9m2ab"
	listed        = "billing.example.net"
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

// world is all that a door asks, played by the test, but for the book, which is the one in
// memory. An honest email of an outsider gets through it. A test changes the one answer it
// is about.
type world struct {
	t *testing.T

	now    func() error
	keep   func(context.Context) error
	proof  mailproof.Result
	prove  func(context.Context) error
	person email.Party // who the writer is, where he is one of the company's and sent it here now
	// returned is the email of the company's that r1@agents.example.com is the return address of.
	returned uuid.UUID
	writer   func(context.Context) error
	// mistaken is a company that takes a name of its own for its own at any domain, and
	// short a mail server that keeps a message without its end.
	mistaken, short bool
	message         mailread.Message // to which what the file says is added
	read            func(context.Context) error
	ready           func() error
	in              func(context.Context, email.Case) (email.Word, []email.Look, error)
	book            booktest.Book
	look            func(email.Arrival) (email.Standing, error) // in place of the book's
	stands          []func(*email.Standing)                     // what it says of a text that came, each change on top
	take            func(context.Context, email.Arrival) (email.Standing, error)

	// trouble is what happens in place of the answer to question number at, counted from 1.
	at      int
	trouble func(context.Context) error

	mu      sync.Mutex
	asked   []string        // each question, by the name of its method
	took    []email.Arrival // what the book was to enter
	checked []email.Case    // what the models were shown
	counted []Outcome

	envelope mailproof.Envelope // what was proven last
	files    []*os.File         // what was kept
	texts    []email.Network    // as whose each text was to count
}

// newWorld is one with an email to maya in it that nothing is wrong with. EACH FILE THAT IS KEPT
// HAS TO BE CLOSED at the end of its test, whatever became of it: it has no name, so until then
// it takes room that nobody can give back.
func newWorld(t *testing.T) *world {
	w := &world{
		t: t, book: books(200), returned: returned,
		proof: mailproof.Result{
			Writer: address("tom@customer.example"), Name: "Tom", Proven: mailproof.Yes, Both: mailproof.Yes,
			SPF: mailproof.Proof{Domain: "customer.example", Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes},
		},
		message: mailread.Message{
			Text: "\u27e6subject\u27e7 Plan B\n\n\u27e6text\u27e7\n",
			Header: mailread.Header{
				MessageID: "1@customer.example", Subject: "Plan B", Date: time.Now().UTC(),
				To: []mailread.Recipient{{Address: address("maya@" + domain)}},
			},
		},
	}
	t.Cleanup(func() {
		for _, file := range w.files {
			if err := file.Close(); !errors.Is(err, os.ErrClosed) {
				t.Error("a file that was kept is still open")
			}
		}
	})
	return w
}

// ask writes a question down, and is the trouble with it.
func (w *world) ask(ctx context.Context, question string) error {
	w.mu.Lock()
	w.asked = append(w.asked, question)
	at := len(w.asked)
	w.mu.Unlock()
	if at == w.at {
		return w.trouble(ctx)
	}
	return nil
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

func (w *world) Now(ctx context.Context) error {
	err := w.ask(ctx, "now")
	if w.now != nil {
		err = errors.Join(err, w.now())
	}
	return err
}

func (w *world) Target(ctx context.Context, to mailtext.Address) (email.Target, error) {
	err := w.ask(ctx, "target")
	if to.Domain() != domain && !w.mistaken {
		return email.Target{}, email.ErrNobody
	}
	switch local := strings.ToLower(to.Local()); local {
	case "maya", "ben", "kim":
		return email.Target{Agent: local}, err
	case "postmaster", "abuse":
		return email.Target{Agent: "maya", Postmaster: true}, err
	case "r1":
		return email.Target{Returned: w.returned}, err
	case bills:
		return email.Target{Agent: "maya", System: "Bills"}, err
	case signup:
		return email.Target{Agent: "maya", Site: listed}, err
	case "empty": // which a company never says, and an error of ours could
		return email.Target{}, err
	}
	return email.Target{}, email.ErrNobody
}

func (w *world) Writer(ctx context.Context, to email.Target, p mailproof.Result, doubt email.Doubt) (email.Party, error) {
	err := w.ask(ctx, "writer")
	if w.writer != nil {
		err = errors.Join(err, w.writer(ctx))
	}
	if to.Private() {
		party := email.Party{Who: email.WhoOutsider, Address: p.Writer, Name: p.Name}
		if p.Proven == mailproof.Yes && p.Writer.Domain() == listed {
			party.Who, party.Seat, party.Proof = email.WhoSystem, to.System, "DKIM"
			if to.Site != "" {
				party.Who, party.Seat = email.WhoSite, to.Site
			}
		}
		return party, err
	}
	outsider := email.Party{Who: email.WhoOutsider, Address: p.Writer, Name: p.Name, Proof: "SPF for " + p.Writer.Domain()}
	if w.person.Who != "" {
		if outsider.Doubt = doubt; doubt == "" {
			return w.person, err
		}
	}
	return outsider, err
}

func (w *world) Own(ctx context.Context) ([]string, error) {
	return []string{"example.com"}, w.ask(ctx, "own")
}

func (w *world) Keep(ctx context.Context, from email.Network, message io.Reader) (*os.File, error) {
	w.mu.Lock()
	w.texts = append(w.texts, from)
	w.mu.Unlock()
	file, err := os.CreateTemp(w.t.TempDir(), "")
	if err != nil {
		w.t.Fatal(err)
	}
	if w.short {
		message = io.LimitReader(message, 3)
	}
	_, err = io.Copy(file, message)
	err = errors.Join(err, w.ask(ctx, "keep"))
	if w.keep != nil {
		err = errors.Join(err, w.keep(ctx))
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	w.mu.Lock()
	w.files = append(w.files, file)
	w.mu.Unlock()
	return file, nil
}

func (w *world) Prove(ctx context.Context, e mailproof.Envelope, _ *os.File) (mailproof.Result, error) {
	err := w.ask(ctx, "prove")
	w.mu.Lock()
	w.envelope = e
	w.mu.Unlock()
	if w.prove != nil {
		err = errors.Join(err, w.prove(ctx))
	}
	return w.proof, err
}

func (w *world) Read(ctx context.Context, file *os.File) (mailread.Message, error) {
	err := w.ask(ctx, "read")
	if w.read != nil {
		err = errors.Join(err, w.read(ctx))
	}
	text, unread := os.ReadFile(file.Name())
	m := w.message
	if m.Broken == "" { // of such a one the reader says nothing else
		m.Text += string(text)
	}
	return m, errors.Join(err, unread)
}

func (w *world) Ready(ctx context.Context) (string, error) {
	err := w.ask(ctx, "ready")
	if w.ready != nil {
		err = errors.Join(err, w.ready())
	}
	return "in-1 strong other", err
}

func (w *world) In(ctx context.Context, c email.Case) (email.Word, []email.Look, error) {
	err := w.ask(ctx, "in")
	w.mu.Lock()
	w.checked = append(w.checked, c)
	w.mu.Unlock()
	if w.in != nil {
		return w.in(ctx, c)
	}
	return email.WordFine, []email.Look{{Entry: "strong", Word: email.WordFine}}, err
}

func (w *world) Look(ctx context.Context, a email.Arrival) (email.Standing, error) {
	err := w.ask(ctx, "look")
	if w.look != nil {
		return w.look(a)
	}
	s, no := w.book.Look(ctx, a)
	if a.Copy != "" { // otherwise it is asked about before the text
		for _, change := range w.stands {
			change(&s)
		}
	}
	return s, errors.Join(err, no)
}

// isFrom has the email come from a domain, and be proven to.
func (w *world) isFrom(domain string) {
	w.proof.Writer = address("noreply@" + domain)
	w.proof.SPF.Domain = domain
}

// word has the models say this.
func (w *world) word(word email.Word) {
	w.in = func(context.Context, email.Case) (email.Word, []email.Look, error) {
		return word, []email.Look{{Entry: "strong", Word: word}}, nil
	}
}

// learns has the book keep a word about an email to maya: its sender leaves while the models
// read, so nothing is taken.
func (w *world) learns(d *Door, word email.Word) {
	w.t.Helper()
	talk := d.Talk()
	defer talk.End()
	bringNothing(w.t, talk, letterTo("maya"))
	ctx, leave := context.WithCancel(w.t.Context())
	defer leave()
	w.in = func(context.Context, email.Case) (email.Word, []email.Look, error) {
		leave()
		return word, []email.Look{{Entry: "strong", Word: word}}, nil
	}
	w.hears(talk.Message(ctx, smtptalk.Envelope{}, strings.NewReader(question)), Unfinished)
	d.checks.running.Wait()
	w.in = nil
}

// standing changes what the book says of an email before its check.
func (w *world) standing(change func(*email.Standing)) { w.stands = append(w.stands, change) }

func (w *world) Take(ctx context.Context, a email.Arrival) (email.Standing, error) {
	err := w.ask(ctx, "take")
	w.mu.Lock()
	w.took = append(w.took, a)
	w.mu.Unlock()
	if w.take != nil {
		return w.take(ctx, a)
	}
	s, no := w.book.Take(ctx, a)
	return s, errors.Join(err, no)
}

// books is a book of a company that may receive so many emails a day.
func books(received int) booktest.Book {
	return booktest.New(func() book.Limits {
		now := time.Now()
		l := book.Limits{
			Now: now, Domain: domain, Received: coord.Caps{period.Day: received}, Sent: coord.Caps{period.Day: 1000},
			Agent:  func(string) (received, sent coord.Caps) { return nil, nil },
			Agents: func() []string { return []string{"maya", "ben", "kim"} }, Space: 1 << 30,
		}
		for i, p := range period.Periods {
			l.Windows[i] = period.At(p, now, time.UTC)
		}
		return l
	})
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
	return visit{client: tom, helo: "mail.customer.example", from: "tom@customer.example", to: to, text: strings.NewReader(question)}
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

// has are the emails in the book.
func (w *world) has() []email.Message {
	w.t.Helper()
	list, _, err := w.book.List(w.t.Context(), email.Filter{})
	if err != nil {
		w.t.Fatal(err)
	}
	return list
}

// refused is whether the book has an email as one that was turned away.
func (w *world) refused() bool {
	return slices.ContainsFunc(w.has(), func(m email.Message) bool { return m.State == email.StateRefused })
}

// answers has maya answer the one email there is, and that answer delivered.
func (w *world) answers() email.Message {
	w.t.Helper()
	ctx, in := w.t.Context(), w.has()[0]
	s, err := w.book.Write(ctx, email.Draft{ID: uuid.New(), Thread: in.Thread, Answers: in.ID, Given: []uuid.UUID{in.ID}, Agent: in.Agent,
		Body: email.Body{Text: "It costs 20.", Bytes: []byte("It costs 20.")}})
	step := func(by string, of email.State, o email.Outcome) {
		_, no := w.book.Claim(ctx, email.Message{ID: s.ID, State: of}, by)
		if err = errors.Join(err, no); o.State != "" {
			err = errors.Join(err, w.book.Ahead(ctx, s.ID, by))
		}
		err = errors.Join(err, w.book.End(ctx, s.ID, by, o))
	}
	step("the check", email.StateChecking, email.Outcome{Word: email.WordSend})
	step("the delivery", email.StateWaiting, email.Outcome{State: email.StateDelivered})
	list, _, no := w.book.List(ctx, email.Filter{ID: s.ID})
	if err = errors.Join(err, no); err != nil || len(list) != 1 {
		w.t.Fatalf("maya could not answer: %v", err)
	}
	return list[0]
}

// taken are the arrivals that the book was to take, or to keep a word of.
func (w *world) taken() []email.Arrival {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.took)
}

// holds is how many are in.
func (c *crowd) holds() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.held)
}

// underWay is how many checks there are.
func (c *checks) underWay() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.under)
}

// fill takes all that is free for the network of client, which takes two addresses.
func fill(c *crowd, client netip.Addr) {
	for _, from := range []netip.Addr{client, client.Next()} {
		for in := true; in; {
			p, _ := c.enter(email.NetworkOf(from))
			in = p != nil
		}
	}
}

// fillBut has known addresses, none of them in the client's network, take all but so many places.
func fillBut(c *crowd, client netip.Addr, free int) {
	for i := byte(0); c.most-c.holds() > free; i++ {
		if other := email.NetworkOf(netip.AddrFrom4([4]byte{94, 1, i, 1})); other != email.NetworkOf(client) {
			c.know(other)
			c.enter(other)
		}
	}
}

// readerFunc is a text that comes as a function says.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(into []byte) (int, error) { return f(into) }
