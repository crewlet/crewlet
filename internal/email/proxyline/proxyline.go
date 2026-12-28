// Package proxyline reads the PROXY line, by which a load balancer says whom it brings.
//
// A load balancer that is a proxy opens a connection of its own to the mail server, so the
// server sees the balancer's address for every writer. The line in front of the talk names the
// address that has connected to the balancer. There are two ways to write it, one line of text
// and one of bytes (https://www.haproxy.org/download/3.1/doc/proxy-protocol.txt), and [Read]
// takes both.
//
// # Whose line
//
// WHOEVER MAY SEND ONE IS WHOEVER HE SAYS HE IS, and every rule against spam and the proof of who
// wrote rest on the address. So the caller asks first who has connected, and reads a line from
// its own load balancers alone (`mail.trusted_proxies`). The protocol asks for the same: nobody
// guesses whether a line is there. Nobody else is believed, and [Begins] is only for saying that a
// load balancer sends one whom nobody has listed.
//
// # Not one byte more
//
// A mail server speaks first, and the talk happens in another process, which gets the
// connection and nothing that was read from it. So what stands behind the line has to be there still:
// [Read] never asks for more than what the shortest line has, or what the one at hand has said that
// it has, and looks for the end of a line of text byte by byte. That is a hundred reads at most, once
// for each connection.
//
// What it reads is the load balancer's and no stranger's: two addresses, two ports, and in the
// second way what else the balancer has to say, which is thrown away. That is why the engine itself
// may read it, which opens nothing else that comes in at this port.
package proxyline

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

const (
	// shortest is what every line has at least: "PROXY UNKNOWN" with its line end. The other way
	// has 16 before its addresses.
	shortest = 15
	// longestText is the longest line of text, its line end included, by section 2.1 of the protocol.
	longestText = 107
	// fixed is what a line of bytes begins with, and longestRest what may follow: the two names of
	// 108 bytes each that are the longest addresses of section 2.2. The addresses of IPv6 leave 180 of
	// them to what else a load balancer says, such as a checksum.
	fixed, longestRest = 16, 216
)

// signature is what a line of bytes begins with, and inText what one of text does.
var signature, inText = []byte("\r\n\r\n\x00\r\nQUIT\n"), []byte("PROXY ")

// ToKnow is how many bytes show whether they are a line's ([Begins]).
const ToKnow = 12

// Begins is whether said is how a line begins, for whoever only wants to know that one stands there. The
// protocol has it sent in one go, so there is no more to wait for.
func Begins(said []byte) bool {
	return bytes.HasPrefix(said, signature) || bytes.HasPrefix(said, inText)
}

var (
	// ErrNothing says that whoever connected left without a byte, as a load balancer does that only
	// looks whether somebody is there.
	ErrNothing = errors.New("proxyline: the connection ended before its first byte")
	// ErrNoLine says that no good line came: something else did, or a part of one, or nothing in time.
	ErrNoLine = errors.New("proxyline: no PROXY line stands in front of the connection")
)

// Read takes the line off the front of a connection, and leaves everything behind it. client is the
// address that has connected to the load balancer, and THE ZERO ONE WHERE THE LINE NAMES NONE: the
// balancer speaks for itself, as when it looks whether the server is well, or doesn't know.
//
// Every other end of it is [ErrNothing] or [ErrNoLine]. How long to wait is the caller's to say, with
// a deadline of the connection: the protocol asks for three seconds at least, so that one lost packet
// is no reason to give up.
func Read(from io.Reader) (client netip.Addr, err error) {
	line := make([]byte, shortest, fixed+longestRest)
	switch n, err := io.ReadFull(from, line); {
	case err == nil:
	case n == 0 && !errors.Is(err, os.ErrDeadlineExceeded):
		return netip.Addr{}, ErrNothing
	default:
		return netip.Addr{}, fmt.Errorf("%w: %d bytes came, and the shortest has %d", ErrNoLine, n, shortest)
	}
	if bytes.HasPrefix(line, signature) {
		return readBytes(from, line)
	}
	if bytes.HasPrefix(line, inText) {
		return readText(from, line)
	}
	return netip.Addr{}, fmt.Errorf("%w: something else does", ErrNoLine)
}

// readText reads the rest of a line of text, up to its CR LF, and what it says.
func readText(from io.Reader, line []byte) (netip.Addr, error) {
	for !bytes.HasSuffix(line, []byte("\r\n")) {
		if len(line) == longestText {
			return netip.Addr{}, fmt.Errorf("%w: it has no end within %d bytes", ErrNoLine, longestText)
		}
		line = line[:len(line)+1]
		if _, err := io.ReadFull(from, line[len(line)-1:]); err != nil {
			return netip.Addr{}, fmt.Errorf("%w: it broke off after %d bytes", ErrNoLine, len(line)-1)
		}
		if bytes.HasSuffix(line, []byte("\n")) && !bytes.HasSuffix(line, []byte("\r\n")) {
			return netip.Addr{}, fmt.Errorf("%w: it ends in an LF alone", ErrNoLine)
		}
	}
	said := string(line[len(inText) : len(line)-2])
	if said == "UNKNOWN" || strings.HasPrefix(said, "UNKNOWN ") && !strings.ContainsAny(said, "\r\n") {
		return netip.Addr{}, nil
	}
	word := strings.Split(said, " ")
	if len(word) != 5 {
		return netip.Addr{}, fmt.Errorf("%w: it has %d words behind PROXY, want 5", ErrNoLine, len(word))
	}
	client, good := address(word[0], word[1])
	_, goodToo := address(word[0], word[2])
	if !good || !goodToo {
		return netip.Addr{}, fmt.Errorf("%w: it has an address that is none", ErrNoLine)
	}
	if !port(word[3]) || !port(word[4]) {
		return netip.Addr{}, fmt.Errorf("%w: it has a port that is none", ErrNoLine)
	}
	return client, nil
}

// address reads one of a line of text, of the family that the line says.
func address(family, text string) (netip.Addr, bool) {
	at, err := netip.ParseAddr(text)
	if err != nil || at.Zone() != "" {
		return netip.Addr{}, false
	}
	return at.Unmap(), family == "TCP4" && at.Is4() || family == "TCP6" && at.Is6()
}

// port is whether text is a port as a line has to write one, without a zero in front.
func port(text string) bool {
	n, err := strconv.ParseUint(text, 10, 16)
	return err == nil && strconv.FormatUint(n, 10) == text
}

// readBytes reads the rest of a line of bytes, whose length it says itself, and the address in it.
func readBytes(from io.Reader, line []byte) (netip.Addr, error) {
	line = line[:fixed]
	if _, err := io.ReadFull(from, line[shortest:]); err != nil {
		return netip.Addr{}, fmt.Errorf("%w: it broke off after %d bytes", ErrNoLine, shortest)
	}
	how, family, protocol := line[12], line[13]>>4, line[13]&0xf
	length := int(binary.BigEndian.Uint16(line[14:]))
	brokeOff := fmt.Errorf("%w: it broke off behind its first %d bytes", ErrNoLine, fixed)
	const local, proxied = 0x20, 0x21
	switch {
	case how == local:
		// THE BALANCER SPEAKS FOR ITSELF, whatever else it says: section 2.2 has a receiver throw all of
		// that away, its family among it, and leaves no length out.
		if _, err := io.CopyN(io.Discard, from, int64(length)); err != nil {
			return netip.Addr{}, brokeOff
		}
		return netip.Addr{}, nil
	case how != proxied:
		return netip.Addr{}, fmt.Errorf("%w: it is of a version or a kind that isn't there", ErrNoLine)
	case family > 3 || protocol > 2:
		return netip.Addr{}, fmt.Errorf("%w: it is of a family or a protocol that isn't there", ErrNoLine)
	case length > longestRest:
		return netip.Addr{}, fmt.Errorf("%w: it has %d bytes behind the first %d, and %d is the most", ErrNoLine, length, fixed, longestRest)
	}
	rest := line[fixed : fixed+length]
	if _, err := io.ReadFull(from, rest); err != nil {
		return netip.Addr{}, brokeOff
	}
	const overIPv4, overIPv6 = 0x11, 0x21 // TCP, which an email comes over
	size := map[byte]int{overIPv4: 4, overIPv6: 16}[line[13]]
	if size == 0 {
		return netip.Addr{}, nil
	}
	if length < 2*size+4 { // two addresses and two ports
		return netip.Addr{}, fmt.Errorf("%w: it has no room for the addresses that it says it has", ErrNoLine)
	}
	client, _ := netip.AddrFromSlice(rest[:size])
	return client.Unmap(), nil
}
