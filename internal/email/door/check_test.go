package door

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// takes has the models say a word after so long.
func (w *world) takes(long time.Duration, word email.Word) {
	w.in = func(ctx context.Context, _ email.Case) (email.Word, []email.Look, error) {
		select {
		case <-time.After(long): //fixedwait:simulated a model that takes its time
			return word, []email.Look{{Entry: "strong", Word: word}}, nil
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
	}
}

// answered is what a client heard, and how long after the last byte.
type answered struct {
	smtptalk.Answer
	after time.Duration
}

// comes has a client bring a message in a goroutine of its own.
//
//fixedwait:bubble
func comes(d *Door, v visit) <-chan answered {
	heard := make(chan answered, 1)
	go func() {
		start := time.Now()
		said := brings(d, v)
		heard <- answered{said, time.Since(start)}
	}()
	return heard
}

// TestACheckTheDoorLeftKeepsItsWord: a sender waits fifteen seconds for the check and is
// told to come again. The check goes on, and the next try has its word without asking.
func TestACheckTheDoorLeftKeepsItsWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.takes(40*time.Second, email.WordFine)
		d := w.door()
		first := <-comes(d, letterTo("maya"))
		w.hears(first.Answer, LaterWord)
		if first.after != 15*time.Second {
			t.Errorf("the sender waited %v", first.after)
		}
		if d.places.holds() != 1 {
			t.Errorf("the check goes on, and %d places are taken", d.places.holds())
		}
		time.Sleep(25 * time.Second)
		synctest.Wait()
		if d.places.holds() != 0 {
			t.Errorf("the check is over, and %d places are taken", d.places.holds())
		}
		if has := w.has(); len(has) != 1 || has[0].State != email.StateChecked {
			t.Fatalf("the book has %+v, want the word alone", has)
		}
		second := <-comes(d, letterTo("maya"))
		w.hears(second.Answer, Accepted)
		if second.after != 0 || w.times("in") != 1 {
			t.Errorf("the second try took %v, and the models were asked %d times", second.after, w.times("in"))
		}
	})
}

// TestASenderWhoLeftFindsTheWord: one that hangs up while the models read loses nothing of
// what they say, and nothing is taken that nobody was told of.
func TestASenderWhoLeftFindsTheWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.takes(5*time.Second, email.WordFine)
		d := w.door()
		talk := d.Talk()
		defer talk.End()
		bringNothing(t, talk, letterTo("maya"))
		ctx, leave := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, leave)
		w.hears(talk.Message(ctx, smtptalk.Envelope{}, strings.NewReader(question)), Unfinished)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if has := w.has(); len(has) != 1 || has[0].State != email.StateChecked {
			t.Fatalf("the book has %+v, want the word alone", has)
		}
		w.hears(brings(d, letterTo("maya")), Accepted)
		if w.times("in") != 1 {
			t.Errorf("the models were asked %d times", w.times("in"))
		}
	})
}

// TestNothingIsTakenForASenderWhoLeft: one that goes between the word and the book hears no
// yes, so the email is not taken. It is when it is brought again.
func TestNothingIsTakenForASenderWhoLeft(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	talk := d.Talk()
	defer talk.End()
	bringNothing(t, talk, letterTo("maya"))
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	w.now = func() error { leave(); return nil } // asked for the last time, behind the word
	w.hears(talk.Message(ctx, smtptalk.Envelope{}, strings.NewReader(question)), Unfinished)
	if has := w.has(); len(has) != 1 || has[0].State != email.StateChecked {
		t.Fatalf("the book has %+v, want the word alone", has)
	}
	w.hears(brings(d, letterTo("maya")), Accepted)
}

// TestCopiesAtOnceAskOnce: talks that bring the same email at one moment share one check,
// for as long as one of them waits, and another email has a check of its own.
func TestCopiesAtOnceAskOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.takes(12*time.Second, email.WordFine)
		d := w.door()
		first := comes(d, letterTo("maya"))
		time.Sleep(4 * time.Second)
		second := comes(d, letterTo("ben"))
		a, b := <-first, <-second
		w.hears(a.Answer, Accepted)
		w.hears(b.Answer, Accepted)
		if w.times("in") != 1 || a.after != 12*time.Second || b.after != 8*time.Second {
			t.Errorf("the models were asked %d times, and the answers came after %v and %v", w.times("in"), a.after, b.after)
		}
		if has := w.has(); len(has) != 2 {
			t.Errorf("the book has %+v, want one for each agent", has)
		}
		synctest.Wait() // the check answers before it gives its place back
		if d.places.holds() != 0 || d.checks.underWay() != 0 {
			t.Errorf("all is over, and %d places and %d checks are left", d.places.holds(), d.checks.underWay())
		}
		w.message.Text += " And plan C?"
		w.hears((<-comes(d, letterTo("maya"))).Answer, Accepted)
		if w.times("in") != 2 {
			t.Errorf("another text was asked about %d times", w.times("in")-1)
		}
	})
}

// TestAConversationIsReadOneEmailAtATime: two emails of one conversation that come together are let
// in one after the other, and the second is read with the first, so each costs one check. Another
// conversation of his waits for nothing, and somebody else holds none up by naming it.
func TestAConversationIsReadOneEmailAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.takes(4*time.Second, email.WordFine)
		d := w.door()
		const first = "first@customer.example"
		network := byte(0)
		mail := func(id string, refers ...string) <-chan answered {
			v := letterTo("maya")
			network++
			v.client, v.text = netip.AddrFrom4([4]byte{94, 1, network, 1}), strings.NewReader(id)
			w.message.Header.MessageID, w.message.Header.References = id, refers
			heard := comes(d, v)
			synctest.Wait()
			return heard
		}
		his := []<-chan answered{mail(first), mail("answer@customer.example", first), mail("other@customer.example")}
		w.proof.Writer = address("eve@customer.example")
		for i, heard := range append(his, mail("eve@customer.example", first)) {
			want := 4 * time.Second
			if i == 1 {
				want = 8 * time.Second // and the last to be read
			}
			if a := <-heard; a.Code != yes || a.after != want {
				t.Errorf("number %d hears %d %s after %v, want a yes after %v", i, a.Code, a.Text, a.after, want)
			}
		}
		if len(w.checked) != 4 || len(w.checked[3].Joins.Emails) != 1 {
			t.Errorf("the models were asked %d times, or read the answer without the email that it answers", len(w.checked))
		}
		synctest.Wait()
		if d.places.holds() != 0 || len(d.places.turns) != 0 {
			t.Errorf("all is over, and %d places and %d turns are left", d.places.holds(), len(d.places.turns))
		}
	})
}

// TestATurnLastsAsLongAsItsCheck: whoever comes while a slow model still reads the one before it
// hears "later" each time, which costs him nothing. Once that word is there both are let in, and each
// was asked about once.
func TestATurnLastsAsLongAsItsCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.takes(80*time.Second, email.WordFine)
		d := w.door()
		brings := func(id string, refers ...string) answered {
			v := letterTo("maya")
			v.text = strings.NewReader(id)
			w.message.Header.MessageID, w.message.Header.References = id, refers
			return <-comes(d, v)
		}
		const first, second = "1@customer.example", "2@customer.example"
		w.hears(brings(first).Answer, LaterWord)
		for range 3 {
			a := brings(second, first)
			if w.hears(a.Answer, LaterWord); a.after != 20*time.Second || w.times("in") != 1 {
				t.Errorf("the second hears it after %v, and the models were asked %d times", a.after, w.times("in"))
			}
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		w.takes(4*time.Second, email.WordFine)
		w.hears(brings(first).Answer, Accepted)
		w.hears(brings(second, first).Answer, Accepted)
		if len(w.checked) != 2 || len(w.checked[1].Joins.Emails) != 1 {
			t.Errorf("two emails cost %d checks", len(w.checked))
		}
	})
}

// TestOneThatLeftTakesNoWordFromAnother: the first of two who wait goes, and the other
// still hears.
func TestOneThatLeftTakesNoWordFromAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.takes(20*time.Second, email.WordFine)
		d := w.door()
		first := comes(d, letterTo("maya"))
		time.Sleep(10 * time.Second)
		second := comes(d, letterTo("maya"))
		a, b := <-first, <-second
		if a.Code != 451 || a.after != 15*time.Second || b.Code != yes || b.after != 10*time.Second {
			t.Errorf("they heard %d after %v, and %d after %v", a.Code, a.after, b.Code, b.after)
		}
		if has := w.has(); len(has) != 1 || w.times("in") != 1 {
			t.Errorf("the book has %+v, and the models were asked %d times", has, w.times("in"))
		}
	})
}

// TestTheClockRunsFromTheLastByte: how long a text takes to come counts for nothing. From
// its end the door has twenty-five seconds, whichever question gets no answer.
func TestTheClockRunsFromTheLastByte(t *testing.T) {
	hangs := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	takes := func(long time.Duration) func(context.Context) error {
		return func(context.Context) error {
			time.Sleep(long) //fixedwait:simulated a process that takes its time
			return nil
		}
	}
	takeHangs := func(ctx context.Context, _ email.Arrival) (email.Standing, error) {
		return email.Standing{State: email.StateAccepted}, hangs(ctx)
	}
	for _, c := range []struct {
		what  string
		hangs func(*world, *Door)
		want  Outcome
		after time.Duration
	}{
		{"the disk that keeps it", func(w *world, _ *Door) { w.keep = hangs }, LaterServer, 20 * time.Second},
		{"the process that proves", func(w *world, _ *Door) { w.prove = hangs }, LaterServer, 20 * time.Second},
		{"the process that reads", func(w *world, _ *Door) { w.read = hangs }, LaterServer, 20 * time.Second},
		{"the same behind a slow disk", func(w *world, _ *Door) { w.keep, w.read = takes(9*time.Second), hangs }, LaterServer, 20 * time.Second},
		{"a model", func(w *world, _ *Door) { w.takes(time.Hour, email.WordFine) }, LaterWord, 15 * time.Second},
		{"a model behind a slow DNS server", func(w *world, _ *Door) {
			w.prove = takes(9 * time.Second)
			w.takes(time.Hour, email.WordFine)
		}, LaterWord, 20 * time.Second},
		{"the book", func(w *world, _ *Door) { w.take = takeHangs }, LaterBook, 25 * time.Second},
		{"the book, late", func(w *world, d *Door) {
			w.learns(d, email.WordFine)
			w.prove, w.take = takes(19*time.Second), takeHangs
		}, LaterBook, 25 * time.Second},
		{"the book, which is to have a line", func(w *world, _ *Door) {
			w.prove, w.message.Header.ListID, w.take = takes(19*time.Second), "news", takeHangs
		}, Bulk, 24 * time.Second},
	} {
		t.Run(c.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				d, v := w.door(), letterTo("maya")
				c.hangs(w, d)
				const slow = 10 * time.Minute
				text := v.text
				v.text = readerFunc(func(into []byte) (int, error) {
					if text != nil {
						time.Sleep(slow)
						count, err := text.Read(into)
						text = nil
						return count, err
					}
					return 0, io.EOF
				})
				heard := <-comes(d, v)
				w.hears(heard.Answer, c.want)
				if heard.after != slow+c.after {
					t.Errorf("the client heard %v after the last byte, want %v", heard.after-slow, c.after)
				}
			})
		})
	}
}

// TestNobodyWaitsLongBeforeTheText: a part of the engine that hangs there keeps a client, and
// with him a connection, for five seconds and not until the talk is over.
func TestNobodyWaitsLongBeforeTheText(t *testing.T) {
	honest := newWorld(t)
	honest.hears(brings(honest.door(), letterTo("maya")), Accepted)
	before := honest.asked[:slices.Index(honest.asked, "keep")]
	for i, question := range before {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t)
			w.at, w.trouble = i+1, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
			heard := <-comes(w.door(), letterTo("maya"))
			if heard.Code < 400 || heard.Code >= 500 || heard.after != 5*time.Second {
				t.Errorf("without an answer to question %d, %s, the client hears %d after %v", i+1, question, heard.Code, heard.after)
			}
		})
	}
}

// TestACheckKeepsItsPlaceUntilItEnds: also when nobody waits for its word any more, and whatever that is.
func TestACheckKeepsItsPlaceUntilItEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.takes(90*time.Second, "")
		d := w.door()
		w.hears((<-comes(d, letterTo("maya"))).Answer, LaterWord)
		time.Sleep((90 - 15 - 1) * time.Second)
		if d.places.holds() != 1 {
			t.Errorf("a second before its end %d places are taken", d.places.holds())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if d.places.holds() != 0 || d.checks.underWay() != 0 {
			t.Errorf("behind its end there are %d places and %d checks", d.places.holds(), d.checks.underWay())
		}
	})
}

// TestAModelThatSaidNothingIsCounted: the book learns that the models were asked in vain,
// once for a check however many waited for it, and lets the email rest after the third. So
// it is where that came as an error. One that broke off lets it rest too, for a while, and
// one that nobody could ask doesn't.
func TestAModelThatSaidNothingIsCounted(t *testing.T) {
	for _, c := range []struct {
		what  string
		looks []email.Look
		err   error
		asked int // of three times and then twice at once
	}{
		{"no word", []email.Look{{Entry: "strong"}}, nil, 3},
		{"no word, and an error", []email.Look{{Entry: "strong"}}, errSilent, 3},
		{"it broke off", []email.Look{{Entry: "strong", Broke: true}}, errSilent, 4},
		{"nobody could be asked", nil, errSilent, 5},
	} {
		t.Run(c.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.in = func(context.Context, email.Case) (email.Word, []email.Look, error) {
					time.Sleep(time.Second)
					return "", c.looks, c.err
				}
				d := w.door()
				for try := range 3 {
					first, second := comes(d, letterTo("maya")), comes(d, letterTo("maya"))
					w.hears((<-first).Answer, LaterWord)
					w.hears((<-second).Answer, LaterWord)
					synctest.Wait()
					if n := w.times("in"); n != try+1 {
						t.Fatalf("after %d checks the models were asked %d times", try+1, n)
					}
					time.Sleep(time.Minute << try) // as a server does that waits twice as long each time
				}
				for range 2 {
					w.hears((<-comes(d, letterTo("maya"))).Answer, LaterWord)
					synctest.Wait()
				}
				if n := w.times("in"); n != c.asked {
					t.Errorf("with two more at once the models were asked %d times, want %d", n, c.asked)
				}
				time.Sleep(7 * time.Hour)
				w.in = nil
				w.hears((<-comes(d, letterTo("maya"))).Answer, Accepted)
			})
		})
	}
}

// TestSlowTextsTakeNoPlace: twenty clients who send a byte now and then keep nobody out who
// has sent all of his.
func TestSlowTextsTakeNoPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		release := make(chan struct{})
		var slow []<-chan answered
		for i := range byte(20) {
			v := letterTo("maya")
			v.client = netip.AddrFrom4([4]byte{94, 1, i, 1})
			v.text = readerFunc(func([]byte) (int, error) { <-release; return 0, io.EOF })
			slow = append(slow, comes(d, v))
		}
		synctest.Wait()
		w.hears(brings(d, letterTo("maya")), Accepted)
		close(release)
		for _, heard := range slow {
			<-heard
		}
	})
}

// TestTwelveAreCheckedAtOnce, two of them from one network, and eight at most from addresses that
// nobody known has written from. The next hears "later", and so does whoever would send a text
// now. An address is known once somebody has written from there who is no stranger.
func TestTwelveAreCheckedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.person = email.Party{Who: email.WhoPerson, Address: w.proof.Writer, Seat: "tom"} // who may write many a day
		d := w.door()
		// Each has a text of its own, or they would share a check, and is of no conversation, or they
		// would wait for each other.
		w.message.Header.MessageID = ""
		from := func(network, text byte) visit {
			v := letterTo("maya")
			v.client, v.text = netip.AddrFrom4([4]byte{94, 1, network, 1}), strings.NewReader(fmt.Sprint("text ", text))
			return v
		}
		for network := range byte(3) {
			w.hears(brings(d, from(4+network, 100+network)), Accepted) // so they are known
		}
		w.takes(10*time.Second, email.WordFine)
		var waiting []<-chan answered
		for i := range byte(12) {
			if i == 8 {
				w.hears(brings(d, from(200, 200)), LaterPlace) // a ninth stranger
			}
			waiting = append(waiting, comes(d, from(i/2, i)))
			synctest.Wait()
			if i%2 == 1 {
				w.hears(brings(d, from(i/2, 200)), LaterPlace) // a third of its network
			}
		}
		if w.times("keep") != 3+12 || w.times("in") != 3+12 {
			t.Errorf("%d texts were taken and %d checked", w.times("keep")-3, w.times("in")-3)
		}
		w.hears(brings(d, from(6, 200)), LaterPlace)
		for _, heard := range waiting {
			w.hears((<-heard).Answer, Accepted)
		}
		w.hears(brings(d, from(200, 200)), Accepted)
	})
}

// slowDNS is a mail server that has to ask a DNS server which never answers about all who come
// from 94.1.0.0/16, for as long as it waits for one.
type slowDNS struct{ *world }

func (s slowDNS) Prove(ctx context.Context, e mailproof.Envelope, file *os.File) (mailproof.Result, error) {
	if !netip.MustParsePrefix("94.1.0.0/16").Contains(e.Client) {
		return s.world.Prove(ctx, e, file)
	}
	time.Sleep(10 * time.Second) //fixedwait:simulated the ten seconds that a proof waits for the DNS
	return proofs("eve@evil.example", mailproof.Unknown, mailproof.Unknown, mailproof.ReasonNoAnswer), nil
}

// TestASilentDNSServerKeepsNobodyOut: six networks bring one email after the other whose DNS
// server never answers, which costs them nothing in the book. They get in the way of others who
// are strangers too now and then, and never in the way of an address that is known.
func TestASilentDNSServerKeepsNobodyOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		d.asks.Mail = slowDNS{w}
		ctx, stop := context.WithCancel(t.Context())
		var attack sync.WaitGroup
		for i := range byte(18) { // three connections of each
			attack.Go(func() {
				for n := 0; ctx.Err() == nil; n++ {
					v := letterTo("maya")
					v.client, v.text = netip.AddrFrom4([4]byte{94, 1, i % 6, i}), strings.NewReader(fmt.Sprint(i, n))
					talk := d.Talk()
					bring(ctx, talk, v)
					talk.End()
					time.Sleep(6 * time.Second) // so that the pace of connections lets it
				}
			})
		}
		known, stranger := email.NetworkOf(tom), email.NetworkOf(netip.MustParseAddr("93.184.200.1"))
		d.places.know(known)
		rooms := map[email.Network]int{}
		const tries = 600
		for range tries {
			time.Sleep(3 * time.Second)
			for _, n := range []email.Network{known, stranger} {
				if d.places.room(n) {
					rooms[n]++
				}
			}
		}
		stop()
		attack.Wait()
		if rooms[known] != tries || rooms[stranger] < tries*3/4 {
			t.Errorf("of %d tries the known address had room at %d, and a stranger at %d", tries, rooms[known], rooms[stranger])
		}
	})
}

// TestASlowModelCostsNobodyHisPlace: a network pays for places that its emails held for nothing,
// and not for those that wait for a model, however slow that is.
func TestASlowModelCostsNobodyHisPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.person = email.Party{Who: email.WhoPerson, Address: w.proof.Writer, Seat: "tom"} // who may write many a day
		w.takes(14*time.Second, email.WordFine)
		d := w.door()
		for i := range 20 {
			v := letterTo("maya")
			v.text = strings.NewReader(fmt.Sprint("text ", i))
			w.hears((<-comes(d, v)).Answer, Accepted)
		}
	})
}

// TestCloseEndsTheChecks, and returns once they have ended: whoever waits hears "later", and
// the book is told nothing of the models. Behind it nobody hears a yes, a no or that a check
// will do, whatever he brings, on a new connection or on one that stands.
func TestCloseEndsTheChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.in = func(ctx context.Context, _ email.Case) (email.Word, []email.Look, error) {
			<-ctx.Done()
			time.Sleep(time.Second)
			return "", []email.Look{{Entry: "strong"}}, ctx.Err()
		}
		d := w.door()
		<-comes(d, letterTo("maya")) // whose check goes on without it
		w.message.Text += " And plan C?"
		waits := comes(d, letterTo("maya"))
		time.Sleep(time.Second)
		start := time.Now()
		d.Close()
		if took := time.Since(start); took != time.Second {
			t.Errorf("the checks ended after a second, and Close after %v", took)
		}
		w.hears((<-waits).Answer, LaterWord)
		if has := w.has(); len(has) != 0 || d.places.holds() != 0 {
			t.Errorf("the book has %+v, and %d places are taken", has, d.places.holds())
		}
		d.Close()
	})

	w := newWorld(t)
	d := w.door()
	stands := d.Talk()
	defer stands.End()
	w.hears(bring(t.Context(), stands, letterTo("maya")), Accepted)
	d.Close()
	before := len(w.has())
	for _, to := range []string{"maya", "r1", "nobody"} { // one that the book has, one that no check reads, and one that is a no
		w.hears(brings(d, letterTo(to)), Closed)
		w.hears(bringNext(t.Context(), stands, letterTo(to)), LaterClosed)
	}
	if n := len(w.has()); n != before {
		t.Errorf("the closed door put %d more into the book", n-before)
	}
}

// TestADoorThatClosesHalfwaySaysNoYes: an email whose word is there when the door is closed is
// not taken, and the word stays for when it is brought again.
func TestADoorThatClosesHalfwaySaysNoYes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	w.learns(d, email.WordFine)
	w.prove = func(context.Context) error { d.Close(); return nil }
	w.hears(brings(d, letterTo("maya")), LaterClosed)
	if has := w.has(); len(has) != 1 || has[0].State != email.StateChecked {
		t.Errorf("the book has %+v, want the word alone", has)
	}
}

// TestAPanicEndsItsTalkAlone has each question of an honest email panic in turn. The client
// hears "later", all that the talk held is given back, and the next email gets through.
func TestAPanicEndsItsTalkAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		honest := newWorld(t)
		honest.hears(brings(honest.door(), letterTo("maya")), Accepted)
		for i, question := range honest.asked {
			w := newWorld(t)
			w.at, w.trouble = i+1, func(context.Context) error { panic("tom@customer.example wrote this") }
			d := w.door()
			said := brings(d, letterTo("maya"))
			if question == "in" { // which is not the talk's own
				w.hears(said, LaterWord)
			} else {
				w.hears(said, LaterFault)
			}
			synctest.Wait()
			if d.connections.holds() != 0 || d.places.holds() != 0 || d.checks.underWay() != 0 {
				t.Errorf("after a panic in question %d, %s, there are %d connections, %d places and %d checks",
					i+1, question, d.connections.holds(), d.places.holds(), d.checks.underWay())
			}
			w.hears(brings(d, letterTo("maya")), Accepted)
		}
	})
}

// TestAPanicInACheckTheDoorLeft ends neither the engine nor the place it had: also one that
// comes when the word is put into the book.
func TestAPanicInACheckTheDoorLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, where := range []string{"the models", "the book"} {
			w := newWorld(t)
			w.in = func(context.Context, email.Case) (email.Word, []email.Look, error) {
				time.Sleep(20 * time.Second)
				if where == "the models" {
					panic("tom@customer.example wrote this")
				}
				return email.WordFine, nil, nil
			}
			if where == "the book" {
				w.take = func(context.Context, email.Arrival) (email.Standing, error) { panic("tom@customer.example wrote this") }
			}
			d := w.door()
			w.hears((<-comes(d, letterTo("maya"))).Answer, LaterWord)
			time.Sleep(time.Minute)
			synctest.Wait()
			if d.places.holds() != 0 || d.checks.underWay() != 0 {
				t.Errorf("after a panic in %s there are %d places and %d checks", where, d.places.holds(), d.checks.underWay())
			}
			w.in, w.take = nil, nil
			w.hears(brings(d, letterTo("maya")), Accepted)
		}
	})
}

// TestACountThatPanicsEndsNothing: it is called again for the panic itself.
func TestACountThatPanicsEndsNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.door()
	d.asks.Count = func(Outcome) { panic(errors.New("no such counter")) }
	if said := brings(d, letterTo("maya")); said.Code != 421 {
		t.Errorf("the client hears %d", said.Code)
	}
}
