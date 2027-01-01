package fleetlink

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"sync"

	"github.com/coder/websocket"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/unproven"
)

// proveWithin is how long the two ends have to prove themselves to each other: two round trips, each as long
// as a request across the link is given ([jsapi.RequestTerm]).
const proveWithin = 2 * jsapi.RequestTerm

// mostUnproven is how many callers are held at once that have proven nothing ([unproven.Conns]): enough for
// every server of a large company to come back together, and a few megabytes at most for strangers to hold.
const mostUnproven = 64

// carried is what one direction of a link is copied through: two TLS records.
const carried = 32 << 10

// Server takes links for the broker of this node.
type Server struct {
	tls      *tls.Config
	broker   func(context.Context) (net.Conn, error)
	unproven *unproven.Conns
	log      *slog.Logger
}

// NewServer takes the links of whoever proves itself to identity. Each goes to a connection that broker
// opens: one to this node's own leaf listener, which then asks for the leaf's key, as on a link that dialled
// it.
func NewServer(identity *nodetls.Identity, broker func(context.Context) (net.Conn, error)) *Server {
	return &Server{
		tls:      identity.Server(Protocol),
		broker:   broker,
		unproven: unproven.New(mostUnproven),
		log:      logging.Get("fleetlink"),
	}
}

// Take takes the link that r asks for and carries it until either end closes it. The log names whoever asks
// as client, which the caller knows: r comes from a proxy where one stands in front.
func (s *Server) Take(w http.ResponseWriter, r *http.Request, client string) {
	from := logging.Remote(client)
	// A page of another origin is refused here, by the library: a node sends no Origin.
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		s.log.DebugContext(r.Context(), "fleet_link_refused", from, "error", err)
		return
	}
	l := &link{raw: newConn(ws, client, (*conn).tell)}
	defer func() { _ = l.Close() }()
	if err := s.prove(r.Context(), l); err != nil {
		// DEBUG: whoever reaches the dashboard can cause it as often as they like. A server with the wrong
		// keys says so in its own log.
		s.log.DebugContext(r.Context(), "fleet_link_refused", from, "error", err)
		return
	}
	broker, err := s.broker(r.Context())
	if err != nil {
		s.log.WarnContext(r.Context(), "fleet_link_not_taken", from, "error", err,
			"detail", "a server of the company came to this node's broker over the dashboard's address, and the "+
				"broker took no connection; the server dials again")
		return
	}
	node := l.ConnectionState().PeerCertificates[0].Subject.CommonName
	s.log.InfoContext(r.Context(), "fleet_link_opened", "node", node, from)
	join(l, broker)
	s.log.InfoContext(r.Context(), "fleet_link_closed", "node", node, from)
}

// prove has the caller on l show its certificate, and shows it this node's.
func (s *Server) prove(ctx context.Context, l *link) error {
	s.unproven.Take(l)
	defer s.unproven.Leave(l)
	ctx, done := context.WithTimeout(ctx, proveWithin)
	defer done()
	l.Conn = tls.Server(l.raw, s.tls)
	return l.HandshakeContext(ctx)
}

// join carries bytes both ways between a and b until either ends, then closes both.
func join(a, b net.Conn) {
	var both sync.WaitGroup
	both.Go(func() { carry(a, b) })
	carry(b, a)
	both.Wait()
}

// carry copies what from sends into to until one of them ends, and closes both, so that the other direction
// ends too.
func carry(to, from net.Conn) {
	defer func() {
		_ = from.Close()
		_ = to.Close()
	}()
	held := make([]byte, carried)
	for {
		n, err := from.Read(held)
		if n > 0 {
			if _, werr := to.Write(held[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
