package mailserver

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// relay is one that takes a login, and the account there.
type relay struct {
	account smtptalk.Account
	secure  func(net.Conn) net.Conn

	mu   sync.Mutex
	keys bytes.Buffer // what each connection is encrypted with, as the relay's side has it
}

// Write keeps a line of [tls.Config].KeyLogWriter.
func (r *relay) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keys.Write(p)
}

func anAccount(t testing.TB) *relay {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	of := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"smtp.example.net"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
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
	r := &relay{account: smtptalk.Account{Host: "smtp.example.net", User: rand.Text(), Password: rand.Text(), Roots: roots}}
	with := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, KeyLogWriter: r}
	r.secure = func(c net.Conn) net.Conn { return tls.Server(c, with) }
	return r
}

// loggedIn is a connection to the relay as the engine has it behind its login, and the relay.
func (r *relay) loggedIn(t testing.TB, answers map[string]string) (net.Conn, *far) {
	t.Helper()
	its, mine := connected(t)
	said := map[string]string{"EHLO": "250-smtp.example.net\r\n250-STARTTLS\r\n250 AUTH PLAIN", "AUTH": "235 welcome"}
	for word, answer := range answers {
		said[word] = answer
	}
	there := serves(mine, said, r.secure)
	c, err := smtptalk.LogIn(t.Context(), its, "out.example.com", r.account)
	if err != nil {
		t.Fatal(err)
	}
	return c, there
}

// THE PASSWORD OF THE RELAY AND WHAT THE CONNECTION TO IT IS ENCRYPTED WITH STAY IN THE ENGINE. It
// is looked for in all the memory of the real process while that has the email in its hands: who
// got into it could else send in the company's name for as long as the password holds.
//
// Mutation: hand the process the login in its order, or the connection to the relay itself.
func TestNoSecretEntersALockedProcess(t *testing.T) {
	r := anAccount(t)
	c, there := r.loggedIn(t, nil)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	wanted, over := make(chan struct{}), make(chan struct{})
	s := opened(t, Options{})
	d := smtptalk.Delivery{Name: "out.example.com", From: address(t, theirs+"@example.com"), To: address(t, "ann@example.org"), Message: lingering{wanted, ctx.Done()}}
	go func() {
		defer close(over)
		_, _ = s.Carry(ctx, c, d)
	}()
	<-wanted
	all := processes()
	if len(all) != 1 {
		t.Fatalf("there are the processes %v", all)
	}
	login := base64.StdEncoding.EncodeToString([]byte("\x00" + r.account.User + "\x00" + r.account.Password))
	secrets := map[string]bool{theirs: true, r.account.User: false, r.account.Password: false, login: false}
	r.mu.Lock()
	keys := strings.Fields(r.keys.String()) // a name, the connection's number and a key, each time
	r.mu.Unlock()
	for i := 2; i < len(keys); i += 3 {
		key, err := hex.DecodeString(keys[i])
		if err != nil {
			t.Fatal(err)
		}
		secrets[string(key)] = false
	}
	if len(secrets) < 6 {
		t.Fatalf("the relay's side has the keys %q, want those of both directions", keys)
	}
	for secret, want := range secrets {
		if has := remembers(t, all[0], secret); has != want {
			t.Errorf("that %x is in its memory is %t", secret, has)
		}
	}
	leave()
	<-over
	if heard := there.hears(); !strings.Contains(heard, "AUTH PLAIN "+login+"\r\n") {
		t.Errorf("the relay heard no login: %q", heard)
	}
}

// AN EMAIL ARRIVES AT A RELAY AS IT WAS WRITTEN, and what became of it is what the relay said: as
// at the receiver's own mail server, but that the talk had begun.
func TestADeliveryAtARelay(t *testing.T) {
	letter := "From: maya@agents.example.com\r\nSubject: Hello\r\n\r\n.a line with a dot\r\n" + strings.Repeat(strings.Repeat("x", 70)+"\r\n", 40_000)
	sent := strings.Replace(letter, "\r\n.a line", "\r\n..a line", 1) + ".\r\n"
	r := anAccount(t)
	for name, test := range map[string]struct {
		answers map[string]string
		want    smtptalk.Result
		arrives bool
	}{
		"it takes the email": {nil, smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250, Text: "yes", Encrypted: true}, true},
		"it wants no such sender": {map[string]string{"MAIL": "550 5.7.1 whose domain is that?"},
			smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMail, Code: 550, Enhanced: "5.7.1", Text: "whose domain is that?", Encrypted: true}, false},
		"it is busy": {map[string]string{".": "451 later"}, smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMessage, Code: 451, Text: "later", Encrypted: true}, true},
		"it leaves behind the last bytes": {map[string]string{".": leaves},
			smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage, Encrypted: true}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, there := r.loggedIn(t, test.answers)
			got, err := opened(t, Options{}).Carry(t.Context(), c, smtptalk.Delivery{Name: "out.example.com", From: address(t, "maya@agents.example.com"),
				To: address(t, "ann@example.org"), Message: strings.NewReader(letter)})
			if err != nil || got != test.want {
				t.Errorf("it comes to %+v, %v, want %+v", got, err, test.want)
			}
			heard := there.hears()
			if _, behind, _ := strings.Cut(heard, "\r\nAUTH PLAIN "); strings.Count(heard, "EHLO") != 2 || strings.Contains(behind, "EHLO") {
				t.Errorf("the relay heard %.300q, want two hellos, both before the login", heard)
			}
			if arrived := strings.Contains(heard, "DATA\r\n"+sent); arrived != test.arrives {
				t.Errorf("that it arrives as it was written is %t; the relay heard %d bytes, which begin %.300q", arrived, len(heard), heard)
			}
		})
	}
}

// AN EMAIL THAT NEVER GOT TO THE RELAY WHOLE GOES AGAIN, AND NOBODY SAYS THAT IT MAY HAVE ARRIVED,
// though its process had handed over all of it: there the last bytes were on their way through
// the engine.
//
// Mutation: leave out what the engine knows of it, in Carry.
func TestARelayThatLeavesInTheMiddle(t *testing.T) {
	r := anAccount(t)
	its, mine := connected(t)
	there := serves(mine, map[string]string{"EHLO": "250-smtp.example.net\r\n250-STARTTLS\r\n250 AUTH PLAIN", "AUTH": "235 welcome"}, r.secure)
	c, err := smtptalk.LogIn(t.Context(), its, "out.example.com", r.account)
	if err != nil {
		t.Fatal(err)
	}
	// It takes the talk up to DATA, and of the email nothing: its connection breaks there.
	broken := &breaks{Conn: c, at: "Subject: Hello"}
	got, err := opened(t, Options{}).Carry(t.Context(), broken, smtptalk.Delivery{Name: "out.example.com", To: address(t, "ann@example.org"),
		Message: strings.NewReader("Subject: Hello\r\n\r\nHello\r\n")})
	if want := (smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMessage, Encrypted: true}); err != nil || got != want {
		t.Errorf("it comes to %+v, %v, want %+v", got, err, want)
	}
	if heard := there.hears(); !strings.Contains(heard, "DATA\r\n") || strings.Contains(heard, "Hello") {
		t.Errorf("the relay heard %q", heard)
	}
}

// breaks is a connection that breaks with the write that has at in it.
type breaks struct {
	net.Conn
	at string
}

func (b *breaks) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(b.at)) {
		_ = b.Conn.Close()
		return 0, io.ErrClosedPipe
	}
	return b.Conn.Write(p)
}

// A RELAY THAT TAKES NOTHING ANY MORE HOLDS NOBODY UP: the last word has two seconds to be taken.
func TestARelayHasAMomentForTheLastWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		process, engine := net.Pipe()
		relay, deaf := net.Pipe()
		defer func() { _ = deaf.Close() }()
		j := join(pipe{engine}, relay)
		go func() { _, _ = io.WriteString(process, "QUIT\r\n"); _ = process.Close() }()
		synctest.Wait()
		began := time.Now()
		if took := j.end(); took || time.Since(began) != lastWords {
			t.Errorf("that it took all is %t, after %v, want no after %v", took, time.Since(began), lastWords)
		}
	})
}

// pipe is one end of a net.Pipe, which has no half of a direction to close.
type pipe struct{ net.Conn }

func (p pipe) CloseWrite() error { return p.Close() }
