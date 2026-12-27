package webgate

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// notLookedUp fails the test for each address that g asks a resolver about.
func notLookedUp(t *testing.T, g *Gate) {
	t.Helper()
	g.public = func(_ context.Context, _, address string) (net.Conn, error) {
		t.Errorf("%s was dialled", address)
		return nil, errors.New("not dialled")
	}
}

// A CLOSED RUN REACHES WHAT ITS ENTRY NAMES AND NOTHING ELSE, which it is told in
// words that a model can go by: no page of the internet, no other port, no machine's
// metadata whatever header is shown. Nobody hears what it asked for, the operator's
// proxy neither.
//
// Mutation: judge after the proxy is asked, or let asksMetadata answer a closed run.
func TestAClosedRunReachesItsEntryAlone(t *testing.T) {
	t.Parallel()
	gateway, other, metadata, operator := serve(t, nil), serve(t, nil), serve(t, nil), operatorsProxy(t)
	_, port, _ := net.SplitHostPort(gateway.address())
	_, otherPort, _ := net.SplitHostPort(other.address())
	proxied := map[string]string{"HTTP_PROXY": "http://" + operator.address(), "HTTPS_PROXY": "http://" + operator.address(),
		"NO_PROXY": "gateway.example.com"}
	for _, env := range []map[string]string{nil, proxied} {
		var told []string
		g := open(t, Config{
			Closed: true, Env: env, Addresses: []string{"gateway.example.com:" + port, "169.254.169.254:80"},
			Hosts: []string{"api.example.com"}, Metadata: []Header{{"Metadata-Flavor", "Google"}},
			Refused: func(address string, _ error) { told = append(told, address) },
			Failed:  func(address string, why error) { t.Errorf("%s was told as failed: %v", address, why) },
		})
		resolving(g, map[string]string{"gateway.example.com": "127.0.0.1"})
		notLookedUp(t, g)
		g.metadataAt = metadata.address()
		c := through(t, g)
		if status, body := get(t, c, http.MethodGet, "http://gateway.example.com:"+port+"/v1", nil); status != http.StatusOK || body != "served" {
			t.Errorf("%v: its entry's gateway answered %d %q", env, status, body)
		}
		refused := []string{"public.example.com:443", "public.example.com:80", "api.example.com:80", "gateway.example.com:" + otherPort,
			"127.0.0.1:" + port, "metadata.google.internal:80", "169.254.169.254:80"}
		for _, address := range refused {
			status, body := get(t, c, http.MethodGet, "http://"+address+"/", http.Header{"Metadata-Flavor": {"Google"}})
			if status != http.StatusForbidden || body != ClosedRefusal {
				t.Errorf("%v: GET %s answered %d %q", env, address, status, body)
			}
			if res, _, _ := connect(t, g, address, g.credential()); res.StatusCode != http.StatusForbidden || !strings.Contains(res.Status, ClosedRefusal) {
				t.Errorf("%v: CONNECT %s answered %q", env, address, res.Status)
			}
		}
		slices.Sort(told)
		slices.Sort(refused)
		if !slices.Equal(told, refused) {
			t.Errorf("%v: told of %q, want each of %q once", env, told, refused)
		}
	}
	if hits := slices.Concat(other.hits(), metadata.hits(), operator.hits()); len(hits) > 0 {
		t.Errorf("somebody else was asked %q", hits)
	}
}

// hiding is how a client asks a service for a host behind the name of outer, which
// is all that its greeting shows.
func hiding(t *testing.T, outer string) []byte {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sized := func(to, of []byte) []byte { return append(binary.BigEndian.AppendUint16(to, uint16(len(of))), of...) }
	config := binary.BigEndian.AppendUint16([]byte{1}, 0x0020) // its id, and DHKEM(X25519, HKDF-SHA256)
	config = sized(config, key.PublicKey().Bytes())
	config = sized(config, []byte{0, 1, 0, 1}) // HKDF-SHA256 with AES-128-GCM
	config = append(config, 32, byte(len(outer)))
	config = sized(append(config, outer...), nil)
	return sized(nil, sized(binary.BigEndian.AppendUint16(nil, extensionECH), config))
}

// A TUNNEL CARRIES WHAT IS FOR THE HOST IT WAS OPENED TO. Behind the address of a
// large service stands everybody else its provider serves, whom a greeting reaches
// by another name, by none, or by one that it hides.
//
// Mutation: take the greeting's word for nothing, or let a hidden name by.
func TestAClosedRunsTunnelIsForItsOwnHost(t *testing.T) {
	t.Parallel()
	var (
		mu    sync.Mutex
		asked []string
	)
	front := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "served") }))
	front.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, h.ServerName)
		return nil, nil //nolint:nilnil // the server's own
	}}
	front.StartTLS()
	t.Cleanup(front.Close)
	plain := serve(t, nil)
	_, port, _ := net.SplitHostPort(front.Listener.Addr().String())
	_, plainPort, _ := net.SplitHostPort(plain.address())
	own, plainOwn := "gateway.example.com:"+port, "gateway.example.com:"+plainPort
	for name, one := range map[string]struct {
		to    string
		hello *tls.Config // nil for no TLS
		want  bool
	}{
		"its own host":               {own, &tls.Config{ServerName: "gateway.example.com"}, true},
		"its own, spelled alike":     {own, &tls.Config{ServerName: "GATEWAY.example.com"}, true},
		"an address, which has none": {"127.0.0.1:" + port, &tls.Config{}, true},
		"another tenant":             {own, &tls.Config{ServerName: "evil.example.com"}, false},
		"no host at all":             {own, &tls.Config{}, false},
		"a hidden tenant": {own, &tls.Config{ServerName: "evil.example.com", MinVersion: tls.VersionTLS13,
			EncryptedClientHelloConfigList: hiding(t, "gateway.example.com")}, false},
		"a gateway without TLS": {plainOwn, nil, true},
		"a service without it":  {"api.example.com:443", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			refused := ""
			ended := make(chan struct{})
			g := open(t, Config{Closed: true, Addresses: []string{own, plainOwn, "127.0.0.1:" + port}, Hosts: []string{"api.example.com"},
				Refused: func(address string, why error) {
					refused = fmt.Sprint(address, ": ", why)
					close(ended)
				}})
			resolving(g, map[string]string{"gateway.example.com": "127.0.0.1"})
			service := g.connect
			g.connect = func(ctx context.Context, network, address string) (net.Conn, error) {
				if address == "api.example.com:443" {
					address = plain.address()
				}
				return service(ctx, network, address)
			}
			before := len(plain.hits())
			res, c, br := connect(t, g, one.to, g.credential())
			if res.StatusCode != http.StatusOK {
				t.Fatalf("its tunnel answered %d", res.StatusCode)
			}
			// One that is held back for good must fail, not hang.
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			var said error
			if one.hello == nil {
				_, _ = fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: evil.example.com\r\nConnection: close\r\n\r\n")
				_, said = br.Peek(1)
			} else {
				one.hello.InsecureSkipVerify = true
				said = tls.Client(c, one.hello).HandshakeContext(t.Context())
			}
			if (said == nil) != one.want {
				t.Errorf("it ended with %v, want it carried: %v", said, one.want)
			}
			if one.want {
				return
			}
			<-ended
			if !strings.HasPrefix(refused, one.to+": ") {
				t.Errorf("its owner was told %q", refused)
			}
			if after := len(plain.hits()); after != before {
				t.Error("what was refused was carried")
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(asked, "evil.example.com") || len(asked) != 3 {
		t.Errorf("the service was asked for %q", asked)
	}
}

// ITS OWNER IS TOLD OF A FEW: a command may ask for any number of addresses, and
// each would be a line of the engine's log and a place in its memory.
func TestAClosedRunsOwnerIsToldOfAFewAddresses(t *testing.T) {
	t.Parallel()
	told := 0
	g := open(t, Config{Closed: true, Refused: func(string, error) { told++ }})
	c := through(t, g)
	for i := range maxTold + 10 {
		_, _ = get(t, c, http.MethodGet, fmt.Sprintf("http://host-%d.example.com/", i), nil)
	}
	if told != maxTold {
		t.Errorf("told of %d addresses, want %d", told, maxTold)
	}
}
