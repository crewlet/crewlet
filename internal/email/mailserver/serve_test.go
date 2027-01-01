package mailserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// caught is an email as a door got it.
type caught struct {
	Envelope smtptalk.Envelope
	Text     string
	Whole    bool
}

// porter is a door that says yes, or what it has for a question, and writes down what it was
// asked. A question is its word, and behind that whom it is about.
type porter struct {
	answers map[string]smtptalk.Answer
	unread  bool                                                      // it answers without a look at the email
	waits   func(context.Context)                                     // before it answers who may write
	ponders func(context.Context, *smtptalk.Answer)                   // before it answers to an email that it has read
	reads   func(context.Context, smtptalk.Envelope, io.Reader) error // in place of the porter

	mu     sync.Mutex
	asked  []string
	emails []caught
}

func (p *porter) ask(what, whom string) smtptalk.Answer {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, strings.TrimSpace(what+" "+whom))
	for _, question := range []string{strings.TrimSpace(what + " " + whom), what} {
		if a, is := p.answers[question]; is {
			return a
		}
	}
	return smtptalk.Answer{Code: 250, Enhanced: "2.0.0", Text: "Yes"}
}

func (p *porter) Connect(_ context.Context, client netip.Addr) smtptalk.Answer {
	return p.ask("connect", client.String())
}

func (p *porter) Mail(ctx context.Context, e smtptalk.Envelope) smtptalk.Answer {
	a := p.ask("mail", e.From.String())
	if p.waits != nil {
		p.waits(ctx)
	}
	return a
}

func (p *porter) Rcpt(_ context.Context, to mailtext.Address) smtptalk.Answer {
	return p.ask("rcpt", to.String())
}

func (p *porter) Message(ctx context.Context, e smtptalk.Envelope, message io.Reader) smtptalk.Answer {
	a := p.ask("message", "")
	if p.unread {
		return a
	}
	var text bytes.Buffer
	var err error
	if p.reads != nil {
		err = p.reads(ctx, e, message)
	} else {
		_, err = text.ReadFrom(message)
	}
	p.mu.Lock()
	p.emails = append(p.emails, caught{e, text.String(), err == nil})
	p.mu.Unlock()
	if p.ponders != nil {
		p.ponders(ctx, &a)
	}
	return a
}

// was is all that it was asked.
func (p *porter) was() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// comeAgain is what a mail server hears where there is no talk.
const comeAgain = "421 4.3.0 This server can take no email at the moment, try again later"

// acted is the channel of a talk whose process a case plays itself. Each text that comes over it
// is empty.
type acted struct {
	says  chan talking   // closed once it leaves
	hears chan answering // from the engine
	over  chan struct{}  // closed once the engine has given it up
}

func (*acted) ReceiveStream(context.Context, io.Writer, int64) (int64, error) { return 0, nil }

func (p *acted) Send(_ context.Context, v any) error {
	if say, is := v.(answering); is {
		p.hears <- say
	}
	return nil
}

func (p *acted) Receive(ctx context.Context, v any) error {
	select {
	case said, more := <-p.says:
		if !more {
			return io.EOF
		}
		*v.(*talking) = said
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ask puts a question, and is false where nobody answers any more. The engine may say that the
// talk is to end before it does.
func (p *acted) ask(q talking) (smtptalk.Answer, bool) {
	select {
	case p.says <- q:
	case <-p.over:
		return smtptalk.Answer{}, false
	}
	for {
		select {
		case say := <-p.hears:
			if say.Answer != nil {
				return *say.Answer, true
			}
		case <-p.over:
			return smtptalk.Answer{}, false
		}
	}
}

// slow is a door that does something else before it answers to a recipient.
type slow struct {
	porter
	first func(ctx context.Context)
}

func (s *slow) Rcpt(ctx context.Context, to mailtext.Address) smtptalk.Answer {
	s.first(ctx)
	return s.porter.Rcpt(ctx, to)
}

// acts has the engine hold a talk with a process that a case plays, from where an email has one
// recipient. It is how long that took behind begins, which is called once both wait, and how it ended.
//
//fixedwait:bubble
func acts(ctx context.Context, t *testing.T, door smtptalk.Door, plays func(*acted), begins func()) (time.Duration, error) {
	t.Helper()
	p := &acted{says: make(chan talking), hears: make(chan answering, smtptalk.MaxRecipients), over: make(chan struct{})}
	c := &conversation{s: New(Options{}), door: door, ch: p}
	if _, err := c.course.goes(said{talking{What: askedMail, Helo: "out.example.com"}, 250, false},
		said{talking{What: askedRcpt, Address: address(t, "ann@example.org")}, 250, false}); err != nil {
		t.Fatal(err)
	}
	var err error
	left := make(chan struct{})
	go func() { defer close(p.over); err = c.run(ctx, order{}) }()
	go func() { defer close(left); plays(p) }()
	synctest.Wait()
	begins()
	began := time.Now()
	<-p.over
	took := time.Since(began)
	<-left
	return took, err
}

// WHO IS TOLD TO END HAS SIX SECONDS FOR IT, whatever he asks meanwhile, or somebody who got in
// would hold up [Server.Close], and with it whoever stops this engine. What the door takes does
// not count: its yes to an email would else be cut off, and that one brought again.
func TestAGoodbyeHasAnEnd(t *testing.T) {
	for name, c := range map[string]struct {
		asks    int           // questions behind the stop
		every   time.Duration // each after so long
		ponders time.Duration // the door, over each
		leaves  bool          // the process, once it has its answers
		took    time.Duration // from the stop
	}{
		"it stays":                      {took: 6 * time.Second},
		"it asks on and on":             {asks: 99, every: 2500 * time.Millisecond, took: 6 * time.Second},
		"it leaves behind an answer":    {asks: 1, every: 5 * time.Second, ponders: time.Minute, leaves: true, took: 65 * time.Second},
		"it stays behind one":           {asks: 1, every: 5 * time.Second, ponders: time.Minute, took: 66 * time.Second},
		"its door takes long each time": {asks: 99, every: 2500 * time.Millisecond, ponders: time.Minute, took: 126 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancelCause(t.Context())
				door := &slow{first: func(context.Context) { time.Sleep(c.ponders) }}
				took, err := acts(ctx, t, door, func(p *acted) {
					if say := <-p.hears; say.Answer != nil {
						t.Errorf("it hears %+v, want that it is to end", say.Answer)
					}
					for n := range c.asks {
						time.Sleep(c.every)
						a, more := p.ask(talking{What: askedRcpt, Address: address(t, fmt.Sprintf("a%d@example.org", n))})
						if !more {
							return
						}
						if a.Code != 250 {
							t.Errorf("the door's yes is %+v", a)
						}
					}
					if c.leaves {
						close(p.says)
					}
				}, func() { stop(errHasGone) })
				if took != c.took {
					t.Errorf("it takes %v, want %v", took, c.took)
				}
				if c.leaves != (err == nil) || err != nil && !errors.Is(err, errHasGone) {
					t.Errorf("it is %v", err)
				}
			})
		})
	}
}

// NOBODY HOLDS A TALK FOR LONGER THAN THERE IS ONE. The process ends each after half an hour, so
// one that does not is no talk any more. But where the engine's own door does not answer that
// is no lie, for which everybody else's talk would end.
func TestATalkDoesNotGoOnForever(t *testing.T) {
	for name, c := range map[string]struct {
		plays func(*acted)
		want  error // nil for a lie
	}{
		"it stays":                 {func(*acted) {}, nil},
		"its door does not answer": {func(p *acted) { p.ask(talking{What: askedRcpt, Address: address(t, "bob@example.org")}) }, errDoorLate},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				took, err := acts(t.Context(), t, &slow{first: func(ctx context.Context) { <-ctx.Done() }}, c.plays, func() {})
				if want := smtptalk.MaxTalk + time.Minute; took != want {
					t.Errorf("it takes %v, want %v", took, want)
				}
				var bad lie
				if errors.As(err, &bad) != (c.want == nil) || c.want != nil && !errors.Is(err, c.want) {
					t.Errorf("it is %v, want %v", err, c.want)
				}
			})
		})
	}
}

// A YES IS FOR A TEXT THAT THE DOOR HAS READ TO ITS END, and the process can't know that: it only
// handed it on. So the engine says itself that such a one is none, which has the email come again.
// The door's last word stays the last, and a no needs no text.
func TestAYesToATextThatNobodyReadIsNone(t *testing.T) {
	yes, no := smtptalk.Answer{Code: 250, Enhanced: "2.0.0", Text: "Yes"}, smtptalk.Answer{Code: 550, Enhanced: "5.1.1", Text: "No"}
	last := func(a smtptalk.Answer) smtptalk.Answer { a.End = true; return a }
	for name, c := range map[string]struct {
		unread     bool
		says, want smtptalk.Answer
	}{
		"a yes":                     {false, yes, yes},
		"a yes, unread":             {true, yes, smtptalk.Answer{}},
		"a yes and the end, unread": {true, last(yes), last(smtptalk.Answer{})},
		"a no, unread":              {true, no, no},
		"a no and the end, unread":  {true, last(no), last(no)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var got smtptalk.Answer
				_, err := acts(t.Context(), t, &porter{unread: c.unread, answers: map[string]smtptalk.Answer{"message": c.says}}, func(p *acted) {
					got, _ = p.ask(talking{What: askedMessage})
					close(p.says)
				}, func() {})
				if err != nil || got != c.want {
					t.Errorf("the process hears %+v, want %+v; the talk is %v", got, c.want, err)
				}
			})
		})
	}
}

// NOBODY IS PUT OFF BEFORE HIS TEXT FOR WHAT HIS NEIGHBOURS HAVE of the disk: only the door knows whose they count,
// and says so with the text ([Server.Keep]). Whoever has all that one address can ever have is told to come again
// before he sends another.
//
// Mutations, each red: ask for his whole network, or for none.
func TestWhatNeighboursHavePutsNobodyOff(t *testing.T) {
	for client, neighbour := range map[string]string{"93.184.215.3": "93.184.215.%d", "2606:4700:0:1::3": "2606:4700:0:1::%d"} {
		s, at := keeping(t), netip.MustParseAddr(client)
		s.texts.each = 100
		hears := func() int {
			talk := &conversation{s: s, door: &porter{}}
			return talk.ask(t.Context(), talking{What: askedMail}, smtptalk.Envelope{Client: at}, nil).Code
		}
		for n := range 2 {
			if _, err := keeps(t, s, fmt.Sprintf(neighbour, 1+n), 50); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := keeps(t, s, client, 1); !errors.Is(err, ErrNoRoom) {
			t.Fatalf("premise: the network of %s has all that it may, and a text from there comes to %v", client, err)
		}
		if code := hears(); code != 250 {
			t.Errorf("%s hears %d before its text, for what its neighbours have", client, code)
		}
		its, err := s.Keep(t.Context(), email.NetworkOf(at).Alone(), io.LimitReader(nothing{}, 100))
		if err != nil {
			t.Fatalf("the text of %s, which counts by itself, comes to %v", client, err)
		}
		if code := hears(); code != noRoom.Code {
			t.Errorf("%s has all that an address may, and hears %d", client, code)
		}
		if err := its.Close(); err != nil {
			t.Error(err)
		}
	}
}
