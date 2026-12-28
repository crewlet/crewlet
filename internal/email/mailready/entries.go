package mailready

import (
	"cmp"
	"crypto"
	"net/netip"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailout"
)

// The names that [Judge] answers by, one for each kind of entry.
const (
	TestMX    = "mx"
	TestA     = "a"
	TestSPF   = "spf"
	TestDKIM  = "dkim"
	TestDMARC = "dmarc"
	// TestCAA is advice: its no holds nothing back. An agent reads what is written to
	// postmaster@ the domain, and until March 2028 a certificate authority may send there the
	// code that proves whose a domain is (CA/Browser Forum, ballot SC-090). Whoever talked the
	// agent into passing it on had a certificate for the domain.
	TestCAA     = "caa"
	TestReverse = "reverse_name"
)

// Want is what the entries are made of.
type Want struct {
	// Domain is what stands behind the @ of every agent's address.
	Domain string
	// Server is the mail server's own name, which email comes in at. Empty is mx. and Domain.
	Server string
	// Outgoing is the name it says when it sends, and empty where that is Server. Where it is
	// another one email leaves from another address than it comes in at, as behind a load balancer.
	Outgoing string
	// Relay is the mail server of somebody else's that the company's email leaves through, and
	// empty where it goes straight to the receivers' own.
	Relay string
	// Addresses are the IPv4 addresses that the mail servers have, and send from without a
	// Relay. None where nobody knows them. Beside an Outgoing they are where email leaves from
	// alone, and nobody here knows where it comes in.
	Addresses []netip.Addr
	// Own is the one address that [Judge] answers for, where a server asks for itself: what
	// another one lacks is no fault of its. The zero address is all of them.
	Own netip.Addr
	// Key signs every email. Its other half stands in the DNS.
	Key crypto.Signer
}

// whole is w with every name in it, in lower case.
func (w Want) whole() Want {
	w.Domain = strings.ToLower(w.Domain)
	w.Server = cmp.Or(strings.ToLower(w.Server), "mx."+w.Domain)
	w.Outgoing = cmp.Or(strings.ToLower(w.Outgoing), w.Server)
	return w
}

// apart is whether email leaves by another name than it comes in at, for w with every name in it.
func (w Want) apart() bool { return w.Outgoing != w.Server }

// sends is the addresses that an email has to be proven from, none where nobody knows them.
func (w Want) sends() []netip.Addr {
	if w.Own.IsValid() {
		return []netip.Addr{w.Own}
	}
	return w.Addresses
}

// Entry is one entry, in the parts a provider of DNS asks for.
type Entry struct {
	// Test is what [Judge] says of it by. Several entries of a kind have one answer.
	Test string `json:"test"`
	// Type is the entry's. A PTR is the reverse name, which is set where the server is
	// rented and not with the domain's own.
	Type string `json:"type"`
	Name string `json:"name"`
	// Value is empty where nobody here knows it: in an A entry the server's address, and in the
	// SPF entry what a relay's own pages ask for.
	Value string `json:"value,omitempty"`
	// Split is a long Value in the pieces a TXT entry is made of, for a form that takes no
	// longer one. Nil where Value is one piece.
	Split []string `json:"split,omitempty"`
}

// String is e in one line, for a sentence that says what to enter.
func (e Entry) String() string {
	return strings.TrimSpace(e.Type + " " + e.Name + " " + e.Value)
}

// aPiece is the longest string of a TXT entry, whose length is one byte (RFC 1035 section
// 3.3.14).
const aPiece = 255

// Entries is every entry that w needs, in the order somebody enters them: the ones that lead
// here, the ones that prove an email, the advice, and what is set at the server's host, which
// nobody looks at behind a relay. None without a domain and a key.
func Entries(w Want) []Entry {
	w = w.whole()
	if w.Domain == "" || w.Key == nil {
		return nil
	}
	selector, err := mailout.Selector(w.Key.Public())
	if err != nil {
		return nil // no key an email is signed with
	}
	key, err := mailout.KeyRecord(w.Key.Public())
	if err != nil {
		return nil
	}
	senders := spf(w)
	out := append([]Entry{{Test: TestMX, Type: "MX", Name: w.Domain, Value: "10 " + w.Server + "."}}, leads(w)...)
	out = append(out,
		Entry{Test: TestSPF, Type: "TXT", Name: w.Domain, Value: senders, Split: split(senders)},
		Entry{Test: TestDKIM, Type: "TXT", Name: selector + "._domainkey." + w.Domain, Value: key, Split: split(key)},
		Entry{Test: TestDMARC, Type: "TXT", Name: "_dmarc." + w.Domain, Value: "v=DMARC1; p=reject; aspf=s"},
		Entry{Test: TestCAA, Type: "CAA", Name: w.Domain, Value: `0 issue ";"`})
	if w.Relay != "" {
		return out
	}
	for _, address := range w.Addresses {
		out = append(out, Entry{Test: TestReverse, Type: "PTR", Name: address.String(), Value: w.Outgoing + "."})
	}
	return out
}

// leads is the A entries, one for each address, or one without where none is known. Where email
// leaves by another name that one has the addresses, and nobody here knows the other's.
func leads(w Want) []Entry {
	none := []Entry{{Test: TestA, Type: "A", Name: w.Server}}
	if w.apart() && w.Relay != "" {
		return none
	}
	var out []Entry
	for _, address := range w.Addresses {
		out = append(out, Entry{Test: TestA, Type: "A", Name: w.Outgoing, Value: address.String()})
	}
	switch {
	case w.apart() && len(out) == 0:
		return append(none, Entry{Test: TestA, Type: "A", Name: w.Outgoing})
	case w.apart() || len(out) == 0:
		return append(none, out...)
	}
	return out
}

// spf is the SPF entry that lists the mail servers and nobody else, or "" for a relay, whose
// servers its own pages name.
func spf(w Want) string {
	as := ""
	if w.apart() {
		as = neutral
	}
	switch {
	case w.Relay != "":
		return ""
	case len(w.Addresses) == 0:
		return "v=spf1 " + as + "a:" + w.Outgoing + " -all"
	}
	record := "v=spf1"
	for _, address := range w.Addresses {
		record += " " + as + "ip4:" + address.String()
	}
	return record + " -all"
}

// neutral is what SPF says of an address that proves nothing and is no forger's either (RFC 7208,
// section 8.2).
const neutral = "?"

// split is value in pieces, nil where it is one.
func split(value string) []string {
	if len(value) <= aPiece {
		return nil
	}
	var pieces []string
	for piece := range slices.Chunk([]byte(value), aPiece) {
		pieces = append(pieces, string(piece))
	}
	return pieces
}
