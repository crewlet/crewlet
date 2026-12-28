package mailout_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// quiet is the answer of a server that says nothing more, and stays.
const quiet = "(nothing)"

// relay is a mail server that takes email from its customers. Its answers are a [peer]'s, and what
// it says to EHLO depends on whether the talk is encrypted. It keeps what it heard.
type relay struct {
	peer
	clear, encrypted string // what it offers
	config           *tls.Config

	mu      sync.Mutex
	dialled []string
	heard   bytes.Buffer // every byte, as it came
	lines   []string     // what could be read of them
	arrived []string
}

// certified is a relay with a certificate for that name, and the account at smtp.example.net that
// trusts whoever signed it.
func certified(t *testing.T, change func(*x509.Certificate)) (*relay, mailout.Account) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	of := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"smtp.example.net"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(240 * time.Hour)}
	if change != nil {
		change(of)
	}
	der, err := x509.CreateCertificate(rand.Reader, of, of, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	own, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(own)
	r := &relay{peer: peer{"AUTH": "235 2.7.0 welcome"}, clear: "250-relay\r\n250 STARTTLS", encrypted: "250-relay\r\n250 AUTH PLAIN",
		config: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	return r, mailout.Account{Port: 587, Account: smtptalk.Account{Host: "smtp.example.net", User: "crewlet", Password: "correct horse", Roots: roots}}
}

// login is how PLAIN says that account.
const login = "AUTH PLAIN AGNyZXdsZXQAY29ycmVjdCBob3JzZQ=="

// listening is a connection that keeps every byte that comes over it.
type listening struct {
	net.Conn
	relay *relay
}

func (l listening) Read(p []byte) (int, error) {
	n, err := l.Conn.Read(p)
	l.relay.mu.Lock()
	l.relay.heard.Write(p[:n])
	l.relay.mu.Unlock()
	return n, err
}

func (r *relay) dial(ctx context.Context, address string) (net.Conn, error) {
	r.mu.Lock()
	r.dialled = append(r.dialled, address)
	r.mu.Unlock()
	near, far := net.Pipe()
	go func() {
		defer func() { _ = far.Close() }()
		r.serve(context.WithoutCancel(ctx), listening{far, r}, strings.HasSuffix(address, ":465"))
	}()
	return near, nil
}

func (r *relay) serve(ctx context.Context, conn net.Conn, encrypted bool) {
	secure := func() bool {
		secured := tls.Server(conn, r.config)
		conn = secured
		return secured.HandshakeContext(ctx) == nil
	}
	if encrypted && !secure() {
		return
	}
	in := bufio.NewReader(conn)
	say := func(answer string) bool {
		if answer == quiet {
			_, _ = io.Copy(io.Discard, conn)
			return false
		}
		_, err := io.WriteString(conn, answer+"\r\n")
		return err == nil && answer != "-"
	}
	if !say(r.says("greeting")) {
		return
	}
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		r.mu.Lock()
		r.lines = append(r.lines, line)
		r.mu.Unlock()
		word, _, _ := strings.Cut(line, " ")
		answer := cmp.Or(r.peer[line], r.says(word)) // or one of its own for whoever is named there
		if word == "EHLO" && encrypted {
			answer = r.encrypted
		} else if word == "EHLO" {
			answer = r.clear
		}
		if !say(answer) || word == "QUIT" {
			return
		}
		switch {
		case word == "STARTTLS":
			if encrypted = secure(); !encrypted {
				return
			}
			in = bufio.NewReader(conn)
		case word == "DATA" && strings.HasPrefix(answer, "354"):
			var text strings.Builder
			for line = ""; line != ".\r\n"; {
				if line, err = in.ReadString('\n'); err != nil {
					return // without an end: nobody has it
				}
				if line != ".\r\n" {
					text.WriteString(strings.TrimPrefix(line, "."))
				}
			}
			r.mu.Lock()
			r.arrived = append(r.arrived, text.String())
			r.mu.Unlock()
			if !say(r.says("text")) {
				return
			}
		}
	}
}

// said is how often it was told a line that begins so.
func (r *relay) said(begins string) (times int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, line := range r.lines {
		if strings.HasPrefix(line, begins) {
			times++
		}
	}
	return times
}

// carries speaks in the test's own process, as the locked one does over a connection that is
// logged in.
type carries struct{}

func (carries) Carry(ctx context.Context, c net.Conn, d smtptalk.Delivery) (smtptalk.Result, error) {
	return smtptalk.Deliver(ctx, c, d)
}

// goes is one try to send signedText through the relay: what became of it, or why nothing goes
// that way, "" for no reason, and whether its last bytes were asked for.
func goes(t *testing.T, through *mailout.Relay, a mailout.Account) (result smtptalk.Result, why smtptalk.Why, asked bool) {
	t.Helper()
	result, err := through.Try(t.Context(), a, envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { asked = true; return nil })
	no, is := errors.AsType[*smtptalk.NoLogin](err)
	switch {
	case err != nil && !is:
		t.Errorf("Try: %v", err)
	case is && (result != (smtptalk.Result{}) || asked):
		t.Errorf("nothing goes through the relay (%v), and it comes to %+v, asked is %t", no, result, asked)
	case is:
		why = no.Why
	}
	return result, why, asked
}

// AN EMAIL GOES TO THE RELAY OF THE SETTINGS AND NOWHERE ELSE, whomever it is for: over an
// encrypted connection, behind a login, as it was signed, and once.
func TestAnEmailGoesThroughTheRelay(t *testing.T) {
	for port, hellos := range map[int]int{587: 2, 2525: 2, 465: 1} {
		t.Run(fmt.Sprint(port), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, a := certified(t, nil)
				a.Port = port
				through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
				result, why, asked := goes(t, through, a)
				synctest.Wait()
				if result.Outcome != smtptalk.Delivered || !asked || why != "" || through.Shut(a) != nil {
					t.Errorf("it comes to %+v, %q, asked is %t, and shut is %v", result, why, asked, through.Shut(a))
				}
				if want := []string{fmt.Sprintf("smtp.example.net:%d", port)}; !slices.Equal(r.dialled, want) {
					t.Errorf("it dialled %q, want %q", r.dialled, want)
				}
				if !slices.Equal(r.arrived, []string{signedText}) {
					t.Errorf("there arrived %q", r.arrived)
				}
				if r.said("EHLO mx.agents.example.com") != hellos || r.said(login) != 1 || strings.Contains(r.heard.String(), "AUTH") || strings.Contains(r.heard.String(), "Plan B") {
					t.Errorf("the relay heard %q", r.lines)
				}
			})
		})
	}
}

// WITHOUT A CERTIFICATE FOR ITS NAME A RELAY GETS NOTHING: no user name, no password, and no line
// of any email. Whoever can lead the company's connection elsewhere, or change what passes,
// would else have the account and every email, and nobody would notice.
//
// Mutation: go on where the certificate is not good, or where no encryption is offered.
func TestARelayWithoutItsCertificateGetsNothing(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*x509.Certificate)
		with   func(*relay, *mailout.Account)
		port   int
		want   smtptalk.Why
	}{
		"it is another server's":         {change: func(c *x509.Certificate) { c.DNSNames = []string{"smtp.example.com"} }, want: smtptalk.WhyName},
		"another server's, at port 465":  {change: func(c *x509.Certificate) { c.DNSNames = []string{"smtp.example.com"} }, port: 465, want: smtptalk.WhyName},
		"somebody signed it for himself": {with: func(_ *relay, a *mailout.Account) { a.Roots = x509.NewCertPool() }, want: smtptalk.WhyAuthority},
		"its time is over":               {change: func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Second) }, want: smtptalk.WhyTime},
		"it has none":                    {with: func(r *relay, _ *mailout.Account) { r.clear = "250-relay\r\n250 AUTH PLAIN LOGIN" }, want: smtptalk.WhyClear},
		"somebody took the offer out":    {with: func(r *relay, _ *mailout.Account) { r.clear = "250-relay\r\n250-XXXXXXXX\r\n250 AUTH PLAIN" }, want: smtptalk.WhyClear},
		"it takes back that it has one":  {with: func(r *relay, _ *mailout.Account) { r.peer["STARTTLS"] = "454 4.7.0 no" }, want: smtptalk.WhyLater},
		"it speaks no encryption at 465": {with: func(r *relay, a *mailout.Account) { r.config = &tls.Config{} }, port: 465, want: smtptalk.WhyHandshake},
		"it has one that is none any more": {with: func(r *relay, _ *mailout.Account) {
			r.config.MaxVersion = tls.VersionTLS11
			r.config.MinVersion = tls.VersionTLS10
		}, want: smtptalk.WhyHandshake},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, a := certified(t, c.change)
				if c.with != nil {
					c.with(r, &a)
				}
				if c.port != 0 {
					a.Port = c.port
				}
				through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
				_, why, asked := goes(t, through, a)
				synctest.Wait()
				if no := through.Shut(a); why != c.want || no == nil || no.Why != c.want || asked || len(r.arrived) > 0 {
					t.Errorf("nothing is sent because of %q, want %s, shut is %v, asked is %t, and there arrived %q", why, c.want, no, asked, r.arrived)
				}
				if words := r.said("EHLO") + r.said("STARTTLS") + r.said("QUIT"); words != len(r.lines) {
					t.Errorf("the relay heard %q", r.lines)
				}
				for _, secret := range []string{"AUTH PLAIN AG", "crewlet", "correct horse", "MAIL", "Plan B"} {
					if heard := r.heard.String(); strings.Contains(strings.ReplaceAll(heard, "EHLO mx.agents.example.com", ""), secret) {
						t.Errorf("the relay heard %q in %q", secret, heard)
					}
				}
			})
		})
	}
}

// A WRONG PASSWORD IS SAID ONCE, however many emails wait, and again after ten minutes: whoever is
// told no five times locks the account. It is no reason to give an email up. A password that
// somebody has changed is tried at once.
//
// Mutation: let everybody who waited log in; leave out the ten minutes; have the no be Refused.
func TestAWrongPasswordIsSaidOnce(t *testing.T) {
	for answer, want := range map[string]smtptalk.Why{"535 5.7.8 no": smtptalk.WhyLogin, "454 4.7.0 too many logins": smtptalk.WhyLoginLater} {
		t.Run(answer, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, a := certified(t, nil)
				r.peer["AUTH"] = answer
				through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
				tries := func() {
					var all sync.WaitGroup
					for range 8 {
						all.Go(func() {
							if _, why, _ := goes(t, through, a); why != want {
								t.Errorf("nothing is sent because of %q, want %s", why, want)
							}
						})
					}
					all.Wait()
					no, is := errors.AsType[*smtptalk.NoLogin](through.Check(t.Context(), a, "mx.agents.example.com", address("a@agents.example.com")))
					if !is || no.Why != want || through.Shut(a) == nil || through.Shut(a).Why != want {
						t.Errorf("a check says %v, and shut is %v, want %s", no, through.Shut(a), want)
					}
				}
				tries()
				time.Sleep(10*time.Minute - time.Millisecond)
				tries()
				if times := r.said("AUTH"); times != 1 {
					t.Errorf("in ten minutes the relay heard %d logins, want one", times)
				}
				time.Sleep(time.Millisecond)
				tries()
				if times := r.said("AUTH"); times != 2 {
					t.Errorf("behind them it heard %d in all, want two", times)
				}
				synctest.Wait() // for the talk to be over
				r.peer["AUTH"], a.Password = "235 welcome", "another one"
				if through.Shut(a) != nil {
					t.Error("a password that nobody has tried is refused")
				}
				if result, _, _ := goes(t, through, a); result.Outcome != smtptalk.Delivered || through.Shut(a) != nil {
					t.Errorf("with another password it comes to %+v, and shut is %v", result, through.Shut(a))
				}
			})
		})
	}
}

// A RELAY THAT CAN'T BE REACHED KEEPS NOBODY WAITING FOR LONG, and is asked again by the next who
// comes: nothing gets locked by that.
func TestARelayThatIsAway(t *testing.T) {
	for name, c := range map[string]struct {
		dial func(context.Context, string) (net.Conn, error)
		took time.Duration
		want smtptalk.Why
	}{
		"nobody listens":         {func(context.Context, string) (net.Conn, error) { return nil, errRefused }, 0, smtptalk.WhyAway},
		"there is no such name":  {func(context.Context, string) (net.Conn, error) { return nil, &net.DNSError{IsNotFound: true} }, 0, smtptalk.WhyNoHost},
		"nobody knows the name":  {func(context.Context, string) (net.Conn, error) { return nil, &net.DNSError{IsTimeout: true} }, 0, smtptalk.WhyAway},
		"it says nothing":        {(&relay{peer: peer{"greeting": quiet}}).dial, time.Minute, smtptalk.WhyAway},
		"no connection comes up": {func(ctx context.Context, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }, time.Minute, smtptalk.WhyAway},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, a := certified(t, nil)
				dialled := 0
				through := &mailout.Relay{Carrier: carries{}, Dial: func(ctx context.Context, address string) (net.Conn, error) {
					dialled++ // one at a time
					return c.dial(ctx, address)
				}}
				began := time.Now()
				var all sync.WaitGroup
				for range 8 {
					all.Go(func() {
						if _, why, _ := goes(t, through, a); why != c.want {
							t.Errorf("nothing is sent because of %q, want %s", why, c.want)
						}
					})
				}
				all.Wait()
				if took := time.Since(began); took > c.took+5*time.Second || dialled != 1 {
					t.Errorf("eight of them took %v and %d connections, want %v and one", took, dialled, c.took)
				}
				if no := through.Shut(a); no == nil || no.Why != c.want {
					t.Errorf("nothing is sent because of %v, want %s", no, c.want)
				}
				time.Sleep(time.Millisecond)
				goes(t, through, a)
				if dialled != 2 {
					t.Errorf("the next one makes it %d connections, want two", dialled)
				}
			})
		})
	}
}

// WITHOUT A PASSWORD NOBODY IS VISITED, as while nothing answers for the reference to it.
func TestNoAccountIsNoVisit(t *testing.T) {
	r, a := certified(t, nil)
	through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
	for _, without := range []func(*mailout.Account){func(a *mailout.Account) { a.User = "" }, func(a *mailout.Account) { a.Password = "" }} {
		a := a
		without(&a)
		if _, why, _ := goes(t, through, a); why != smtptalk.WhyAccount || len(r.dialled) > 0 {
			t.Errorf("nothing is sent because of %q, and %q was dialled", why, r.dialled)
		}
	}
}

// WHAT THE RELAY SAYS OF THE RECEIVER AND OF THE EMAIL ENDS THAT EMAIL as another server's word
// does, and says nothing about the account. A no to the sender is the other way round: it is
// about what the company may send there, so the email waits and nothing else is sent. Many say it
// only when they hear the receiver, and then the company's own postmaster hears it as well, unless
// nobody has that address there. A no to DATA, before a byte of the email, is about the account too.
//
// Mutation: end the email at a no to its sender, at either place, at one to DATA, or where nobody can
// say whom the no was about, shut the relay for one to a receiver, or for an email without a sender.
func TestWhatARelaySaysOfAnEmail(t *testing.T) {
	const postmaster = "RCPT TO:<postmaster@agents.example.com>"
	atRcpt := smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 553, Enhanced: "5.7.1"}
	sender := smtptalk.NoLogin{Why: smtptalk.WhySender, Code: 553, Enhanced: "5.7.1"}
	noMore := smtptalk.NoLogin{Why: smtptalk.WhyNoEmail, Code: 550, Enhanced: "5.4.5"}
	for name, c := range map[string]struct {
		says   peer
		nobody bool            // whether the email has no return address
		want   smtptalk.Result // without its text
		dead   bool
		shut   smtptalk.NoLogin
		logins int
	}{
		"no such address": {says: peer{"RCPT": "550 5.1.1 no"}, dead: true, logins: 1,
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550, Enhanced: "5.1.1"}},
		"not this email": {says: peer{"text": "554 5.7.1 no"}, logins: 1,
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMessage, Code: 554, Enhanced: "5.7.1"}},
		"later":                     {says: peer{"RCPT": "451 4.7.1 no"}, logins: 1, want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepRcpt, Code: 451, Enhanced: "4.7.1"}},
		"no word at its end":        {says: peer{"text": "-"}, logins: 1, want: smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}},
		"not from there":            {says: peer{"MAIL": "553 5.7.1 not yours"}, logins: 1, shut: sender},
		"not from there, said late": {says: peer{"RCPT": "553 5.7.1 not yours"}, logins: 2, shut: sender},
		"no more for now":           {says: peer{"DATA": "550 5.4.5 no more today"}, logins: 1, shut: noMore},
		"no more, from nobody":      {says: peer{"DATA": "550 5.4.5 no more today"}, nobody: true, logins: 1, shut: noMore},
		"no such address, said late": {says: peer{"DATA": "550 5.1.1 no"}, dead: true, logins: 1,
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepData, Code: 550, Enhanced: "5.1.1"}},
		"not to them":                    {says: peer{"RCPT": "553 5.7.1 no", postmaster: "250 ok"}, logins: 2, want: atRcpt},
		"not to them, and no postmaster": {says: peer{"RCPT": "553 5.7.1 no", postmaster: "550 5.1.1 who"}, logins: 2, want: atRcpt},
		"nobody can say from whom":       {says: peer{"RCPT": "553 5.7.1 no", postmaster: "-"}, logins: 2, shut: smtptalk.NoLogin{Why: smtptalk.WhyAway}},
		"not from nobody": {says: peer{"MAIL": "553 5.7.1 from whom"}, nobody: true, logins: 1,
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMail, Code: 553, Enhanced: "5.7.1"}},
		"not from nobody, said late": {says: peer{"RCPT": "553 5.7.1 from whom"}, nobody: true, logins: 1, want: atRcpt},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, a := certified(t, nil)
				for word, answer := range c.says {
					r.peer[word] = answer
				}
				through, d := &mailout.Relay{Carrier: carries{}, Dial: r.dial}, envelope("tom@customer.example")
				if c.nobody {
					d.From = mailtext.Address{}
				}
				result, err := through.Try(t.Context(), a, d, []byte(signedText), func(context.Context) error { return nil })
				shut := c.shut != (smtptalk.NoLogin{})
				if result.Text = ""; result != c.want || result.NoSuchAddress() != c.dead || (err != nil) != shut {
					t.Errorf("it comes to %+v, %v, want %+v", result, err, c.want)
				}
				if no := through.Shut(a); (no != nil) != shut || shut && *no != c.shut {
					t.Errorf("nothing is sent because of %v, want %+v", no, c.shut)
				}
				if n := r.said(login); n != c.logins {
					t.Errorf("there were %d logins, want %d", n, c.logins)
				}
			})
		})
	}
}

// A SENDER THAT THE RELAY REFUSED IS THE ONE THAT IT IS ASKED ABOUT AGAIN, also when it was away
// in between. Many take an address of the company's that somebody has confirmed there and no other
// one, so with any other sender a check would say that all is well, each minute, and each email
// would hear a no.
//
// Mutation: ask with the address that a check comes with, or forget the sender once the relay is away.
func TestARefusedSenderIsAskedAboutAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, a := certified(t, nil)
		through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
		check := func(want smtptalk.Why) {
			t.Helper()
			err := through.Check(t.Context(), a, "mx.agents.example.com", address("postmaster@agents.example.com"))
			if no, is := errors.AsType[*smtptalk.NoLogin](err); is != (want != "") || is && no.Why != want || (through.Shut(a) != nil) != is {
				t.Errorf("a check says %v, and shut is %v, want %q", err, through.Shut(a), want)
			}
			time.Sleep(time.Minute)
			synctest.Wait() // for the talk to be over
		}
		check("")
		r.peer["MAIL"] = "550 5.7.1 confirm that address first"
		if _, why, _ := goes(t, through, a); why != smtptalk.WhySender {
			t.Fatalf("premise: nothing is sent because of %q", why)
		}
		time.Sleep(time.Second) // whoever comes at the same moment has the same answer
		synctest.Wait()
		check(smtptalk.WhySender)
		r.peer["greeting"] = "421 4.3.2 later"
		check(smtptalk.WhyLater)
		delete(r.peer, "greeting")
		delete(r.peer, "MAIL")
		check("")
		check("")
		asked := []int{r.said("MAIL FROM:<postmaster@agents.example.com>"), r.said("MAIL FROM:<" + envelope("tom@customer.example").From.String() + ">")}
		if want := []int{2, 3}; !slices.Equal(asked, want) { // the second time once by the email, and twice by checks
			t.Errorf("asked about the postmaster and about the sender %d times, want %d", asked, want)
		}
	})
}

// WHAT A RELAY HAS AGAINST A MAIL DOMAIN IS NO WORD ABOUT THE NEXT ONE. Somebody who gives the agents
// another domain, since the relay takes none of the first, has sending go on with the next check.
//
// Mutation: ask about the last refused sender whatever its domain is.
func TestAnotherMailDomainIsAskedAboutAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, a := certified(t, nil)
		through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
		r.peer["MAIL FROM:<"+envelope("tom@customer.example").From.String()+">"] = "550 5.7.1 not yours"
		if _, why, _ := goes(t, through, a); why != smtptalk.WhySender {
			t.Fatalf("premise: nothing is sent because of %q", why)
		}
		time.Sleep(time.Minute)
		synctest.Wait() // for the talk to be over
		if err := through.Check(t.Context(), a, "mx.agents.example.com", address("postmaster@other.example")); err != nil || through.Shut(a) != nil {
			t.Errorf("a check with another domain says %v, and shut is %v", err, through.Shut(a))
		}
	})
}

// AN ACCOUNT THAT HAS SENT ALL IT MAY LOSES NO EMAIL, AND SOMEBODY HEARS OF IT. A relay says so at DATA,
// where no check ever comes. So that no stands for ten minutes whoever asks, and then the next
// email finds out whether it is over.
//
// Mutation: have a check take it back before that, or never.
func TestAnAccountThatHasSentAllItMay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, a := certified(t, nil)
		through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
		r.peer["DATA"] = "550 5.4.5 no more today"
		check := func(want smtptalk.Why) {
			t.Helper()
			err := through.Check(t.Context(), a, "mx.agents.example.com", address("postmaster@agents.example.com"))
			if no, is := errors.AsType[*smtptalk.NoLogin](err); is != (want != "") || is && no.Why != want || (through.Shut(a) != nil) != is {
				t.Errorf("a check says %v, and shut is %v, want %q", err, through.Shut(a), want)
			}
			synctest.Wait() // for the talk to be over
		}
		for day := range 3 {
			if _, why, _ := goes(t, through, a); why != smtptalk.WhyNoEmail || r.said("DATA") != day+1 {
				t.Errorf("nothing is sent because of %q, and the relay heard of %d emails, want %d", why, r.said("DATA"), day+1)
			}
			time.Sleep(10*time.Minute - time.Millisecond)
			check(smtptalk.WhyNoEmail)
			time.Sleep(time.Millisecond)
			check("")
		}
		delete(r.peer, "DATA")
		if result, _, _ := goes(t, through, a); result.Outcome != smtptalk.Delivered {
			t.Errorf("once it takes emails again one comes to %+v", result)
		}
	})
}

// A CHECK SENDS NOTHING, and a relay is one that emails go to again once a check went well.
func TestACheckOfTheRelaySendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, a := certified(t, nil)
		through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
		r.peer["greeting"] = "421 4.3.2 later"
		goes(t, through, a)
		if no := through.Shut(a); no == nil || no.Why != smtptalk.WhyLater || no.Code != 421 {
			t.Errorf("nothing is sent because of %v", no)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait() // for the talk to be over
		delete(r.peer, "greeting")
		if err := through.Check(t.Context(), a, "mx.agents.example.com", address("a@agents.example.com")); err != nil || through.Shut(a) != nil {
			t.Errorf("a check says %v, and shut is %v", err, through.Shut(a))
		}
		synctest.Wait()
		if r.said("MAIL FROM:<a@agents.example.com>") != 1 || r.said("RCPT TO:<a@agents.example.com>") != 1 || r.said("DATA") != 0 || len(r.arrived) > 0 {
			t.Errorf("the relay heard %q", r.lines)
		}
	})
}

// WHO GIVES UP WAITING HAS LEARNED NOTHING OF THE RELAY, so nothing is held against it: neither
// before the login nor behind it, where an email's receiver was refused and the relay is asked about
// its sender.
//
// Mutation: keep a no that was there because ctx was over.
func TestATryThatIsCutOffIsNoWordAboutTheRelay(t *testing.T) {
	const postmaster = "RCPT TO:<postmaster@agents.example.com>"
	for name, says := range map[string]peer{
		"before the login": {"greeting": quiet},
		"behind it":        {"RCPT": "553 5.7.1 no", postmaster: quiet},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, a := certified(t, nil)
				maps.Copy(r.peer, says)
				through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
				ctx, stop := context.WithTimeout(t.Context(), 30*time.Second) // less than the minute that the relay has
				defer stop()
				result, err := through.Try(ctx, a, envelope("tom@customer.example"), []byte(signedText), nil)
				if !errors.Is(err, context.DeadlineExceeded) || result != (smtptalk.Result{}) || through.Shut(a) != nil {
					t.Errorf("it comes to %+v, %v, and shut is %v", result, err, through.Shut(a))
				}
				if _, late := says[postmaster]; late && r.said(postmaster) != 1 {
					t.Errorf("premise: the relay heard %q", r.lines)
				}
			})
		})
	}
}

// A RELAY THAT FALLS SILENT BEHIND THE LOGIN IS AWAY AFTER A MINUTE, as one that says nothing at all.
// An answer has five by itself, and the email whose receiver was refused is claimed meanwhile.
//
// Mutation: ask without a time of its own.
func TestARelayThatFallsSilentBehindTheLogin(t *testing.T) {
	for _, word := range []string{"MAIL", "RCPT"} {
		synctest.Test(t, func(t *testing.T) {
			r, a := certified(t, nil)
			r.peer[word] = quiet
			through, began := &mailout.Relay{Carrier: carries{}, Dial: r.dial}, time.Now()
			err := through.Check(t.Context(), a, "mx.agents.example.com", address("postmaster@agents.example.com"))
			if no, is := errors.AsType[*smtptalk.NoLogin](err); !is || no.Why != smtptalk.WhyAway || through.Shut(a) == nil {
				t.Errorf("at %s a check says %v, and shut is %v", word, err, through.Shut(a))
			}
			if took := time.Since(began); took < time.Minute || took > time.Minute+5*time.Second {
				t.Errorf("at %s it took %v, want a minute", word, took)
			}
		})
	}
}

// THE LAST BYTES WAIT FOR A YES HERE TOO, by the same gate as on the road ([mailout.Road.Try]).
func TestTheLastBytesWaitForAheadAtARelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, a := certified(t, nil)
		through, no := &mailout.Relay{Carrier: carries{}, Dial: r.dial}, errors.New("somebody else has it")
		result, err := through.Try(t.Context(), a, envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { return no })
		synctest.Wait()
		if !errors.Is(err, no) || result != (smtptalk.Result{}) || len(r.arrived) > 0 || through.Shut(a) != nil {
			t.Errorf("it comes to %+v, %v, there arrived %q, and shut is %v", result, err, r.arrived, through.Shut(a))
		}
	})
}
