// Package fleetlink carries the link between a server that keeps nothing and the nodes that keep the
// company's data through the address the dashboard is opened at, for a server that reaches nothing else of
// theirs: a WebSocket at [Path], taken by whichever node answers there. In it goes what would go over that
// node's leaf listener, under TLS between the two nodes ([nodetls]).
//
// A WEBSOCKET, because whatever stands in front of a dashboard lets one through: the dashboard's own live
// view is one. TLS INSIDE IT, because the address's own ends at a proxy, or isn't there at all. Each end
// proves that it has the company's keys before a byte of the link crosses.
//
// A STRANGER IS TURNED AWAY BY THEIR REQUEST: a node's shows a pass made from those keys ([PassHeader]).
// Anybody reaches the address, and wherever places are given to whoever asks, somebody who keeps asking
// takes them from the company's own servers.
//
// EACH END SAYS WHAT IT HAS PASSED ON. A proxy acknowledges what it only holds, so an end's socket tells
// nothing of the node behind it, while the queue judges by that count whether a link still moves
// (jetstream.LinkMeter). The counts go in text messages, and the link's own bytes in binary ones.
//
// ADR-4623 records what was weighed against it, and what was measured.
package fleetlink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Path is where a node takes a link, on the listener that serves its API.
const Path = "/fleet/link"

// PassHeader is where a request for a link shows that a node of the company makes it ([nodetls.Identity.Pass]).
const PassHeader = "X-Crewlet-Pass"

// Protocol is what both ends' TLS is for ([nodetls.Identity.Client]).
const Protocol = "crewlet-link/1"

// tellEvery is how often an end says how much it has passed on, while that grows: as often as the queue's
// meter reads it. At the slowest pace the engine allows a link, a hundredth of it.
const tellEvery = 250 * time.Millisecond

// tellAtLeast is how often it says so where nothing crosses: twice within the minute of silence after which
// nginx and the large load balancers give a connection up.
const tellAtLeast = 25 * time.Second

// SendTerm is how long anything may wait to leave an end of a link before nobody is taken to be at the other:
// as long as nats-server leaves a link that answers nothing. At the slowest pace the engine allows one
// (objstore.MiBPace), 8 MiB have gone by then, twice what Linux lets a socket hold by default.
const SendTerm = 4 * time.Minute

// conn is one end of a link, as a connection to speak TLS over. One reader and one writer at a time.
type conn struct {
	ws     *websocket.Conn
	remote addr

	// message is the binary message being read, nil between two, and got is every byte read. Its reader's.
	message io.Reader
	got     uint64

	// passed is how many bytes this end has passed on, and taken how many the far end says it has.
	passed, taken atomic.Uint64

	ending  sync.Once
	ended   chan struct{}
	telling sync.WaitGroup
}

// newConn is an end of ws, whose far end is at remote.
func newConn(ws *websocket.Conn, remote string) *conn {
	// Read as it comes, whatever a message's length: nothing here holds one whole.
	ws.SetReadLimit(-1)
	c := &conn{ws: ws, remote: addr(remote), ended: make(chan struct{})}
	c.telling.Go(c.tell)
	return c
}

// Read reads the link's bytes, and the far end's counts on the way.
func (c *conn) Read(p []byte) (int, error) {
	// WHOEVER ASKS FOR MORE HAS PASSED ON what it was given before.
	c.passed.Store(c.got)
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c.message == nil {
			if err := c.next(); err != nil {
				return 0, err
			}
		}
		n, err := c.message.Read(p)
		c.got += uint64(n)
		if errors.Is(err, io.EOF) {
			c.message, err = nil, nil
		}
		if n > 0 || err != nil {
			return n, err
		}
	}
}

// next waits for the next binary message.
func (c *conn) next() error {
	for {
		kind, message, err := c.ws.Reader(context.Background())
		switch {
		case err != nil:
			return err
		case kind == websocket.MessageBinary:
			c.message = message
			return nil
		}
		if err := c.hear(message); err != nil {
			return err
		}
	}
}

// digits is how many the largest count has.
const digits = len("18446744073709551615")

// hear reads the far end's count of what it has passed on.
func (c *conn) hear(message io.Reader) error {
	// Whatever holds the WebSocket can send a text of any length. One more than a count has tells them apart.
	said, err := io.ReadAll(io.LimitReader(message, int64(digits+1)))
	if err != nil {
		return err
	}
	n, err := strconv.ParseUint(string(said), 10, 64)
	if err == nil && len(said) > digits {
		err = strconv.ErrRange
	}
	if err != nil {
		return fmt.Errorf("fleetlink: the far end's count of what it has passed on: %w", err)
	}
	c.taken.Store(n)
	return nil
}

// Write sends p as one binary message.
func (c *conn) Write(p []byte) (int, error) {
	if err := c.send(websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// send sends one message, and ends the link where it can't within [SendTerm]: the library closes it under
// whoever has the turn, who began before anybody that waits for it. Whoever waits here reads nothing
// meanwhile, so nobody would hear that what stands behind this end has closed its own.
func (c *conn) send(kind websocket.MessageType, p []byte) error {
	ctx, done := context.WithTimeout(context.Background(), SendTerm)
	defer done()
	return c.ws.Write(ctx, kind, p)
}

// Taken is how many bytes of what this end wrote the far end has passed on, as it last said
// ([sockcount.Acked]).
func (c *conn) Taken() uint64 { return c.taken.Load() }

// Close ends the link at once, both ways, and returns when nothing of it runs any more.
func (c *conn) Close() error {
	c.ending.Do(func() { close(c.ended) })
	err := c.ws.CloseNow()
	c.telling.Wait()
	return err
}

// tell says how much this end has passed on, for as long as the link is open. So the link is never idle to
// whatever stands between its ends. A far end that is gone is the broker's to find, as on any link.
//
// NO PING FOR THAT: the library gives the answer to one five seconds to go out, behind whatever message is on
// its way, and ends the link where it hasn't. A message that waits its turn costs nothing.
func (c *conn) tell() {
	tick := time.NewTicker(tellEvery)
	defer tick.Stop()
	var told uint64
	last := time.Now()
	for {
		select {
		case <-c.ended:
			return
		case <-tick.C:
		}
		passed := c.passed.Load()
		if passed == told && time.Since(last) < tellAtLeast {
			continue
		}
		if c.send(websocket.MessageText, strconv.AppendUint(nil, passed, 10)) != nil {
			return
		}
		told, last = passed, time.Now()
	}
}

// addr is an end of a link as a log names it.
type addr string

func (addr) Network() string  { return "websocket" }
func (a addr) String() string { return string(a) }

// LocalAddr names this end, which has no address of its own.
func (c *conn) LocalAddr() net.Addr { return addr("local") }

// RemoteAddr is the address that was dialled, or the one it was dialled from.
func (c *conn) RemoteAddr() net.Addr { return c.remote }

// NO DEADLINES: what has to end by a time closes the link ([link.taken], [Server], [conn.send]), and nothing else
// does.

func (c *conn) SetDeadline(time.Time) error      { return os.ErrNoDeadline }
func (c *conn) SetReadDeadline(time.Time) error  { return os.ErrNoDeadline }
func (c *conn) SetWriteDeadline(time.Time) error { return os.ErrNoDeadline }
