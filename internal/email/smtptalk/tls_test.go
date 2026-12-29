package smtptalk

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// elsewhere is a private key that this side never has: it asks for each signature, as
// a process that is kept away from the key does.
type elsewhere struct {
	public crypto.PublicKey
	ask    chan<- question
}

type question struct {
	digest []byte
	opts   crypto.SignerOpts
	answer chan<- []byte
}

func (e elsewhere) Public() crypto.PublicKey { return e.public }

func (e elsewhere) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	answer := make(chan []byte)
	e.ask <- question{digest: digest, opts: opts, answer: answer}
	signature := <-answer
	if signature == nil {
		return nil, errors.New("no signature")
	}
	return signature, nil
}

// withKeyElsewhere is what a server encrypts with, for a certificate made here whose key
// answers from a goroutine of its own. It also returns how often it was asked.
func withKeyElsewhere(t testing.TB) (config *tls.Config, asked *atomic.Int64) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mx.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	ask, done := make(chan question), make(chan struct{})
	asked = &atomic.Int64{}
	go func() {
		defer close(done)
		for q := range ask {
			asked.Add(1)
			signature, signErr := key.Sign(rand.Reader, q.digest, q.opts)
			if signErr != nil {
				signature = nil
			}
			q.answer <- signature
		}
	}()
	t.Cleanup(func() { close(ask); <-done })
	config = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: elsewhere{public: key.Public(), ask: ask}}}}
	return config, asked
}

// dialog is a client that says a line and waits for the answer.
type dialog struct {
	t    testing.TB
	conn net.Conn
	in   *bufio.Reader
}

func newDialog(t testing.TB, conn net.Conn) *dialog {
	return &dialog{t: t, conn: conn, in: bufio.NewReader(conn)}
}

func (d *dialog) says(lines ...string) {
	d.t.Helper()
	if _, err := io.WriteString(d.conn, strings.Join(lines, "\r\n")+"\r\n"); err != nil {
		d.t.Fatalf("say %q: %v", lines, err)
	}
}

func (d *dialog) hears(want ...string) {
	d.t.Helper()
	for _, start := range want {
		line, err := d.in.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, start) {
			d.t.Fatalf("heard %q (%v), want %q", line, err, start)
		}
	}
}

// encrypts goes on over TLS, with these protocols in its hello.
func (d *dialog) encrypts(protocols ...string) *dialog {
	d.t.Helper()
	conn := tls.Client(d.conn, &tls.Config{InsecureSkipVerify: true, NextProtos: protocols})
	if err := conn.HandshakeContext(d.t.Context()); err != nil {
		d.t.Fatalf("the handshake: %v", err)
	}
	return newDialog(d.t, conn)
}

// encryptedTalk begins a talk in a bubble, and goes on with it over TLS.
func encryptedTalk(t *testing.T, door Door) (client *dialog, stop context.CancelFunc, done <-chan error) {
	t.Helper()
	config, _ := withKeyElsewhere(t)
	near, conn := net.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	server := &Server{Name: "mx.example.com", TLS: config}
	go func() { ended <- server.Serve(ctx, near, here, door) }()
	t.Cleanup(func() { stop(); _ = conn.Close() })
	client = newDialog(t, conn)
	client.hears("220 ")
	client.says("EHLO client.example")
	client.hears("250-", "250-", "250-", "250-", "250-STARTTLS", "250 ")
	client.says("STARTTLS")
	client.hears("220 ")
	return client.encrypts(), stop, ended
}

// TestEncryptionBeginsTheTalkAnew: nothing said in the clear counts behind STARTTLS but
// the limits, it is not offered twice, and the message is known to have come encrypted.
func TestEncryptionBeginsTheTalkAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		config, _ := withKeyElsewhere(t)
		door := &record{}
		near, conn := net.Pipe()
		done := make(chan error, 1)
		server := &Server{Name: "mx.example.com", TLS: config}
		go func() { done <- server.Serve(t.Context(), near, here, door) }()
		d := newDialog(t, conn)
		d.hears("220 ")
		d.says("STARTTLS")
		d.hears("503 5.5.1 Say EHLO first")
		d.says("EHLO other.example")
		d.hears("250-", "250-", "250-", "250-", "250-STARTTLS", "250 ENHANCEDSTATUSCODES")
		d.says("MAIL FROM:<eve@other.example>")
		d.hears("250 ")
		d.says("RCPT TO:<bo@mx.example.com>")
		d.hears("250 ")
		d.says("STARTTLS now")
		d.hears("501 ")
		d.says("STARTTLS")
		d.hears("220 2.0.0 ")

		d = d.encrypts()
		d.says("DATA")
		d.hears("503 ")
		d.says("MAIL FROM:<ann@client.example>")
		d.hears("503 5.5.1 Say EHLO first")
		d.says("EHLO client.example")
		d.hears("250-", "250-PIPELINING", "250-SIZE ", "250-8BITMIME", "250 ENHANCEDSTATUSCODES")
		d.says("STARTTLS")
		d.hears("503 5.5.1 This connection is encrypted already")
		d.says("MAIL FROM:<ann@client.example>")
		d.hears("250 ")
		d.says("RCPT TO:<maya@mx.example.com>")
		d.hears("250 ")
		d.says("DATA")
		d.hears("354 ")
		d.says("Subject: x", "", ".")
		d.hears("250 ")
		// Five commands led nowhere so far, two of them in the clear.
		for range 15 {
			d.says("NOOP")
			d.hears("250 ")
		}
		d.says("NOOP")
		d.hears("421 4.7.0 ")
		if _, err := d.in.ReadByte(); !errors.Is(err, io.EOF) {
			t.Errorf("behind the last word comes %v, want the end", err)
		}
		if err := <-done; err == nil {
			t.Error("Serve says that all went well")
		}
		envelope := door.mails[0].envelope
		if envelope.Helo != "client.example" || envelope.From.String() != "ann@client.example" || len(envelope.To) != 1 {
			t.Errorf("the envelope is %+v, want nothing of what was said in the clear", envelope)
		}
		agreed := d.conn.(*tls.Conn).ConnectionState()
		if want := "TLS 1.3 " + tls.CipherSuiteName(agreed.CipherSuite); envelope.Encryption != want {
			t.Errorf("the envelope says it was encrypted by %q, want %q", envelope.Encryption, want)
		}
		if line, _ := received(t, door.mails[0].text); !strings.Contains(line, " with ESMTPS; ") {
			t.Errorf("the Received line is %q, want it to say ESMTPS", line)
		}
	})
}

// TestNothingComesAlongWithSTARTTLS: a command in the clear that is answered under
// encryption was put there by whoever sits between the two servers (CVE-2011-0411).
func TestNothingComesAlongWithSTARTTLS(t *testing.T) {
	const injected = "EHLO eve.example\r\nMAIL FROM:<eve@other.example>\r\nRCPT TO:<maya@mx.example.com>\r\n"
	server := func(t *testing.T) *Server {
		config, _ := withKeyElsewhere(t)
		return &Server{Name: "mx.example.com", TLS: config}
	}
	for name, along := range map[string]string{"commands": injected, "one byte": "E", "an empty line": "\r\n"} {
		t.Run("in one piece/"+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				door := &record{}
				s := talking(t, server(t), door)
				s.lines("EHLO client.example")
				s.watched()
				s.hears("220 ", "250-", "250-", "250-", "250-", "250-STARTTLS", "250 ")
				s.says("STARTTLS\r\n" + along)
				s.hears("421 4.5.0 ")
				_ = s.ended()
				if len(door.asked) != 1 {
					t.Errorf("the door was asked %q, want nothing behind the greeting", door.asked)
				}
			})
		})
	}
	t.Run("a moment later", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			s := talking(t, server(t), door)
			s.lines("EHLO client.example")
			s.watched()
			s.hears("220 ", "250-", "250-", "250-", "250-", "250-STARTTLS", "250 ")
			s.lines("STARTTLS")
			s.watched()
			s.hears("220 ")
			s.says(injected)
			if err := s.ended(); !errors.Is(err, errNoTLS) {
				t.Errorf("Serve says %v, want that no encryption was agreed on", err)
			}
			if len(door.asked) != 1 {
				t.Errorf("the door was asked %q, want nothing behind the greeting", door.asked)
			}
		})
	})
}

// halting is a connection that sends each piece in two, and calls between in the middle.
type halting struct {
	net.Conn
	between func()
}

func (h *halting) Write(data []byte) (int, error) {
	count, err := h.Conn.Write(data[:len(data)/2])
	if err != nil {
		return count, err
	}
	h.between()
	rest, err := h.Conn.Write(data[len(data)/2:])
	return count + rest, err
}

// TestAnAnswerInTheMiddleOfAnEncryptedCommand: the watch on a client that waits for its
// answer ends anywhere in what the client sends next, and none of that is lost.
func TestAnAnswerInTheMiddleOfAnEncryptedCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		config, _ := withKeyElsewhere(t)
		thinks := make(chan struct{})
		door := &record{message: func(_ context.Context, _ Envelope, message io.Reader) Answer {
			_, _ = io.Copy(io.Discard, message)
			<-thinks
			return taken
		}}
		near, conn := net.Pipe()
		done := make(chan error, 1)
		server := &Server{Name: "mx.example.com", TLS: config}
		go func() { done <- server.Serve(t.Context(), near, here, door) }()
		d := newDialog(t, conn)
		d.hears("220 ")
		d.says("EHLO client.example")
		d.hears("250-", "250-", "250-", "250-", "250-STARTTLS", "250 ")
		d.says("STARTTLS")
		d.hears("220 ")
		halts := &halting{Conn: conn, between: func() {}}
		d.conn = halts
		d = d.encrypts()
		d.says("EHLO client.example")
		d.hears("250-", "250-", "250-", "250-", "250 ")
		d.says("MAIL FROM:<>")
		d.hears("250 ")
		d.says("RCPT TO:<maya@mx.example.com>")
		d.hears("250 ")
		d.says("DATA")
		d.hears("354 ")
		d.says("Subject: x", "", ".")
		synctest.Wait()
		halts.between = func() {
			close(thinks)
			synctest.Wait()
		}
		go func() { _, _ = io.WriteString(d.conn, "QUIT\r\n") }()
		d.hears("250 2.0.0 Taken", "221 ")
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
}

// TestAnEncryptedTalkEndsWithAWordToo: a wait that was cut short leaves TLS able to say
// why, whether the server stops or the client took too long.
func TestAnEncryptedTalkEndsWithAWordToo(t *testing.T) {
	for want, stops := range map[string]bool{"421 4.3.2 This server has to end the connection": true, "421 4.4.2 You took too long": false} {
		t.Run(want, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, stop, done := encryptedTalk(t, &record{})
				client.says("NOOP")
				client.hears("250 ")
				if stops {
					stop()
				}
				client.hears(want)
				if _, err := client.in.ReadByte(); !errors.Is(err, io.EOF) {
					t.Errorf("behind the last word comes %v, want the end", err)
				}
				if err := <-done; err == nil {
					t.Error("Serve says that all went well")
				}
			})
		})
	}
}

// TestTheLimitsHoldUnderEncryptionToo: 2,048 bytes for a command, and three minutes of
// silence in a message.
func TestTheLimitsHoldUnderEncryptionToo(t *testing.T) {
	t.Run("a command", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d, _, done := encryptedTalk(t, &record{})
			line := "NOOP " + strings.Repeat("x", 2048-len("NOOP \r\n"))
			d.says(line)
			d.hears("250 ")
			go func() { _, _ = io.WriteString(d.conn, line+"x\r\n") }() // not all of it is read
			d.hears("421 4.5.2 ")
			<-done
		})
	})
	t.Run("a message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d, _, done := encryptedTalk(t, &record{})
			for _, line := range []string{"HELO client.example", "MAIL FROM:<>", "RCPT TO:<maya@mx.example.com>"} {
				d.says(line)
				d.hears("250 ")
			}
			d.says("DATA")
			d.hears("354 ")
			start := time.Now()
			d.hears("421 4.4.2 You took too long")
			if took := time.Since(start); took != 3*time.Minute {
				t.Errorf("a client that is silent was waited for %v, want three minutes", took)
			}
			<-done
		})
	})
}

// TestAnEncryptedClientThatNeverReads holds a server that stops for two seconds with the
// 421, and for two more with the word that ends TLS, which would take five by itself.
func TestAnEncryptedClientThatNeverReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, stop, done := encryptedTalk(t, &record{})
		synctest.Wait()
		start := time.Now()
		stop()
		if err := <-done; !errors.Is(err, errGone) {
			t.Errorf("Serve says %v, want that the client is as good as gone", err)
		}
		if took := time.Since(start); took != 4*time.Second {
			t.Errorf("the talk went on for %v, want 4 seconds", took)
		}
	})
}

// TestAHandshakeEnds like any other wait: after five minutes, or with the server.
func TestAHandshakeEnds(t *testing.T) {
	for name, stopped := range map[string]bool{"after five minutes": false, "with the server": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				config, _ := withKeyElsewhere(t)
				s := talking(t, &Server{Name: "mx.example.com", TLS: config}, &record{})
				s.lines("EHLO client.example")
				s.watched()
				s.lines("STARTTLS")
				s.watched()
				s.hears("220 ", "250-", "250-", "250-", "250-", "250-", "250 ", "220 ")
				s.says("\x16\x03\x01") // the first bytes of a handshake
				time.Sleep(time.Minute)
				want := time.Minute
				if stopped {
					s.stop()
				} else {
					want = 5 * time.Minute
					time.Sleep(4 * time.Minute)
				}
				want += 3 * lookTime // in which the client was watched
				if err := s.ended(); !errors.Is(err, errNoTLS) || s.took != want {
					t.Errorf("the talk took %v and ended with %v, want %v and that no encryption was agreed on", s.took, err, want)
				}
			})
		})
	}
}

// TestSTARTTLSGivesNoMessagesBack: the ten of a connection are counted across it.
func TestSTARTTLSGivesNoMessagesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		config, _ := withKeyElsewhere(t)
		near, conn := net.Pipe()
		done := make(chan error, 1)
		server := &Server{Name: "mx.example.com", TLS: config}
		go func() { done <- server.Serve(t.Context(), near, here, &record{}) }()
		d := newDialog(t, conn)
		d.hears("220 ")
		messages := func(count int) {
			d.says("EHLO client.example")
			d.hears(slices.Repeat([]string{"250-"}, 4)...)
			for line := ""; !strings.HasPrefix(line, "250 "); {
				line, _ = d.in.ReadString('\n')
			}
			for range count {
				d.says("MAIL FROM:<>")
				d.hears("250 ")
				d.says("RSET")
				d.hears("250 ")
			}
		}
		messages(6)
		d.says("STARTTLS")
		d.hears("220 ")
		d = d.encrypts()
		messages(4)
		d.says("MAIL FROM:<>")
		d.hears("421 4.7.0 ")
		_ = conn.Close()
		<-done
	})
}
