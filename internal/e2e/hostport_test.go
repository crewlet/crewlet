package e2e

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
)

// hostPort is a host's API address, bound once for the whole case and served
// by each node on the host in turn ([hostPort.serve]): a case that knows the
// address before a node boots, or restarts a node on its predecessor's, never
// frees the port between, where any other test in the binary could be given
// it (#1196). A connection that comes while no node serves is closed, as a
// restarting node's refuses it.
type hostPort struct {
	ln   net.Listener
	done chan struct{}
	err  error // why Accept stopped, read once done is closed
	mu   sync.Mutex
	view *portView
}

// holdHostPort binds a loopback port for the case, held until it ends.
func holdHostPort(t *testing.T) *hostPort {
	t.Helper()
	return holdPortAt(t, "127.0.0.1")
}

// machinesAddress is an address of this machine's own that is not loopback, as
// the fleet's own address is (engine.FleetBoxURL).
func machinesAddress(t *testing.T) string {
	t.Helper()
	found, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range found {
		if n, ok := addr.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			return n.IP.String()
		}
	}
	t.Fatalf("this machine has no IPv4 address but loopback (%v), and the fleet's own is never that", found)
	return ""
}

// holdPortAt is [holdHostPort] at host, an address of this machine's.
func holdPortAt(t *testing.T, host string) *hostPort {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	p := &hostPort{ln: ln, done: make(chan struct{})}
	go p.pump()
	t.Cleanup(func() {
		_ = ln.Close()
		<-p.done
	})
	return p
}

// addr is the port's address, the one every node serving on it answers at.
func (p *hostPort) addr() string { return p.ln.Addr().String() }

// pump hands each connection to the node serving now, until the port closes.
func (p *hostPort) pump() {
	defer close(p.done)
	for {
		c, err := p.ln.Accept()
		if err != nil {
			p.err = err
			return
		}
		p.mu.Lock()
		v := p.view
		p.mu.Unlock()
		if v == nil || !v.give(c) {
			_ = c.Close()
		}
	}
}

// serve is a listener on the port for one node, which closing ends for that
// node alone, leaving the port held for the next. One node serves at a time.
func (p *hostPort) serve(t *testing.T) net.Listener {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view != nil {
		t.Fatalf("a node serves on %s already; close its server before the next serves", p.addr())
	}
	p.view = &portView{port: p, conns: make(chan net.Conn), closed: make(chan struct{})}
	return p.view
}

// portView is one node's listener on a [hostPort].
type portView struct {
	port   *hostPort
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

// give hands c to the view's Accept, false where the view closed first.
func (v *portView) give(c net.Conn) bool {
	select {
	case v.conns <- c:
		return true
	case <-v.closed:
		return false
	}
}

func (v *portView) Accept() (net.Conn, error) {
	select {
	case c := <-v.conns:
		return c, nil
	case <-v.closed:
		return nil, net.ErrClosed
	case <-v.port.done:
		return nil, v.port.err
	}
}

func (v *portView) Close() error {
	v.once.Do(func() {
		close(v.closed)
		v.port.mu.Lock()
		if v.port.view == v {
			v.port.view = nil
		}
		v.port.mu.Unlock()
	})
	return nil
}

func (v *portView) Addr() net.Addr { return v.port.ln.Addr() }

// A HELD HOST PORT IS NEVER FREE BETWEEN THE NODES THAT SERVE IT: once a
// node's server closes, nobody else can bind its address before the next
// node serves there, and the next node answers at it (#1196).
//
// Mutation: close the port when a node's view closes, as freeing and binding
// it again did, and the bind between the two nodes succeeds, red.
func TestAHeldHostPortIsNeverFreeBetweenTheNodesThatServeIt(t *testing.T) {
	t.Parallel()
	port := holdHostPort(t)
	for _, node := range []string{"first", "second"} {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, node)
		}))
		_ = srv.Listener.Close()
		srv.Listener = port.serve(t)
		srv.Start()
		res, err := httpxtest.Pool(t).Get(srv.URL)
		if err != nil {
			t.Fatalf("the %s node's server at %s: %v", node, port.addr(), err)
		}
		said, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || string(said) != node {
			t.Errorf("the %s node's server answered %q (%v), want %q", node, said, err, node)
		}
		srv.Close()
		taken, err := net.Listen("tcp", port.addr())
		if err == nil {
			_ = taken.Close()
			t.Fatalf("%s was free once the %s node's server closed, want it held for the next", port.addr(), node)
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("binding %s once the %s node's server closed: %v, want it in use", port.addr(), node, err)
		}
	}
}
