package config

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/seat/placement"
)

// EMAIL IS TAKEN AT PORT 25 AND AT EVERY ADDRESS, unless the file says otherwise: nobody
// who writes to an agent can learn of another port.
//
// Mutation: give another default, or hand on a port of 0, which is any free one.
func TestEmailIsTakenAtPort25UnlessTheFileSaysOtherwise(t *testing.T) {
	t.Parallel()
	for doc, want := range map[string]string{
		"":                                 ":25",
		"mail:\n  port: 2525\n":            ":2525",
		"mail:\n  host: 203.0.113.7\n":     "203.0.113.7:25",
		"mail: {host: \"::1\", port: 2}\n": "[::1]:2",
	} {
		b, err := ParseRunnableBootstrap([]byte("stream:\n  store_dir: /var/js\n"+doc), EnvOnly())
		if err != nil {
			t.Fatalf("%q is refused: %v", doc, err)
		}
		if got := b.Mail.Address(); got != want {
			t.Errorf("%q takes email at %s, want %s", doc, got, want)
		}
	}
}

// A HOST THAT IS NO ADDRESS OF A MACHINE, AND A PORT THAT IS NONE, ARE REFUSED. The name of
// the mail server is what gets written there by mistake, and the refusal says where that goes.
//
// So is a load balancer that is no address and no network, and one that would be everybody.
//
// Mutations: take a name for a host, or an address with a zone; let a negative port through; take
// /0 for a load balancer.
func TestTheMailBlockTakesAnAddressAndAPort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		doc, path, says string
		kind            error
	}{
		{"mail:\n  host: mx.agents.example.com\n", "mail.host", "`email.server_name`", ErrShape},
		{"mail:\n  host: localhost\n", "mail.host", "is not an IP address", ErrShape},
		{"mail:\n  host: \"203.0.113.7:25\"\n", "mail.host", "is not an IP address", ErrShape},
		{"mail:\n  host: \"fe80::1%eth0\"\n", "mail.host", "is not an IP address", ErrShape},
		{"mail:\n  port: -1\n", "mail.port", "a port 1..65535", ErrOutOfRange},
		{"mail:\n  port: 65536\n", "mail.port", "a port 1..65535", ErrOutOfRange},
		{proxies("lb.example.com"), "mail.trusted_proxies[0]", "neither an IP address nor a network", ErrShape},
		{proxies(`"192.0.2.4:25"`), "mail.trusted_proxies[0]", "neither an IP address nor a network", ErrShape},
		{proxies(`"fe80::1%eth0"`), "mail.trusted_proxies[0]", "neither an IP address nor a network", ErrShape},
		{proxies(`""`), "mail.trusted_proxies[0]", "neither an IP address nor a network", ErrShape},
		{proxies("192.0.2.4", "192.0.2.4/28"), "mail.trusted_proxies[1]", "Write 192.0.2.0/28", ErrShape},
		{proxies("0.0.0.0/0"), "mail.trusted_proxies[0]", "believes everybody", ErrShape},
		{proxies(`"::/0"`), "mail.trusted_proxies[0]", "believes everybody", ErrShape},
		{proxies(`"::ffff:192.0.2.4"`), "mail.trusted_proxies[0]", "such as 192.0.2.4", ErrShape},
		{proxies(`"::ffff:192.0.2.0/124"`), "mail.trusted_proxies[0]", "such as 192.0.2.0", ErrShape},
	} {
		err := rejectsBootstrap(t, "stream:\n  store_dir: /var/js\n"+tc.doc, tc.path)
		if !errors.Is(err, tc.kind) || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%q is refused with %v, want %v that says %q", tc.doc, err, tc.kind, tc.says)
		}
	}
}

// proxies is a mail block with these as its load balancers.
func proxies(entries ...string) string {
	return "mail:\n  trusted_proxies: [" + strings.Join(entries, ", ") + "]\n"
}

// NOBODY'S PROXY LINE IS BELIEVED BUT THAT OF A LOAD BALANCER THE FILE NAMES, by its address or by
// its network, and an address alone is that one machine.
//
// Mutations: believe everybody where none is named; take an address for the network around it.
func TestOnlyANamedLoadBalancerIsBelieved(t *testing.T) {
	t.Parallel()
	b, err := ParseRunnableBootstrap([]byte("stream:\n  store_dir: /var/js\n"+
		proxies("192.0.2.4", "198.51.100.0/28", `"2001:db8::/64"`)), EnvOnly())
	if err != nil {
		t.Fatal(err)
	}
	for peer, want := range map[string]bool{
		"192.0.2.4": true, "::ffff:192.0.2.4": true, "192.0.2.5": false,
		"198.51.100.0": true, "198.51.100.15": true, "198.51.100.16": false,
		"2001:db8::9": true, "2001:db8:0:1::9": false, "127.0.0.1": false,
	} {
		if got := b.Mail.Trusts(netip.MustParseAddr(peer)); got != want {
			t.Errorf("%s is believed %v, want %v", peer, got, want)
		}
		if (Mail{Port: 2525}).Trusts(netip.MustParseAddr(peer)) {
			t.Errorf("%s is believed where the file names nobody", peer)
		}
	}
	if (Mail{TrustedProxies: []string{"192.0.2.4"}}).IsZero() {
		t.Error("a block that only names a load balancer counts as none")
	}
}

// ONE PORT IS NOT GIVEN AWAY TWICE. The mail server's counts as soon as the file asks for a
// mail server, by its roles or by the block, and not on a node that only left its roles out:
// nearly each of them has a company without email.
//
// Mutations: leave the mail port out of the listeners; count it on every node; count it on one
// without the role.
func TestTheMailPortIsNoOtherListeners(t *testing.T) {
	t.Parallel()
	const at25 = "stream:\n  store_dir: /var/js\n  leaf:\n    port: 25\ncoordination:\n  type: embedded-kv\n"
	for name, tc := range map[string]struct {
		doc   string
		clash bool
	}{
		"no word of email":         {at25, false},
		"the role named":           {"node:\n  roles: [data, mail]\n" + at25, true},
		"the block written":        {"mail:\n  port: 25\n" + at25, true},
		"another port":             {"node:\n  roles: [data, mail]\nmail:\n  port: 2525\n" + at25, false},
		"a node without the role":  {"node:\n  roles: [data, seats]\nmail:\n  port: 25\n" + at25, false},
		"two addresses of its own": {"mail:\n  host: 203.0.113.7\n" + strings.Replace(at25, "leaf:\n", "leaf:\n    host: 10.0.0.4\n", 1), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseRunnableBootstrap([]byte(tc.doc), EnvOnly())
			if clash := err != nil && strings.Contains(err.Error(), "port 25 is also mail.port"); clash != tc.clash {
				t.Fatalf("refused with %v; a clash of the two ports is %v", err, tc.clash)
			}
			if err != nil && !tc.clash {
				t.Fatalf("refused with %v, want it to load", err)
			}
		})
	}
}

// A `mail` BLOCK THAT NOTHING READS IS SAID, since whoever wrote it believes that this node
// takes email.
//
// Mutation: say nothing, or say it of a node that has the role.
func TestAMailBlockThatNothingReadsIsSaid(t *testing.T) {
	t.Parallel()
	for roles, said := range map[string]bool{
		"":                                false,
		"node:\n  roles: [data, mail]\n":  false,
		"node:\n  roles: [data, seats]\n": true,
		"node:\n  roles: [data, gitlet, ingress]\n": true,
	} {
		b, err := ParseRunnableBootstrap([]byte(roles+"stream:\n  store_dir: /var/js\nmail:\n  port: 2525\n"), EnvOnly())
		if err != nil {
			t.Fatalf("%q is refused: %v", roles, err)
		}
		found := false
		for _, w := range b.Warnings() {
			if w.Path == "mail" {
				found = true
				if !strings.Contains(w.Message, string(placement.RoleMail)) {
					t.Errorf("the warning doesn't name the role: %s", w.Message)
				}
			}
		}
		if found != said {
			t.Errorf("%q: the block is said to be read by nothing %v, want %v", roles, found, said)
		}
	}
}
