// Package seatname is the one name Crewlet suggests or creates for an agent
// seat's identity at any vendor: a key, a user, a system user, a robot, a
// token. Every vendor package names a seat's identity with [For], so a person
// finds every agent's identity under one pattern at every vendor, and no
// vendor package invents a second.
//
// # The name
//
// `crewlet-<handle>`: lowercase letters and digits joined by hyphens; no
// spaces, capitals, dots or other characters; cut to the vendor's length. The
// company is never spelled into the name: a name labels the identity for a
// person at the vendor, where the company is already the account they are in,
// and the vendor's own ID identifies it.
//
// # Each vendor's rule
//
// Each [Rule] is the vendor's published rule for that name, or Crewlet's own
// cap where the vendor publishes none ([Crewlet]). [For] never answers a name
// its rule refuses: [Rule.Check] holds every name it builds, and a handle with
// no letter or digit is named by the fallback `agent`.
package seatname

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Prefix is what every seat's name begins with.
const Prefix = "crewlet"

// fallback names a seat whose handle holds no letter or digit.
const fallback = "agent"

// Rule is one vendor's rule for one name.
type Rule struct {
	// What is what the name names there ("Team key name").
	What string

	// Min and Max bound the name's length in bytes.
	Min, Max int

	// LetterFirst is a vendor whose names must begin with a letter, which
	// `crewlet` always does; kept so [Rule.Check] says so of any name.
	LetterFirst bool

	// Words is the rule as the sheet says it under the name.
	Words string
}

// Crewlet is the cap where a vendor publishes no rule: lowercase letters,
// digits and hyphens, 3 to 30. Thirty fits every vendor's field Crewlet has
// met and keeps a name readable in a vendor's list.
var Crewlet = Rule{What: "Name", Min: 3, Max: 30, LetterFirst: true,
	Words: "Lowercase letters, digits and hyphens, at most 30."}

// MetaAds is a system user's name: Meta publishes no rule.
var MetaAds = with(Crewlet, "System user name")

// with is r naming what.
func with(r Rule, what string) Rule {
	r.What = what
	return r
}

// shape is what a whole name may be, compiled at first use: Gitlet's push hook
// is this binary and pays every package's init (cmd/crewlet's hookinit_test.go).
var shape = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`) })

// Check is what the rule refuses in name, nil where it allows it.
func (r Rule) Check(name string) error {
	var problems []string
	if len(name) < r.Min {
		problems = append(problems, fmt.Sprintf("shorter than %d", r.Min))
	}
	if len(name) > r.Max {
		problems = append(problems, fmt.Sprintf("longer than %d", r.Max))
	}
	if !shape().MatchString(name) {
		problems = append(problems, "holds a character "+r.What+" refuses, or a separator at either end")
	}
	if r.LetterFirst && (name == "" || name[0] < 'a' || name[0] > 'z') {
		problems = append(problems, "does not begin with a letter")
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("seatname: %q: %s", name, strings.Join(problems, ", "))
}

// slug is s as lowercase letters and digits joined by hyphens: every other run of
// characters is one hyphen, and none is left at either end.
func slug(s string) string {
	var b strings.Builder
	pending := false
	for _, c := range strings.ToLower(s) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			if pending && b.Len() > 0 {
				b.WriteByte('-')
			}
			pending = false
			b.WriteRune(c)
			continue
		}
		pending = true
	}
	return b.String()
}

// For is the name of seat handle under rule r: `crewlet-<handle>`, cut to fit. It
// panics where the name breaks r, which only a rule too narrow for `crewlet`
// itself can cause: a programming error in a [Rule], never an input's.
func For(r Rule, handle string) string {
	words := slug(handle)
	if words == "" {
		words = fallback
	}
	name := Prefix + "-" + words
	name = strings.TrimRight(name[:min(r.Max, len(name))], "-")
	if err := r.Check(name); err != nil {
		panic(err)
	}
	return name
}
