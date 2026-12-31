package httpx

import (
	"crypto/x509"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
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

// RootsIn is what a server's or a proxy's certificate is verified by: this
// machine's authorities and those env's files hold, nil for the machine's alone.
// A file [certificatesIn] refuses adds none, and the handshake then says why.
// builtin, nil for none, adds what a machine without authorities of its own trusts.
func RootsIn(env map[string]string, builtin func(*x509.CertPool)) *x509.CertPool {
	held := authoritiesIn(env)
	if len(held) == 0 && builtin == nil {
		return nil
	}
	machine, err := x509.SystemCertPool()
	if err != nil {
		machine = x509.NewCertPool()
	}
	return rootsOf(machine, held, builtin)
}

// rootsOf adds held to machine's, and builtin's where machine has none but held:
// Go reads SSL_CERT_FILE and SSL_CERT_DIR as the machine's own.
func rootsOf(machine *x509.CertPool, held [][]byte, builtin func(*x509.CertPool)) *x509.CertPool {
	named := x509.NewCertPool()
	for _, certificates := range held {
		machine.AppendCertsFromPEM(certificates)
		named.AppendCertsFromPEM(certificates)
	}
	if builtin != nil && machine.Equal(named) {
		builtin(machine)
	}
	return machine
}

// authoritiesIn is the files env names more certificate authorities by, read.
func authoritiesIn(env map[string]string) [][]byte {
	files := []string{env["NODE_EXTRA_CA_CERTS"], env["SSL_CERT_FILE"]}
	for _, dir := range filepath.SplitList(env["SSL_CERT_DIR"]) {
		entries, _ := os.ReadDir(dir) // none for one that can't be read
		for _, entry := range entries {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}
	var held [][]byte
	for _, file := range files {
		if file == "" {
			continue
		}
		if certificates, err := certificatesIn(file); err == nil {
			held = append(held, certificates)
		}
	}
	return held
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
