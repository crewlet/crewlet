package config

import (
	"net"
	"net/netip"
	"slices"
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

	// TrustedProxies are where a load balancer connects from that is a proxy, and so has to say
	// with a PROXY line whom it brings ([Mail.Trusts]).
	//
	// A LIST, NEVER A SWITCH, as `api.trusted_proxies` is one: whoever may send that line names any
	// address on the internet, and every rule against spam and the proof of who wrote rest on it.
	TrustedProxies []string `yaml:"trusted_proxies,omitempty" json:"trusted_proxies,omitempty" desc:"The addresses that a load balancer in front of this node connects from, where it is a proxy that puts a PROXY line (version 1 or 2) before every connection: each an IP address or a network, such as 192.0.2.4 or 192.0.2.0/28. The writer's address is then the one in the line. Nobody else's line is believed, and a proxy that is named here and sends none brings no email. Leave it out where nothing in front of this node hides who connects."`
}

// DefaultMailPort is where a mail server listens for others (RFC 5321, section 4.5.4.2).
// They have no way to learn of another one.
const DefaultMailPort = 25

// IsZero lets an unset block drop out of a JSON round trip.
func (m Mail) IsZero() bool { return m.Host == "" && m.Port == 0 && len(m.TrustedProxies) == 0 }

// ListensOn is the port this node takes email on.
func (m Mail) ListensOn() int {
	if m.Port == 0 {
		return DefaultMailPort
	}
	return m.Port
}

// Address is where this node takes email, as a listener is opened at it.
func (m Mail) Address() string { return net.JoinHostPort(m.Host, strconv.Itoa(m.ListensOn())) }

// Trusts reports whether whoever connects from peer is a proxy of this node's, whose PROXY line
// says who is behind it.
func (m Mail) Trusts(peer netip.Addr) bool {
	peer = peer.Unmap().WithZone("")
	return slices.ContainsFunc(m.TrustedProxies, func(entry string) bool {
		if one, err := netip.ParseAddr(entry); err == nil {
			return one == peer
		}
		block, err := netip.ParsePrefix(entry)
		return err == nil && block.Contains(peer)
	})
}

func (m Mail) validate(path Path) error {
	var p problems
	for i, entry := range m.TrustedProxies {
		p.wrap(checkMailProxy(idx(at(path, "trusted_proxies"), i), entry))
	}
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

// checkMailProxy refuses an entry of `mail.trusted_proxies` that is neither one address nor a
// network. A single address may stand here as it is, since a balancer often has just one, and the
// narrow reading of it believes nobody too many.
func checkMailProxy(path Path, entry string) error {
	one, err := netip.ParseAddr(entry)
	if block, notBlock := netip.ParsePrefix(entry); notBlock == nil {
		one, err = block.Addr(), checkBlock(path, entry, "believes everybody, so whoever writes could say that it "+
			"comes from any address. List your load balancer's own instead, e.g. 192.0.2.0/28")
		if err != nil {
			return err
		}
	}
	var p problems
	switch {
	case err != nil || one.Zone() != "":
		p.add(path, ErrShape, "%q is neither an IP address nor a network: write where your load balancer connects from, "+
			"such as 192.0.2.4 or 192.0.2.0/28", entry)
	case one.Is4In6():
		p.add(path, ErrShape, "%q is an IPv4 address in the writing of IPv6, which nobody connects from: write it as "+
			"IPv4, such as %s", entry, one.Unmap())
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
