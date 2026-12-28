package mailout_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// relay is a mail server that takes email from its customers. Its answers are a [peer]'s, and what
// it says to EHLO depends on whether the talk is encrypted. It keeps what it heard.
type relay struct {
	peer
	clear, encrypted string // what it offers
	config           *tls.Config
	silent           bool // it takes connections, and says nothing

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

//fixedwait:bubble
func (r *relay) dial(_ context.Context, address string) (net.Conn, error) {
	r.mu.Lock()
	r.dialled = append(r.dialled, address)
	r.mu.Unlock()
	near, far := net.Pipe()
	go func() {
		defer func() { _ = far.Close() }()
		if r.silent {
			_, _ = io.Copy(io.Discard, far)
			return
		}
		r.serve(listening{far, r}, strings.HasSuffix(address, ":465"))
	}()
	return near, nil
}

func (r *relay) serve(conn net.Conn, encrypted bool) {
	secure := func() bool {
		secured := tls.Server(conn, r.config)
		conn = secured
		return secured.HandshakeContext(context.Background()) == nil
	}
	if encrypted && !secure() {
		return
	}
	in := bufio.NewReader(conn)
	say := func(answer string) bool {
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
		answer := r.says(word)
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

// goes is one try to send signedText through the relay, and whether its last bytes were asked for.
func goes(t *testing.T, through *mailout.Relay, a mailout.Account) (result smtptalk.Result, asked bool) {
	t.Helper()
	result, err := through.Try(t.Context(), a, envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { asked = true; return nil })
	if err != nil {
		t.Errorf("Try: %v", err)
	}
	return result, asked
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
				result, asked := goes(t, through, a)
				synctest.Wait()
				if result.Outcome != smtptalk.Delivered || !asked || through.Shut(a) != nil {
					t.Errorf("it comes to %+v, asked is %t, and shut is %v", result, asked, through.Shut(a))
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
				result, asked := goes(t, through, a)
				synctest.Wait()
				if result.Outcome != smtptalk.Later || asked || len(r.arrived) > 0 {
					t.Errorf("it comes to %+v, asked is %t, and there arrived %q", result, asked, r.arrived)
				}
				if no := through.Shut(a); no == nil || no.Why != c.want {
					t.Errorf("nothing is sent because of %v, want %s", no, c.want)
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
							if result, asked := goes(t, through, a); result.Outcome != smtptalk.Later || asked {
								t.Errorf("it comes to %+v, and asked is %t", result, asked)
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
				if result, _ := goes(t, through, a); result.Outcome != smtptalk.Delivered || through.Shut(a) != nil {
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
		"it says nothing":        {(&relay{silent: true}).dial, time.Minute, smtptalk.WhyAway},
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
						if result, asked := goes(t, through, a); result.Outcome != smtptalk.Later || asked {
							t.Errorf("it comes to %+v, and asked is %t", result, asked)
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

// WHAT THE RELAY SAYS OF THE RECEIVER AND OF THE EMAIL ENDS THAT EMAIL as another server's word
// does, and says nothing about the account. A no to the sender is the other way round: it is
// about what the company may send there, so the email waits and nothing else is sent.
func TestWhatARelaySaysOfAnEmail(t *testing.T) {
	for name, c := range map[string]struct {
		says peer
		want smtptalk.Result // without its text
		dead bool
		shut smtptalk.Why
	}{
		"no such address":    {says: peer{"RCPT": "550 5.1.1 no"}, dead: true, want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550, Enhanced: "5.1.1"}},
		"not this email":     {says: peer{"text": "554 5.7.1 no"}, want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMessage, Code: 554, Enhanced: "5.7.1"}},
		"later":              {says: peer{"RCPT": "451 4.7.1 no"}, want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepRcpt, Code: 451, Enhanced: "4.7.1"}},
		"no word at its end": {says: peer{"text": "-"}, want: smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}},
		"not from there": {says: peer{"MAIL": "553 5.7.1 not yours"}, shut: smtptalk.WhySender,
			want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMail, Code: 553, Enhanced: "5.7.1"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, a := certified(t, nil)
				for word, answer := range c.says {
					r.peer[word] = answer
				}
				through := &mailout.Relay{Carrier: carries{}, Dial: r.dial}
				result, _ := goes(t, through, a)
				if result.Text = ""; result != c.want || result.NoSuchAddress() != c.dead {
					t.Errorf("it comes to %+v, want %+v", result, c.want)
				}
				no, check := through.Shut(a), through.Check(t.Context(), a, "mx.agents.example.com", address("a@agents.example.com"))
				if (no != nil) != (c.shut != "") || no != nil && no.Why != c.shut || (check != nil) != (c.shut != "") {
					t.Errorf("nothing is sent because of %v, and a check says %v, want %q", no, check, c.shut)
				}
			})
		})
	}
}

// A CHECK SENDS NOTHING, and with it a relay that is well again is one that emails go to.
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
		if r.said("MAIL FROM:<a@agents.example.com>") != 1 || r.said("RCPT")+r.said("DATA") != 0 || len(r.arrived) > 0 {
			t.Errorf("the relay heard %q", r.lines)
		}
	})
}

// WHO GIVES UP WAITING HAS LEARNED NOTHING OF THE RELAY, so nothing is held against it.
func TestATryThatIsCutOffIsNoWordAboutTheRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a := certified(t, nil)
		through := &mailout.Relay{Carrier: carries{}, Dial: (&relay{silent: true}).dial}
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		result, err := through.Try(ctx, a, envelope("tom@customer.example"), []byte(signedText), nil)
		if !errors.Is(err, context.DeadlineExceeded) || result != (smtptalk.Result{}) || through.Shut(a) != nil {
			t.Errorf("it comes to %+v, %v, and shut is %v", result, err, through.Shut(a))
		}
	})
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
