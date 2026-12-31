package mailserver

import (
	"net"
	"slices"
	"strings"
)

// Names is who asks the DNS about email, for every part of the engine: the DNS servers of this
// machine ([dnsServers]), and nothing that this machine says of a name by itself ([Asker]).
func Names() *Asker { return machinesDNS }

// errNone is that there is no such record.
var errNone error = &net.DNSError{Err: "there is no such record", IsNotFound: true}

// inside are the ends of names that nobody has on the internet, and that somebody may have in
// his own network: to ask for one there is to show a stranger what is in it. They are
// invalid, localhost and test (RFC 6761), local (RFC 6762) with those that its appendix G
// found in use, onion (RFC 7686), home.arpa (RFC 8375), alt (RFC 9476), and mail, which ICANN
// gives to nobody, as corp and home.
var inside = []string{".alt", ".corp", ".home", ".home.arpa", ".internal", ".intranet", ".invalid", ".lan", ".local",
	".localhost", ".mail", ".onion", ".private", ".test"}

// absolute is name with a dot at its end, and whether it can be one on the internet: a name
// of one label is one inside a network too.
func absolute(name string) (string, bool) {
	name = strings.TrimSuffix(name, ".")
	is := strings.Contains(name, ".") && isName(name+".") && !slices.ContainsFunc(inside, func(end string) bool {
		return len(name) >= len(end) && strings.EqualFold(name[len(name)-len(end):], end)
	})
	return name + ".", is
}

// isName is whether name can be one of a server: it has a letter in it, since the four numbers
// of an address are no name, and nothing that [isAsked] lets no name have.
func isName(name string) bool {
	name = strings.ToLower(name)
	return strings.ContainsAny(name, "abcdefghijklmnopqrstuvwxyz") && isAsked(name)
}
