package walled

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"
)

// talk is a TLS connection a job is to make. ITS KEY IS NOT IN IT: the job asks for each
// signature.
type talk struct {
	Client bool   `json:"client"`
	Own    []byte `json:"own"`   // its certificate
	Roots  []byte `json:"roots"` // who signs the other side's
}

type toSign struct {
	Digest []byte      `json:"digest"`
	Hash   crypto.Hash `json:"hash"`
}

type signature struct {
	Bytes []byte `json:"bytes"`
}

// asks is a key that stays with the engine.
type asks struct {
	ctx    context.Context
	ch     *Channel
	public crypto.PublicKey
}

func (a asks) Public() crypto.PublicKey { return a.public }

func (a asks) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	if err := a.ch.Send(a.ctx, toSign{digest, opts.HashFunc()}); err != nil {
		return nil, err
	}
	var is signature
	err := a.ch.Receive(a.ctx, &is)
	return is.Bytes, err
}

// large is the longest email there is.
const large = 25 << 20

// encrypts has the connection encrypted, hands on what comes over it and sends what it is
// handed, both at once.
func encrypts(ctx context.Context, ch *Channel, conn *net.TCPConn) {
	if err := encrypting(ctx, ch, conn); err != nil {
		_ = ch.Send(ctx, note{Said: err.Error()})
	}
}

func encrypting(ctx context.Context, ch *Channel, conn *net.TCPConn) error {
	var is talk
	if err := ch.Receive(ctx, &is); err != nil {
		return err
	}
	own, err := x509.ParseCertificate(is.Own)
	if err != nil {
		return err
	}
	signs, err := x509.ParseCertificate(is.Roots)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AddCert(signs)
	with := &tls.Config{RootCAs: roots, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, ServerName: "mail.example.com",
		Certificates: []tls.Certificate{{Certificate: [][]byte{is.Own}, PrivateKey: asks{ctx, ch, own.PublicKey}}}}
	secure := tls.Server(conn, with)
	if is.Client {
		secure = tls.Client(conn, with)
	}
	if err := secure.HandshakeContext(ctx); err != nil {
		return err
	}
	if err := ch.Send(ctx, note{Said: "encrypted"}); err != nil {
		return err
	}
	var both errgroup.Group
	both.Go(func() error { _, err := ch.SendStream(ctx, io.LimitReader(secure, large)); return err })
	both.Go(func() error { _, err := ch.ReceiveStream(ctx, secure, large); return err })
	return errors.Join(both.Wait(), secure.Close())
}

func init() { does["encrypt"] = encrypts }

// A PROCESS THAT HOLDS NO KEY ENCRYPTS, on both ends of a connection, and hands on 25 MB
// while it sends as many.
func TestAConnectionIsEncryptedWithoutItsKey(t *testing.T) {
	ca, caKey := certified(t, nil, nil, "a name nobody asks for")
	cert, key := certified(t, ca, caKey, "mail.example.com")
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	p := begun(t, "many", Command{})
	for name, client := range map[string]bool{"as the server": false, "as the client": true} {
		t.Run(name, func(t *testing.T) {
			its, mine := connected(t)
			with := &tls.Config{RootCAs: roots, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, ServerName: "mail.example.com",
				Certificates: []tls.Certificate{{Certificate: [][]byte{cert.Raw}, PrivateKey: key}}}
			stranger := tls.Client(mine, with)
			if client {
				stranger = tls.Server(mine, with)
			}
			came := &counted{}
			var all errgroup.Group
			all.Go(func() error {
				if _, err := io.Copy(stranger, io.LimitReader(&counting{}, large)); err != nil {
					return err
				}
				n, err := io.Copy(came, io.LimitReader(stranger, large))
				if n != large || came.wrong {
					t.Errorf("the stranger was sent %d bytes, as they were: %t", n, !came.wrong)
				}
				return err
			})

			ch := doing(t, p, "encrypt", its)
			if err := ch.Send(t.Context(), talk{Client: client, Own: cert.Raw, Roots: ca.Raw}); err != nil {
				t.Fatal(err)
			}
			var asked toSign
			if err := ch.Receive(t.Context(), &asked); err != nil {
				t.Fatal(err)
			}
			signed, err := key.Sign(rand.Reader, asked.Digest, asked.Hash)
			if err != nil {
				t.Fatal(err)
			}
			if err := ch.Send(t.Context(), signature{signed}); err != nil {
				t.Fatal(err)
			}
			var said note
			if err := ch.Receive(t.Context(), &said); err != nil || said.Said != "encrypted" {
				t.Fatalf("it said %q (%v)", said.Said, err)
			}
			all.Go(func() error {
				_, err := ch.SendStream(t.Context(), io.LimitReader(&counting{}, large))
				return err
			})
			handed := &counted{}
			if n, err := ch.ReceiveStream(t.Context(), handed, large); err != nil || n != large || handed.wrong {
				t.Errorf("it handed on %d bytes (%v), as they were: %t", n, err, !handed.wrong)
			}
			if err := all.Wait(); err != nil {
				t.Error(err)
			}
			if err := ch.Receive(t.Context(), &said); !errors.Is(err, io.EOF) {
				t.Errorf("its last word was %q (%v)", said.Said, err)
			}
		})
	}
}

// certified is a certificate for a name with its key, signed by another or by itself.
func certified(t *testing.T, by *x509.Certificate, byKey *ecdsa.PrivateKey, name string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	is := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	if by == nil {
		by, byKey, is.IsCA, is.KeyUsage = is, key, true, x509.KeyUsageCertSign
	}
	der, err := x509.CreateCertificate(rand.Reader, is, by, key.Public(), byKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}
