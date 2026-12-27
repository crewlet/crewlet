package mailproof_test

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	_ "crypto/sha1" // for the signature that must not count
	_ "crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// zone is a DNS that is a map, by kind and name: `TXT example.com`, `A mail.example.com`,
// `MX example.com`, `PTR 93.184.215.14`. It writes down what it is asked.
type zone struct {
	records map[string][]string
	asked   []string
	// answer, where it is set, has the first word on the nth question.
	answer func(n int, question string) (records []string, err error, mine bool)
}

func dns(records map[string][]string) *zone { return &zone{records: records} }

// The engine's own resolver is one too.
var _ mailproof.Resolver = (*net.Resolver)(nil)

var (
	errNotFound = &net.DNSError{Err: "no such host", IsNotFound: true}
	errTimeout  = &net.DNSError{Err: "i/o timeout", IsTimeout: true}
	errBadNames = &net.DNSError{Err: "DNS response contained records which contain invalid names"}
)

func (z *zone) ask(kind, name string) ([]string, error) {
	question := kind + " " + strings.TrimSuffix(name, ".")
	z.asked = append(z.asked, kind+" "+name)
	if z.answer != nil {
		if records, err, mine := z.answer(len(z.asked)-1, question); mine {
			return records, err
		}
	}
	if records := z.records[question]; len(records) > 0 {
		return records, nil
	}
	return nil, errNotFound
}

func (z *zone) LookupTXT(_ context.Context, name string) ([]string, error) { return z.ask("TXT", name) }

func (z *zone) LookupAddr(_ context.Context, addr string) ([]string, error) {
	return z.ask("PTR", addr)
}

func (z *zone) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	hosts, err := z.ask("MX", name)
	var records []*net.MX
	for _, h := range hosts {
		records = append(records, &net.MX{Host: h + "."})
	}
	return records, err
}

func (z *zone) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	addresses, err := z.ask(map[string]string{"ip4": "A", "ip6": "AAAA"}[network], host)
	var records []netip.Addr
	for _, text := range addresses {
		if a, err := netip.ParseAddr(text); err == nil {
			records = append(records, a)
		}
	}
	return records, err
}

// key is a pair of keys made for the test, and the record that has the public one.
type key struct {
	private crypto.Signer
	record  string
}

var edKey = sync.OnceValue(func() key {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return key{private, "v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(public)}
})

var rsaKey = sync.OnceValue(func() key { return newRSAKey(2048) })

func newRSAKey(bits int) key {
	private, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		panic(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		panic(err)
	}
	return key{private, "v=DKIM1; p=" + base64.StdEncoding.EncodeToString(public)}
}

// signature is one to put on a message. Its zero fields are what an honest one has.
type signature struct {
	domain string
	key    key
	names  string                   // h=
	form   string                   // c=, one of simple and relaxed for both halves
	hash   string                   // in a=
	more   string                   // tags as they are written, each with its semicolon
	write  func(line string) string // has the last word on the line, before it is signed
}

var spaces = regexp.MustCompile(`[ \t\r\n]+`)

// on is message with the signature on top. It is a signer of its own, so that the library
// the package checks with is held to the standard and not to itself.
func (s signature) on(message string) string {
	if s.domain == "" {
		s.domain = "example.com"
	}
	private := s.key.private
	if private == nil {
		private = edKey().private
	}
	if s.names == "" {
		s.names = "From:To:Subject:Date"
	}
	if s.form == "" {
		s.form = "relaxed"
	}
	if s.hash == "" {
		s.hash = "sha256"
	}
	relaxed := s.form == "relaxed"
	hash := map[string]crypto.Hash{"sha256": crypto.SHA256, "sha1": crypto.SHA1}[s.hash]
	sum := func(text string) []byte {
		h := hash.New()
		h.Write([]byte(text))
		return h.Sum(nil)
	}

	lines, at, err := mailtext.SplitHeader([]byte(message))
	if err != nil {
		panic(err)
	}
	body := strings.TrimRight(message[at:], "\r\n") + "\r\n"
	if relaxed && body == "\r\n" {
		body = ""
	}
	if relaxed {
		rows := strings.Split(body, "\r\n")
		for i, row := range rows {
			rows[i] = strings.TrimRight(spaces.ReplaceAllString(row, " "), " ")
		}
		body = strings.Join(rows, "\r\n")
	}
	algorithm, options := "rsa", crypto.SignerOpts(hash)
	if _, ok := private.(ed25519.PrivateKey); ok {
		algorithm, options = "ed25519", crypto.Hash(0)
	}
	line := fmt.Sprintf("DKIM-Signature: v=1; a=%s-%s; c=%s/%s;\r\n d=%s; s=s1; h=%s; %s\r\n bh=%s; b=", algorithm, s.hash, s.form, s.form,
		s.domain, s.names, s.more, base64.StdEncoding.EncodeToString(sum(body)))
	if s.write != nil {
		line = s.write(line)
	}

	canonical := func(line string) string {
		if !relaxed {
			return line
		}
		name, value, _ := strings.Cut(line, ":")
		return strings.ToLower(name) + ":" + strings.TrimSpace(spaces.ReplaceAllString(value, " ")) + "\r\n"
	}
	var over strings.Builder
	for name := range strings.SplitSeq(s.names, ":") {
		// The lowest line of that name which is not taken yet.
		for i := len(lines) - 1; i >= 0; i-- {
			if n, _, _ := strings.Cut(string(lines[i]), ":"); strings.EqualFold(n, strings.TrimSpace(name)) {
				over.WriteString(canonical(string(lines[i])))
				lines = slices.Delete(lines, i, i+1)
				break
			}
		}
	}
	over.WriteString(strings.TrimSuffix(canonical(line), "\r\n"))
	signed, err := private.Sign(rand.Reader, sum(over.String()), options)
	if err != nil {
		panic(err)
	}
	return line + base64.StdEncoding.EncodeToString(signed) + "\r\n" + message
}

// The message most cases begin with, and the connection that brings it.
const letter = "From: Ada <ada@example.com>\r\nTo: maya@agents.example.net\r\nSubject: Hello\r\n" +
	"Date: Sun, 27 Dec 2026 12:00:00 +0000\r\nMessage-ID: <1@example.com>\r\n\r\nHello Maya,\r\n\r\nhow  are you?\r\n"

// client is on the public internet, unlike the addresses for documentation.
const client = "93.184.215.14"

func from(address string) mailproof.Envelope {
	return envelope(client, "mail.example.com", address)
}

func envelope(client, helo, address string) mailproof.Envelope {
	e := mailproof.Envelope{Client: netip.MustParseAddr(client), Helo: helo}
	if address != "" {
		a, err := mailtext.ParseAddress(address)
		if err != nil {
			panic(err)
		}
		e.From = a
	}
	return e
}

// check is [mailproof.Check] of a message by the names of the test. It holds each result to
// what is true of all of them.
func check(t testing.TB, z *zone, e mailproof.Envelope, message string) mailproof.Result {
	t.Helper()
	z.asked = nil
	r, err := mailproof.Check(t.Context(), z, e, []byte(message))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !r.Valid() {
		t.Errorf("this is no result that Check can give: %+v", r)
	}
	if (r.Domain != "") != (r.Proven == mailproof.Yes) || (r.Reason == "") != (r.Proven == mailproof.Yes) {
		t.Errorf("proven %q with the domain %q and the reason %q", r.Proven, r.Domain, r.Reason)
	}
	if len(z.asked) > mailproof.MaxQuestions {
		t.Errorf("it took %d questions", len(z.asked))
	}
	for i, question := range z.asked {
		if !strings.HasSuffix(question, ".") && !strings.HasPrefix(question, "PTR ") {
			t.Errorf("%q does not end with a dot, so a search domain would be tried", question)
		}
		if slices.Contains(z.asked[:i], question) {
			t.Errorf("%q was asked twice", question)
		}
	}
	text, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back mailproof.Result
	if err := json.Unmarshal(text, &back); err != nil || !reflect.DeepEqual(back, r) {
		t.Errorf("%s came back as %+v, %v", text, back, err)
	}
	return r
}
