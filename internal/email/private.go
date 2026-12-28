package email

import (
	"strings"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// A PRIVATE ADDRESS is one that a single listed system or site was given
// ([Target.Private]). It is a name that says what it is for, a dot, and letters that nobody
// can guess: maya.k7f3q9m2ab. No handle has a dot, so it is never an agent's own.
const (
	// privateLetters are 50 bits. Five wrong addresses end a talk with the mail server
	// (internal/email/door), and who still tried a thousand a second would need some 18,000
	// years to come upon one.
	privateLetters = 10
	// leastLetters are the 30 bits that the longest names leave room for: twelve days at that
	// pace. An address is not all that keeps a stranger out, since what is written to it also
	// has to be proven to come from the system or the site.
	leastLetters = 6
	// MaxPrivateName is how much of a name stands in one.
	MaxPrivateName = mailtext.MaxLocal - len(".") - leastLetters
)

// Private is the private address for name at the company's mail domain. mac is the keyed hash
// of whom it is for (internal/emaildomain's Keys.Private), and has the whole name in it, so two names
// that are cut short to the same letters have two addresses all the same.
func Private(name string, mac [32]byte, domain string) (mailtext.Address, error) {
	name = name[:min(len(name), MaxPrivateName)]
	letters := min(privateLetters, mailtext.MaxLocal-len(name)-len("."))
	return Address(name+"."+strings.ToLower(refSigns.EncodeToString(mac[:])[:letters]), domain)
}
