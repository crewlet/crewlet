package webgate

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/proxy"
)

// proxyVariables are the variables a program finds its proxy by, in the order
// each pair is read.
var proxyVariables = []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy",
	"NO_PROXY", "no_proxy"}

// IsProxyVariable reports whether name is one a program finds its proxy by, so
// its value is no address the entry's calls go to.
func IsProxyVariable(name string) bool {
	for _, v := range proxyVariables {
		if v == name {
			return true
		}
	}
	return false
}

// Point turns a run's environment, in place, to the gate: every proxy variable
// names it, and no address is excepted. ALL_PROXY is removed rather than set,
// since a harness that reads it reads the two others first.
func (g *Gate) Point(env map[string]string) {
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		env[name] = g.URL()
	}
	env["NO_PROXY"], env["no_proxy"] = "", ""
	delete(env, "ALL_PROXY")
	delete(env, "all_proxy")
}

// upstreamOf is the operator's proxy for an address by env's variables, nil for a
// direct connection, loopback always among them. HTTP_PROXY serves https too where
// nothing else is set, and NO_PROXY may be parted by spaces as by commas, as
// Claude Code 2.1.358 and Qwen Code 0.31.1 read them (measured). ALL_PROXY serves
// a scheme whose own is unset, as Claude Code reads it; Qwen Code reads none.
func upstreamOf(env map[string]string) func(*url.URL) (*url.URL, error) {
	first := func(names ...string) string {
		for _, name := range names {
			if env[name] != "" {
				return env[name]
			}
		}
		return ""
	}
	return (&httpproxy.Config{
		HTTPProxy:  first("HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"),
		HTTPSProxy: first("HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "HTTP_PROXY", "http_proxy"),
		NoProxy:    strings.Join(strings.Fields(first("NO_PROXY", "no_proxy")), ","),
	}).ProxyFunc()
}

// Proxies are the operator's proxies that calls to address go through by env's variables,
// each host:port, whichever scheme they are made with.
func Proxies(env map[string]string, address string) []string {
	var out []string
	upstream := upstreamOf(env)
	for _, scheme := range []string{"http", "https"} {
		via, err := upstream(&url.URL{Scheme: scheme, Host: address})
		if err == nil && via != nil && !slices.Contains(out, addressOf(via)) {
			out = append(out, addressOf(via))
		}
	}
	return out
}

// authorities are the variables a program finds more certificate authorities by.
var authorities = []string{"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE"}

// rootsOf is what a proxy's certificate is verified by: this machine's
// authorities and those env's files hold, nil for the machine's alone. A file
// [certificatesIn] refuses adds none, and the proxy's handshake then says why.
func rootsOf(env map[string]string) *x509.CertPool {
	var pool *x509.CertPool
	for _, name := range authorities {
		if env[name] == "" {
			continue
		}
		held, err := certificatesIn(env[name])
		if err != nil {
			continue
		}
		if pool == nil {
			if pool, err = x509.SystemCertPool(); err != nil {
				pool = x509.NewCertPool()
			}
		}
		pool.AppendCertsFromPEM(held)
	}
	return pool
}

// maxCertificates bounds a file of authorities: several times a system's whole
// bundle, which is about 220 KiB.
const maxCertificates = 1 << 20

// certificatesIn reads a regular file of at most [maxCertificates]: a pipe named
// by mistake would hold the call and a device would fill the engine's memory. It
// opens without waiting, and checks the open file rather than its path.
func certificatesIn(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // the entry's own variable, its administrator's choice
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("webgate: %s is not a regular file", path)
	}
	held, err := io.ReadAll(io.LimitReader(f, maxCertificates+1))
	if err != nil {
		return nil, err
	}
	if len(held) > maxCertificates {
		return nil, fmt.Errorf("webgate: %s is larger than %d bytes, the most a file of certificates may hold", path, maxCertificates)
	}
	return held, nil
}

// dialThrough connects to address through the operator's proxy at via, verifying
// its certificate by roots.
func dialThrough(ctx context.Context, d *net.Dialer, roots *x509.CertPool, via *url.URL, address string) (net.Conn, error) {
	switch via.Scheme {
	case "socks5", "socks5h":
		var auth *proxy.Auth
		if via.User != nil {
			password, _ := via.User.Password()
			auth = &proxy.Auth{User: via.User.Username(), Password: password}
		}
		socks, err := proxy.SOCKS5("tcp", addressOf(via), auth, d)
		if err != nil {
			return nil, err
		}
		return socks.(proxy.ContextDialer).DialContext(ctx, "tcp", address)
	case "http", "https":
	default:
		return nil, fmt.Errorf("webgate: the proxy's scheme %q is none this can dial: use http, https or socks5", via.Scheme)
	}
	c, err := d.DialContext(ctx, "tcp", addressOf(via))
	if err != nil {
		return nil, err
	}
	if via.Scheme == "https" {
		secured := tls.Client(c, &tls.Config{ServerName: via.Hostname(), RootCAs: roots, MinVersion: tls.VersionTLS12})
		if err = secured.HandshakeContext(ctx); err != nil {
			_ = c.Close()
			return nil, err
		}
		c = secured
	}
	// The exchange ends with the request's context: a proxy that never answers
	// would hold it past the run otherwise.
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	up, err := ask(c, via, address)
	if !stop() && err == nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return up, nil
}

// addressOf is where via, a proxy, listens, on its scheme's own port where it names none.
func addressOf(via *url.URL) string {
	port := map[string]string{"socks5": "1080", "socks5h": "1080", "https": "443"}[via.Scheme]
	return net.JoinHostPort(via.Hostname(), cmp.Or(via.Port(), port, "80"))
}

// ask opens a tunnel to address on c, a connection to the proxy via.
func ask(c net.Conn, via *url.URL, address string) (net.Conn, error) {
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: address}, Host: address, Header: http.Header{}}
	if via.User != nil {
		password, _ := via.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+
			base64.StdEncoding.EncodeToString([]byte(via.User.Username()+":"+password)))
	}
	if err := req.Write(c); err != nil {
		return nil, err
	}
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, req) //nolint:bodyclose // what follows a tunnel's answer is the tunnel, and [dialThrough] closes its connection
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, proxyAnswered(res)
	}
	return &readFirst{Conn: c, r: br}, nil
}

// proxyAnswered is what kept a request from its address: the operator's proxy's
// own answer.
func proxyAnswered(res *http.Response) error {
	return fmt.Errorf("webgate: the operator's proxy answered %s", res.Status)
}

// readFirst is a connection whose first bytes were read with the proxy's answer.
type readFirst struct {
	net.Conn
	r io.Reader
}

func (c *readFirst) Read(b []byte) (int, error) { return c.r.Read(b) }

// CloseWrite passes a half close on where the connection has one.
func (c *readFirst) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}
