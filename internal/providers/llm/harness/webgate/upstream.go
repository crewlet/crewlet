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
	"slices"

	"golang.org/x/net/proxy"

	"github.com/crewlet/crewlet/internal/httpx"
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

// Proxies are the operator's proxies that calls to address go through by env's variables,
// each host:port, whichever scheme they are made with.
func Proxies(env map[string]string, address string) []string {
	var out []string
	upstream := httpx.ProxyIn(env)
	for _, scheme := range []string{"http", "https"} {
		via, err := upstream(&url.URL{Scheme: scheme, Host: address})
		if err == nil && via != nil && !slices.Contains(out, addressOf(via)) {
			out = append(out, addressOf(via))
		}
	}
	return out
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
