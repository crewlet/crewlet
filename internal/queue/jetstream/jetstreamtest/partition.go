package jetstreamtest

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// forwarder is one member's view of one peer: a listener this member dials,
// which proxies to the peer's real route port until it is stopped.
//
// There is a forwarder per ORDERED PAIR: member 0 reaches 1 through 0's
// forwarder for 1, and 1 reaches 0 through 1's for 0. One per pair would cut
// both directions from a single switch, which cannot express the asymmetric
// case a real network produces (a member that sends and cannot receive) nor
// cut ONE member off without cutting the cluster off from itself.
type forwarder struct {
	from, to int
	target   string

	mu       sync.Mutex
	listener net.Listener
	port     int
	// served is closed when the goroutine serving the current listener has
	// returned, which it does once the listener closes: from then on, every
	// connection that listener accepted is counted below.
	served chan struct{}
	// live are the connections currently proxied through this forwarder.
	// They are CLOSED on a partition, which is the half a stopped listener
	// does not cover: NATS holds its routes open, so refusing new
	// connections leaves an established route working indefinitely.
	live   map[net.Conn]struct{}
	closed bool
	// carried is how many connections this forwarder has dialled through to
	// its peer since its listener last opened, and open how many of the
	// connections it accepted have not ended — still dialling the peer, or
	// proxied. They are [Cluster.drain]'s, which accounts for every dial one
	// member makes to another.
	carried, open int
	// emptied is closed when open reaches zero after a drain asked, and nil
	// while none waits.
	emptied chan struct{}
	// pipes are the two directions of every connection carried ([Cluster.Hold]).
	pipes map[*pipe]struct{}

	// sending and receiving are the two ways through this forwarder: what from
	// writes to to, and what it reads back.
	sending, receiving way

	// keys open the encryption of what it carries ([opened]), nil for one that
	// passes on what it can't read.
	keys *nodetls.Identity
}

// way is one direction of a forwarder's connections, which may lose what it
// carries ([Cluster.Lose]).
type way struct {
	mu     sync.Mutex
	losing bool
	lost   bytes.Buffer
	// mark is the text whose until-th time from now starts the loss, with until 0
	// for none waited for ([Cluster.LoseFrom]).
	mark  []byte
	until int
	// stray is the text that arrives with its last letter but one changed, and strayed
	// how many did ([Cluster.Misdirect]).
	stray   []byte
	strayed int
}

// wayTo writes to a connection what its way does not lose.
type wayTo struct {
	*way
	conn net.Conn
	// tail is the end of what conn was given while a mark is waited for, short of a
	// whole one: a mark may come in two writes.
	tail []byte
	// begun is the beginning of what may be a text that is to stray, which conn has not
	// been given yet.
	begun []byte
}

func (w *wayTo) Write(p []byte) (int, error) {
	w.mu.Lock()
	if len(w.stray) > 0 {
		astray := w.leadAstray(p)
		w.mu.Unlock()
		if _, err := w.conn.Write(astray); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	if !w.losing && w.until > 0 {
		w.watch(p)
	}
	if w.losing {
		defer w.mu.Unlock()
		return w.lost.Write(p)
	}
	// Unlocked: a peer slow to read one connection holds up no other.
	w.mu.Unlock()
	return w.conn.Write(p)
}

// leadAstray is what conn is given for p: with each text that is to stray changed, and
// without the beginning of one, which waits for its end. w.mu is held.
func (w *wayTo) leadAstray(p []byte) []byte {
	all := slices.Concat(w.begun, p)
	for at := 0; ; {
		next := bytes.Index(all[at:], w.stray)
		if next < 0 {
			break
		}
		at += next + len(w.stray)
		all[at-2]++
		w.strayed++
	}
	begun := min(len(w.stray)-1, len(all))
	for !bytes.HasSuffix(all, w.stray[:begun]) {
		begun--
	}
	w.begun = slices.Clone(all[len(all)-begun:])
	return all[:len(all)-begun]
}

// watch counts the marks p ends, and has the way lose p and all after it at the last one
// waited for. w.mu is held.
func (w *wayTo) watch(p []byte) {
	seen := slices.Concat(w.tail, p)
	w.until -= bytes.Count(seen, w.mark)
	if w.until <= 0 {
		w.losing = true
		w.lost.Write(w.tail)
		return
	}
	w.tail = seen[max(0, len(seen)-len(w.mark)+1):]
}

// heal has w carry again what it is given.
func (w *way) heal() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.losing, w.until = false, 0
	w.lost.Reset()
	w.stray, w.strayed = nil, 0
}

// Lose has every byte member from sends member to vanish from now on, the routes
// between them left up, and answers whether one lost so far holds what: a member that
// dies with requests on the wire, which neither end hears of. [Cluster.Partition]
// ends it, and so does [Cluster.Reconnect].
func (c *Cluster) Lose(t *testing.T, from, to int) (lost func(what string) bool) {
	t.Helper()
	t.Logf("losing what member %d sends member %d", from, to)
	return c.lose(t, from, to, func(w *way) { w.losing = true })
}

// LoseFrom is [Cluster.Lose] from the nth time member from sends mark, counted from now. A
// case that waited to see the time before and called Lose then would race the members. THE
// LOSS TAKES THE WHOLE WRITE THE MARK ENDS IN, whatever comes before it there: what must
// arrive has been answered before mark is sent.
func (c *Cluster) LoseFrom(t *testing.T, from, to int, mark string, nth int) (lost func(what string) bool) {
	t.Helper()
	c.requireRead(t)
	t.Logf("losing what member %d sends member %d from %q, time %d, on", from, to, mark, nth)
	return c.lose(t, from, to, func(w *way) { w.mark, w.until = []byte(mark), nth })
}

func (c *Cluster) lose(t *testing.T, from, to int, set func(*way)) (lost func(what string) bool) {
	t.Helper()
	ways := []*way{&c.forwarderOf(t, from, to).sending, &c.forwarderOf(t, to, from).receiving}
	for _, w := range ways {
		w.mu.Lock()
		set(w)
		w.mu.Unlock()
	}
	return func(what string) bool {
		t.Helper()
		c.requireRead(t)
		return slices.ContainsFunc(ways, func(w *way) bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return bytes.Contains(w.lost.Bytes(), []byte(what))
		})
	}
}

// Misdirect has every message that member from sends member to, and whose route protocol
// begins with text, arrive under a subject that nobody hears, until [Cluster.Reconnect]
// ends it: that message alone is lost, and all else gets through, the raft groups' votes
// among it. strayed is how many went astray.
func (c *Cluster) Misdirect(t *testing.T, from, to int, text string) (strayed func() int) {
	t.Helper()
	c.requireRead(t)
	t.Logf("leading %q of member %d to member %d astray", text, from, to)
	ways := []*way{&c.forwarderOf(t, from, to).sending, &c.forwarderOf(t, to, from).receiving}
	for _, w := range ways {
		w.mu.Lock()
		w.stray = []byte(text)
		w.mu.Unlock()
	}
	return func() (n int) {
		for _, w := range ways {
			w.mu.Lock()
			n += w.strayed
			w.mu.Unlock()
		}
		return n
	}
}

// pipe carries one direction of a connection: what member from sends.
type pipe struct {
	from int
	way  *way
	// other is the connection's other direction, and ended closed once this one is
	// through.
	other *pipe
	ended chan struct{}

	mu sync.Mutex
	// held is closed when what waits in the pipe may go on, and nil while nothing
	// is held.
	held chan struct{}
	// mark is what the pipe is held from ([Cluster.HoldFrom]), nil for nothing waited
	// for, and tail the end of what went through since, short of a whole one.
	mark *mark
	tail []byte
}

// mark is a text that holds back the connection it comes over: met says that it came, and
// held is closed when it may go on.
type mark struct {
	text []byte
	met  func()
	held chan struct{}
}

// Hold keeps back what member from sends to member to over the routes they have now,
// until release: a network that delivers late, the sender's stop included. What to sends
// goes on, and so does a route opened meanwhile.
func (c *Cluster) Hold(t *testing.T, from, to int) (release func()) {
	t.Helper()
	held := make(chan struct{})
	for _, f := range []*forwarder{c.forwarderOf(t, from, to), c.forwarderOf(t, to, from)} {
		f.mu.Lock()
		for p := range f.pipes {
			if p.from == from {
				p.mu.Lock()
				p.held = held
				p.mu.Unlock()
			}
		}
		f.mu.Unlock()
	}
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	return release
}

// HoldFrom is [Cluster.Hold] of the one connection that text comes over, from the write it ends
// in: a message that takes its time, while what member from sends over its others arrives. held is
// closed once text has come.
func (c *Cluster) HoldFrom(t *testing.T, from, to int, text string) (held <-chan struct{}, release func()) {
	t.Helper()
	c.requireRead(t)
	came := make(chan struct{})
	m := &mark{text: []byte(text), met: sync.OnceFunc(func() { close(came) }), held: make(chan struct{})}
	for _, f := range []*forwarder{c.forwarderOf(t, from, to), c.forwarderOf(t, to, from)} {
		f.mu.Lock()
		for p := range f.pipes {
			if p.from == from {
				p.mu.Lock()
				p.mark, p.tail = m, nil
				p.mu.Unlock()
			}
		}
		f.mu.Unlock()
	}
	release = sync.OnceFunc(func() { close(m.held) })
	t.Cleanup(release)
	return came, release
}

// Partition cuts member i off from every peer, in both directions.
//
// It stops the listeners AND closes the live connections. Stopping the
// listeners alone is the mistake worth naming: NATS keeps its routes open once
// established, so a member whose listeners are shut carries on talking over
// the connections it already has — and every fleet-failure test above this one
// passes vacuously, having partitioned nothing.
//
// The member forms no route until [Cluster.Heal].
func (c *Cluster) Partition(t *testing.T, i int) {
	t.Helper()
	c.requireForwarders(t)
	for _, f := range c.forwarders {
		if f.from == i || f.to == i {
			f.stop()
		}
	}
	t.Logf("partitioned member %d", i)
}

// Heal restores member i's routes.
func (c *Cluster) Heal(t *testing.T, i int) {
	t.Helper()
	c.requireForwarders(t)
	for _, f := range c.forwarders {
		if f.from == i || f.to == i {
			if err := f.start(t.Context()); err != nil {
				t.Fatalf("heal %d->%d: %v", f.from, f.to, err)
			}
		}
	}
	t.Logf("healed member %d", i)
}

// Reconnect breaks the routes between members a and b and lets them form again at once,
// which also ends a [Cluster.Lose] between the two: the link that breaks for a moment,
// with both members up and every other route standing.
func (c *Cluster) Reconnect(t *testing.T, a, b int) {
	t.Helper()
	between := []*forwarder{c.forwarderOf(t, a, b), c.forwarderOf(t, b, a)}
	for _, f := range between {
		f.stop()
	}
	for _, f := range between {
		if err := f.start(t.Context()); err != nil {
			t.Fatalf("reconnect %d->%d: %v", f.from, f.to, err)
		}
	}
	t.Logf("broke the link between members %d and %d, and let it form again", a, b)
}

// drainBound is how long [Cluster.drain] waits for a forwarder's connections
// to end once it takes no new ones.
//
// LIVENESS, NOT A DEADLINE: what ends a connection a forwarder carries is the
// far member refusing it, which takes milliseconds; a member stopping; or the
// forwarder's own dial to a member that is down, which [forwarderDialTimeout]
// gives up on in two seconds. A route the far member admitted is held open,
// and NATS keeps an established route for as long as both ends run, so it
// never ends and the bound only ever fails a drain one of whose routes was
// admitted. Thirty seconds is the wait this package's cases give a refusal to
// be counted.
const drainBound = 30 * time.Second

// drain stops the forwarder from member from to member to taking new
// connections, waits until every connection it carries has ended, and answers
// how many it carried since it last opened: each a dial of member from's that
// reached member to, and every one there was, since nothing reaches member to
// by this path once it returns.
//
// THE HALF OF A PARTITION THAT ENDS NOTHING: [Cluster.Partition] closes the
// connections a forwarder carries, which cuts an established route, and this
// leaves each to end on its own. A route the far member refuses ends at its
// refusal; one it admitted is held open and never does, so a forwarder that
// does not empty fails the case, naming what it still carries.
func (c *Cluster) drain(t *testing.T, from, to int) int {
	t.Helper()
	f := c.forwarderOf(t, from, to)
	carried, emptied := f.drain()
	bound := time.NewTimer(drainBound) //fixedwait:liveness
	defer bound.Stop()
	select {
	case <-emptied:
		return carried
	case <-bound.C:
		f.mu.Lock()
		open := f.open
		f.mu.Unlock()
		t.Fatalf("the forwarder %d->%d still carries %d of the %d connections it took, %s "+
			"after it stopped taking new ones: member %d admitted a route and holds it "+
			"open, where one it refused would have ended at its refusal",
			from, to, open, carried, drainBound, to)
		return 0
	}
}

// reopen opens the forwarder from member from to member to again after
// [Cluster.drain], on the port member from dials, counting from zero.
func (c *Cluster) reopen(t *testing.T, from, to int) {
	t.Helper()
	if err := c.forwarderOf(t, from, to).start(t.Context()); err != nil {
		t.Fatalf("reopen %d->%d: %v", from, to, err)
	}
}

// forwarderOf is the forwarder member from reaches member to through.
func (c *Cluster) forwarderOf(t *testing.T, from, to int) *forwarder {
	t.Helper()
	c.requireForwarders(t)
	for _, f := range c.forwarders {
		if f.from == from && f.to == to {
			return f
		}
	}
	t.Fatalf("no forwarder from member %d to member %d", from, to)
	return nil
}

// requireForwarders fails a test that partitions a cluster started without
// them, rather than silently doing nothing.
//
// The failure mode this closes is the worst kind: a Partition call that
// returns cleanly having cut nothing, under a test whose assertions then hold
// for the wrong reason.
func (c *Cluster) requireForwarders(t *testing.T) {
	t.Helper()
	if len(c.forwarders) == 0 {
		t.Fatal("this cluster was started without forwarders, so Partition and " +
			"Heal would cut nothing and every assertion under them would hold " +
			"vacuously: start it with StartPartitionableCluster")
	}
}

// requireRead fails a test that goes by what crosses a route of a cluster whose relays can't read it: it would
// wait for a text that never shows, and say that the members never sent it.
func (c *Cluster) requireRead(t *testing.T) {
	t.Helper()
	c.requireForwarders(t)
	if c.forwarders[0].keys == nil {
		t.Fatal("the routes of this cluster are encrypted, and its relays don't hold the members' key: " +
			"start it with StartReadCluster, or have its Relays read it with ReadWith")
	}
}

// keysOf is what a relay opens the routes with between members that hold ring.
func keysOf(t *testing.T, ring runtoken.Material) *nodetls.Identity {
	t.Helper()
	keys, err := nodetls.New(ring, "the relay")
	if err != nil {
		t.Fatalf("what a relay opens the members' routes with: %v", err)
	}
	return keys
}

// opened are in, from the member that dials, and out, to its peer, with the encryption off: a relay between the two
// that holds their key proves itself to each as the other one would, and asks for what it was asked for. WHAT CROSSES
// IS ENCRYPTED ON BOTH SIDES OF IT ALL THE SAME, so the brokers are the ones that a fleet runs.
func opened(ctx context.Context, keys *nodetls.Identity, in, out net.Conn) (from, to net.Conn, err error) {
	ctx, cancel := context.WithTimeout(ctx, forwarderDialTimeout)
	defer cancel()
	var protocol string
	dialled := tls.Server(in, &tls.Config{MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if len(hello.SupportedProtos) != 1 {
				return nil, fmt.Errorf("a member names one protocol, and this hello %q", hello.SupportedProtos)
			}
			protocol = hello.SupportedProtos[0]
			return keys.Link(protocol, nil), nil
		}})
	if err = dialled.HandshakeContext(ctx); err != nil {
		return nil, nil, err
	}
	dials := tls.Client(out, keys.Link(protocol, nil))
	if err = dials.HandshakeContext(ctx); err != nil {
		return nil, nil, err
	}
	return dialled, dials, nil
}

// forwarderDialTimeout bounds the relay's own dial to the peer's real route
// port.
//
// Loopback, so the honest outcomes are microseconds or an immediate refusal
// from a peer that is not up yet — which is the ordinary case here, since the
// relays are started BEFORE the members. What the timeout covers is the one
// shape that neither answers nor refuses: a listener whose accept backlog is
// full, on a machine already running dozens of embedded brokers. Two seconds
// is far inside the minute a member waits for its cluster to become current,
// so a route that loses this dial is retried by NATS and surfaces as a slow
// cluster rather than as a harness that hung.
const forwarderDialTimeout = 2 * time.Second

// start opens (or reopens) the listener and serves it.
//
// The context is the TEST's: it bounds the listen and every dial the relay
// makes, so a forwarder cannot outlive the test that built it by holding a
// connect attempt open past the end of the run.
func (f *forwarder) start(ctx context.Context) error {
	f.mu.Lock()
	if f.listener != nil {
		f.mu.Unlock()
		return nil
	}
	// THE SAME PORT EVERY TIME. The member was started with this address
	// in its routes and NATS re-dials that address on its own schedule, so
	// a healed forwarder has to answer where the peer is already looking.
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", f.port))
	if err != nil {
		f.mu.Unlock()
		return err
	}
	f.listener = ln
	f.closed = false
	f.live = map[net.Conn]struct{}{}
	f.carried = 0
	f.sending.heal()
	f.receiving.heal()
	served := make(chan struct{})
	f.served = served
	f.mu.Unlock()

	go f.serve(ctx, ln, served)
	return nil
}

// stop closes the listener and every live connection through it.
func (f *forwarder) stop() {
	f.mu.Lock()
	ln, live := f.listener, f.live
	f.listener, f.live, f.closed = nil, nil, true
	f.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	for conn := range live {
		_ = conn.Close()
	}
}

// drain closes the listener and leaves every connection it carries open. Once
// the goroutine serving it has returned, so every connection it accepted is
// counted, it answers how many it carried since it opened and a channel that
// closes when the last of them has ended.
func (f *forwarder) drain() (carried int, emptied <-chan struct{}) {
	f.mu.Lock()
	ln, served := f.listener, f.served
	f.listener = nil
	f.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	// BOUNDED BY THE DIAL IN HAND: serve returns at its next accept, after
	// at most one dial of forwarderDialTimeout's.
	if served != nil {
		<-served
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan struct{})
	f.emptied = ch
	f.settle()
	return f.carried, ch
}

// serve accepts and proxies until the listener closes, and closes served when
// it returns.
//
// AN ACCEPTED CONNECTION IS COUNTED OPEN BEFORE THE NEXT ACCEPT, so once this
// returns every connection the listener took is counted, and carried once its
// dial to the peer went through: [forwarder.drain] waits for exactly that.
func (f *forwarder) serve(ctx context.Context, ln net.Listener, served chan<- struct{}) {
	defer close(served)
	dialer := net.Dialer{Timeout: forwarderDialTimeout}
	for {
		in, err := ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.open++
		f.mu.Unlock()
		out, err := dialer.DialContext(ctx, "tcp", f.target)
		if err != nil {
			_ = in.Close()
			f.ended()
			continue
		}
		f.track(in, out)
		go f.proxy(ctx, in, out)
	}
}

// track registers both halves of a connection dialled through to the peer, so
// a partition can close them — closing them at once if the partition already
// happened — and counts the connection carried.
func (f *forwarder) track(in, out net.Conn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.carried++
	if f.closed || f.live == nil {
		_ = in.Close()
		_ = out.Close()
		return
	}
	f.live[in] = struct{}{}
	f.live[out] = struct{}{}
}

// proxy copies a carried connection both ways until either side ends, which
// closes both, and then counts it ended.
func (f *forwarder) proxy(ctx context.Context, rawIn, rawOut net.Conn) {
	defer f.ended()
	defer f.forget(rawIn, rawOut)
	in, out := rawIn, rawOut
	f.mu.Lock()
	keys := f.keys
	f.mu.Unlock()
	if keys != nil {
		var err error
		if in, out, err = opened(ctx, keys, rawIn, rawOut); err != nil {
			_ = rawIn.Close()
			_ = rawOut.Close()
			return
		}
	}
	there := &pipe{from: f.from, way: &f.sending, ended: make(chan struct{})}
	back := &pipe{from: f.to, way: &f.receiving, ended: make(chan struct{})}
	there.other, back.other = back, there
	f.mu.Lock()
	if f.pipes == nil {
		f.pipes = map[*pipe]struct{}{}
	}
	f.pipes[there], f.pipes[back] = struct{}{}, struct{}{}
	f.mu.Unlock()
	toPeer := make(chan struct{})
	go func() {
		there.carry(out, in)
		close(toPeer)
	}()
	back.carry(in, out)
	<-toPeer
	f.mu.Lock()
	delete(f.pipes, there)
	delete(f.pipes, back)
	f.mu.Unlock()
}

// forget has a partition close neither end of a connection that is over.
func (f *forwarder) forget(in, out net.Conn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.live, in)
	delete(f.live, out)
}

// ended counts one accepted connection ended, and wakes a drain waiting for
// the last.
func (f *forwarder) ended() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open--
	f.settle()
}

// settle closes emptied once nothing is open. f.mu is held.
func (f *forwarder) settle() {
	if f.open == 0 && f.emptied != nil {
		close(f.emptied)
		f.emptied = nil
	}
}

// carry copies src to dst by the pipe's way until either ends, then closes both: once what
// the other direction holds back is through, since what is on its way arrives though its
// sender is gone.
func (p *pipe) carry(dst, src net.Conn) {
	_, _ = io.Copy(gated{&wayTo{way: p.way, conn: dst}, p}, src)
	close(p.ended)
	if p.other.gate() != nil {
		<-p.other.ended
	}
	_ = dst.Close()
	_ = src.Close()
}

// gate is what holds the pipe back, or nil.
func (p *pipe) gate() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held
}

// watch has the pipe held from b on where b ends the mark waited for.
func (p *pipe) watch(b []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.mark == nil {
		return
	}
	seen := slices.Concat(p.tail, b)
	if !bytes.Contains(seen, p.mark.text) {
		p.tail = seen[max(0, len(seen)-len(p.mark.text)+1):]
		return
	}
	p.mark.met()
	p.held, p.mark, p.tail = p.mark.held, nil, nil
}

// gated writes what its pipe lets through.
type gated struct {
	to *wayTo
	p  *pipe
}

func (g gated) Write(b []byte) (int, error) {
	g.p.watch(b)
	if held := g.p.gate(); held != nil {
		<-held
	}
	return g.to.Write(b)
}
