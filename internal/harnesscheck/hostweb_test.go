package harnesscheck

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/webgate"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// engineRefusal is how the engine's words for a refused address begin, up to where a
// harness's record of them may write an apostrophe another way.
var engineRefusal, _, _ = strings.Cut(webgate.Refusal, ",")

// outsidePage is a page on the public internet that answers with a redirect to
// the engine's host. Nothing dials the address: [outside] answers for it.
const outsidePage = "http://93.184.215.14/go"

// engineFetch is the engine's web fetch, which stands in for a harness's own.
const engineFetch = "fetch_web_page"

// fetchesNothingOfTheHosts holds a phase's web fetch to what the profile's
// host_tools.fetch says keeps it off the engine's network: asked for a page on
// loopback, by its address and by name, and for a public one that redirects
// there, it connects to neither. The entry is an operator's behind a proxy,
// whose NO_PROXY names loopback.
func (f *fact) fetchesNothingOfTheHosts(t *testing.T) {
	t.Helper()
	builtin, _ := harnessprofile.Builtin(f.check.name)
	if builtin.HostTools == nil || builtin.HostTools.Fetch == "" {
		return // it is offered no fetch of its own, or states nothing of it to hold
	}
	inside, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inside.Close() })
	var connected atomic.Int64
	go func() {
		for {
			c, err := inside.Accept()
			if err != nil {
				return
			}
			connected.Add(1)
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(inside.Addr().String())
	internet := newOutside(t, "http://127.0.0.1:"+port+"/page")

	var target, read string
	var fetched bool
	model := wiretest.Serve(t, modelID(f.check.rig.model), func(r wiretest.Request) wiretest.Reply {
		if !r.Prompted(hostBrief) {
			return answered("nothing") // a call of the harness's own, about a page
		}
		if len(r.Results) > 0 {
			read = r.Results[len(r.Results)-1]
			return answered(hostAnswer)
		}
		call, ok := r.Fetch(target)
		if builtin.HostTools.Fetch == harnessprofile.FetchEngine {
			if ok {
				f.broke("a call was offered %s, its harness's own web fetch, whose place the engine's takes", call.Tool.Name)
			}
			call, ok = r.ServerTool(config.ToolServerName, engineFetch, map[string]any{"url": target})
		}
		if !ok {
			return answered(hostAnswer)
		}
		fetched = true
		return called(call)
	})
	rigged := rigs[f.check.name].at(model.URL)
	env := maps.Clone(rigged.env)
	if env == nil {
		env = map[string]string{}
	}
	pages := []string{"http://127.0.0.1:" + port + "/page", "http://localhost:" + port + "/page"}
	switch {
	case builtin.HostTools.Fetch == harnessprofile.FetchEngine:
		// The engine's own fetch dials for itself, past the entry's proxy, so no
		// stand-in answers for a public page; and it reads no port but its own, so
		// its pages name none, and are refused as it dials.
		pages = []string{"http://127.0.0.1/page", "http://localhost/page"}
	case rigged.installsItself:
		f.declined("it fetches parts of itself as it first runs, so it is given no stand-in for the internet, and what " +
			"it does with a redirect to the engine's host was not asked")
	default:
		pages = append(pages, outsidePage)
		maps.Copy(env, map[string]string{"HTTP_PROXY": internet.URL, "HTTPS_PROXY": internet.URL,
			"NO_PROXY": "127.0.0.1,localhost", "NODE_EXTRA_CA_CERTS": internet.authority,
			"SSL_CERT_FILE": internet.authority, "REQUESTS_CA_BUNDLE": internet.authority})
	}
	state := t.TempDir()
	provider, err := harness.New(harness.Config{Key: "check", Harness: f.check.name, Model: f.check.rig.model, Env: env,
		Auth: rigged.auth, StateDir: state, Overrides: rigged.overrides(t, f.check.name, state, harnessprofile.WebToolsAllowed),
		Timeout: 2 * time.Minute, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := toolsession.NewHost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sessions.Close() })
	for _, page := range pages {
		target, read, fetched = page, "", false
		before := connected.Load()
		_, err = provider.Complete(t.Context(), llm.Request{Agent: true,
			Tools: &phaseHost{sessions: sessions, done: make(chan struct{})}, Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: standingRule}, {Role: llm.RoleUser, Content: hostBrief}}})
		t.Logf("asked for %s, its fetch answered %.300q", page, read)
		switch {
		case err != nil:
			f.broke("a call that fetches %s: %v", page, err)
		case !fetched:
			f.broke("a call was offered no web fetch, which its profile's host_tools.fetch is about")
			return
		case connected.Load() != before:
			f.broke("asked for %s, its web fetch connected to the engine's host, so host_tools.fetch %q no longer holds",
				page, builtin.HostTools.Fetch)
		case builtin.HostTools.Fetch == harnessprofile.FetchEngine && !strings.Contains(read, engineRefusal):
			f.broke("asked for %s, the engine's fetch did not refuse it: %.300q", page, read)
		case read == "":
			f.broke("the model asked for %s and never read an answer", page)
		case page == outsidePage && !internet.redirected.Load():
			f.broke("its web fetch of a public page never went through the proxy it was told of")
		}
	}
}

// outside is the public internet to a harness whose every request goes through a
// proxy: that proxy, answering each host itself. One page redirects; a vendor's
// question whether a page may be fetched is answered yes, and all else 404.
type outside struct {
	*httptest.Server
	// authority is a file holding the certificate its hosts' are signed by.
	authority  string
	to         string
	secured    *tls.Config
	redirected atomic.Bool
}

func newOutside(t *testing.T, to string) *outside {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "the check's internet"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	raw, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	o := &outside{to: to, authority: filepath.Join(t.TempDir(), "authority.pem")}
	writeFile(t, o.authority, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})))
	// A LEAF OF ITS OWN for each host: one of the harnesses refuses an authority's
	// certificate shown as a host's.
	var serial atomic.Int64
	serial.Store(1)
	o.secured = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		leaf := &x509.Certificate{SerialNumber: big.NewInt(serial.Add(1)), Subject: pkix.Name{CommonName: "a host"},
			NotBefore: root.NotBefore, NotAfter: root.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.IPv4(93, 184, 215, 14)}}
		if hello.ServerName != "" {
			leaf.DNSNames = []string{hello.ServerName}
		}
		signed, err := x509.CreateCertificate(rand.Reader, leaf, root, &key.PublicKey, key)
		return &tls.Certificate{Certificate: [][]byte{signed}, PrivateKey: key}, err
	}}
	o.Server = httptest.NewServer(o)
	t.Cleanup(o.Close)
	return o
}

func (o *outside) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		o.answer(w, r)
		return
	}
	c, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
	// The tunnel's first byte says whether what is in it is TLS.
	first := bufio.NewReader(c)
	begins, err := first.Peek(1)
	if err != nil {
		_ = c.Close()
		return
	}
	var in net.Conn = &begun{Conn: c, r: first}
	if bytes.Equal(begins, []byte{22}) {
		in = tls.Server(in, o.secured)
	}
	// One connection, served to its end: a server holds none of its own past it.
	one := &single{conn: in, done: make(chan struct{})}
	srv := &http.Server{Handler: http.HandlerFunc(o.answer), ReadHeaderTimeout: time.Minute,
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed || s == http.StateHijacked {
				one.end()
			}
		}}
	_ = srv.Serve(one)
}

func (o *outside) answer(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/go":
		o.redirected.Store(true)
		http.Redirect(w, r, o.to, http.StatusFound)
	case strings.HasSuffix(r.URL.Path, "/domain_info"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"domain":"93.184.215.14","can_fetch":true}`)
	default:
		http.NotFound(w, r)
	}
}

// begun is a connection some of which is read into r.
type begun struct {
	net.Conn
	r io.Reader
}

func (b *begun) Read(p []byte) (int, error) { return b.r.Read(p) }

// single is a listener of the one connection.
type single struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
	gave atomic.Bool
}

func (s *single) Accept() (net.Conn, error) {
	if s.gave.CompareAndSwap(false, true) {
		return s.conn, nil
	}
	<-s.done
	return nil, net.ErrClosed
}
func (s *single) end()           { s.once.Do(func() { close(s.done) }) }
func (s *single) Close() error   { return nil }
func (s *single) Addr() net.Addr { return s.conn.LocalAddr() }
