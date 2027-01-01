package fleetlink_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// address is where every case's node is reached.
const address = "https://crewlet.example.com"

// greeting is what a broker says first, to whoever connects.
const greeting = "INFO {}\r\n"

// identity is node's, with the key given.
func identity(t *testing.T, node, key string) *nodetls.Identity {
	t.Helper()
	return identityOf(t, node, runtoken.OneKey("k1", key))
}

// identityOf is node's, with the keys given.
func identityOf(t *testing.T, node string, keys runtoken.Material) *nodetls.Identity {
	t.Helper()
	id, err := nodetls.New(keys, node)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// serve has h answer at [address], over connections that a synctest bubble can wait on, and gives the client
// that reaches it.
func serve(t *testing.T, h http.Handler) *http.Client {
	t.Helper()
	l := httpxtest.NewMemory()
	srv := &http.Server{Handler: h}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(l)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-served
	})
	return &http.Client{Transport: &http.Transport{DialContext: l.Dial, DialTLSContext: l.Dial}}
}

// onAPI is s where a node's API has it.
func onAPI(s *fleetlink.Server) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.Take(w, r, r.RemoteAddr) })
}

// node is a node that takes links, and the broker's end of each one it took.
type node struct {
	client *http.Client
	broker chan net.Conn
	asked  atomic.Int64
}

// aNode is one with the company's key, whose broker greets.
func aNode(t *testing.T) *node {
	t.Helper()
	n := &node{broker: make(chan net.Conn, 1)}
	n.client = serve(t, onAPI(fleetlink.NewServer(identity(t, "node-0", "ours"), func(context.Context) (net.Conn, error) {
		n.asked.Add(1)
		near, far := net.Pipe()
		go func() {
			if _, err := io.WriteString(far, greeting); err == nil {
				n.broker <- far
			}
		}()
		return near, nil
	})))
	return n
}

// dial opens a link to n as the server that proves itself as: what it gives is the link, and the connection under
// its TLS.
func (n *node) dial(t *testing.T, as *nodetls.Identity) (l net.Conn, raw *counting, err error) {
	t.Helper()
	l, err = fleetlink.Dialer{Client: n.client, Identity: as}.Dial(t.Context(), address, func(c net.Conn) net.Conn {
		raw = &counting{Conn: c}
		return raw
	})
	if err == nil {
		t.Cleanup(func() { _ = l.Close() })
	}
	return l, raw, err
}

// counting is a connection that counts what is written to it.
type counting struct {
	net.Conn
	written atomic.Uint64
}

func (c *counting) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.written.Add(uint64(n))
	return n, err
}

// taken is how many bytes the far end says that it has taken, and how many were written.
func (c *counting) taken(t *testing.T) (taken, written uint64) {
	t.Helper()
	far, ok := c.Conn.(interface{ Taken() uint64 })
	if !ok {
		t.Fatalf("a %T doesn't say what the far end has taken", c.Conn)
	}
	return far.Taken(), c.written.Load()
}

// uncounted leaves the connection under a link as it is.
func uncounted(c net.Conn) net.Conn { return c }

// noise is a few hundred KiB, more than any buffer on the way holds.
func noise(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, 300<<10)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestALinkCarriesWhatTheBrokerAndTheServerSay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := aNode(t)
		server, _, err := n.dial(t, identity(t, "agents-1", "ours"))
		if err != nil {
			t.Fatalf("a server with the company's keys: %v", err)
		}
		broker := <-n.broker
		first := make([]byte, len(greeting))
		if _, err := io.ReadFull(server, first); err != nil || string(first) != greeting {
			t.Fatalf("the server first read %q, %v; want the broker's greeting", first, err)
		}
		for name, way := range map[string]struct{ to, from net.Conn }{
			"to the broker": {server, broker}, "to the server": {broker, server},
		} {
			said := noise(t)
			go func() { _, _ = way.to.Write(said) }()
			heard := make([]byte, len(said))
			if _, err := io.ReadFull(way.from, heard); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !bytes.Equal(heard, said) {
				t.Errorf("%s: what was heard isn't what was said", name)
			}
		}
		// EITHER END'S CLOSE ENDS THE OTHER, or a server would trust a link whose broker is gone.
		_ = broker.Close()
		if _, err := server.Read(make([]byte, 1)); err == nil {
			t.Error("the server still reads after the broker has closed its end")
		}
	})
}

func TestAServerWithOtherKeysNeverReachesTheBroker(t *testing.T) {
	for name, keys := range map[string]runtoken.Material{
		"none of the node's": runtoken.OneKey("k1", "a stranger's"),
		// It takes the node for the company's, and hears from it alone that it isn't taken itself.
		"a newer one that the node has not": {ActiveID: "k2", Keys: []runtoken.KeyMaterial{
			{ID: "k1", Material: "ours"}, {ID: "k2", Material: "newer"}}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := aNode(t)
				if _, _, err := n.dial(t, identityOf(t, "agents-1", keys)); !errors.Is(err, fleetlink.ErrOtherKeys) {
					t.Errorf("the server was told %v, want %v", err, fleetlink.ErrOtherKeys)
				}
				if asked := n.asked.Load(); asked != 0 {
					t.Errorf("the broker was asked for %d connections, want none", asked)
				}
			})
		})
	}
}

// A server takes nobody for the company's either, whatever answers at the address. This one proves itself and
// has other keys, and takes any certificate that it is shown.
func TestAServerTalksToNoBrokerOfAnotherCompany(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		theirs := identity(t, "node-0", "a stranger's")
		client := serve(t, onAPI(fleetlink.NewServer(theirs, func(context.Context) (net.Conn, error) {
			t.Error("the other company's broker was asked for a connection")
			return nil, net.ErrClosed
		})))
		_, err := fleetlink.Dialer{Client: client, Identity: identity(t, "agents-1", "ours")}.
			Dial(t.Context(), address, uncounted)
		if !errors.Is(err, fleetlink.ErrOtherKeys) {
			t.Errorf("a server that reached another company's node was told %v, want %v", err, fleetlink.ErrOtherKeys)
		}
	})
}

// silent opens a WebSocket to n and says nothing on it.
func (n *node) silent(t *testing.T) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.Dial(t.Context(), address+fleetlink.Path, &websocket.DialOptions{HTTPClient: n.client})
	if err != nil {
		t.Fatalf("a caller that says nothing: %v", err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return ws
}

func TestACallerThatProvesNothingIsLetGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := aNode(t)
		ws := n.silent(t)
		began := time.Now()
		if _, said, err := ws.Read(t.Context()); err == nil {
			t.Errorf("a caller that proved nothing was told %q", said)
		}
		if held := time.Since(began); held > 10*time.Second {
			t.Errorf("it was held for %v", held)
		}
		if asked := n.asked.Load(); asked != 0 {
			t.Errorf("the broker was asked for %d connections, want none", asked)
		}
	})
}

func TestCallersThatProveNothingKeepNoServerOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const callers = 80
		n := aNode(t)
		began := time.Now()
		var held atomic.Int64
		come := func() {
			for range callers {
				ws := n.silent(t)
				held.Add(1)
				go func() {
					_, _, _ = ws.Read(t.Context())
					held.Add(-1)
				}()
			}
		}
		come()
		server, _, err := n.dial(t, identity(t, "agents-1", "ours"))
		if err != nil {
			t.Fatalf("a server of the company beside %d callers that prove nothing: %v", callers, err)
		}
		if waited := time.Since(began); waited > 0 {
			t.Errorf("it waited %v for its turn", waited)
		}
		come()
		synctest.Wait()
		if held := held.Load(); held != 64 {
			t.Errorf("%d of them are held, want 64", held)
		}
		// THE SERVER'S PLACE AMONG THEM is given up once it has proven itself, or those that come next would end its link.
		go func() { _, _ = io.WriteString(server, greeting) }()
		if _, err := io.ReadFull(<-n.broker, make([]byte, len(greeting))); err != nil {
			t.Errorf("the server's link, once as many have come again: %v", err)
		}
	})
}

// A proxy acknowledges what it only holds, so the count has to come from the far end, and has to stand still
// while the broker there takes nothing.
func TestTheFarEndSaysWhatItsBrokerHasTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := aNode(t)
		server, raw, err := n.dial(t, identity(t, "agents-1", "ours"))
		if err != nil {
			t.Fatal(err)
		}
		// The counts come among what the far end sends, so whoever reads that hears them.
		go func() { _, _ = io.Copy(io.Discard, server) }()
		broker := <-n.broker
		said := noise(t)
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			_, _ = server.Write(said)
		}()
		time.Sleep(time.Minute)
		synctest.Wait()
		if taken, written := raw.taken(t); taken >= written {
			t.Fatalf("the far end says that it has taken %d bytes of %d, and its broker has read none", taken, written)
		}
		if _, err := io.ReadFull(broker, make([]byte, len(said))); err != nil {
			t.Fatal(err)
		}
		<-sent
		time.Sleep(time.Second)
		synctest.Wait()
		if taken, written := raw.taken(t); taken != written {
			t.Errorf("a second after the broker has read all of it, the far end says %d bytes of %d", taken, written)
		}
	})
}

// Neither waits for the other to read a goodbye.
func TestEitherEndClosesALinkThatTheOtherDoesNotRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := aNode(t)
		server, _, err := n.dial(t, identity(t, "agents-1", "ours"))
		if err != nil {
			t.Fatal(err)
		}
		broker := <-n.broker
		// Nobody reads at the broker's end, nor at the server's.
		for _, stuck := range []net.Conn{server, broker} {
			go func() { _, _ = stuck.Write(noise(t)) }()
		}
		synctest.Wait()
		began := time.Now()
		_ = server.Close()
		if _, err := io.Copy(io.Discard, broker); err != nil {
			t.Errorf("the broker's end: %v", err)
		}
		if took := time.Since(began); took > 0 {
			t.Errorf("closing it took %v", took)
		}
	})
}

// taking answers with a WebSocket, and does with it what then says.
func taking(t *testing.T, o *websocket.AcceptOptions, then func(context.Context, *websocket.Conn)) *http.Client {
	t.Helper()
	return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, o)
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		then(context.WithoutCancel(r.Context()), ws)
	}))
}

// nginx and the large load balancers give a connection up after a minute without a byte.
func TestALinkIsNeverIdleForAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pings := make(chan time.Time, 16)
		client := taking(t, &websocket.AcceptOptions{OnPingReceived: func(context.Context, []byte) bool {
			pings <- time.Now()
			return true
		}}, func(ctx context.Context, ws *websocket.Conn) { _, _, _ = ws.Read(ctx) })
		last := time.Now()
		raw, err := fleetlink.Dialer{Client: client}.Open(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = raw.Close() }()
		go func() { _, _ = io.Copy(io.Discard, raw) }()
		for range 4 {
			at := <-pings
			if silent := at.Sub(last); silent >= time.Minute {
				t.Fatalf("the link was silent for %v", silent)
			}
			last = at
		}
	})
}

// How much a message holds is the far end's to choose, and a later build's may be more than this one's.
func TestAMessageOfAnyLengthIsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		said := noise(t)
		raw, err := fleetlink.Dialer{Client: taking(t, nil, func(ctx context.Context, ws *websocket.Conn) {
			_ = ws.Write(ctx, websocket.MessageBinary, said)
			_, _, _ = ws.Read(ctx)
		})}.Open(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = raw.Close() }()
		heard := make([]byte, len(said))
		if _, err := io.ReadFull(raw, heard); err != nil || !bytes.Equal(heard, said) {
			t.Errorf("a message of %d bytes was read with %v, whole: %v", len(said), err, bytes.Equal(heard, said))
		}
	})
}

func TestACountThatIsNoneEndsTheLink(t *testing.T) {
	for _, said := range []string{"", "many", "-1", "18446744073709551616", "000000000000000000000000000007"} {
		t.Run("said "+said, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				raw, err := fleetlink.Dialer{Client: taking(t, nil, func(ctx context.Context, ws *websocket.Conn) {
					_ = ws.Write(ctx, websocket.MessageText, []byte(said))
					_, _, _ = ws.Read(ctx)
				})}.Open(t.Context(), address)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = raw.Close() }()
				if _, err := raw.Read(make([]byte, 1)); err == nil {
					t.Errorf("a count of %q was taken for one", said)
				}
				if taken := raw.(interface{ Taken() uint64 }).Taken(); taken != 0 {
					t.Errorf("a count of %q reads as %d", said, taken)
				}
			})
		})
	}
}

func TestADialThatOpensNoLinkSaysWhy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for name, c := range map[string]struct {
			answer http.HandlerFunc
			says   string
		}{
			"something else answers there": {
				func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "<html>", http.StatusNotFound) },
				"404 Not Found, and not as a Crewlet server does",
			},
			"the node refuses": {
				func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":"starting","message":"This node is still starting."}`)
				},
				"503 Service Unavailable: This node is still starting.",
			},
			"the address sends on to another": {
				func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, "https://moved.example.com"+r.URL.Path, http.StatusMovedPermanently)
				},
				"it sends whoever asks on to https://moved.example.com: name that address",
			},
			"the node says nothing once it is open": {
				func(w http.ResponseWriter, r *http.Request) {
					if ws, err := websocket.Accept(w, r, nil); err == nil {
						_, _, _ = ws.Read(context.WithoutCancel(r.Context()))
						_, _, _ = ws.Read(context.WithoutCancel(r.Context()))
					}
				},
				"the node there has not taken the link within",
			},
			"the node has proven itself and its broker says nothing": {
				onAPI(fleetlink.NewServer(identity(t, "node-0", "ours"), func(context.Context) (net.Conn, error) {
					silent, _ := net.Pipe()
					return silent, nil
				})).ServeHTTP,
				"the node there has not taken the link within",
			},
			"the node closes what it has opened": {
				func(w http.ResponseWriter, r *http.Request) {
					if ws, err := websocket.Accept(w, r, nil); err == nil {
						_ = ws.CloseNow()
					}
				},
				"the node there closed the link before its broker said anything",
			},
		} {
			began := time.Now()
			_, err := fleetlink.Dialer{Client: serve(t, c.answer), Identity: identity(t, "agents-1", "ours")}.
				Dial(t.Context(), address, uncounted)
			if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), address) {
				t.Errorf("%s: %v; want it to name %s and to say %q", name, err, address, c.says)
			}
			if took := time.Since(began); took > fleetlink.DialTerm {
				t.Errorf("%s: it took %v, want at most %v", name, took, fleetlink.DialTerm)
			}
		}
	})
}

// A browser sends a page's WebSocket with whatever the person is signed in with, and names the page's origin.
func TestAPageOfAnotherOriginOpensNoLink(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(onAPI(fleetlink.NewServer(identity(t, "node-0", "ours"), func(context.Context) (net.Conn, error) {
		t.Error("the broker was asked for a connection")
		return nil, net.ErrClosed
	})))
	defer srv.Close()
	_, answer, err := websocket.Dial(t.Context(), srv.URL+fleetlink.Path, &websocket.DialOptions{
		HTTPClient: srv.Client(), HTTPHeader: http.Header{"Origin": {"https://elsewhere.example.com"}},
	})
	if err == nil || answer == nil || answer.StatusCode != http.StatusForbidden {
		t.Errorf("a page of another origin was answered %v, %v; want 403", answer, err)
	}
}

// [fleetlink.Client] is what a running node dials with. The company's keys prove the node that answers, and the
// address's own certificate is looked at all the same, as anybody's who opens the dashboard there: a request to
// whoever holds the address is a request to a stranger.
func TestANodeDialsNoAddressWhoseCertificateItDoesNotTrust(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ws, err := websocket.Accept(w, r, nil); err == nil {
			_ = ws.CloseNow()
		}
	}))
	srv.EnableHTTP2 = true // as a proxy in front of a node does; an upgrade is asked for in HTTP/1.1 even so
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()

	var unknown x509.UnknownAuthorityError
	if raw, err := (fleetlink.Dialer{Client: fleetlink.Client()}).Open(t.Context(), srv.URL); err == nil {
		_ = raw.Close()
		t.Error("an address with a certificate of nobody's was dialled")
	} else if !errors.As(err, &unknown) {
		t.Errorf("an address with a certificate of nobody's: %v, want it to say so", err)
	}

	client := fleetlink.Client()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("the client's transport is a %T", client.Transport)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	raw, err := fleetlink.Dialer{Client: client}.Open(t.Context(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if said := raw.RemoteAddr().String(); said != srv.URL {
		t.Errorf("the link names its far end %q, want %q", said, srv.URL)
	}
	_ = raw.Close()
}
