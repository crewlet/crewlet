package door

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
)

// step is one question of the order that the package doc has.
type step struct {
	name string
	// fails has the world, the door and the visit say no to this question, and leaves the ones
	// before it alone.
	fails func(*world, *Door, *visit)
	want  Outcome
	last  string // what is asked last of all
}

var (
	errSilent = errors.New("no answer")
	errOff    = errors.New("email is off")
)

func silence(context.Context) error { return errSilent }

// nowIs answers the first questions whether an email may come with these, and each later
// one with the last of them.
func nowIs(w *world, answers ...error) {
	w.now = func() error { return answers[min(w.times("now"), len(answers))-1] }
}

// steps are the questions in their order.
var steps = []step{
	{"open", func(w *world, _ *Door, _ *visit) { nowIs(w, errOff) }, Closed, "now"},
	// Of somebody from the internet: whoever isn't hears the next one's answer where there is no room.
	{"connections", func(_ *world, d *Door, v *visit) { v.client = tom; fill(d.connections, tom) }, NetworkBusy, "now"},
	{"client", func(_ *world, _ *Door, v *visit) { v.client = netip.MustParseAddr("10.0.0.5") }, PrivateClient, "now"},
	{"still open", func(w *world, _ *Door, _ *visit) { nowIs(w, nil, errOff) }, LaterClosed, "now"},
	{"address", func(_ *world, _ *Door, v *visit) { v.to = []string{"nobody@" + domain} }, NoSuchAddress, "target"},
	{"alone", func(*world, *Door, *visit) {}, Alone, "target"},
	{"places", func(_ *world, d *Door, v *visit) { fill(d.places, v.client) }, LaterPlace, "target"},
	{"models", func(w *world, _ *Door, _ *visit) { w.ready = func() error { return errSilent } }, LaterChecks, "ready"},
	{"room", func(w *world, _ *Door, _ *visit) {
		w.look = func(email.Arrival) (email.Standing, error) { return email.Standing{}, errSilent }
	}, LaterBook, "look"},
	{"text", func(w *world, _ *Door, _ *visit) { w.keep = silence }, LaterServer, "keep"},
	{"place", func(w *world, d *Door, v *visit) {
		// They are taken while the text comes.
		client := v.client
		v.text = readerFunc(func([]byte) (int, error) { fill(d.places, client); return 0, io.EOF })
	}, LaterPlace, "keep"},
	{"reading", func(w *world, _ *Door, _ *visit) { w.read = silence }, LaterServer, "read"},
	{"writer", func(w *world, _ *Door, _ *visit) {
		w.proof.Proven, w.proof.Both, w.proof.Reason = mailproof.No, mailproof.No, mailproof.ReasonUnproven
	}, Unproven, "take"},
	{"person", func(w *world, _ *Door, _ *visit) { w.writer = silence }, LaterDirectory, "writer"},
	{"form", func(w *world, _ *Door, _ *visit) { w.message = mailread.Message{Broken: mailread.BrokenAmbiguous} }, Broken, "take"},
	{"files", func(w *world, _ *Door, _ *visit) {
		w.message.Files = []mailread.File{{Kind: mailread.KindProgram}}
	}, Program, "take"},
	{"reply", func(w *world, _ *Door, _ *visit) { w.message.Header.AutoSubmitted = "auto-replied" }, Automatic, "take"},
	{"turn", func(w *world, d *Door, _ *visit) {
		// Another one with the same ID is at the check, and stays there.
		d.places.turns[&place{}] = topic{writer: w.proof.Writer.Key(), ids: []string{w.message.Header.MessageID}}
	}, LaterWord, "writer"},
	{"known", func(w *world, _ *Door, _ *visit) { w.standing(func(s *email.Standing) { s.State = email.StateHanded }) }, Again, "look"},
	{"shut out", func(w *world, _ *Door, _ *visit) {
		w.standing(func(s *email.Standing) { s.Room = email.Room{May: email.MayNo, Limit: book.LimitShutOut} })
	}, ShutOut, "take"},
	{"bulk", func(w *world, _ *Door, _ *visit) { w.message.Header.ListID = "news.customer.example" }, Bulk, "take"},
	{"limits", func(w *world, _ *Door, _ *visit) {
		w.standing(func(s *email.Standing) { s.Room = email.Room{May: email.MayLater} })
	}, LaterRoom, "look"},
	{"in vain", func(w *world, _ *Door, _ *visit) {
		w.standing(func(s *email.Standing) { s.Rest = time.Now().Add(time.Hour) })
	}, LaterWord, "look"},
	{"last place", func(w *world, d *Door, v *visit) {
		w.standing(func(s *email.Standing) { s.New = true })
		fillBut(d.places, v.client, 1)
	}, LaterPlace, "look"},
	{"check", func(w *world, _ *Door, _ *visit) {
		w.in = func(context.Context, email.Case) (email.Word, []email.Look, error) {
			return email.WordFine, nil, errSilent
		}
	}, LaterWord, "take"},
	{"open at the end", func(w *world, _ *Door, _ *visit) { nowIs(w, nil, nil, errOff) }, LaterClosed, "take"},
	{"book", func(w *world, _ *Door, _ *visit) {
		w.take = func(context.Context, email.Arrival) (email.Standing, error) {
			return email.Standing{State: email.StateAccepted}, errSilent
		}
	}, LaterBook, "take"},
}

// TestTheOrderOfTheQuestions walks the order that the package doc has: at each step all the
// questions from there on would end the email, and it is this one that does.
func TestTheOrderOfTheQuestions(t *testing.T) {
	source, err := os.ReadFile("doc.go")
	if err != nil {
		t.Fatal(err)
	}
	var written, walked []string
	for _, line := range regexp.MustCompile(`(?m)^//  +\d+\. ([a-z ]+): `).FindAllStringSubmatch(string(source), -1) {
		written = append(written, line[1])
	}
	for _, s := range steps {
		walked = append(walked, s.name)
	}
	if !slices.Equal(written, walked) {
		t.Fatalf("the package doc has\n%s\nand the test walks\n%s", strings.Join(written, "\n"), strings.Join(walked, "\n"))
	}

	w := newWorld(t)
	if said := brings(w.door(), letterTo("maya")); said.Code != yes {
		t.Fatalf("an honest email hears %d %s", said.Code, said.Text)
	}
	for i, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				d, v := w.door(), letterTo("maya")
				fail := func(steps []step) {
					for _, later := range slices.Backward(steps) {
						later.fails(w, d, &v)
					}
				}
				switch s.name {
				case "alone": // is asked of a second recipient, so the first one gets through
					talk := d.Talk()
					defer talk.End()
					bringNothing(t, talk, v)
					fail(steps[i:])
					w.hears(talk.Rcpt(t.Context(), address("r1@"+domain)), s.want)
				case "reply": // which goes on with the last two
					fail(steps[i : len(steps)-2])
					w.hears(brings(d, v), s.want)
				default:
					fail(steps[i:])
					w.hears(brings(d, v), s.want)
				}
				synctest.Wait()
				if last := w.last(); last != s.last {
					t.Errorf("%s was asked last, want %s, of %v", last, s.last, w.asked)
				}
			})
		})
	}
}
