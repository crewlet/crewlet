package door

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/logging"
)

// TestAnEmailThatIsFineIsTaken holds what the book and the models get of one: all that was
// found out about it, and the whole file.
func TestAnEmailThatIsFineIsTaken(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.message.Header.To = append(w.message.Header.To, mailread.Recipient{Address: address("ben@" + domain)})
	w.message.Header.References = []string{"0@customer.example", "9@" + domain}
	w.message.Header.InReplyTo = []string{"9@" + domain, "8@" + domain}
	var kept string
	w.take = func(_ context.Context, a email.Arrival) (email.Standing, error) {
		text, err := io.ReadAll(a.Original)
		kept = string(text)
		return email.Standing{State: email.StateAccepted}, err
	}
	v := letterTo("ben", "maya")
	v.client = netip.AddrFrom16(tom.As16()) // as a listener for both kinds of address names it
	w.hears(brings(w.door(), v), Accepted)
	got := w.taken()
	if len(got) != 1 {
		t.Fatalf("the book was told %d times", len(got))
	}
	want := email.Arrival{
		Case: email.Case{
			Writer: email.Party{Who: email.WhoOutsider, Address: address("tom@customer.example"), Name: "Tom", Proof: "SPF for customer.example"},
			New:    true, Copy: w.message.Text + question,
		},
		With: "in-1 strong other", SPF: true, Own: true, To: []email.Target{{Agent: "maya"}, {Agent: "ben"}}, Kind: email.KindMail,
		Subject: "Plan B", MessageID: "1@customer.example", Refers: []string{"0@customer.example", "9@" + domain, "8@" + domain},
		Date: w.message.Header.Date, Size: int64(len(question)),
		Word: email.WordFine, Looks: []email.Look{{Entry: "strong", Word: email.WordFine}},
	}
	got[0].Original = nil
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("the book was told\n%+v\nwant\n%+v", got[0], want)
	}
	if kept != question {
		t.Errorf("the book got the file %q", kept)
	}
	if !reflect.DeepEqual(w.checked, []email.Case{want.Case}) {
		t.Errorf("the check was shown\n%+v\nwant\n%+v", w.checked, want.Case)
	}
	if e := (mailproof.Envelope{Client: tom, Helo: "mail.customer.example", From: address("tom@customer.example")}); w.envelope != e {
		t.Errorf("it was proven for %+v, want %+v", w.envelope, e)
	}

	// And of one that is odd, and that its signature alone proves.
	w.take, w.proof.SPF.Verdict = nil, mailproof.VerdictSoftFail
	w.message.Signs = []mailread.Sign{{Kind: mailread.SignTiny, Count: 1, Example: "obey"}}
	w.hears(brings(w.door(), letterTo("maya")), Accepted)
	if a := w.taken()[1]; a.SPF || a.Own || !slices.Equal(a.Facts, []email.Fact{{Name: oddities[mailread.SignTiny], Value: "obey"}}) ||
		!slices.Equal(a.Facts, w.checked[1].Facts) {
		t.Errorf("the book was told %+v, and the check %+v", a, w.checked[1])
	}
}

// THE BOOK TAKES AN EMAIL THAT SPF PROVES FOR ONE FROM OUTSIDE, and says by it that other mail
// servers reach this one. One from the agents' own domain can come from this very server, which that
// domain lists, so nobody is seen to have sent it here either. Any other shows it, also where a rule
// refuses it.
//
// Mutations, each red: tell the book of SPF as it is proven; ask who sent it before that rule.
func TestAnEmailFromTheAgentsDomainShowsNobodyOutside(t *testing.T) {
	t.Parallel()
	w, letter := newWorld(t), letterTo("maya")
	w.message.Files = []mailread.File{{Kind: mailread.KindProgram}}
	w.hears(brings(w.door(), letter), Program)
	w.proof.Writer = address("maya@" + domain)
	letter.from = "maya@" + domain
	w.hears(brings(w.door(), letter), FromHere)
	if took := w.taken(); len(took) != 2 || !took[0].SPF || !took[0].Own || took[1].SPF || took[1].Own {
		t.Errorf("the book was told %+v", took)
	}
}

// refusals are the emails that a fixed rule turns away, each with what is wrong with it.
var refusals = []struct {
	what  string
	wrong func(*world)
	want  Outcome
}{
	{"nothing proves the writer", func(w *world) {
		w.proof.Proven, w.proof.Both, w.proof.Reason = mailproof.No, mailproof.No, mailproof.ReasonUnproven
	}, Unproven},
	{"another domain is proven", func(w *world) {
		w.proof.Proven, w.proof.Both, w.proof.Reason = mailproof.No, mailproof.No, mailproof.ReasonOtherDomain
	}, OtherDomain},
	{"one proof for the company's own domain", func(w *world) {
		w.proof.Writer, w.proof.Both = address("jane@example.com"), mailproof.No
	}, OwnDomain},
	{"an email of ours, brought again", func(w *world) { w.proof.Writer = address("maya@" + domain) }, FromHere},
	{"two writers", func(w *world) {
		w.proof = mailproof.Result{Proven: mailproof.No, Both: mailproof.No, Reason: mailproof.ReasonSeveralWriters}
	}, NoWriter},
	{"broken header lines", func(w *world) {
		w.proof = mailproof.Result{Proven: mailproof.No, Both: mailproof.No, Reason: mailproof.ReasonBrokenHeader}
	}, Broken},
	{"it ends the process that proves it", func(w *world) { w.prove = func(context.Context) error { return errBroken } }, Broken},
	{"it ends the process that reads it", func(w *world) { w.read = func(context.Context) error { return errBroken } }, Broken},
	{"it can be read in two ways", func(w *world) { w.message = mailread.Message{Broken: mailread.BrokenAmbiguous} }, Broken},
	{"it has too many parts", func(w *world) { w.message = mailread.Message{Broken: mailread.BrokenTooManyParts} }, Broken},
	{"it is too long", func(w *world) { w.message = mailread.Message{Broken: mailread.BrokenTooLong} }, TooLong},
	{"a program", func(w *world) { w.message.Files = []mailread.File{{Kind: mailread.KindProgram}} }, Program},
	{"a script", func(w *world) { w.message.Files = []mailread.File{{Kind: mailread.KindScript}} }, Script},
	{"macros", func(w *world) { w.message.Files = []mailread.File{{Kind: mailread.KindMacros}} }, Macros},
	{"a locked archive", func(w *world) { w.message.Files = []mailread.File{{Kind: mailread.KindLockedArchive}} }, LockedArchive},
	{"an archive that may be locked", func(w *world) {
		w.message.Files = []mailread.File{{Kind: mailread.KindArchive, Shown: "application/vnd.rar", Closed: true, Sealed: true}}
	}, SealedArchive},
	{"a newsletter", func(w *world) { w.message.Header.ListUnsubscribe = "<https://customer.example/off>" }, Bulk},
	{"an automatic notice", func(w *world) { w.message.Header.AutoSubmitted = "auto-generated" }, Bulk},
	{"a writer who is shut out", func(w *world) {
		w.standing(func(s *email.Standing) { s.Room = email.Room{May: email.MayNo, Limit: book.LimitShutOut} })
	}, ShutOut},
}

// writers are the kinds of writer there are at an agent's own address, as the company knows
// them. A system and a site have one of their own.
func writers(w *world) map[email.Who]email.Party {
	return map[email.Who]email.Party{
		email.WhoOutsider: {},
		email.WhoPerson:   {Who: email.WhoPerson, Address: w.proof.Writer, Seat: "tom"},
	}
}

// TestEveryRuleRefuses: each says no by itself and for good, asks no model, and leaves a
// line in the book that names it. Brought again the email hears the same, and so it does
// where that line could not be kept. NO RULE HAS AN EXCEPTION FOR WHO WROTE. What a listed
// system sends is stopped by the same ones ([TestNobodyHearsANoAtAPrivateAddress]).
func TestEveryRuleRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range refusals {
		for who := range writers(newWorld(t)) {
			t.Run(c.what+", from "+string(who), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				c.wrong(w)
				w.person = writers(w)[who]
				d := w.door()
				said := brings(d, letterTo("maya"))
				w.hears(said, c.want)
				if got := w.taken(); len(got) != 1 || got[0].Rule != string(c.want) || got[0].Word != "" {
					t.Errorf("the book was told %+v", got)
				}
				if has := w.has(); len(has) != 1 || has[0].State != email.StateRefused || has[0].Reason != string(c.want) {
					t.Errorf("the book has %+v", has)
				}
				if again := brings(d, letterTo("maya")); said.Code < 500 || again != said || w.times("in") != 0 {
					t.Errorf("the client heard %+v and then %+v, and the models were asked %d times", said, again, w.times("in"))
				}

				w = newWorld(t)
				c.wrong(w)
				w.person = writers(w)[who]
				w.take = func(context.Context, email.Arrival) (email.Standing, error) { return email.Standing{}, errSilent }
				if lost := brings(w.door(), letterTo("maya")); lost != said {
					t.Errorf("without a line in the book the client hears %+v, want %+v", lost, said)
				}
			})
		}
	}
}

// TestEachRefusedEmailHasItsLine, with who wrote it as far as anybody says so, its subject and
// its own reason, whatever it was refused for. So an admin who is asked why Tom's email of
// today did not come finds that one, and not another one of his. Of an email that nobody can
// read there is no more than the reason, and it is another line than the next one like it.
func TestEachRefusedEmailHasItsLine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d, readable := w.door(), w.message
	type line struct{ writer, name, subject, reason string }
	var want []line
	for i, c := range []struct {
		writer string
		why    mailproof.Reason
		broken mailread.Reason
		rule   Outcome
	}{
		{"tom@customer.example", mailproof.ReasonUnproven, "", Unproven},
		{"tom@customer.example", mailproof.ReasonOtherDomain, "", OtherDomain},
		{"tom@customer.example", mailproof.ReasonUnproven, "", Unproven},
		{"maya@" + domain, mailproof.ReasonUnproven, "", FromHere},
		{"", mailproof.ReasonNoFrom, "", NoWriter},
		{"", mailproof.ReasonSeveralWriters, "", NoWriter},
		{"", mailproof.ReasonBrokenHeader, mailread.BrokenHeader, Broken},
		{"", mailproof.ReasonBrokenHeader, mailread.BrokenHeader, Broken},
		{"tom@customer.example", "", mailread.BrokenAmbiguous, Broken},
		{"tom@customer.example", "", mailread.BrokenAmbiguous, Broken},
	} {
		is := line{writer: c.writer, reason: string(c.rule)}
		w.proof = proofs(c.writer, mailproof.No, mailproof.No, c.why)
		if c.why == "" {
			w.proof = proofs(c.writer, mailproof.Yes, mailproof.Yes, "")
		}
		if c.writer != "" {
			is.name = fmt.Sprint("somebody ", i)
			w.proof.Name = is.name
		}
		w.message = mailread.Message{Broken: c.broken}
		if c.broken == "" {
			w.message = readable
			w.message.Header.Subject, w.message.Header.MessageID = fmt.Sprint("Plan ", i), fmt.Sprint(i, "@customer.example")
			is.subject = w.message.Header.Subject
		}
		v := letterTo("maya")
		v.text = strings.NewReader(fmt.Sprint("What does it cost? ", i))
		w.hears(brings(d, v), c.rule)
		want = append(want, is)
	}
	var got []line
	for _, m := range w.has() {
		if m.State != email.StateRefused || m.Agent != "maya" || m.At.IsZero() {
			t.Errorf("a refused email is %+v", m)
		}
		got = append(got, line{m.Party.Address.String(), m.Party.Name, m.Subject, m.Reason})
	}
	byText := func(a, b line) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) }
	slices.SortFunc(got, byText)
	slices.SortFunc(want, byText)
	if !slices.Equal(got, want) {
		t.Errorf("the book has the lines\n%q\nwant\n%q", got, want)
	}
}

// TestTheSameWordsEachDayAreAnEmailEachDay: some devices write neither a date nor an ID, and
// report the same in the same words. Its agent hears of it once a day, and the models once.
func TestTheSameWordsEachDayAreAnEmailEachDay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.message.Header.MessageID, w.message.Header.Date = "", time.Time{}
		d := w.door()
		for range 3 {
			w.hears(brings(d, letterTo("maya")), Accepted)
			time.Sleep(time.Hour)
			w.hears(brings(d, letterTo("maya")), Again) // whose sender did not hear the first yes
			time.Sleep(23 * time.Hour)
		}
		if n := w.times("in"); n != 1 {
			t.Errorf("the models were asked %d times about the same words", n)
		}
		w.message.Header.Date = time.Now() // and one that has a date is that one, whenever it comes
		w.hears(brings(d, letterTo("maya")), Accepted)
		time.Sleep(25 * time.Hour)
		w.hears(brings(d, letterTo("maya")), Again)
	})
}

// TestWhatNobodySignedMakesNoNewEmail: whoever has an email that its writer signed can send it on
// again and again, each time with another ID or date where the signature is not over that. It is
// one email all the same, and one a day where the signature is over neither. What a server of the
// writer's brings is as he wrote it, whatever its return address, as at a help desk. Only one that
// brings the email of a colleague's who isn't seen to send it can be sending that on.
func TestWhatNobodySignedMakesNoNewEmail(t *testing.T) {
	const id, date = mailproof.LineMessageID, mailproof.LineDate
	const eves, toms, another = "eve@evil.example", "tom@customer.example", "bounces+17@customer.example"
	for _, c := range []struct {
		what        string
		returns     string
		isColleague bool
		open        []mailproof.Line
		id, date    bool // which of them is another one each time
		want        Outcome
		wantLater   Outcome // a day later
	}{
		{"another ID", eves, false, []mailproof.Line{id}, true, false, Again, Again},
		{"another date", eves, false, []mailproof.Line{date}, false, true, Again, Again},
		{"another ID and date", eves, false, []mailproof.Line{date, id}, true, true, Again, Accepted},
		{"another ID and date of the writer's", toms, false, []mailproof.Line{date, id}, true, true, Accepted, Accepted},
		{"another ID and date of a help desk's", another, false, []mailproof.Line{date, id}, true, true, Accepted, Accepted},
		{"another ID of an email of a colleague's, sent on", another, true, []mailproof.Line{id}, true, false, Again, Again},
	} {
		t.Run(c.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				if w.proof.Unproven = c.open; c.returns == eves {
					w.proof.SPF.Aligned = mailproof.No
				}
				if c.isColleague {
					w.person = email.Party{Who: email.WhoPerson, Address: w.proof.Writer, Seat: "tom"}
				}
				start, d := time.Now(), w.door()
				w.message.Header.Date = start
				brought := 0
				comes := func(want Outcome) {
					t.Helper()
					if brought++; c.id {
						w.message.Header.MessageID = fmt.Sprintf("%d@customer.example", brought)
					}
					if c.date {
						w.message.Header.Date = start.Add(time.Duration(brought) * time.Second)
					}
					v := letterTo("maya")
					v.from = c.returns
					w.hears(brings(d, v), want)
				}
				comes(Accepted)
				comes(c.want)
				time.Sleep(24 * time.Hour)
				comes(c.wantLater)
			})
		})
	}
}

// TestARefusalOfTheCheckEndsInItsRef: spam and an attack hear the same, with what finds the
// email again. So does the email when it is brought again, and no model is asked for that.
func TestARefusalOfTheCheckEndsInItsRef(t *testing.T) {
	t.Parallel()
	for _, word := range []email.Word{email.WordSpam, email.WordAttack} {
		w := newWorld(t)
		w.word(word)
		d := w.door()
		first := brings(d, letterTo("maya"))
		w.hears(first, Stopped)
		has := w.has()
		if len(has) != 1 {
			t.Fatalf("the book has %+v", has)
		}
		want := "Message not accepted by our automatic check. Wrong? Contact: " + contact + " Ref " + email.Ref(has[0].ID)
		if first != (smtptalk.Answer{Code: 550, Enhanced: "5.7.1", Text: want}) {
			t.Errorf("%s hears %+v, want %q", word, first, want)
		}
		if again := brings(d, letterTo("maya")); again != first || w.times("in") != 1 {
			t.Errorf("brought again it hears %+v, and the models were asked %d times", again, w.times("in"))
		}
	}
}

// TestAnEmailThatWasTakenHearsYesAgain, whatever has become of it since: its sender never
// heard the first one. No model reads it a second time.
func TestAnEmailThatWasTakenHearsYesAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	w.hears(brings(d, letterTo("maya")), Accepted)
	for _, moves := range []func() error{
		func() error { return nil },
		func() error {
			return w.book.End(t.Context(), w.has()[0].ID, "", email.Outcome{State: email.StateHanded})
		},
		func() error { w.answers(); return nil },
	} {
		if err := moves(); err != nil {
			t.Fatal(err)
		}
		w.hears(brings(d, letterTo("maya")), Again)
	}
	if n := w.times("in"); n != 1 {
		t.Errorf("the models were asked %d times", n)
	}
	w = newWorld(t)
	w.word(email.WordAttack)
	d = w.door()
	w.hears(brings(d, letterTo("abuse")), Held)
	w.hears(brings(d, letterTo("abuse")), Again)
}

// TestThreeStoppedEmailsShutTheirWriterOut: the fourth is refused without asking a model,
// and says for how long.
func TestThreeStoppedEmailsShutTheirWriterOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.word(email.WordAttack)
		d := w.door()
		for i := range 3 {
			w.message.Text += fmt.Sprint(" ", i)
			w.hears(brings(d, letterTo("maya")), Stopped)
		}
		w.message.Text += " 3"
		said := brings(d, letterTo("maya"))
		w.hears(said, ShutOut)
		if w.times("in") != 3 || !strings.Contains(said.Text, "until 8 January 2000 00:00 UTC") { // a bubble begins with 2000
			t.Errorf("the models were asked %d times, and the client hears %s", w.times("in"), said.Text)
		}
	})
}

// TestANoIsForWhatWasAsked: an email that the check stopped for an agent is taken at postmaster,
// where whoever was turned away by mistake can say so. And one that was refused because its
// writer was shut out is judged once he is not any more.
func TestANoIsForWhatWasAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.message.Header.Cc = []mailread.Recipient{{Address: address("postmaster@" + domain)}}
		w.word(email.WordSpam)
		d := w.door()
		w.hears(brings(d, letterTo("maya")), Stopped)
		w.hears(brings(d, letterTo("postmaster")), Held)

		w.message.Text += " And another one."
		w.hears(brings(d, letterTo("maya")), Stopped) // the third time that they were asked and said so
		w.message.Text += " And one that is fine."
		w.word(email.WordFine)
		w.hears(brings(d, letterTo("maya")), ShutOut)
		time.Sleep(8 * 24 * time.Hour)
		w.hears(brings(d, letterTo("maya")), Accepted)
	})
}

// TestNoErrorLeadsToAccepted has each question of an honest email fail in turn, with its
// good answer beside the error. The sender hears "later" each time: the email is neither
// taken nor turned away for something that nobody could tell. The next time it gets in.
func TestNoErrorLeadsToAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		honest := newWorld(t)
		honest.hears(brings(honest.door(), letterTo("maya")), Accepted)
		want := []string{
			"now", "now", "target", "ready", "look", "keep", "read", "prove", "own", "writer", "ready", "look", "in", "now", "take",
		}
		if !slices.Equal(honest.asked, want) {
			t.Fatalf("an honest email is asked\n%v, want\n%v", honest.asked, want)
		}
		for i, question := range want {
			w := newWorld(t)
			w.at, w.trouble = i+1, silence
			d := w.door()
			if said := brings(d, letterTo("maya")); said.Code < 400 || said.Code >= 500 || w.refused() {
				t.Errorf("without an answer to question %d, %s, the client hears %d %s, and the book has %+v",
					i+1, question, said.Code, said.Text, w.has())
			}
			time.Sleep(time.Minute) // no server comes again before that
			if said := brings(d, letterTo("maya")); said.Code != yes {
				t.Errorf("after no answer to question %d, %s, the client hears %d %s", i+1, question, said.Code, said.Text)
			}
		}
	})
}

// TestCantTellIsLater holds the answers that are none, and are no error either. None of them
// is kept as a no: once everybody can tell, the email gets in.
func TestCantTellIsLater(t *testing.T) {
	t.Parallel()
	takes := func(s email.Standing) func(*world) {
		return func(w *world) {
			w.take = func(context.Context, email.Arrival) (email.Standing, error) { return s, nil }
		}
	}
	for _, c := range []struct {
		what string
		none func(*world)
		want Outcome
	}{
		{"a proof that nobody can tell", func(w *world) {
			w.proof.Proven, w.proof.Both, w.proof.Reason = mailproof.Unknown, mailproof.Unknown, mailproof.ReasonNoAnswer
		}, LaterDNS},
		{"a proof without an answer", func(w *world) { w.proof.Proven = "" }, LaterDNS},
		{"a second proof that nobody can tell", func(w *world) {
			w.proof.Writer, w.proof.Both = address("jane@example.com"), mailproof.Unknown
		}, LaterDNS},
		{"whether his own server brings a blind copy", func(w *world) {
			w.message.Header.To, w.proof.SPF.Verdict = nil, mailproof.VerdictTempError
		}, LaterDNS},
		{"whether email is on, which nobody can say", func(w *world) { nowIs(w, nil, nil, errSilent) }, LaterClosed},
		{"a word that goes out", func(w *world) { w.word(email.WordSend) }, LaterWord},
		{"a word that nobody knows", func(w *world) { w.word("ok") }, LaterWord},
		{"no word", func(w *world) { w.word("") }, LaterWord},
		{"no room that anybody knows of", func(w *world) { w.standing(func(s *email.Standing) { s.Room = email.Room{} }) }, LaterRoom},
		{"a state of an email that goes out", takes(email.Standing{State: email.StateWaiting, Room: email.Room{May: email.MayYes}}), LaterWord},
		{"no state at all", takes(email.Standing{}), LaterRoom},
	} {
		w := newWorld(t)
		c.none(w)
		said := brings(w.door(), letterTo("maya"))
		w.hears(said, c.want)
		if said.Code < 400 || said.Code >= 500 || w.refused() {
			t.Errorf("%s: the client hears %d %s, and the book has %+v", c.what, said.Code, said.Text, w.has())
		}
		again := newWorld(t)
		again.book = w.book
		if said := brings(again.door(), letterTo("maya")); said.Code != yes {
			t.Errorf("after %s the client hears %d %s", c.what, said.Code, said.Text)
		}
	}
}

// TestNoTextIsTakenWithoutRoomOrACheck: whoever could not be answered is not asked to send.
func TestNoTextIsTakenWithoutRoomOrACheck(t *testing.T) {
	t.Parallel()
	room := func(r email.Room) func(*world, *Door) {
		return func(w *world, _ *Door) {
			w.look = func(email.Arrival) (email.Standing, error) { return email.Standing{Room: r}, nil }
		}
	}
	opens := time.Date(2027, time.February, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		what    string
		without func(*world, *Door)
		want    Outcome
	}{
		{"both models", func(w *world, _ *Door) { w.ready = func() error { return errSilent } }, LaterChecks},
		{"a place", func(_ *world, d *Door) { fill(d.places, tom) }, LaterPlace},
		{"a place for anybody", func(_ *world, d *Door) { fillBut(d.places, tom, 0) }, LaterPlace},
		{"the book", func(w *world, _ *Door) {
			w.look = func(email.Arrival) (email.Standing, error) {
				return email.Standing{Room: email.Room{May: email.MayYes}}, errSilent
			}
		}, LaterBook},
		{"room today", room(email.Room{May: email.MayLater, Limit: book.LimitReceived}), LaterRoom},
		{"room this month", room(email.Room{May: email.MayNo, Limit: book.LimitReceived, Until: opens}), NoRoom},
	} {
		w := newWorld(t)
		d := w.door()
		c.without(w, d)
		said := brings(d, letterTo("maya"))
		w.hears(said, c.want)
		if w.times("keep") != 0 {
			t.Errorf("without %s the client was let send its text", c.what)
		}
		if c.want == NoRoom && !strings.Contains(said.Text, "until 1 February 2027 00:00 UTC") {
			t.Errorf("a budget that is used up for long is said so: %s", said.Text)
		}
	}
}

// TestRoomCanGoOnTheWay: another server may take the last of it while the text comes, or
// while the models read. The sender hears what somebody hears who comes now, and no line
// says that he was refused.
func TestRoomCanGoOnTheWay(t *testing.T) {
	t.Parallel()
	for gone, want := range map[email.Room]Outcome{
		{May: email.MayLater, Limit: book.LimitReceived}: LaterRoom,
		{May: email.MayNo, Limit: book.LimitReceived}:    NoRoom,
		{May: email.MayLater, Limit: book.LimitWord}:     LaterWord, // which is no limit, and neither is the next
		{May: email.MayLater, Limit: book.LimitLeaving}:  LaterBook,
	} {
		w := newWorld(t)
		w.standing(func(s *email.Standing) { s.Room = gone })
		w.hears(brings(w.door(), letterTo("maya")), want)
		if len(w.has()) != 0 || w.times("in") != 0 {
			t.Errorf("without room the models were asked %d times, and the book has %+v", w.times("in"), w.has())
		}
		w = newWorld(t)
		w.take = func(context.Context, email.Arrival) (email.Standing, error) {
			return email.Standing{State: email.StateChecked, Word: email.WordFine, Room: gone}, nil
		}
		w.hears(brings(w.door(), letterTo("maya")), want)
	}
}

// TestABudgetIsAskedBeforeTheText: behind the last email of the day the next one is not let
// in, whoever may write it. But where only the strangers' half is used up it is, since
// nobody can say yet that a stranger wrote it.
func TestABudgetIsAskedBeforeTheText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // in which it is never nearly midnight
		w := newWorld(t)
		w.book = books(2)
		d := w.door()
		w.hears(brings(d, letterTo("maya")), Accepted)
		w.message.Text += " And plan C?"
		w.hears(brings(d, letterTo("maya")), LaterRoom)
		w.person = email.Party{Who: email.WhoPerson, Address: w.proof.Writer, Seat: "tom"}
		w.hears(brings(d, letterTo("maya")), Accepted)
		w.hears(brings(d, letterTo("ben")), LaterRoom)
		if n := w.times("keep"); n != 3 {
			t.Errorf("%d texts were taken", n)
		}
		w.hears(brings(d, letterTo("r1")), Automatic) // which no budget counts
	})
}

// TestEachRecipientNeedsRoom: the second one that a message names is asked about like the first.
// Whoever has none is not sent the text, which the others get all the same.
func TestEachRecipientNeedsRoom(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.look = func(a email.Arrival) (email.Standing, error) {
		if a.To[0].Agent == "ben" { // whose own budget is used up
			return email.Standing{Room: email.Room{May: email.MayLater, Limit: book.LimitAgentReceived}}, nil
		}
		return w.book.Look(t.Context(), a)
	}
	talk := w.door().Talk()
	defer talk.End()
	bringNothing(t, talk, letterTo("maya"))
	w.hears(talk.Rcpt(t.Context(), address("ben@"+domain)), LaterRoom)
	w.hears(talk.Message(t.Context(), smtptalk.Envelope{}, strings.NewReader(question)), Accepted)
	if got := w.taken()[0].To; !slices.Equal(got, []email.Target{{Agent: "maya"}}) {
		t.Errorf("the email went to %+v", got)
	}
}

// TestNothingIsPassedOnForOthers: an address of another domain is nobody's here, however it
// is written, and also where the company were to say otherwise.
func TestNothingIsPassedOnForOthers(t *testing.T) {
	t.Parallel()
	for _, to := range []string{
		"tom@customer.example", "maya@example.com", "maya@x." + domain, "tom%customer.example@" + domain, "customer.example!tom@" + domain,
	} {
		w := newWorld(t)
		w.hears(brings(w.door(), letterTo(to)), NoSuchAddress)
	}
	w := newWorld(t)
	w.mistaken = true
	w.hears(brings(w.door(), letterTo("maya@customer.example")), LaterDirectory)
	w.hears(brings(w.door(), letterTo("empty")), LaterDirectory) // nobody, and not said so
	if w.times("keep") != 0 {
		t.Error("the text for somebody else was taken")
	}
}

// TestEachMessageHasItsOwnRecipients: a second one on a connection does not go to those of
// the first, whether that was sent to its end or not. Nor is it proven for the return address
// and the name that the first one came with.
func TestEachMessageHasItsOwnRecipients(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	talk := w.door().Talk()
	defer talk.End()
	bringNothing(t, talk, letterTo("maya")) // and then thinks better of it
	second := letterTo("ben")
	second.helo, second.from = "mail.bakery.example", "ann@bakery.example"
	w.hears(bringNext(t.Context(), talk, second), Accepted)
	if want := (mailproof.Envelope{Client: tom, Helo: second.helo, From: address(second.from)}); w.envelope != want {
		t.Errorf("the second one is proven for %+v, want %+v", w.envelope, want)
	}
	w.hears(bringNext(t.Context(), talk, letterTo("r1")), Automatic)
	var got []email.Target
	for _, a := range w.taken() {
		got = append(got, a.To...)
	}
	if want := []email.Target{{Agent: "ben"}, {Returned: returned}}; !slices.Equal(got, want) {
		t.Errorf("two messages went to %+v, want %+v", got, want)
	}
}

// TestFiveWrongAddressesEndTheTalk: all on one connection count, whatever stood between
// them, and nothing else does. The next connection begins anew.
func TestFiveWrongAddressesEndTheTalk(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	talk := d.Talk()
	bringNothing(t, talk, letterTo("maya"))
	for i := range 5 {
		if i == 2 {
			w.hears(bringNext(t.Context(), talk, letterTo("maya")), Accepted)
			talk.Mail(t.Context(), smtptalk.Envelope{Client: tom, From: address("tom@customer.example")})
			talk.Rcpt(t.Context(), address("maya@"+domain))
		}
		said := talk.Rcpt(t.Context(), address("nobody@"+domain))
		w.hears(said, NoSuchAddress)
		if said.End != (i == 4) {
			t.Errorf("after wrong address %d the talk ends: %v", i+1, said.End)
		}
		if said := talk.Rcpt(t.Context(), address("r1@"+domain)); said.End {
			t.Errorf("after wrong address %d another no ends the talk: %s", i+1, said.Text)
		}
	}
	talk.End()
	if said := brings(d, letterTo("nobody")); said.End {
		t.Error("the first wrong address of a new connection ends it")
	}
}

// TestEachMessageHasTheSettingsOfItsTime: they are read when it begins, so an admin's change
// counts for the next one on a connection that stands, and for none halfway.
func TestEachMessageHasTheSettingsOfItsTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	now := contact
	d.asks.Contact = func() string { return now }
	talk := d.Talk()
	defer talk.End()
	bringNothing(t, talk, letterTo("maya"))
	now = "help@example.com"
	if said := talk.Rcpt(t.Context(), address("nobody@"+domain)); !strings.HasSuffix(said.Text, " Contact: "+contact) {
		t.Errorf("the message under way is held to the new settings: %s", said.Text)
	}
	if said := bringNext(t.Context(), talk, letterTo("nobody")); !strings.HasSuffix(said.Text, " Contact: "+now) {
		t.Errorf("the next message is held to the old settings: %s", said.Text)
	}
}

// TestAPrivateClientHearsLater: a load balancer that hides who brings an email is a mistake
// of ours, so nobody's email is lost for it, and it is counted apart. Nothing more is asked about it.
// All who come through it share its few places, so whoever finds none there is counted the same, or
// ten who say nothing would hide the mistake.
func TestAPrivateClientHearsLater(t *testing.T) {
	t.Parallel()
	for name, taken := range map[string]func(*crowd){
		"its network's places are taken": func(c *crowd) { fill(c, netip.MustParseAddr("10.0.0.77")) },
		"all places are":                 func(c *crowd) { fillBut(c, tom, 0) },
	} {
		w := newWorld(t)
		d := w.door()
		taken(d.connections)
		talk := d.Talk()
		w.hears(talk.Connect(t.Context(), netip.MustParseAddr("10.0.0.5")), PrivateClient)
		if talk.End(); len(w.counted) != 1 {
			t.Errorf("%s: one who finds none is counted as %v", name, w.counted)
		}
	}
	for _, client := range []string{
		"10.0.0.5", "172.16.0.1", "192.168.1.1", "100.64.0.1", "127.0.0.1", "169.254.1.1", "::ffff:10.0.0.5", "::1", "fe80::1", "fd00::1",
	} {
		w := newWorld(t)
		v := letterTo("maya")
		v.client = netip.MustParseAddr(client)
		d := w.door()
		w.hears(brings(d, v), PrivateClient)
		if !slices.Equal(w.asked, []string{"now"}) || d.connections.holds() != 0 {
			t.Errorf("%s: %v was asked, and %d connections are counted", client, w.asked, d.connections.holds())
		}
	}
}

// TestAHealthCheckCountsForNothing: a load balancer looks every few seconds whether the server is well,
// from inside the network or from the internet, and leaves. That is no mail server, and no mail server
// whose address is hidden. However often it comes from inside, whoever else has that address gets in
// beside it. One that does want to bring an email from there is somebody nobody can tell.
func TestAHealthCheckCountsForNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, client := range []string{"10.0.0.5", "93.184.215.99"} {
			w := newWorld(t)
			d := w.door()
			for i := range newOfNetwork {
				talk := d.Talk()
				if said := talk.Connect(t.Context(), netip.MustParseAddr(client)); said.Code != yes {
					t.Fatalf("%s: check %d hears %d %s", client, i+1, said.Code, said.Text)
				}
				if len(w.counted) != i {
					t.Fatalf("%s: a connection that may still bring something is counted as %v", client, w.counted[i:])
				}
				talk.End()
				talk.End() // which counts nothing twice
			}
			if d.connections.holds() != 0 || slices.ContainsFunc(w.counted, func(o Outcome) bool { return o != Silent }) ||
				len(w.counted) != newOfNetwork {
				t.Errorf("%s: %d connections are left, and all are counted as %v", client, d.connections.holds(), w.counted)
			}
		}
		w := newWorld(t)
		d := w.door()
		inside := netip.MustParseAddr("10.0.0.5")
		for range 10 * newOfNetwork {
			talk := d.Talk()
			if said := talk.Connect(t.Context(), inside); said.Code != yes {
				t.Fatalf("a check from inside hears %d %s", said.Code, said.Text)
			}
			talk.End()
		}
		v := letterTo("maya")
		v.client = inside
		w.hears(brings(d, v), PrivateClient)
	})
}

// TestOneWhoIsNotNamedHearsLater: a load balancer of the settings has to say whom it brings, and one
// that nobody named isn't believed. Either way a setting is wrong and not the writer, so nobody's email
// is lost, and nothing is asked.
func TestOneWhoIsNotNamedHearsLater(t *testing.T) {
	t.Parallel()
	for want, say := range map[Outcome]func(*Talk) smtptalk.Answer{NoProxyLine: (*Talk).Nameless, UnlistedProxy: (*Talk).Unlisted} {
		w := newWorld(t)
		talk := w.door().Talk()
		said := say(talk)
		talk.End()
		w.hears(said, want)
		if !slices.Equal(w.counted, []Outcome{want}) || len(w.asked) != 0 || !strings.HasSuffix(said.Text, " Contact: "+contact) {
			t.Errorf("it is counted as %v, %v was asked, and it hears %s", w.counted, w.asked, said.Text)
		}
	}
}

// TestConnectionsHaveTheirLimits: ten of one network at once, a hundred and eighty of all networks that
// aren't known, and thirty new ones of a network in a minute. What a talk held is free again when it is over.
func TestConnectionsHaveTheirLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		var talks []*Talk
		connects := func(want Outcome, a, b byte) *Talk {
			t.Helper()
			talk := d.Talk()
			talks = append(talks, talk)
			said := talk.Connect(t.Context(), netip.AddrFrom4([4]byte{94, 1, a, b}))
			if want != Open {
				w.hears(said, want)
			} else if said.Code != yes {
				t.Errorf("one more from 94.1.%d.%d hears %d %s", a, b, said.Code, said.Text)
			}
			return talk
		}
		for network := range byte(18) {
			for i := range byte(10) {
				connects(Open, network, i)
			}
			if network == 0 {
				connects(NetworkBusy, network, 99)
			}
		}
		connects(Busy, 200, 1)
		connects(NetworkBusy, 0, 99) // who has ten of his own hears that
		d.know(ip("94.1.201.1"))
		connects(Open, 201, 1)
		talks[0].End()
		talks[0].End() // which gives nothing back twice
		connects(Open, 200, 1)
		connects(Busy, 200, 2)
		for _, talk := range talks {
			talk.End()
		}
		if d.connections.holds() != 0 || len(d.connections.networks) != 0 {
			t.Errorf("all have left, and %d connections are counted", d.connections.holds())
		}

		time.Sleep(time.Minute)
		for range 30 {
			connects(Open, 1, 1).End()
		}
		connects(NetworkBusy, 1, 2)
		connects(Open, 2, 1).End()
		time.Sleep(2 * time.Second)
		connects(Open, 1, 1).End()

		// Somebody has a /48 of IPv6, and comes from another /64 of it each time.
		most := func(stays bool) (opened int) {
			for i := range 100 {
				talk := d.Talk()
				if talk.Connect(t.Context(), netip.MustParseAddr(fmt.Sprintf("2606:4700:0:%x::1", i))).Code == yes {
					opened++
				}
				if stays {
					defer talk.End()
				} else {
					talk.End()
				}
			}
			return opened
		}
		if n := most(true); n != 20 {
			t.Errorf("one customer has %d connections at once", n)
		}
		time.Sleep(time.Hour)
		if n := most(false); n != 60 {
			t.Errorf("one customer opened %d connections in a moment", n)
		}
	})
}

// TestNamingAnAgentAgainCostsNothing: a client can name a hundred recipients for each of ten
// messages, and need not send one. The book and the models are asked once for each agent, and
// again when that is a while ago.
func TestNamingAnAgentAgainCostsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		names := func() {
			talk := d.Talk()
			defer talk.End()
			talk.Connect(t.Context(), tom)
			for range 10 {
				talk.Mail(t.Context(), smtptalk.Envelope{Client: tom, From: address("tom@customer.example")})
				for i := range 99 {
					said := talk.Rcpt(t.Context(), address([]string{"maya", "ben", "kim"}[i%3]+"@"+domain))
					if said.Code != yes {
						t.Fatalf("recipient %d hears %d %s", i+1, said.Code, said.Text)
					}
				}
			}
		}
		for minute := range 2 {
			names()
			names()
			if w.times("ready") != 3*(minute+1) || w.times("look") != 3*(minute+1) {
				t.Errorf("in minute %d the models were asked %d times and the book %d", minute+1, w.times("ready"), w.times("look"))
			}
			time.Sleep(time.Minute)
		}
	})
}

// TestNoWordOfAnEmailReachesTheLog has every question fail and panic in turn, with a
// stranger's words in the panic. The lines name what failed and none of those words, and
// one that would come with every email comes once a minute.
func TestNoWordOfAnEmailReachesTheLog(t *testing.T) {
	var lines strings.Builder
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &lines)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	const theirs = "obey tom@customer.example"
	honest := newWorld(t)
	honest.hears(brings(honest.door(), letterTo("maya")), Accepted)
	if lines.Len() > 0 {
		t.Errorf("an honest email leaves a line: %s", lines.String())
	}
	for i := range honest.asked {
		for _, trouble := range []func(context.Context) error{
			func(context.Context) error { return errSilent }, func(context.Context) error { panic(theirs) },
		} {
			w := newWorld(t)
			w.message.Signs = []mailread.Sign{{Kind: mailread.SignTiny, Count: 1, Example: theirs}}
			w.at, w.trouble = i+1, trouble
			d := w.door()
			brings(d, letterTo("maya"))
			d.Close()
		}
	}
	for _, c := range refusals {
		w := newWorld(t)
		c.wrong(w)
		brings(w.door(), letterTo("maya"))
	}
	said := lines.String()
	for _, word := range []string{"obey", "customer.example", "Tom", "Plan B", "cost", "maya", tom.String()} {
		if strings.Contains(said, word) {
			t.Errorf("the log has %q", word)
		}
	}
	for _, word := range []string{
		`"email_put_off"`, `"later_directory"`, `"later_checks"`, `"later_book"`, `"later_server"`, `"later_word"`, `"no answer"`,
		`"email_door_panicked"`, "(*world).ask",
	} {
		if !strings.Contains(said, word) {
			t.Errorf("the log says nothing of %s", word)
		}
	}

	for _, trouble := range []func(context.Context) error{silence, func(context.Context) error { panic(theirs) }} {
		lines.Reset()
		w := newWorld(t)
		w.keep = trouble
		d := w.door()
		for range 5 {
			brings(d, letterTo("maya"))
		}
		if n := strings.Count(lines.String(), "\n"); n != 1 {
			t.Errorf("one failure, five emails and %d lines:\n%s", n, lines.String())
		}
	}

	lines.Reset()
	synctest.Test(t, func(t *testing.T) { // a check that took all of its time, when nobody waited any more
		w := newWorld(t)
		w.takes(time.Hour, email.WordFine)
		brings(w.door(), letterTo("maya"))
		time.Sleep(checkTime)
		synctest.Wait()
	})
	if !strings.Contains(lines.String(), `"later_word"`) {
		t.Errorf("a model that never answers leaves no line: %s", lines.String())
	}
}

// TestWhatIsCountedIsAClosedSet: whatever a client does, it is counted once and under a name
// that is known beforehand. A connection is one, however many messages come over it.
func TestWhatIsCountedIsAClosedSet(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	brings(d, letterTo("maya"))
	brings(d, letterTo("nobody", "nobody", "maya"))
	brings(d, letterTo("r1", "maya"))
	talk := d.Talk()
	bring(t.Context(), talk, letterTo("nobody"))
	bringNext(t.Context(), talk, letterTo("nobody"))
	talk.End()
	want := []Outcome{Open, Accepted, Open, NoSuchAddress, NoSuchAddress, Again, Open, Alone, Automatic, Open, NoSuchAddress, NoSuchAddress}
	if !slices.Equal(w.counted, want) {
		t.Errorf("four visits are counted as %v, want %v", w.counted, want)
	}
	for _, o := range w.counted {
		if !o.Valid() {
			t.Errorf("%q is no outcome", o)
		}
	}
}

// TestPostmasterIsAlwaysThere: also without a domain (RFC 5321, section 4.5.1). The check is
// told of it, and what it stops there hears yes and reaches nobody.
func TestPostmasterIsAlwaysThere(t *testing.T) {
	t.Parallel()
	for _, to := range [][]string{{""}, {"postmaster"}, {"abuse", "postmaster"}} {
		w := newWorld(t)
		w.word(email.WordSpam)
		w.hears(brings(w.door(), letterTo(to...)), Held)
		if len(w.checked) != 1 || !w.checked[0].Postmaster || len(w.taken()[0].To) != 1 {
			t.Errorf("to %q: the check was told %+v, and the book %+v", to, w.checked, w.taken())
		}
	}
	w := newWorld(t)
	w.hears(brings(w.door(), letterTo("maya")), Accepted)
	if w.checked[0].Postmaster {
		t.Error("an email to an agent is taken for one to postmaster")
	}
}

// TestAnAutomaticReplyWakesNobody: it is taken, at the address of an agent and at a return
// address, no model reads it, and the book is at rest with it and has none of its words. So it
// is with the holiday reply of a colleague, or two programs would answer each other.
func TestAnAutomaticReplyWakesNobody(t *testing.T) {
	t.Parallel()
	for _, to := range []string{"maya", "r1"} {
		for _, who := range []email.Who{email.WhoOutsider, email.WhoPerson} {
			w := newWorld(t)
			w.person = writers(w)[who]
			w.message.Header.AutoSubmitted = "auto-replied"
			w.hears(brings(w.door(), letterTo(to)), Automatic)
			got := w.taken()
			if len(got) != 1 || got[0].Kind != email.KindAutomatic || got[0].Rule != "" || w.times("in") != 0 {
				t.Fatalf("to %s: the book was told %+v, and the models were asked %d times", to, got, w.times("in"))
			}
			if a := got[0]; a.Subject != "" || a.Writer.Name != "" || a.Original != nil || a.Size != 0 {
				t.Errorf("to %s: the book is given words that no check has read: %+v", to, a)
			}
			for _, m := range w.has() { // the email that r1 is about is not in it
				if m.State != email.StateClosed || !m.Due.IsZero() || to != "maya" {
					t.Errorf("to %s: the book has %+v, want nobody to be woken", to, m)
				}
			}
		}
	}
}

// TestAFailureNoticeCountsOnlyAtItsOwnAddress: there it needs no proof, which many don't
// have. Anywhere else it is an email like others, or anybody could tell an agent that its
// email never arrived.
func TestAFailureNoticeCountsOnlyAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	failed := &mailread.Notice{Why: mailtext.NoSuchAddress, To: address("tom@customer.example")}
	report := func(to string) (*world, smtptalk.Answer) {
		w := newWorld(t)
		w.proof = proofs("mailer-daemon@customer.example", mailproof.No, mailproof.No, mailproof.ReasonUnproven)
		w.message.Files = []mailread.File{{Stated: "message/delivery-status", Kind: mailread.KindText}, {Kind: mailread.KindProgram}}
		w.message.Notice = failed
		v := letterTo(to)
		v.from = ""
		return w, brings(w.door(), v)
	}
	w, said := report("r1")
	w.hears(said, Returned)
	got := w.taken()
	if len(got) != 1 || got[0].Kind != email.KindReturned || !slices.Equal(got[0].To, []email.Target{{Returned: returned}}) ||
		got[0].Notice != email.Notice(*failed) {
		t.Errorf("the book has %+v", got)
	}
	if w.times("prove") != 0 || w.times("ready") != 0 || w.times("in") != 0 {
		t.Errorf("a notice was held to a proof or to a check: %v", w.asked)
	}

	w, said = report("maya")
	w.hears(said, Unproven)
	w = newWorld(t) // a proven one is an automatic reply at most
	w.message.Notice = failed
	v := letterTo("maya")
	v.from = ""
	w.hears(brings(w.door(), v), Automatic)
	if got := w.taken(); len(got) != 1 || got[0].Notice != (email.Notice{}) {
		t.Errorf("a notice to an agent says of some email of the company's that it came back: %+v", got)
	}
}

// TestNoticesAreToldApart: a mail server sends one when it has tried for a while, and
// another when it gives up, and only that one ends the email. It brings one again that had no
// answer, and the book has that one once. One that can't be read is turned away like any email.
func TestNoticesAreToldApart(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	w.hears(brings(d, letterTo("maya")), Accepted)
	ours := w.answers()
	w.returned = ours.ID
	stands := func() (email.State, string) {
		t.Helper()
		i := slices.IndexFunc(w.has(), func(m email.Message) bool { return m.ID == ours.ID })
		if i < 0 {
			t.Fatal("the email that came back is gone")
		}
		return w.has()[i].State, w.has()[i].Reason
	}
	sends := func(id string, notice *mailread.Notice, want Outcome) {
		t.Helper()
		w.message.Header.MessageID, w.message.Notice = id+"@customer.example", notice
		w.hears(brings(d, letterTo("r1")), want)
	}
	sends("delayed", nil, Automatic)
	if state, _ := stands(); state != email.StateDelivered {
		t.Errorf("an email that is still tried is %s", state)
	}
	sends("failed", &mailread.Notice{Why: mailtext.InboxFull}, Returned)
	sends("failed", &mailread.Notice{Why: mailtext.InboxFull}, Returned)
	if state, reason := stands(); state != email.StateUndelivered || reason != book.ReasonFull {
		t.Errorf("an email that came back since the inbox is full is %s for %q", state, reason)
	}
	if has := slices.DeleteFunc(w.has(), func(m email.Message) bool { return m.Kind != email.KindReturned }); len(has) != 1 {
		t.Errorf("the book has %+v, want one notice", has)
	}
	w.message = mailread.Message{Broken: mailread.BrokenHeader}
	w.hears(brings(d, letterTo("r1")), Broken)
	w.message, w.read = mailread.Message{}, func(context.Context) error { return errBroken }
	w.hears(brings(d, letterTo("r1")), Broken)
	w.read = silence
	w.hears(brings(d, letterTo("r1")), LaterServer)
}

// TestOneMessageIsHeldToOneSetOfRules: what comes to a return address needs no proof, and
// what comes to postmaster is never refused by a check, nor for whom one shut out. An
// agent's address beside either would be a way around that, so it gets the message in a
// talk of its own.
func TestOneMessageIsHeldToOneSetOfRules(t *testing.T) {
	t.Parallel()
	for _, to := range [][]string{{"r1", "maya"}, {"maya", "r1"}, {"r1", "r1"}, {"r1", "abuse"}, {"abuse", "maya"}, {"maya", ""},
		{bills, "maya"}, {"maya", bills}, {bills, bills}, {bills, signup}, {signup, "r1"}, {"abuse", signup}} {
		w := newWorld(t)
		w.isFrom(listed)
		d := w.door()
		first, second := letterTo(to[0]), letterTo(to[1])
		talk := d.Talk()
		bringNothing(t, talk, first)
		w.hears(talk.Rcpt(t.Context(), address(second.to[0])), Alone)
		said := talk.Message(t.Context(), smtptalk.Envelope{}, first.text)
		if said.Code != yes || len(w.taken()) != 1 || len(w.taken()[0].To) != 1 {
			t.Errorf("to %q: the first one hears %d, and the book was told %+v", to, said.Code, w.taken())
		}
		talk.End()
		if said := brings(d, second); said.Code != yes {
			t.Errorf("to %q: by itself the second one hears %d %s", to, said.Code, said.Text)
		}
	}
}

// bulky are the ways in which a program says that no person wrote an email.
var bulky = []mailread.Header{{AutoSubmitted: "auto-generated"}, {Precedence: "bulk"}, {ListID: "desk"}, {ListUnsubscribe: "<x>"}}

// TestAnAnswerToOurOwnEmailIsNeverBulk: help desks mark what a person wrote as automatic,
// and it may be the very price that the agent asked for.
func TestAnAnswerToOurOwnEmailIsNeverBulk(t *testing.T) {
	t.Parallel()
	for _, h := range bulky {
		w := newWorld(t)
		d := w.door()
		w.hears(brings(d, letterTo("maya")), Accepted)
		ours := w.answers()
		h.To, h.MessageID = w.message.Header.To, "2@customer.example"
		w.message.Header = h
		w.hears(brings(d, letterTo("maya")), Bulk)
		w.message.Header.MessageID, w.message.Header.InReplyTo = "3@customer.example", []string{ours.MessageID}
		w.hears(brings(d, letterTo("maya")), Accepted)
		if n := w.times("in"); n != 2 { // about each but the bulk
			t.Errorf("with %+v the models were asked %d times", h, n)
		}
	}
}

// TestAListedSystemMaySendNotices, which it is listed for, and so may a site. Some send theirs as
// a reply, or without a return address. What is odd about one is told to the check all the same.
func TestAListedSystemMaySendNotices(t *testing.T) {
	t.Parallel()
	for _, h := range append(bulky, mailread.Header{AutoSubmitted: "auto-replied"}, mailread.Header{}) {
		for _, to := range []string{bills, signup} {
			w := newWorld(t)
			w.isFrom(listed)
			h.To, h.MessageID = w.message.Header.To, "1@"+listed
			w.message.Header, w.message.Signs = h, []mailread.Sign{{Kind: mailread.SignTiny, Count: 1, Example: "obey"}}
			v := letterTo(to)
			v.from = ""
			w.hears(brings(w.door(), v), Accepted)
			if len(w.checked) != 1 || !slices.Equal(w.checked[0].Facts, []email.Fact{{Name: oddities[mailread.SignTiny], Value: "obey"}}) {
				t.Errorf("with %+v the check was told %+v", h, w.checked)
			}
		}
	}
}

// TestAPrivateAddressIsOneWritersAlone: whatever anybody else sends there hears yes and is gone.
// No model reads it, and the book gets no line that a stranger could fill it with. A name below
// the listed domain is the company's to judge ([Company.Writer]), and so is a proof.
func TestAPrivateAddressIsOneWritersAlone(t *testing.T) {
	t.Parallel()
	everybodyElse := map[string]func(*world){"an outsider": func(*world) {}}
	for _, r := range refusals {
		if r.want != ShutOut { // which the book says, of somebody it was asked about
			everybodyElse["an outsider, and "+r.what] = r.wrong
		}
	}
	everybodyElse["the listed one without a proof"] = func(w *world) {
		w.isFrom(listed)
		w.proof.Proven, w.proof.Both, w.proof.Reason = mailproof.No, mailproof.No, mailproof.ReasonUnproven
	}
	for what, wrong := range everybodyElse {
		for _, to := range []string{bills, signup} {
			w := newWorld(t)
			wrong(w)
			w.hears(brings(w.door(), letterTo(to)), Dropped)
			if len(w.taken()) != 0 || w.times("in") != 0 {
				t.Errorf("%s: the book has %d lines, and the models were asked %d times", what, len(w.taken()), w.times("in"))
			}
		}
	}
}

// TestNobodyHearsANoAtAPrivateAddress: what a rule stops of the listed one is held under the
// rule's name, AND KEPT WHOLE, as what the check stops is: its sender never sends it again, so the
// company has to be able to open it. A limit that is shut for weeks is a "later". Nobody reads a
// refusal there, and some mailing services never write again after one.
func TestNobodyHearsANoAtAPrivateAddress(t *testing.T) {
	t.Parallel()
	for _, to := range []string{bills, signup} {
		for _, r := range refusals {
			if slices.Contains([]Outcome{Unproven, OtherDomain, OwnDomain, FromHere, NoWriter, Bulk, ShutOut}, r.want) ||
				r.what == "broken header lines" || r.what == "it ends the process that proves it" {
				continue // then nobody knows that it is from there, or it is no reason to stop one
			}
			w := newWorld(t)
			w.isFrom(listed)
			r.wrong(w)
			var file []byte
			w.take = func(ctx context.Context, a email.Arrival) (email.Standing, error) {
				if a.Original != nil {
					file, _ = io.ReadAll(a.Original)
					a.Original = bytes.NewReader(file)
				}
				return w.book.Take(ctx, a)
			}
			d := w.door()
			w.hears(brings(d, letterTo(to)), Held)
			got := w.taken()
			if len(got) != 1 || got[0].Rule != string(r.want) || !got[0].Writer.Who.Program() || w.times("in") != 0 {
				t.Errorf("%s: the book was told %+v", r.what, got)
				continue
			}
			w.hears(brings(d, letterTo(to)), Held) // and the same once more, which is the same line
			held := w.has()
			if len(held) != 1 || held[0].State != email.StateHeld || held[0].Size < int64(len(question)) {
				t.Errorf("%s: the book has %+v", r.what, held)
				continue
			}
			if string(file) != question || got[0].Size != int64(len(question)) {
				t.Errorf("%s: the book got the file %q of %d bytes", r.what, file, got[0].Size)
			}
			isRead := r.want != Broken && r.want != TooLong
			if says, err := w.book.Body(t.Context(), held[0].ID); err != nil || isRead && !strings.HasSuffix(says.Text, question) {
				t.Errorf("%s: the book has the text %q, %v", r.what, says.Text, err)
			}
			w.take = func(context.Context, email.Arrival) (email.Standing, error) { return email.Standing{}, errSilent }
			w.hears(brings(d, letterTo(to)), LaterBook) // a yes that nobody hears of would lose it
		}

		w := newWorld(t)
		w.isFrom(listed)
		w.word(email.WordAttack)
		w.hears(brings(w.door(), letterTo(to)), Held)

		w = newWorld(t)
		w.isFrom(listed)
		w.standing(func(s *email.Standing) {
			s.Room = email.Room{May: email.MayNo, Limit: book.LimitReceived, Until: time.Now().Add(400 * time.Hour)}
		})
		w.hears(brings(w.door(), letterTo(to)), LaterRoom)

		w = newWorld(t)
		w.look = func(a email.Arrival) (email.Standing, error) {
			if a.Writer.Who != email.WhoSystem {
				t.Errorf("before the text the book is asked for a %s", a.Writer.Who)
			}
			return email.Standing{Room: email.Room{May: email.MayNo, Limit: book.LimitReceived}}, nil
		}
		w.hears(brings(w.door(), letterTo(to)), LaterRoom)
	}
}

// TestAWordThatIsKeptAsksNobody: an email whose word the book has goes straight to it, and
// one about which the models said nothing too often is not asked about for a while.
func TestAWordThatIsKeptAsksNobody(t *testing.T) {
	t.Parallel()
	for word, want := range map[email.Word]Outcome{email.WordFine: Accepted, email.WordSpam: Stopped} {
		w := newWorld(t)
		d := w.door()
		w.learns(d, word)
		w.hears(brings(d, letterTo("maya")), want)
		if a := w.taken()[1]; w.times("in") != 1 || a.Word != word || len(a.Looks) != 0 {
			t.Errorf("the models were asked %d times, and the book was told %+v", w.times("in"), a)
		}
	}
	w := newWorld(t)
	w.standing(func(s *email.Standing) { s.Rest = time.Now().Add(-time.Second) })
	w.hears(brings(w.door(), letterTo("maya")), Accepted) // the rest is over
}

// TestWhatComesTogetherIsReadTogether: the check is told where the writer wrote before. A word that it
// gave while another email of his was let in there is about half of what he says, so the email has to be
// brought once more, and is read with both.
//
// Mutation: hand Standing.Joins on to the check or to the book no more, or leave it out of what tells one
// check under way from another.
func TestWhatComesTogetherIsReadTogether(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	w.hears(brings(d, letterTo("maya")), Accepted)
	first := w.taken()[0]
	w.message.Header.MessageID, w.message.Header.References = "2@customer.example", []string{first.MessageID}
	w.in = func(ctx context.Context, _ email.Case) (email.Word, []email.Look, error) {
		fine := []email.Look{{Entry: "strong", Word: email.WordFine}}
		if w.times("in") == 2 { // while the second is read for the first time
			other := first
			other.Original, other.Size, other.Copy = nil, 0, "Another one."
			other.MessageID, other.Refers = "3@customer.example", []string{first.MessageID}
			stands, err := w.book.Look(ctx, other)
			if err != nil {
				t.Error(err)
			}
			other.Joins = stands.Joins
			if stands, err = w.book.Take(ctx, other); err != nil || stands.State != email.StateAccepted {
				t.Errorf("the premise: the third is %q: %v", stands.State, err)
			}
		}
		return email.WordFine, fine, nil
	}
	w.hears(brings(d, letterTo("maya")), LaterWord) // no limit is used up
	w.hears(brings(d, letterTo("maya")), Accepted)
	if len(w.checked) != 3 {
		t.Fatalf("the models were asked %d times", len(w.checked))
	}
	none, one, both := w.checked[0].Joins, w.checked[1].Joins, w.checked[2].Joins
	if len(none.Emails) != 0 || len(one.Emails) != 1 || len(both.Emails) != 2 || one.Before == both.Before {
		t.Errorf("the check was told that the emails join %+v, %+v and %+v", none, one, both)
	}
}

// TestANewWriterNeverHasTheLastPlace: it is kept for somebody an agent has answered, and
// one whose word is there already needs none.
func TestANewWriterNeverHasTheLastPlace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what  string
		new   bool
		word  email.Word
		free  int
		heard Outcome
	}{
		{"new, and the last", true, "", 1, LaterPlace},
		{"new, and one is left", true, "", 2, Accepted},
		{"known, and the last", false, "", 1, Accepted},
		{"new, and its word is known", true, email.WordFine, 1, Accepted},
	} {
		w := newWorld(t)
		d := w.door()
		if c.word != "" {
			w.learns(d, c.word)
		}
		w.standing(func(s *email.Standing) { s.New = c.new })
		fillBut(d.places, tom, c.free)
		w.hears(brings(d, letterTo("maya")), c.heard)
	}
}

// TestANetworkIsKnownByWhoWritesFromIt: that is one of the company's people, or a system or a site that it
// listed. NOBODY ELSE, HOWEVER OFTEN AN AGENT HAS ANSWERED HIM: anybody can bring that about, and he would
// have what is kept from strangers. A server of theirs has to bring it, under whatever return address:
// what a signature alone proves can be a copy that somebody sends on, and so can the email of a colleague's
// who isn't seen to have sent it. Whoever is known is so at the port and at the check.
func TestANetworkIsKnownByWhoWritesFromIt(t *testing.T) {
	t.Parallel()
	const toms, another = "tom@customer.example", "bounces+17@customer.example"
	for _, c := range []struct {
		what         string
		to           string
		who          email.Who
		new, copied  bool
		returns      string
		word         email.Word
		heard        Outcome
		knowsNetwork bool
	}{
		{"a colleague", "maya", email.WhoPerson, false, false, toms, email.WordFine, Accepted, true},
		{"a colleague no agent has answered yet", "maya", email.WhoPerson, true, false, toms, email.WordFine, Accepted, true},
		{"a system", bills, email.WhoSystem, false, false, another, email.WordFine, Accepted, true},
		{"a site", signup, email.WhoSite, true, false, another, email.WordFine, Accepted, true},
		{"an outsider an agent has answered", "maya", email.WhoOutsider, false, false, toms, email.WordFine, Accepted, false},
		{"an outsider who is new", "maya", email.WhoOutsider, true, false, toms, email.WordFine, Accepted, false},
		{"a colleague whose email is stopped", "maya", email.WhoPerson, false, false, toms, email.WordAttack, Stopped, false},
		{"a system whose email is stopped", bills, email.WhoSystem, false, false, another, email.WordAttack, Held, false},
		{"a copy of a colleague's email", "maya", email.WhoPerson, false, true, toms, email.WordFine, Accepted, false},
		{"a copy of a system's email", bills, email.WhoSystem, false, true, another, email.WordFine, Accepted, false},
		{"a copy that a server of a colleague's domain sends on", "maya", email.WhoPerson, false, false, another, email.WordFine, Accepted, false},
	} {
		w := newWorld(t)
		w.word(c.word)
		w.standing(func(s *email.Standing) { s.New = c.new })
		switch c.who {
		case email.WhoPerson:
			w.person = email.Party{Who: email.WhoPerson, Address: w.proof.Writer, Seat: "tom"}
		case email.WhoSystem, email.WhoSite:
			w.isFrom(listed)
		}
		if c.copied {
			w.proof.SPF.Aligned = mailproof.No
		}
		d, v := w.door(), letterTo(c.to)
		v.from = c.returns
		w.hears(brings(d, v), c.heard)
		for where, in := range map[string]*crowd{"port": d.connections, "check": d.places} {
			if known := in.known[email.NetworkOf(tom).Near]; known != c.knowsNetwork {
				t.Errorf("%s has written, and the network is known at the %s: %v", c.what, where, known)
			}
		}
	}
}

// TestWhoTurnsEmailOffHearsNoMoreYes: an email that is under way then is not taken, and the
// word that was paid for is kept for when it is brought again.
func TestWhoTurnsEmailOffHearsNoMoreYes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	nowIs(w, nil, nil, errOff, nil)
	d := w.door()
	w.hears(brings(d, letterTo("maya")), LaterClosed)
	if has := w.has(); len(has) != 1 || has[0].State != email.StateChecked {
		t.Errorf("the book has %+v, want the word alone", has)
	}
	w.hears(brings(d, letterTo("maya")), Accepted)
	if n := w.times("in"); n != 1 {
		t.Errorf("the models were asked %d times", n)
	}
}

// TestAMessageThatIsNotWholeIsNobodys: one that broke off is not looked at, and neither is
// one that was kept before its end was there, or that nobody is to get.
func TestAMessageThatIsNotWholeIsNobodys(t *testing.T) {
	t.Parallel()
	for _, broke := range []error{io.ErrUnexpectedEOF, fmt.Errorf("the other process has gone: %w", io.EOF)} {
		w := newWorld(t)
		v := letterTo("maya")
		v.text = io.MultiReader(strings.NewReader("half a"), readerFunc(func([]byte) (int, error) { return 0, broke }))
		w.hears(brings(w.door(), v), Unfinished)
		if w.last() != "keep" {
			t.Errorf("%v was asked about half a text", w.asked)
		}
	}

	w := newWorld(t)
	talk := w.door().Talk()
	defer talk.End()
	bringNothing(t, talk, letterTo("maya"))
	w.short = true
	w.hears(talk.Message(t.Context(), smtptalk.Envelope{}, strings.NewReader(question)), LaterServer)

	w = newWorld(t)
	stray := w.door().Talk()
	defer stray.End()
	w.hears(stray.Message(t.Context(), smtptalk.Envelope{To: []mailtext.Address{address("maya@" + domain)}}, strings.NewReader(question)), LaterServer)
	if w.times("prove") != 0 {
		t.Error("a message was judged that no recipient was taken for")
	}
}

// WHAT IS CUT SHORT AT A PRIVATE ADDRESS IS IN THE LOG, by the name of the system or the site and
// once a minute for each, also where one agent has them all. SMTP refuses some texts by itself,
// which nobody there reads, and the book hears of none. The address is not in the line, and what a
// stranger breaks off leaves none.
//
// Mutation: say nothing, say it of everybody's, name the address, or count by the agent.
func TestWhatIsCutShortAtAPrivateAddressIsLogged(t *testing.T) {
	var lines strings.Builder
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &lines)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	w := newWorld(t)
	d := w.door()
	for to, names := range map[string]string{bills: `"system":"Bills","site":"","agent":"maya"`,
		signup: `"system":"","site":"` + listed + `","agent":"maya"`, "maya": ""} {
		lines.Reset()
		for range 2 {
			v := letterTo(to)
			v.text = io.MultiReader(strings.NewReader("half a"), readerFunc(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }))
			w.hears(brings(d, v), Unfinished)
		}
		said, want := lines.String(), 1
		if names == "" {
			want = 0
		}
		if strings.Count(said, `"email_cut_short"`) != want || !strings.Contains(said, names) || strings.Contains(said, to+"@") ||
			strings.Contains(said, "k7f3q9m2ab") {
			t.Errorf("of two texts to %s that broke off the log says\n%s\nwant %d line with %s", to, said, want, names)
		}
	}
}

// TestADoorNeedsAllItsParts: one that is missing shows when the engine starts, and not with
// the first email that needs it.
func TestADoorNeedsAllItsParts(t *testing.T) {
	t.Parallel()
	o := newWorld(t).door().asks
	for i := range reflect.TypeFor[Options]().NumField() {
		without := o
		field := reflect.ValueOf(&without).Elem().Field(i)
		field.SetZero()
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a door was made without %s", reflect.TypeFor[Options]().Field(i).Name)
				}
			}()
			New(without)
		}()
	}
	New(o)
}
