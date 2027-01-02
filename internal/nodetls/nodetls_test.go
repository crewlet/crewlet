package nodetls_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// identity is node's, holding keys with the first of them active.
func identity(t *testing.T, node string, keys ...string) *nodetls.Identity {
	t.Helper()
	ring := runtoken.Material{ActiveID: keys[0]}
	for _, k := range keys {
		ring.Keys = append(ring.Keys, runtoken.KeyMaterial{ID: k, Material: "material of " + k})
	}
	id, err := nodetls.New(ring, node)
	if err != nil {
		t.Fatalf("make %s's identity: %v", node, err)
	}
	return id
}

// met is what each end of a connection ended with: its error, and the name in the other's certificate.
type met struct {
	dialled, answered error
	dialler, answerer string
}

// meet has a client and a server prove themselves to each other, and each then say a word: a client hears
// only at its first read that the server refused its certificate. OVER A REAL CONNECTION, which holds what one end
// writes while the other turns it away: over net.Pipe each waits for the other to read.
func meet(t *testing.T, client, server *tls.Config) met {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	near, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	var m met
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = far.Close() }()
		m.dialler, m.answered = greet(tls.Server(far, server))
	}()
	m.answerer, m.dialled = greet(tls.Client(near, client))
	_ = near.Close()
	<-done
	return m
}

// greet proves one end, says a word and hears the other's, and names who the other is.
func greet(c *tls.Conn) (string, error) {
	if err := c.Handshake(); err != nil {
		return "", err
	}
	said := make(chan error, 1)
	go func() {
		_, err := c.Write([]byte("hello"))
		said <- err
	}()
	if _, err := io.ReadFull(c, make([]byte, len("hello"))); err != nil {
		return "", err
	}
	if shown := c.ConnectionState().PeerCertificates; len(shown) > 0 {
		return shown[0].Subject.CommonName, <-said
	}
	return "", <-said
}

const protocol = "crewlet-test/1"

func TestTwoNodesWithTheSameKeysProveThemselvesToEachOther(t *testing.T) {
	t.Parallel()
	m := meet(t, identity(t, "agents-1", "k1").Client(protocol), identity(t, "node-0", "k1").Server(protocol))
	if m.dialled != nil || m.answered != nil {
		t.Fatalf("the dialling end %v, the other %v; want both proven", m.dialled, m.answered)
	}
	if m.answerer != "node-0" || m.dialler != "agents-1" {
		t.Errorf("the ends name each other %q and %q, want node-0 and agents-1", m.answerer, m.dialler)
	}
}

func TestANodeWithoutTheKeysProvesNothing(t *testing.T) {
	t.Parallel()
	ours, theirs := identity(t, "node-0", "k1"), named(t, "k1", "another company's material")
	for name, c := range map[string]struct{ client, server *tls.Config }{
		"a stranger that dials":    {knowing(theirs.Client(protocol), ours), ours.Server(protocol)},
		"a stranger that answers":  {ours.Client(protocol), knowing(theirs.Server(protocol), ours)},
		"a dialler that has none":  {bare(ours.Client(protocol)), ours.Server(protocol)},
		"a key under another name": {identity(t, "node-1", "k1").Client(protocol), named(t, "k9", "material of k1").Server(protocol)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if m := meet(t, c.client, c.server); m.dialled == nil || m.answered == nil {
				t.Errorf("the dialling end %v, the other %v; want both refused", m.dialled, m.answered)
			}
		})
	}
}

// knowing is a stranger's configuration that takes other for who it is: an authority's certificate is no secret, and
// its key is what a stranger lacks.
func knowing(c *tls.Config, other *nodetls.Identity) *tls.Config {
	trust := other.Client(protocol).RootCAs
	c.RootCAs, c.ClientCAs = trust, trust
	return c
}

// bare is a dialler's configuration without its certificate.
func bare(c *tls.Config) *tls.Config {
	c.Certificates = nil
	return c
}

// named is a node whose only key has this material under this id. ONE OF ANOTHER COMPANY under an id that ours has too
// is what a stranger is told apart by its proof alone for: its authority goes by our authority's name.
func named(t *testing.T, id, material string) *nodetls.Identity {
	t.Helper()
	of, err := nodetls.New(runtoken.OneKey(id, material), "node-9")
	if err != nil {
		t.Fatal(err)
	}
	return of
}

// The keyring's rotation runbook adds a key everywhere, makes it the active one node by node, and takes the
// old one out: at no step may two nodes be apart.
func TestARotationOfTheKeysKeepsEveryNodeProven(t *testing.T) {
	t.Parallel()
	steps := [][]string{{"old"}, {"old", "new"}, {"new", "old"}, {"new"}}
	for i := range len(steps) - 1 {
		before, after := identity(t, "node-0", steps[i]...), identity(t, "node-1", steps[i+1]...)
		for _, ends := range [][2]*nodetls.Identity{{before, after}, {after, before}} {
			if m := meet(t, ends[0].Client(protocol), ends[1].Server(protocol)); m.dialled != nil || m.answered != nil {
				t.Errorf("%v beside %v: the dialling end %v, the other %v; want both proven",
					steps[i], steps[i+1], m.dialled, m.answered)
			}
		}
	}
	first, last := identity(t, "node-0", "old"), identity(t, "node-1", "new")
	if m := meet(t, first.Client(protocol), last.Server(protocol)); m.dialled == nil || m.answered == nil {
		t.Errorf("a node with only the key taken out: %v and %v, want both refused", m.dialled, m.answered)
	}
}

// A MEMBER PROVES ITSELF BY THE KEY THAT ITS CALLER NAMES, so that one which hasn't got the newest key yet, or still
// dials by the oldest, trusts what it is shown. A caller that names a key which isn't there hears so, and the member
// hears which key it was and where from; one that names none is no node, and is told apart from one that does.
//
// Mutants: the active key's certificate for every caller; a stranger shown it too; nobody told of a stranger; a name that no
// node asks for taken for a key's.
func TestAMemberProvesItselfByTheKeyItsCallerNames(t *testing.T) {
	t.Parallel()
	member := identity(t, "node-0", "new", "old")
	for _, caller := range []*nodetls.Identity{identity(t, "agents-1", "old"), identity(t, "agents-1", "new"),
		identity(t, "agents-1", "old", "new")} {
		told := func(from net.Addr, tag string) {
			t.Errorf("a node at %s with the key %s was told of as a stranger", from, tag)
		}
		if m := meet(t, caller.Client(protocol), member.Server(protocol)); m.dialled != nil || m.answered != nil {
			t.Errorf("where both prove themselves: the dialling end %v, the other %v; want both proven", m.dialled, m.answered)
		}
		m := meet(t, caller.Link(protocol, nil), member.Link(protocol, told))
		if m.dialled != nil || m.answered != nil || m.answerer != "node-0" || m.dialler != "" {
			t.Errorf("where the member alone does: the dialling end %v, proven to by %q, the other %v, by %q; want no error, "+
				"node-0 and nobody", m.dialled, m.answerer, m.answered, m.dialler)
		}
	}

	nobody := func(name string) *tls.Config {
		return &tls.Config{InsecureSkipVerify: true, ServerName: name, NextProtos: []string{protocol}} //nolint:gosec // a stranger's
	}
	tag := runtoken.KeyTag(nodetls.AuthorityDomain, "newer")
	for name, c := range map[string]struct {
		caller *tls.Config
		want   string
	}{
		"a node with another key":    {identity(t, "node-9", "newer").Link(protocol, nil), tag},
		"a caller that names nobody": {nobody(""), ""},
		"one that names a host":      {nobody("crewlet.example.com"), ""},
		"one that names no tag":      {nobody("6e6f.node.crewlet.internal"), ""},
		"one whose tag is no tag":    {nobody("2121212121212121.node.crewlet.internal"), ""},
	} {
		var told []string
		m := meet(t, c.caller, member.Link(protocol, func(_ net.Addr, tag string) { told = append(told, tag) }))
		if m.dialled == nil || !strings.Contains(m.dialled.Error(), "unrecognized name") || m.answered == nil {
			t.Errorf("%s: the dialling end %v, the other %v; want the first told that its name is unrecognized", name, m.dialled, m.answered)
		}
		if !slices.Equal(told, []string{c.want}) {
			t.Errorf("%s: the member was told of %q, want once of %q", name, told, c.want)
		}
	}
}

// The pass goes by the same keys as the certificates, so that no node is let in by the one and refused by the other.
func TestAPassIsTakenFromTheKeysHoldersAlone(t *testing.T) {
	t.Parallel()
	node := identity(t, "node-0", "new", "old")
	for name, c := range map[string]struct {
		said string
		want bool
	}{
		"of the same active key":                 {identity(t, "agents-1", "new").Pass(), true},
		"of a key that is on its way out":        {identity(t, "agents-1", "old", "new").Pass(), true},
		"of a key that the node has not":         {identity(t, "agents-1", "newer", "new", "old").Pass(), false},
		"of another company's key by that name":  {named(t, "new", "another company's material").Pass(), false},
		"of the same material by another name":   {named(t, "newest", "material of new").Pass(), false},
		"none":                                   {"", false},
		"the beginning of one":                   {node.Pass()[:20], false},
		"what the authority's certificate shows": {runtoken.KeyTag(nodetls.AuthorityDomain, "new"), false},
	} {
		if got := node.Admits(c.said); got != c.want {
			t.Errorf("a pass %s is taken: %v, want %v", name, got, c.want)
		}
	}
}

func TestAWrongClockKeepsNoNodeOut(t *testing.T) {
	t.Parallel()
	for _, year := range []int{1970, 2525} {
		client, server := identity(t, "agents-1", "k1").Client(protocol), identity(t, "node-0", "k1").Server(protocol)
		wrong := func() time.Time { return time.Date(year, time.January, 2, 0, 0, 0, 0, time.UTC) }
		client.Time, server.Time = wrong, wrong
		if m := meet(t, client, server); m.dialled != nil || m.answered != nil {
			t.Errorf("in the year %d: the dialling end %v, the other %v; want both proven", year, m.dialled, m.answered)
		}
	}
}

func TestAConnectionForOneThingIsTakenForNoOther(t *testing.T) {
	t.Parallel()
	a, b := identity(t, "agents-1", "k1"), identity(t, "node-0", "k1")
	if m := meet(t, a.Client("crewlet-other/1"), b.Server(protocol)); m.dialled == nil || m.answered == nil {
		t.Errorf("two protocols: the dialling end %v, the other %v; want both refused", m.dialled, m.answered)
	}
	silent := a.Client(protocol)
	silent.NextProtos, silent.VerifyConnection = nil, nil
	if m := meet(t, silent, b.Server(protocol)); !errors.Is(m.answered, nodetls.ErrOtherProtocol) {
		t.Errorf("a dialler that names no protocol: %v, want %v", m.answered, nodetls.ErrOtherProtocol)
	}
}

// A resumed connection is taken on a ticket, and would outlive the key that it was proven by.
func TestEachConnectionIsProvenAnew(t *testing.T) {
	t.Parallel()
	client, server := identity(t, "agents-1", "k1").Client(protocol), identity(t, "node-0", "k1").Server(protocol)
	client.ClientSessionCache = tls.NewLRUClientSessionCache(1)
	var resumed []bool
	proven := client.VerifyConnection
	client.VerifyConnection = func(s tls.ConnectionState) error {
		resumed = append(resumed, s.DidResume)
		return proven(s)
	}
	for range 2 {
		if m := meet(t, client, server); m.dialled != nil || m.answered != nil {
			t.Fatalf("the dialling end %v, the other %v; want both proven", m.dialled, m.answered)
		}
	}
	if !slices.Equal(resumed, []bool{false, false}) {
		t.Errorf("the two connections were resumed: %v, want neither", resumed)
	}
}

// Every node derives an authority by itself, so two that held one key and disagreed on it would be apart.
func TestEveryNodeDerivesTheSameAuthority(t *testing.T) {
	t.Parallel()
	one, two := identity(t, "node-0", "k1", "k2").Server(protocol), identity(t, "node-1", "k1", "k2").Server(protocol)
	if !one.ClientCAs.Equal(two.ClientCAs) {
		t.Error("two nodes with the same keys trust different authorities")
	}
	own, err := x509.ParseCertificate(identity(t, "node-0", "k1").Client(protocol).Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if own.IsCA || own.KeyUsage&x509.KeyUsageCertSign != 0 {
		t.Error("a node's own certificate may sign others")
	}
}

func TestAKeyringThatCannotSignIsRefused(t *testing.T) {
	t.Parallel()
	for name, ring := range map[string]runtoken.Material{
		"none at all":             {},
		"an active id it has not": {ActiveID: "k2", Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "m"}}},
	} {
		_, err := nodetls.New(ring, "node-0")
		if !errors.Is(err, runtoken.ErrNoKeyring) || !strings.Contains(err.Error(), "secrets.active_key_id") {
			t.Errorf("%s: %v, want %v naming secrets.active_key_id", name, err, runtoken.ErrNoKeyring)
		}
	}
}
