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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/crewlet/crewlet/internal/api/httpjson"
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
func onAPI(s *fleetlink.Server) http.HandlerFunc {
	return asANode(func(w http.ResponseWriter, r *http.Request) { s.Take(w, r, r.RemoteAddr) })
}

// asANode has h answer as everything on a node's API does, with the mark that no proxy's answer has.
func asANode(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
		h(w, r)
	}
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
	return aNodeWith(t, runtoken.OneKey("k1", "ours"))
}

// aNodeWith is one with the keys given.
func aNodeWith(t *testing.T, keys runtoken.Material) *node {
	t.Helper()
	n := &node{broker: make(chan net.Conn, 1)}
	n.client = serve(t, onAPI(fleetlink.NewServer(identityOf(t, "node-0", keys), func(context.Context) (net.Conn, error) {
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
	ours := runtoken.OneKey("k1", "ours")
	newer := runtoken.Material{ActiveID: "k2", Keys: []runtoken.KeyMaterial{
		{ID: "k1", Material: "ours"}, {ID: "k2", Material: "newer"}}}
	for name, c := range map[string]struct{ node, server runtoken.Material }{
		"none of the node's":                {ours, runtoken.OneKey("k1", "a stranger's")},
		"a newer one that the node has not": {ours, newer},
		// The node takes its pass, and shows it a certificate of a key that it hasn't.
		"none but the one that the node no longer shows": {newer, ours},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := aNodeWith(t, c.node)
				if _, _, err := n.dial(t, identityOf(t, "agents-1", c.server)); !errors.Is(err, fleetlink.ErrOtherKeys) {
					t.Errorf("the server was told %v, want %v", err, fleetlink.ErrOtherKeys)
				}
				if asked := n.asked.Load(); asked != 0 {
					t.Errorf("the broker was asked for %d connections, want none", asked)
				}
			})
		})
	}
}

// A server takes nobody for the company's either, whatever answers at the address. This one takes any pass and any
// certificate, and proves itself with a key that has the name of the company's.
func TestAServerTalksToNoBrokerOfAnotherCompany(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		theirs := identity(t, "node-0", "a stranger's").Server(fleetlink.Protocol)
		theirs.ClientAuth = tls.RequireAnyClientCert
		client := serve(t, asANode(func(w http.ResponseWriter, r *http.Request) {
			raw, err := fleetlink.Accepted(w, r)
			if err != nil {
				return
			}
			defer func() { _ = raw.Close() }()
			if _, err := io.WriteString(tls.Server(raw, theirs), greeting); err == nil {
				t.Error("the server took another company's node for its own")
			}
		}))
		_, err := fleetlink.Dialer{Client: client, Identity: identity(t, "agents-1", "ours")}.
			Dial(t.Context(), address, uncounted)
		if !errors.Is(err, fleetlink.ErrOtherKeys) {
			t.Errorf("a server that reached another company's node was told %v, want %v", err, fleetlink.ErrOtherKeys)
		}
	})
}

// ask asks n for a WebSocket, showing this as its pass, and does nothing with one that it is given.
func (n *node) ask(t *testing.T, pass string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ws, answer, err := websocket.Dial(t.Context(), address+fleetlink.Path, &websocket.DialOptions{
		HTTPClient: n.client, HTTPHeader: http.Header{fleetlink.PassHeader: {pass}}})
	if err == nil {
		t.Cleanup(func() { _ = ws.CloseNow() })
	}
	return ws, answer, err
}

// Anybody reaches the address, as often as they like, and a server of the company that comes back after a restart has to
// find the node free to take it. So a stranger is given nothing that a server could miss.
func TestAStrangerIsTurnedAwayByTheirRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := aNode(t)
		for name, pass := range map[string]string{
			"no pass": "", "one of other keys": identity(t, "agents-1", "a stranger's").Pass(), "one made up": "let me in",
		} {
			_, answer, err := n.ask(t, pass)
			if err == nil || answer == nil || answer.StatusCode != http.StatusUnauthorized {
				t.Errorf("whoever shows %s is answered %v, %v; want %d", name, answer, err, http.StatusUnauthorized)
			}
		}
		if asked := n.asked.Load(); asked != 0 {
			t.Errorf("the broker was asked for %d connections, want none", asked)
		}
	})
}

// A pass can be read on its way, and shown by whoever read it.
func TestACallerThatProvesNothingIsLetGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := aNode(t)
		ws, _, err := n.ask(t, identity(t, "agents-1", "ours").Pass())
		if err != nil {
			t.Fatal(err)
		}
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
func taking(t *testing.T, then func(context.Context, *websocket.Conn)) *http.Client {
	t.Helper()
	return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		then(context.WithoutCancel(r.Context()), ws)
	}))
}

// quiet is a connection that notes how long nothing crossed it, each way.
type quiet struct {
	net.Conn
	clock         func() time.Duration // since any one instant
	mu            sync.Mutex
	last, longest [2]time.Duration // to the node, from it
}

func (q *quiet) Write(p []byte) (int, error) {
	n, err := q.Conn.Write(p)
	q.crossed(0, n)
	return n, err
}

func (q *quiet) Read(p []byte) (int, error) {
	n, err := q.Conn.Read(p)
	q.crossed(1, n)
	return n, err
}

// crossed notes n bytes that way.
func (q *quiet) crossed(way, n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if now := q.clock(); n > 0 {
		q.longest[way], q.last[way] = max(q.longest[way], now-q.last[way]), now
	}
}

// afresh forgets what it noted before now.
func (q *quiet) afresh() {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock()
	q.last, q.longest = [2]time.Duration{now, now}, [2]time.Duration{}
}

// silences is the longest that nothing crossed it each way, until now.
func (q *quiet) silences() [2]time.Duration {
	for way := range q.longest {
		q.crossed(way, 1)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.longest
}

// nginx and the large load balancers give a connection up after a minute without a byte from one of its ends.
func TestALinkIsNeverIdleForAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, began := aNode(t), time.Now()
		wire := &quiet{clock: func() time.Duration { return time.Since(began) }}
		transport, ok := n.client.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("the client's transport is a %T", n.client.Transport)
		}
		dial := transport.DialTLSContext
		transport.DialTLSContext = func(ctx context.Context, network, to string) (c net.Conn, err error) {
			wire.Conn, err = dial(ctx, network, to)
			return wire, err
		}
		server, _, err := n.dial(t, identity(t, "agents-1", "ours"))
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.Copy(io.Discard, server) }()
		broker := <-n.broker
		// WHATEVER WENT BEFORE: here something that the broker took its time with.
		go func() { _, _ = server.Write(noise(t)) }()
		time.Sleep(time.Minute)
		go func() { _, _ = io.Copy(io.Discard, broker) }()
		time.Sleep(time.Second)
		wire.afresh()
		time.Sleep(10 * time.Minute)
		for way, silent := range wire.silences() {
			if silent >= time.Minute {
				t.Errorf("nothing came from %s for %v", []string{"the server", "the node"}[way], silent)
			}
		}
	})
}

// A SLOW LINE IS NO DEAD ONE. What waits to cross holds up whatever else an end has to say, for as long as it takes, and
// the link stands.
func TestWhatTakesMinutesToCrossArrives(t *testing.T) {
	for name, way := range map[string]func(server, broker net.Conn) (from, to net.Conn){
		"to the server": func(server, broker net.Conn) (from, to net.Conn) { return broker, server },
		"to the broker": func(server, broker net.Conn) (from, to net.Conn) { return server, broker },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := aNode(t)
				server, _, err := n.dial(t, identity(t, "agents-1", "ours"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.ReadFull(server, make([]byte, len(greeting))); err != nil {
					t.Fatal(err)
				}
				from, to := way(server, <-n.broker)
				said := noise(t)
				go func() { _, _ = from.Write(said) }()
				time.Sleep(3 * time.Minute)
				heard := make([]byte, len(said))
				if _, err := io.ReadFull(to, heard); err != nil || !bytes.Equal(heard, said) {
					t.Errorf("after three minutes in which nothing of it was taken: %v, whole: %v", err,
						bytes.Equal(heard, said))
				}
			})
		})
	}
}

// WHOEVER WAITS TO WRITE READS NOTHING, so a link whose far end is gone without a word, in the middle of something big,
// has to end by itself: nobody hears the broker, or the leaf's server, close what stands behind it.
func TestALinkWhoseFarEndTakesNothingEnds(t *testing.T) {
	for name, way := range map[string]func(server, broker net.Conn) (from net.Conn){
		"the server": func(_, broker net.Conn) net.Conn { return broker },
		"the broker": func(server, _ net.Conn) net.Conn { return server },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := aNode(t)
				server, _, err := n.dial(t, identity(t, "agents-1", "ours"))
				if err != nil {
					t.Fatal(err)
				}
				broker := <-n.broker
				defer func() { _ = broker.Close() }()
				began := time.Now()
				if _, err := way(server, broker).Write(noise(t)); err == nil {
					t.Fatal("all of it was taken")
				}
				if took := time.Since(began); took < 4*time.Minute || took > 5*time.Minute {
					t.Errorf("it was given up after %v, want about four minutes", took)
				}
			})
		})
	}
}

// How much a message holds is the far end's to choose, and a later build's may be more than this one's.
func TestAMessageOfAnyLengthIsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		said := noise(t)
		raw, err := fleetlink.Dialer{Identity: identity(t, "agents-1", "ours"), Client: taking(t, func(ctx context.Context, ws *websocket.Conn) {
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
				raw, err := fleetlink.Dialer{Identity: identity(t, "agents-1", "ours"), Client: taking(t, func(ctx context.Context, ws *websocket.Conn) {
					_ = ws.Write(ctx, websocket.MessageText, []byte(said))
					_, _, _ = ws.Read(ctx)
				})}.Open(t.Context(), address)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = raw.Close() }()
				if _, err := raw.Read(make([]byte, 1)); !errors.Is(err, strconv.ErrSyntax) && !errors.Is(err, strconv.ErrRange) {
					t.Errorf("after a count of %q the link ended with %v, want it to end for that", said, err)
				}
				if taken := raw.(interface{ Taken() uint64 }).Taken(); taken != 0 {
					t.Errorf("a count of %q reads as %d", said, taken)
				}
			})
		})
	}
}

// WHAT WENT WRONG IS SAID AS WHOEVER READS IT CAN ACT ON IT. Most of what answers in a node's place is a proxy, which says
// nothing of the keys, and a restart behind one is no wrong address.
func TestADialThatOpensNoLinkSaysWhy(t *testing.T) {
	// behind is a node's answer to a request that lost what each hop has to pass on.
	behind := func(t *testing.T) http.HandlerFunc {
		node := onAPI(fleetlink.NewServer(identity(t, "node-0", "ours"), func(context.Context) (net.Conn, error) {
			t.Error("the broker was asked for a connection")
			return nil, net.ErrClosed
		}))
		return func(w http.ResponseWriter, r *http.Request) {
			r.Header.Del("Upgrade")
			r.Header.Set("Connection", "close")
			node(w, r)
		}
	}
	sends := func(to string, status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, status) }
	}
	says := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "<html>", status) }
	}
	// opens is a node that has opened the WebSocket, and then does that.
	opens := func(then func(net.Conn)) http.HandlerFunc {
		return asANode(func(w http.ResponseWriter, r *http.Request) {
			if raw, err := fleetlink.Accepted(w, r); err == nil {
				defer func() { _ = raw.Close() }()
				then(raw)
			}
		})
	}
	const signIn = "have it let /fleet/link through without one"
	synctest.Test(t, func(t *testing.T) {
		for name, c := range map[string]struct {
			answer http.HandlerFunc
			says   string
		}{
			"something else answers there": {says(http.StatusNotFound), "404 Not Found, and not as a Crewlet server does"},
			"the node refuses": {
				asANode(func(w http.ResponseWriter, _ *http.Request) {
					httpjson.Fail(w, http.StatusServiceUnavailable, httpjson.CodeStarting)
				}),
				"503 Service Unavailable: " + httpjson.CodeStarting.Message(),
			},
			"a node that serves no such thing": {
				asANode(says(http.StatusNotFound)), "it answers 404 Not Found: <html>",
			},
			"no node answers behind the proxy":        {says(http.StatusBadGateway), "502 Bad Gateway: just now no node answers"},
			"none is up behind the load balancer":     {says(http.StatusServiceUnavailable), "just now no node answers"},
			"the one behind the proxy is too slow":    {says(http.StatusGatewayTimeout), "just now no node answers"},
			"the proxy passes no WebSocket on":        {behind(t), httpjson.CodeLinkNoWebSocket.Message()},
			"the proxy asks for a sign-in":            {says(http.StatusUnauthorized), signIn},
			"the proxy lets nobody through":           {says(http.StatusForbidden), signIn},
			"the proxy sends whoever asks to sign in": {sends("https://login.example.com/start?rd=a-word-of-theirs", http.StatusFound), signIn},
			"the address sends on to another": {
				sends("https://moved.example.com/crewlet"+fleetlink.Path+"?from=a-word-of-theirs", http.StatusMovedPermanently),
				"it sends whoever asks on to https://moved.example.com/crewlet: name that address",
			},
			"the node says nothing once it is open": {
				opens(func(raw net.Conn) { _, _ = io.Copy(io.Discard, raw) }), "the node there has not taken the link within",
			},
			"the node has proven itself and its broker says nothing": {
				onAPI(fleetlink.NewServer(identity(t, "node-0", "ours"), func(context.Context) (net.Conn, error) {
					silent, _ := net.Pipe()
					return silent, nil
				})),
				"the node there has not taken the link within",
			},
			"the node closes what it has opened": {
				opens(func(net.Conn) {}), "the node there closed the link before its broker said anything",
			},
			"the node's broker takes no connection": {
				onAPI(fleetlink.NewServer(identity(t, "node-0", "ours"), func(context.Context) (net.Conn, error) {
					return nil, net.ErrClosed
				})),
				"the node there closed the link before its broker said anything",
			},
			"the node speaks another version of this": {
				opens(func(raw net.Conn) {
					_ = tls.Server(raw, identity(t, "node-0", "ours").Server("crewlet-link/0")).HandshakeContext(t.Context())
				}),
				"no application protocol",
			},
		} {
			began := time.Now()
			_, err := fleetlink.Dialer{Client: serve(t, c.answer), Identity: identity(t, "agents-1", "ours")}.
				Dial(t.Context(), address, uncounted)
			if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), address) ||
				strings.Contains(err.Error(), "a-word-of-theirs") {
				t.Errorf("%s: %v; want it to name %s and to say %q, and nothing of a query", name, err, address, c.says)
			}
			if errors.Is(err, fleetlink.ErrOtherKeys) {
				t.Errorf("%s: %v, which blames the keys", name, err)
			}
			if took := time.Since(began); took > fleetlink.DialTerm {
				t.Errorf("%s: it took %v, want at most %v", name, took, fleetlink.DialTerm)
			}
		}
	})
}

// What asks for the upgrade is one hop's own, and each proxy writes it anew.
func TestAProxyMayAskForALinkInItsOwnWords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := onAPI(fleetlink.NewServer(identity(t, "node-0", "ours"), func(context.Context) (net.Conn, error) {
			broker, near := net.Pipe()
			go func() { _, _ = io.WriteString(broker, greeting) }()
			return near, nil
		}))
		client := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Connection", "keep-alive,Upgrade")
			r.Header.Set("Upgrade", "WebSocket")
			node(w, r)
		}))
		server, err := fleetlink.Dialer{Client: client, Identity: identity(t, "agents-1", "ours")}.
			Dial(t.Context(), address, uncounted)
		if err != nil {
			t.Fatal(err)
		}
		_ = server.Close()
	})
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
	ours := identity(t, "agents-1", "ours")
	if raw, err := (fleetlink.Dialer{Client: fleetlink.Client(), Identity: ours}).Open(t.Context(), srv.URL); err == nil {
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
	raw, err := fleetlink.Dialer{Client: client, Identity: ours}.Open(t.Context(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if said := raw.RemoteAddr().String(); said != srv.URL {
		t.Errorf("the link names its far end %q, want %q", said, srv.URL)
	}
	_ = raw.Close()
}
