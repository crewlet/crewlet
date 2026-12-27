package smtptalk

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestDeliverEncrypts where it is offered, and says so where no encryption came about:
// a server that takes back its offer is talked to in the clear, and one that fails in the
// middle is gone, so the caller needs a new connection.
func TestDeliverEncrypts(t *testing.T) {
	offer := []string{"S: 220 mx.client.example", "C: EHLO crewlet.example", "S: 250-mx.client.example", "S: 250-starttls", "S: 250 SIZE"}
	rest := upTo(".")[5:]
	asked := append(append([]string{}, offer...), "C: STARTTLS")
	t.Run("taken back", func(t *testing.T) {
		for _, no := range []string{"454 4.7.0 No TLS now", "502 5.5.1 No"} {
			script := append(append(append([]string{}, asked...), "S: "+no), rest...)
			got := respond(t, hello(t), append(script, "S: 250 OK", "C: QUIT")...)
			if got.Outcome != Delivered || got.Encrypted || got.EncryptionFailed {
				t.Errorf("Deliver gives %+v behind %q, want it delivered in the clear", got, no)
			}
		}
	})
	t.Run("not wanted", func(t *testing.T) {
		d := hello(t)
		d.Plain = true
		got := respond(t, d, append(append(append([]string{}, offer...), rest...), "S: 250 OK", "C: QUIT")...)
		if got.Outcome != Delivered || got.Encrypted {
			t.Errorf("Deliver gives %+v, want it delivered in the clear", got)
		}
	})
	t.Run("the server closes", func(t *testing.T) {
		got := respond(t, hello(t), append(append([]string{}, asked...), "S: 421 4.3.2 Closing", "C: QUIT")...)
		if want := (Result{Outcome: Later, Step: StepEncrypt, Code: 421, Enhanced: "4.3.2", Text: "Closing"}); got != want {
			t.Errorf("Deliver gives %+v, want %+v", got, want)
		}
	})
	t.Run("no answer that can be read", func(t *testing.T) {
		for _, line := range []string{"S: XXXX", "S: END"} {
			got := respond(t, hello(t), append(append([]string{}, asked...), line)...)
			if want := (Result{Outcome: Later, Step: StepEncrypt, EncryptionFailed: true}); got != want {
				t.Errorf("Deliver gives %+v behind %q, want %+v", got, line, want)
			}
		}
	})
	t.Run("offered by the name of the server only", func(t *testing.T) {
		got := respond(t, hello(t), append(append([]string{"S: 220-hi", "S: 220 STARTTLS", "C: EHLO crewlet.example", "S: 250-STARTTLS", "S: 250 SIZE"}, rest...), "S: 250 OK", "C: QUIT")...)
		if got.Outcome != Delivered {
			t.Errorf("Deliver gives %+v, want it delivered: neither the greeting nor a first line is an offer", got)
		}
	})
	for name, test := range map[string]struct {
		then func(*delivered) // behind the go-ahead
		wait time.Duration
		want Result
	}{
		"the handshake is none":       {then: func(d *delivered) { d.lines("250 OK") }, want: Result{EncryptionFailed: true}},
		"the connection ends in it":   {then: func(d *delivered) { _ = d.conn.Close() }, want: Result{EncryptionFailed: true}},
		"it takes five minutes":       {then: func(*delivered) {}, wait: 5 * time.Minute, want: Result{EncryptionFailed: true}},
		"the caller has no more time": {then: func(d *delivered) { d.stop() }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := delivering(t, hello(t))
				for _, line := range offer {
					if said, is := strings.CutPrefix(line, "S: "); is {
						d.lines(said)
					}
					synctest.Wait()
				}
				d.lines("220 Go ahead")
				synctest.Wait()
				test.then(d)
				time.Sleep(test.wait)
				test.want.Outcome, test.want.Step = Later, StepEncrypt
				if got := d.ended(); got != test.want {
					t.Errorf("Deliver gives %+v, want %+v", got, test.want)
				}
			})
		})
	}
}

// TestAnOldEncryptionIsTakenRatherThanNone: a server that has no other one would get the
// message in the clear at the next try. One that can do better is talked to in the best way.
func TestAnOldEncryptionIsTakenRatherThanNone(t *testing.T) {
	for want, change := range map[string]func(*tls.Config){
		"TLS 1.0 TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA": func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS10 },
		"TLS 1.2 TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256": func(c *tls.Config) {
			c.MaxVersion, c.CipherSuites = tls.VersionTLS12, []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256}
		},
		"TLS 1.3 ": func(*tls.Config) {},
	} {
		t.Run(want, func(t *testing.T) {
			config, _ := withKeyElsewhere(t)
			change(config)
			client, conn := loopback(t)
			door := &record{}
			done := make(chan error, 1)
			go func() { done <- (&Server{Name: "mx.example.com", TLS: config}).Serve(t.Context(), conn, here, door) }()
			got, err := Deliver(t.Context(), client, hello(t))
			if err != nil || got.Outcome != Delivered || !got.Encrypted {
				t.Fatalf("Deliver gives %+v and %v, want it delivered and encrypted", got, err)
			}
			<-done // well or not: Deliver waits for no answer to its QUIT
			if got := door.mails[0].envelope.Encryption; !strings.HasPrefix(got, want) {
				t.Errorf("it came encrypted by %q, want %q", got, want)
			}
		})
	}
}

// encrypting is a delivery under way in a bubble, to a server that encrypts, seen from
// there behind the handshake. The go-ahead comes with whatever goAhead says.
func encrypting(t *testing.T, goAhead ...string) (server *dialog, stop context.CancelFunc, done <-chan Result) {
	t.Helper()
	config, _ := withKeyElsewhere(t)
	conn, near := net.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	results := make(chan Result, 1)
	go func() {
		result, err := Deliver(ctx, near, hello(t))
		if err != nil {
			t.Errorf("Deliver: %v", err)
		}
		results <- result
	}()
	t.Cleanup(func() { stop(); _ = conn.Close() })
	d := newDialog(t, conn)
	d.says("220 mx.client.example")
	d.hears("EHLO ")
	d.says("250-mx.client.example", "250 STARTTLS")
	d.hears("STARTTLS")
	d.says(goAhead...)
	encrypted := tls.Server(conn, config)
	if err := encrypted.HandshakeContext(t.Context()); err != nil {
		t.Fatalf("the handshake: %v", err)
	}
	return newDialog(t, encrypted), stop, results
}

// TestNothingComesAlongWithTheGoAhead: the same thing from the other side. An answer that
// stands in the clear behind the go-ahead is no answer to what is asked under encryption.
func TestNothingComesAlongWithTheGoAhead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, done := encrypting(t, "220 Go ahead", "250 A yes to EHLO", "250 A yes to MAIL")
		d.hears("EHLO crewlet.example")
		d.says("250 mx.client.example")
		d.hears("MAIL FROM:<maya@crewlet.example>")
		d.says("550 5.7.1 No")
		d.hears("QUIT")
		_ = d.conn.Close()
		if got, want := <-done, (Result{Outcome: Refused, Step: StepMail, Code: 550, Enhanced: "5.7.1", Text: "No", Encrypted: true}); got != want {
			t.Errorf("Deliver gives %+v, want %+v", got, want)
		}
	})
}

// TestANoBehindTheHandshakeIsNoFailureToEncrypt, and neither is a caller without time: a
// new connection in the clear would have the same end, and show the message to everybody on
// the way. Nothing is asked with HELO, since a server that offers STARTTLS knows EHLO.
func TestANoBehindTheHandshakeIsNoFailureToEncrypt(t *testing.T) {
	for no, want := range map[string]Result{
		"550 5.7.1 No": {Outcome: Refused, Step: StepHello, Code: 550, Enhanced: "5.7.1", Text: "No", Encrypted: true},
		"500 What":     {Outcome: Refused, Step: StepHello, Code: 500, Text: "What", Encrypted: true},
	} {
		for name, stays := range map[string]bool{no: true, no + ", and the end": false} {
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d, _, done := encrypting(t, "220 Go ahead")
					d.hears("EHLO ")
					d.says(no)
					if stays {
						d.hears("QUIT")
					}
					_ = d.conn.Close()
					if got := <-done; got != want {
						t.Errorf("Deliver gives %+v, want %+v", got, want)
					}
				})
			})
		}
	}
	t.Run("no more time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d, stop, done := encrypting(t, "220 Go ahead")
			d.hears("EHLO ")
			stop()
			_, _ = d.in.ReadByte() // the end of the connection
			if got, want := <-done, (Result{Outcome: Later, Step: StepHello, Encrypted: true}); got != want {
				t.Errorf("Deliver gives %+v, want %+v", got, want)
			}
		})
	})
}

// TestADeliveryIsOverFourSecondsBehindItsContext, also where the other server reads
// nothing: two for what it was saying, and two for the word that ends TLS, which would
// take five by itself.
func TestADeliveryIsOverFourSecondsBehindItsContext(t *testing.T) {
	for name, test := range map[string]struct {
		reads bool // the EHLO, so that the delivery waits for the answer
		want  time.Duration
	}{
		"it waits for an answer": {true, 2 * time.Second},
		"it waits to be heard":   {false, 4 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, stop, done := encrypting(t, "220 Go ahead")
				if test.reads {
					d.hears("EHLO ")
				}
				synctest.Wait()
				start := time.Now()
				stop()
				<-done
				if took := time.Since(start); took != test.want {
					t.Errorf("Deliver went on for %v, want %v", took, test.want)
				}
			})
		})
	}
}
