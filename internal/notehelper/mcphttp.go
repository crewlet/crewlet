package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/mcphttp"

	"golang.org/x/crypto/x509roots/fallback/bundle"
)

// mcpServerConfig is what -adapter mcp-http reads from the file -config names:
// the server, the file the run's script recorded the harness's way to the
// network in, and the one to say in how reaching the server went.
type mcpServerConfig struct {
	mcphttp.Server
	Network string `json:"network"`
	Outcome string `json:"outcome"`
}

// runMCPHTTP is -adapter mcp-http: an MCP server reached over HTTP, for a harness that starts
// this as its stdio server ([mcphttp.Relay]). How reaching the server went is
// left in the file the run's end reads ([keepOutcome]). Nothing it says names the
// address or a header's value.
func runMCPHTTP(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	cfg, err := readMCPServer(f.config)
	if err != nil {
		fmt.Fprintln(stderr, "notehelper: mcp-http:", err)
		return exitUsage
	}
	told := func(o mcphttp.Outcome) {
		if lost := keepOutcome(cfg.Outcome, o); lost != nil {
			fmt.Fprintln(stderr, "notehelper: mcp-http: how reaching the server went was not kept:", lost)
		}
	}
	if err = mcphttp.New(cfg.Server, serverClient(readNetwork(cfg.Network)), told).Run(ctx, stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "notehelper:", err)
		return exitError
	}
	return exitDone
}

// keepOutcome writes o to the file at path, but NOTHING OVER A START THAT WAS
// ANSWERED: a harness may start a server again that it lost, and the run had its
// tools by then.
func keepOutcome(path string, o mcphttp.Outcome) error {
	if was, err := os.ReadFile(path); err == nil && string(was) == string(mcphttp.Reached) {
		return nil
	}
	return os.WriteFile(path, []byte(o), 0o600)
}

// readMCPServer reads the config at path, whose errors never quote it.
func readMCPServer(path string) (mcpServerConfig, error) {
	var c mcpServerConfig
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("the server's file could not be read: %w", err)
	}
	if json.Unmarshal(raw, &c) != nil || c.URL == "" || c.Network == "" || c.Outcome == "" {
		return c, errors.New("the server's file is not a JSON object with its url, network and outcome")
	}
	return c, nil
}

// readNetwork is the variables the harness was started with that say how a
// program reaches the network, a NAME=value a line, none for no file: a harness
// may start its servers without them.
func readNetwork(path string) map[string]string {
	env := map[string]string{}
	file, err := os.Open(path)
	if err != nil {
		return env
	}
	defer func() { _ = file.Close() }()
	for lines := bufio.NewScanner(file); lines.Scan(); {
		if name, value, ok := strings.Cut(lines.Text(), "="); ok {
			env[name] = value
		}
	}
	return env
}

// serverClient reaches a server as env says. No timeout: a call may take as
// long as its tool does, and the harness gives it up.
func serverClient(env map[string]string) *http.Client {
	return httpx.Customized(0, func(t *http.Transport) {
		proxy := httpx.ProxyIn(env)
		t.Proxy = func(q *http.Request) (*url.URL, error) { return proxy(q.URL) }
		t.TLSClientConfig = &tls.Config{RootCAs: httpx.RootsIn(env, builtInAuthorities), MinVersion: tls.VersionTLS12}
	})
}

// builtInAuthorities adds the authorities a slim image has none of, as a harness
// brings its own. Never the package that holds them ready for the whole program:
// it reads them at every start of the helper, a hook's too.
func builtInAuthorities(pool *x509.CertPool) {
	for root := range bundle.Roots() {
		authority, err := x509.ParseCertificate(root.Certificate)
		if err != nil {
			continue
		}
		if root.Constraint == nil {
			pool.AddCert(authority)
		} else {
			pool.AddCertWithConstraint(authority, root.Constraint)
		}
	}
}
