// Package nodetls is how two nodes of a company prove themselves to each other over TLS, and keep what
// passes between them from everybody in between: each node makes a certificate for itself at its start,
// signed by an authority that every node derives from secrets.keys. Nothing is handed out, stored, renewed
// or configured.
//
// AN AUTHORITY FOR EACH KEY: the active key's signs, and every key's is accepted, as with the broker's
// other credentials (ADR-0094). So the keyring's rotation runbook moves the certificates with no step of
// its own.
//
// NOTHING RUNS OUT. A certificate is good for as long as its key is in the keyring, and taking the key out
// is what ends it. An end of validity would add an outage on the day it comes, and would keep out a machine
// whose clock is wrong.
//
// A PASS GOES BEFORE ALL OF IT, where anybody reaches the listener: a word that each key makes, by which a
// node is told from a stranger before anything is done for them ([Identity.Pass]).
//
// THE NAME IN A CERTIFICATE IS FOR PEOPLE. Every node holds every key and could sign for any name, so a
// certificate proves that its holder has the company's keys and no more.
package nodetls

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/crewlet/crewlet/internal/runtoken"
)

// AuthorityDomain is the domain each key's authority is derived in ([runtoken.DeriveKey]), so that it is no
// other surface's key.
const AuthorityDomain = "crewlet.node.tls.v1"

// PassDomain is the domain each key's pass is derived in, so that it tells nothing of what else the key makes.
const PassDomain = "crewlet.node.pass.v1"

// serverName is the name every certificate is for. A node answers at whatever address a file, a proxy or a
// load balancer gives it, and the address proves nothing: the authority does.
const serverName = "node.crewlet.internal"

// The span a certificate is good for: all of it. The end is RFC 5280's for a certificate without one
// (4.1.2.5).
var (
	always  = time.Unix(0, 0).UTC()
	forever = time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)
)

// Identity is what a node proves itself with, and what it holds the others to.
type Identity struct {
	own   tls.Certificate
	trust *x509.CertPool

	// pass is the active key's, and passes every key's.
	pass   string
	passes []string
}

// New makes a certificate for node, signed by the authority of the active key, and trusts the authority of
// every key.
func New(keys runtoken.Material, node string) (*Identity, error) {
	if !keys.Usable() {
		return nil, fmt.Errorf("%w: a node proves itself to the others with a certificate signed by the "+
			"active key, and secrets.active_key_id %q names none of secrets.keys",
			runtoken.ErrNoKeyring, keys.ActiveID)
	}
	id := &Identity{trust: x509.NewCertPool()}
	for _, key := range keys.Keys {
		from, err := authorityOf(key)
		if err != nil {
			return nil, err
		}
		id.trust.AddCert(from.cert)
		pass := base64.RawURLEncoding.EncodeToString(runtoken.DeriveKey(PassDomain, key.ID, key.Material))
		id.passes = append(id.passes, pass)
		if key.ID != keys.ActiveID {
			continue
		}
		id.pass = pass
		if id.own, err = from.sign(node); err != nil {
			return nil, err
		}
	}
	return id, nil
}

// Pass is the word this node shows whoever answers, to be told from a stranger. IT PROVES NOBODY: it crosses in
// clear where the address has no TLS of its own, and whoever has read it can show it too. What it saves is
// the place and the work that proving takes, which a stranger would otherwise be given for the asking.
func (i *Identity) Pass() string { return i.pass }

// Admits reports whether said is the pass of any of the keys.
func (i *Identity) Admits(said string) bool {
	admits := 0
	for _, pass := range i.passes {
		admits |= subtle.ConstantTimeCompare([]byte(said), []byte(pass))
	}
	return admits == 1
}

// authority is what one key signs certificates with. Every node that holds the key derives the same one.
type authority struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
}

// authorityOf derives the authority of one key.
func authorityOf(key runtoken.KeyMaterial) (authority, error) {
	private := ed25519.NewKeyFromSeed(runtoken.DeriveKey(AuthorityDomain, key.ID, key.Material))
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "crewlet " + runtoken.KeyTag(AuthorityDomain, key.ID)},
		NotBefore:             always,
		NotAfter:              forever,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	cert, err := certificate(template, template, private.Public(), private)
	if err != nil {
		return authority{}, fmt.Errorf("nodetls: the authority of key %q: %w", key.ID, err)
	}
	return authority{cert: cert, key: private}, nil
}

// sign makes node a certificate for a key of its own, which never leaves the process.
func (a authority) sign(node string) (tls.Certificate, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("nodetls: make this node a key: %w", err)
	}
	cert, err := certificate(&x509.Certificate{
		Subject:     pkix.Name{CommonName: node},
		DNSNames:    []string{serverName},
		NotBefore:   always,
		NotAfter:    forever,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}, a.cert, public, a.key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("nodetls: sign this node a certificate: %w", err)
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: private, Leaf: cert}, nil
}

// certificate is template signed by parent's key, read back as whoever is shown it reads it.
func certificate(template, parent *x509.Certificate, public, signer any) (*x509.Certificate, error) {
	der, err := x509.CreateCertificate(rand.Reader, template, parent, public, signer)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// ErrOtherProtocol is a proven node at the other end that speaks something else than this end.
var ErrOtherProtocol = errors.New("nodetls: the other node speaks another protocol here")

// Client is the configuration of the end that dials, for a connection that carries protocol: both ends name
// it, so nobody in between can hand a connection made for one purpose to a listener with another.
func (i *Identity) Client(protocol string) *tls.Config {
	c := i.config(protocol)
	c.RootCAs, c.ServerName = i.trust, serverName
	return c
}

// Server is the configuration of the end that is dialled ([Identity.Client]).
func (i *Identity) Server(protocol string) *tls.Config {
	c := i.config(protocol)
	c.ClientCAs, c.ClientAuth = i.trust, tls.RequireAndVerifyClientCert
	// EACH CONNECTION PROVES ITSELF ANEW: a resumed one is taken on a ticket, and no key that has left the
	// keyring since is asked for.
	c.SessionTicketsDisabled = true
	return c
}

// config is what both ends have alike.
func (i *Identity) config(protocol string) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{i.own},
		NextProtos:   []string{protocol},
		// A PEER THAT NAMES NO PROTOCOL passes crypto/tls, which refuses only one that names others.
		VerifyConnection: func(s tls.ConnectionState) error {
			if s.NegotiatedProtocol != protocol {
				return fmt.Errorf("%w: want %q, got %q", ErrOtherProtocol, protocol, s.NegotiatedProtocol)
			}
			return nil
		},
	}
}
