package proxyline_test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/crewlet/crewlet/internal/email/proxyline"
)

// behind is what a client says as soon as it is connected, which a mail server may read only behind
// the line.
const behind = "EHLO mail.example.net\r\n"

// text is a line of text as a load balancer writes it, by section 2.1 of the protocol.
func text(client, server netip.AddrPort) string {
	family := "TCP6"
	if client.Addr().Is4() {
		family = "TCP4"
	}
	return fmt.Sprintf("PROXY %s %s %s %d %d\r\n", family, client.Addr(), server.Addr(), client.Port(), server.Port())
}

// inBytes is a line of bytes by section 2.2, with more behind the addresses.
func inBytes(how, over byte, addresses []byte, more ...byte) string {
	line := append([]byte("\r\n\r\n\x00\r\nQUIT\n"), how, over)
	line = binary.BigEndian.AppendUint16(line, uint16(len(addresses)+len(more)))
	return string(append(append(line, addresses...), more...))
}

// ends are the two addresses and ports of a line of bytes.
func ends(client, server netip.AddrPort) []byte {
	out := append(client.Addr().AsSlice(), server.Addr().AsSlice()...)
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(out, client.Port()), server.Port())
}

// of is a line of bytes for a connection.
func of(client, server netip.AddrPort, more ...byte) string {
	over := byte(0x21)
	if client.Addr().Is4() {
		over = 0x11
	}
	return inBytes(0x21, over, ends(client, server), more...)
}

func at(address string) netip.AddrPort { return netip.MustParseAddrPort(address) }

// TestALineIsKnownByHowItBegins: whoever only asks whether a line stands there has it from the first
// bytes of either way to write one, and takes nothing else for it, least of all a mail server's hello.
func TestALineIsKnownByHowItBegins(t *testing.T) {
	t.Parallel()
	writer, server := at("93.184.216.34:40000"), at("192.0.2.10:25")
	for said, want := range map[string]bool{
		text(writer, server): true, of(writer, server): true, "PROXY UNKNOWN\r\n": true, "PROXY ": true,
		"": false, "PROXY": false, "PROXYING ": false, "proxy tcp4": false, behind: false, "\r\n\r\n\x00\r\nQUIT": false,
	} {
		first := said[:min(len(said), proxyline.ToKnow)]
		if got := proxyline.Begins([]byte(first)); got != want {
			t.Errorf("of what begins with %q it is said that a line stands there: %v, want %v", first, got, want)
		}
		if _, err := proxyline.Read(strings.NewReader(said)); err == nil && !want {
			t.Errorf("%q is read as a line and not known for one", said)
		}
	}
}

// reads has line stand in front of a talk, in pieces of the size that each reader has, and is what Read
// makes of it. NOT ONE BYTE OF THE TALK MAY BE GONE behind a line that is good.
func reads(t *testing.T, line string) (netip.Addr, error) {
	t.Helper()
	var client netip.Addr
	var err error
	for i, in := range []func(io.Reader) io.Reader{
		func(r io.Reader) io.Reader { return r }, iotest.OneByteReader, iotest.HalfReader,
	} {
		from := strings.NewReader(line + behind)
		got, no := proxyline.Read(in(from))
		if i > 0 && (got != client || (no == nil) != (err == nil)) {
			t.Errorf("%q in smaller pieces is from %v with %v, and in one from %v with %v", line, got, no, client, err)
		}
		client, err = got, no
		if left, _ := io.ReadAll(from); err == nil && string(left) != behind {
			t.Errorf("behind %q stands %q, want %q", line, left, behind)
		}
	}
	return client, err
}

// TestTheWriterIsWhomTheLineNames: both ways to write a line, over IPv4 and IPv6, with and without
// something of the load balancer's own behind the addresses, and with the longest addresses there are.
func TestTheWriterIsWhomTheLineNames(t *testing.T) {
	t.Parallel()
	v4, v6 := at("93.184.215.14:53211"), at("[2606:2800:21f:cb07:6820:80da:af6b:8b2c]:53211")
	mx4, mx6 := at("192.0.2.7:25"), at("[2001:db8::7]:25")
	longest4, longest6 := at("255.255.255.255:65535"), at("[ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff]:65535")
	checksum := []byte{3, 0, 4, 1, 2, 3, 4}
	for line, want := range map[string]netip.AddrPort{
		text(v4, mx4):                        v4,
		text(v6, mx6):                        v6,
		text(longest4, longest4):             longest4,
		text(longest6, longest6):             longest6,
		of(v4, mx4):                          v4,
		of(v6, mx6):                          v6,
		of(v4, mx4, checksum...):             v4,
		of(v6, mx6, checksum...):             v6,
		of(v6, mx6, make([]byte, 216-36)...): v6,
		// As the protocol itself writes it down.
		"PROXY TCP4 192.168.0.1 192.168.0.11 56324 443\r\n": at("192.168.0.1:56324"),
		// Two that a proxy wrote for whom IPv4 comes as IPv6.
		"PROXY TCP6 ::ffff:93.184.215.14 ::ffff:192.0.2.7 53211 25\r\n":                            v4,
		inBytes(0x21, 0x21, ends(at("[::ffff:93.184.215.14]:53211"), at("[::ffff:192.0.2.7]:25"))): v4,
	} {
		if got, err := reads(t, line); err != nil || got != want.Addr() {
			t.Errorf("%q is from %v with %v, want %v", line, got, err, want.Addr())
		}
	}
}

// TestALineMayNameNobody: a load balancer that speaks for itself, as when it looks whether the server is
// well, and one that can't say whom it brings. Whatever stands in such a line is no writer's address.
func TestALineMayNameNobody(t *testing.T) {
	t.Parallel()
	v4, mx4 := at("93.184.215.14:53211"), at("192.0.2.7:25")
	for _, line := range []string{
		"PROXY UNKNOWN\r\n",
		"PROXY UNKNOWN 93.184.215.14 192.0.2.7 53211 25\r\n",
		"PROXY UNKNOWN " + strings.Repeat("f", 107-16) + "\r\n",
		inBytes(0x20, 0x00, nil),
		inBytes(0x20, 0x11, ends(v4, mx4)),
		// A balancer that speaks for itself: section 2.2 has everything behind its first four bytes thrown
		// away unread, a family that isn't there and any length among it.
		inBytes(0x20, 0x41, ends(v4, mx4)),
		inBytes(0x20, 0x13, ends(v4, mx4)),
		inBytes(0x20, 0x00, make([]byte, 217)),
		inBytes(0x20, 0xff, make([]byte, 65535)),
		inBytes(0x21, 0x00, nil),
		inBytes(0x21, 0x00, ends(v4, mx4)),
		inBytes(0x21, 0x12, ends(v4, mx4)), // over UDP, which no email comes by
		inBytes(0x21, 0x31, make([]byte, 216)),
		inBytes(0x21, 0x10, ends(v4, mx4)),
	} {
		if got, err := reads(t, line); err != nil || got.IsValid() {
			t.Errorf("%q is from %v with %v, want nobody's name", line, got, err)
		}
	}
}

// TestWhatIsNoLineIsRefused, whoever sends it: a program that reads one a little differently from the
// load balancer would take the address of somebody else.
func TestWhatIsNoLineIsRefused(t *testing.T) {
	t.Parallel()
	v4, v6, mx4, mx6 := at("93.184.215.14:53211"), at("[2606:2800:21f::1]:53211"), at("192.0.2.7:25"), at("[2001:db8::7]:25")
	good := of(v4, mx4)
	for what, line := range map[string]string{
		"a mail server that talks at once":  "EHLO mail.example.net\r\nMAIL FROM:<a@example.net>\r\n",
		"a request of the web":              "GET / HTTP/1.1\r\nHost: example.com\r\n\r\n",
		"small letters":                     "proxy TCP4 93.184.215.14 192.0.2.7 53211 25\r\n",
		"an LF alone":                       "PROXY TCP4 93.184.215.14 192.0.2.7 53211 25\n",
		"a CR alone":                        "PROXY TCP4 93.184.215.14 192.0.2.7 53211 25\r" + strings.Repeat("x", 80) + "\r\n",
		"two spaces":                        "PROXY TCP4  93.184.215.14 192.0.2.7 53211 25\r\n",
		"a space at the end":                "PROXY TCP4 93.184.215.14 192.0.2.7 53211 25 \r\n",
		"one address alone":                 "PROXY TCP4 93.184.215.14 53211 25\r\n",
		"no ports":                          "PROXY TCP4 93.184.215.14 192.0.2.7\r\n",
		"a zero in front of a number":       "PROXY TCP4 093.184.215.14 192.0.2.7 53211 25\r\n",
		"a zero in front of a port":         "PROXY TCP4 93.184.215.14 192.0.2.7 053211 25\r\n",
		"a port past the last":              "PROXY TCP4 93.184.215.14 192.0.2.7 65536 25\r\n",
		"a port below the first":            "PROXY TCP4 93.184.215.14 192.0.2.7 -1 25\r\n",
		"three numbers of an address":       "PROXY TCP4 93.184.215 192.0.2.7 53211 25\r\n",
		"IPv6 said to be IPv4":              "PROXY TCP4 2606:2800::1 2001:db8::7 53211 25\r\n",
		"IPv4 said to be IPv6":              "PROXY TCP6 93.184.215.14 192.0.2.7 53211 25\r\n",
		"a server of another family":        "PROXY TCP4 93.184.215.14 2001:db8::7 53211 25\r\n",
		"a zone":                            "PROXY TCP6 fe80::1%eth0 2001:db8::7 53211 25\r\n",
		"a name":                            "PROXY TCP4 mail.example.net 192.0.2.7 53211 25\r\n",
		"a protocol that isn't there":       "PROXY UDP4 93.184.215.14 192.0.2.7 53211 25\r\n",
		"a word that only begins the same":  "PROXY UNKNOWNS 93.184.215.14 192.0.2.7 1 2\r\n",
		"a line of 108 bytes":               "PROXY UNKNOWN " + strings.Repeat("f", 108-16) + "\r\n",
		"bytes of another version":          inBytes(0x11, 0x11, ends(v4, mx4)),
		"bytes of a kind that isn't there":  inBytes(0x22, 0x11, ends(v4, mx4)),
		"a family that isn't there":         inBytes(0x21, 0x41, ends(v4, mx4)),
		"a protocol byte that isn't there":  inBytes(0x21, 0x13, ends(v4, mx4)),
		"no room for the addresses":         inBytes(0x21, 0x11, ends(v4, mx4)[:11]),
		"IPv4's room for IPv6":              inBytes(0x21, 0x21, ends(v4, mx4)),
		"more than the longest addresses":   inBytes(0x21, 0x21, ends(v6, mx6), make([]byte, 217-36)...),
		"a signature with one byte changed": "\r\n\r\n\x00\r\nQUIT\r" + good[12:],
	} {
		if got, err := reads(t, line); !errors.Is(err, proxyline.ErrNoLine) || got.IsValid() {
			t.Errorf("%s: %q is from %v with %v, want no line", what, line, got, err)
		}
	}
}

// TestAConnectionThatSaysNothingIsNoBrokenLine: a load balancer that only looks whether somebody is there
// leaves without a byte. One that breaks off in the line is another thing, and so is one that stays and says
// nothing, which has a mail server behind it that waits for the greeting.
func TestAConnectionThatSaysNothingIsNoBrokenLine(t *testing.T) {
	t.Parallel()
	if _, err := proxyline.Read(strings.NewReader("")); !errors.Is(err, proxyline.ErrNothing) {
		t.Errorf("one that closes at once ends with %v", err)
	}
	if _, err := proxyline.Read(iotest.ErrReader(net.ErrClosed)); !errors.Is(err, proxyline.ErrNothing) {
		t.Errorf("one that hangs up ends with %v", err)
	}
	if _, err := proxyline.Read(iotest.ErrReader(os.ErrDeadlineExceeded)); !errors.Is(err, proxyline.ErrNoLine) {
		t.Errorf("one that stays and says nothing ends with %v", err)
	}
	for _, line := range []string{text(at("93.184.215.14:53211"), at("192.0.2.7:25")), of(at("[2606:2800::1]:1"), at("[2001:db8::7]:25"), 4, 0, 0),
		inBytes(0x20, 0x00, make([]byte, 300))} {
		for n := 1; n < len(line); n++ {
			if got, err := proxyline.Read(strings.NewReader(line[:n])); !errors.Is(err, proxyline.ErrNoLine) || got.IsValid() {
				t.Errorf("the first %d bytes of %q are from %v with %v", n, line, got, err)
			}
		}
	}
}

// TestALineIsReadOffAConnection as the engine has one, whose deadline ends the wait. What the client says
// behind the line comes in the same packet, and is there for whoever reads next.
func TestALineIsReadOffAConnection(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	connect := func(says string) net.Conn {
		t.Helper()
		out, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = out.Close() })
		if _, err := io.WriteString(out, says); err != nil {
			t.Fatal(err)
		}
		in, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = in.Close() })
		return in
	}
	in := connect(text(at("93.184.215.14:53211"), at("192.0.2.7:25")) + behind)
	if got, err := proxyline.Read(in); err != nil || got.String() != "93.184.215.14" {
		t.Fatalf("the line is from %v with %v", got, err)
	}
	if next, err := bufio.NewReader(in).ReadString('\n'); err != nil || next != behind {
		t.Errorf("behind the line stands %q with %v", next, err)
	}
	silent := connect("")
	if err := silent.SetReadDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := proxyline.Read(silent); !errors.Is(err, proxyline.ErrNoLine) {
		t.Errorf("one that says nothing ends with %v", err)
	}
}

// anyEnd is an address and a port that r makes up.
func anyEnd(r *rand.Rand, size int) netip.AddrPort {
	raw := make([]byte, size)
	for i := range raw {
		raw[i] = byte(r.Uint32()) //nolint:gosec // a byte of it is what is wanted
	}
	if r.IntN(4) == 0 { // so that some have the "::" of a run of zeroes
		clear(raw[r.IntN(size):])
	}
	address, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(address, uint16(r.Uint32())) //nolint:gosec // as above
}

// TestAnyWriterIsNamed: twenty thousand connections that nobody chose, each in both ways, are from whom
// their lines say, and the talk behind them stays whole.
func TestAnyWriterIsNamed(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(2026, 12))
	for range 20000 {
		size := 4 << (2 * r.IntN(2)) // of IPv4 or of IPv6
		client, server := anyEnd(r, size), anyEnd(r, size)
		more := make([]byte, r.IntN(217-2*size-4))
		for _, line := range []string{text(client, server), of(client, server, more...)} {
			from := strings.NewReader(line + behind)
			got, err := proxyline.Read(from)
			left, _ := io.ReadAll(from)
			if err != nil || got != client.Addr().Unmap() || string(left) != behind {
				t.Fatalf("%q is from %v with %v and leaves %q, want %v", line, got, err, left, client.Addr())
			}
		}
	}
}

// counted says how much was read.
type counted struct {
	from io.Reader
	n    int
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.from.Read(p)
	c.n += n
	return n, err
}

// FuzzRead: whatever stands in front of a connection, nothing breaks, no more is read than a line may
// have and exactly the line where it is a good one, and whoever is named by a line of text is named by the
// same line written anew. What a load balancer says of itself may be of any length.
func FuzzRead(f *testing.F) {
	v4, mx4 := at("93.184.215.14:53211"), at("192.0.2.7:25")
	v6, mx6 := at("[2606:2800:21f::1]:53211"), at("[2001:db8::7]:25")
	for _, line := range []string{
		"", behind, text(v4, mx4), text(v6, mx6), of(v4, mx4), of(v6, mx6, 3, 0, 4, 1, 2, 3, 4), "PROXY UNKNOWN\r\n",
		"PROXY UNKNOWN \r\n", inBytes(0x20, 0, nil), inBytes(0x20, 0x41, make([]byte, 300)), inBytes(0x21, 0x31, make([]byte, 216)), inBytes(0x21, 0x11, nil),
	} {
		f.Add([]byte(line + behind))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		from := &counted{from: bytes.NewReader(raw)}
		client, err := proxyline.Read(from)
		if err != nil {
			if client.IsValid() || !errors.Is(err, proxyline.ErrNoLine) && !errors.Is(err, proxyline.ErrNothing) {
				t.Fatalf("%q is from %v with %v", raw, client, err)
			}
			if own := bytes.HasPrefix(raw, []byte("\r\n\r\n\x00\r\nQUIT\n\x20")); from.n > 16+216 && !own {
				t.Fatalf("%d bytes of %q were read", from.n, raw)
			}
			return
		}
		var whole int
		if bytes.HasPrefix(raw, []byte("PROXY ")) {
			whole = bytes.Index(raw, []byte("\r\n")) + 2
			if whole > 107 {
				t.Fatalf("a line of %d bytes is one: %q", whole, raw)
			}
			if client.IsValid() {
				word := strings.Fields(string(raw[:whole]))
				if len(word) != 6 || netip.MustParseAddr(word[2]).Unmap() != client {
					t.Fatalf("%q is from %v", raw[:whole], client)
				}
			}
		} else {
			whole = 16 + int(binary.BigEndian.Uint16(raw[14:]))
		}
		if from.n != whole {
			t.Fatalf("%d bytes were read of a line of %d: %q", from.n, whole, raw)
		}
	})
}
