package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// reads is what the alarms of a server read of its emails, and what they come to, once all there
// is to do now is done.
func (s *mailLoop) reads() (r statelog.Reading, detail string) {
	s.Helper()
	synctest.Wait()
	s.e.emailReading(&r)
	for _, a := range statelog.Evaluate(r) {
		if a.Kind != statelog.KindEmailNotSent {
			s.Errorf("what waits for a mail server raises %s", a.Kind)
		}
		detail = a.Detail
	}
	return r, detail
}

// waiting is the gauge of each step that has one.
func (s *mailLoop) waiting() map[string]float64 {
	synctest.Wait()
	all := map[string]float64{}
	for _, m := range s.seen.Read() {
		if m.Name == metrics.EmailWaiting {
			all[m.Attrs["step"]] = m.Value
		}
	}
	return all
}

// AN OPERATOR HEARS WHAT HOLDS EMAIL UP, in words that say what to do: at once where a server
// sends nothing since its address changed, and after half an hour where a step could not be
// taken. What nobody could have taken is not late: the email of a paused agent, one behind
// another to the same domain, and whatever waited while email was off.
//
// Mutation: count from when an email was due, count what the lane leaves out, keep what waited
// over a stop, or say that a server whose door is shut holds back its emails.
func TestAnOperatorHearsWhatHoldsEmailUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		s := w.servers[0]
		nothing := func(when string) {
			t.Helper()
			if r, detail := s.reads(); r.EmailLateFor > emailEvery || detail != "" {
				t.Errorf("%s: %d emails wait for %q for %s: %s", when, r.EmailLateCount, r.EmailLateStep, r.EmailLateFor, detail)
			}
		}
		w.toDana("client-1.example")
		w.sleeps(time.Hour)
		nothing("where all goes well")
		if got := s.waiting(); len(got) != 3 || got["agents"]+got["checks"]+got["deliveries"] != 0 {
			t.Errorf("where all goes well the gauge says %v, want none for each of three steps", got)
		}

		w.judge.goes(errors.New("signed out"))
		w.toDana("client-1.example")
		w.toDana("client-2.example")
		w.sleeps(29 * time.Minute)
		if _, detail := s.reads(); detail != "" {
			t.Errorf("after less than half an hour: %s", detail)
		}
		w.sleeps(3 * time.Minute)
		if _, detail := s.reads(); !strings.HasPrefix(detail, "2 email(s) of the company wait for the check that lets them leave, the first of them for 31m") ||
			!strings.Contains(detail, "big") {
			t.Errorf("after half an hour without a model: %q", detail)
		}
		if got := s.waiting(); got["checks"] != 2 || got["deliveries"] != 0 {
			t.Errorf("while two emails wait for their check the gauge says %v", got)
		}
		w.judge.goes(nil)
		w.sleeps(2 * emailEvery)
		nothing("once the model can be asked again")

		hangs := make(chan struct{})
		w.outside.before["client-1.example"] = hangs
		w.toDana("client-1.example")
		w.toDana("client-1.example")
		seat, err := s.e.seatID("maya")
		if err != nil {
			t.Fatal(err)
		}
		pauses := func(all map[uuid.UUID]coord.SeatPause) {
			s.e.pauses.mu.Lock()
			defer s.e.pauses.mu.Unlock()
			s.e.pauses.pauses = all
		}
		pauses(map[uuid.UUID]coord.SeatPause{seat: {}})
		s.takes(email.WhoPerson, "maya")
		w.sleeps(emailTryTime - time.Minute)
		nothing("behind a slow receiver, and for a paused agent")
		close(hangs)

		stop := stopEmailOf(t, w.fleet)
		w.toDana("client-3.example")
		w.sleeps(5 * time.Hour)
		nothing("while email is off")
		if got := s.waiting(); len(got) != 0 {
			t.Errorf("while email is off the gauge says %v, want nothing", got)
		}
		w.address.says(coord.MailNo)
		if r, _ := s.reads(); r.EmailHeldBack != "" {
			t.Errorf("a server without email holds back its emails: %q", r.EmailHeldBack)
		}
		liftEmailStop(t, w.fleet, stop)
		pauses(nil)
		w.sleeps(emailEvery)
		if r, detail := s.reads(); r.EmailLateFor > emailEvery || !strings.HasPrefix(detail, "this mail server sends none of the agents' emails. as told") {
			t.Errorf("with a changed address, after five hours without email: late by %s, and %q", r.EmailLateFor, detail)
		}
	})
}

// EACH TRY IS COUNTED BY WHAT CAME OF IT, so that a company sees at once whether its emails
// arrive.
//
// Mutation: count every try as one that arrived, or none that broke off.
func TestEachTryIsCountedByWhatCameOfIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		for i, said := range []smtptalk.Result{saidYes, saidNoSuch, saidLater, saidNothing} {
			w.outside.answers(always(said))
			w.toDana(fmt.Sprintf("client-%d.example", i+1))
			synctest.Wait()
		}
		w.outside.unfit = "client-5.example"
		w.toDana("client-5.example")
		w.outside.before["client-6.example"] = make(chan struct{})
		w.toDana("client-6.example")
		synctest.Wait()
		stopEmailOf(t, w.fleet)
		got := map[string]uint64{}
		for _, m := range w.servers[0].seen.Read() {
			if m.Name == metrics.EmailTries {
				got[m.Attrs["outcome"]] = m.Total
			}
		}
		for _, outcome := range []string{"delivered", "refused", "later", "unsure", "unfit", "broke_off"} {
			if got[outcome] != 1 {
				t.Errorf("%d tries are counted as %s, want 1 of each: %v", got[outcome], outcome, got)
			}
		}
	})
}

// THE CHECK IS TOLD WHAT AN EMAIL ANSWERS: every word that the other side wrote in the thread,
// the newest first, and none of the agent's own, or a number that the agent made up would be
// borne out by its earlier email. The subject of an answer is theirs, and not said to be the
// agent's.
//
// Mutation: read one page of a long thread, take our own emails for theirs, or hand on the
// subject of an answer.
func TestTheCheckIsToldWhatAnEmailAnswers(t *testing.T) {
	t.Parallel()
	b := newSharedBook()
	from, err := mailtext.ParseAddress("tom@client.example")
	if err != nil {
		t.Fatal(err)
	}
	const emails = 70 // more than the book shows at once
	var ids []string
	var last email.Message
	want := ""
	for i := range emails {
		text := fmt.Sprintf("Question %d.", i+1)
		got, err := b.Take(t.Context(), email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoPerson, Seat: "dana", Address: from}, Copy: text},
			With: "prompt 1", SPF: true, Kind: email.KindMail, MessageID: fmt.Sprintf("%d@client.example", i), Refers: slices.Clone(ids),
			To: []email.Target{{Agent: "maya"}}, Original: strings.NewReader(text), Size: int64(len(text)),
			Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}})
		if err != nil || got.State != email.StateAccepted {
			t.Fatalf("email %d is %q for %q: %v", i, got.State, got.Reason, err)
		}
		ids, want = append(ids, fmt.Sprintf("%d@client.example", i)), text+"\n\n"+want
		found, _, err := b.List(t.Context(), email.Filter{ID: got.ID})
		if err != nil || len(found) != 1 {
			t.Fatal(err)
		}
		last = found[0]
	}
	write := func(d email.Draft) email.Message {
		t.Helper()
		d.ID, d.Agent = uuid.Must(uuid.NewV7()), "maya"
		got, err := b.Write(t.Context(), d)
		if err != nil || got.State != email.StateChecking {
			t.Fatalf("an email is %q for %q: %v", got.State, got.Reason, err)
		}
		found, _, err := b.List(t.Context(), email.Filter{ID: got.ID})
		if err != nil || len(found) != 1 {
			t.Fatal(err)
		}
		return found[0]
	}
	answer := write(email.Draft{Thread: last.Thread, Answers: last.ID, Body: finishedEmail("Answer 1.")})
	l, err := new(Engine).letterOf(t.Context(), b, answer)
	if err != nil {
		t.Fatal(err)
	}
	if l.Theirs != want || l.Subject != "" || l.Body.Text != "Answer 1." || l.Body.Order != "Answer them." || l.To.Address != from {
		t.Errorf("the check of an answer to %d emails is told of %q, with the subject %q, to %s: %d bytes of theirs, want %d",
			emails, l.Body.Text, l.Subject, l.To.Address, len(l.Theirs), len(want))
	}
	l, err = new(Engine).letterOf(t.Context(), b, write(email.Draft{Subject: "Plan B", To: email.Party{Who: email.WhoPerson, Seat: "dana", Address: from},
		Body: finishedEmail("Answer 2.")}))
	if err != nil || l.Subject != "Plan B" || l.Theirs != "" {
		t.Errorf("the check of an email that answers nobody has the subject %q and %q of theirs: %v", l.Subject, l.Theirs, err)
	}
}

// oneServer is a DNS in which every domain has one mail server, and every name one address.
type oneServer struct{}

func (oneServer) LookupTXT(context.Context, string) ([]string, error)  { return nil, nil }
func (oneServer) LookupAddr(context.Context, string) ([]string, error) { return nil, nil }
func (oneServer) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	return []*net.MX{{Host: "mx." + name, Pref: 10}}, nil
}
func (oneServer) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

// speaks talks with a mail server in the test's own process.
type speaks struct{}

func (speaks) Deliver(ctx context.Context, c *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
	return smtptalk.Deliver(ctx, c, d)
}

// receiver is a mail server on the loopback that takes every email, and what it was told and
// given in each talk.
func receiver(t *testing.T) (dial func(context.Context, string) (net.Conn, error), talks func() []string) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	all, over := make(chan string, 8), make(chan struct{})
	go func() {
		defer close(over)
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			all <- takesOneEmail(c)
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-over })
	return func(ctx context.Context, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp4", listener.Addr().String())
		}, func() (got []string) {
			for len(all) > 0 {
				got = append(got, <-all)
			}
			return got
		}
}

// takesOneEmail is one talk in which an email is taken, as the other side wrote it.
func takesOneEmail(c net.Conn) string {
	in, whole := bufio.NewReader(c), ""
	say := func(line string) { _, _ = io.WriteString(c, line+"\r\n") }
	say("220 mx.client.example")
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return whole
		}
		whole += line
		switch verb, _, _ := strings.Cut(strings.TrimSpace(line), " "); verb {
		case "DATA":
			say("354 go on")
			for line != ".\r\n" {
				if line, err = in.ReadString('\n'); err != nil {
					return whole
				}
				whole += line
			}
			say("250 taken")
		case "QUIT":
			say("221 bye")
			return whole
		default:
			say("250 ok")
		}
	}
}

// WHAT ARRIVES IS WHAT WAS CHECKED, to the byte, with a signature of the company's domain on top.
// The real way there is walked here, with a real mail server at its end: the check, the claim,
// the last question before the last bytes, and the answer.
//
// Mutation: compose the email anew, leave out the signature, or send without asking the book.
func TestWhatArrivesIsWhatWasChecked(t *testing.T) {
	t.Parallel()
	r := newCheckRig(t, twoAgentsDoc, map[string]llm.Provider{"big": plays(submits("send")), "other": plays()})
	dial, talks := receiver(t)
	b := newSharedBook()
	road := &mailout.Road{Names: oneServer{}, Carrier: speaks{}, Dial: dial}
	r.e.email.signing.key = signingKey()
	to, err := mailtext.ParseAddress("dana@client.example")
	if err != nil {
		t.Fatal(err)
	}
	d := email.Draft{ID: uuid.Must(uuid.NewV7()), Agent: "maya", Subject: "Plan B", To: email.Party{Who: email.WhoPerson, Seat: "dana", Address: to},
		Body: finishedEmail("Answer 1.")}
	if _, err := b.Write(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, want := range []email.State{email.StateWaiting, email.StateDelivered} {
		m, _, err := b.List(t.Context(), email.Filter{ID: d.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.e.takeEmail(t.Context(), t.Context(), b, road, m[0]); err != nil {
			t.Fatalf("a step of an email that is %q: %v", m[0].State, err)
		}
		if m, _, _ = b.List(t.Context(), email.Filter{ID: d.ID}); m[0].State != want {
			t.Fatalf("the email is %q for %q, want %q", m[0].State, m[0].Reason, want)
		}
		if want == email.StateWaiting {
			continue
		}
		got := talks()
		if len(got) != 1 {
			t.Fatalf("the other side was spoken to %d times", len(got))
		}
		head, text, _ := strings.Cut(got[0], "DATA\r\n")
		signature, message, _ := strings.Cut(text, "From: ")
		if message = "From: " + strings.TrimSuffix(message, ".\r\n"); message != string(d.Body.Bytes) {
			t.Errorf("what arrived is not what was checked:\n%q\n%q", message, d.Body.Bytes)
		}
		if !strings.HasPrefix(signature, "DKIM-Signature: ") || !strings.Contains(signature, "d=agents.example.com;") {
			t.Errorf("what arrived is signed with %q", signature)
		}
		for _, line := range []string{"EHLO mx.agents.example.com\r\n", "MAIL FROM:<" + m[0].Return.String() + ">", "RCPT TO:<dana@client.example>"} {
			if !strings.Contains(head, line) {
				t.Errorf("the other side was not told %q: %q", line, head)
			}
		}
	}
}
