package smtptalk

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/cryptobyte"
)

// What TLS calls the things that a test makes by hand.
const (
	inHandshake  = 22 // a record with a piece of the handshake
	inTalk       = 23 // one with a piece of the talk, and each one that is encrypted in TLS 1.3
	clientHello  = 1
	certificate  = 11
	recordHeader = 5
)

// recorded is a text in records of this type, none longer than TLS has them.
func recorded(kind byte, text []byte) (records []byte) {
	for piece := range slices.Chunk(text, 16<<10) {
		records = append(records, kind, 3, 3, byte(len(piece)>>8), byte(len(piece)))
		records = append(records, piece...)
	}
	return records
}

// weighty is a hello of TLS 1.2 that is good, has so many bytes, records included, and costs
// more to keep than any other: every two bytes of it are a binder, which Go keeps as a slice.
func weighty(t testing.TB, size int) []byte {
	t.Helper()
	hello := func(binders, session int) []byte {
		var b cryptobyte.Builder
		b.AddUint8(clientHello)
		b.AddUint24LengthPrefixed(func(b *cryptobyte.Builder) {
			b.AddUint16(tls.VersionTLS12)
			b.AddBytes(make([]byte, 32))
			b.AddUint8LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes(make([]byte, session)) })
			b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) {
				b.AddUint16(tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256)
			})
			b.AddBytes([]byte{1, 0}) // no compression
			b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) {
				b.AddBytes([]byte{0, 10, 0, 4, 0, 2, 0, byte(tls.X25519)})
				b.AddBytes([]byte{0, 13, 0, 4, 0, 2, 4, 3}) // signed with ECDSA on P-256
				b.AddUint16(41)                             // keys shared before
				b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) {
					b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes([]byte{0, 1, 'x', 0, 0, 0, 0}) })
					b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes(bytes.Repeat([]byte{1, 'x'}, binders)) })
				})
			})
		})
		return b.BytesOrPanic()
	}
	records := (size-1)/(recordHeader+16<<10) + 1
	left := size - records*recordHeader - len(hello(0, 0))
	made := recorded(inHandshake, hello(left/2, left%2))
	if len(made) != size {
		t.Fatalf("the hello has %d bytes, want %d", len(made), size)
	}
	return made
}

// unasked are the records of a certificate message of 256 KiB, the longest that Go takes, as
// far as it has this many bytes of them.
func unasked(size int) []byte {
	return recorded(inHandshake, append([]byte{certificate, 4, 0, 0}, make([]byte, 256<<10)...))[:size]
}

// sealed are the records of such a message behind the handshake of a client that has said
// one thing so far, for what its TLS wrote down of its keys.
func sealed(t testing.TB, client *tls.Conn, keys string, size int) (records []byte) {
	t.Helper()
	var secret []byte
	for line := range strings.Lines(keys) {
		if words := strings.Fields(line); words[0] == "CLIENT_TRAFFIC_SECRET_0" {
			secret, _ = hex.DecodeString(words[2])
		}
	}
	derived := func(label string, size int) []byte { // RFC 8446 section 7.1
		info := append([]byte{0, byte(size), byte(len("tls13 " + label))}, "tls13 "+label+"\x00"...)
		key, err := hkdf.Expand(sha256.New, secret, string(info), size)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	var seal cipher.AEAD
	var err error
	switch suite := client.ConnectionState().CipherSuite; suite {
	case tls.TLS_AES_128_GCM_SHA256:
		block, wrong := aes.NewCipher(derived("key", 16))
		if wrong != nil {
			t.Fatal(wrong)
		}
		seal, err = cipher.NewGCM(block)
	case tls.TLS_CHACHA20_POLY1305_SHA256: // on a machine without AES
		seal, err = chacha20poly1305.New(derived("key", 32))
	default:
		t.Fatalf("the two agreed on %s", tls.CipherSuiteName(suite))
	}
	if err != nil {
		t.Fatal(err)
	}
	message := append([]byte{certificate, 4, 0, 0}, make([]byte, size)...)
	for number, piece := range slices.Collect(slices.Chunk(message, 16<<10)) {
		inner := append(slices.Clone(piece), inHandshake)
		header := []byte{inTalk, 3, 3, byte((len(inner) + 16) >> 8), byte(len(inner) + 16)}
		nonce := derived("iv", 12)
		for at, char := range binary.BigEndian.AppendUint64(nil, uint64(number)+1) {
			nonce[4+at] ^= char
		}
		records = append(append(records, header...), seal.Seal(nil, nonce, inner, header)...)
	}
	return records[:size]
}

// agreedOnTLS is a talk that has just agreed to STARTTLS, with nothing left to hear.
//
//fixedwait:bubble
func agreedOnTLS(t *testing.T) *served {
	t.Helper()
	config, _ := withKeyElsewhere(t)
	s := talking(t, &Server{Name: "mx.example.com", TLS: config}, &record{})
	s.lines("EHLO client.example")
	s.watched()
	s.lines("STARTTLS")
	s.watched()
	s.hears("220 ", "250-", "250-", "250-", "250-", "250-", "250 ", "220 ")
	return s
}

// TestTLSBringsAWord within 20 KiB or the talk is over: a message of TLS's own is kept until
// it is whole, and nothing of it is held back that long, be it a hello, a certificate that
// nobody asked for, or something behind the handshake. A talk that is encrypted by then hears
// why.
func TestTLSBringsAWord(t *testing.T) {
	hello := func(t testing.TB) []byte { return weighty(t, 300) }
	for name, sent := range map[string]func(t testing.TB) []byte{
		"a hello": func(testing.TB) []byte {
			return recorded(inHandshake, append([]byte{clientHello, 1, 0, 0}, make([]byte, 64<<10)...))
		},
		"a certificate": func(t testing.TB) []byte { return append(hello(t), unasked(20<<10)...) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, text := agreedOnTLS(t), sent(t)
				s.says(string(text[:20<<10-1]))
				s.goesOn()
				s.says("\x00")
				if err := s.ended(); !errors.Is(err, errNoTLS) {
					t.Errorf("Serve says %v, want that no encryption was agreed on", err)
				}
			})
		})
	}
	t.Run("behind the handshake", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			config, _ := withKeyElsewhere(t)
			near, conn := net.Pipe()
			done := make(chan error, 1)
			go func() {
				done <- (&Server{Name: "mx.example.com", TLS: config}).Serve(t.Context(), near, here, &record{})
			}()
			d := newDialog(t, conn)
			d.hears("220 ")
			d.says("EHLO client.example")
			d.hears("250-", "250-", "250-", "250-", "250-", "250 ")
			d.says("STARTTLS")
			d.hears("220 ")
			var keys strings.Builder
			client := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, KeyLogWriter: &keys})
			d = newDialog(t, client)
			d.says("HELO client.example")
			d.hears("250 ")
			records := sealed(t, client, keys.String(), 20<<10)
			write := func(piece []byte) {
				if _, err := conn.Write(piece); err != nil {
					t.Fatalf("the talk is over after fewer bytes than it has: %v", err)
				}
			}
			write(records[:20<<10-1])
			synctest.Wait()
			if len(done) != 0 {
				t.Fatalf("the talk is over (%v), want it to go on", <-done)
			}
			go func() { _, _ = conn.Write(records[20<<10-1:]) }()
			d.hears("421 4.5.2 Too much of TLS ")
			if _, err := d.in.ReadByte(); !errors.Is(err, io.EOF) {
				t.Errorf("behind the last word comes %v, want the end", err)
			}
			if err := <-done; err == nil {
				t.Error("Serve says that all went well")
			}
		})
	})
}

// TestARecordOfTLSFits, the longest that there may be: 2,048 bytes more than what is in it
// (RFC 5246 section 6.2.3).
func TestARecordOfTLSFits(t *testing.T) {
	if longest := recordHeader + 16<<10 + 2048; maxWordless < longest {
		t.Errorf("a client may send %d bytes without a word, and one record has %d", maxWordless, longest)
	}
}
