package webgate

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
)

// served is a listener of the test's own, which says who asked it.
type served struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
	heads []http.Header
}

func serve(t *testing.T, answer http.HandlerFunc) *served {
	t.Helper()
	s := &served{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, r.Method+" "+r.Host+r.URL.Path)
		s.heads = append(s.heads, r.Header.Clone())
		s.mu.Unlock()
		if answer != nil {
			answer(w, r)
			return
		}
		_, _ = io.WriteString(w, "served")
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *served) address() string { return s.Listener.Addr().String() }

func (s *served) hits() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// open is a gate of cfg, closed with the test.
func open(t *testing.T, cfg Config) *Gate {
	t.Helper()
	g, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return g
}

// through is a client that asks everything through g, as a harness does.
func through(t *testing.T, g *Gate) *http.Client {
	t.Helper()
	proxy, err := url.Parse(g.URL())
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// get asks address through c and answers its status and body.
func get(t *testing.T, c *http.Client, method, address string, header http.Header) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, address, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

// connect opens a tunnel to address through g, showing credential, and answers
// the status line, the connection and its reader.
func connect(t *testing.T, g *Gate, address, credential string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", g.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_, _ = fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", address, address,
		base64.StdEncoding.EncodeToString([]byte(credential)))
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return res, c, br
}

func (g *Gate) credential() string { return user + ":" + g.secret }

// resolving has g dial name's port at the address to, still judged by its own
// rule: no test asks a real resolver.
func resolving(g *Gate, names map[string]string) {
	at := func(address string) string {
		host, port, _ := net.SplitHostPort(address)
		if to, ok := names[host]; ok {
			return net.JoinHostPort(to, port)
		}
		return address
	}
	entry, public := *g.entry, g.public
	g.public = func(ctx context.Context, network, address string) (net.Conn, error) {
		return public(ctx, network, at(address))
	}
	g.connect = func(ctx context.Context, network, address string) (net.Conn, error) {
		return entry.DialContext(ctx, network, at(address))
	}
}

// AN ADDRESS THAT IS NOT PUBLIC IS REFUSED, asked plainly or through a tunnel,
// written out or behind a name, and the answer says why. The listener is never
// reached, and the refusal is told once, with no path or query.
//
// Mutation: have dial call plain for every address, and each case is served.
func TestARunReachesNoAddressOfTheEnginesNetwork(t *testing.T) {
	t.Parallel()
	inside := serve(t, nil)
	_, port, _ := net.SplitHostPort(inside.address())
	var told []string
	g := open(t, Config{Refused: func(address string, why error) {
		told = append(told, address)
		if !errors.Is(why, httpx.ErrNotPublic) {
			t.Errorf("%s was refused for %v", address, why)
		}
	}, Failed: func(address string, why error) { t.Errorf("%s was told as failed: %v", address, why) }})
	resolving(g, map[string]string{"public.example.com": "127.0.0.1"})
	c := through(t, g)
	hosts := []string{"127.0.0.1", "localhost", "[::1]", "[::ffff:127.0.0.1]", "10.1.2.3", "169.254.169.254",
		"public.example.com", "PUBLIC.example.com."}
	for _, host := range hosts {
		status, body := get(t, c, http.MethodGet, "http://"+host+":"+port+"/page?secret=x", nil)
		if status != http.StatusForbidden || body != Refusal {
			t.Errorf("GET %s answered %d %q, want 403 and the refusal", host, status, body)
		}
		res, _, _ := connect(t, g, host+":"+port, g.credential())
		if res.StatusCode != http.StatusForbidden || !strings.Contains(res.Status, Refusal) {
			t.Errorf("CONNECT %s answered %q, want 403 with the refusal in its status line", host, res.Status)
		}
	}
	if hits := inside.hits(); len(hits) > 0 {
		t.Errorf("the listener was asked %v", hits)
	}
	slices.Sort(told)
	if len(slices.Compact(slices.Clone(told))) != len(told) || strings.ContainsAny(strings.Join(told, " "), "/?") {
		t.Errorf("told %v, want each address once, by its host and port alone", told)
	}
}

// A REDIRECT IS JUDGED AS WHAT IT REACHES: the harness follows it through the
// gate, or is refused.
func TestARedirectInsideIsRefused(t *testing.T) {
	t.Parallel()
	inside := serve(t, nil)
	page := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+inside.address()+"/page", http.StatusFound)
	})
	g := open(t, Config{Addresses: []string{page.address()}})
	if status, _ := get(t, through(t, g), http.MethodGet, page.URL, nil); status != http.StatusForbidden {
		t.Errorf("the redirect answered %d, want 403", status)
	}
	if hits := inside.hits(); len(hits) > 0 {
		t.Errorf("the listener behind the redirect was asked %v", hits)
	}
}

// EXACT MEANS EXACT: an address the entry names is reached by its own host and
// port, in any spelling of them. The host on another port is refused, and so is
// another name for the same address.
//
// Mutation: compare the host alone, or the resolved address, and a case is served.
func TestAnEntrysAddressIsAdmittedExactly(t *testing.T) {
	t.Parallel()
	gateway, other := serve(t, nil), serve(t, nil)
	_, port, _ := net.SplitHostPort(gateway.address())
	_, otherPort, _ := net.SplitHostPort(other.address())
	g := open(t, Config{Addresses: []string{"Gateway.example.com:" + port}})
	resolving(g, map[string]string{"gateway.example.com": "127.0.0.1", "alias.example.com": "127.0.0.1"})
	c := through(t, g)
	for host, want := range map[string]int{
		"gateway.example.com:" + port:      http.StatusOK,
		"GATEWAY.example.com.:" + port:     http.StatusOK,
		"gateway.example.com:" + otherPort: http.StatusForbidden,
		"alias.example.com:" + port:        http.StatusForbidden,
		"127.0.0.1:" + port:                http.StatusForbidden,
	} {
		if status, _ := get(t, c, http.MethodGet, "http://"+host+"/v1", nil); status != want {
			t.Errorf("GET %s answered %d, want %d", host, status, want)
		}
		if res, _, _ := connect(t, g, host, g.credential()); res.StatusCode != want {
			t.Errorf("CONNECT %s answered %d, want %d", host, res.StatusCode, want)
		}
	}
	if hits := other.hits(); len(hits) > 0 {
		t.Errorf("the host's other port was asked %v", hits)
	}
}

// A CLOUD'S SERVICE IS ADMITTED BY ITS OWN NAME, on 443 alone: a load balancer's
// name under the same domain is not, nor a name that only begins or ends like it.
func TestAServiceIsAdmittedByItsNameNotItsDomain(t *testing.T) {
	t.Parallel()
	g := open(t, Config{Hosts: []string{"bedrock-runtime.*.amazonaws.com", "claude.googleapis.com"}})
	for address, want := range map[string]bool{
		"bedrock-runtime.us-east-1.amazonaws.com:443":             true,
		"claude.googleapis.com:443":                               true,
		"bedrock-runtime.us-east-1.amazonaws.com:80":              false,
		"internal-lb-1.us-east-1.elb.amazonaws.com:443":           false,
		"bedrock-runtime.a.b.amazonaws.com:443":                   false,
		"bedrock-runtime.us-east-1.amazonaws.com.example.com:443": false,
		"x.bedrock-runtime.us-east-1.amazonaws.com:443":           false,
		"claudexgoogleapis.com:443":                               false,
	} {
		if got := g.named(address); got != want {
			t.Errorf("named(%s) = %t, want %t", address, got, want)
		}
	}
}

// THE METADATA ADDRESS ANSWERS A CLOUD'S OWN CLIENT AND NOTHING ELSE: a GET with
// the entry's cloud's header. It is refused with no header, with another cloud's,
// with any other method, on an entry of no cloud, and through a tunnel, where the
// header can't be seen. No forwarding header is added, which the service refuses.
//
// Mutation: drop the method, the header or the tunnel's rule, and a case is
// served.
func TestTheMetadataAddressNeedsTheCloudsHeader(t *testing.T) {
	t.Parallel()
	service := serve(t, nil)
	google, azure := Header{"Metadata-Flavor", "Google"}, Header{"Metadata", "true"}
	const at = "http://169.254.169.254/computeMetadata/v1/token"
	for _, one := range []struct {
		what    string
		entry   []Header
		method  string
		address string
		sent    http.Header
		want    int
	}{
		{"Google's client", []Header{google}, http.MethodGet, at, http.Header{"Metadata-Flavor": {"Google"}}, 200},
		{"by the service's name", []Header{google}, http.MethodGet, "http://metadata.google.internal./x",
			http.Header{"Metadata-Flavor": {"Google"}}, 200},
		{"Azure's client", []Header{azure}, http.MethodGet, at, http.Header{"Metadata": {"true"}}, 200},
		{"a fetch", []Header{google}, http.MethodGet, at, nil, 403},
		{"another value", []Header{google}, http.MethodGet, at, http.Header{"Metadata-Flavor": {"x"}}, 403},
		{"another cloud's entry", []Header{azure}, http.MethodGet, at, http.Header{"Metadata-Flavor": {"Google"}}, 403},
		{"an entry of no cloud", nil, http.MethodGet, at, http.Header{"Metadata-Flavor": {"Google"}}, 403},
		{"a PUT", []Header{google}, http.MethodPut, at, http.Header{"Metadata-Flavor": {"Google"}}, 403},
		{"a POST", []Header{google}, http.MethodPost, at, http.Header{"Metadata-Flavor": {"Google"}}, 403},
		{"another port", []Header{google}, http.MethodGet, "http://169.254.169.254:8080/", http.Header{"Metadata-Flavor": {"Google"}}, 403},
		{"another link-local address", []Header{google}, http.MethodGet, "http://169.254.7.7/", http.Header{"Metadata-Flavor": {"Google"}}, 403},
	} {
		g := open(t, Config{Metadata: one.entry})
		g.metadataAt = service.address()
		if status, _ := get(t, through(t, g), one.method, one.address, one.sent); status != one.want {
			t.Errorf("%s answered %d, want %d", one.what, status, one.want)
		}
		if res, _, _ := connect(t, g, "169.254.169.254:80", g.credential()); res.StatusCode != http.StatusForbidden {
			t.Errorf("%s: a tunnel there answered %d, want 403", one.what, res.StatusCode)
		}
	}
	for _, head := range service.heads {
		for name := range head {
			if strings.HasPrefix(name, "X-Forwarded") || name == "Forwarded" || strings.HasPrefix(name, "Proxy-") {
				t.Errorf("the service was handed %s", name)
			}
		}
	}
}

// AN ADMITTED CONNECTION SERVES NO LATER REQUEST: the metadata service keeps its
// connections open, and one kept by the gate would carry a fetch that shows no
// header, with no dial to judge.
//
// Mutation: send the admitted request on g.direct with a dial that goes there, and
// the fetch behind it is served.
func TestAMetadataConnectionIsNeverReused(t *testing.T) {
	t.Parallel()
	service := serve(t, nil)
	g := open(t, Config{Metadata: []Header{{"Metadata-Flavor", "Google"}}})
	g.metadataAt = service.address()
	c := through(t, g)
	for range 3 {
		if status, _ := get(t, c, http.MethodGet, "http://169.254.169.254/token", http.Header{"Metadata-Flavor": {"Google"}}); status != 200 {
			t.Fatalf("the client's own request answered %d", status)
		}
		if status, _ := get(t, c, http.MethodGet, "http://169.254.169.254/token", nil); status != http.StatusForbidden {
			t.Fatalf("a fetch after it answered %d, want 403", status)
		}
	}
	if hits := service.hits(); len(hits) != 3 {
		t.Errorf("the service was asked %v, want the client's three", hits)
	}
}

// THE CREDENTIAL IS THE LAUNCH'S: without it nothing is carried, and another run's is
// refused.
func TestTheCredentialIsOneLaunchs(t *testing.T) {
	t.Parallel()
	gateway := serve(t, nil)
	cfg := Config{Addresses: []string{gateway.address()}}
	g, ended := open(t, cfg), open(t, cfg)
	old := ended.credential()
	ended.Close()
	for what, credential := range map[string]string{"none": "", "a guess": user + ":x", "an ended run's": old} {
		if res, _, _ := connect(t, g, gateway.address(), credential); res.StatusCode != http.StatusProxyAuthRequired {
			t.Errorf("%s answered %d, want 407", what, res.StatusCode)
		}
	}
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	if status, _ := get(t, &http.Client{Transport: tr}, http.MethodGet, "http://"+g.ln.Addr().String()+"/", nil); status != http.StatusProxyAuthRequired {
		t.Errorf("a plain caller answered %d, want 407", status)
	}
	if hits := gateway.hits(); len(hits) > 0 {
		t.Errorf("the gateway was asked %v", hits)
	}
}

// A GATE THAT HAS ENDED HAS NO PORT, however soon it ends after it was opened. The listener itself
// is asked, since a port that is free again can be anybody's.
//
// Mutation: serve in a goroutine that Close doesn't wait for.
func TestAnEndedGateHasNoPort(t *testing.T) {
	t.Parallel()
	for i := range 50 {
		g := open(t, Config{})
		g.Close()
		if err := g.ln.(*net.TCPListener).SetDeadline(time.Time{}); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("gate %d is closed and its port is still open: %v", i+1, err)
		}
	}
}

// AN ANSWER IS CARRIED AS IT IS MADE, each piece before the next one exists, so a
// model's long answer streams; and the run's end ends it on both sides.
//
// Mutation: drop FlushInterval, or the connections Close ends, and it hangs.
func TestAnAnswerStreamsAndEndsWithTheRun(t *testing.T) {
	t.Parallel()
	for _, tunnelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("tunnelled=%t", tunnelled), func(t *testing.T) {
			t.Parallel()
			next, gone := make(chan string), make(chan struct{})
			gateway := serve(t, func(w http.ResponseWriter, r *http.Request) {
				defer close(gone)
				for {
					select {
					case piece := <-next:
						_, _ = io.WriteString(w, piece+"\n")
						_ = http.NewResponseController(w).Flush()
					case <-r.Context().Done():
						return
					}
				}
			})
			g := open(t, Config{Addresses: []string{gateway.address()}})
			var body *bufio.Reader
			if tunnelled {
				_, c, br := connect(t, g, gateway.address(), g.credential())
				_, _ = fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
				next <- "first"
				res, err := http.ReadResponse(br, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				body = bufio.NewReader(res.Body)
			} else {
				go func() { next <- "first" }()
				res, err := through(t, g).Get(gateway.URL) //nolint:noctx // ended by the gate
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				body = bufio.NewReader(res.Body)
			}
			if line, err := body.ReadString('\n'); line != "first\n" {
				t.Fatalf("read %q, %v", line, err)
			}
			for _, piece := range []string{"second", "third"} {
				next <- piece
				if line, err := body.ReadString('\n'); line != piece+"\n" {
					t.Fatalf("read %q, %v, want %s before the next is made", line, err, piece)
				}
			}
			g.Close()
			<-gone
			if _, err := body.ReadString('\n'); err == nil {
				t.Error("the run's side is still open after the gate closed")
			}
		})
	}
}

// operatorsProxy is a proxy of the operator's that records what it is asked for
// and answers it all itself.
func operatorsProxy(t *testing.T) *served {
	return serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			_, _ = io.WriteString(w, "by the operator's proxy")
			return
		}
		c, _, _ := http.NewResponseController(w).Hijack()
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\nthrough the operator's proxy")
		_ = c.Close()
	})
}

// THE OPERATOR'S HTTPS_PROXY IS USED BEHIND THE GATE, with its own credential, for
// a name and never for an address that is not public.
func TestTheOperatorsProxyIsBehindTheGate(t *testing.T) {
	t.Parallel()
	operator := operatorsProxy(t)
	at := "http://op:pw@" + operator.address()
	for _, env := range []map[string]string{
		{"HTTPS_PROXY": at, "HTTP_PROXY": at}, {"https_proxy": at, "http_proxy": at}, {"ALL_PROXY": at}, {"HTTP_PROXY": at},
	} {
		g := open(t, Config{Env: env})
		res, _, br := connect(t, g, "site.example.com:443", g.credential())
		if said, _ := io.ReadAll(br); res.StatusCode != http.StatusOK || string(said) != "through the operator's proxy" {
			t.Errorf("%v: a tunnel answered %d %q", env, res.StatusCode, said)
		}
		if _, body := get(t, through(t, g), http.MethodGet, "http://site.example.com/", nil); body != "by the operator's proxy" {
			t.Errorf("%v: a plain request answered %q", env, body)
		}
		before := len(operator.hits())
		for _, inside := range []string{"10.1.2.3", "169.254.169.254", "127.0.0.1", "localhost", "127.1", "2130706433",
			"0x7f000001", "LocalHost.", "box.localhost", "metadata.google.internal"} {
			if inside == "metadata.google.internal" {
				if status, _ := get(t, through(t, g), http.MethodGet, "http://"+inside+"./", nil); status != http.StatusForbidden {
					t.Errorf("%v: GET %s answered %d, want 403", env, inside, status)
				}
				continue // a tunnel to its port 443 finds no metadata
			}
			if res, _, _ := connect(t, g, inside+":443", g.credential()); res.StatusCode != http.StatusForbidden {
				t.Errorf("%v: CONNECT %s answered %d, want 403", env, inside, res.StatusCode)
			}
			if status, _ := get(t, through(t, g), http.MethodGet, "http://"+inside+"/", nil); status != http.StatusForbidden {
				t.Errorf("%v: GET %s answered %d, want 403", env, inside, status)
			}
		}
		if after := operator.hits(); len(after) != before {
			t.Errorf("%v: the operator's proxy was asked for an address inside: %v", env, after[before:])
		}
	}
	operator.mu.Lock()
	defer operator.mu.Unlock()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("op:pw"))
	for i, head := range operator.heads {
		if got := head.Get("Proxy-Authorization"); got != want {
			t.Errorf("%s showed %q, want the operator's credential", operator.asked[i], got)
		}
	}
}

// THE OPERATOR'S PROXY IS READ AS THE HARNESS READ IT: a NO_PROXY parted by spaces
// sends a gateway round it, and one asked over TLS is verified by the authorities
// the entry hands its harness.
//
// Mutation: hand NO_PROXY on as it is written, read it for the address as the
// request writes that, or verify by the machine's alone.
func TestTheOperatorsProxyIsReadAsTheHarnessReadsIt(t *testing.T) {
	t.Parallel()
	gateway, operator := serve(t, nil), operatorsProxy(t)
	g := open(t, Config{Addresses: []string{gateway.address()}, Env: map[string]string{"HTTP_PROXY": operator.URL,
		"NO_PROXY": "other.example.com gateway.example.com"}})
	g.addresses = append(g.addresses, "gateway.example.com:80")
	g.connect = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return g.plain.DialContext(ctx, network, gateway.address())
	}
	for i, host := range []string{"gateway.example.com", "Gateway.example.com."} {
		if status, _ := get(t, through(t, g), http.MethodGet, "http://"+host+"/", nil); status != http.StatusOK ||
			len(gateway.hits()) != i+1 || len(operator.hits()) != 0 {
			t.Errorf("the gateway NO_PROXY names, as %s, answered %d, asked %v past the proxy and %v through it", host, status,
				gateway.hits(), operator.hits())
		}
	}

	secured := httptest.NewTLSServer(operator.Config.Handler)
	t.Cleanup(secured.Close)
	authority := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(authority, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: secured.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", ""} {
		g := open(t, Config{Env: map[string]string{"HTTPS_PROXY": secured.URL, "HTTP_PROXY": secured.URL, name: authority}})
		want, tunnelled := http.StatusOK, "through the operator's proxy"
		if name == "" {
			want, tunnelled = http.StatusBadGateway, ""
		}
		_, _, br := connect(t, g, "site.example.com:443", g.credential())
		if said, _ := io.ReadAll(br); string(said) != tunnelled {
			t.Errorf("a tunnel through a proxy of the authority in %q answered %q, want %q", name, said, tunnelled)
		}
		if status, _ := get(t, through(t, g), http.MethodGet, "http://site.example.com/", nil); status != want {
			t.Errorf("a request through a proxy of the authority in %q answered %d, want %d", name, status, want)
		}
	}
}

// WHICH PROXIES AN ADDRESS'S CALLS GO THROUGH IS KNOWN WITHOUT A CALL, for whoever keeps a run
// from them: each where it listens, on its scheme's own port where it names none and without
// its credential, and none for an address that goes round them.
//
// Mutation: hand on a proxy as it is written, and one without a port is no address to dial.
func TestTheProxiesOnTheWayAreKnown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env  map[string]string
		want []string
	}{
		"none":              {},
		"one for all":       {map[string]string{"HTTP_PROXY": "http://crew:hunter2@proxy.example.com:3128"}, []string{"proxy.example.com:3128"}},
		"one for each":      {map[string]string{"HTTP_PROXY": "http://plain.example.com", "HTTPS_PROXY": "https://tls.example.com"}, []string{"plain.example.com:80", "tls.example.com:443"}},
		"a socks proxy":     {map[string]string{"ALL_PROXY": "socks5://socks.example.com"}, []string{"socks.example.com:1080"}},
		"not for this host": {map[string]string{"HTTP_PROXY": "http://proxy.example.com:3128", "NO_PROXY": "models.example.com"}, nil},
	} {
		if got := Proxies(tc.env, "models.example.com:8443"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: calls go through %q, want %q", name, got, tc.want)
		}
	}
}

// A FILE OF AUTHORITIES IS A REGULAR ONE WITHIN ITS BOUND: a pipe or a device
// named by mistake adds none, as a missing file does, and never holds the call
// or fills the engine's memory.
//
// Mutation: read the file with os.ReadFile, and the pipe is waited on for ever.
func TestAFileOfAuthoritiesIsARegularOneWithinItsBound(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(nil)
	t.Cleanup(server.Close)
	authority := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	sized := func(size int) string {
		at := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(at, append(authority, strings.Repeat("\n", size-len(authority))...), 0o600); err != nil {
			t.Fatal(err)
		}
		return at
	}
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		file string
		adds bool
	}{
		"a pipe nobody writes":   {pipe, false},
		"a device without end":   {"/dev/zero", false},
		"a missing file":         {pipe + "-none", false},
		"a file at the bound":    {sized(maxCertificates), true},
		"a file past the bound":  {sized(maxCertificates + 1), false},
		"a file of its own size": {sized(len(authority)), true},
	} {
		if roots := rootsOf(map[string]string{"SSL_CERT_FILE": tc.file}); (roots != nil) != tc.adds {
			t.Errorf("%s adds authorities: %t, want %t", name, roots != nil, tc.adds)
		}
	}
}

// A DIAL ENDS WITH THE RUN, though the request it was for is gone and the host
// never answers; and a query is carried as it was written.
//
// Mutation: hand a transport its dial with no gate's end, and Close returns first.
func TestADialEndsWithTheRun(t *testing.T) {
	t.Parallel()
	gateway := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.RawQuery) })
	g := open(t, Config{Addresses: []string{gateway.address()}})
	c := through(t, g)
	if _, query := get(t, c, http.MethodGet, gateway.URL+"/q?a;b=%zz", nil); query != "a;b=%zz" {
		t.Errorf("the query was carried as %q", query)
	}
	dialling, ended := make(chan struct{}), make(chan struct{})
	g.public = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(dialling)
		<-ctx.Done()
		for range 1000 {
			runtime.Gosched() // the room a Close that does not wait needs to return first
		}
		close(ended)
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://silent.example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if res, err := c.Do(req); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-dialling
	cancel()
	<-gone
	g.Close()
	select {
	case <-ended:
	default:
		t.Error("the gate closed with a dial still open")
	}
}

// THE OPERATOR'S NO_PROXY SAYS WHAT GOES ROUND THEIR PROXY, NEVER ROUND THE GATE:
// one naming loopback, or everything, opens nothing, and the run is handed an
// empty one.
//
// Mutation: hand the run the operator's NO_PROXY, or skip the judgement of what
// it excepts, and a case goes red.
func TestTheOperatorsNoProxyOpensNothing(t *testing.T) {
	t.Parallel()
	inside, operator := serve(t, nil), operatorsProxy(t)
	for _, except := range []string{"localhost,127.0.0.1,::1", "localhost 127.0.0.1", "*", "127.0.0.0/8"} {
		env := map[string]string{"HTTPS_PROXY": operator.URL, "HTTP_PROXY": operator.URL, "NO_PROXY": except,
			"no_proxy": except, "all_proxy": operator.URL, "PATH": "/bin"}
		g := open(t, Config{Env: env})
		if status, _ := get(t, through(t, g), http.MethodGet, inside.URL, nil); status != http.StatusForbidden {
			t.Errorf("NO_PROXY=%s: loopback answered %d, want 403", except, status)
		}
		g.Point(env)
		for name, want := range map[string]string{"HTTP_PROXY": g.URL(), "http_proxy": g.URL(), "HTTPS_PROXY": g.URL(),
			"https_proxy": g.URL(), "NO_PROXY": "", "no_proxy": "", "PATH": "/bin"} {
			if got, set := env[name]; !set || got != want {
				t.Errorf("the run's %s = %q (set %t), want %q", name, got, set, want)
			}
		}
		if _, set := env["all_proxy"]; set {
			t.Error("the run is handed the operator's ALL_PROXY")
		}
	}
	if hits := slices.Concat(inside.hits(), operator.hits()); len(hits) > 0 {
		t.Errorf("asked %v", hits)
	}
}

// A HOST THAT DOES NOT ANSWER IS NO REFUSAL, so a model may try it again and a
// harness its gateway: a tunnel there is opened and closed, as the host itself
// would seem to, and a plain request is answered 502. The run's owner is told of
// the address once, with the reason.
//
// Mutation: answer the tunnel 502, or close it unanswered; tell of each try.
func TestAnUnreachableHostIsNotCalledRefused(t *testing.T) {
	t.Parallel()
	var told []string
	g := open(t, Config{Failed: func(address string, why error) { told = append(told, address+" "+why.Error()) },
		Refused: func(address string, _ error) { t.Errorf("%s was told as refused", address) }})
	g.public = func(context.Context, string, string) (net.Conn, error) { return nil, io.ErrUnexpectedEOF }
	for range 2 {
		if status, body := get(t, through(t, g), http.MethodGet, "http://site.example.com/x?secret=y", nil); status != http.StatusBadGateway ||
			strings.Contains(body, "refused") {
			t.Errorf("answered %d %q, want 502 with no refusal", status, body)
		}
		res, _, br := connect(t, g, "gateway.example.com:443", g.credential())
		if rest, err := io.ReadAll(br); res.StatusCode != http.StatusOK || len(rest) > 0 || err != nil {
			t.Errorf("a tunnel answered %d, then %q and %v, want 200 and its end", res.StatusCode, rest, err)
		}
	}
	want := []string{"site.example.com:80 unexpected EOF", "gateway.example.com:443 unexpected EOF"}
	if !slices.Equal(told, want) {
		t.Errorf("told %q, want %q", told, want)
	}
}

// THE OPERATOR'S PROXY ASKING FOR A SIGN-IN IS TOLD, on a plain request as on a
// tunnel: the harness is answered as that proxy answered it, or sees a server that
// is down, and neither says to whose log it belongs.
//
// Mutation: pass the plain answer on untold.
func TestTheOperatorsProxysRefusalIsTold(t *testing.T) {
	t.Parallel()
	operator := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "sign in first", http.StatusProxyAuthRequired)
	})
	var told []string
	g := open(t, Config{Env: map[string]string{"HTTP_PROXY": "http://" + operator.address()},
		Failed: func(address string, why error) { told = append(told, address+" "+why.Error()) }})
	for range 2 {
		if status, body := get(t, through(t, g), http.MethodGet, "http://site.example.com/x?secret=y", nil); status != http.StatusProxyAuthRequired ||
			body != "sign in first\n" {
			t.Errorf("a plain request answered %d %q, want the proxy's own answer", status, body)
		}
	}
	connect(t, g, "gateway.example.com:443", g.credential())
	const why = " webgate: the operator's proxy answered 407 Proxy Authentication Required"
	if want := []string{"site.example.com:80" + why, "gateway.example.com:443" + why}; !slices.Equal(told, want) {
		t.Errorf("told %q, want %q", told, want)
	}
}

// A HARNESS THAT HANGS UP SAYS NOTHING OF THE ADDRESS: told as its failure, it would
// keep the real one after it from the log, since each is told once.
//
// Mutation: tell whatever ended the request.
func TestAHarnessThatHangsUpFailsNoAddress(t *testing.T) {
	t.Parallel()
	told := make(chan string, 2)
	g := open(t, Config{Failed: func(address string, why error) { told <- address + " " + why.Error() }})
	dialled, ended := make(chan struct{}), make(chan struct{})
	g.public = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(dialled)
		<-ctx.Done()
		close(ended)
		return nil, ctx.Err()
	}
	c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", g.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(c, "CONNECT gateway.example.com:443 HTTP/1.1\r\nHost: gateway.example.com:443\r\nProxy-Authorization: Basic %s\r\n\r\n",
		base64.StdEncoding.EncodeToString([]byte(g.credential())))
	<-dialled
	_ = c.Close()
	<-ended
	g.running.Wait() // the request that hung up has been answered, and told of if it is
	g.public = func(context.Context, string, string) (net.Conn, error) { return nil, io.ErrUnexpectedEOF }
	connect(t, g, "gateway.example.com:443", g.credential())
	if got, want := <-told, "gateway.example.com:443 unexpected EOF"; got != want {
		t.Errorf("told %q, want %q", got, want)
	}
}

// NO ENTRY OPENS A METADATA ADDRESS BY NAMING IT, written out or behind a name: a
// fetch would be handed the machine's credentials.
//
// Mutation: dial what an entry names with a plain dialer.
func TestAnEntryOpensNoMetadataAddress(t *testing.T) {
	t.Parallel()
	for _, env := range []map[string]string{nil, {"HTTP_PROXY": "http://" + operatorsProxy(t).address()}} {
		g := open(t, Config{Env: env, Addresses: []string{"169.254.169.254:80", "169.254.170.23:80", "[fd00:ec2::254]:80",
			"metadata.google.internal:80", "alias.example.com:80"}})
		if env == nil {
			resolving(g, map[string]string{"alias.example.com": "169.254.169.254", "metadata.google.internal": "169.254.169.254"})
		}
		for _, host := range []string{"169.254.169.254", "169.254.170.23", "[fd00:ec2::254]", "metadata.google.internal", "alias.example.com"} {
			if host == "alias.example.com" && env != nil {
				continue // the operator's proxy resolves it
			}
			if status, body := get(t, through(t, g), http.MethodGet, "http://"+host+"/", nil); status != http.StatusForbidden {
				t.Errorf("%v: GET %s answered %d %q, want 403", env, host, status, body)
			}
		}
	}
}

// A HOST OF DOTS IS NONE: the operator's proxy is never asked for an empty one, and
// an entry that names one, as a placeholder does, opens its gate without it.
func TestAHostOfDotsIsNone(t *testing.T) {
	t.Parallel()
	operator := operatorsProxy(t)
	g := open(t, Config{Env: map[string]string{"HTTP_PROXY": "http://" + operator.address()}, Addresses: []string{"...:443"}})
	for _, host := range []string{".:443", "..:443", "...:443"} {
		if res, _, _ := connect(t, g, host, g.credential()); res.StatusCode != http.StatusBadRequest {
			t.Errorf("CONNECT %s answered %d, want 400", host, res.StatusCode)
		}
	}
	if status, _ := get(t, through(t, g), http.MethodGet, "http://./", nil); status != http.StatusBadGateway {
		t.Errorf("GET http://./ answered %d, want 502", status)
	}
	if hits := operator.hits(); len(hits) > 0 {
		t.Errorf("the operator's proxy was asked %v", hits)
	}
}
