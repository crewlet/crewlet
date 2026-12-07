package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/sandbox"
)

const boxServeID = "box-0123456789ab"

// BOX-SERVE SERVES THE BOX ITS SECRET DESCRIBES, AND ENDS WITH IT: it reads
// the four files of the box's Secret, answers the protocol over TLS under its
// pod's name and token, with what its cgroup says the box used, exits once its
// engine stops touching the box, ends the box when its pod stops, and ends it
// too when it cannot listen.
//
// Mutation: read the certificate from anywhere but the Secret's files, read
// the usage from anywhere but its cgroup, never expire the lease, or return on
// a stop without ending the box, and this fails.
func TestBoxServeServesItsBoxAndEndsWithIt(t *testing.T) {
	t.Parallel()
	dir, token, roots := writeBoxSecret(t)
	cgroup := t.TempDir()
	if err := os.WriteFile(filepath.Join(cgroup, "memory.current"), []byte("123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// serve runs the helper on listen until stop, as its pod runs it.
	serve := func(t *testing.T, listen string) (addr <-chan net.Addr, done <-chan error, stop context.CancelFunc) {
		t.Helper()
		ctx, stop := context.WithCancel(t.Context())
		served, ended := make(chan net.Addr, 1), make(chan error, 1)
		o := boxServeOptions{
			Dir: dir, StateDir: filepath.Join(t.TempDir(), "state"), Home: filepath.Join(t.TempDir(), "home"),
			ID: boxServeID, Listen: listen, Tick: 10 * time.Millisecond, Cgroup: cgroup,
			ready: func(a net.Addr) { served <- a },
		}
		go func() { ended <- boxServe(ctx, o) }()
		return served, ended, stop
	}
	// await is the address the helper serves on, failing where it returned
	// before serving.
	await := func(t *testing.T, addr <-chan net.Addr, done <-chan error) net.Addr {
		t.Helper()
		select {
		case at := <-addr:
			return at
		case err := <-done:
			t.Fatalf("box-serve = %v before serving", err)
			return nil
		}
	}

	t.Run("serves the box and exits once its lease lapses", func(t *testing.T) {
		t.Parallel()
		addr, done, _ := serve(t, "127.0.0.1:0")
		at := await(t, addr, done)
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs: roots, ServerName: boxServeID, MinVersion: tls.VersionTLS13,
		}}}
		remote, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{
			URL: "https://" + at.String(), Token: token, Owner: "node-1", HostGrace: time.Minute, Client: client,
		})
		if err != nil {
			t.Fatalf("NewBoxService: %v", err)
		}
		box, err := remote.Attach(t.Context(), boxServeID)
		if err != nil {
			t.Fatalf("Attach: %v", err)
		}
		if res, err := box.Exec(t.Context(), "echo served", sandbox.ExecOptions{}); err != nil || res.Stdout != "served\n" {
			t.Fatalf("Exec = %+v, %v", res, err)
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+at.String()+"/v1/boxes/"+boxServeID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET the box: %v", err)
		}
		var answer boxproto.Box
		err = json.NewDecoder(resp.Body).Decode(&answer)
		_ = resp.Body.Close()
		if err != nil || answer.Usage == nil || answer.Usage.MemoryPeakBytes != 123456789 {
			t.Errorf("the box's answer = %+v, %v; want the memory its cgroup says the box holds", answer, err)
		}
		if err := <-done; err != nil {
			t.Errorf("box-serve after its lease lapsed = %v, want a clean exit", err)
		}
	})

	t.Run("ends the box when its pod stops", func(t *testing.T) {
		t.Parallel()
		addr, done, stop := serve(t, "127.0.0.1:0")
		await(t, addr, done)
		stop()
		if err := <-done; err != nil {
			t.Errorf("box-serve on a stop = %v, want the box ended", err)
		}
	})

	t.Run("ends the box when it cannot listen", func(t *testing.T) {
		t.Parallel()
		_, done, _ := serve(t, "127.0.0.1:-1")
		if err := <-done; err == nil {
			t.Error("box-serve on an address it cannot listen on = nil, want its error")
		}
	})
}

// writeBoxSecret writes the files of a box's Secret into a directory, as the
// kubelet mounts them, with a lease of two seconds, and answers the directory,
// the token and the pool trusting the certificate alone.
func writeBoxSecret(t *testing.T) (dir, token string, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: boxServeID}, DNSNames: []string{boxServeID},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	create, err := json.Marshal(boxproto.CreateBox{Owner: "node-1", Turn: "turn-1", LeaseSeconds: 2,
		PausedLeaseSeconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	dir, token = t.TempDir(), rand.Text()
	for name, data := range map[string][]byte{
		sandbox.KubeBoxCreate: create, sandbox.KubeBoxToken: []byte(token), sandbox.KubeBoxCert: certPEM,
		sandbox.KubeBoxKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	roots = x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	return dir, token, roots
}
