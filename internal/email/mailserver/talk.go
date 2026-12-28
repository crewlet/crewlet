package mailserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/walled"
)

// talks is one talk inside the process that has all of them. It says nothing of how that ended,
// since nothing it says is believed.
func talks(ctx context.Context, ch *walled.Channel, conn *net.TCPConn, with caller) {
	talk, end := context.WithCancel(ctx)
	defer end()
	d := &remote{ch: ch, answers: make(chan smtptalk.Answer, 1), gone: make(chan struct{})}
	go d.listen(context.WithoutCancel(ctx), end) // until the channel closes, which it does behind this
	s := smtptalk.Server{Name: with.Name, TLS: encryptions.of(with.Name)}
	_ = s.Serve(talk, conn, with.Client, d)
}

// remote is the door of a talk, inside the process: the engine's own is asked in its place, and
// gets the texts.
type remote struct {
	ch      *walled.Channel
	answers chan smtptalk.Answer // at most one, to the question that is asked
	gone    chan struct{}        // closed once the engine says nothing more
}

// listen hears the engine out, and ends the talk where that says so or has gone.
func (r *remote) listen(ctx context.Context, end context.CancelFunc) {
	defer close(r.gone)
	defer end()
	for {
		var said answering
		if r.ch.Receive(ctx, &said) != nil {
			return
		}
		if said.Answer == nil {
			end()
			continue // the last question may still have its answer
		}
		r.answers <- *said.Answer
	}
}

// ask has the engine answer a question, and has text go there behind it.
func (r *remote) ask(ctx context.Context, q talking, text io.Reader) smtptalk.Answer {
	// The end of ctx is said on the channel, which has to be whole for that. Everything here
	// ends once the engine takes nothing in any more, and text with the talk.
	ctx, waits := context.WithoutCancel(ctx), ctx.Done()
	err := r.ch.Send(ctx, q)
	if err == nil && text != nil {
		err = give(ctx, r.ch, text)
		var its *unread
		if errors.As(err, &its) {
			err = nil // it broke off, as the engine has heard by now
		}
	}
	for err == nil {
		select {
		case a := <-r.answers:
			return a
		case <-r.gone:
			return smtptalk.Answer{}
		case <-waits:
			waits = nil
			err = r.ch.Send(ctx, talking{What: notWaiting})
		}
	}
	return smtptalk.Answer{}
}

// Connect is asked before the connection comes here ([Server.Serve]).
func (*remote) Connect(context.Context, netip.Addr) smtptalk.Answer { return takes }

func (r *remote) Mail(ctx context.Context, e smtptalk.Envelope) smtptalk.Answer {
	return r.ask(ctx, talking{What: askedMail, Helo: e.Helo, Encryption: e.Encryption, Address: e.From}, nil)
}

func (r *remote) Rcpt(ctx context.Context, to mailtext.Address) smtptalk.Answer {
	return r.ask(ctx, talking{What: askedRcpt, Address: to}, nil)
}

func (r *remote) Message(ctx context.Context, _ smtptalk.Envelope, message io.Reader) smtptalk.Answer {
	return r.ask(ctx, talking{What: askedMessage}, message)
}

func (r *remote) Unheard(ctx context.Context) { r.ask(ctx, talking{What: askedUnheard}, nil) }

// encryptions are what this process encrypts its talks with, one for each name that its engine
// has it answer by. That is one, unless the company changes its settings meanwhile.
var encryptions encryption

type encryption struct {
	mu sync.Mutex
	by map[string]*tls.Config
}

func (e *encryption) of(name string) *tls.Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	is := e.by[name]
	if is == nil {
		is = insecure(sync.OnceValues(func() (*tls.Certificate, error) { return certificate(name) }))
		if e.by == nil {
			e.by = map[string]*tls.Config{}
		}
		e.by[name] = is
	}
	return is
}

// insecure is the TLS of a server that takes the same email in the clear, which is worse than
// anything here (RFC 7435, RFC 9325 section 5.2): whoever knows no better than an old version or
// cipher gets that one, as with Postfix (smtpd_tls_protocols). It is the other half of what
// [smtptalk.Deliver] does.
func insecure(own func() (*tls.Certificate, error)) *tls.Config {
	is := &tls.Config{MinVersion: tls.VersionTLS10, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return own() }}
	for _, suite := range slices.Concat(tls.CipherSuites(), tls.InsecureCipherSuites()) {
		is.CipherSuites = append(is.CipherSuites, suite.ID)
	}
	return is
}

// certificateTime is longer than any process lives. Nobody looks at it: who would check the
// certificate goes by a record in the DNS (RFC 7672, RFC 8461), which the company has none of.
const certificateTime = 10 * 365 * 24 * time.Hour

// certificate is one that this process makes for itself, WITH A KEY THAT IS NOWHERE ELSE and
// goes with it. So nothing of the engine's has to come in here, and the engine signs nothing for
// whoever gets in. It is made for the first who encrypts, which takes a tenth of a second.
//
// An RSA key is the one that every mail server knows, and some old ones know nothing else. 2,048
// bits are the least that are still taken everywhere (RFC 9325 section 4.5).
func certificate(name string) (*tls.Certificate, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	is := &x509.Certificate{
		Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.Add(certificateTime), // for a clock that is a day behind
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, is, is, key.Public(), key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
