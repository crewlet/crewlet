package httpx

import (
	"crypto/x509"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"syscall"

	"golang.org/x/net/http/httpproxy"
)

// ProxyIn is the proxy for an address by env's variables, nil for a direct
// connection, loopback always among them. HTTP_PROXY serves https too where
// nothing else is set, and NO_PROXY may be parted by spaces as by commas, as
// Claude Code 2.1.358 and Qwen Code 0.31.1 read them (measured). ALL_PROXY serves
// a scheme whose own is unset, as Claude Code reads it; Qwen Code reads none.
func ProxyIn(env map[string]string) func(*url.URL) (*url.URL, error) {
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

// authorities are the variables a program finds more certificate authorities by.
var authorities = []string{"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE"}

// RootsIn is what a server's or a proxy's certificate is verified by: this
// machine's authorities and those env's files hold, nil for the machine's alone.
// A file [certificatesIn] refuses adds none, and the handshake then says why.
func RootsIn(env map[string]string) *x509.CertPool {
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
// by mistake would hold the call and a device would fill the memory. It
// opens without waiting, and checks the open file rather than its path.
func certificatesIn(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // the environment's own variable, its administrator's choice
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("httpx: %s is not a regular file", path)
	}
	held, err := io.ReadAll(io.LimitReader(f, maxCertificates+1))
	if err != nil {
		return nil, err
	}
	if len(held) > maxCertificates {
		return nil, fmt.Errorf("httpx: %s is larger than %d bytes, the most a file of certificates may hold", path, maxCertificates)
	}
	return held, nil
}
