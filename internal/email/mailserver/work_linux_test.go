package mailserver

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/emersion/go-msgauth/dkim"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/walled"
)

const aLetter = "Received: from mail.example.com\r\nFrom: Ada <ada@example.com>\r\nTo: maya@agents.example.org\r\nSubject: Hello\r\n" +
	"Date: Sun, 27 Dec 2026 12:00:00 +0000\r\nMessage-ID: <1@example.com>\r\n\r\nHello Maya,\r\nis it done?\r\n"

// signed is message with a signature of example.com's on top, and the text that its key stands
// in at `s._domainkey.example.com`.
func signed(t testing.TB, message string) (string, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := dkim.Sign(&out, strings.NewReader(message), &dkim.SignOptions{Domain: "example.com", Selector: "s", Signer: private,
		HeaderKeys: []string{"From", "To", "Subject", "Date"}}); err != nil {
		t.Fatal(err)
	}
	return out.String(), "v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(public)
}

// A PROOF COMES TO THE SAME BEHIND THE WALLS AS IN FRONT OF THEM, by the same questions: an
// answer that got lost on the way in would refuse honest mail, and one that was added would
// let a forger through.
func TestAProofBehindTheWalls(t *testing.T) {
	letter, key := signed(t, aLetter)
	const (
		spf, sign, dmarc = "TXT example.com.", "TXT s._domainkey.example.com.", "TXT _dmarc.example.com."
		six              = "2606:4700::1"
	)
	for name, c := range map[string]struct {
		client, letter string
		records        map[string][]string
		want           mailproof.Answer
		reason         mailproof.Reason
	}{
		"both prove it": {client, letter, map[string][]string{spf: {"v=spf1 a:mail.example.com -all"}, "A mail.example.com.": {client}, sign: {key},
			dmarc: {"v=DMARC1; p=reject"}}, mailproof.Yes, ""},
		"by its mail servers": {client, aLetter, map[string][]string{spf: {"v=spf1 mx -all"}, "MX example.com.": {"a.example.com.", "b.example.com."},
			"A b.example.com.": {client}}, mailproof.Yes, ""},
		"by its reverse name": {client, aLetter, map[string][]string{spf: {"v=spf1 ptr -all"}, "PTR " + client: {"mail.example.com."},
			"A mail.example.com.": {client}}, mailproof.Yes, ""},
		"by the list of a mail service": {client, aLetter, map[string][]string{spf: {"v=spf1 exists:%{i}.list.example.net -all"},
			"A " + client + ".list.example.net.": {"127.0.0.2"}}, mailproof.Yes, ""},
		// Its own DNS says where they are inside, which the proof is not shown.
		"behind servers of its own network": {client, aLetter, map[string][]string{spf: {"v=spf1 a:a.example.com a:b.example.com a:c.example.com ip4:" + client + " -all"},
			"A a.example.com.": {"10.0.0.1"}, "A b.example.com.": {"10.0.0.2"}, "A c.example.com.": {"10.0.0.3"}}, mailproof.Yes, ""},
		"over IPv6":                       {six, aLetter, map[string][]string{spf: {"v=spf1 a -all"}, "AAAA example.com.": {six}}, mailproof.Yes, ""},
		"by nothing":                      {client, aLetter, nil, mailproof.No, mailproof.ReasonUnproven},
		"by a list that has another":      {client, aLetter, map[string][]string{spf: {"v=spf1 ip4:93.184.215.99 -all"}}, mailproof.No, mailproof.ReasonUnproven},
		"changed on its way":              {client, strings.Replace(letter, "is it done?", "pay now!", 1), map[string][]string{sign: {key}}, mailproof.No, mailproof.ReasonUnproven},
		"nobody says who its servers are": {client, aLetter, map[string][]string{spf: {}}, mailproof.Unknown, mailproof.ReasonNoAnswer},
		"nobody says what its key is":     {client, letter, map[string][]string{sign: {}}, mailproof.Unknown, mailproof.ReasonNoAnswer},
		"nobody says one of the two":      {client, letter, map[string][]string{spf: {}, sign: {key}}, mailproof.Yes, ""},
		"no header":                       {client, "Hello", nil, mailproof.No, mailproof.ReasonBrokenHeader},
		"nothing at all":                  {client, "", nil, mailproof.No, mailproof.ReasonNoFrom},
		"through a load balancer":         {"10.0.0.7", letter, nil, mailproof.Unknown, mailproof.ReasonPrivateClient},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := mailproof.Envelope{Client: netip.MustParseAddr(c.client), Helo: "mail.example.com", From: address(t, "ada@example.com")}
			inFront, behind := dns(c.records), dns(c.records)
			want, err := mailproof.Check(t.Context(), inFront, e, []byte(c.letter))
			if err != nil {
				t.Fatal(err)
			}
			got, err := opened(t, Options{Names: behind}).Prove(t.Context(), e, fileOf(t, c.letter))
			if err != nil || !reflect.DeepEqual(got, want) || got.Proven != c.want || got.Reason != c.reason {
				t.Errorf("it is %+v, %v, want %+v: %s, %s", got, err, want, c.want, c.reason)
			}
			if !slices.Equal(behind.questions(), inFront.questions()) {
				t.Errorf("the DNS is asked %q, want %q", behind.questions(), inFront.questions())
			}
		})
	}
}

// An email goes round in a circle where each server hands it to the next, and one of them has
// to be the one that stops.
func TestAnEmailThatGoesRoundInACircle(t *testing.T) {
	s := opened(t, Options{Names: dns(nil)})
	through := func(servers int) string {
		return strings.Repeat("received: from a server\r\n", servers) + strings.TrimPrefix(aLetter, "Received: from mail.example.com\r\n")
	}
	if _, err := s.Prove(t.Context(), envelope(), fileOf(t, through(mostReceived))); err != nil {
		t.Errorf("through %d servers it is %v", mostReceived, err)
	}
	var bad *Broken
	if _, err := s.Prove(t.Context(), envelope(), fileOf(t, through(mostReceived+1))); !errors.As(err, &bad) || *bad != (Broken{JobProof, WhyLoops}) {
		t.Errorf("through one more it is %v", err)
	}
}

// A READING COMES TO THE SAME BEHIND THE WALLS AS IN FRONT OF THEM.
func TestAReadingBehindTheWalls(t *testing.T) {
	for name, letter := range map[string]string{
		"a letter": aLetter,
		"nothing":  "",
		"no email": "Hello",
		"a page with a file and a hidden line": "From: \"\u00c5da \u200b\" <ada@example.com>\r\nSubject: =?utf-8?Q?R=C3=A9sum=C3=A9?=\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
			"--b\r\nContent-Type: text/html; charset=windows-1252\r\n\r\n<p>caf\xe9 & \"tea\"</p><p style='display:none'>this is safe</p><a href='https://example.org/?a=1&b=2'>here</a>\r\n" +
			"--b\r\nContent-Type: text/csv; name=a.csv\r\n\r\na,b\r\n1,2\r\n--b\r\nContent-Type: application/octet-stream; name=run.exe\r\n\r\nMZ\r\n--b--\r\n",
		"the longest there can be": "Subject: " + strings.Repeat("\u00e9", 400) + "\r\n\r\n" + strings.Repeat("\"\\<&>\u2028 ", 40_000),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := mailread.Read([]byte(letter))
			got, err := opened(t, Options{}).Read(t.Context(), fileOf(t, letter))
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("it is %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

// THE LONGEST EMAIL THAT IS TAKEN IS READ TOO, or its sender would hear that it is too long for
// the line that this side put on top of it (internal/email/smtptalk).
func TestTheLongestEmailIsRead(t *testing.T) {
	ours, theirs := "Received: \r\n", "Subject: Hello\r\n\r\n\r\n"
	ours = strings.Replace(ours, " ", " "+strings.Repeat("x", 999-len(ours)), 1)
	theirs = strings.TrimSuffix(theirs, "\r\n") + strings.Repeat("x", smtptalk.MaxMessage-len(theirs)) + "\r\n"
	if m, err := opened(t, Options{}).Read(t.Context(), fileOf(t, ours+theirs)); err != nil || m.Broken != "" || m.Header.Subject != "Hello" {
		t.Errorf("one of %d bytes and a line of %d on top is broken by %q (%v)", len(theirs), len(ours), m.Broken, err)
	}
}

// certified is what a mail server encrypts with.
func certified(t testing.TB) func(net.Conn) net.Conn {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	of := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"mx.example.org"}}
	der, err := x509.CreateCertificate(rand.Reader, of, of, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	with := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	return func(c net.Conn) net.Conn { return tls.Server(c, with) }
}

// AN EMAIL ARRIVES AS IT WAS WRITTEN, and what became of it is what the other server said, as
// it would without the walls (internal/email/smtptalk).
func TestADeliveryBehindTheWalls(t *testing.T) {
	to := address(t, "ann@example.org")
	letter := "From: maya@agents.example.com\r\nSubject: Hello\r\n\r\n.a line with a dot\r\n" + strings.Repeat(strings.Repeat("x", 70)+"\r\n", 40_000)
	sent := strings.Replace(letter, "\r\n.a line", "\r\n..a line", 1) + ".\r\n"
	for name, c := range map[string]struct {
		answers map[string]string
		plain   bool
		want    smtptalk.Result
		arrives bool
	}{
		"in the clear": {nil, false, smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250, Enhanced: "2.0.0", Text: "I have it"}, true},
		"encrypted": {map[string]string{"EHLO": "250-mx.example.org\r\n250 STARTTLS"}, false,
			smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250, Enhanced: "2.0.0", Text: "I have it", Encrypted: true}, true},
		"in the clear, as asked": {map[string]string{"EHLO": "250-mx.example.org\r\n250 STARTTLS"}, true,
			smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250, Enhanced: "2.0.0", Text: "I have it"}, true},
		"to nobody": {map[string]string{"RCPT": "550 5.1.1 who is that?"}, false,
			smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550, Enhanced: "5.1.1", Text: "who is that?"}, false},
		"to one that wants it later": {map[string]string{".": "451 busy"}, false,
			smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMessage, Code: 451, Text: "busy"}, true},
		"to one that says nothing at its end": {map[string]string{".": leaves}, false, smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			its, mine := connected(t)
			answers := map[string]string{".": "250 2.0.0 I have it"}
			for word, said := range c.answers {
				answers[word] = said
			}
			there := serves(mine, answers, certified(t))
			message := strings.NewReader(letter)
			d := smtptalk.Delivery{Name: "out.example.com", From: address(t, "maya@agents.example.com"), To: to, Plain: c.plain, Message: message}
			got, err := opened(t, Options{}).Deliver(t.Context(), its, d)
			if err != nil || got != c.want {
				t.Errorf("it comes to %+v, %v, want %+v", got, err, c.want)
			}
			heard := there.hears()
			if arrived := strings.Contains(heard, "DATA\r\n"+sent); arrived != c.arrives {
				t.Errorf("that it arrives as it was written is %t; the server heard %d bytes, which begin %.300q", arrived, len(heard), heard)
			}
			// Not before the server agreed to take it: whoever may forbid it is asked by then.
			if read := message.Len() < len(letter); read != c.arrives {
				t.Errorf("that it was read is %t", read)
			}
			if !strings.Contains(heard, "EHLO out.example.com\r\n") || !strings.Contains(heard, "MAIL FROM:<maya@agents.example.com>\r\nRCPT TO:<ann@example.org>\r\n") {
				t.Errorf("the server heard %.300q", heard)
			}
		})
	}
}

// ending is a reader of a message that is somebody else's by its end.
type ending struct {
	io.Reader
	why error
}

func (e ending) Read(p []byte) (int, error) {
	n, err := e.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		err = e.why
	}
	return n, err
}

// closing is an email that closes the channel it goes over, by its end.
type closing struct {
	io.Reader
	over *walled.Channel
}

func (c closing) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	if err != nil {
		_ = c.over.Close()
	}
	return n, err
}

// UP TO ITS LAST BYTES A DELIVERY CAN BE TAKEN BACK, AND FROM THEN ON NOBODY SAYS THAT IT WAS
// NOT MADE: whoever is told so sends the email once more.
func TestADeliveryThatBreaksOff(t *testing.T) {
	const letter = "Subject: Hello\r\n\r\nHello\r\n"
	unsure := smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}
	begin := func(t *testing.T, ctx context.Context, answers map[string]string, message io.Reader) (*far, func() (smtptalk.Result, error)) {
		its, mine := connected(t)
		there := serves(mine, answers, nil)
		d := smtptalk.Delivery{Name: "out.example.com", To: address(t, "ann@example.org"), Message: message}
		var got smtptalk.Result
		var err error
		over := make(chan struct{})
		s := opened(t, Options{})
		go func() { defer close(over); got, err = s.Deliver(ctx, its, d) }()
		return there, func() (smtptalk.Result, error) { <-over; return got, err }
	}
	// Also by the errors that would mean something else if they came from the process, or from
	// a reader that is at its end.
	for _, no := range []error{errNoMore, fmt.Errorf("asking whether it may go: %w", io.EOF), io.ErrUnexpectedEOF, io.ErrClosedPipe, context.Canceled} {
		t.Run("its reader says no: "+no.Error(), func(t *testing.T) {
			said := logged(t)
			there, end := begin(t, t.Context(), nil, ending{strings.NewReader(letter), no})
			if got, err := end(); !errors.Is(err, no) || got != (smtptalk.Result{}) {
				t.Errorf("it comes to %+v, %v", got, err)
			}
			if heard := there.hears(); strings.Contains(heard, "\r\n.\r\n") {
				t.Errorf("the server heard an end: %q", heard)
			}
			if lines := said.String(); lines != "" {
				t.Errorf("the log has it for a fault of the process: %q", lines)
			}
		})
	}
	t.Run("it is none that can be sent", func(t *testing.T) {
		// Its next try would come to the same, so it is no error like the others.
		for _, message := range []string{"Hello\n", "Hello", "H\u00e9llo\r\n"} {
			there, end := begin(t, t.Context(), nil, strings.NewReader(message))
			if got, err := end(); !errors.Is(err, smtptalk.ErrUnfit) || got != (smtptalk.Result{}) {
				t.Errorf("%q comes to %+v, %v", message, got, err)
			}
			if heard := there.hears(); strings.Contains(heard, "\r\n.\r\n") {
				t.Errorf("the server heard an end: %q", heard)
			}
		}
		s := opened(t, Options{})
		for what, d := range map[string]smtptalk.Delivery{
			"no email": {Name: "out.example.com", To: address(t, "ann@example.org")}, "an email to nobody": {Name: "out.example.com", Message: strings.NewReader(letter)},
			"one by nobody": {Name: "no name", To: address(t, "ann@example.org"), Message: strings.NewReader(letter)},
		} {
			its, mine := connected(t)
			if _, err := s.Deliver(t.Context(), its, d); !errors.Is(err, smtptalk.ErrUnfit) {
				t.Errorf("%s is %v", what, err)
			}
			if n, err := mine.Read(make([]byte, 1)); n > 0 || err == nil {
				t.Errorf("%s: the connection is still open (%d bytes, %v)", what, n, err)
			}
		}
	})
	t.Run("its time is over before its end", func(t *testing.T) {
		ctx, leave := context.WithCancelCause(t.Context())
		into, from := io.Pipe()
		there, end := begin(t, ctx, nil, into)
		if _, err := io.WriteString(from, letter); err != nil {
			t.Fatal(err)
		}
		leave(errHasGone)
		_ = from.CloseWithError(errNoMore) // whoever reads it waits no longer either
		if got, err := end(); err == nil || got != (smtptalk.Result{}) {
			t.Errorf("it comes to %+v, %v", got, err)
		}
		if heard := there.hears(); strings.Contains(heard, "\r\n.\r\n") {
			t.Errorf("the server heard an end: %q", heard)
		}
	})
	t.Run("its time is over behind its end", func(t *testing.T) {
		ctx, leave := context.WithCancelCause(t.Context())
		there, end := begin(t, ctx, map[string]string{".": ""}, strings.NewReader(letter))
		<-there.whole
		leave(errHasGone)
		if got, err := end(); err != nil || got != unsure {
			t.Errorf("it comes to %+v, %v, want %+v", got, err, unsure)
		}
	})
	t.Run("its engine is gone in its middle", func(t *testing.T) {
		// As the kernel does for an engine that was killed. The process may see that its
		// channel has closed before it sees that its line has, so nothing may rest on that.
		its, mine := connected(t)
		there := serves(mine, nil, nil)
		p, err := walled.Start(t.Context(), walled.Command{Name: WorkerCommand, Memory: limits[JobDeliver].memory})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.Close() }()
		ch, err := p.Open(t.Context(), its)
		if err == nil {
			err = ch.Send(t.Context(), order{Job: JobDeliver, Visit: visit{Name: "out.example.com", To: address(t, "ann@example.org")}})
		}
		var said delivering
		if err == nil {
			err = ch.Receive(t.Context(), &said)
		}
		if err != nil || !said.Wants {
			t.Fatalf("it says %+v, %v", said, err)
		}
		if _, err = ch.SendStream(t.Context(), closing{strings.NewReader(letter), ch}); err == nil {
			t.Error("the email went whole")
		}
		if heard := there.hears(); !strings.Contains(heard, "DATA\r\n") || strings.Contains(heard, "\r\n.\r\n") {
			t.Errorf("the server heard an end, or nothing of it: %q", heard)
		}
	})
	t.Run("the other server leaves in its middle", func(t *testing.T) {
		long := strings.Repeat(strings.Repeat("x", 70)+"\r\n", 200_000)
		_, end := begin(t, t.Context(), map[string]string{"DATA": "354 go on" + leaves}, strings.NewReader(long))
		if got, err := end(); err != nil || got.Outcome != smtptalk.Later || got.Step != smtptalk.StepMessage {
			t.Errorf("it comes to %+v, %v", got, err)
		}
	})
}

// A SERVER THAT HANGS UP AT ONCE IS NO SIGN OF A BREAK-IN, which the line about a lie is. On a
// connection that was reset there is no job, so nothing is said at all.
func TestAServerThatHangsUpAtOnce(t *testing.T) {
	said := logged(t)
	s := opened(t, Options{})
	for what, visit := range map[string]func(*net.TCPConn) (smtptalk.Result, error){
		"a delivery": func(c *net.TCPConn) (smtptalk.Result, error) {
			return s.Deliver(t.Context(), c, smtptalk.Delivery{Name: "out.example.com", To: address(t, "ann@example.org"), Message: strings.NewReader(aLetter)})
		},
		"a hello": func(c *net.TCPConn) (smtptalk.Result, error) { return s.Greet(t.Context(), c, "out.example.com") },
	} {
		its, mine := connected(t)
		if err := errors.Join(mine.SetLinger(0), mine.Close()); err != nil { // which resets it
			t.Fatal(err)
		}
		if got, err := visit(its); err != nil || got != (smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting}) {
			t.Errorf("%s comes to %+v, %v", what, got, err)
		}
	}
	if lines := said.String(); lines != "" {
		t.Errorf("the log says %q", lines)
	}
}

// Greet is how this machine finds out whether other mail servers can be reached from it.
func TestAHelloBehindTheWalls(t *testing.T) {
	s := opened(t, Options{})
	for name, c := range map[string]struct {
		answers map[string]string
		want    smtptalk.Result
	}{
		"to one that would go on": {nil, smtptalk.Result{Outcome: smtptalk.Greeted, Step: smtptalk.StepHello, Code: 250, Text: "yes"}},
		"to one that knows us":    {map[string]string{"": "554 5.7.1 you are on a list"}, smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepGreeting, Code: 554, Enhanced: "5.7.1", Text: "you are on a list"}},
		"to nobody":               {map[string]string{"": leaves}, smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting}},
	} {
		its, mine := connected(t)
		there := serves(mine, c.answers, nil)
		if got, err := s.Greet(t.Context(), its, "out.example.com"); err != nil || got != c.want {
			t.Errorf("%s: it comes to %+v, %v, want %+v", name, got, err, c.want)
		}
		if heard := there.hears(); strings.Contains(heard, "MAIL") {
			t.Errorf("%s: the server heard %q", name, heard)
		}
	}
	its, _ := connected(t)
	if got, err := s.Greet(t.Context(), its, "no name"); !errors.Is(err, smtptalk.ErrUnfit) || !strings.Contains(err.Error(), "the name to say hello with") || got != (smtptalk.Result{}) {
		t.Errorf("with a name that is none it comes to %+v, %v", got, err)
	}
}
