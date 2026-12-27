package smtptalk

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// letterOf25MB is as long as a message may be, with a dot at every place where one needs
// care.
func letterOf25MB() []byte {
	line := []byte(".." + strings.Repeat("x", 1020) + "\r\n")
	text := bytes.Repeat(line, MaxMessage/len(line))
	return append(text[:len(text)-len(line)], bytes.Repeat([]byte(".\r\n\r\n.x\r\n"), len(line)/9)...)
}

// TestTheTwoHalves talk to each other over TCP: 25 MB arrive byte for byte, in the clear
// and encrypted with a key this process asks for each signature.
func TestTheTwoHalves(t *testing.T) {
	text := letterOf25MB()
	for name, encrypted := range map[string]bool{"in the clear": false, "encrypted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := &Server{Name: "mx.example.com"}
			signed := func() int64 { return 0 }
			if encrypted {
				config, asked := withKeyElsewhere(t)
				server.TLS, signed = config, asked.Load
			}
			client, conn := loopback(t)
			var got []byte
			var envelope Envelope
			door := &record{message: func(_ context.Context, e Envelope, message io.Reader) Answer {
				var err error
				if got, err = io.ReadAll(message); err != nil {
					t.Errorf("the door reads the message: %v", err)
				}
				envelope = e
				return Answer{Code: 250, Enhanced: "2.6.0", Text: "Queued as 7K2F"}
			}}
			done := make(chan error, 1)
			go func() { done <- server.Serve(t.Context(), conn, here, door) }()
			delivery := letter(t)
			delivery.Message = bytes.NewReader(text)
			result, err := Deliver(t.Context(), client, delivery)
			if err != nil {
				t.Fatalf("Deliver: %v", err)
			}
			if want := (Result{Outcome: Delivered, Step: StepMessage, Code: 250, Enhanced: "2.6.0", Text: "Queued as 7K2F", Encrypted: encrypted}); result != want {
				t.Errorf("Deliver gives %+v, want %+v", result, want)
			}
			if err := <-done; err != nil {
				t.Errorf("Serve: %v", err)
			}
			line, message := received(t, string(got))
			if message != string(text) {
				t.Errorf("%d bytes arrived that are not the %d that were sent", len(message), len(text))
			}
			if (envelope.Encryption != "") != encrypted || strings.Contains(line, "ESMTPS") != encrypted || (signed() > 0) != encrypted {
				t.Errorf("encrypted by %q, signed %d times, and the line says %q; want it encrypted: %v", envelope.Encryption, signed(), line, encrypted)
			}
			if envelope.Helo != "crewlet.example" || envelope.From != delivery.From || len(envelope.To) != 1 || envelope.To[0] != delivery.To {
				t.Errorf("the envelope is %+v, want what the delivery says", envelope)
			}
		})
	}
}

// TestAStreamThatBreaksOffIsNoWholeMessage, also where its error has an [io.EOF] in it, as that
// of a lost connection may: a Read that has come to its end returns io.EOF itself.
func TestAStreamThatBreaksOffIsNoWholeMessage(t *testing.T) {
	broke := fmt.Errorf("the connection is lost: %w", io.EOF)
	client, conn := loopback(t)
	door := &record{}
	done := make(chan error, 1)
	go func() { done <- mx.Serve(t.Context(), conn, here, door) }()
	delivery := hello(t)
	delivery.Message = io.MultiReader(strings.NewReader("Subject: x\r\n\r\nhalf\r\n"), iotest.ErrReader(broke))
	if got, err := Deliver(t.Context(), client, delivery); !errors.Is(err, broke) || got != (Result{}) {
		t.Errorf("Deliver gives %+v and %v, want nothing and %v", got, err, broke)
	}
	<-done
	if len(door.mails) != 1 || door.mails[0].err == nil {
		t.Errorf("the other server has %+v, want a message without an end", door.mails)
	}
}

// TestAServerThatFailsBehindTheHandshake has failed to encrypt all the same: in TLS 1.3
// the client is done before the server has said what it thinks of it.
func TestAServerThatFailsBehindTheHandshake(t *testing.T) {
	config, _ := withKeyElsewhere(t)
	config.ClientAuth = tls.RequireAnyClientCert
	client, conn := loopback(t)
	done := make(chan error, 1)
	server := &Server{Name: "mx.example.com", TLS: config}
	go func() { done <- server.Serve(t.Context(), conn, here, &record{}) }()
	got, err := Deliver(t.Context(), client, hello(t))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Result{Outcome: Later, Step: StepHello, Encrypted: true, EncryptionFailed: true}); got != want {
		t.Errorf("Deliver gives %+v, want %+v", got, want)
	}
	if err := <-done; !errors.Is(err, errNoTLS) {
		t.Errorf("Serve says %v, want that no encryption was agreed on", err)
	}
}

// TestWhatOneHalfRefusesTheOtherUnderstands, at each question of the door.
func TestWhatOneHalfRefusesTheOtherUnderstands(t *testing.T) {
	no := Answer{Code: 550, Enhanced: "5.1.1", Text: "Nobody here"}
	for step, door := range map[Step]*record{
		StepMail: {mail: func(Envelope) Answer { return no }},
		StepRcpt: {rcpt: func(mailtext.Address) Answer { return no }},
		StepMessage: {message: func(_ context.Context, _ Envelope, message io.Reader) Answer {
			_, _ = io.Copy(io.Discard, message)
			return no
		}},
	} {
		t.Run(string(step), func(t *testing.T) {
			client, conn := loopback(t)
			done := make(chan error, 1)
			go func() { done <- mx.Serve(t.Context(), conn, here, door) }()
			got, err := Deliver(t.Context(), client, hello(t))
			if err != nil {
				t.Fatal(err)
			}
			if want := (Result{Outcome: Refused, Step: step, Code: 550, Enhanced: "5.1.1", Text: "Nobody here"}); got != want {
				t.Errorf("Deliver gives %+v, want %+v", got, want)
			}
			if got.NoSuchAddress() != (step != StepMail) {
				t.Errorf("NoSuchAddress is %v for a no to %s", got.NoSuchAddress(), step)
			}
			if err := <-done; err != nil {
				t.Errorf("Serve: %v", err)
			}
		})
	}
}
