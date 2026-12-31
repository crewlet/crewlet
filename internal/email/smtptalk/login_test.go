package smtptalk

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// certified is what a relay encrypts with, and the authority that signed its certificate, which
// is for smtp.example.net unless change makes another of it.
func certified(t testing.TB, change func(*x509.Certificate)) (*tls.Config, *x509.CertPool) {
	t.Helper()
	signs, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authority := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "An authority"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(48 * time.Hour), KeyUsage: x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "A relay"}, DNSNames: []string{"smtp.example.net"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if change != nil {
		change(leaf)
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, authority, signs.Public(), signs)
	if err != nil {
		t.Fatal(err)
	}
	own, err := x509.CreateCertificate(rand.Reader, authority, authority, signs.Public(), signs)
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := x509.ParseCertificate(own)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(trusted)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: signs}}}, roots
}

// The company's login in these tests, and how PLAIN and LOGIN say it.
const (
	theUser, thePassword = "crewlet", "correct horse"
	plainly              = "AUTH PLAIN AGNyZXdsZXQAY29ycmVjdCBob3JzZQ=="
	theUser64, thePass64 = "Y3Jld2xldA==", "Y29ycmVjdCBob3JzZQ=="
)

// entering is one LogIn under way in a bubble, seen from the relay.
type entering struct {
	*dialog
	raw    *overheard
	stop   context.CancelFunc
	done   chan struct{}
	conn   net.Conn
	err    error
	refuse bool // it wanted no encryption with this relay
}

func enter(t *testing.T, account Account) *entering {
	near, conn := net.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	raw := &overheard{Conn: conn}
	e := &entering{dialog: newDialog(t, raw), raw: raw, stop: stop, done: make(chan struct{})}
	go func() {
		defer close(e.done)
		e.conn, e.err = LogIn(ctx, near, "crewlet.example", account)
	}()
	t.Cleanup(func() { stop(); _ = conn.Close() })
	return e
}

// overheard is a connection that keeps what came in over it, as it came.
type overheard struct {
	net.Conn
	all bytes.Buffer
}

func (o *overheard) Read(p []byte) (int, error) {
	count, err := o.Conn.Read(p)
	o.all.Write(p[:count])
	return count, err
}

// play goes through a script from the relay's side: "S: " is what it says, "C: " the whole of the
// next line that it hears, "TLS" the handshake, "HELLO" the client's part of one that has no
// other, and "END" the end of the connection.
func (e *entering) play(config *tls.Config, script ...string) {
	e.t.Helper()
	for _, line := range script {
		switch {
		case line == "END":
			_ = e.dialog.conn.Close()
		case line == "TLS":
			encrypted := tls.Server(e.dialog.conn, config)
			e.refuse = encrypted.HandshakeContext(e.t.Context()) != nil
			e.dialog = newDialog(e.t, encrypted)
			if e.refuse {
				return
			}
		case line == "HELLO":
			var head [5]byte
			if _, err := io.ReadFull(e.in, head[:]); err != nil || head[0] != 22 {
				e.t.Fatalf("it begins %x (%v), want a handshake", head, err)
			}
			if _, err := io.CopyN(io.Discard, e.in, int64(head[3])<<8|int64(head[4])); err != nil {
				e.t.Fatal(err)
			}
		case strings.HasPrefix(line, "S: "):
			e.says(line[3:])
		default:
			e.hears(strings.TrimPrefix(line, "C: ") + "\r\n")
		}
	}
}

// ended is why there was no login, once the relay has heard the client out.
func (e *entering) ended() NoLogin {
	e.t.Helper()
	if rest, _ := io.ReadAll(e.in); len(rest) > 0 && !e.refuse {
		e.t.Errorf("it says %.200q as well", rest)
	}
	<-e.done
	why, is := errors.AsType[*NoLogin](e.err)
	if !is || e.conn != nil {
		e.t.Fatalf("LogIn gives %v and %v, want no login", e.conn, e.err)
	}
	return *why
}

// The talk of a relay up to its login, at port 587 and at 465.
var (
	atHello = []string{"S: 220 smtp.example.net", "C: EHLO crewlet.example", "S: 250-smtp.example.net", "S: 250 STARTTLS", "C: STARTTLS", "S: 220 Go ahead", "TLS",
		"C: EHLO crewlet.example", "S: 250-smtp.example.net"}
	atOnce = []string{"TLS", "S: 220 smtp.example.net", "C: EHLO crewlet.example", "S: 250-smtp.example.net"}
)

func script(parts ...any) (all []string) {
	for _, part := range parts {
		switch part := part.(type) {
		case string:
			all = append(all, part)
		case []string:
			all = append(all, part...)
		}
	}
	return all
}

// A LOGIN IS THERE ONCE THE RELAY HAS SHOWN ITS CERTIFICATE AND TAKEN THE PASSWORD, at either kind
// of port and by either way to say it, and the email goes over the very connection: nothing is
// said between the two.
func TestALoginAndTheEmailBehindIt(t *testing.T) {
	long := strings.Repeat("k", 400)
	longer := base64.StdEncoding.EncodeToString([]byte("\x00" + theUser + "\x00" + long))
	for name, test := range map[string]struct {
		once     bool
		password string
		script   []string
	}{
		"port 587":                {false, "", script(atHello, "S: 250 AUTH LOGIN PLAIN XOAUTH2", "C: "+plainly, "S: 235 2.7.0 OK")},
		"port 465":                {true, "", script(atOnce, "S: 250 AUTH PLAIN", "C: "+plainly, "S: 235 OK")},
		"by LOGIN":                {false, "", script(atHello, "S: 250 auth login", "C: AUTH LOGIN", "S: 334 VXNlcm5hbWU6", "C: "+theUser64, "S: 334 UGFzc3dvcmQ6", "C: "+thePass64, "S: 235 OK")},
		"a password for no line":  {true, long, script(atOnce, "S: 250 AUTH PLAIN", "C: AUTH PLAIN", "S: 334 ", "C: "+longer, "S: 235 OK")},
		"an offer on many a line": {true, "", script(atOnce, "S: 250-SIZE 1000", "S: 250-AUTH CRAM-MD5", "S: 250-AUTH PLAIN", "S: 250 HELP", "C: "+plainly, "S: 235 OK")},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				config, roots := certified(t, nil)
				password := thePassword
				if test.password != "" {
					password = test.password
				}
				e := enter(t, Account{Host: "SMTP.example.net", AtOnce: test.once, User: theUser, Password: password, Roots: roots})
				e.play(config, test.script...)
				<-e.done
				if e.err != nil {
					t.Fatalf("LogIn: %v", e.err)
				}
				letter := hello(t)
				letter.Ready = true
				sent := make(chan Result, 1)
				go func() {
					result, err := Deliver(t.Context(), e.conn, letter)
					if err != nil {
						t.Errorf("Deliver: %v", err)
					}
					sent <- result
				}()
				e.play(nil, "C: MAIL FROM:<maya@crewlet.example>", "S: 250 OK", "C: RCPT TO:<ann@client.example>", "S: 250 OK", "C: DATA", "S: 354 Go on",
					"C: Subject: x", "C: ", "C: Hello.", "C: .", "S: 250 Taken", "C: QUIT", "END")
				if got, want := <-sent, (Result{Outcome: Delivered, Step: StepMessage, Code: 250, Text: "Taken"}); got != want {
					t.Errorf("Deliver gives %+v, want %+v", got, want)
				}
			})
		})
	}
}

// THE TIME THAT A LOGIN HAS IS OVER WITH IT, since whoever carries the email over the connection sets
// no other: what is left of it would cut the email off, and nobody knew then whether it arrived.
//
// Mutation: leave the last deadline on the connection.
func TestALoginLeavesNoDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		config, roots := certified(t, nil)
		e := enter(t, Account{Host: "smtp.example.net", User: theUser, Password: thePassword, Roots: roots})
		e.play(config, script(atHello, "S: 250 AUTH PLAIN", "C: "+plainly, "S: 235 OK")...)
		if <-e.done; e.err != nil {
			t.Fatalf("LogIn: %v", e.err)
		}
		time.Sleep(commandTime + time.Second)
		over := make(chan error, 1)
		go func() {
			defer func() { _ = e.conn.Close() }()
			_, said := io.WriteString(e.conn, "NOOP\r\n")
			_, heard := io.ReadFull(e.conn, make([]byte, len("250 OK\r\n")))
			over <- errors.Join(said, heard)
		}()
		e.play(nil, "C: NOOP", "S: 250 OK")
		if err := <-over; err != nil {
			t.Errorf("once the login's time is over: %v", err)
		}
	})
}

// NOTHING OF THE LOGIN IS SAID BEFORE A CERTIFICATE THAT IS FOR THE RELAY'S OWN NAME, whatever
// stands in the way of one, and the reason names it. What the relay hears is a hello and no more.
//
// Mutation: InsecureSkipVerify in trust; go on where STARTTLS is not offered, or taken back.
func TestNoPasswordBeforeTheCertificate(t *testing.T) {
	clear := []string{"S: 220 smtp.example.net", "C: EHLO crewlet.example", "S: 250-smtp.example.net"}
	asked := script(clear, "S: 250-AUTH PLAIN LOGIN", "S: 250 STARTTLS", "C: STARTTLS")
	at := func(why Why, code int, enhanced string) NoLogin {
		return NoLogin{Why: why, Code: code, Enhanced: enhanced}
	}
	for name, test := range map[string]struct {
		change func(*x509.Certificate, *tls.Config)
		none   bool // no authority is known
		once   bool
		script []string
		want   NoLogin
	}{
		"for another name":            {change: func(c *x509.Certificate, _ *tls.Config) { c.DNSNames = []string{"smtp.example.com"} }, script: atHello, want: at(WhyName, 0, "")},
		"for another name, port 465":  {change: func(c *x509.Certificate, _ *tls.Config) { c.DNSNames = []string{"mail.example.net"} }, once: true, script: atOnce, want: at(WhyName, 0, "")},
		"for its name in another way": {change: func(c *x509.Certificate, _ *tls.Config) { c.DNSNames, c.Subject.CommonName = nil, "smtp.example.net" }, script: atHello, want: at(WhyName, 0, "")},
		"signed by nobody known":      {none: true, script: atHello, want: at(WhyAuthority, 0, "")},
		"its time is over":            {change: func(c *x509.Certificate, _ *tls.Config) { c.NotAfter = time.Now().Add(-time.Minute) }, script: atHello, want: at(WhyTime, 0, "")},
		"its time has not come":       {change: func(c *x509.Certificate, _ *tls.Config) { c.NotBefore = time.Now().Add(time.Minute) }, script: atHello, want: at(WhyTime, 0, "")},
		"not for a server": {change: func(c *x509.Certificate, _ *tls.Config) {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		},
			script: atHello, want: at(WhyCertificate, 0, "")},
		"an old encryption": {change: func(_ *x509.Certificate, c *tls.Config) {
			c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS11
		},
			script: atHello, want: at(WhyHandshake, 0, "")},
		"none is offered":             {script: script(clear, "S: 250 AUTH PLAIN LOGIN", "C: QUIT"), want: at(WhyClear, 0, "")},
		"it has no EHLO":              {script: []string{"S: 220 a", "C: EHLO crewlet.example", "S: 502 What", "C: HELO crewlet.example", "S: 250 a", "C: QUIT"}, want: at(WhyClear, 0, "")},
		"it takes back its offer":     {script: script(asked, "S: 502 5.5.1 No", "C: QUIT"), want: at(WhyClear, 502, "5.5.1")},
		"none for now":                {script: script(asked, "S: 454 4.7.0 Later", "C: QUIT"), want: at(WhyLater, 454, "4.7.0")},
		"no handshake":                {script: script(asked, "S: 220 Go ahead", "HELLO", "S: 235 Welcome"), want: at(WhyHandshake, 0, "")},
		"it ends in the handshake":    {script: script(asked, "S: 220 Go ahead", "HELLO", "END"), want: at(WhyAway, 0, "")},
		"port 465 without encryption": {once: true, script: []string{"HELLO", "S: 220 smtp.example.net"}, want: at(WhyHandshake, 0, "")},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var also func(*tls.Config)
				config, roots := certified(t, func(c *x509.Certificate) {
					if test.change != nil {
						test.change(c, &tls.Config{})
						also = func(config *tls.Config) { test.change(&x509.Certificate{}, config) }
					}
				})
				if also != nil {
					also(config)
				}
				if test.none {
					roots = x509.NewCertPool()
				}
				e := enter(t, Account{Host: "smtp.example.net", AtOnce: test.once, User: theUser, Password: thePassword, Roots: roots})
				e.play(config, test.script...)
				if got := e.ended(); got != test.want {
					t.Errorf("it is %+v, want %+v", got, test.want)
				}
				if slices.Contains(test.script, "TLS") && !e.refuse {
					t.Error("the relay has a connection that it can read")
				}
				if heard := e.raw.all.String(); strings.Contains(heard, "AUTH") || strings.Contains(heard, theUser64[:8]) {
					t.Errorf("the relay heard %q", heard)
				}
			})
		})
	}
}

// WHAT A RELAY OFFERED IN THE CLEAR IS FORGOTTEN: whoever sits on the way can write there that it
// takes a password. And its own no to a login is told from everything else, since only that one
// has the settings to blame, and one that comes again and again has the account locked.
//
// Mutation: skip the hello behind the handshake; give 454 and 535 the same reason.
func TestWhyARelayTakesNoLogin(t *testing.T) {
	at := func(why Why, code int, enhanced string) NoLogin {
		return NoLogin{Why: why, Code: code, Enhanced: enhanced}
	}
	login := script(atHello, "S: 250 AUTH PLAIN", "C: "+plainly)
	for name, test := range map[string]struct {
		script []string
		want   NoLogin
	}{
		"it dislikes our address":         {[]string{"S: 554 5.7.1 You are on a list", "C: QUIT"}, at(WhyUnwelcome, 554, "5.7.1")},
		"it is busy":                      {[]string{"S: 421 4.3.2 Later", "C: QUIT"}, at(WhyLater, 421, "4.3.2")},
		"it dislikes our name":            {[]string{"S: 220 a", "C: EHLO crewlet.example", "S: 550 No", "C: HELO crewlet.example", "S: 550 No", "C: QUIT"}, at(WhyUnwelcome, 550, "")},
		"it leaves":                       {[]string{"END"}, at(WhyAway, 0, "")},
		"it is no mail server":            {[]string{"S: HTTP/1.1 400 Bad Request"}, at(WhyAway, 0, "")},
		"no password, as offered in time": {script(atHello, "S: 250 AUTH XOAUTH2 CRAM-MD5", "C: QUIT"), at(WhyNoPassword, 0, "")},
		"nothing behind the handshake": {[]string{"S: 220 a", "C: EHLO crewlet.example", "S: 250-a", "S: 250-AUTH PLAIN", "S: 250 STARTTLS", "C: STARTTLS", "S: 220 Go ahead", "TLS",
			"C: EHLO crewlet.example", "S: 250 a", "C: QUIT"}, at(WhyNoPassword, 0, "")},
		"a wrong password":          {script(login, "S: 535 5.7.8 No", "C: QUIT"), at(WhyLogin, 535, "5.7.8")},
		"nobody can say":            {script(login, "S: 454 4.7.0 Later", "C: QUIT"), at(WhyLoginLater, 454, "4.7.0")},
		"it asks for something":     {script(login, "S: 334 ", "C: QUIT"), at(WhyAway, 0, "")},
		"it leaves with the login":  {script(login, "END"), at(WhyAway, 0, "")},
		"a yes and something else":  {script(login, "S: 235 OK\r\n250 OK"), at(WhyAway, 0, "")},
		"a wrong user, by LOGIN":    {script(atHello, "S: 250 AUTH LOGIN", "C: AUTH LOGIN", "S: 334 a", "C: "+theUser64, "S: 535 No", "C: QUIT"), at(WhyLogin, 535, "")},
		"no login is on by itself":  {script(atHello, "S: 250 AUTH LOGIN", "C: AUTH LOGIN", "S: 235 OK", "C: QUIT"), at(WhyAway, 0, "")},
		"a yes where it is no time": {script(atHello, "S: 250 AUTH LOGIN", "C: AUTH LOGIN", "S: 334 a", "C: "+theUser64, "S: 235 OK", "C: QUIT"), at(WhyAway, 0, "")},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				config, roots := certified(t, nil)
				e := enter(t, Account{Host: "smtp.example.net", User: theUser, Password: thePassword, Roots: roots})
				e.play(config, test.script...)
				if got := e.ended(); got != test.want {
					t.Errorf("it is %+v, want %+v", got, test.want)
				}
			})
		})
	}
}

// WHETHER A RELAY TAKES THE COMPANY'S OWN ADDRESSES SHOWS WITHOUT AN EMAIL: it is asked for one, from
// one of them for another, and none comes. Many have their no to the sender ready only once they
// hear a receiver. What one has against the receiver for the moment is no no, and neither is that
// nobody has that address there: it takes the company's emails all the same.
//
// Mutation: leave out the receiver, or take a later to it, or that there is none, for one to the company.
func TestWhetherARelayWantsTheSender(t *testing.T) {
	const mail, rcpt = "C: MAIL FROM:<r1@crewlet.example>", "C: RCPT TO:<postmaster@crewlet.example>"
	const quit, notYours = "C: QUIT", "S: 553 5.7.1 Not yours"
	sender := &NoLogin{Why: WhySender, Code: 553, Enhanced: "5.7.1"}
	for name, c := range map[string]struct {
		talk []string
		want *NoLogin
	}{
		"a yes":                {[]string{mail, "S: 250 OK", rcpt, "S: 250 OK", quit}, nil},
		"a no at once":         {[]string{mail, notYours, quit}, sender},
		"a no at the receiver": {[]string{mail, "S: 250 OK", rcpt, notYours, quit}, sender},
		"a later":              {[]string{mail, "S: 451 4.7.1 Later", quit}, &NoLogin{Why: WhyLater, Code: 451, Enhanced: "4.7.1"}},
		"a receiver for later": {[]string{mail, "S: 250 OK", rcpt, "S: 450 4.1.2 No such domain", quit}, nil},
		"no such receiver":     {[]string{mail, "S: 250 OK", rcpt, "S: 550 5.1.1 User unknown", quit}, nil},
		"no such sender":       {[]string{mail, "S: 550 5.1.1 User unknown", quit}, &NoLogin{Why: WhySender, Code: 550, Enhanced: "5.1.1"}},
		"no word":              {[]string{mail, "END"}, &NoLogin{Why: WhyAway}},
		"no word at the end":   {[]string{mail, "S: 250 OK", rcpt, "END"}, &NoLogin{Why: WhyAway}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				near, conn := net.Pipe()
				done := make(chan error, 1)
				go func() {
					done <- Offer(t.Context(), near, "crewlet.example", address(t, "r1@crewlet.example"), address(t, "postmaster@crewlet.example"))
				}()
				e := &entering{dialog: newDialog(t, conn)}
				e.play(nil, c.talk...)
				if rest, _ := io.ReadAll(e.in); len(rest) > 0 {
					t.Errorf("it says %q as well", rest)
				}
				err := <-done
				if got, is := errors.AsType[*NoLogin](err); is != (c.want != nil) || (err != nil) != is || is && *got != *c.want {
					t.Errorf("it is %v, want %+v", err, c.want)
				}
			})
		})
	}
}

// A LOGIN IS OVER WITH ITS CONTEXT, wherever the relay falls silent, and one that never says a word
// has five minutes, as every server does.
func TestALoginIsOverWithItsContext(t *testing.T) {
	for name, script := range map[string][]string{
		"at its greeting":     nil,
		"in the handshake":    script(atHello[:6], "HELLO"),
		"behind the password": script(atHello, "S: 250 AUTH PLAIN", "C: "+plainly),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				config, roots := certified(t, nil)
				e := enter(t, Account{Host: "smtp.example.net", User: theUser, Password: thePassword, Roots: roots})
				e.play(config, script...)
				synctest.Wait()
				start := time.Now()
				e.stop()
				if got := e.ended(); got.Why != WhyAway {
					t.Errorf("it is %+v, want %s", got, WhyAway)
				}
				if took := time.Since(start); took > 7*time.Second {
					t.Errorf("it went on for %v", took)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		e, start := enter(t, Account{Host: "smtp.example.net", User: theUser, Password: thePassword}), time.Now()
		if got := e.ended(); got.Why != WhyAway || time.Since(start) != commandTime {
			t.Errorf("a silent relay is %+v after %v", got, time.Since(start))
		}
	})
}

// AN ACCOUNT THAT CAN'T BE SAID IS SAID TO NOBODY: a NUL in a password would end it early, and
// have the rest of it stand for something else (RFC 4616 section 2).
func TestAnAccountThatCannotBeSaid(t *testing.T) {
	good := Account{Host: "smtp.example.net", User: theUser, Password: thePassword}
	for name, change := range map[string]func(*Account){
		"no name":               func(a *Account) { a.Host = "" },
		"a name with a port":    func(a *Account) { a.Host += ":587" },
		"no user":               func(a *Account) { a.User = "" },
		"no password":           func(a *Account) { a.Password = "" },
		"a NUL in the user":     func(a *Account) { a.User = "a\x00b" },
		"a NUL in the password": func(a *Account) { a.Password = "a\x00b" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				account := good
				change(&account)
				e := enter(t, account)
				<-e.done
				// NOT [ErrUnfit], by which an email would be given up that nothing is wrong with.
				if got := e.ended(); got != (NoLogin{Why: WhyAccount}) || errors.Is(e.err, ErrUnfit) {
					t.Errorf("it is %+v", got)
				}
			})
		})
	}
}

// AN ACCOUNT IS PRINTED WITHOUT ITS PASSWORD, by whatever way somebody prints it, and so is a login
// that failed.
func TestAnAccountIsPrintedWithoutItsPassword(t *testing.T) {
	account := Account{Host: "smtp.example.net", User: theUser, Password: thePassword}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("a login", "account", account, "why", &NoLogin{Why: WhyLogin, Code: 535})
	for _, text := range []string{fmt.Sprintf("%v %+v %#v %s", account, account, account, account), fmt.Sprintf("%+v", []Account{account}), logged.String()} {
		if strings.Contains(text, thePassword) || !strings.Contains(text, "smtp.example.net") {
			t.Errorf("it is printed as %s", text)
		}
	}
	if got := (&NoLogin{Why: WhyLogin, Code: 535, Enhanced: "5.7.8"}).Error(); got != "smtptalk: nothing can be sent through the relay: login (535 5.7.8)" {
		t.Errorf("a login that failed is %q", got)
	}
}

// FuzzLogIn has a relay that answers anything and never encrypts. It holds LogIn to THE LOGIN IS
// SAID TO NOBODY WHO HAS SHOWN NO CERTIFICATE, and to a reason of the closed set.
func FuzzLogIn(f *testing.F) {
	f.Add(false, []byte("220 a\r\n|250-b\r\n250-AUTH PLAIN LOGIN\r\n250 STARTTLS\r\n|220 c\r\n|250 d\r\n250 AUTH PLAIN\r\n|235 e\r\n"))
	f.Add(false, []byte("220 a\r\n|250-b\r\n250 AUTH PLAIN LOGIN\r\n|235 e\r\n"))
	f.Add(false, []byte("220 a\r\n|502 b\r\n|250-c\r\n250 AUTH LOGIN\r\n|334 d\r\n"))
	f.Add(true, []byte("\x16\x03\x03\x00\x04\x0e\x00\x00\x00|220 a\r\n|250 AUTH PLAIN\r\n"))
	f.Fuzz(func(t *testing.T, once bool, answers []byte) {
		if len(answers) > 8<<10 {
			return // the relay is a slow one
		}
		conn := &answering{answers: bytes.Split(answers, []byte("|"))}
		conn.Reader = conn
		got, err := LogIn(t.Context(), conn, "crewlet.example", Account{Host: "smtp.example.net", AtOnce: once, User: theUser, Password: thePassword})
		why, is := errors.AsType[*NoLogin](err)
		if !is || !why.Why.Valid() || got != nil {
			t.Fatalf("LogIn gives %v and %v", got, err)
		}
		if heard := conn.heard.String(); strings.Contains(heard, "AUTH") || strings.Contains(heard, thePassword) || strings.Contains(heard, theUser64[:8]) {
			t.Fatalf("the relay heard %q", heard)
		}
	})
}
