package config

import (
	"net"
	"net/netip"
	"strconv"

	"github.com/crewlet/crewlet/internal/seat/placement"
)

// ---- mail ------------------------------------------------------------------- //

// Mail is where this node takes the agents' email from other mail servers. Read on a node
// with the mail role, and opened only while the company has email on and every test of the
// mail server says yes (`crewlet email status`).
//
// Tier A because it is about this machine's network card and its firewall. Everything else
// of the agents' email is the company's ([Email]).
type Mail struct {
	// Host is an address of this machine, and never a name: what a name leads to can change
	// at any time, and the node would then listen somewhere else after its next start.
	Host string `yaml:"host,omitempty" json:"host,omitempty" js:"maxlen=45" desc:"The one IP address of this machine at which this node takes the agents' email, such as 203.0.113.7. Unset = every address the machine has. Name one where another mail program of the machine has port 25 at another address, as the one many Linux systems come with has at 127.0.0.1."`

	// Port is where it listens. 0 is [DefaultMailPort].
	Port int `yaml:"port,omitempty" json:"port,omitempty" js:"min=0;max=65535" desc:"The port at which this node takes the agents' email. 0 = 25, the only one that other mail servers come to. Another one is for a machine whose firewall leads port 25 to it, where Crewlet may not open a port below 1024 itself."`
}

// DefaultMailPort is where a mail server listens for others (RFC 5321, section 4.5.4.2).
// They have no way to learn of another one.
const DefaultMailPort = 25

// IsZero lets an unset block drop out of a JSON round trip.
func (m Mail) IsZero() bool { return m == Mail{} }

// ListensOn is the port this node takes email on.
func (m Mail) ListensOn() int {
	if m.Port == 0 {
		return DefaultMailPort
	}
	return m.Port
}

// Address is where this node takes email, as a listener is opened at it.
func (m Mail) Address() string { return net.JoinHostPort(m.Host, strconv.Itoa(m.ListensOn())) }

func (m Mail) validate(path Path) error {
	var p problems
	if m.Port < 0 || m.Port > 65535 {
		p.add(at(path, "port"), ErrOutOfRange, "must be 0 (which is %d) or a port 1..65535, got %d",
			DefaultMailPort, m.Port)
	}
	if m.Host == "" {
		return p.err()
	}
	if ip, err := netip.ParseAddr(m.Host); err != nil || ip.Zone() != "" {
		p.add(at(path, "host"), ErrShape, "%q is not an IP address: write one that this machine has, such as "+
			"203.0.113.7, or leave it out for all of them. A name goes into `email.server_name`, "+
			"in the company's settings", m.Host)
	}
	return p.err()
}

// asksForMail reports whether this file says that its node is a mail server, rather than
// leaving out its roles, which is every role: nearly every such node has a company without
// email, and is held to no port that it never opens.
func (b *Bootstrap) asksForMail() bool {
	return b.Profile("").RunsMail() && (b.Node.Roles != nil || !b.Mail.IsZero())
}

// mailWarnings is a `mail` block that nothing reads.
func (b *Bootstrap) mailWarnings() []Warning {
	if b.Mail.IsZero() || b.Profile("").RunsMail() {
		return nil
	}
	return []Warning{advisory(field("mail"), "is set and this node is no mail server (node.roles names no \""+
		string(placement.RoleMail)+"\"), so nothing reads it")}
}
