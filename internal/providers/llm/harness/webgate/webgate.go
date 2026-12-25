package webgate

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
)

// Refusal is what a refused request is answered, in the body and, for a tunnel,
// whose client reads no body, in the status line.
const Refusal = "Crewlet refused this address: it is not on the public internet, " +
	"which is all this run may fetch from. Another try is refused too."

// user is the name half of the credential; the secret is minted per launch.
const user = "crewlet"

// headerTerm bounds the read of a request's headers. The run writes them as it
// connects, over loopback, so ten seconds only frees what a stuck caller holds.
const headerTerm = 10 * time.Second

// dialTerm and dialKeepAlive are net/http's own for a dial, which every other
// client of the engine's runs under (package httpx).
const (
	dialTerm      = 30 * time.Second
	dialKeepAlive = 30 * time.Second
)

// metadataAddress is where every cloud answers for the machine it runs, and
// metadataHosts the names its clients ask for it by.
const metadataAddress = "169.254.169.254:80"

var metadataHosts = []string{"169.254.169.254:80", "metadata.google.internal:80"}

// Header is one request header and its value.
type Header struct{ Name, Value string }

// Config is what one run may reach beside the public internet.
type Config struct {
	// Addresses are the ones its entry names, each host:port, admitted wherever
	// they are.
	Addresses []string

	// Hosts are service names admitted on port 443 wherever they resolve, a "*"
	// standing for letters, digits and hyphens inside one label.
	Hosts []string

	// Metadata is the headers a GET to a cloud's metadata address is admitted
	// with, any one of them; none admits none.
	Metadata []Header

	// Env is the run's environment, whose proxy variables are the operator's.
	Env map[string]string

	// Refused is told of each address refused, once for each; nil for nobody. It
	// is handed the host and port alone: a path or a query may hold a secret.
	Refused func(address string)
}

// Gate is one run's proxy, open until [Gate.Close].
type Gate struct {
	ln     net.Listener
	srv    *http.Server
	secret string

	addresses []string
	hosts     []*regexp.Regexp
	metadata  []Header
	upstream  func(*url.URL) (*url.URL, error)
	roots     *x509.CertPool
	plain     *net.Dialer
	// connect dials an address the entry names, public any other, judging it, and
	// metadataAt is where the metadata address is: fields for this package's tests,
	// which ask no resolver and no machine's own.
	connect, public func(ctx context.Context, network, addr string) (net.Conn, error)
	metadataAt      string
	// direct dials for itself and via through the operator's proxy. asking is the
	// metadata address's alone: a connection to it left open in either other would
	// carry a later request that shows no header. It keeps none to close.
	direct, via, asking *http.Transport

	// ctx is every request's, ended with the gate.
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	closed  bool
	conns   map[net.Conn]struct{}
	told    map[string]bool
	refused func(string)
	running sync.WaitGroup
}

// Open starts a gate for one run.
func Open(ctx context.Context, cfg Config) (*Gate, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("webgate: minting the run's credential: %w", err)
	}
	g := &Gate{
		secret: hex.EncodeToString(raw), metadata: slices.Clone(cfg.Metadata), upstream: upstreamOf(cfg.Env), roots: rootsOf(cfg.Env),
		plain:  &net.Dialer{Timeout: dialTerm, KeepAlive: dialKeepAlive},
		public: httpx.DialPublic, metadataAt: metadataAddress, conns: map[net.Conn]struct{}{}, told: map[string]bool{}, refused: cfg.Refused,
	}
	g.connect = g.plain.DialContext
	for _, address := range cfg.Addresses {
		clean, err := cleanAddress(address)
		if err != nil {
			return nil, err
		}
		g.addresses = append(g.addresses, clean)
	}
	for _, host := range cfg.Hosts {
		g.hosts = append(g.hosts, hostPattern(host))
	}
	// NOT THE CALLER'S, which is a run's launch: the gate ends when it is closed.
	g.ctx, g.cancel = context.WithCancel(context.WithoutCancel(ctx))
	g.direct = &http.Transport{DialContext: g.kept(g.dial), TLSHandshakeTimeout: headerTerm}
	g.via = &http.Transport{DialContext: g.kept(g.plain.DialContext), TLSHandshakeTimeout: headerTerm,
		TLSClientConfig: &tls.Config{RootCAs: g.roots, MinVersion: tls.VersionTLS12},
		Proxy:           func(r *http.Request) (*url.URL, error) { return g.upstream(r.URL) }}
	g.asking = &http.Transport{DisableKeepAlives: true,
		DialContext: g.kept(func(ctx context.Context, network, _ string) (net.Conn, error) {
			return g.plain.DialContext(ctx, network, g.metadataAt)
		})}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		g.cancel()
		return nil, fmt.Errorf("webgate: listening on loopback for the run's proxy: %w", err)
	}
	g.ln = ln
	g.srv = &http.Server{Handler: g, ReadHeaderTimeout: headerTerm, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = g.srv.Serve(ln) }()
	return g, nil
}

// URL is the proxy's address with the run's credential.
func (g *Gate) URL() string {
	return (&url.URL{Scheme: "http", User: url.UserPassword(user, g.secret), Host: g.ln.Addr().String()}).String()
}

// Close ends the gate: its port, every connection through it, and with them its
// credential. It returns once nothing it started is running.
func (g *Gate) Close() {
	g.mu.Lock()
	g.closed = true
	held := slices.Collect(maps.Keys(g.conns))
	g.mu.Unlock()
	g.cancel()
	_ = g.srv.Close()
	for _, c := range held {
		_ = c.Close()
	}
	g.running.Wait()
	g.direct.CloseIdleConnections()
	g.via.CloseIdleConnections()
}

// ServeHTTP answers one request of the run's: a tunnel, or a plain request sent
// on.
func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.enter() {
		http.Error(w, "the run has ended", http.StatusServiceUnavailable)
		return
	}
	defer g.running.Done()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(g.ctx, cancel)() //nolint:contextcheck // the gate's own lifetime (g.ctx), beside the request's
	r = r.WithContext(ctx)
	if !g.admits(r.Header.Get("Proxy-Authorization")) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="crewlet"`)
		http.Error(w, http.StatusText(http.StatusProxyAuthRequired), http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		g.tunnel(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Host == "" || r.URL.Scheme != "http" && r.URL.Scheme != "https" {
		http.Error(w, "this is a proxy: ask it for an absolute http or https address", http.StatusBadRequest)
		return
	}
	proxy := httputil.ReverseProxy{
		Transport: roundTrip(g.send),
		// NO FORWARDING HEADER IS ADDED, as Rewrite leaves it: a metadata service
		// refuses a request that carries one. The query is sent as it was written,
		// where Rewrite drops what Go would not parse of one.
		Rewrite:       func(p *httputil.ProxyRequest) { p.Out.URL.RawQuery = p.In.URL.RawQuery },
		FlushInterval: -1,
		ErrorHandler:  func(w http.ResponseWriter, r *http.Request, err error) { g.fail(w, AddressOf(r.URL), err) },
		ErrorLog:      log.New(io.Discard, "", 0),
	}
	proxy.ServeHTTP(w, r)
}

// admits reports whether header presents the run's credential.
func (g *Gate) admits(header string) bool {
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+g.secret))
	return subtle.ConstantTimeCompare([]byte(header), []byte(want)) == 1
}

// roundTrip is a function as an [http.RoundTripper].
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// send makes a plain request: to the metadata address where the run may ask
// there, through the operator's proxy where that is set for it, else directly.
func (g *Gate) send(r *http.Request) (*http.Response, error) {
	address, err := cleanAddress(AddressOf(r.URL))
	if err != nil {
		return nil, err
	}
	if g.asksMetadata(r, address) {
		return g.asking.RoundTrip(r)
	}
	proxy, err := g.upstream(r.URL)
	switch {
	case err != nil:
		return nil, err
	case proxy == nil:
		return g.direct.RoundTrip(r)
	}
	if err := g.judgeWritten(r.Context(), address); err != nil {
		return nil, err
	}
	return g.via.RoundTrip(r)
}

// asksMetadata reports whether r is a cloud's own client asking the machine's
// metadata: a GET in plain HTTP, with a header a fetch cannot set.
func (g *Gate) asksMetadata(r *http.Request, address string) bool {
	return r.Method == http.MethodGet && r.URL.Scheme == "http" && slices.Contains(metadataHosts, address) &&
		slices.ContainsFunc(g.metadata, func(h Header) bool { return r.Header.Get(h.Name) == h.Value })
}

// tunnel answers a CONNECT with a connection to the address it names.
func (g *Gate) tunnel(w http.ResponseWriter, r *http.Request) {
	address, err := cleanAddress(r.Host)
	if err != nil {
		g.fail(w, r.Host, err)
		return
	}
	up, err := g.reach(r.Context(), address)
	if err != nil {
		g.fail(w, address, err)
		return
	}
	if !g.hold(up) {
		_ = up.Close()
		http.Error(w, "the run has ended", http.StatusServiceUnavailable)
		return
	}
	defer g.drop(up)
	down, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "the proxy could not take the connection", http.StatusInternalServerError)
		return
	}
	if !g.hold(down) {
		_ = down.Close()
		return
	}
	defer g.drop(down)
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		// What the run sent behind its CONNECT is the tunnel's first bytes.
		carry(up, buffered)
	}()
	carry(down, up)
	<-sent
}

// carry copies src to dst and tells dst no more is coming, leaving the other way
// open: one side of a connection may finish before the other.
func carry(dst net.Conn, src io.Reader) {
	_, err := io.Copy(dst, src)
	if half, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
		_ = half.CloseWrite()
		return
	}
	_ = dst.Close()
}

// reach connects to address, through the operator's proxy where that is set for
// it.
func (g *Gate) reach(ctx context.Context, address string) (net.Conn, error) {
	proxy, err := g.upstream(&url.URL{Scheme: "https", Host: address})
	switch {
	case err != nil:
		return nil, err
	case proxy == nil:
		return g.dial(ctx, "tcp", address)
	}
	if err := g.judgeWritten(ctx, address); err != nil {
		return nil, err
	}
	return dialThrough(ctx, g.plain, g.roots, proxy, address)
}

// kept is dial for a transport, ended with the gate: a transport dials on a
// context of its own, which outlives the request it dials for.
func (g *Gate) kept(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context,
	network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !g.enter() {
			return nil, net.ErrClosed
		}
		defer g.running.Done()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(g.ctx, cancel)() //nolint:contextcheck // the gate's own lifetime (g.ctx), beside the dial's
		return dial(ctx, network, addr)
	}
}

// dial connects to address directly: as it is where the entry names it, else
// judged at the socket.
func (g *Gate) dial(ctx context.Context, network, address string) (net.Conn, error) {
	clean, err := cleanAddress(address)
	if err != nil {
		return nil, err
	}
	if g.named(clean) {
		return g.connect(ctx, network, clean)
	}
	return g.public(ctx, network, clean)
}

// named reports whether the run's entry names address (cleaned).
func (g *Gate) named(address string) bool {
	if slices.Contains(g.addresses, address) {
		return true
	}
	host, port, _ := net.SplitHostPort(address)
	return port == "443" && slices.ContainsFunc(g.hosts, func(p *regexp.Regexp) bool { return p.MatchString(host) })
}

// judgeWritten refuses an address written out, not a name, that is not public,
// before the operator's proxy hears of it.
func (g *Gate) judgeWritten(ctx context.Context, address string) error {
	if g.named(address) {
		return nil
	}
	host, _, _ := net.SplitHostPort(address)
	if ip, err := netip.ParseAddr(host); err == nil {
		public, err := httpx.NewRule(net.DefaultResolver).Public(ctx, ip)
		if err != nil || public {
			return err
		}
		return fmt.Errorf("%w: %s", httpx.ErrNotPublic, host)
	}
	if endsInNumber(host) {
		// An address spelled as no name can be (127.1, 0x7f000001), which the
		// operator's proxy might read as one.
		return fmt.Errorf("%w: %s", httpx.ErrNotPublic, host)
	}
	return nil
}

// endsInNumber reports whether host's last label is a number, decimal or
// hexadecimal, which makes it an address in any spelling and never a name.
func endsInNumber(host string) bool {
	last := host[strings.LastIndex(host, ".")+1:]
	_, err := strconv.ParseUint(last, 0, 64)
	return err == nil || last != "" && strings.Trim(last, "0123456789") == ""
}

// fail answers a request that reached nothing: with [Refusal] for an address the
// run may not reach, told to [Config.Refused], and with the failure otherwise.
func (g *Gate) fail(w http.ResponseWriter, address string, err error) {
	if !errors.Is(err, httpx.ErrNotPublic) {
		http.Error(w, "the address could not be reached", http.StatusBadGateway)
		return
	}
	g.tell(address)
	down, _, hijackErr := http.NewResponseController(w).Hijack()
	if hijackErr != nil {
		http.Error(w, Refusal, http.StatusForbidden)
		return
	}
	defer func() { _ = down.Close() }()
	_, _ = fmt.Fprintf(down, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\n"+
		"Connection: close\r\n\r\n%s", http.StatusForbidden, Refusal, len(Refusal), Refusal)
}

// tell reports a refused address the first time: a model or an exporter asks
// again and again.
func (g *Gate) tell(address string) {
	g.mu.Lock()
	first := !g.told[address]
	g.told[address] = true
	g.mu.Unlock()
	if first && g.refused != nil {
		g.refused(address)
	}
}

// enter counts a request among those [Gate.Close] waits for, and is false once
// the gate is closed.
func (g *Gate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.running.Add(1)
	return true
}

// hold keeps c to be closed with the gate, and is false once that is closed.
func (g *Gate) hold(c net.Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.conns[c] = struct{}{}
	return true
}

// drop closes c and forgets it.
func (g *Gate) drop(c net.Conn) {
	_ = c.Close()
	g.mu.Lock()
	delete(g.conns, c)
	g.mu.Unlock()
}

// AddressOf is where u's request goes, its scheme's port where it names none.
func AddressOf(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "ws": "80"}[u.Scheme]
		if port == "" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// cleanAddress is a host:port in the one spelling two of them are compared in:
// lower case, with no root dot, an address as netip writes it.
func cleanAddress(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" {
		return "", fmt.Errorf("webgate: %q is no host:port", address)
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	}
	return net.JoinHostPort(host, port), nil
}

// hostPattern is a service name of [Config.Hosts] as what it matches.
func hostPattern(host string) *regexp.Regexp {
	return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(strings.ToLower(host)), `\*`, "[a-z0-9-]+") + "$")
}
