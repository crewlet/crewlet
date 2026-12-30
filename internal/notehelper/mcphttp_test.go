package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/mcphttp"
)

// A SERVER THE HARNESS REACHES IS REACHED BY THE HELPER TOO, by the proxy and the
// authorities the run's script recorded, though the harness starts it with
// neither; and the file the run's end reads says how it went. Whatever does,
// nothing said holds the header's value or the address's.
//
// Mutations, each red: leave the recorded proxy out; leave the authorities out; keep no outcome.
func TestTheHelperReachesAServerAsTheHarnessWould(t *testing.T) {
	t.Parallel()
	const key, inURL = "made-up-key-0001", "made-up-key-0002"
	for name, c := range map[string]struct {
		trusts  bool
		status  int
		outcome string
	}{
		"by its proxy and authorities": {true, http.StatusOK, "answered"},
		"an authority not known":       {false, http.StatusOK, "could not be reached"},
		"the sign-in refused":          {true, http.StatusUnauthorized, "refused the sign-in"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if q.Host != "example.com" || q.URL.Path != "/s/"+inURL+"/mcp" || q.Header.Get("Authorization") != "Bearer "+key {
					t.Errorf("the server was asked %s %s with %q", q.Host, q.URL.Path, q.Header.Get("Authorization"))
				}
				if q.Method != http.MethodPost {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"s","version":"1"}}}`)
			}))
			t.Cleanup(server.Close)

			dir := t.TempDir()
			at := func(file string, body []byte) string {
				path := filepath.Join(dir, file)
				if err := os.WriteFile(path, body, 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			network := "HTTPS_PROXY=" + proxyTo(t, server.Listener.Addr().String()) + "\n"
			if c.trusts {
				network += "NODE_EXTRA_CA_CERTS=" + at("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})) + "\n"
			}
			config, err := json.Marshal(map[string]any{"url": "https://example.com/s/" + inURL + "/mcp",
				"headers": map[string]string{"Authorization": "Bearer " + key},
				"network": at("network", []byte(network)), "outcome": filepath.Join(dir, "outcome")})
			if err != nil {
				t.Fatal(err)
			}

			stdin, says := io.Pipe()
			hears, stdout := io.Pipe()
			var stderr bytes.Buffer
			ended := make(chan int, 1)
			go func() {
				ended <- runMCPHTTP(t.Context(), flags{config: at("config", config)}, stdin, stdout, &stderr, os.Getenv)
				_ = stdout.Close()
			}()
			if _, err = io.WriteString(says, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"h","version":"1"}}}`+"\n"); err != nil {
				t.Fatal(err)
			}
			answer, err := bufio.NewReader(hears).ReadString('\n')
			if err != nil {
				t.Fatalf("no answer: %v; said %q", err, &stderr)
			}
			_ = says.Close()
			<-ended
			if good := strings.Contains(answer, `"result"`); good != (c.outcome == "answered") {
				t.Errorf("the harness is answered %s", answer)
			}
			if got, err := os.ReadFile(filepath.Join(dir, "outcome")); err != nil || string(got) != c.outcome {
				t.Errorf("the outcome is %q (%v), want %q", got, err, c.outcome)
			}
			if said := answer + stderr.String(); strings.Contains(said, key) || strings.Contains(said, inURL) {
				t.Errorf("a value of the company's is said: %s", said)
			}
		})
	}
}

// A SERVER THE RUN HAD ONCE is never one it went without, however a later start of
// the helper goes; one reached at a later try is reached.
//
// Mutation: write every outcome.
func TestAnAnsweredStartStaysTheOutcome(t *testing.T) {
	t.Parallel()
	at := filepath.Join(t.TempDir(), "outcome")
	for _, c := range []struct{ told, want mcphttp.Outcome }{
		{mcphttp.Unanswered, mcphttp.Unanswered},
		{mcphttp.Unreachable, mcphttp.Unreachable}, {mcphttp.SignedOut, mcphttp.SignedOut},
		{mcphttp.Reached, mcphttp.Reached}, {mcphttp.Unreachable, mcphttp.Reached}, {mcphttp.Refused, mcphttp.Reached}, {mcphttp.Unanswered, mcphttp.Reached},
	} {
		if err := keepOutcome(at, c.told); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(at); err != nil || string(got) != string(c.want) {
			t.Errorf("after %q the file says %q (%v), want %q", c.told, got, err, c.want)
		}
	}
}

// proxyTo is the address of a proxy that connects every tunnel to the server at addr.
func proxyTo(t *testing.T, addr string) string {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method != http.MethodConnect || q.Host != "example.com:443" {
			t.Errorf("the proxy was asked %s %s", q.Method, q.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		to, err := new(net.Dialer).DialContext(q.Context(), "tcp", addr)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		from, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = to.Close()
			return
		}
		go func() { _, _ = io.Copy(to, from); _ = to.Close() }()
		go func() { _, _ = io.Copy(from, to); _ = from.Close() }()
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL
}
