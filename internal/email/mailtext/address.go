package mailtext

import (
	"errors"
	"fmt"
	"iter"
	"net/mail"
	"strings"
	"unicode"

	"golang.org/x/net/publicsuffix"
)

// How long an address may be, by RFC 5321: its domain, and all of it in a path.
const (
	maxDomain  = 253
	maxLabel   = 63
	maxAddress = 254
)

// MaxLocal is the longest name before the @ that every server takes (RFC 5321 section
// 4.5.3.1.1), and what an address of the engine's own keeps to. Somebody else's may be
// longer: large senders write the recipient's whole address into the one that failures
// go back to, and whoever refuses that refuses their mail.
const MaxLocal = 64

// MaxHelo is the longest name a mail server may give itself: no domain is longer (RFC 5321
// section 4.5.3.1.2). A longer one is none, wherever it is read.
const MaxHelo = 255

// ErrAddress is a text that is no address, or one the engine does not take.
var ErrAddress = errors.New("not an email address")

// Address is one email address. The zero one is none, as in the empty return address
// of a notice (`<>`).
type Address struct{ local, domain string }

// Local is what stands before the @, as it was written.
func (a Address) Local() string { return a.local }

// Domain is what stands behind the @, in lower case.
func (a Address) Domain() string { return a.domain }

// IsZero is whether this is no address.
func (a Address) IsZero() bool { return a == Address{} }

// String is the address as it is written, or nothing where it is none.
func (a Address) String() string {
	if a.IsZero() {
		return ""
	}
	return a.local + "@" + a.domain
}

// Key is what two spellings of one address have in common: all of it in lower case. It
// is for comparing and counting, and never for writing to.
func (a Address) Key() string { return strings.ToLower(a.String()) }

// StandsIn is whether the address stands in a text, and is no part of a longer one there. It is read as
// somebody copies one from a text, and as programs that make a link of one do: a bar, a brace, a slash or an
// equals sign before it is the text's, as in a table or in email=tom@example.org, though RFC 5322 lets a name
// begin with one. The name is as it stands there or all in small letters: a choice between the two at each
// letter would tell something that the text does not. A domain leaves no such choice, and may be in its own
// alphabet there.
func (a Address) StandsIn(text string) bool {
	for range a.places(text) {
		return true
	}
	return false
}

// Without is a text with mark in the place of the address, wherever that stands in it ([Address.StandsIn]).
func (a Address) Without(text, mark string) string {
	var out strings.Builder
	last := 0
	for from, to := range a.places(text) {
		out.WriteString(text[last:from] + mark)
		last = to
	}
	return out.String() + text[last:]
}

// places are where the address stands in a text, from and to in bytes.
func (a Address) places(text string) iter.Seq2[int, int] {
	return func(yield func(from, to int) bool) {
		for at := range len(text) {
			from := at - len(a.local)
			if text[at] != '@' || a.IsZero() || from < 0 || text[from:at] != a.local && strings.ToLower(text[from:at]) != a.local {
				continue
			}
			before := text[:from]
			if ahead := before[len(strings.TrimRightFunc(before, mayStandAhead)):]; strings.ContainsFunc(ahead, isLatin) {
				continue
			}
			name := text[at+1:]
			host := mailHostIn(strings.TrimRight(name[:nameLength(name)], ends))
			if asciiHost(host) == a.domain && !yield(from, at+1+len(host)) {
				return
			}
		}
	}
}

// mayStandAhead is whether a sign before a name can be more of it, to whoever reads an address in a text.
func mayStandAhead(c rune) bool {
	return isLatin(c) || unicode.IsMark(c) || strings.ContainsRune("+%'.-_", c)
}

// isLatin is whether a sign is a digit or a letter of the alphabet that an address is written in, with an
// accent or without. One of another script that touches it is a word beside it, as where Korean says to whom.
func isLatin(c rune) bool { return isAlphanumeric(c) || unicode.Is(unicode.Latin, c) }

// MarshalText is [Address.String].
func (a Address) MarshalText() ([]byte, error) { return []byte(a.String()), nil }

// UnmarshalText reads what [Address.MarshalText] wrote, and refuses anything else.
func (a *Address) UnmarshalText(text []byte) (err error) {
	if len(text) == 0 {
		*a = Address{}
		return nil
	}
	*a, err = ParseAddress(string(text))
	return err
}

// ParseAddress reads one address with nothing around it. Its error is an [ErrAddress].
func ParseAddress(text string) (Address, error) {
	at := strings.LastIndexByte(text, '@')
	if at < 0 {
		return Address{}, fmt.Errorf("%w: it has no @", ErrAddress)
	}
	if len(text) > maxAddress {
		return Address{}, fmt.Errorf("%w: it is longer than %d characters", ErrAddress, maxAddress)
	}
	local := text[:at]
	for part := range strings.SplitSeq(local, ".") {
		if part == "" || strings.ContainsFunc(part, func(r rune) bool { return !isAtom(r) }) {
			return Address{}, fmt.Errorf("%w: what stands before the @ is not letters, digits and single dots, "+
				"with the signs that need no quotes", ErrAddress)
		}
	}
	domain, err := ParseDomain(text[at+1:])
	if err != nil {
		return Address{}, err
	}
	return Address{local: local, domain: domain}, nil
}

// isAtom is whether a name before the @ may hold r without quotes, a dot aside (atext,
// RFC 5322 section 3.2.3).
func isAtom(r rune) bool {
	return isAlphanumeric(r) || (r < 0x80 && strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", r))
}

func isAlphanumeric(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
}

// ParseDomain reads a mail domain and returns it in lower case. Its error is an
// [ErrAddress].
func ParseDomain(text string) (string, error) {
	if len(text) > maxDomain {
		return "", fmt.Errorf("%w: its domain is longer than %d characters", ErrAddress, maxDomain)
	}
	labels := strings.Split(text, ".")
	for _, l := range labels {
		if l == "" || len(l) > maxLabel || l[0] == '-' || l[len(l)-1] == '-' ||
			strings.ContainsFunc(l, func(r rune) bool { return !isAlphanumeric(r) && r != '-' }) {
			return "", fmt.Errorf("%w: its domain is not names of letters, digits and hyphens with dots between them", ErrAddress)
		}
	}
	// A name of one label is one inside somebody's own network, and one whose last
	// label is a number is an IP address.
	if last := labels[len(labels)-1]; len(labels) < 2 || strings.Trim(last, "0123456789") == "" {
		return "", fmt.Errorf("%w: its domain is not one on the internet", ErrAddress)
	}
	return strings.ToLower(text), nil
}

// Registered is the domain that somebody registered to have domain below it, such as
// example.co.uk for mail.example.co.uk. It is by the list at publicsuffix.org, and domain
// itself where that has it. domain is in lower case, as [Address.Domain] is.
func Registered(domain string) string {
	if own, err := publicsuffix.EffectiveTLDPlusOne(domain); err == nil {
		return own
	}
	return domain
}

// Named is an address on a header line, with the name that stands beside it.
type Named struct {
	// Name is what the writer called it, decoded. It proves nothing, and may be
	// another address.
	Name    string
	Address Address
}

// ParseAddresses reads the addresses of one header line, such as From or To, whose
// folds are taken out ([Field].Value). Groups are read as what is in them. One address
// that is none has the whole line refused, since what is left of it would be read as if
// that one had not stood there. An empty line has none. Its error is an [ErrAddress].
func ParseAddresses(line string) ([]Named, error) {
	line = legible(line)
	if strings.TrimSpace(line) == "" {
		return nil, nil
	}
	list, err := (&mail.AddressParser{WordDecoder: words}).ParseList(line)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAddress, err)
	}
	named := make([]Named, 0, len(list))
	for _, a := range list {
		address, err := ParseAddress(a.Address)
		if err != nil {
			return nil, err
		}
		named = append(named, Named{Name: tidy(a.Name), Address: address})
	}
	return named, nil
}

// LastAddress is the address that a line of receivers ends in, in the only angle brackets on it, and none
// where there is no such one. It is for a line that [ParseAddresses] refuses: many a program writes the name
// in front without the quotes it needs, as in `kim@example.com <kim@example.com>`. THAT NAME IS WHAT THE
// RECEIVER CALLS HIMSELF, so an address in it says nothing, and beside other brackets nobody can tell
// which ones are the program's.
func LastAddress(line string) Address {
	_, last, _ := strings.Cut(line, "<")
	text, rest, isShut := strings.Cut(last, ">")
	if a, err := ParseAddress(text); err == nil && isShut && rest == "" {
		return a
	}
	return Address{}
}
