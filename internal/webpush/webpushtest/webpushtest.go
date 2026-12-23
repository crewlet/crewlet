// Package webpushtest is a browser and a push service for the tests of what
// sends push messages: the browser opens a message as a real one does, written
// out from RFC 8291's steps on HMAC alone rather than with internal/webpush's
// own derivation, and the service keeps what it was handed.
package webpushtest

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
)

// Browser is one browser that takes messages: the pair and the secret it made,
// and the three strings its subscription states.
type Browser struct {
	Endpoint, P256dh, Auth string

	private *ecdh.PrivateKey
	auth    []byte
}

// NewBrowser is a browser whose push service takes messages for it at endpoint.
func NewBrowser(t *testing.T, endpoint string) Browser {
	t.Helper()
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return Browser{Endpoint: endpoint, private: private, auth: auth,
		P256dh: base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes()),
		Auth:   base64.RawURLEncoding.EncodeToString(auth)}
}

func mac(key []byte, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, key)
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// Open reads a message.
func (b Browser) Open(t *testing.T, body []byte) []byte {
	t.Helper()
	salt, size, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if size != 4096 || idlen != 65 || len(body) > 4096 {
		t.Fatalf("the header states a record of %d bytes and a key of %d, in a body of %d", size, idlen, len(body))
	}
	theirs := body[21 : 21+idlen]
	point, err := ecdh.P256().NewPublicKey(theirs)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := b.private.ECDH(point)
	if err != nil {
		t.Fatal(err)
	}
	ikm := mac(mac(b.auth, shared), []byte("WebPush: info\x00"), b.private.PublicKey().Bytes(), theirs, []byte{1})
	prk := mac(salt, ikm)
	key := mac(prk, []byte("Content-Encoding: aes128gcm\x00\x01"))[:16]
	nonce := mac(prk, []byte("Content-Encoding: nonce\x00\x01"))[:12]
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	record, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatalf("the browser cannot open the message: %v", err)
	}
	record = bytes.TrimRight(record, "\x00")
	if len(record) == 0 || record[len(record)-1] != 2 {
		t.Fatal("the record does not end as a last record does")
	}
	return record[:len(record)-1]
}

// Sent is one request a [Service] took.
type Sent struct {
	Method, Host, Path string
	Header             http.Header
	Body               []byte
}

// Service is a push service answering every request alike.
type Service struct {
	Status int
	Header http.Header
	Said   string
	// Unknown is how many more messages it answers that it has no such browser,
	// as one may of a browser that has just subscribed.
	Unknown int

	mu   sync.Mutex
	took []Sent
}

// Took is every request so far, oldest first.
func (s *Service) Took() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.took)
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.took = append(s.took, Sent{Method: r.Method, Host: r.Host, Path: r.RequestURI, Header: r.Header.Clone(), Body: body})
	known := s.Unknown == 0
	if !known {
		s.Unknown--
	}
	s.mu.Unlock()
	for name, values := range s.Header {
		w.Header()[name] = values
	}
	if !known {
		w.WriteHeader(http.StatusGone)
		return
	}
	w.WriteHeader(s.Status)
	_, _ = io.WriteString(w, s.Said)
}
