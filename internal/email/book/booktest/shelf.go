package booktest

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/unseen"
)

// Shelf is a book in memory for whoever lists, shows or erases emails: it brings an email to
// where people find it, and moves a clock of its own. Its company has the agents maya, ben and
// carl.
//
// It has the original of each email too, which not every store of the book is asked for.
type Shelf struct {
	Book
	t testing.TB

	mu    sync.Mutex
	now   time.Time
	count int
	// originals are what came, by the ids of the messages: the rows of an email to several
	// agents have one.
	originals map[string]string
}

// Letter is an email as somebody sends it.
type Letter struct {
	// Kind is what it is, [email.KindMail] where it isn't set.
	Kind          email.Kind
	From          email.Party
	To            []string
	Subject, Text string
	// Rule is a fixed rule that refuses it, and Word what the checks say, [email.WordFine]
	// where neither is set.
	Rule string
	Word email.Word
	// Stray is one that somebody else brings, of which nothing shows that it was sent here.
	Stray bool
}

// NewShelf is an empty one, on a Monday morning.
func NewShelf(t testing.TB) *Shelf {
	s := &Shelf{t: t, now: monday, originals: map[string]string{}}
	s.Book = New(func() book.Limits {
		l := book.Limits{Now: s.Now(), Domain: domain, Received: day(1000), Sent: day(1000), Space: space,
			Agent:  func(string) (received, sent coord.Caps) { return nil, nil },
			Agents: func() []string { return []string{"maya", "ben", "carl"} }}
		for i, p := range period.Periods {
			l.Windows[i] = period.At(p, l.Now, time.UTC)
		}
		return l
	})
	return s
}

// Outsider is somebody at address whom nobody of the company knows.
func Outsider(at, name string) email.Party {
	return email.Party{Who: email.WhoOutsider, Address: address(at), Name: name, Proof: "SPF and DKIM"}
}

// Now is the shelf's clock.
func (s *Shelf) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

// Pass moves it.
func (s *Shelf) Pass(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.now.Add(d)
}

// Raw is the original of a letter, as it is brought.
func (l Letter) Raw() string { return "Subject: " + l.Subject + "\r\n\r\n" + l.Text + "\r\n" }

// Bring brings a letter, and answers how it stands for the first agent it was written to. Each
// call brings another one, also with the same words.
func (s *Shelf) Bring(l Letter) email.Message {
	s.t.Helper()
	s.mu.Lock()
	s.count++
	n := s.count
	s.mu.Unlock()
	a := email.Arrival{Case: email.Case{Writer: l.From, Copy: l.Text}, With: "a prompt and two models",
		SPF: !l.Stray, Own: !l.Stray, Stray: l.Stray,
		Kind: cmp.Or(l.Kind, email.KindMail), Subject: l.Subject, MessageID: fmt.Sprintf("%d@mail.example", n), Date: s.Now().Add(time.Duration(n) * time.Second),
		Original: strings.NewReader(l.Raw()), Size: int64(len(l.Raw())), Rule: l.Rule}
	for _, agent := range l.To {
		a.To = append(a.To, email.Target{Agent: agent})
	}
	if l.Rule == "" {
		if a.Word = l.Word; a.Word == "" {
			a.Word = email.WordFine
		}
		a.Looks = []email.Look{{Entry: "a", Word: a.Word}, {Entry: "b", Word: a.Word}}
	}
	stands, err := s.Take(context.Background(), a)
	if err != nil {
		s.t.Fatalf("bring a letter: %v", err)
	}
	s.mu.Lock()
	s.originals[a.MessageID] = l.Raw()
	s.mu.Unlock()
	return s.Find(stands.ID)
}

// ReplyTurn is the turn in which every [Shelf.Reply] is written.
const ReplyTurn = "019b5f7e-6c00-7abc-8def-0123456789ab"

// Reply is the agent's answer to an email as its tool writes it, which waits for its check.
func (s *Shelf) Reply(to email.Message, written string) email.Message {
	s.t.Helper()
	text := mailtext.PlainText(written)
	stands, err := s.Write(context.Background(), email.Draft{ID: uuid.New(), Thread: to.Thread, Answers: to.ID, Agent: to.Agent,
		Given: []uuid.UUID{to.ID}, Another: true, Body: email.Body{Text: text, Unseen: unseen.In(written).Needless,
			Order: "Jane asked for it.", Turn: ReplyTurn, Bytes: []byte("Finished: " + text)}})
	if err != nil || stands.State != email.StateChecking {
		s.t.Fatalf("write an answer: %+v, %v", stands, err)
	}
	return s.Find(stands.ID)
}

// Checked says the check's word about an email that waits for it.
func (s *Shelf) Checked(m email.Message, word email.Word) email.Message {
	s.t.Helper()
	return s.step(m, email.Outcome{Word: word})
}

// Tried ends a try to deliver an email so.
func (s *Shelf) Tried(m email.Message, o email.Outcome) email.Message {
	s.t.Helper()
	return s.step(m, o)
}

func (s *Shelf) step(m email.Message, o email.Outcome) email.Message {
	s.t.Helper()
	by := uuid.NewString()
	if _, err := s.Claim(context.Background(), s.Find(m.ID), by); err != nil {
		s.t.Fatalf("claim an email that is %s: %v", m.State, err)
	}
	if err := s.End(context.Background(), m.ID, by, o); err != nil {
		s.t.Fatalf("end a step of an email that is %s: %v", m.State, err)
	}
	return s.Find(m.ID)
}

// Find is one email as it stands.
func (s *Shelf) Find(id uuid.UUID) email.Message {
	s.t.Helper()
	shown, _, err := s.List(context.Background(), email.Filter{ID: id})
	if err != nil || len(shown) != 1 {
		s.t.Fatalf("%d emails have the id %s: %v", len(shown), id, err)
	}
	return shown[0]
}

// Original is an email as it was brought.
func (s *Shelf) Original(ctx context.Context, id uuid.UUID) (io.ReadCloser, error) {
	shown, _, err := s.List(ctx, email.Filter{ID: id})
	if err != nil {
		return nil, err
	}
	if len(shown) == 0 || shown[0].Out || shown[0].Size == 0 {
		return nil, email.ErrLost
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return io.NopCloser(strings.NewReader(s.originals[shown[0].MessageID])), nil
}
