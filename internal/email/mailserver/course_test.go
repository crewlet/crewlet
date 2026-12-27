package mailserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// newCourse is one that nobody has asked anything yet.
func newCourse() *course {
	return &course{envelope: smtptalk.Envelope{Client: netip.MustParseAddr(client)}}
}

// said is a step of a course: a question, and what the door says to it. Without a question it
// is an answer alone, and without an answer the question still waits for it.
type said struct {
	talking
	code int
	end  bool
}

const waits = -1

// goes has a course go through steps, and is what stands against the last one.
func (c *course) goes(steps ...said) (e smtptalk.Envelope, err error) {
	for _, s := range steps {
		if e, err = c.asks(s.talking); err != nil {
			return e, err
		}
		if s.code != waits && s.What != notWaiting {
			c.hears(smtptalk.Answer{Code: s.code, End: s.end})
		}
	}
	return e, nil
}

// THE ENGINE KNOWS WHAT A TALK CAN ASK NEXT, and anything else is a lie of somebody who got into
// its process. Each limit of a talk holds here too: nobody else holds the process to it.
func TestWhatNoTalkAsks(t *testing.T) {
	at := func(text string) mailtext.Address { return address(t, text) }
	connects := said{talking{What: askedConnect}, 250, false}
	mails := said{talking{What: askedMail, Helo: "out.example.com", Address: at("ada@example.com")}, 250, false}
	secret := said{talking{What: askedMail, Helo: "out.example.com", Encryption: "TLS 1.3 TLS_AES_128_GCM_SHA256"}, 250, false}
	ann := said{talking{What: askedRcpt, Address: at("ann@example.org")}, 250, false}
	bob := said{talking{What: askedRcpt, Address: at("bob@example.org")}, 250, false}
	message := said{talking{What: askedMessage}, 250, false}
	unheard := said{talking{What: askedUnheard}, 0, false}
	gone := said{talking{What: notWaiting}, 0, false}
	with := func(s said, code int) said { s.code = code; return s }
	last := func(s said) said { s.end = true; return s }
	and := func(s said, change func(*talking)) said { change(&s.talking); return s }
	many := func(n int, of ...said) []said { return slices.Repeat(of, n) }
	each := func(n int) (all []said) {
		for i := range n {
			all = append(all, with(and(ann, func(q *talking) { q.Address = at(fmt.Sprintf("a%d@example.org", i)) }), 550))
		}
		return all
	}
	mail := []said{connects, mails, ann, message}

	for name, steps := range map[string][]said{
		"one email": mail, "two": append(slices.Clone(mail), mails, bob, message), "one that nobody heard of": append(slices.Clone(mail), unheard),
		"one given up before its recipients": {connects, mails, mails, ann, message}, "one given up behind them": {connects, mails, ann, bob, mails, ann, message},
		"another recipient behind a no":   {connects, mails, with(ann, 550), bob, message},
		"the same one behind a no":        {connects, mails, with(ann, 451), ann, message},
		"another return address, by a no": {connects, with(mails, 550), mails},
		"nobody waits for an answer":      {connects, mails, ann, with(message, waits), gone},
		"nor for one that was given":      append(slices.Clone(mail), gone),
		"to the postmaster":               {connects, secret, {talking{What: askedRcpt}, 250, false}, message},
		"encrypted from the second on":    append(slices.Clone(mail), secret, ann, message, secret),
		"ten emails":                      append([]said{connects}, many(smtptalk.MaxMails, mails)...),
		"a hundred recipients":            append([]said{connects, mails}, each(smtptalk.MaxRecipients)...),
		"the last word, unheard":          {connects, mails, ann, last(message), unheard},
	} {
		if _, err := newCourse().goes(steps...); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, steps := range map[string][]said{
		"an email before the greeting":           {mails},
		"a greeting twice":                       {connects, connects},
		"a recipient before the return address":  {connects, ann},
		"an email behind a no to its connection": {with(connects, 554), mails},
		"behind the last answer":                 {connects, last(mails), ann},
		"behind a 421":                           {connects, with(mails, 421), mails},
		"behind the last word on an email":       {connects, mails, ann, last(message), mails},
		"behind the end of the connection":       {last(connects), mails},
		"a recipient behind a no to MAIL":        {connects, with(mails, 451), ann},
		"a recipient behind an answer of none":   {connects, with(mails, 0), ann},
		"an email to nobody":                     {connects, mails, message},
		"an email to one who was refused":        {connects, mails, with(ann, 550), message},
		"an email to one of the last email":      {connects, mails, ann, message, mails, message},
		"an email again":                         append(slices.Clone(mail), message),
		"a recipient behind the email":           append(slices.Clone(mail), bob),
		"a recipient who was taken":              {connects, mails, ann, ann},
		"the same in other letters":              {connects, mails, ann, and(ann, func(q *talking) { q.Address = at("Ann@Example.org") })},
		"the postmaster twice":                   {connects, mails, {talking{What: askedRcpt}, 250, false}, {talking{What: askedRcpt}, 250, false}},
		"an eleventh email":                      append([]said{connects}, many(smtptalk.MaxMails+1, mails)...),
		"a hundred and one recipients":           append([]said{connects, mails}, each(smtptalk.MaxRecipients+1)...),
		"nobody heard of nothing":                {connects, unheard},
		"nobody heard of it twice":               append(slices.Clone(mail), unheard, unheard),
		"nobody heard, an email later":           append(slices.Clone(mail), mails, unheard),
		"two recipients at once":                 {connects, mails, with(ann, waits), bob},
		"an email before the greeting's answer":  {with(connects, waits), mails},
		"two emails at once":                     {connects, with(mails, waits), mails},
		"nobody heard what was not said yet":     {connects, mails, ann, with(message, waits), unheard},
		"nobody waits, before a question":        {gone},
		"nobody waits, twice":                    {connects, gone, gone},
		"no question":                            {{talking{}, 0, false}},
		"one that there is not":                  {{talking{What: "vrfy"}, 0, false}},
		"a greeting with a word in it":           {and(connects, func(q *talking) { q.Helo = "out.example.com" })},
		"an email with a word in it":             {connects, mails, ann, and(message, func(q *talking) { q.Address = at("ann@example.org") })},
		"a recipient with a name":                {connects, mails, and(ann, func(q *talking) { q.Helo = "out.example.com" })},
		"a goodbye with a word in it":            {connects, and(gone, func(q *talking) { q.Encryption = "TLS 1.3" })},
		"no name":                                {connects, and(mails, func(q *talking) { q.Helo = "" })},
		"a name of two words":                    {connects, and(mails, func(q *talking) { q.Helo = "out example" })},
		"a name with a line end":                 {connects, and(mails, func(q *talking) { q.Helo = "out\r\nexample" })},
		"a name that is no ASCII":                {connects, and(mails, func(q *talking) { q.Helo = "\u00f6ut" })},
		"a name that is too long":                {connects, and(mails, func(q *talking) { q.Helo = strings.Repeat("a", smtptalk.MaxHelo+1) })},
		"an encryption that there is not":        {connects, and(mails, func(q *talking) { q.Encryption = "TLS 1.3 " + theirs })},
		"an old version that nobody has":         {connects, and(mails, func(q *talking) { q.Encryption = "SSLv3 TLS_AES_128_GCM_SHA256" })},
		"in the clear behind an encryption":      {connects, secret, mails},
		"another encryption":                     {connects, secret, and(secret, func(q *talking) { q.Encryption = "TLS 1.2 TLS_RSA_WITH_AES_128_CBC_SHA" })},
	} {
		var bad lie
		if _, err := newCourse().goes(steps[:len(steps)-1]...); err != nil {
			t.Errorf("%s: it is a lie too early: %v", name, err)
		} else if _, err := newCourse().goes(steps...); !errors.As(err, &bad) || strings.Contains(err.Error(), theirs) {
			t.Errorf("%s: it is %v", name, err)
		}
	}
	if _, err := newCourse().goes(connects, and(mails, func(q *talking) { q.Helo = strings.Repeat("a", smtptalk.MaxHelo) })); err != nil {
		t.Errorf("the longest name is %v", err)
	}

	for name, c := range map[string]struct {
		steps []said
		ends  bool
	}{"before its first question": {nil, false}, "with a question open": {[]said{connects, with(mails, waits)}, false}, "behind an answer": {[]said{connects, mails}, true}} {
		of := newCourse()
		if _, err := of.goes(c.steps...); err != nil {
			t.Fatal(err)
		}
		if err := of.ends(); (err == nil) != c.ends {
			t.Errorf("a process that leaves %s is %v", name, err)
		}
	}
}

// THE ENVELOPE IS THE ENGINE'S OWN: who has connected is whom it took the connection from, and
// an email is for whom its door said yes to, and for nobody else.
func TestTheEnvelopeIsTheEnginesOwn(t *testing.T) {
	c := newCourse()
	connect := said{talking{What: askedConnect}, 250, false}
	mail := said{talking{What: askedMail, Helo: "out.example.com", Address: address(t, "ada@example.com")}, 250, false}
	to := func(whom string, code int) said {
		return said{talking{What: askedRcpt, Address: address(t, whom)}, code, false}
	}
	message := said{talking{What: askedMessage}, 250, false}
	want := smtptalk.Envelope{Client: netip.MustParseAddr(client), Helo: "out.example.com", From: address(t, "ada@example.com"),
		To: []mailtext.Address{address(t, "ann@example.org"), address(t, "cid@example.org")}}
	first, err := c.goes(connect, mail, to("ann@example.org", 250), to("bob@example.org", 550), to("cid@example.org", 250), to("dan@example.org", 0), message)
	if err != nil || !reflect.DeepEqual(first, want) {
		t.Errorf("the door has %+v, %v, want %+v", first, err, want)
	}
	second, err := c.goes(mail, to("eve@example.org", 250), message)
	if err != nil || len(second.To) != 1 || second.To[0] != address(t, "eve@example.org") {
		t.Errorf("behind that it has %+v, %v", second, err)
	}
	if !reflect.DeepEqual(first, want) {
		t.Errorf("and what it kept of the first is %+v", first)
	}
}

// words are what a mail server may say, and what may stand in an email.
var words = []string{
	"EHLO a.example\r\n", "HELO [192.0.2.1]\r\n", "MAIL FROM:<a@b.example>\r\n", "MAIL FROM:<>\r\n", "MAIL FROM:<a@b.example> SIZE=99999999\r\n",
	"RCPT TO:<c@d.example>\r\n", "RCPT TO:<C@D.example>\r\n", "RCPT TO:<e@d.example>\r\n", "RCPT TO:<postmaster>\r\n", "RCPT TO:<>\r\n",
	"DATA\r\n", "DATA\r\n", "RSET\r\n", "NOOP\r\n", "QUIT\r\n", "STARTTLS\r\n", "Subject: x\r\n\r\n", ".\r\n", ".\r\n", "\n", " \x00",
}

// honest is a door behind a course: it asks that as a talk's process asks the engine, and
// answers as it is told.
type honest struct {
	t       *testing.T
	course  *course
	answers []smtptalk.Answer // one after the other, from the start again
	ponders func()            // over some emails
	asked   int
	was     smtptalk.Envelope // of the last question
	came    map[asked]int     // how often each was asked
}

func (h *honest) ask(q talking, of smtptalk.Envelope) smtptalk.Answer {
	e, err := h.course.asks(q)
	if err != nil {
		h.t.Errorf("question %d, %s of %+v, is no lie: %v", h.asked, q.What, of, err)
	}
	h.was = e
	h.came[q.What]++
	a := h.answers[h.asked%len(h.answers)]
	h.asked++
	return a
}

// has holds the envelope that the engine has to the talk's own.
func (h *honest) has(of smtptalk.Envelope) {
	if len(of.To)+len(h.was.To) == 0 {
		of.To, h.was.To = nil, nil
	}
	if !reflect.DeepEqual(h.was, of) {
		h.t.Errorf("the engine has the envelope %+v, and the talk %+v", h.was, of)
	}
}

func (h *honest) Connect(context.Context, netip.Addr) smtptalk.Answer {
	a := h.ask(talking{What: askedConnect}, smtptalk.Envelope{})
	h.course.hears(a)
	return a
}

func (h *honest) Mail(_ context.Context, e smtptalk.Envelope) smtptalk.Answer {
	a := h.ask(talking{What: askedMail, Helo: e.Helo, Encryption: e.Encryption, Address: e.From}, e)
	h.has(e)
	h.course.hears(a)
	return a
}

func (h *honest) Rcpt(_ context.Context, to mailtext.Address) smtptalk.Answer {
	a := h.ask(talking{What: askedRcpt, Address: to}, smtptalk.Envelope{})
	h.course.hears(a)
	return a
}

// Message is a door that reads or does not, and that ponders or does not, so that its client may
// have left by then.
func (h *honest) Message(ctx context.Context, e smtptalk.Envelope, message io.Reader) smtptalk.Answer {
	a := h.ask(talking{What: askedMessage}, e)
	h.has(e)
	if h.asked%3 > 0 {
		_, _ = io.Copy(io.Discard, message)
	}
	if h.asked%5 > 2 {
		h.ponders()
	}
	if h.asked%2 > 0 {
		h.course.hears(a)
	}
	if ctx.Err() != nil { // then the process says so, before it has its answer or behind it
		h.came[notWaiting]++
		if _, err := h.course.asks(talking{What: notWaiting}); err != nil {
			h.t.Errorf("that nobody waits any more is no lie: %v", err)
		}
	}
	if h.asked%2 == 0 {
		h.course.hears(a)
	}
	return a
}

func (h *honest) Unheard(context.Context) {
	h.ask(talking{What: askedUnheard}, smtptalk.Envelope{})
	h.course.hears(smtptalk.Answer{})
}

// patient lets a talk come to where it waits for its client, whom it watches for ten
// milliseconds first.
//
//fixedwait:bubble
func patient() {
	time.Sleep(20 * time.Millisecond)
	synctest.Wait()
}

// talked has a talk of every word in program, behind a door that says answers, and fails where
// the engine would take a question of it for a lie. It adds how often each was asked to came.
func talked(t *testing.T, program, answers []byte, came map[asked]int) {
	synctest.Test(t, func(t *testing.T) {
		near, away := net.Pipe()
		h := &honest{t: t, course: newCourse(), came: came, ponders: func() { time.Sleep(time.Second) }}
		for _, a := range answers {
			codes := []int{250, 250, 250, 250, 250, 451, 550, 421, 0}
			h.answers = append(h.answers, smtptalk.Answer{Code: codes[int(a)%len(codes)], End: a > 240})
		}
		if len(h.answers) == 0 {
			h.answers = []smtptalk.Answer{{Code: 250}}
		}
		over := make(chan struct{})
		go func() {
			defer close(over)
			_ = (&smtptalk.Server{Name: "mx.example.org"}).Serve(t.Context(), near, netip.MustParseAddr(client), h)
		}()
		go func() { _, _ = io.Copy(io.Discard, away) }()
		for _, word := range program {
			patient() // as a client that waits for its answers
			if _, err := io.WriteString(away, words[int(word)%len(words)]); err != nil {
				break
			}
		}
		patient()
		_ = away.Close()
		<-over
		if err := h.course.ends(); err != nil {
			t.Errorf("that it leaves is no lie: %v", err)
		}
	})
}

// NO HONEST TALK IS TAKEN FOR A LIE, or a mail server that says something odd would end the
// process with everybody else's emails in it. And the envelope that the engine puts together
// from its own answers is the one that the talk has.
func TestNoHonestTalkIsALie(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	bytes := func(most int, of func() byte) (all []byte) {
		for range 1 + random.IntN(most) {
			all = append(all, of())
		}
		return all
	}
	any := func() byte { return byte(random.IntN(256)) }
	yes := func() byte { return byte(random.IntN(5)) }
	came := map[asked]int{}
	for range 150 {
		talked(t, bytes(40, any), bytes(20, any), came)
		// With emails in it, which few of the others come to.
		mail := []byte{0, 2, 5, 7, 10, 16, 17}
		program := slices.Concat(mail, bytes(5, any), mail[1:], bytes(5, any), mail[1:])
		talked(t, program, bytes(20, yes), came)
	}
	for _, what := range []asked{askedConnect, askedMail, askedRcpt, askedMessage, askedUnheard, notWaiting} {
		if came[what] < 10 {
			t.Errorf("of three hundred talks %d come to %q, so this shows nothing of it: %v", came[what], what, came)
		}
	}
	t.Log(came)
}

// FuzzNoHonestTalkIsALie is the same for any words and any answers.
func FuzzNoHonestTalkIsALie(f *testing.F) {
	f.Add([]byte{0, 2, 5, 7, 10, 16, 17, 14}, []byte{0})
	f.Add([]byte{1, 3, 8, 10, 19, 17, 2, 5, 6, 10, 17, 14}, []byte{0, 0, 5, 0, 6})
	f.Add([]byte{0, 2, 9, 5, 12, 2, 10, 16}, []byte{0, 0, 241})
	f.Fuzz(func(t *testing.T, program, answers []byte) {
		talked(t, program[:min(len(program), 200)], answers, map[asked]int{})
	})
}

// The names of what a talk can be encrypted with are the ones that its process says.
func TestEveryEncryptionThatThereIsIsNoLie(t *testing.T) {
	for _, version := range []uint16{tls.VersionTLS10, tls.VersionTLS11, tls.VersionTLS12, tls.VersionTLS13} {
		for _, suite := range slices.Concat(tls.CipherSuites(), tls.InsecureCipherSuites()) {
			if what := tls.VersionName(version) + " " + tls.CipherSuiteName(suite.ID); !isEncryption(what) {
				t.Errorf("%q is a lie", what)
			}
		}
	}
	for _, what := range []string{" ", "TLS 1.3", "TLS 1.3 ", "TLS 1.4 TLS_AES_128_GCM_SHA256", "TLS 1.3 TLS_AES_128_GCM_SHA256 "} {
		if isEncryption(what) {
			t.Errorf("%q is one", what)
		}
	}
}
