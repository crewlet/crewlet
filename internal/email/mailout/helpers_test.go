package mailout_test

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// house is the company of every test that does not care which.
var house = mailout.House{
	Company: "Example Ltd.",
	Domain:  "agents.example.com",
	Agent:   func(handle string) string { return map[string]string{"maya": "Maya"}[handle] },
	Contact: "https://example.com/contact",
	Footer:  "Example Ltd., 1 Main Street, Springfield\nhttps://example.com/privacy",
}

// aiLine is what stands on top of each of its emails.
const aiLine = "I am an AI agent of Example Ltd."

// letter is an email of the kind to Tom, which answers his where the kind does.
func letter(kind email.Kind) email.Message {
	return email.Message{
		ID:      uuid.MustParse("019b5f7e-6c00-7abc-8def-0123456789ab"),
		Agent:   "maya",
		Out:     true,
		Kind:    kind,
		Party:   email.Party{Who: email.WhoOutsider, Address: address("tom@customer.example")},
		Return:  address("engine.k7f3q9@agents.example.com"),
		Subject: "Plan B",
		Refers:  []string{"first@customer.example", "second@customer.example"},
		At:      time.Date(2026, time.December, 27, 13, 5, 9, 0, time.FixedZone("CET", 3600)),
	}
}

func address(text string) mailtext.Address {
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		panic(err)
	}
	return a
}

// encodedWord is what stands for other signs than ASCII on a header line, and plainWord one
// that may stand before an address too (RFC 2047 section 5, rule 3).
var (
	encodedWord = regexp.MustCompile(`=\?\S*\?=`)
	plainWord   = regexp.MustCompile(`^=\?utf-8\?q\?[A-Za-z0-9_=]+\?=$`)
)

// compose is the finished email, held to what is true of all of them: every byte is ASCII
// and every line ends in CRLF and is short, but for one that is a single word.
func compose(t testing.TB, h mailout.House, m email.Message, text string) []byte {
	t.Helper()
	message, err := mailout.Compose(h, m, text)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	head, body, ok := strings.Cut(string(message), "\r\n\r\n")
	if !ok || !strings.HasSuffix(body, "\r\n") {
		t.Fatalf("the email has no body, or its last line no end:\n%s", message)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(message), "\r\n"), "\r\n") {
		if strings.ContainsFunc(line, func(r rune) bool { return (r < ' ' && r != '\t') || r > '~' }) {
			t.Errorf("a line holds more than visible ASCII: %q", line)
		}
		if len(line) > 998 { // RFC 5322 section 2.1.1
			t.Errorf("a line has %d characters", len(line))
		}
		_, value, _ := strings.Cut(line, ": ")
		oneWord := !strings.Contains(strings.TrimSpace(value), " ")
		if len(line) > 78 && !oneWord || len(line) > 76 && strings.Contains(line, "=?") {
			t.Errorf("a line has %d characters: %q", len(line), line)
		}
	}
	for _, word := range encodedWord.FindAllString(head, -1) {
		if !plainWord.MatchString(word) {
			t.Errorf("a reader may break off in the encoded word %q", word)
		}
	}
	for line := range strings.SplitSeq(head, "\r\n") {
		if strings.TrimSpace(line) == "" {
			t.Errorf("the header has a line of nothing but blanks:\n%s", head)
		}
	}
	for line := range strings.SplitSeq(body, "\r\n") {
		if len(line) > 76 || strings.HasPrefix(line, ".") || strings.HasPrefix(line, "From ") || strings.TrimRight(line, " \t") != line {
			t.Errorf("a server on the way may change the line %q", line)
		}
	}
	return message
}

// read is what a mail program shows of a message, by the readers of the standard library.
// The header lines are decoded.
func read(t testing.TB, message []byte) (mail.Header, string) {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(message))
	if err != nil {
		t.Fatalf("read the email: %v", err)
	}
	for name, lines := range m.Header {
		for i, line := range lines {
			if lines[i], err = new(mime.WordDecoder).DecodeHeader(line); err != nil {
				t.Errorf("read the line %s: %v", name, err)
			}
		}
	}
	text, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	if err != nil {
		t.Errorf("read the text: %v", err)
	}
	return m.Header, strings.ReplaceAll(string(text), "\r\n", "\n")
}

// zone is a DNS that is a map, by kind and name: `TXT example.com`, `A mail.example.com`,
// `MX example.com`. It writes down what it is asked.
type zone struct {
	records map[string][]string
	silent  map[string]bool // the questions that nobody answers

	mu    sync.Mutex
	asked []string
}

func (z *zone) ask(kind, name string) ([]string, error) {
	question := kind + " " + strings.TrimSuffix(name, ".")
	z.mu.Lock()
	z.asked = append(z.asked, kind+" "+name)
	z.mu.Unlock()
	if z.silent[question] {
		return nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true, IsTemporary: true}
	}
	if records := z.records[question]; len(records) > 0 {
		return records, nil
	}
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

func (z *zone) LookupTXT(_ context.Context, name string) ([]string, error) { return z.ask("TXT", name) }

func (z *zone) LookupAddr(_ context.Context, addr string) ([]string, error) {
	return z.ask("PTR", addr)
}

// LookupMX has a record as `10 mx.example.com.`.
func (z *zone) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	records, err := z.ask("MX", name)
	var all []*net.MX
	for _, r := range records {
		pref, host, _ := strings.Cut(r, " ")
		n, _ := strconv.ParseUint(pref, 10, 16)
		all = append(all, &net.MX{Host: host, Pref: uint16(n)})
	}
	return all, err
}

func (z *zone) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	records, err := z.ask(map[string]string{"ip4": "A", "ip6": "AAAA"}[network], host)
	var all []netip.Addr
	for _, r := range records {
		all = append(all, netip.MustParseAddr(r))
	}
	return all, err
}
